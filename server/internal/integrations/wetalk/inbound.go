package wetalk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// OriginWeTalkChat marks hidden backing issues auto-created by the WeTalk
// channel adapter so board listings and member inboxes omit them by default.
const OriginWeTalkChat = "wetalk_chat"

// ErrAccessDenied signals that the installation's acting member is no longer
// an active non-restricted workspace member or lacks visibility to the target
// issue's project.
var ErrAccessDenied = errors.New("wetalk: installer lacks workspace or project access")

const (
	ackTimeout          = 10 * time.Second
	maxHiddenTitleRunes = 80
	maxTrackedBotMsgIDs = 256
)

// CreateHiddenIssueParams carries inputs for auto-creating a hidden wetalk_chat
// backing issue.
type CreateHiddenIssueParams struct {
	WorkspaceID     pgtype.UUID
	InstallationID  pgtype.UUID
	AssigneeAgentID pgtype.UUID
	CreatorUserID   pgtype.UUID
	Title           string
	Description     string
}

// CreateIssueCommentParams carries inputs for posting a WeTalk-originated
// comment to an existing Multica issue through the shared handler pipeline.
type CreateIssueCommentParams struct {
	Issue        db.Issue
	AuthorUserID pgtype.UUID
	Content      string
}

// IssueDispatcher abstracts Multica issue lookup, creation, and comment posting
// so integrations/wetalk stays decoupled from HTTP handlers while reusing the
// exact same CreateComment / IssueService.Create business logic and access checks.
type IssueDispatcher interface {
	FindIssueByNumber(ctx context.Context, workspaceID, actorUserID pgtype.UUID, number int32) (db.Issue, error)
	GetIssueInWorkspace(ctx context.Context, issueID, workspaceID, actorUserID pgtype.UUID) (db.Issue, error)
	CreateHiddenWeTalkIssue(ctx context.Context, params CreateHiddenIssueParams) (db.Issue, error)
	CreateIssueComment(ctx context.Context, params CreateIssueCommentParams) (db.Comment, error)
}

// inboundStore is the narrow DB surface InboundProcessor requires; *db.Queries
// satisfies it directly.
type inboundStore interface {
	ClaimChannelInboundDedup(ctx context.Context, arg db.ClaimChannelInboundDedupParams) (db.ChannelInboundMessageDedup, error)
	MarkChannelInboundDedupProcessed(ctx context.Context, arg db.MarkChannelInboundDedupProcessedParams) (int64, error)
	ReleaseChannelInboundDedup(ctx context.Context, arg db.ReleaseChannelInboundDedupParams) (int64, error)
	GetWeTalkDiscussionIssueBinding(ctx context.Context, arg db.GetWeTalkDiscussionIssueBindingParams) (db.WetalkDiscussionIssueBinding, error)
	ListWeTalkDiscussionIDsByInstallation(ctx context.Context, installationID pgtype.UUID) ([]string, error)
	UpsertWeTalkDiscussionIssueBinding(ctx context.Context, arg db.UpsertWeTalkDiscussionIssueBindingParams) (db.WetalkDiscussionIssueBinding, error)
	DeleteWeTalkDiscussionIssueBinding(ctx context.Context, arg db.DeleteWeTalkDiscussionIssueBindingParams) error
	GetChannelInstallation(ctx context.Context, arg db.GetChannelInstallationParams) (db.ChannelInstallation, error)
	GetWorkspace(ctx context.Context, id pgtype.UUID) (db.Workspace, error)
	ListAgents(ctx context.Context, workspaceID pgtype.UUID) ([]db.Agent, error)
}

// whiteboardPusher sends bot replies back into a WeTalk discussion.
type whiteboardPusher interface {
	pushWhiteboardMessage(ctx context.Context, push whiteboardPushRequest) (whiteboardPushResult, error)
}

