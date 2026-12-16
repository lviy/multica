package wetalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	outboundPushTimeout   = 30 * time.Second
	outboundConcurrency   = 8
	maxOutboundChunkRunes = 16000
)

// outboundStore is the narrow DB surface Outbound requires; *db.Queries
// satisfies it directly.
type outboundStore interface {
	projectaccess.Querier
	ListWeTalkDiscussionIssueBindingsByIssue(ctx context.Context, issueID pgtype.UUID) ([]db.WetalkDiscussionIssueBinding, error)
	GetChannelInstallation(ctx context.Context, arg db.GetChannelInstallationParams) (db.ChannelInstallation, error)
	GetIssue(ctx context.Context, id pgtype.UUID) (db.Issue, error)
	GetAgent(ctx context.Context, id pgtype.UUID) (db.Agent, error)
}

// Outbound subscribes to EventCommentCreated on events.Bus and pushes agent
// reply summaries back to any bound WeTalk discussion when reply_back is true.
type Outbound struct {
	store          outboundStore
	box            *secretbox.Box
	httpClient     *http.Client
	logger         *slog.Logger
	onPushRecorded func(installationID pgtype.UUID, messageID string)

	sem    chan struct{}
	mu     sync.Mutex
	closed bool
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewOutbound constructs an Outbound subscriber.
func NewOutbound(
	store outboundStore,
	box *secretbox.Box,
	httpClient *http.Client,
	onPushRecorded func(installationID pgtype.UUID, messageID string),
	logger *slog.Logger,
) *Outbound {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: outboundPushTimeout}
	}
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Outbound{
		store:          store,
		box:            box,
		httpClient:     httpClient,
		logger:         logger,
		onPushRecorded: onPushRecorded,
		sem:            make(chan struct{}, outboundConcurrency),
		ctx:            ctx,
		cancel:         cancel,
	}
}

// Register subscribes to EventCommentCreated on bus.
func (o *Outbound) Register(bus *events.Bus) {
	if bus == nil {
		return
	}
	bus.Subscribe(protocol.EventCommentCreated, o.handleEvent)
}

// WaitWithTimeout stops accepting new outbound pushes, waits up to timeout for
// in-flight pushes to drain cleanly, and cancels any remaining pushes if the
// deadline elapses.
func (o *Outbound) WaitWithTimeout(timeout time.Duration) bool {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()

	done := make(chan struct{})
	go func() {
		o.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		o.cancel()
		return true
	case <-time.After(timeout):
		o.cancel()
		return false
	}
}

type commentEventPayload struct {
	IssueID    string `json:"issue_id"`
	AuthorType string `json:"author_type"`
	AuthorID   string `json:"author_id"`
	Content    string `json:"content"`
	Type       string `json:"type"`
}

func (o *Outbound) handleEvent(e events.Event) {
	comment, ok := extractCommentPayload(e.Payload)
	if !ok {
		return
	}
	// Only push replies authored by Multica agents to prevent echoing human
	// prompts or system narrations back into WeTalk.
	if comment.AuthorType != "agent" {
		return
	}
	if comment.Type != "" && comment.Type != "comment" {
		return
	}
	content := strings.TrimSpace(comment.Content)
	if content == "" || comment.IssueID == "" {
		return
	}
	issueID, err := util.ParseUUID(comment.IssueID)
	if err != nil {
		return
	}
	authorID, _ := util.ParseUUID(comment.AuthorID)

	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	select {
	case o.sem <- struct{}{}:
		o.wg.Add(1)
		o.mu.Unlock()
	default:
		o.mu.Unlock()
		o.logger.Warn("wetalk: outbound queue saturated; dropping comment push", "issue_id", comment.IssueID)
		return
	}

	go func() {
		defer o.wg.Done()
		defer func() { <-o.sem }()
		pushCtx, cancel := context.WithTimeout(o.ctx, outboundPushTimeout)
		defer cancel()
		o.deliver(pushCtx, issueID, authorID, content)
	}()
}

