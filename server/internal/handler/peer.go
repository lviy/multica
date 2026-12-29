package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/peer"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	defaultPeerInviteExpiresHours = 24
	maxPeerInviteExpiresHours     = 168
	peerRedeemTimeout             = 15 * time.Second
	peerRevokeNotifyTimeout       = 3 * time.Second
)

type PeerInviteResponse struct {
	ID           string  `json:"id"`
	WorkspaceID  string  `json:"workspace_id"`
	InviteeEmail string  `json:"invitee_email"`
	Role         string  `json:"role"`
	AccessMode   string  `json:"access_mode"`
	Status       string  `json:"status"`
	PairingCode  string  `json:"pairing_code,omitempty"`
	ExpiresAt    string  `json:"expires_at"`
	RedeemedAt   *string `json:"redeemed_at,omitempty"`
	RevokedAt    *string `json:"revoked_at,omitempty"`
	CreatedAt    string  `json:"created_at"`
}

type PeerGrantResponse struct {
	ID               string  `json:"id"`
	WorkspaceID      string  `json:"workspace_id"`
	UserID           string  `json:"user_id"`
	InviteeEmail     string  `json:"invitee_email"`
	PeerInstanceName string  `json:"peer_instance_name"`
	Role             string  `json:"role"`
	AccessMode       string  `json:"access_mode"`
	TokenPrefix      string  `json:"token_prefix"`
	LastUsedAt       *string `json:"last_used_at"`
	RevokedAt        *string `json:"revoked_at"`
	CreatedAt        string  `json:"created_at"`
}