// InboundProcessor handles WeTalk discussion messages: bot/self filtering,
// trigger detection, sender allowlist enforcement, persistent messageId dedup,
// bind/unbind/explicit/auto-hidden-issue routing, and immediate ack push.
type InboundProcessor struct {
	store      inboundStore
	dispatcher IssueDispatcher
	appURL     string
	logger     *slog.Logger

	botMsgMu  sync.Mutex
	botMsgIDs map[string]*recentMessageSet
}

// NewInboundProcessor builds an InboundProcessor.
func NewInboundProcessor(store inboundStore, dispatcher IssueDispatcher, appURL string, logger *slog.Logger) *InboundProcessor {
	if logger == nil {
		logger = slog.Default()
	}
	return &InboundProcessor{
		store:      store,
		dispatcher: dispatcher,
		appURL:     strings.TrimRight(strings.TrimSpace(appURL), "/"),
		logger:     logger,
		botMsgIDs:  make(map[string]*recentMessageSet),
	}
}

func (p *InboundProcessor) listBoundDiscussions(ctx context.Context, installationID pgtype.UUID) []string {
	ids, err := p.store.ListWeTalkDiscussionIDsByInstallation(ctx, installationID)
	if err != nil {
		p.logger.WarnContext(ctx, "wetalk: list bound discussions for catch-up seeding failed",
			"installation_id", util.UUIDToString(installationID), "error", err)
		return nil
	}
	return ids
}

// RecordBotMessage remembers a messageId pushed by the bot on an installation
// so that a subsequent quote-reply (`replyTo == messageId`) without an explicit
// @mention is still recognized as addressed to the bot.
func (p *InboundProcessor) RecordBotMessage(installationID pgtype.UUID, messageID string) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return
	}
	key := util.UUIDToString(installationID)
	p.botMsgMu.Lock()
	defer p.botMsgMu.Unlock()
	set, ok := p.botMsgIDs[key]
	if !ok {
		set = newRecentMessageSet(maxTrackedBotMsgIDs)
		p.botMsgIDs[key] = set
	}
	set.Add(messageID)
}

func (p *InboundProcessor) isKnownBotMessage(installationID pgtype.UUID, messageID string) bool {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false
	}
	key := util.UUIDToString(installationID)
	p.botMsgMu.Lock()
	defer p.botMsgMu.Unlock()
	set, ok := p.botMsgIDs[key]
	if !ok {
		return false
	}
	return set.Has(messageID)
}

