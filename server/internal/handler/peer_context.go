package handler

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/peer"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// PeerContextWorkspaceResponse is the read-only peer lab summary returned by
// GET /api/peer/context/workspaces for agents (mat_) and human sessions.
type PeerContextWorkspaceResponse struct {
	Slug        string  `json:"slug"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Origin      string  `json:"origin"`
	Role        string  `json:"role"`
}

// authorizePeerContextActor enforces ownership of user-private peer mounts:
// human credentials are allowed; task tokens must pass requestRepresentsUser
// (live task originated by the same user on a runtime they still own); peer
// tokens and cloud PATs are always rejected.
func (h *Handler) authorizePeerContextActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return "", false
	}
	switch r.Header.Get("X-Actor-Source") {
	case "":
		if pat, ok := middleware.PersonalAccessTokenFromContext(r.Context()); ok && pat.WorkspaceID != "" {
			writeError(w, http.StatusForbidden, "workspace-scoped tokens cannot access peer context")
			return "", false
		}
		return userID, true
	case "task_token":
		wsUUID, err := util.ParseUUID(r.Header.Get("X-Workspace-ID"))
		if err != nil {
			writeError(w, http.StatusForbidden, "task token is not authorized to access peer workspaces")
			return "", false
		}
		allowed, err := h.requestRepresentsUser(r, userID, wsUUID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to verify task authorization")
			return "", false
		}
		if !allowed {
			writeError(w, http.StatusForbidden, "task token is not authorized to access peer workspaces")
			return "", false
		}
		return userID, true
	default:
		writeError(w, http.StatusForbidden, "credential type cannot access peer context")
		return "", false
	}
}

// ListPeerContextWorkspaces — GET /api/peer/context/workspaces
func (h *Handler) ListPeerContextWorkspaces(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.authorizePeerContextActor(w, r)
	if !ok {
		return
	}
	rows, err := h.Queries.ListAgentReadablePeerMountsByUser(r.Context(), parseUUID(userID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list peer workspaces")
		return
	}
	out := make([]PeerContextWorkspaceResponse, 0, len(rows))
	for _, m := range rows {
		out = append(out, PeerContextWorkspaceResponse{
			Slug:        m.LocalSlug,
			Name:        m.RemoteWorkspaceName,
			Description: textToPtr(m.RemoteDescription),
			Origin:      m.RemoteServerUrl,
			Role:        m.Role,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) resolveAgentReadablePeerTarget(w http.ResponseWriter, r *http.Request, rewriteWorkspaceObj bool) (peer.ProxyTarget, bool) {
	userID, ok := h.authorizePeerContextActor(w, r)
	if !ok {
		return peer.ProxyTarget{}, false
	}
	if r.Header.Get(peer.PeerHopHeader) != "" {
		writeError(w, http.StatusBadRequest, "peer proxy loop detected")
		return peer.ProxyTarget{}, false
	}
	slug := strings.TrimSpace(chi.URLParam(r, "slug"))
	if slug == "" {
		writeError(w, http.StatusBadRequest, "peer workspace slug is required")
		return peer.ProxyTarget{}, false
	}
	mount, err := h.Queries.GetPeerWorkspaceMountByUserAndLocalSlug(r.Context(), db.GetPeerWorkspaceMountByUserAndLocalSlugParams{
		UserID:    parseUUID(userID),
		LocalSlug: slug,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "peer workspace not found")
		return peer.ProxyTarget{}, false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load peer workspace")
		return peer.ProxyTarget{}, false
	}
	if !mount.AllowAgentRead {
		writeError(w, http.StatusForbidden, "agent read access is not enabled for this peer workspace")
		return peer.ProxyTarget{}, false
	}
	if mount.Status == "revoked" {
		writeError(w, http.StatusUnauthorized, "peer workspace connection has been revoked")
		return peer.ProxyTarget{}, false
	}
	return h.buildProxyTarget(w, mount, rewriteWorkspaceObj)
}

func safePeerPathSegment(w http.ResponseWriter, raw, name string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "/\\?#\x00") {
		writeError(w, http.StatusBadRequest, "invalid "+name)
		return "", false
	}
	return url.PathEscape(v), true
}

// GetPeerContextWorkspace — GET /api/peer/context/{slug}/workspace
func (h *Handler) GetPeerContextWorkspace(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, true)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/workspaces/"+url.PathEscape(target.RemoteWorkspaceID), "", target)
}

// ListPeerContextIssues — GET /api/peer/context/{slug}/issues
func (h *Handler) ListPeerContextIssues(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/issues", r.URL.RawQuery, target)
}

// SearchPeerContextIssues — GET /api/peer/context/{slug}/issues/search
func (h *Handler) SearchPeerContextIssues(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/issues/search", r.URL.RawQuery, target)
}

// GetPeerContextIssue — GET /api/peer/context/{slug}/issues/{issueId}
func (h *Handler) GetPeerContextIssue(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	issueID, ok := safePeerPathSegment(w, chi.URLParam(r, "issueId"), "issueId")
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/issues/"+issueID, r.URL.RawQuery, target)
}

// ListPeerContextIssueComments — GET /api/peer/context/{slug}/issues/{issueId}/comments
func (h *Handler) ListPeerContextIssueComments(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	issueID, ok := safePeerPathSegment(w, chi.URLParam(r, "issueId"), "issueId")
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/issues/"+issueID+"/comments", r.URL.RawQuery, target)
}

// ListPeerContextProjects — GET /api/peer/context/{slug}/projects
func (h *Handler) ListPeerContextProjects(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/projects", r.URL.RawQuery, target)
}

// GetPeerContextProject — GET /api/peer/context/{slug}/projects/{projectId}
func (h *Handler) GetPeerContextProject(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	projectID, ok := safePeerPathSegment(w, chi.URLParam(r, "projectId"), "projectId")
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/projects/"+projectID, r.URL.RawQuery, target)
}

func forceWorkspaceDocScopeQuery(rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		q = url.Values{}
	}
	q.Set("scope", docScopeWorkspace)
	return q.Encode()
}

// ListPeerContextDocs — GET /api/peer/context/{slug}/docs
func (h *Handler) ListPeerContextDocs(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/docs", forceWorkspaceDocScopeQuery(r.URL.RawQuery), target)
}

// SearchPeerContextDocs — GET /api/peer/context/{slug}/docs/search
func (h *Handler) SearchPeerContextDocs(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/docs/search", forceWorkspaceDocScopeQuery(r.URL.RawQuery), target)
}

// GetPeerContextDoc — GET /api/peer/context/{slug}/docs/{docId}
func (h *Handler) GetPeerContextDoc(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveAgentReadablePeerTarget(w, r, false)
	if !ok {
		return
	}
	docID, ok := safePeerPathSegment(w, chi.URLParam(r, "docId"), "docId")
	if !ok {
		return
	}
	target.RejectPrivateDoc = true
	peer.ProxyContextGET(h.peerHTTPClient(), w, r, "/api/docs/"+docID, forceWorkspaceDocScopeQuery(r.URL.RawQuery), target)
}