type PeerMountResponse struct {
	ID                  string  `json:"id"`
	RemoteServerURL     string  `json:"remote_server_url"`
	RemoteWorkspaceID   string  `json:"remote_workspace_id"`
	RemoteWorkspaceSlug string  `json:"remote_workspace_slug"`
	LocalSlug           string  `json:"local_slug"`
	RemoteWorkspaceName string  `json:"remote_workspace_name"`
	RemoteIssuePrefix   string  `json:"remote_issue_prefix"`
	RemoteDescription   *string `json:"remote_description"`
	RemoteAvatarURL     *string `json:"remote_avatar_url"`
	Role                string  `json:"role"`
	AccessMode          string  `json:"access_mode"`
	AllowAgentRead      bool    `json:"allow_agent_read"`
	Status              string  `json:"status"`
	LastError           *string `json:"last_error"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
}

type peerRedeemWorkspaceInfo struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	Description *string `json:"description"`
	IssuePrefix string  `json:"issue_prefix"`
	AvatarURL   *string `json:"avatar_url"`
}

type peerRedeemResponse struct {
	PeerToken    string                  `json:"peer_token"`
	GrantID      string                  `json:"grant_id"`
	Workspace    peerRedeemWorkspaceInfo `json:"workspace"`
	RemoteUserID string                  `json:"remote_user_id"`
	Role         string                  `json:"role"`
	AccessMode   string                  `json:"access_mode"`
}

func (h *Handler) peerHTTPClient() *http.Client {
	if h.PeerHTTPClient != nil {
		return h.PeerHTTPClient
	}
	return peer.NewHTTPClient(0, false)
}

func (h *Handler) peerAssetClient() *http.Client {
	if h.PeerAssetClient != nil {
		return h.PeerAssetClient
	}
	return peer.NewHTTPClient(0, true)
}

func peerInviteStatus(inv db.PeerInvite, now time.Time) string {
	if inv.RevokedAt.Valid {
		return "revoked"
	}
	if inv.RedeemedAt.Valid {
		return "redeemed"
	}
	if !inv.ExpiresAt.Valid || !inv.ExpiresAt.Time.After(now) {
		return "expired"
	}
	return "pending"
}

func peerInviteToResponse(inv db.PeerInvite, pairingCode string) PeerInviteResponse {
	resp := PeerInviteResponse{
		ID:           uuidToString(inv.ID),
		WorkspaceID:  uuidToString(inv.WorkspaceID),
		InviteeEmail: inv.InviteeEmail,
		Role:         inv.Role,
		AccessMode:   inv.AccessMode,
		Status:       peerInviteStatus(inv, time.Now()),
		PairingCode:  pairingCode,
		ExpiresAt:    timestampToString(inv.ExpiresAt),
		CreatedAt:    timestampToString(inv.CreatedAt),
	}
	if inv.RedeemedAt.Valid {
		s := timestampToString(inv.RedeemedAt)
		resp.RedeemedAt = &s
	}
	if inv.RevokedAt.Valid {
		s := timestampToString(inv.RevokedAt)
		resp.RevokedAt = &s
	}
	return resp
}

func peerGrantToResponse(g db.PeerGrant) PeerGrantResponse {
	resp := PeerGrantResponse{
		ID:               uuidToString(g.ID),
		WorkspaceID:      uuidToString(g.WorkspaceID),
		UserID:           uuidToString(g.UserID),
		InviteeEmail:     g.InviteeEmail,
		PeerInstanceName: g.PeerInstanceName,
		Role:             g.Role,
		AccessMode:       g.AccessMode,
		TokenPrefix:      g.TokenPrefix,
		CreatedAt:        timestampToString(g.CreatedAt),
	}
	if g.LastUsedAt.Valid {
		s := timestampToString(g.LastUsedAt)
		resp.LastUsedAt = &s
	}
	if g.RevokedAt.Valid {
		s := timestampToString(g.RevokedAt)
		resp.RevokedAt = &s
	}
	return resp
}

func rewriteMountAvatarURL(m db.PeerWorkspaceMount) *string {
	if !m.RemoteAvatarUrl.Valid || strings.TrimSpace(m.RemoteAvatarUrl.String) == "" {
		return nil
	}
	rewritten := peer.RewriteAssetURLsInString(m.RemoteAvatarUrl.String, uuidToString(m.ID), m.RemoteServerUrl)
	return &rewritten
}

func peerMountToResponse(m db.PeerWorkspaceMount) PeerMountResponse {
	return PeerMountResponse{
		ID:                  uuidToString(m.ID),
		RemoteServerURL:     m.RemoteServerUrl,
		RemoteWorkspaceID:   uuidToString(m.RemoteWorkspaceID),
		RemoteWorkspaceSlug: m.RemoteWorkspaceSlug,
		LocalSlug:           m.LocalSlug,
		RemoteWorkspaceName: m.RemoteWorkspaceName,
		RemoteIssuePrefix:   m.RemoteIssuePrefix,
		RemoteDescription:   textToPtr(m.RemoteDescription),
		RemoteAvatarURL:     rewriteMountAvatarURL(m),
		Role:                m.Role,
		AccessMode:          m.AccessMode,
		AllowAgentRead:      m.AllowAgentRead,
		Status:              m.Status,
		LastError:           textToPtr(m.LastError),
		CreatedAt:           timestampToString(m.CreatedAt),
		UpdatedAt:           timestampToString(m.UpdatedAt),
	}
}

func peerMountToWorkspaceResponse(m db.PeerWorkspaceMount) WorkspaceResponse {
	return WorkspaceResponse{
		ID:             uuidToString(m.RemoteWorkspaceID),
		Name:           m.RemoteWorkspaceName,
		Slug:           m.LocalSlug,
		Description:    textToPtr(m.RemoteDescription),
		Settings:       map[string]any{},
		Repos:          []any{},
		IssuePrefix:    m.RemoteIssuePrefix,
		AvatarURL:      rewriteMountAvatarURL(m),
		CreatedAt:      timestampToString(m.CreatedAt),
		UpdatedAt:      timestampToString(m.UpdatedAt),
		IsPeer:         true,
		PeerMountID:    uuidToString(m.ID),
		PeerOrigin:     m.RemoteServerUrl,
		PeerRole:       m.Role,
		PeerAccessMode: m.AccessMode,
		PeerStatus:     m.Status,
		AllowAgentRead: m.AllowAgentRead,
	}
}

func (h *Handler) hostReachableURL(r *http.Request) string {
	if u := strings.TrimRight(strings.TrimSpace(h.cfg.PublicURL), "/"); u != "" {
		return u
	}
	if r != nil && strings.TrimSpace(r.Host) != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return strings.TrimRight(strings.TrimSpace(h.cfg.AppURL), "/")
}

func isValidPeerEmail(email string) bool {
	at := strings.IndexByte(email, '@')
	if at <= 0 || at >= len(email)-1 {
		return false
	}
	if strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	return strings.Contains(email[at+1:], ".") || strings.EqualFold(email[at+1:], "localhost")
}

// CreatePeerInvite — POST /api/workspaces/{id}/peer/invites
func (h *Handler) CreatePeerInvite(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	wsIDStr := workspaceIDFromURL(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, wsIDStr, "workspace id")
	if !ok {
		return
	}

	var req struct {
		InviteeEmail   string `json:"invitee_email"`
		Role           string `json:"role"`
		AccessMode     string `json:"access_mode"`
		ExpiresInHours int    `json:"expires_in_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.InviteeEmail))
	if !isValidPeerEmail(email) {
		writeError(w, http.StatusBadRequest, "valid invitee_email is required")
		return
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = "member"
	}
	if role != "member" && role != "guest" {
		writeError(w, http.StatusBadRequest, "role must be member or guest")
		return
	}
	accessMode := strings.TrimSpace(req.AccessMode)
	if accessMode == "" {
		accessMode = "read_write"
	}
	if accessMode != "read_write" && accessMode != "read_only" {
		writeError(w, http.StatusBadRequest, "access_mode must be read_write or read_only")
		return
	}
	expiresHours := req.ExpiresInHours
	if expiresHours == 0 {
		expiresHours = defaultPeerInviteExpiresHours
	}
	if expiresHours < 1 || expiresHours > maxPeerInviteExpiresHours {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("expires_in_hours must be between 1 and %d", maxPeerInviteExpiresHours))
		return
	}

	oneTimeCode, err := peer.GenerateOneTimeCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate pairing code")
		return
	}
	pairingCode, err := peer.EncodePairingCode(h.hostReachableURL(r), oneTimeCode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode pairing code")
		return
	}

	expiresAt := time.Now().UTC().Add(time.Duration(expiresHours) * time.Hour)
	inv, err := h.Queries.CreatePeerInvite(r.Context(), db.CreatePeerInviteParams{
		WorkspaceID:  wsUUID,
		CreatedBy:    parseUUID(userID),
		InviteeEmail: email,
		Role:         role,
		AccessMode:   accessMode,
		CodeHash:     auth.HashToken(oneTimeCode),
		ExpiresAt:    pgtype.Timestamptz{Time: expiresAt, Valid: true},
	})
	if err != nil {
		slog.Error("peer: create invite failed", "workspace_id", wsIDStr, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create peer invite")
		return
	}

	writeJSON(w, http.StatusCreated, peerInviteToResponse(inv, pairingCode))
}