// handleMessage processes one inbound WeTalk discussion message. Product drops
// (not addressed to bot, unauthorized sender, duplicate message, access denied)
// return nil; transient infrastructure errors release the dedup claim and
// return an error.
func (p *InboundProcessor) handleMessage(
	ctx context.Context,
	installationID pgtype.UUID,
	creds credentials,
	pusher whiteboardPusher,
	msg discussionMessage,
) error {
	msg.DocID = strings.TrimSpace(msg.DocID)
	msg.MessageID = strings.TrimSpace(msg.MessageID)
	msg.AuthorVID = strings.TrimSpace(msg.AuthorVID)
	if msg.DocID == "" || msg.MessageID == "" {
		return nil
	}

	// Ignore bot/agent self-messages to prevent feedback loops.
	if isBotAuthored(msg, creds.AppID) {
		return nil
	}

	// Only act when explicitly @mentioned or quote-replied.
	if !p.isAddressedToBot(installationID, creds, msg) {
		return nil
	}

	// Strict fail-closed sender allowlist.
	if !creds.isSenderAllowed(msg.AuthorVID) {
		p.logger.DebugContext(ctx, "wetalk: dropped message from non-allowlisted sender",
			"installation_id", util.UUIDToString(installationID),
			"doc_id", msg.DocID,
			"author_vid", msg.AuthorVID)
		return nil
	}

	// Two-phase persistent deduplication keyed by (installation_id, message_id).
	claim, err := p.store.ClaimChannelInboundDedup(ctx, db.ClaimChannelInboundDedupParams{
		InstallationID: installationID,
		MessageID:      msg.MessageID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("wetalk: claim inbound dedup: %w", err)
	}

	processed := false
	defer func() {
		if !processed {
			relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, relErr := p.store.ReleaseChannelInboundDedup(relCtx, db.ReleaseChannelInboundDedupParams{
				InstallationID: installationID,
				MessageID:      msg.MessageID,
				ClaimToken:     claim.ClaimToken,
			}); relErr != nil {
				p.logger.Warn("wetalk: release inbound dedup claim failed",
					"installation_id", util.UUIDToString(installationID),
					"message_id", msg.MessageID,
					"error", relErr)
			}
		}
	}()

	markProcessed := func() {
		processed = true
		markCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, markErr := p.store.MarkChannelInboundDedupProcessed(markCtx, db.MarkChannelInboundDedupProcessedParams{
			InstallationID: installationID,
			MessageID:      msg.MessageID,
			ClaimToken:     claim.ClaimToken,
		}); markErr != nil {
			p.logger.Warn("wetalk: mark inbound dedup processed failed",
				"installation_id", util.UUIDToString(installationID),
				"message_id", msg.MessageID,
				"error", markErr)
		}
	}

	inst, err := p.store.GetChannelInstallation(ctx, db.GetChannelInstallationParams{
		ID:          installationID,
		ChannelType: string(typeWeTalk),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			markProcessed()
			return nil
		}
		return fmt.Errorf("wetalk: load installation: %w", err)
	}
	if inst.Status != "active" {
		markProcessed()
		return nil
	}

	ws, err := p.store.GetWorkspace(ctx, inst.WorkspaceID)
	if err != nil {
		return fmt.Errorf("wetalk: load workspace: %w", err)
	}
	agents, err := p.store.ListAgents(ctx, inst.WorkspaceID)
	if err != nil {
		return fmt.Errorf("wetalk: list workspace agents: %w", err)
	}

	cleaned := stripBotMention(msg.Content, creds.BotName, creds.AppID)

	// 1. Handle unbind command: "unbind" or "/unbind".
	if isUnbindCommand(cleaned) {
		if err := p.store.DeleteWeTalkDiscussionIssueBinding(ctx, db.DeleteWeTalkDiscussionIssueBindingParams{
			InstallationID: installationID,
			DiscussionID:   msg.DocID,
		}); err != nil {
			return fmt.Errorf("wetalk: unbind discussion: %w", err)
		}
		markProcessed()
		p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "已解除本群与 Multica Issue 的绑定。")
		return nil
	}

	// 2. Handle bind command: "bind 123", "/bind 123", "bind LVIY-123", optionally followed by a prompt.
	if bindNum, trailingPrompt, isBind := parseBindCommand(cleaned, ws.IssuePrefix); isBind {
		issue, err := p.dispatcher.FindIssueByNumber(ctx, inst.WorkspaceID, inst.InstallerUserID, bindNum)
		if err != nil {
			if errors.Is(err, ErrAccessDenied) {
				markProcessed()
				p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "当前机器人安装人已无该工作区访问权限，请重新绑定。")
				return nil
			}
			if errors.Is(err, pgx.ErrNoRows) {
				markProcessed()
				p.pushAck(ctx, installationID, creds, pusher, msg.DocID,
					fmt.Sprintf("未找到 Issue %s。", formatIssueIdentifier(ws.IssuePrefix, bindNum)))
				return nil
			}
			return fmt.Errorf("wetalk: lookup bind issue #%d: %w", bindNum, err)
		}
		if _, err := p.store.UpsertWeTalkDiscussionIssueBinding(ctx, db.UpsertWeTalkDiscussionIssueBindingParams{
			InstallationID: installationID,
			DiscussionID:   msg.DocID,
			IssueID:        issue.ID,
		}); err != nil {
			return fmt.Errorf("wetalk: bind discussion to issue: %w", err)
		}
		if trailingPrompt == "" {
			markProcessed()
			ack := fmt.Sprintf("已将本群绑定到 %s（%s）",
				formatIssueIdentifier(ws.IssuePrefix, issue.Number), issue.Title)
			if link := issueURL(p.appURL, ws.Slug, issue.ID); link != "" {
				ack += "\n" + link
			}
			p.pushAck(ctx, installationID, creds, pusher, msg.DocID, ack)
			return nil
		}
		// Bind + immediate prompt in one message.
		return p.dispatchToExistingIssue(ctx, inst, ws, agents, creds, pusher, msg, issue, trailingPrompt, markProcessed)
	}

	if cleaned == "" {
		markProcessed()
		botLabel := creds.BotName
		if botLabel == "" {
			botLabel = creds.AppID
		}
		p.pushAck(ctx, installationID, creds, pusher, msg.DocID,
			fmt.Sprintf("请在 @%s 后输入指令；也支持 `bind <单号>` 绑定已有 Issue 或 `unbind` 解绑。", botLabel))
		return nil
	}

	// 3. Explicit issue reference in message (e.g. LVIY-543) takes highest routing priority
	// without overwriting the group's persistent binding.
	if explicitNum, ok := extractExplicitIssueNumber(cleaned, ws.IssuePrefix); ok {
		issue, err := p.dispatcher.FindIssueByNumber(ctx, inst.WorkspaceID, inst.InstallerUserID, explicitNum)
		if err != nil {
			if errors.Is(err, ErrAccessDenied) {
				markProcessed()
				p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "当前机器人安装人已无该工作区访问权限，请重新绑定。")
				return nil
			}
			if errors.Is(err, pgx.ErrNoRows) {
				markProcessed()
				p.pushAck(ctx, installationID, creds, pusher, msg.DocID,
					fmt.Sprintf("未找到 Issue %s。", formatIssueIdentifier(ws.IssuePrefix, explicitNum)))
				return nil
			}
			return fmt.Errorf("wetalk: lookup explicit issue #%d: %w", explicitNum, err)
		}
		return p.dispatchToExistingIssue(ctx, inst, ws, agents, creds, pusher, msg, issue, cleaned, markProcessed)
	}

	// 4. Existing group binding.
	binding, err := p.store.GetWeTalkDiscussionIssueBinding(ctx, db.GetWeTalkDiscussionIssueBindingParams{
		InstallationID: installationID,
		DiscussionID:   msg.DocID,
	})
	if err == nil {
		issue, getErr := p.dispatcher.GetIssueInWorkspace(ctx, binding.IssueID, inst.WorkspaceID, inst.InstallerUserID)
		if getErr == nil {
			return p.dispatchToExistingIssue(ctx, inst, ws, agents, creds, pusher, msg, issue, cleaned, markProcessed)
		}
		if errors.Is(getErr, ErrAccessDenied) {
			markProcessed()
			p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "当前机器人安装人已无权访问本群绑定的 Issue，请先 `unbind` 或重新绑定。")
			return nil
		}
		if !errors.Is(getErr, pgx.ErrNoRows) {
			return fmt.Errorf("wetalk: load bound issue: %w", getErr)
		}
		// Bound issue was deleted; fall through to create a fresh hidden backing issue.
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("wetalk: load discussion binding: %w", err)
	}

	// 5. No binding: auto-create a hidden wetalk_chat backing issue and bind this discussion.
	targetAgent, ok := resolveTargetAgent(cleaned, agents, inst.AgentID)
	if !ok {
		markProcessed()
		p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "默认绑定的 Multica 员工已归档或不存在，请在消息中 @ 其他活跃员工或重新绑定机器人。")
		return nil
	}
	issue, err := p.dispatcher.CreateHiddenWeTalkIssue(ctx, CreateHiddenIssueParams{
		WorkspaceID:     inst.WorkspaceID,
		InstallationID:  installationID,
		AssigneeAgentID: targetAgent.ID,
		CreatorUserID:   inst.InstallerUserID,
		Title:           buildHiddenIssueTitle(cleaned),
		Description:     formatWeTalkIssueDescription(msg, cleaned),
	})
	if err != nil {
		if errors.Is(err, ErrAccessDenied) {
			markProcessed()
			p.pushAck(ctx, installationID, creds, pusher, msg.DocID, "当前机器人安装人已无该工作区访问权限，请重新绑定。")
			return nil
		}
		return fmt.Errorf("wetalk: create hidden issue: %w", err)
	}
	if _, err := p.store.UpsertWeTalkDiscussionIssueBinding(ctx, db.UpsertWeTalkDiscussionIssueBindingParams{
		InstallationID: installationID,
		DiscussionID:   msg.DocID,
		IssueID:        issue.ID,
	}); err != nil {
		// The issue is already created; mark dedup processed so we do not create duplicates on retry.
		markProcessed()
		return fmt.Errorf("wetalk: bind newly created issue: %w", err)
	}
	markProcessed()

	ack := fmt.Sprintf("已派给 %s 处理（%s）",
		targetAgent.DisplayName(), formatIssueIdentifier(ws.IssuePrefix, issue.Number))
	if link := issueURL(p.appURL, ws.Slug, issue.ID); link != "" {
		ack += "\n" + link
	}
	p.pushAck(ctx, installationID, creds, pusher, msg.DocID, ack)
	return nil
}

