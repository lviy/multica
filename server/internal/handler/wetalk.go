package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/integrations/wetalk"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// WeTalkInstallationResponse is the display-safe wire shape for a WeTalk
// installation row. Plaintext and encrypted API keys are intentionally omitted.
type WeTalkInstallationResponse struct {
	ID                string   `json:"id"`
	WorkspaceID       string   `json:"workspace_id"`
	AgentID           string   `json:"agent_id"`
	AppID             string   `json:"app_id"`
	ServerURL         string   `json:"server_url"`
	BotName           string   `json:"bot_name,omitempty"`
	ProjectIDs        []string `json:"project_ids,omitempty"`
	DocIDs            []string `json:"doc_ids,omitempty"`
	AllowedSenderVIDs []string `json:"allowed_sender_vids"`
	ReplyBack         bool     `json:"reply_back"`
	InstallerUserID   string   `json:"installer_user_id"`
	Status            string   `json:"status"`
	InstalledAt       string   `json:"installed_at"`
	CreatedAt         string   `json:"created_at"`
	UpdatedAt         string   `json:"updated_at"`
}

func wetalkInstallationToResponse(row db.ChannelInstallation) WeTalkInstallationResponse {
	info := wetalk.DecodePublicConfig(row.Config)
	return WeTalkInstallationResponse{
		ID:                uuidToString(row.ID),
		WorkspaceID:       uuidToString(row.WorkspaceID),
		AgentID:           uuidToString(row.AgentID),
		AppID:             info.AppID,
		ServerURL:         info.ServerURL,
		BotName:           info.BotName,
		ProjectIDs:        info.ProjectIDs,
		DocIDs:            info.DocIDs,
		AllowedSenderVIDs: info.AllowedSenderVIDs,
		ReplyBack:         info.ReplyBack,
		InstallerUserID:   uuidToString(row.InstallerUserID),
		Status:            row.Status,
		InstalledAt:       row.InstalledAt.Time.UTC().Format(time.RFC3339),
		CreatedAt:         row.CreatedAt.Time.UTC().Format(time.RFC3339),
		UpdatedAt:         row.UpdatedAt.Time.UTC().Format(time.RFC3339),
	}
}

// ListWeTalkInstallations (GET /api/workspaces/{id}/wetalk/installations) lists
// WeTalk installations in the workspace without exposing API keys.
func (h *Handler) ListWeTalkInstallations(w http.ResponseWriter, r *http.Request) {
	if h.WeTalkInstall == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"installations":     []WeTalkInstallationResponse{},
			"configured":        false,
			"install_supported": false,
		})
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace id")
	if !ok {
		return
	}
	rows, err := h.WeTalkInstall.ListByWorkspace(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list wetalk installations")
		return
	}
	out := make([]WeTalkInstallationResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, wetalkInstallationToResponse(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"installations":     out,
		"configured":        true,
		"install_supported": true,
	})
}

// RegisterWeTalkRequest is the body for POST /api/workspaces/{id}/wetalk/install.
type RegisterWeTalkRequest struct {
	AgentID           string   `json:"agent_id,omitempty"`
	AppID             string   `json:"app_id"`
	ServerURL         string   `json:"server_url"`
	APIKey            string   `json:"api_key"`
	BotName           string   `json:"bot_name,omitempty"`
	ProjectIDs        []string `json:"project_ids,omitempty"`
	DocIDs            []string `json:"doc_ids,omitempty"`
	AllowedSenderVIDs []string `json:"allowed_sender_vids,omitempty"`
	ReplyBack         *bool    `json:"reply_back,omitempty"`
}

// RegisterWeTalkBot (POST /api/workspaces/{id}/wetalk/install) registers or
// updates a WeTalk whiteboard bot for an agent in this workspace.
func (h *Handler) RegisterWeTalkBot(w http.ResponseWriter, r *http.Request) {
	if h.WeTalkInstall == nil {
		writeFeatureDisabled(w, "wetalk_not_configured", "wetalk integration not enabled")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace id")
	if !ok {
		return
	}
	var body RegisterWeTalkRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	agentIDStr := strings.TrimSpace(r.URL.Query().Get("agent_id"))
	if agentIDStr == "" {
		agentIDStr = strings.TrimSpace(body.AgentID)
	}
	if agentIDStr == "" {
		writeError(w, http.StatusBadRequest, "agent_id is required")
		return
	}
	agentUUID, ok := parseUUIDOrBadRequest(w, agentIDStr, "agent_id")
	if !ok {
		return
	}
	if _, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{
		ID:          agentUUID,
		WorkspaceID: wsUUID,
	}); err != nil {
		writeError(w, http.StatusNotFound, "agent not found in this workspace")
		return
	}
	initiatorUUID, ok := parseUUIDOrBadRequest(w, userID, "user id")
	if !ok {
		return
	}

	replyBack := true
	if body.ReplyBack != nil {
		replyBack = *body.ReplyBack
	}

	row, err := h.WeTalkInstall.Register(r.Context(), wetalk.RegisterParams{
		WorkspaceID:       wsUUID,
		AgentID:           agentUUID,
		InitiatorID:       initiatorUUID,
		AppID:             body.AppID,
		ServerURL:         body.ServerURL,
		APIKey:            body.APIKey,
		BotName:           body.BotName,
		ProjectIDs:        body.ProjectIDs,
		DocIDs:            body.DocIDs,
		AllowedSenderVIDs: body.AllowedSenderVIDs,
		ReplyBack:         replyBack,
	})
	if err != nil {
		switch {
		case errors.Is(err, wetalk.ErrInvalidConfig):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, wetalk.ErrCredentialsRejected):
			writeError(w, http.StatusBadRequest, "WeTalk rejected this API key — check the token and try again")
		case errors.Is(err, wetalk.ErrCredentialsUnverifiable):
			writeError(w, http.StatusServiceUnavailable, "could not reach WeTalk to verify credentials — check server network and try again")
		case errors.Is(err, wetalk.ErrBotOwnedBySameWorkspace):
			writeError(w, http.StatusConflict, "this WeTalk bot is already connected to another agent in this workspace")
		case errors.Is(err, wetalk.ErrBotOwnedByArchivedAgent):
			writeError(w, http.StatusConflict, "this WeTalk bot is connected to an archived agent in this workspace")
		case errors.Is(err, wetalk.ErrBotOwnedByAnotherWorkspace):
			writeError(w, http.StatusConflict, "this WeTalk bot is already connected to a different Multica workspace")
		default:
			writeError(w, http.StatusInternalServerError, "could not save WeTalk installation")
		}
		return
	}
	writeJSON(w, http.StatusOK, wetalkInstallationToResponse(row))
}