// ListPeerInvites — GET /api/workspaces/{id}/peer/invites
func (h *Handler) ListPeerInvites(w http.ResponseWriter, r *http.Request) {
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceIDFromURL(r, "id"), "workspace id")
	if !ok {
		return
	}
	rows, err := h.Queries.ListPeerInvitesByWorkspace(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list peer invites")
		return
	}
	out := make([]PeerInviteResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, peerInviteToResponse(row, ""))
	}
	writeJSON(w, http.StatusOK, out)
}

// RevokePeerInvite — DELETE /api/workspaces/{id}/peer/invites/{inviteId}
func (h *Handler) RevokePeerInvite(w http.ResponseWriter, r *http.Request) {
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceIDFromURL(r, "id"), "workspace id")
	if !ok {
		return
	}
	inviteUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "inviteId"), "invite id")
	if !ok {
		return
	}

	existing, err := h.Queries.GetPeerInviteByWorkspaceAndID(r.Context(), db.GetPeerInviteByWorkspaceAndIDParams{
		ID:          inviteUUID,
		WorkspaceID: wsUUID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "peer invite not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load peer invite")
		return
	}
	if existing.RevokedAt.Valid {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if existing.RedeemedAt.Valid {
		writeError(w, http.StatusConflict, "peer invite has already been redeemed")
		return
	}

	if _, err := h.Queries.RevokePeerInvite(r.Context(), db.RevokePeerInviteParams{
		ID:          inviteUUID,
		WorkspaceID: wsUUID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, "peer invite can no longer be revoked")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke peer invite")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListPeerGrants — GET /api/workspaces/{id}/peer/grants
func (h *Handler) ListPeerGrants(w http.ResponseWriter, r *http.Request) {
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceIDFromURL(r, "id"), "workspace id")
	if !ok {
		return
	}
	rows, err := h.Queries.ListPeerGrantsByWorkspace(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list peer grants")
		return
	}
	out := make([]PeerGrantResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, peerGrantToResponse(row))
	}
	writeJSON(w, http.StatusOK, out)
}

// RevokePeerGrant — DELETE /api/workspaces/{id}/peer/grants/{grantId}
func (h *Handler) RevokePeerGrant(w http.ResponseWriter, r *http.Request) {
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceIDFromURL(r, "id"), "workspace id")
	if !ok {
		return
	}
	grantUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "grantId"), "grant id")
	if !ok {
		return
	}
	revokedID, err := h.Queries.RevokePeerGrant(r.Context(), db.RevokePeerGrantParams{
		ID:          grantUUID,
		WorkspaceID: wsUUID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "peer grant not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke peer grant")
		return
	}
	if h.Hub != nil {
		h.Hub.DisconnectPeerGrant(uuidToString(revokedID))
	}
	w.WriteHeader(http.StatusNoContent)
}