func (p *InboundProcessor) dispatchToExistingIssue(
	ctx context.Context,
	inst db.ChannelInstallation,
	ws db.Workspace,
	agents []db.Agent,
	creds credentials,
	pusher whiteboardPusher,
	msg discussionMessage,
	issue db.Issue,
	prompt string,
	markProcessed func(),
) error {
	targetAgent, ok := resolveTargetAgent(prompt, agents, inst.AgentID)
	if !ok {
		markProcessed()
		p.pushAck(ctx, inst.ID, creds, pusher, msg.DocID, "默认绑定的 Multica 员工已归档或不存在，请在消息中 @ 其他活跃员工或重新绑定机器人。")
		return nil
	}
	body := formatWeTalkComment(targetAgent, msg, prompt)
	if _, err := p.dispatcher.CreateIssueComment(ctx, CreateIssueCommentParams{
		Issue:        issue,
		AuthorUserID: inst.InstallerUserID,
		Content:      body,
	}); err != nil {
		if errors.Is(err, ErrAccessDenied) {
			markProcessed()
			p.pushAck(ctx, inst.ID, creds, pusher, msg.DocID, "当前机器人安装人已无权访问目标 Issue，请重新绑定。")
			return nil
		}
		return fmt.Errorf("wetalk: dispatch issue comment: %w", err)
	}
	markProcessed()

	ack := fmt.Sprintf("已转交 %s 处理（%s）",
		targetAgent.DisplayName(), formatIssueIdentifier(ws.IssuePrefix, issue.Number))
	if link := issueURL(p.appURL, ws.Slug, issue.ID); link != "" {
		ack += "\n" + link
	}
	p.pushAck(ctx, inst.ID, creds, pusher, msg.DocID, ack)
	return nil
}