// RevokeWeTalkInstallation (DELETE /api/workspaces/{id}/wetalk/installations/{installationId})
// revokes the WeTalk installation and notifies engine.Supervisor to tear down
// its SSE stream.
func (h *Handler) RevokeWeTalkInstallation(w http.ResponseWriter, r *http.Request) {
	if h.WeTalkInstall == nil {
		writeFeatureDisabled(w, "wetalk_not_configured", "wetalk integration not configured")
		return
	}
	if _, ok := requireUserID(w, r); !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace id")
	if !ok {
		return
	}
	instUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "installationId"), "installation id")
	if !ok {
		return
	}
	if _, err := h.WeTalkInstall.GetInWorkspace(r.Context(), instUUID, wsUUID); err != nil {
		if errors.Is(err, wetalk.ErrInstallationNotFound) {
			writeError(w, http.StatusNotFound, "wetalk installation not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load installation")
		return
	}
	if err := h.WeTalkInstall.Revoke(r.Context(), instUUID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke installation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// NewWeTalkIssueDispatcher returns a wetalk.IssueDispatcher backed by this
// Handler's existing IssueService.Create and CreateComment post-commit pipeline.
func (h *Handler) NewWeTalkIssueDispatcher() wetalk.IssueDispatcher {
	return &wetalkIssueDispatcher{h: h}
}

type wetalkIssueDispatcher struct {
	h *Handler
}

func (d *wetalkIssueDispatcher) FindIssueByNumber(ctx context.Context, workspaceID pgtype.UUID, number int32) (db.Issue, error) {
	return d.h.Queries.GetIssueByNumber(ctx, db.GetIssueByNumberParams{
		WorkspaceID: workspaceID,
		Number:      number,
	})
}

func (d *wetalkIssueDispatcher) GetIssueInWorkspace(ctx context.Context, issueID, workspaceID pgtype.UUID) (db.Issue, error) {
	return d.h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          issueID,
		WorkspaceID: workspaceID,
	})
}

func (d *wetalkIssueDispatcher) CreateHiddenWeTalkIssue(ctx context.Context, p wetalk.CreateHiddenIssueParams) (db.Issue, error) {
	res, err := d.h.IssueService.Create(ctx, service.IssueCreateParams{
		WorkspaceID:    p.WorkspaceID,
		Title:          p.Title,
		Description:    pgtype.Text{String: p.Description, Valid: true},
		Status:         "todo",
		Priority:       "none",
		AssigneeType:   pgtype.Text{String: "agent", Valid: true},
		AssigneeID:     p.AssigneeAgentID,
		CreatorType:    "member",
		CreatorID:      p.CreatorUserID,
		OriginType:     pgtype.Text{String: wetalk.OriginWeTalkChat, Valid: true},
		OriginID:       p.InstallationID,
		AllowDuplicate: true,
	}, service.IssueCreateOpts{
		Platform: "wetalk",
	})
	if err != nil {
		return db.Issue{}, err
	}
	// Best-effort unsubscribe installer so the hidden backing issue never
	// accumulates human subscriptions (CreateInboxItem also suppresses all
	// member inbox items for origin_type = 'wetalk_chat').
	if err := d.h.Queries.RemoveIssueSubscriber(ctx, db.RemoveIssueSubscriberParams{
		IssueID:  res.Issue.ID,
		UserType: "member",
		UserID:   p.CreatorUserID,
	}); err != nil {
		slog.WarnContext(ctx, "wetalk: unsubscribe installer from hidden issue failed",
			"issue_id", uuidToString(res.Issue.ID), "error", err)
	}
	return res.Issue, nil
}

func (d *wetalkIssueDispatcher) CreateIssueComment(ctx context.Context, p wetalk.CreateIssueCommentParams) (db.Comment, error) {
	content := sanitizeNullBytes(p.Content)
	if content == "" {
		return db.Comment{}, errors.New("wetalk: comment content is empty")
	}
	created, err := d.h.Queries.CreateComment(ctx, db.CreateCommentParams{
		ID:          dbid.NewV7(),
		IssueID:     p.Issue.ID,
		WorkspaceID: p.Issue.WorkspaceID,
		AuthorType:  "member",
		AuthorID:    p.AuthorUserID,
		Content:     content,
		Type:        "comment",
	})
	if err != nil {
		return db.Comment{}, err
	}
	authorID := uuidToString(p.AuthorUserID)
	d.h.publishAndTriggerComment(
		ctx,
		p.Issue,
		created,
		nil,
		nil,
		nil,
		"member",
		authorID,
		authorID,
		pgtype.UUID{},
		nil,
		commentSteerRequest{},
	)
	return created.Comment(), nil
}