func (o *Outbound) deliver(ctx context.Context, issueID, authorAgentID pgtype.UUID, content string) {
	bindings, err := o.store.ListWeTalkDiscussionIssueBindingsByIssue(ctx, issueID)
	if err != nil {
		o.logger.WarnContext(ctx, "wetalk: list bindings for outbound comment failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return
	}
	if len(bindings) == 0 {
		return
	}

	issue, err := o.store.GetIssue(ctx, issueID)
	if err != nil {
		o.logger.WarnContext(ctx, "wetalk: load issue for outbound comment failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return
	}

	agentName := ""
	if authorAgentID.Valid {
		if ag, agErr := o.store.GetAgent(ctx, authorAgentID); agErr == nil {
			agentName = strings.TrimSpace(ag.Name)
		}
	}

	for _, binding := range bindings {
		inst, err := o.store.GetChannelInstallation(ctx, db.GetChannelInstallationParams{
			ID:          binding.InstallationID,
			ChannelType: string(typeWeTalk),
		})
		if err != nil {
			o.logger.WarnContext(ctx, "wetalk: load installation for outbound failed",
				"installation_id", util.UUIDToString(binding.InstallationID), "error", err)
			continue
		}
		if inst.ChannelType != string(typeWeTalk) || inst.Status != "active" || inst.WorkspaceID != issue.WorkspaceID {
			continue
		}
		allowed, accessErr := canInstallerAccessIssue(ctx, o.store, inst.WorkspaceID, inst.InstallerUserID, issue.ProjectID)
		if accessErr != nil {
			o.logger.WarnContext(ctx, "wetalk: verify installer access for outbound failed",
				"installation_id", util.UUIDToString(inst.ID),
				"issue_id", util.UUIDToString(issueID),
				"error", accessErr)
			continue
		}
		if !allowed {
			o.logger.WarnContext(ctx, "wetalk: suppressed outbound reply; installer lacks workspace or project access",
				"installation_id", util.UUIDToString(inst.ID),
				"issue_id", util.UUIDToString(issueID))
			continue
		}
		creds, err := decodeCredentials(inst.Config, o.box)
		if err != nil {
			o.logger.WarnContext(ctx, "wetalk: decode installation credentials for outbound failed",
				"installation_id", util.UUIDToString(inst.ID), "error", err)
			continue
		}
		if !creds.ReplyBack {
			continue
		}

		// Show agent name prefix when a different workspace agent replied on the issue.
		prefixName := ""
		if agentName != "" && authorAgentID != inst.AgentID {
			prefixName = agentName
		}
		formatted := formatOutboundReply(prefixName, content)
		chunks := splitOutboundChunks(formatted, maxOutboundChunkRunes)

		c := newClient(creds.ServerURL, creds.APIKey, o.httpClient)
		for _, chunk := range chunks {
			res, err := c.pushWhiteboardMessage(ctx, whiteboardPushRequest{
				AgentVID: creds.AppID,
				DocID:    binding.DiscussionID,
				Content:  chunk,
			})
			if err != nil {
				o.logger.WarnContext(ctx, "wetalk: outbound whiteboard push failed",
					"installation_id", util.UUIDToString(inst.ID),
					"doc_id", binding.DiscussionID,
					"issue_id", util.UUIDToString(issueID),
					"error", err)
				break
			}
			if o.onPushRecorded != nil {
				o.onPushRecorded(inst.ID, res.MessageID)
			}
		}
	}
}

func canInstallerAccessIssue(ctx context.Context, q projectaccess.Querier, workspaceID, installerUserID, projectID pgtype.UUID) (bool, error) {
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      installerUserID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if projectaccess.IsGuestRole(member.Role) {
		return false, nil
	}
	hidden, err := projectaccess.ForMember(ctx, q, member)
	if err != nil {
		return false, err
	}
	return hidden.CanSeeProject(projectID), nil
}

func formatOutboundReply(agentName, content string) string {
	body := strings.TrimSpace(content)
	if agentName == "" {
		return body
	}
	return fmt.Sprintf("**[%s]**\n%s", agentName, body)
}

func splitOutboundChunks(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return []string{text}
	}

	var chunks []string
	remaining := text
	for utf8.RuneCountInString(remaining) > maxRunes {
		runes := []rune(remaining)
		cut := maxRunes
		// Prefer splitting at a paragraph break, then single newline, within the second half of the window.
		window := string(runes[:maxRunes])
		minBreak := maxRunes / 2
		if idx := strings.LastIndex(window, "\n\n"); idx > 0 && utf8.RuneCountInString(window[:idx]) >= minBreak {
			cut = utf8.RuneCountInString(window[:idx])
		} else if idx := strings.LastIndex(window, "\n"); idx > 0 && utf8.RuneCountInString(window[:idx]) >= minBreak {
			cut = utf8.RuneCountInString(window[:idx])
		}
		part := strings.TrimSpace(string(runes[:cut]))
		if part != "" {
			chunks = append(chunks, part)
		}
		remaining = strings.TrimSpace(string(runes[cut:]))
	}
	if remaining != "" {
		chunks = append(chunks, remaining)
	}
	return chunks
}

func extractCommentPayload(payload any) (commentEventPayload, bool) {
	top, ok := payload.(map[string]any)
	if !ok {
		return commentEventPayload{}, false
	}
	rawComment, exists := top["comment"]
	if !exists || rawComment == nil {
		return commentEventPayload{}, false
	}
	if m, ok := rawComment.(map[string]any); ok {
		out := commentEventPayload{
			IssueID:    stringFromMap(m, "issue_id"),
			AuthorType: stringFromMap(m, "author_type"),
			AuthorID:   stringFromMap(m, "author_id"),
			Content:    stringFromMap(m, "content"),
			Type:       stringFromMap(m, "type"),
		}
		return out, out.IssueID != ""
	}
	// Handle typed structs (such as handler.CommentResponse) without importing
	// internal/handler (which imports this package).
	encoded, err := json.Marshal(rawComment)
	if err != nil {
		return commentEventPayload{}, false
	}
	var out commentEventPayload
	if err := json.Unmarshal(encoded, &out); err != nil {
		return commentEventPayload{}, false
	}
	return out, out.IssueID != ""
}

func stringFromMap(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