// RedeemPeerInvite — POST /api/peer/pair/redeem (public, code-authenticated)
func (h *Handler) RedeemPeerInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code             string `json:"code"`
		PeerInstanceName string `json:"peer_instance_name"`
		RequesterEmail   string `json:"requester_email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		writeError(w, http.StatusBadRequest, "code is required")
		return
	}
	codeHash := auth.HashToken(code)

	if h.TxStarter == nil {
		writeError(w, http.StatusInternalServerError, "transactions unavailable")
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to begin transaction")
		return
	}
	defer tx.Rollback(r.Context())
	qtx := h.Queries.WithTx(tx)

	invite, err := qtx.RedeemPeerInviteByCodeHash(r.Context(), codeHash)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, lookupErr := qtx.GetPeerInviteByCodeHash(r.Context(), codeHash)
		if errors.Is(lookupErr, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "invalid pairing code")
			return
		}
		if lookupErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to inspect pairing code")
			return
		}
		switch {
		case existing.RevokedAt.Valid:
			writeError(w, http.StatusGone, "pairing code has been revoked")
		case existing.RedeemedAt.Valid:
			writeError(w, http.StatusConflict, "pairing code has already been redeemed")
		default:
			writeError(w, http.StatusGone, "pairing code has expired")
		}
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to redeem pairing code")
		return
	}

	if reqEmail := strings.ToLower(strings.TrimSpace(req.RequesterEmail)); reqEmail != "" && !strings.EqualFold(reqEmail, invite.InviteeEmail) {
		writeError(w, http.StatusForbidden, "pairing code email does not match requester")
		return
	}

	// Find or create the invited user on the host instance.
	user, err := qtx.GetUserByEmail(r.Context(), invite.InviteeEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		displayName := invite.InviteeEmail
		if idx := strings.IndexByte(displayName, '@'); idx > 0 {
			displayName = displayName[:idx]
		}
		user, err = qtx.CreateUser(r.Context(), db.CreateUserParams{
			Name:  displayName,
			Email: invite.InviteeEmail,
		})
	}
	if err != nil {
		slog.Error("peer: resolve or create invitee user failed", "email", invite.InviteeEmail, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to resolve invitee user")
		return
	}

	// Ensure workspace membership exists without downgrading an existing member.
	if _, err := qtx.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID:      user.ID,
		WorkspaceID: invite.WorkspaceID,
	}); errors.Is(err, pgx.ErrNoRows) {
		if _, mErr := qtx.CreateMember(r.Context(), db.CreateMemberParams{
			WorkspaceID: invite.WorkspaceID,
			UserID:      user.ID,
			Role:        invite.Role,
		}); mErr != nil {
			slog.Error("peer: create workspace member failed", "workspace_id", uuidToString(invite.WorkspaceID), "error", mErr)
			writeError(w, http.StatusInternalServerError, "failed to grant workspace membership")
			return
		}
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify workspace membership")
		return
	}

	ws, err := qtx.GetWorkspace(r.Context(), invite.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}

	peerToken, err := auth.GeneratePeerToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate peer token")
		return
	}
	tokenPrefix := peerToken
	if len(tokenPrefix) > 12 {
		tokenPrefix = tokenPrefix[:12]
	}

	grant, err := qtx.CreatePeerGrant(r.Context(), db.CreatePeerGrantParams{
		WorkspaceID:      invite.WorkspaceID,
		InviteID:         invite.ID,
		UserID:           user.ID,
		InviteeEmail:     invite.InviteeEmail,
		PeerInstanceName: strings.TrimSpace(req.PeerInstanceName),
		Role:             invite.Role,
		AccessMode:       invite.AccessMode,
		TokenHash:        auth.HashToken(peerToken),
		TokenPrefix:      tokenPrefix,
	})
	if err != nil {
		slog.Error("peer: create grant failed", "workspace_id", uuidToString(invite.WorkspaceID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to issue peer grant")
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit peer pairing")
		return
	}

	writeJSON(w, http.StatusOK, peerRedeemResponse{
		PeerToken: peerToken,
		GrantID:   uuidToString(grant.ID),
		Workspace: peerRedeemWorkspaceInfo{
			ID:          uuidToString(ws.ID),
			Name:        ws.Name,
			Slug:        ws.Slug,
			Description: textToPtr(ws.Description),
			IssuePrefix: ws.IssuePrefix,
			AvatarURL:   h.resolveAvatarURLPtr(textToPtr(ws.AvatarUrl)),
		},
		RemoteUserID: uuidToString(user.ID),
		Role:         grant.Role,
		AccessMode:   grant.AccessMode,
	})
}

// RevokeSelfPeerGrant — POST /api/peer/grants/revoke-self (Bearer mpt_)
func (h *Handler) RevokeSelfPeerGrant(w http.ResponseWriter, r *http.Request) {
	authHeader := r.Header.Get("Authorization")
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == authHeader || !strings.HasPrefix(token, auth.PeerTokenPrefix) {
		writeError(w, http.StatusUnauthorized, "peer token required")
		return
	}
	revokedID, err := h.Queries.RevokePeerGrantByTokenHash(r.Context(), auth.HashToken(token))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusUnauthorized, "invalid peer token")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke peer grant")
		return
	}
	if h.Hub != nil {
		h.Hub.DisconnectPeerGrant(uuidToString(revokedID))
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListPeerMounts — GET /api/peer/mounts
func (h *Handler) ListPeerMounts(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	rows, err := h.Queries.ListPeerWorkspaceMountsByUser(r.Context(), parseUUID(userID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list peer mounts")
		return
	}
	out := make([]PeerMountResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, peerMountToResponse(row))
	}
	writeJSON(w, http.StatusOK, out)
}

// ConnectPeerMount — POST /api/peer/mounts/connect
func (h *Handler) ConnectPeerMount(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if h.PeerSecretBox == nil {
		writeError(w, http.StatusServiceUnavailable, "peer sharing encryption key is not configured")
		return
	}

	var req struct {
		PairingCode    string `json:"pairing_code"`
		LocalSlug      string `json:"local_slug"`
		AllowAgentRead bool   `json:"allow_agent_read"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	payload, err := peer.DecodePairingCode(req.PairingCode)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if peer.IsSelfURL(payload.URL, h.cfg.PublicURL, r.Host) {
		writeError(w, http.StatusBadRequest, "cannot connect a Multica instance to itself")
		return
	}

	userUUID := parseUUID(userID)
	requestedSlug := strings.ToLower(strings.TrimSpace(req.LocalSlug))
	if requestedSlug != "" {
		if !workspaceSlugPattern.MatchString(requestedSlug) || isReservedSlug(requestedSlug) {
			writeError(w, http.StatusBadRequest, "invalid local_slug")
			return
		}
		taken, slugErr := h.isPeerSlugTaken(r.Context(), userUUID, requestedSlug, pgtype.UUID{})
		if slugErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to validate local_slug")
			return
		}
		if taken {
			writeError(w, http.StatusConflict, "local_slug is already in use")
			return
		}
	}

	var requesterEmail string
	if u, uErr := h.Queries.GetUser(r.Context(), userUUID); uErr == nil {
		requesterEmail = u.Email
	}

	redeemBody, _ := json.Marshal(map[string]string{
		"code":               payload.Code,
		"peer_instance_name": h.hostReachableURL(r),
		"requester_email":    requesterEmail,
	})
	redeemCtx, cancel := context.WithTimeout(r.Context(), peerRedeemTimeout)
	defer cancel()

	redeemReq, err := http.NewRequestWithContext(redeemCtx, http.MethodPost, payload.URL+"/api/peer/pair/redeem", bytes.NewReader(redeemBody))
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to prepare peer redeem request")
		return
	}
	redeemReq.Header.Set("Content-Type", "application/json")
	redeemReq.Header.Set(peer.PeerHopHeader, "1")

	redeemHTTPResp, err := h.peerHTTPClient().Do(redeemReq)
	if err != nil {
		slog.Warn("peer: redeem request failed", "remote_url", payload.URL, "error", err)
		writeError(w, http.StatusBadGateway, "failed to reach remote peer instance")
		return
	}
	defer redeemHTTPResp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(redeemHTTPResp.Body, 1<<20))
	if redeemHTTPResp.StatusCode != http.StatusOK {
		var remoteErr struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBytes, &remoteErr)
		msg := remoteErr.Error
		if msg == "" {
			msg = fmt.Sprintf("remote peer rejected pairing (%d)", redeemHTTPResp.StatusCode)
		}
		status := redeemHTTPResp.StatusCode
		if status < 400 || status >= 500 {
			status = http.StatusBadGateway
		}
		writeError(w, status, msg)
		return
	}

	var redeemed peerRedeemResponse
	if err := json.Unmarshal(respBytes, &redeemed); err != nil ||
		!strings.HasPrefix(redeemed.PeerToken, auth.PeerTokenPrefix) ||
		redeemed.Workspace.ID == "" ||
		redeemed.Workspace.Slug == "" {
		writeError(w, http.StatusBadGateway, "invalid response from remote peer instance")
		return
	}
	remoteWSUUID, err := util.ParseUUID(redeemed.Workspace.ID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "invalid remote workspace id")
		return
	}
	remoteUserUUID, err := util.ParseUUID(redeemed.RemoteUserID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "invalid remote user id")
		return
	}
	var remoteGrantUUID pgtype.UUID
	if redeemed.GrantID != "" {
		if parsed, gErr := util.ParseUUID(redeemed.GrantID); gErr == nil {
			remoteGrantUUID = parsed
		}
	}

	// Check whether we are reconnecting an existing mount for the same remote workspace.
	var existingMountID pgtype.UUID
	if existing, lookupErr := h.Queries.GetPeerWorkspaceMountByUserAndRemoteWorkspaceID(r.Context(), db.GetPeerWorkspaceMountByUserAndRemoteWorkspaceIDParams{
		UserID:            userUUID,
		RemoteWorkspaceID: remoteWSUUID,
	}); lookupErr == nil && existing.RemoteServerUrl == payload.URL {
		existingMountID = existing.ID
	}

	localSlug := requestedSlug
	if localSlug == "" {
		picked, pickErr := h.pickAvailablePeerSlug(r.Context(), userUUID, redeemed.Workspace.Slug, existingMountID)
		if pickErr != nil {
			writeError(w, http.StatusConflict, pickErr.Error())
			return
		}
		localSlug = picked
	}

	sealedToken, err := h.PeerSecretBox.Seal([]byte(redeemed.PeerToken))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encrypt peer token")
		return
	}

	var desc, avatar pgtype.Text
	if redeemed.Workspace.Description != nil {
		desc = pgtype.Text{String: *redeemed.Workspace.Description, Valid: true}
	}
	if redeemed.Workspace.AvatarURL != nil {
		avatar = pgtype.Text{String: *redeemed.Workspace.AvatarURL, Valid: true}
	}

	role := redeemed.Role
	if role != "member" && role != "guest" {
		role = "member"
	}
	accessMode := redeemed.AccessMode
	if accessMode != "read_write" && accessMode != "read_only" {
		accessMode = "read_write"
	}

	mount, err := h.Queries.UpsertPeerWorkspaceMount(r.Context(), db.UpsertPeerWorkspaceMountParams{
		UserID:              userUUID,
		RemoteServerUrl:     payload.URL,
		RemoteWorkspaceID:   remoteWSUUID,
		RemoteWorkspaceSlug: redeemed.Workspace.Slug,
		LocalSlug:           localSlug,
		RemoteWorkspaceName: redeemed.Workspace.Name,
		RemoteIssuePrefix:   redeemed.Workspace.IssuePrefix,
		RemoteDescription:   desc,
		RemoteAvatarUrl:     avatar,
		RemoteUserID:        remoteUserUUID,
		RemoteGrantID:       remoteGrantUUID,
		Role:                role,
		AccessMode:          accessMode,
		EncryptedToken:      sealedToken,
		AllowAgentRead:      req.AllowAgentRead,
	})
	if err != nil {
		slog.Error("peer: upsert mount failed", "user_id", userID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save peer mount")
		return
	}

	writeJSON(w, http.StatusCreated, peerMountToResponse(mount))
}