func (p *InboundProcessor) pushAck(
	ctx context.Context,
	installationID pgtype.UUID,
	creds credentials,
	pusher whiteboardPusher,
	docID, content string,
) {
	if pusher == nil || strings.TrimSpace(content) == "" {
		return
	}
	pushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ackTimeout)
	defer cancel()
	res, err := pusher.pushWhiteboardMessage(pushCtx, whiteboardPushRequest{
		AgentVID: creds.AppID,
		DocID:    docID,
		Content:  content,
	})
	if err != nil {
		p.logger.WarnContext(ctx, "wetalk: failed to push inbound ack",
			"installation_id", util.UUIDToString(installationID),
			"doc_id", docID,
			"error", err)
		return
	}
	p.RecordBotMessage(installationID, res.MessageID)
}

func (p *InboundProcessor) isAddressedToBot(installationID pgtype.UUID, creds credentials, msg discussionMessage) bool {
	for _, m := range msg.Mentions {
		if strings.TrimSpace(m) == creds.AppID {
			return true
		}
	}
	if msg.ReplyTo != "" {
		if strings.TrimSpace(msg.ReplyToAuthorVID) == creds.AppID || p.isKnownBotMessage(installationID, msg.ReplyTo) {
			return true
		}
	}
	if creds.BotName != "" && containsBotNameMention(msg.Content, creds.BotName) {
		return true
	}
	return false
}

