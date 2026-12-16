package wetalk

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	outboundPushTimeout  = 15 * time.Second
	outboundConcurrency  = 8
	maxOutboundBodyRunes = 1500
)

// OutboundStore is the narrow DB surface Outbound requires; *db.Queries
// satisfies it directly.
type OutboundStore interface {
	ListWeTalkDiscussionIssueBindingsByIssue(ctx context.Context, issueID pgtype.UUID) ([]db.WetalkDiscussionIssueBinding, error)
	GetChannelInstallation(ctx context.Context, arg db.GetChannelInstallationParams) (db.ChannelInstallation, error)
	GetIssue(ctx context.Context, id pgtype.UUID) (db.Issue, error)
	GetWorkspace(ctx context.Context, id pgtype.UUID) (db.Workspace, error)
	GetAgent(ctx context.Context, id pgtype.UUID) (db.Agent, error)
}

// Outbound subscribes to EventCommentCreated on events.Bus and pushes agent
// reply summaries back to any bound WeTalk discussion when reply_back is true.
type Outbound struct {
	store          OutboundStore
	box            *secretbox.Box
	appURL         string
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
	store OutboundStore,
	box *secretbox.Box,
	appURL string,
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
		appURL:         strings.TrimRight(strings.TrimSpace(appURL), "/"),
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

// Close cancels in-flight pushes and waits for spawned workers to exit.
func (o *Outbound) Close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.cancel()
	o.wg.Wait()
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
	ws, err := o.store.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		o.logger.WarnContext(ctx, "wetalk: load workspace for outbound comment failed",
			"workspace_id", util.UUIDToString(issue.WorkspaceID), "error", err)
		return
	}

	agentName := ""
	if authorAgentID.Valid {
		if ag, agErr := o.store.GetAgent(ctx, authorAgentID); agErr == nil {
			agentName = strings.TrimSpace(ag.Name)
		}
	}

	issueRef := formatIssueIdentifier(ws.IssuePrefix, issue.Number)
	issueLink := o.issueURL(ws.Slug, issue.ID)

	for _, binding := range bindings {
		inst, err := o.store.GetChannelInstallation(ctx, db.GetChannelInstallationParams{
			ID:          binding.InstallationID,
			ChannelType: string(TypeWeTalk),
		})
		if err != nil {
			o.logger.WarnContext(ctx, "wetalk: load installation for outbound failed",
				"installation_id", util.UUIDToString(binding.InstallationID), "error", err)
			continue
		}
		if inst.ChannelType != string(TypeWeTalk) || inst.Status != "active" || inst.WorkspaceID != issue.WorkspaceID {
			continue
		}
		creds, err := DecodeCredentials(inst.Config, o.box)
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
		formatted := formatOutboundReply(prefixName, content, issueRef, issueLink)

		client := NewClient(creds.ServerURL, creds.APIKey, o.httpClient)
		res, err := client.PushWhiteboardMessage(ctx, WhiteboardPushRequest{
			AgentVID: creds.AppID,
			DocID:    binding.DiscussionID,
			Content:  formatted,
		})
		if err != nil {
			o.logger.WarnContext(ctx, "wetalk: outbound whiteboard push failed",
				"installation_id", util.UUIDToString(inst.ID),
				"doc_id", binding.DiscussionID,
				"issue_id", util.UUIDToString(issueID),
				"error", err)
			continue
		}
		if o.onPushRecorded != nil {
			o.onPushRecorded(inst.ID, res.MessageID)
		}
	}
}

func (o *Outbound) issueURL(workspaceSlug string, issueID pgtype.UUID) string {
	if o.appURL == "" || !issueID.Valid {
		return ""
	}
	slug := strings.TrimSpace(workspaceSlug)
	if slug == "" {
		return fmt.Sprintf("%s/issues/%s", o.appURL, util.UUIDToString(issueID))
	}
	return fmt.Sprintf("%s/%s/issues/%s", o.appURL, slug, util.UUIDToString(issueID))
}

func formatOutboundReply(agentName, content, issueRef, issueLink string) string {
	body := truncateRunes(strings.TrimSpace(content), maxOutboundBodyRunes)
	var b strings.Builder
	if agentName != "" {
		fmt.Fprintf(&b, "**[%s]**\n", agentName)
	}
	b.WriteString(body)
	if issueRef != "" || issueLink != "" {
		b.WriteString("\n\n— ")
		if issueRef != "" {
			b.WriteString(issueRef)
		}
		if issueLink != "" {
			if issueRef != "" {
				b.WriteString(" ")
			}
			b.WriteString(issueLink)
		}
	}
	return b.String()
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