// UpdatePeerMount — PATCH /api/peer/mounts/{mountId}
func (h *Handler) UpdatePeerMount(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	mountUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "mountId"), "mount id")
	if !ok {
		return
	}
	userUUID := parseUUID(userID)

	existing, err := h.Queries.GetPeerWorkspaceMountByID(r.Context(), db.GetPeerWorkspaceMountByIDParams{
		ID:     mountUUID,
		UserID: userUUID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "peer mount not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load peer mount")
		return
	}

	var req struct {
		AllowAgentRead *bool   `json:"allow_agent_read"`
		LocalSlug      *string `json:"local_slug"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	params := db.UpdatePeerWorkspaceMountParams{
		ID:     mountUUID,
		UserID: userUUID,
	}
	if req.AllowAgentRead != nil {
		params.AllowAgentRead = pgtype.Bool{Bool: *req.AllowAgentRead, Valid: true}
	}
	if req.LocalSlug != nil {
		slug := strings.ToLower(strings.TrimSpace(*req.LocalSlug))
		if !workspaceSlugPattern.MatchString(slug) || isReservedSlug(slug) {
			writeError(w, http.StatusBadRequest, "invalid local_slug")
			return
		}
		if slug != existing.LocalSlug {
			taken, slugErr := h.isPeerSlugTaken(r.Context(), userUUID, slug, mountUUID)
			if slugErr != nil {
				writeError(w, http.StatusInternalServerError, "failed to validate local_slug")
				return
			}
			if taken {
				writeError(w, http.StatusConflict, "local_slug is already in use")
				return
			}
		}
		params.LocalSlug = pgtype.Text{String: slug, Valid: true}
	}

	updated, err := h.Queries.UpdatePeerWorkspaceMount(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update peer mount")
		return
	}
	writeJSON(w, http.StatusOK, peerMountToResponse(updated))
}

// DeletePeerMount — DELETE /api/peer/mounts/{mountId}
func (h *Handler) DeletePeerMount(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	mountUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "mountId"), "mount id")
	if !ok {
		return
	}
	mount, err := h.Queries.DeletePeerWorkspaceMount(r.Context(), db.DeletePeerWorkspaceMountParams{
		ID:     mountUUID,
		UserID: parseUUID(userID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "peer mount not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete peer mount")
		return
	}

	// Best-effort notify host to revoke its grant asynchronously so an
	// unreachable peer cannot stall unmounting for peerRevokeNotifyTimeout.
	if h.PeerSecretBox != nil {
		if plainToken, decErr := h.PeerSecretBox.Open(mount.EncryptedToken); decErr == nil {
			go h.notifyRemoteRevokeSelf(mount.RemoteServerUrl, string(plainToken))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) notifyRemoteRevokeSelf(remoteURL, peerToken string) {
	ctx, cancel := context.WithTimeout(context.Background(), peerRevokeNotifyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(remoteURL, "/")+"/api/peer/grants/revoke-self", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+peerToken)
	req.Header.Set(peer.PeerHopHeader, "1")
	resp, err := h.peerHTTPClient().Do(req)
	if err != nil {
		slog.Debug("peer: best-effort revoke-self failed", "remote_url", remoteURL, "error", err)
		return
	}
	resp.Body.Close()
}

func (h *Handler) isPeerSlugTaken(ctx context.Context, userID pgtype.UUID, slug string, ignoreMountID pgtype.UUID) (bool, error) {
	if _, err := h.Queries.GetWorkspaceBySlug(ctx, slug); err == nil {
		return true, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	existing, err := h.Queries.GetPeerWorkspaceMountByUserAndLocalSlug(ctx, db.GetPeerWorkspaceMountByUserAndLocalSlugParams{
		UserID:    userID,
		LocalSlug: slug,
	})
	if err == nil {
		if ignoreMountID.Valid && existing.ID == ignoreMountID {
			return false, nil
		}
		return true, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func (h *Handler) pickAvailablePeerSlug(ctx context.Context, userID pgtype.UUID, remoteSlug string, ignoreMountID pgtype.UUID) (string, error) {
	base := strings.ToLower(strings.TrimSpace(remoteSlug))
	if !workspaceSlugPattern.MatchString(base) {
		base = "peer-lab"
	}
	candidates := make([]string, 0, 101)
	candidates = append(candidates, base, base+"-peer")
	for i := 2; i <= 99; i++ {
		candidates = append(candidates, fmt.Sprintf("%s-peer-%d", base, i))
	}
	for _, cand := range candidates {
		if isReservedSlug(cand) {
			continue
		}
		taken, err := h.isPeerSlugTaken(ctx, userID, cand, ignoreMountID)
		if err != nil {
			return "", err
		}
		if !taken {
			return cand, nil
		}
	}
	return "", errors.New("could not find an available local_slug")
}

// RejectWorkspaceBoundPAT refuses workspace-scoped personal access tokens
// (MUL-10994) on account-level peer mount endpoints.
func RejectWorkspaceBoundPAT(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pat, ok := middleware.PersonalAccessTokenFromContext(r.Context()); ok && pat.WorkspaceID != "" {
			writeError(w, http.StatusForbidden, "workspace-scoped tokens cannot access peer workspaces")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// PeerProxyMiddleware intercepts workspace-scoped HTTP requests targeting one
// of the authenticated user's mounted peer workspaces and transparently reverse-
// proxies them to the remote host instance.
func (h *Handler) PeerProxyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Short-circuit immediately when peer sharing is disabled so local
		// traffic pays zero extra DB queries.
		if h.PeerSecretBox == nil {
			next.ServeHTTP(w, r)
			return
		}
		// An mpt_ peer token is always bound to a local workspace on the host
		// that issued it (enforced by Auth); never cascade-proxy it further.
		if r.Header.Get("X-Actor-Source") == "peer_token" {
			next.ServeHTTP(w, r)
			return
		}
		userID := r.Header.Get("X-User-ID")
		if userID == "" {
			next.ServeHTTP(w, r)
			return
		}
		userUUID, err := util.ParseUUID(userID)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}

		mount, matched := h.matchPeerMountForRequest(r.Context(), userUUID, r)
		if !matched {
			next.ServeHTTP(w, r)
			return
		}

		if r.Header.Get(peer.PeerHopHeader) != "" {
			writeError(w, http.StatusBadRequest, "peer proxy loop detected")
			return
		}
		if r.Header.Get("X-Actor-Source") == "task_token" {
			writeError(w, http.StatusForbidden, "task tokens cannot access peer workspaces through proxy")
			return
		}
		if pat, ok := middleware.PersonalAccessTokenFromContext(r.Context()); ok && pat.WorkspaceID != "" {
			writeError(w, http.StatusForbidden, "workspace-scoped tokens cannot access peer workspaces")
			return
		}
		target, ok := h.buildProxyTarget(w, mount, isExactWorkspaceGet(r))
		if !ok {
			return
		}
		peer.ProxyHTTP(h.peerHTTPClient(), w, r, target)
	})
}

func isExactWorkspaceGet(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	const prefix = "/api/workspaces/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		return false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/")
	return rest != "" && !strings.Contains(rest, "/")
}

func (h *Handler) matchPeerMountForRequest(ctx context.Context, userUUID pgtype.UUID, r *http.Request) (db.PeerWorkspaceMount, bool) {
	// 1. Path selector /api/workspaces/{id}[/...] takes precedence because
	// frontend sends X-Workspace-Slug globally alongside URL workspace IDs.
	const wsPrefix = "/api/workspaces/"
	if strings.HasPrefix(r.URL.Path, wsPrefix) {
		rest := strings.TrimPrefix(r.URL.Path, wsPrefix)
		seg := rest
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			seg = rest[:idx]
		}
		if seg != "" {
			if wsUUID, err := util.ParseUUID(seg); err == nil {
				if m, err := h.Queries.GetPeerWorkspaceMountByUserAndRemoteWorkspaceID(ctx, db.GetPeerWorkspaceMountByUserAndRemoteWorkspaceIDParams{
					UserID:            userUUID,
					RemoteWorkspaceID: wsUUID,
				}); err == nil {
					return m, true
				}
			}
			// URL targets an explicit local workspace ID; do not fall through
			// to a global X-Workspace-Slug header.
			return db.PeerWorkspaceMount{}, false
		}
	}

	// 2. Slug selectors (query then header, matching middleware.resolveWorkspaceUUID).
	for _, slug := range []string{r.URL.Query().Get("workspace_slug"), r.Header.Get("X-Workspace-Slug")} {
		slug = strings.TrimSpace(slug)
		if slug == "" {
			continue
		}
		if m, err := h.Queries.GetPeerWorkspaceMountByUserAndLocalSlug(ctx, db.GetPeerWorkspaceMountByUserAndLocalSlugParams{
			UserID:    userUUID,
			LocalSlug: slug,
		}); err == nil {
			return m, true
		}
		return db.PeerWorkspaceMount{}, false
	}

	// 3. UUID selectors (query then header).
	for _, idStr := range []string{r.URL.Query().Get("workspace_id"), r.Header.Get("X-Workspace-ID")} {
		idStr = strings.TrimSpace(idStr)
		if idStr == "" {
			continue
		}
		wsUUID, err := util.ParseUUID(idStr)
		if err != nil {
			return db.PeerWorkspaceMount{}, false
		}
		if m, err := h.Queries.GetPeerWorkspaceMountByUserAndRemoteWorkspaceID(ctx, db.GetPeerWorkspaceMountByUserAndRemoteWorkspaceIDParams{
			UserID:            userUUID,
			RemoteWorkspaceID: wsUUID,
		}); err == nil {
			return m, true
		}
		return db.PeerWorkspaceMount{}, false
	}
	return db.PeerWorkspaceMount{}, false
}

func (h *Handler) buildProxyTarget(w http.ResponseWriter, mount db.PeerWorkspaceMount, rewriteWorkspaceObj bool) (peer.ProxyTarget, bool) {
	if h.PeerSecretBox == nil {
		writeError(w, http.StatusServiceUnavailable, "peer sharing encryption key is not configured")
		return peer.ProxyTarget{}, false
	}
	plainToken, err := h.PeerSecretBox.Open(mount.EncryptedToken)
	if err != nil {
		slog.Error("peer: failed to decrypt mount token", "mount_id", uuidToString(mount.ID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to decrypt peer credentials")
		return peer.ProxyTarget{}, false
	}
	return h.makeProxyTarget(mount, string(plainToken), rewriteWorkspaceObj), true
}

func (h *Handler) makeProxyTarget(mount db.PeerWorkspaceMount, plainToken string, rewriteWorkspaceObj bool) peer.ProxyTarget {
	mountID := mount.ID
	userID := mount.UserID
	return peer.ProxyTarget{
		MountID:                uuidToString(mount.ID),
		RemoteServerURL:        mount.RemoteServerUrl,
		RemoteWorkspaceID:      uuidToString(mount.RemoteWorkspaceID),
		RemoteWorkspaceSlug:    mount.RemoteWorkspaceSlug,
		LocalSlug:              mount.LocalSlug,
		Role:                   mount.Role,
		AccessMode:             mount.AccessMode,
		Status:                 mount.Status,
		AllowAgentRead:         mount.AllowAgentRead,
		PeerToken:              plainToken,
		AssetCSP:               attachmentPreviewCSPHeader(h.cfg.AttachmentFrameAncestors),
		RewriteWorkspaceObject: rewriteWorkspaceObj,
		OnStatus: func(status, lastErr string) {
			var errText pgtype.Text
			if lastErr != "" {
				errText = pgtype.Text{String: lastErr, Valid: true}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := h.Queries.UpdatePeerWorkspaceMountStatus(ctx, db.UpdatePeerWorkspaceMountStatusParams{
				ID:        mountID,
				UserID:    userID,
				Status:    status,
				LastError: errText,
			}); err != nil {
				slog.Warn("peer: failed to update mount status", "mount_id", uuidToString(mountID), "status", status, "error", err)
			}
		},
	}
}

// ProxyPeerAsset — GET /api/peer/mounts/{mountId}/assets/*
func (h *Handler) ProxyPeerAsset(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if r.Header.Get(peer.PeerHopHeader) != "" {
		writeError(w, http.StatusBadRequest, "peer proxy loop detected")
		return
	}
	mountUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "mountId"), "mount id")
	if !ok {
		return
	}
	mount, err := h.Queries.GetPeerWorkspaceMountByID(r.Context(), db.GetPeerWorkspaceMountByIDParams{
		ID:     mountUUID,
		UserID: parseUUID(userID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "peer mount not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load peer mount")
		return
	}

	target, ok := h.buildProxyTarget(w, mount, false)
	if !ok {
		return
	}
	subpath := chi.URLParam(r, "*")
	peer.ProxyAsset(h.peerAssetClient(), w, r, subpath, target)
}

// TryProxyPeerWebSocket checks whether an incoming /ws upgrade targets one of
// the local user's mounted peer workspaces. Returns true if the request was
// completely handled (either proxied or rejected with a peer error); false
// means the caller should proceed with local realtime.HandleWebSocket.
func (h *Handler) TryProxyPeerWebSocket(w http.ResponseWriter, r *http.Request, pr realtime.PATResolver) bool {
	if h.PeerSecretBox == nil {
		return false
	}
	slug := strings.TrimSpace(r.URL.Query().Get("workspace_slug"))
	wsID := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
	if slug == "" && wsID == "" {
		return false
	}

	// Case 1: Cookie-authenticated browser session.
	if cookie, err := r.Cookie(auth.AuthCookieName); err == nil && cookie.Value != "" {
		uid, errMsg := realtime.AuthenticateLocalToken(cookie.Value, pr, r.Context())
		if errMsg != "" {
			return false
		}
		mount, ok := h.lookupPeerMountBySelector(r.Context(), uid, slug, wsID)
		if !ok {
			return false
		}
		if r.Header.Get(peer.PeerHopHeader) != "" {
			writeError(w, http.StatusBadRequest, "peer proxy loop detected")
			return true
		}
		plainToken, decErr := h.PeerSecretBox.Open(mount.EncryptedToken)
		if decErr != nil {
			writeError(w, http.StatusInternalServerError, "failed to decrypt peer credentials")
			return true
		}
		conn, upgErr := realtime.Upgrade(w, r)
		if upgErr != nil {
			slog.Error("peer ws: upgrade failed", "error", upgErr)
			return true
		}
		peer.ProxyWebSocket(r.Context(), conn, false, h.makeProxyTarget(mount, string(plainToken), false))
		return true
	}

	// Case 2: Non-cookie (first-message auth) client. Only intercept if the
	// selector does NOT resolve to a local workspace so normal local WS traffic
	// pays zero overhead.
	if h.localWorkspaceExists(r.Context(), slug, wsID) {
		return false
	}

	// Anti-loop check for inbound hop connections targeting non-local WS.
	if r.Header.Get(peer.PeerHopHeader) != "" {
		writeError(w, http.StatusBadRequest, "peer proxy loop detected")
		return true
	}

	conn, upgErr := realtime.Upgrade(w, r)
	if upgErr != nil {
		slog.Error("peer ws: upgrade failed", "error", upgErr)
		return true
	}

	tokenStr, errMsg, closed := realtime.ReadFirstAuthToken(conn)
	if closed {
		return true
	}
	if errMsg != "" {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(errMsg))
		conn.Close()
		return true
	}
	uid, authErr := realtime.AuthenticateLocalToken(tokenStr, pr, r.Context())
	if authErr != "" {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(authErr))
		conn.Close()
		return true
	}
	mount, ok := h.lookupPeerMountBySelector(r.Context(), uid, slug, wsID)
	if !ok {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"error":"workspace not found"}`))
		conn.Close()
		return true
	}
	plainToken, decErr := h.PeerSecretBox.Open(mount.EncryptedToken)
	if decErr != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"error":"failed to decrypt peer credentials"}`))
		conn.Close()
		return true
	}
	peer.ProxyWebSocket(r.Context(), conn, true, h.makeProxyTarget(mount, string(plainToken), false))
	return true
}

func (h *Handler) localWorkspaceExists(ctx context.Context, slug, wsID string) bool {
	if slug != "" {
		if _, err := h.Queries.GetWorkspaceBySlug(ctx, slug); err == nil {
			return true
		}
	}
	if wsID != "" {
		if parsed, err := util.ParseUUID(wsID); err == nil {
			if _, err := h.Queries.GetWorkspace(ctx, parsed); err == nil {
				return true
			}
		}
	}
	return false
}

func (h *Handler) lookupPeerMountBySelector(ctx context.Context, userID, slug, wsID string) (db.PeerWorkspaceMount, bool) {
	userUUID, err := util.ParseUUID(userID)
	if err != nil {
		return db.PeerWorkspaceMount{}, false
	}
	if slug != "" {
		if m, err := h.Queries.GetPeerWorkspaceMountByUserAndLocalSlug(ctx, db.GetPeerWorkspaceMountByUserAndLocalSlugParams{
			UserID:    userUUID,
			LocalSlug: slug,
		}); err == nil {
			return m, true
		}
	}
	if wsID != "" {
		if wsUUID, err := util.ParseUUID(wsID); err == nil {
			if m, err := h.Queries.GetPeerWorkspaceMountByUserAndRemoteWorkspaceID(ctx, db.GetPeerWorkspaceMountByUserAndRemoteWorkspaceIDParams{
				UserID:            userUUID,
				RemoteWorkspaceID: wsUUID,
			}); err == nil {
				return m, true
			}
		}
	}
	return db.PeerWorkspaceMount{}, false
}