func issueURL(appURL, workspaceSlug string, issueID pgtype.UUID) string {
	if appURL == "" || !issueID.Valid {
		return ""
	}
	slug := strings.TrimSpace(workspaceSlug)
	if slug == "" {
		return fmt.Sprintf("%s/issues/%s", appURL, util.UUIDToString(issueID))
	}
	return fmt.Sprintf("%s/%s/issues/%s", appURL, slug, util.UUIDToString(issueID))
}

func isBotAuthored(msg discussionMessage, botVID string) bool {
	if msg.AuthorVID == botVID {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(msg.MsgKind), "knot-agent") {
		return true
	}
	if strings.HasPrefix(msg.AuthorVID, "a_") {
		return true
	}
	return false
}

func containsBotNameMention(content, botName string) bool {
	if botName == "" {
		return false
	}
	needle := "@" + botName
	for offset := 0; offset < len(content); {
		rel := strings.Index(content[offset:], needle)
		if rel < 0 {
			return false
		}
		idx := offset + rel
		beforeOK := idx == 0
		if !beforeOK {
			prev, _ := utf8.DecodeLastRuneInString(content[:idx])
			beforeOK = !isASCIIEmailLocalChar(prev)
		}
		after := content[idx+len(needle):]
		afterOK := after == ""
		if !afterOK {
			next, _ := utf8.DecodeRuneInString(after)
			afterOK = isMentionTrailingBoundary(next)
		}
		if beforeOK && afterOK {
			return true
		}
		offset = idx + 1
	}
	return false
}

func isASCIIEmailLocalChar(r rune) bool {
	return ('a' <= r && r <= 'z') ||
		('A' <= r && r <= 'Z') ||
		('0' <= r && r <= '9') ||
		r == '_' || r == '.' || r == '-' || r == '+' || r == '%'
}

func isMentionTrailingBoundary(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ':', '：', ',', '，', '。', '!', '！', '?', '？', ';', '；', ')', '）', ']', '】', '」', '\u00a0':
		return true
	default:
		return false
	}
}

func stripBotMention(content, botName, botVID string) string {
	s := strings.TrimSpace(content)
	for {
		prev := s
		for _, tag := range []string{"@" + botName, "@" + botVID} {
			if tag == "@" {
				continue
			}
			if strings.HasPrefix(s, tag) {
				rest := s[len(tag):]
				if rest == "" {
					s = ""
				} else {
					r, _ := utf8.DecodeRuneInString(rest)
					if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ':' || r == '：' || r == ',' || r == '，' || r == '\u00a0' {
						s = strings.TrimLeft(rest, " \t\n\r:：,，\u00a0")
					}
				}
			}
		}
		if s == prev {
			break
		}
	}
	return strings.TrimSpace(s)
}

var (
	reUnbindCommand = regexp.MustCompile(`(?i)^/?unbind\s*$`)
	reBindCommand   = regexp.MustCompile(`(?is)^/?bind\s+(?:([a-z][a-z0-9]*)-)?(\d+)(?:\s+(.*))?$`)
)

func isUnbindCommand(s string) bool {
	return reUnbindCommand.MatchString(strings.TrimSpace(s))
}

// parseBindCommand parses "bind 123", "/bind 123", "bind LVIY-123", and
// optional trailing prompt text. When a prefix is given, it must match the
// workspace's issuePrefix (case-insensitive) if issuePrefix is non-empty.
func parseBindCommand(s, issuePrefix string) (int32, string, bool) {
	m := reBindCommand.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, "", false
	}
	if m[1] != "" && issuePrefix != "" && !strings.EqualFold(m[1], issuePrefix) {
		return 0, "", false
	}
	n, err := strconv.ParseInt(m[2], 10, 32)
	if err != nil || n <= 0 {
		return 0, "", false
	}
	return int32(n), strings.TrimSpace(m[3]), true
}

func extractExplicitIssueNumber(s, issuePrefix string) (int32, bool) {
	prefix := strings.TrimSpace(issuePrefix)
	if prefix == "" {
		return 0, false
	}
	re, err := regexp.Compile(`(?i)(?:^|[^a-z0-9])` + regexp.QuoteMeta(prefix) + `-(\d+)(?:$|[^0-9])`)
	if err != nil {
		return 0, false
	}
	m := re.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 32)
	if err != nil || n <= 0 {
		return 0, false
	}
	return int32(n), true
}

type resolvedAgent struct {
	ID   pgtype.UUID
	Name string
}

func (a resolvedAgent) DisplayName() string {
	if strings.TrimSpace(a.Name) != "" {
		return a.Name
	}
	return "Multica 员工"
}

// resolveTargetAgent checks if the message explicitly names another active
// workspace agent via "@<AgentName>" (longest name first to avoid prefix
// collisions); otherwise falls back to the installation's default agent if it
// is still active (present in ListAgents, which excludes archived agents).
func resolveTargetAgent(content string, agents []db.Agent, defaultAgentID pgtype.UUID) (resolvedAgent, bool) {
	sorted := make([]db.Agent, len(agents))
	copy(sorted, agents)
	sort.Slice(sorted, func(i, j int) bool {
		return len(sorted[i].Name) > len(sorted[j].Name)
	})
	for _, a := range sorted {
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		if containsBotNameMention(content, name) {
			return resolvedAgent{ID: a.ID, Name: name}, true
		}
	}
	for _, a := range agents {
		if a.ID == defaultAgentID {
			return resolvedAgent{ID: a.ID, Name: strings.TrimSpace(a.Name)}, true
		}
	}
	return resolvedAgent{}, false
}

func formatWeTalkComment(agent resolvedAgent, msg discussionMessage, prompt string) string {
	sender := strings.TrimSpace(msg.AuthorName)
	if sender == "" {
		sender = msg.AuthorVID
	}
	var b strings.Builder
	if agent.ID.Valid {
		fmt.Fprintf(&b, "[@%s](mention://agent/%s)\n\n", agent.DisplayName(), util.UUIDToString(agent.ID))
	}
	fmt.Fprintf(&b, "> 来自 WeTalk（发送人：%s，群：%s）\n\n%s", sender, msg.DocID, prompt)
	return b.String()
}

func formatWeTalkIssueDescription(msg discussionMessage, prompt string) string {
	sender := strings.TrimSpace(msg.AuthorName)
	if sender == "" {
		sender = msg.AuthorVID
	}
	return fmt.Sprintf("> 来自 WeTalk（发送人：%s，群：%s）\n\n%s", sender, msg.DocID, prompt)
}

func buildHiddenIssueTitle(prompt string) string {
	for _, line := range strings.Split(prompt, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return truncateRunes(line, maxHiddenTitleRunes)
		}
	}
	return "WeTalk 群聊任务"
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}

func formatIssueIdentifier(prefix string, number int32) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return fmt.Sprintf("#%d", number)
	}
	return fmt.Sprintf("%s-%d", strings.ToUpper(prefix), number)
}

type recentMessageSet struct {
	max   int
	order []string
	set   map[string]struct{}
}

func newRecentMessageSet(max int) *recentMessageSet {
	return &recentMessageSet{
		max:   max,
		order: make([]string, 0, max),
		set:   make(map[string]struct{}, max),
	}
}

func (r *recentMessageSet) Add(id string) {
	if _, exists := r.set[id]; exists {
		return
	}
	if len(r.order) >= r.max {
		evict := r.order[0]
		r.order = r.order[1:]
		delete(r.set, evict)
	}
	r.order = append(r.order, id)
	r.set[id] = struct{}{}
}

func (r *recentMessageSet) Has(id string) bool {
	_, ok := r.set[id]
	return ok
}
