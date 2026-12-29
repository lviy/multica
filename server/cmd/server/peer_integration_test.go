package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/peer"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

type stubPeerStorage struct {
	mu    sync.RWMutex
	files map[string][]byte
}

func newStubPeerStorage() *stubPeerStorage {
	return &stubPeerStorage{files: make(map[string][]byte)}
}

func (s *stubPeerStorage) Upload(_ context.Context, key string, data []byte, _ string, _ string) (string, error) {
	s.mu.Lock()
	s.files[key] = append([]byte(nil), data...)
	s.mu.Unlock()
	return s.ObjectURL(key), nil
}

func (s *stubPeerStorage) Delete(_ context.Context, key string) {
	s.mu.Lock()
	delete(s.files, key)
	s.mu.Unlock()
}

func (s *stubPeerStorage) DeleteObject(_ context.Context, key string) error {
	s.Delete(context.Background(), key)
	return nil
}

func (s *stubPeerStorage) DeleteKeys(_ context.Context, keys []string) {
	s.mu.Lock()
	for _, k := range keys {
		delete(s.files, k)
	}
	s.mu.Unlock()
}

func (s *stubPeerStorage) KeyFromURL(raw string) string {
	const prefix = "https://stub.local/"
	if strings.HasPrefix(raw, prefix) {
		return strings.TrimPrefix(raw, prefix)
	}
	return ""
}

func (s *stubPeerStorage) ObjectURL(key string) string {
	return "https://stub.local/" + key
}

func (s *stubPeerStorage) CdnDomain() string { return "" }

func (s *stubPeerStorage) GetReader(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.RLock()
	b, ok := s.files[key]
	s.mu.RUnlock()
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func newTestPeerServer(t *testing.T) (*httptest.Server, *handler.Handler, *realtime.Hub, *events.Bus, *stubPeerStorage) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	t.Setenv("MULTICA_PEER_SECRET_KEY", base64.StdEncoding.EncodeToString(key))
	t.Setenv("MULTICA_PUBLIC_URL", "")
	t.Setenv("MULTICA_APP_URL", "")
	t.Setenv("ATTACHMENT_DOWNLOAD_MODE", "proxy")

	hub := realtime.NewHub()
	go hub.Run()
	bus := events.New()
	registerListeners(bus, hub)

	router, h := NewRouterWithOptions(testPool, hub, bus, analytics.NoopClient{}, nil, RouterOptions{})
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	h.PeerSecretBox = box
	st := newStubPeerStorage()
	h.Storage = st

	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return srv, h, hub, bus, st
}

func peerTestRequest(t *testing.T, method, url, bearer string, headers map[string]string, body any) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s failed: %v", method, url, err)
	}
	return resp
}

func TestPeerDualInstanceEndToEnd(t *testing.T) {
	ctx := context.Background()
	queries := db.New(testPool)

	// Start two independent Multica HTTP+WS instances on distinct ports.
	hostSrv, _, hostHub, _, hostStorage := newTestPeerServer(t)
	guestSrv, _, _, _, _ := newTestPeerServer(t)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)

	// Host owner + shared workspace + private workspace (must remain unreachable via mpt_).
	hostOwner, err := queries.CreateUser(ctx, db.CreateUserParams{
		Name:  "Host Owner",
		Email: "host-owner-" + suffix + "@peer.test",
	})
	if err != nil {
		t.Fatalf("CreateUser hostOwner: %v", err)
	}
	guestUser, err := queries.CreateUser(ctx, db.CreateUserParams{
		Name:  "Guest Colleague",
		Email: "guest-colleague-" + suffix + "@peer.test",
	})
	if err != nil {
		t.Fatalf("CreateUser guestUser: %v", err)
	}
	otherGuest, err := queries.CreateUser(ctx, db.CreateUserParams{
		Name:  "Other Guest",
		Email: "other-guest-" + suffix + "@peer.test",
	})
	if err != nil {
		t.Fatalf("CreateUser otherGuest: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM "user" WHERE id IN ($1, $2, $3)`, hostOwner.ID, guestUser.ID, otherGuest.ID)
	})

	sharedWS, err := queries.CreateWorkspace(ctx, db.CreateWorkspaceParams{
		Name:        "Host Shared Lab",
		Slug:        "host-lab-" + suffix,
		Description: pgtype.Text{String: "Host lab description", Valid: true},
		Context:     pgtype.Text{String: "Host lab agent instructions", Valid: true},
		IssuePrefix: "HLAB",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace sharedWS: %v", err)
	}
	privateWS, err := queries.CreateWorkspace(ctx, db.CreateWorkspaceParams{
		Name:        "Host Private Lab",
		Slug:        "host-priv-" + suffix,
		IssuePrefix: "PRIV",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace privateWS: %v", err)
	}
	guestLocalWS, err := queries.CreateWorkspace(ctx, db.CreateWorkspaceParams{
		Name:        "Guest Local Lab",
		Slug:        "guest-lab-" + suffix,
		IssuePrefix: "GLAB",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace guestLocalWS: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id IN ($1, $2, $3)`, sharedWS.ID, privateWS.ID, guestLocalWS.ID)
	})

	_, _ = queries.CreateMember(ctx, db.CreateMemberParams{WorkspaceID: sharedWS.ID, UserID: hostOwner.ID, Role: "owner"})
	_, _ = queries.CreateMember(ctx, db.CreateMemberParams{WorkspaceID: privateWS.ID, UserID: hostOwner.ID, Role: "owner"})
	// Also make guestUser a member of privateWS on Host to prove mpt_ bound to sharedWS cannot cross into privateWS!
	_, _ = queries.CreateMember(ctx, db.CreateMemberParams{WorkspaceID: privateWS.ID, UserID: guestUser.ID, Role: "member"})
	_, _ = queries.CreateMember(ctx, db.CreateMemberParams{WorkspaceID: guestLocalWS.ID, UserID: guestUser.ID, Role: "owner"})

	hostOwnerJWT, _ := generateTestJWT(util.UUIDToString(hostOwner.ID), hostOwner.Email, hostOwner.Name)
	guestJWT, _ := generateTestJWT(util.UUIDToString(guestUser.ID), guestUser.Email, guestUser.Name)
	otherGuestJWT, _ := generateTestJWT(util.UUIDToString(otherGuest.ID), otherGuest.Email, otherGuest.Name)

	// Seed an attachment on Host sharedWS and another attachment on privateWS.
	sharedKey := "workspaces/" + util.UUIDToString(sharedWS.ID) + "/att-shared.png"
	privKey := "workspaces/" + util.UUIDToString(privateWS.ID) + "/att-priv.png"
	sharedPNG := []byte("\x89PNG\r\n\x1a\nSHARED-IMAGE-BYTES")
	privPNG := []byte("\x89PNG\r\n\x1a\nPRIVATE-IMAGE-BYTES")
	_, _ = hostStorage.Upload(ctx, sharedKey, sharedPNG, "image/png", "diagram.png")
	_, _ = hostStorage.Upload(ctx, privKey, privPNG, "image/png", "secret.png")

	sharedAtt, err := queries.CreateAttachment(ctx, db.CreateAttachmentParams{
		ID:           dbid.NewV7(),
		WorkspaceID:  sharedWS.ID,
		UploaderType: "member",
		UploaderID:   hostOwner.ID,
		Filename:     "diagram.png",
		Url:          "https://stub.local/" + sharedKey,
		ContentType:  "image/png",
		SizeBytes:    int64(len(sharedPNG)),
	})
	if err != nil {
		t.Fatalf("CreateAttachment sharedAtt: %v", err)
	}
	privAtt, err := queries.CreateAttachment(ctx, db.CreateAttachmentParams{
		ID:           dbid.NewV7(),
		WorkspaceID:  privateWS.ID,
		UploaderType: "member",
		UploaderID:   hostOwner.ID,
		Filename:     "secret.png",
		Url:          "https://stub.local/" + privKey,
		ContentType:  "image/png",
		SizeBytes:    int64(len(privPNG)),
	})
	if err != nil {
		t.Fatalf("CreateAttachment privAtt: %v", err)
	}

	// Create an issue on Host sharedWS containing a relative attachment markdown link.
	attDownloadPath := "/api/attachments/" + util.UUIDToString(sharedAtt.ID) + "/download"
	resp := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issues", hostOwnerJWT,
		map[string]string{"X-Workspace-Slug": sharedWS.Slug},
		map[string]any{
			"title":       "Host Shared Issue",
			"description": "See diagram ![diag](" + attDownloadPath + ")",
			"status":      "todo",
		})
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("create host issue = %d: %s", resp.StatusCode, b)
	}
	var hostIssue struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&hostIssue)
	resp.Body.Close()

	// --- 1. Host creates invite, list omits plaintext code, revoke works, expired/replay/email checks ---
	t.Run("InviteLifecycleAndAtomicAntiReplay", func(t *testing.T) {
		// Create and revoke an invite.
		r1 := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "member",
			"access_mode":   "read_only",
		})
		if r1.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(r1.Body)
			t.Fatalf("create invite = %d: %s", r1.StatusCode, b)
		}
		var inv1 handler.PeerInviteResponse
		_ = json.NewDecoder(r1.Body).Decode(&inv1)
		r1.Body.Close()
		if !strings.HasPrefix(inv1.PairingCode, peer.PairingCodePrefix) {
			t.Fatalf("expected pairing_code prefix, got %q", inv1.PairingCode)
		}

		// List invites must NOT include plaintext pairing_code.
		rList := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, nil)
		if rList.StatusCode != http.StatusOK {
			t.Fatalf("list invites = %d", rList.StatusCode)
		}
		var listed []handler.PeerInviteResponse
		_ = json.NewDecoder(rList.Body).Decode(&listed)
		rList.Body.Close()
		for _, item := range listed {
			if item.PairingCode != "" {
				t.Fatalf("list invites leaked plaintext pairing_code: %q", item.PairingCode)
			}
		}

		// Revoke invite -> 204, then redeem -> 410.
		rDel := peerTestRequest(t, http.MethodDelete, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites/"+inv1.ID, hostOwnerJWT, nil, nil)
		if rDel.StatusCode != http.StatusNoContent {
			t.Fatalf("revoke invite = %d", rDel.StatusCode)
		}
		rDel.Body.Close()
		payload1, _ := peer.DecodePairingCode(inv1.PairingCode)
		rRedeemRevoked := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               payload1.Code,
			"peer_instance_name": "guest",
		})
		if rRedeemRevoked.StatusCode != http.StatusGone {
			t.Fatalf("redeem revoked invite = %d, want 410", rRedeemRevoked.StatusCode)
		}
		rRedeemRevoked.Body.Close()

		// Create an already-expired invite in DB -> redeem returns 410.
		expCode, _ := peer.GenerateOneTimeCode()
		_, err := queries.CreatePeerInvite(ctx, db.CreatePeerInviteParams{
			WorkspaceID:  sharedWS.ID,
			CreatedBy:    hostOwner.ID,
			InviteeEmail: guestUser.Email,
			Role:         "member",
			AccessMode:   "read_only",
			CodeHash:     auth.HashToken(expCode),
			ExpiresAt:    pgtype.Timestamptz{Time: time.Now().Add(-1 * time.Hour), Valid: true},
		})
		if err != nil {
			t.Fatalf("seed expired invite: %v", err)
		}
		rRedeemExp := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               expCode,
			"peer_instance_name": "guest",
		})
		if rRedeemExp.StatusCode != http.StatusGone {
			t.Fatalf("redeem expired invite = %d, want 410", rRedeemExp.StatusCode)
		}
		rRedeemExp.Body.Close()

		// Create a fresh invite to test email mismatch + concurrent atomic replay.
		r2 := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "member",
			"access_mode":   "read_only",
		})
		var inv2 handler.PeerInviteResponse
		_ = json.NewDecoder(r2.Body).Decode(&inv2)
		r2.Body.Close()
		payload2, _ := peer.DecodePairingCode(inv2.PairingCode)

		// Wrong email -> 403 and invite remains unredeemed.
		rWrongEmail := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               payload2.Code,
			"peer_instance_name": "guest",
			"requester_email":    "wrong@peer.test",
		})
		if rWrongEmail.StatusCode != http.StatusForbidden {
			t.Fatalf("wrong email redeem = %d, want 403", rWrongEmail.StatusCode)
		}
		rWrongEmail.Body.Close()

		// 5 concurrent redeem attempts -> exactly 1 succeeds (200), 4 fail (409).
		var successes atomic.Int32
		var conflicts atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rr := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
					"code":               payload2.Code,
					"peer_instance_name": "concurrent-guest",
					"requester_email":    guestUser.Email,
				})
				defer rr.Body.Close()
				switch rr.StatusCode {
				case http.StatusOK:
					successes.Add(1)
				case http.StatusConflict:
					conflicts.Add(1)
				}
			}()
		}
		wg.Wait()
		if successes.Load() != 1 || conflicts.Load() != 4 {
			t.Fatalf("atomic redeem: successes=%d conflicts=%d, want 1 and 4", successes.Load(), conflicts.Load())
		}
	})

	// --- 2. Test mpt_ read_only, cross-workspace isolation, and RequireHumanActor on Host A ---
	t.Run("PeerTokenSecurityBoundaries", func(t *testing.T) {
		rInv := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "member",
			"access_mode":   "read_only",
		})
		var inv handler.PeerInviteResponse
		_ = json.NewDecoder(rInv.Body).Decode(&inv)
		rInv.Body.Close()
		p, _ := peer.DecodePairingCode(inv.PairingCode)

		rRedeem := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               p.Code,
			"peer_instance_name": "ro-peer",
			"requester_email":    guestUser.Email,
		})
		if rRedeem.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rRedeem.Body)
			t.Fatalf("redeem = %d: %s", rRedeem.StatusCode, b)
		}
		var redeemed struct {
			PeerToken string `json:"peer_token"`
			GrantID   string `json:"grant_id"`
		}
		_ = json.NewDecoder(rRedeem.Body).Decode(&redeemed)
		rRedeem.Body.Close()

		// GET on bound workspace succeeds.
		rGet := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/issues", redeemed.PeerToken, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		if rGet.StatusCode != http.StatusOK {
			t.Fatalf("read_only GET issues = %d, want 200", rGet.StatusCode)
		}
		rGet.Body.Close()

		// POST on read_only mpt_ -> 403.
		rPost := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issues", redeemed.PeerToken, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
			"title": "Should be rejected",
		})
		if rPost.StatusCode != http.StatusForbidden {
			t.Fatalf("read_only POST issue = %d, want 403", rPost.StatusCode)
		}
		rPost.Body.Close()

		// Cross-workspace selector (privateWS where guestUser IS a member!) -> 403.
		rCrossSlug := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/issues", redeemed.PeerToken, map[string]string{"X-Workspace-Slug": privateWS.Slug}, nil)
		if rCrossSlug.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-workspace slug = %d, want 403", rCrossSlug.StatusCode)
		}
		rCrossSlug.Body.Close()

		rCrossPath := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(privateWS.ID), redeemed.PeerToken, nil, nil)
		if rCrossPath.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-workspace path = %d, want 403", rCrossPath.StatusCode)
		}
		rCrossPath.Body.Close()

		// Cross-workspace attachment download -> 404 (not leaked!).
		rCrossAtt := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/attachments/"+util.UUIDToString(privAtt.ID)+"/download", redeemed.PeerToken, nil, nil)
		if rCrossAtt.StatusCode != http.StatusNotFound {
			t.Fatalf("cross-workspace attachment = %d, want 404", rCrossAtt.StatusCode)
		}
		rCrossAtt.Body.Close()

		// Account-level, plugin-bridge, and peer-management endpoints -> 403 for mpt_.
		for _, ep := range []struct{ method, path string }{
			{http.MethodGet, "/api/me"},
			{http.MethodPatch, "/api/me"},
			{http.MethodPost, "/api/workspaces"},
			{http.MethodGet, "/api/invitations"},
			{http.MethodPost, "/api/share-links/join"},
			{http.MethodGet, "/api/integrations/composio/connections"},
			{http.MethodPost, "/api/lark/binding/redeem"},
			{http.MethodPost, "/api/plugin-bridge/v1/hooks/demo"},
			{http.MethodGet, "/api/peer/mounts"},
			{http.MethodGet, "/api/peer/context/workspaces"},
			{http.MethodGet, "/api/tokens"},
			{http.MethodPost, "/api/cli-token"},
			{http.MethodGet, "/api/workspaces/" + util.UUIDToString(sharedWS.ID) + "/peer/invites"},
		} {
			rHuman := peerTestRequest(t, ep.method, hostSrv.URL+ep.path, redeemed.PeerToken, nil, nil)
			if rHuman.StatusCode != http.StatusForbidden {
				t.Errorf("%s %s with mpt_ = %d, want 403", ep.method, ep.path, rHuman.StatusCode)
			}
			rHuman.Body.Close()
		}

		// Revoke grant -> immediate 401.
		rRev := peerTestRequest(t, http.MethodDelete, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/grants/"+redeemed.GrantID, hostOwnerJWT, nil, nil)
		if rRev.StatusCode != http.StatusNoContent {
			t.Fatalf("revoke grant = %d", rRev.StatusCode)
		}
		rRev.Body.Close()

		rAfterRev := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/issues", redeemed.PeerToken, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		if rAfterRev.StatusCode != http.StatusUnauthorized {
			t.Fatalf("after revoke GET issues = %d, want 401", rAfterRev.StatusCode)
		}
		rAfterRev.Body.Close()

		// P0-2: Role capping — an existing owner receiving a "member" read_write
		// mpt_ must be capped to "member" (blocked from admin/owner routes), and
		// a full member receiving a "guest" mpt_ must be treated as guest on
		// ListWorkspaces and attachment downloads even with warm MembershipCache.
		rOwnerInv := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": hostOwner.Email,
			"role":          "member",
			"access_mode":   "read_write",
		})
		var ownerInv handler.PeerInviteResponse
		_ = json.NewDecoder(rOwnerInv.Body).Decode(&ownerInv)
		rOwnerInv.Body.Close()
		ownerP, _ := peer.DecodePairingCode(ownerInv.PairingCode)
		rOwnerRed := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               ownerP.Code,
			"peer_instance_name": "owner-capped-test",
			"requester_email":    hostOwner.Email,
		})
		var ownerRed struct {
			PeerToken string `json:"peer_token"`
		}
		_ = json.NewDecoder(rOwnerRed.Body).Decode(&ownerRed)
		rOwnerRed.Body.Close()

		// Read-write mpt_ still blocked on account-level write routes (P0-1).
		for _, ep := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPatch, "/api/me", map[string]any{"name": "Pwned"}},
			{http.MethodPost, "/api/workspaces", map[string]any{"name": "Evil", "slug": "evil-" + suffix}},
			{http.MethodPost, "/api/plugin-bridge/v1/hooks/demo", map[string]any{}},
			{http.MethodGet, "/api/peer/context/workspaces", nil},
		} {
			rr := peerTestRequest(t, ep.method, hostSrv.URL+ep.path, ownerRed.PeerToken, nil, ep.body)
			if rr.StatusCode != http.StatusForbidden {
				t.Errorf("rw mpt_ %s %s = %d, want 403", ep.method, ep.path, rr.StatusCode)
			}
			rr.Body.Close()
		}

		// Capped to member -> admin-only PATCH /api/workspaces/{id} must return 403!
		rAdminWrite := peerTestRequest(t, http.MethodPatch, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID), ownerRed.PeerToken, nil, map[string]any{
			"name": "Hijacked Name",
		})
		if rAdminWrite.StatusCode != http.StatusForbidden {
			t.Fatalf("owner with member mpt_ PATCH workspace = %d, want 403", rAdminWrite.StatusCode)
		}
		rAdminWrite.Body.Close()

		// P0-2 (Round 2): Verify ctx-scoped peer role cap closes direct
		// getWorkspaceMember / service / handler admin-bypass paths when an
		// existing owner holds a role="member" mpt_.
		var guestHostRTID, guestPrivAgentID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, device_info, metadata, owner_id)
			VALUES ($1, 'host-guest-rt', 'local', 'codex', 'online', 'test', '{}', $2)
			RETURNING id::text
		`, sharedWS.ID, guestUser.ID).Scan(&guestHostRTID); err != nil {
			t.Fatalf("insert guest host runtime: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id, permission_mode)
			VALUES ($1, 'guest-private-agent', 'local', $2, $3, 'private')
			RETURNING id::text
		`, sharedWS.ID, guestHostRTID, guestUser.ID).Scan(&guestPrivAgentID); err != nil {
			t.Fatalf("insert guest private agent: %v", err)
		}

		// 1) Private agent of another member: real owner sees 200, member-capped mpt_ gets 403.
		rPrivAgentOwner := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/agents/"+guestPrivAgentID, hostOwnerJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		if rPrivAgentOwner.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rPrivAgentOwner.Body)
			t.Fatalf("real owner GET private agent = %d: %s", rPrivAgentOwner.StatusCode, b)
		}
		rPrivAgentOwner.Body.Close()

		rPrivAgentPeer := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/agents/"+guestPrivAgentID, ownerRed.PeerToken,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		if rPrivAgentPeer.StatusCode != http.StatusForbidden {
			t.Fatalf("owner with member mpt_ GET other member's private agent = %d, want 403", rPrivAgentPeer.StatusCode)
		}
		rPrivAgentPeer.Body.Close()

		// 2) Autopilot webhook secret redaction: guestUser creates an autopilot
		// with a webhook trigger; real owner sees can_write=true + webhook_token,
		// while owner with member-capped mpt_ sees can_write=false + redacted secret.
		rCreateAP := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/autopilots", guestJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
				"title":          "Guest Webhook Autopilot",
				"assignee_id":    guestPrivAgentID,
				"execution_mode": "run_only",
			})
		if rCreateAP.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rCreateAP.Body)
			t.Fatalf("create guest autopilot = %d: %s", rCreateAP.StatusCode, b)
		}
		var createdAP struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(rCreateAP.Body).Decode(&createdAP)
		rCreateAP.Body.Close()
		if createdAP.ID == "" {
			t.Fatal("create guest autopilot returned empty id")
		}

		rCreateTrig := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/autopilots/"+createdAP.ID+"/triggers", guestJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
				"kind": "webhook",
			})
		if rCreateTrig.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rCreateTrig.Body)
			t.Fatalf("create webhook trigger = %d: %s", rCreateTrig.StatusCode, b)
		}
		rCreateTrig.Body.Close()

		type autopilotGetView struct {
			Autopilot struct {
				CanWrite bool `json:"can_write"`
			} `json:"autopilot"`
			Triggers []struct {
				WebhookToken *string `json:"webhook_token"`
				WebhookPath  *string `json:"webhook_path"`
				WebhookURL   *string `json:"webhook_url"`
			} `json:"triggers"`
		}
		rAPOwner := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/autopilots/"+createdAP.ID, hostOwnerJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		var apOwnerView autopilotGetView
		_ = json.NewDecoder(rAPOwner.Body).Decode(&apOwnerView)
		rAPOwner.Body.Close()
		if !apOwnerView.Autopilot.CanWrite || len(apOwnerView.Triggers) != 1 || apOwnerView.Triggers[0].WebhookToken == nil || *apOwnerView.Triggers[0].WebhookToken == "" {
			t.Fatalf("real owner should see autopilot webhook token, got %+v", apOwnerView)
		}

		rAPPeer := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/autopilots/"+createdAP.ID, ownerRed.PeerToken,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		if rAPPeer.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rAPPeer.Body)
			t.Fatalf("member-capped mpt_ GET autopilot = %d: %s", rAPPeer.StatusCode, b)
		}
		var apPeerView autopilotGetView
		_ = json.NewDecoder(rAPPeer.Body).Decode(&apPeerView)
		rAPPeer.Body.Close()
		if apPeerView.Autopilot.CanWrite || len(apPeerView.Triggers) != 1 ||
			apPeerView.Triggers[0].WebhookToken != nil || apPeerView.Triggers[0].WebhookPath != nil || apPeerView.Triggers[0].WebhookURL != nil {
			t.Fatalf("member-capped mpt_ leaked autopilot write/webhook secret: %+v", apPeerView)
		}

		// 3) Workspace system wakeup default update -> 403 for member-capped mpt_.
		rSysWake := peerTestRequest(t, http.MethodPut, hostSrv.URL+"/api/system-wakeups/child_done", ownerRed.PeerToken,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
				"enabled": false,
			})
		if rSysWake.StatusCode != http.StatusForbidden {
			t.Fatalf("owner with member mpt_ PUT /api/system-wakeups/child_done = %d, want 403", rSysWake.StatusCode)
		}
		rSysWake.Body.Close()

		// 4) Other member's shared saved issue view -> PATCH returns 403 for member-capped mpt_.
		rCreateView := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issue-views", guestJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
				"name":               "Guest Shared View",
				"scope_type":         "workspace",
				"visibility":         "workspace",
				"definition_version": 1,
				"query":              map[string]any{},
				"display":            map[string]any{},
			})
		if rCreateView.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rCreateView.Body)
			t.Fatalf("create guest shared view = %d: %s", rCreateView.StatusCode, b)
		}
		var createdView struct {
			ID       string `json:"id"`
			Revision int32  `json:"revision"`
		}
		_ = json.NewDecoder(rCreateView.Body).Decode(&createdView)
		rCreateView.Body.Close()

		rPatchView := peerTestRequest(t, http.MethodPatch, hostSrv.URL+"/api/issue-views/"+createdView.ID, ownerRed.PeerToken,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
				"name":              "Hijacked View",
				"expected_revision": createdView.Revision,
			})
		if rPatchView.StatusCode != http.StatusForbidden {
			t.Fatalf("owner with member mpt_ PATCH other member's shared issue view = %d, want 403", rPatchView.StatusCode)
		}
		rPatchView.Body.Close()

		// Warm MembershipCache for guestUser on sharedWS, then test guest-capped mpt_.
		rGuestInv := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "guest",
			"access_mode":   "read_only",
		})
		var guestInv handler.PeerInviteResponse
		_ = json.NewDecoder(rGuestInv.Body).Decode(&guestInv)
		rGuestInv.Body.Close()
		guestP, _ := peer.DecodePairingCode(guestInv.PairingCode)
		rGuestRed := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               guestP.Code,
			"peer_instance_name": "guest-capped-test",
			"requester_email":    guestUser.Email,
		})
		var guestRed struct {
			PeerToken string `json:"peer_token"`
		}
		_ = json.NewDecoder(rGuestRed.Body).Decode(&guestRed)
		rGuestRed.Body.Close()

		// Warm cache with guestUser's own JWT first.
		rWarm := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/attachments/"+util.UUIDToString(sharedAtt.ID)+"/download", guestJWT, nil, nil)
		rWarm.Body.Close()

		// Now guest-capped mpt_ must NOT see unattached attachment uploaded by hostOwner (404)
		// and ListWorkspaces must strip workspace context for guest.
		rGuestAtt := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/attachments/"+util.UUIDToString(sharedAtt.ID)+"/download", guestRed.PeerToken, nil, nil)
		if rGuestAtt.StatusCode != http.StatusNotFound {
			t.Fatalf("guest-capped mpt_ download unattached foreign attachment = %d, want 404", rGuestAtt.StatusCode)
		}
		rGuestAtt.Body.Close()

		rGuestWS := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/workspaces", guestRed.PeerToken, nil, nil)
		var guestWSList []handler.WorkspaceResponse
		_ = json.NewDecoder(rGuestWS.Body).Decode(&guestWSList)
		rGuestWS.Body.Close()
		if len(guestWSList) != 1 || guestWSList[0].Context != nil {
			t.Fatalf("guest-capped mpt_ ListWorkspaces leaked context: %+v", guestWSList)
		}
	})

	// --- 3. Full Dual-Instance Connect -> PeerProxy HTTP + Asset + Anti-loop + WS + Agent Context + Revoke ---
	// Host creates read_write invite.
	rInv := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
		"invitee_email": guestUser.Email,
		"role":          "member",
		"access_mode":   "read_write",
	})
	if rInv.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(rInv.Body)
		t.Fatalf("create rw invite = %d: %s", rInv.StatusCode, b)
	}
	var rwInv handler.PeerInviteResponse
	_ = json.NewDecoder(rInv.Body).Decode(&rwInv)
	rInv.Body.Close()

	// Self-connect must fail with 400.
	rSelf := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/mounts/connect", hostOwnerJWT, nil, map[string]any{
		"pairing_code": rwInv.PairingCode,
	})
	if rSelf.StatusCode != http.StatusBadRequest {
		t.Fatalf("self-connect = %d, want 400", rSelf.StatusCode)
	}
	rSelf.Body.Close()

	// Guest B connects using pairing code; local slug auto-avoids collision -> "<slug>-peer".
	rConn := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/peer/mounts/connect", guestJWT, nil, map[string]any{
		"pairing_code": rwInv.PairingCode,
	})
	if rConn.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(rConn.Body)
		t.Fatalf("connect mount = %d: %s", rConn.StatusCode, b)
	}
	var mount handler.PeerMountResponse
	_ = json.NewDecoder(rConn.Body).Decode(&mount)
	rConn.Body.Close()
	if mount.LocalSlug != sharedWS.Slug+"-peer" {
		t.Fatalf("expected collision-avoided slug %q, got %q", sharedWS.Slug+"-peer", mount.LocalSlug)
	}
	if mount.AllowAgentRead {
		t.Fatal("allow_agent_read must default to false")
	}

	// Verify encrypted_token stored in DB is not plaintext mpt_.
	var rawEnc []byte
	if err := testPool.QueryRow(ctx, `SELECT encrypted_token FROM peer_workspace_mounts WHERE id = $1`, util.MustParseUUID(mount.ID)).Scan(&rawEnc); err != nil {
		t.Fatalf("query encrypted_token: %v", err)
	}
	if bytes.Contains(rawEnc, []byte("mpt_")) {
		t.Fatal("encrypted_token must not contain plaintext mpt_ prefix")
	}

	// GET /api/workspaces on Guest B merges local + peer workspace with peer metadata.
	rWS := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/workspaces", guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}, nil)
	if rWS.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(rWS.Body)
		t.Fatalf("list workspaces = %d: %s", rWS.StatusCode, b)
	}
	var wsList []handler.WorkspaceResponse
	_ = json.NewDecoder(rWS.Body).Decode(&wsList)
	rWS.Body.Close()
	var foundPeer bool
	for _, w := range wsList {
		if w.IsPeer && w.PeerMountID == mount.ID && w.Slug == mount.LocalSlug && w.PeerOrigin == hostSrv.URL {
			foundPeer = true
		}
	}
	if !foundPeer {
		t.Fatalf("peer workspace not merged into GET /api/workspaces: %+v", wsList)
	}

	// PeerProxy HTTP: GET issue via Guest B returns rewritten attachment URL!
	rProxiedIssue := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/issues/"+hostIssue.ID, guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}, nil)
	if rProxiedIssue.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(rProxiedIssue.Body)
		t.Fatalf("proxied GET issue = %d: %s", rProxiedIssue.StatusCode, b)
	}
	var proxiedIssue struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(rProxiedIssue.Body).Decode(&proxiedIssue)
	rProxiedIssue.Body.Close()
	wantRewritten := "/api/peer/mounts/" + mount.ID + "/assets" + attDownloadPath
	if !strings.Contains(proxiedIssue.Description, wantRewritten) {
		t.Fatalf("expected rewritten asset URL %q in description %q", wantRewritten, proxiedIssue.Description)
	}

	// P0-3: Writing back a rewritten asset URL (editing issue or posting comment)
	// must unrewrite back to canonical host-relative /api/attachments/... so Host DB
	// is never polluted with guest-private /api/peer/mounts/<mountId>/assets/... URLs.
	rEditIssue := peerTestRequest(t, http.MethodPut, guestSrv.URL+"/api/issues/"+hostIssue.ID, guestJWT,
		map[string]string{"X-Workspace-Slug": mount.LocalSlug},
		map[string]any{
			"description": "Updated > & diagram ![diag](" + wantRewritten + ")",
		})
	if rEditIssue.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(rEditIssue.Body)
		t.Fatalf("proxied PUT issue = %d: %s", rEditIssue.StatusCode, b)
	}
	rEditIssue.Body.Close()

	// Verify Host directly sees canonical /api/attachments/... with zero /api/peer/mounts/ pollution.
	rHostCheck := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/issues/"+hostIssue.ID, hostOwnerJWT,
		map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
	var hostCheckIssue struct {
		Description string `json:"description"`
	}
	_ = json.NewDecoder(rHostCheck.Body).Decode(&hostCheckIssue)
	rHostCheck.Body.Close()
	wantHostDesc := "Updated > & diagram ![diag](" + attDownloadPath + ")"
	if hostCheckIssue.Description != wantHostDesc {
		t.Fatalf("host issue description after guest edit = %q, want %q", hostCheckIssue.Description, wantHostDesc)
	}

	// P1-7: Creating a local workspace whose slug collides with an existing peer mount -> 409.
	rSlugClash := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/workspaces", guestJWT, nil, map[string]any{
		"name": "Clashing Local Lab",
		"slug": mount.LocalSlug,
	})
	if rSlugClash.StatusCode != http.StatusConflict {
		t.Fatalf("POST /api/workspaces colliding with peer local_slug = %d, want 409", rSlugClash.StatusCode)
	}
	rSlugClash.Body.Close()

	// Asset proxy: owner fetches bytes -> 200 with nosniff + CSP; other user -> 404; traversal -> 403.
	rAsset := peerTestRequest(t, http.MethodGet, guestSrv.URL+wantRewritten, guestJWT, nil, nil)
	assetBytes, _ := io.ReadAll(rAsset.Body)
	rAsset.Body.Close()
	if rAsset.StatusCode != http.StatusOK || !bytes.Equal(assetBytes, sharedPNG) {
		t.Fatalf("asset proxy = %d len=%d, want 200 and exact PNG bytes", rAsset.StatusCode, len(assetBytes))
	}
	if rAsset.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(rAsset.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("asset proxy missing security headers: nosniff=%q csp=%q", rAsset.Header.Get("X-Content-Type-Options"), rAsset.Header.Get("Content-Security-Policy"))
	}
	rAssetOther := peerTestRequest(t, http.MethodGet, guestSrv.URL+wantRewritten, otherGuestJWT, nil, nil)
	if rAssetOther.StatusCode != http.StatusNotFound {
		t.Fatalf("asset proxy by non-owner = %d, want 404", rAssetOther.StatusCode)
	}
	rAssetOther.Body.Close()
	rAssetBadPath := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/mounts/"+mount.ID+"/assets/api/issues", guestJWT, nil, nil)
	if rAssetBadPath.StatusCode != http.StatusForbidden {
		t.Fatalf("asset proxy disallowed path = %d, want 403", rAssetBadPath.StatusCode)
	}
	rAssetBadPath.Body.Close()

	// Anti-loop header rejected by Guest B PeerProxy -> 400.
	rLoop := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/issues", guestJWT, map[string]string{
		"X-Workspace-Slug": mount.LocalSlug,
		peer.PeerHopHeader: "1",
	}, nil)
	if rLoop.StatusCode != http.StatusBadRequest {
		t.Fatalf("anti-loop request = %d, want 400", rLoop.StatusCode)
	}
	rLoop.Body.Close()

	// WebSocket bidirectional tunnel: connect to Guest B /ws?workspace_slug=<local_slug>,
	// authenticate via first-frame JWT, then broadcast on Host A hub and verify arrival!
	t.Run("WebSocketPeerTunnel", func(t *testing.T) {
		wsURL := "ws" + strings.TrimPrefix(guestSrv.URL, "http") + "/ws?workspace_slug=" + mount.LocalSlug
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("dial guest WS: %v", err)
		}
		defer conn.Close()

		authMsg, _ := json.Marshal(map[string]any{
			"type":    "auth",
			"payload": map[string]string{"token": guestJWT},
		})
		if err := conn.WriteMessage(websocket.TextMessage, authMsg); err != nil {
			t.Fatalf("write auth frame: %v", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, ackRaw, err := conn.ReadMessage()
		if err != nil || !strings.Contains(string(ackRaw), `"auth_ack"`) {
			t.Fatalf("expected auth_ack, got %q err=%v", ackRaw, err)
		}

		// Create a real comment on Host A referencing the attachment -> triggers
		// Host A's realtime hub broadcast -> forwarded through Guest B's WS tunnel
		// with rewritten asset URL!
		rComment := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issues/"+hostIssue.ID+"/comments", hostOwnerJWT,
			map[string]string{"X-Workspace-Slug": sharedWS.Slug},
			map[string]any{"content": "Realtime ping ![img](" + attDownloadPath + ")"})
		if rComment.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rComment.Body)
			t.Fatalf("create host comment = %d: %s", rComment.StatusCode, b)
		}
		rComment.Body.Close()

		var gotEvent string
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			_, eventRaw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read proxied WS event: %v", err)
			}
			s := string(eventRaw)
			if strings.Contains(s, `"comment:created"`) {
				gotEvent = s
				break
			}
		}
		if gotEvent == "" || !strings.Contains(gotEvent, wantRewritten) {
			t.Fatalf("expected proxied comment:created event with rewritten asset URL %q, got: %s", wantRewritten, gotEvent)
		}

		// P0-5: Peer WS must not receive cross-workspace SendToUser or global
		// Broadcast events, and must reject explicit ScopeUser subscriptions.
		hostHub.SendToUser(util.UUIDToString(guestUser.ID), []byte(`{"type":"user:secret","payload":{"leak":"yes"}}`))
		hostHub.Broadcast([]byte(`{"type":"global:secret","payload":{"leak":"yes"}}`))
		subUser, _ := json.Marshal(map[string]any{
			"type":    "subscribe",
			"payload": map[string]string{"scope": "user", "id": util.UUIDToString(guestUser.ID)},
		})
		if err := conn.WriteMessage(websocket.TextMessage, subUser); err != nil {
			t.Fatalf("write user subscribe: %v", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		var sawSubErr bool
		for !sawSubErr {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("expected subscribe_error for ScopeUser, got err=%v", err)
			}
			s := string(raw)
			if strings.Contains(s, `"user:secret"`) || strings.Contains(s, `"global:secret"`) {
				t.Fatalf("peer WS leaked non-workspace event: %s", s)
			}
			if strings.Contains(s, `"subscribe_error"`) {
				sawSubErr = true
			}
		}
	})

	// Agent Read-Only Context Gateway (/api/peer/context/*) with real mat_ task token.
	t.Run("AgentReadOnlyContextGateway", func(t *testing.T) {
		// Seed a local agent + task + mat_ token on guestLocalWS owned by guestUser.
		var rtID, agID, localIssueID, taskID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, device_info, metadata, owner_id)
			VALUES ($1, 'guest-rt', 'local', 'codex', 'online', 'test', '{}', $2)
			RETURNING id::text
		`, guestLocalWS.ID, guestUser.ID).Scan(&rtID); err != nil {
			t.Fatalf("insert agent_runtime: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id)
			VALUES ($1, 'guest-agent', 'local', $2, $3)
			RETURNING id::text
		`, guestLocalWS.ID, rtID, guestUser.ID).Scan(&agID); err != nil {
			t.Fatalf("insert agent: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, number)
			VALUES ($1, 'Local Task Issue', 'todo', 'medium', 'member', $2, 1)
			RETURNING id::text
		`, guestLocalWS.ID, guestUser.ID).Scan(&localIssueID); err != nil {
			t.Fatalf("insert local issue: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, originator_user_id, accountable_user_id, originator_source)
			VALUES ($1, $2, $3, 'running', 0, $4, $4, 'member')
			RETURNING id::text
		`, agID, rtID, localIssueID, guestUser.ID).Scan(&taskID); err != nil {
			t.Fatalf("insert agent_task_queue: %v", err)
		}
		matToken, err := auth.GenerateAgentTaskToken()
		if err != nil {
			t.Fatalf("GenerateAgentTaskToken: %v", err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour')
		`, auth.HashToken(matToken), taskID, agID, guestLocalWS.ID, guestUser.ID); err != nil {
			t.Fatalf("insert task_token: %v", err)
		}
		t.Cleanup(func() {
			_, _ = testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, auth.HashToken(matToken))
		})

		// allow_agent_read is false -> context list empty, read denied 403.
		rListOff := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/workspaces", matToken, nil, nil)
		var ctxWSOff []handler.PeerContextWorkspaceResponse
		_ = json.NewDecoder(rListOff.Body).Decode(&ctxWSOff)
		rListOff.Body.Close()
		if rListOff.StatusCode != http.StatusOK || len(ctxWSOff) != 0 {
			t.Fatalf("expected empty peer context list when allow_agent_read=false, got %d %+v", rListOff.StatusCode, ctxWSOff)
		}

		rReadOff := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues", matToken, nil, nil)
		if rReadOff.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 when allow_agent_read=false, got %d", rReadOff.StatusCode)
		}
		rReadOff.Body.Close()

		// Enable allow_agent_read via PATCH /api/peer/mounts/{mountId}.
		rPatch := peerTestRequest(t, http.MethodPatch, guestSrv.URL+"/api/peer/mounts/"+mount.ID, guestJWT, nil, map[string]any{
			"allow_agent_read": true,
		})
		if rPatch.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rPatch.Body)
			t.Fatalf("PATCH mount = %d: %s", rPatch.StatusCode, b)
		}
		rPatch.Body.Close()

		// Now mat_ can read peer context workspaces, workspace detail, issues, issue detail, comments.
		rListOn := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/workspaces", matToken, nil, nil)
		var ctxWSOn []handler.PeerContextWorkspaceResponse
		_ = json.NewDecoder(rListOn.Body).Decode(&ctxWSOn)
		rListOn.Body.Close()
		if rListOn.StatusCode != http.StatusOK || len(ctxWSOn) != 1 || ctxWSOn[0].Slug != mount.LocalSlug {
			t.Fatalf("expected 1 peer context workspace, got %d %+v", rListOn.StatusCode, ctxWSOn)
		}

		// Even if CLI attaches X-Workspace-Slug of local workspace, /api/peer/context/* succeeds.
		rCtxWS := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/workspace", matToken,
			map[string]string{"X-Workspace-Slug": guestLocalWS.Slug}, nil)
		if rCtxWS.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rCtxWS.Body)
			t.Fatalf("GET peer context workspace = %d: %s", rCtxWS.StatusCode, b)
		}
		var ctxWSObj map[string]any
		_ = json.NewDecoder(rCtxWS.Body).Decode(&ctxWSObj)
		rCtxWS.Body.Close()
		if ctxWSObj["context"] != "Host lab agent instructions" {
			t.Fatalf("expected host workspace context, got %v", ctxWSObj["context"])
		}

		rCtxIssue := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues/"+hostIssue.ID, matToken, nil, nil)
		if rCtxIssue.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rCtxIssue.Body)
			t.Fatalf("GET peer context issue = %d: %s", rCtxIssue.StatusCode, b)
		}
		rCtxIssue.Body.Close()

		// Strict read-only: POST on /api/peer/context/* -> 405 Method Not Allowed.
		rCtxWrite := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues", matToken, nil, map[string]any{"title": "nope"})
		if rCtxWrite.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("POST on peer context = %d, want 405", rCtxWrite.StatusCode)
		}
		rCtxWrite.Body.Close()

		// mat_ cannot list peer mounts in GET /api/workspaces.
		rMatWS := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/workspaces", matToken, nil, nil)
		var matWSList []handler.WorkspaceResponse
		_ = json.NewDecoder(rMatWS.Body).Decode(&matWSList)
		rMatWS.Body.Close()
		for _, w := range matWSList {
			if w.IsPeer {
				t.Fatalf("mat_ GET /api/workspaces must not include peer mounts: %+v", w)
			}
		}

		// P0-4: mat_ cannot reach /api/peer/mounts/{id}/assets/* even when allow_agent_read=true.
		rMatAsset := peerTestRequest(t, http.MethodGet, guestSrv.URL+wantRewritten, matToken, nil, nil)
		if rMatAsset.StatusCode != http.StatusForbidden {
			t.Fatalf("mat_ on peer asset proxy = %d, want 403", rMatAsset.StatusCode)
		}
		rMatAsset.Body.Close()

		// P0-4: A task on guestUser's runtime originated by ANOTHER user must be
		// denied access to guestUser's private peer mounts.
		var otherTaskID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, originator_user_id, accountable_user_id, originator_source)
			VALUES ($1, $2, $3, 'running', 0, $4, $4, 'member')
			RETURNING id::text
		`, agID, rtID, localIssueID, otherGuest.ID).Scan(&otherTaskID); err != nil {
			t.Fatalf("insert other-originator task: %v", err)
		}
		otherMatToken, err := auth.GenerateAgentTaskToken()
		if err != nil {
			t.Fatalf("GenerateAgentTaskToken other: %v", err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour')
		`, auth.HashToken(otherMatToken), otherTaskID, agID, guestLocalWS.ID, guestUser.ID); err != nil {
			t.Fatalf("insert other task_token: %v", err)
		}
		t.Cleanup(func() {
			_, _ = testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, auth.HashToken(otherMatToken))
		})
		rOtherCtxList := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/workspaces", otherMatToken, nil, nil)
		if rOtherCtxList.StatusCode != http.StatusForbidden {
			t.Fatalf("other-originator mat_ peer context list = %d, want 403", rOtherCtxList.StatusCode)
		}
		rOtherCtxList.Body.Close()
		rOtherCtxIssues := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues", otherMatToken, nil, nil)
		if rOtherCtxIssues.StatusCode != http.StatusForbidden {
			t.Fatalf("other-originator mat_ peer context issues = %d, want 403", rOtherCtxIssues.StatusCode)
		}
		rOtherCtxIssues.Body.Close()

		// mat_ cannot access peer mount via normal PeerProxy.
		rMatProxy := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/issues", matToken, map[string]string{"X-Workspace-Slug": mount.LocalSlug}, nil)
		if rMatProxy.StatusCode != http.StatusNotFound && rMatProxy.StatusCode != http.StatusForbidden {
			t.Fatalf("mat_ via PeerProxy = %d, want 403 or 404", rMatProxy.StatusCode)
		}
		rMatProxy.Body.Close()

		// Private project isolation across PeerProxy, Asset Proxy, and mat_ Agent Context Gateway.
		t.Run("PrivateProjectIsolation", func(t *testing.T) {
			rCreatePrivProj := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/projects", hostOwnerJWT,
				map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
					"title":      "Host Secret Project",
					"visibility": "private",
				})
			if rCreatePrivProj.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(rCreatePrivProj.Body)
				t.Fatalf("create private project = %d: %s", rCreatePrivProj.StatusCode, b)
			}
			var privProj struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(rCreatePrivProj.Body).Decode(&privProj)
			rCreatePrivProj.Body.Close()

			rCreatePrivIssue := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issues", hostOwnerJWT,
				map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
					"title":      "Secret Project Issue",
					"project_id": privProj.ID,
					"status":     "todo",
				})
			if rCreatePrivIssue.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(rCreatePrivIssue.Body)
				t.Fatalf("create private project issue = %d: %s", rCreatePrivIssue.StatusCode, b)
			}
			var privIssue struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(rCreatePrivIssue.Body).Decode(&privIssue)
			rCreatePrivIssue.Body.Close()

			rCreatePrivComment := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/issues/"+privIssue.ID+"/comments", hostOwnerJWT,
				map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
					"content": "Secret project comment",
				})
			if rCreatePrivComment.StatusCode != http.StatusCreated {
				b, _ := io.ReadAll(rCreatePrivComment.Body)
				t.Fatalf("create private project comment = %d: %s", rCreatePrivComment.StatusCode, b)
			}
			rCreatePrivComment.Body.Close()

			privProjAttKey := "workspaces/" + util.UUIDToString(sharedWS.ID) + "/att-private-proj.png"
			privProjAttBytes := []byte("\x89PNG\r\n\x1a\nPRIVATE-PROJECT-ASSET")
			_, _ = hostStorage.Upload(ctx, privProjAttKey, privProjAttBytes, "image/png", "secret-proj.png")
			privProjAtt, err := queries.CreateAttachment(ctx, db.CreateAttachmentParams{
				ID:           dbid.NewV7(),
				WorkspaceID:  sharedWS.ID,
				IssueID:      util.MustParseUUID(privIssue.ID),
				UploaderType: "member",
				UploaderID:   hostOwner.ID,
				Filename:     "secret-proj.png",
				Url:          "https://stub.local/" + privProjAttKey,
				ContentType:  "image/png",
				SizeBytes:    int64(len(privProjAttBytes)),
			})
			if err != nil {
				t.Fatalf("CreateAttachment privProjAtt: %v", err)
			}
			privAttProxyPath := "/api/peer/mounts/" + mount.ID + "/assets/api/attachments/" + util.UUIDToString(privProjAtt.ID) + "/download"

			// Outsider guestUser (workspace member, not in private project) sees 404 everywhere.
			for _, tc := range []struct {
				name  string
				url   string
				token string
				hdrs  map[string]string
			}{
				{"PeerProxy/project", guestSrv.URL + "/api/projects/" + privProj.ID, guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}},
				{"PeerProxy/issue", guestSrv.URL + "/api/issues/" + privIssue.ID, guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}},
				{"PeerProxy/comments", guestSrv.URL + "/api/issues/" + privIssue.ID + "/comments", guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}},
				{"PeerAsset/attachment", guestSrv.URL + privAttProxyPath, guestJWT, nil},
				{"PeerContext/project", guestSrv.URL + "/api/peer/context/" + mount.LocalSlug + "/projects/" + privProj.ID, matToken, nil},
				{"PeerContext/issue", guestSrv.URL + "/api/peer/context/" + mount.LocalSlug + "/issues/" + privIssue.ID, matToken, nil},
				{"PeerContext/comments", guestSrv.URL + "/api/peer/context/" + mount.LocalSlug + "/issues/" + privIssue.ID + "/comments", matToken, nil},
			} {
				r := peerTestRequest(t, http.MethodGet, tc.url, tc.token, tc.hdrs, nil)
				bodyBytes, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if r.StatusCode != http.StatusNotFound {
					t.Fatalf("%s for non-member of private project = %d (%s), want 404", tc.name, r.StatusCode, strings.TrimSpace(string(bodyBytes)))
				}
			}

			// List endpoints over /api/peer/context must also omit private projects and their issues.
			rListProj := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/projects", matToken, nil, nil)
			listProjBody, _ := io.ReadAll(rListProj.Body)
			rListProj.Body.Close()
			if rListProj.StatusCode != http.StatusOK || strings.Contains(string(listProjBody), privProj.ID) {
				t.Fatalf("peer context list projects leaked private project: status=%d body=%s", rListProj.StatusCode, listProjBody)
			}
			rListIss := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues", matToken, nil, nil)
			listIssBody, _ := io.ReadAll(rListIss.Body)
			rListIss.Body.Close()
			if rListIss.StatusCode != http.StatusOK || strings.Contains(string(listIssBody), privIssue.ID) {
				t.Fatalf("peer context list issues leaked private issue: status=%d body=%s", rListIss.StatusCode, listIssBody)
			}

			// Control: once guestUser is added to the private project on Host A, all endpoints succeed.
			if _, err := testPool.Exec(ctx, `
				INSERT INTO project_member (workspace_id, project_id, user_id)
				VALUES ($1, $2, $3)
			`, sharedWS.ID, util.MustParseUUID(privProj.ID), guestUser.ID); err != nil {
				t.Fatalf("insert project_member for guestUser: %v", err)
			}
			rAttOK := peerTestRequest(t, http.MethodGet, guestSrv.URL+privAttProxyPath, guestJWT, nil, nil)
			attOKBytes, _ := io.ReadAll(rAttOK.Body)
			rAttOK.Body.Close()
			if rAttOK.StatusCode != http.StatusOK || !bytes.Equal(attOKBytes, privProjAttBytes) {
				t.Fatalf("PeerAsset after joining private project = %d len=%d, want 200 exact bytes", rAttOK.StatusCode, len(attOKBytes))
			}
			rCtxProjOK := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/projects/"+privProj.ID, matToken, nil, nil)
			rCtxProjOK.Body.Close()
			if rCtxProjOK.StatusCode != http.StatusOK {
				t.Fatalf("PeerContext/project after joining private project = %d, want 200", rCtxProjOK.StatusCode)
			}
			rCtxIssOK := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/issues/"+privIssue.ID, matToken, nil, nil)
			rCtxIssOK.Body.Close()
			if rCtxIssOK.StatusCode != http.StatusOK {
				t.Fatalf("PeerContext/issue after joining private project = %d, want 200", rCtxIssOK.StatusCode)
			}
		})
	})

	// Also verify ClaimTask populates PeerWorkspaces ONLY when task originator == runtime owner (P0-4).
	t.Run("ClaimTaskPopulatesPeerWorkspaces", func(t *testing.T) {
		var rtID, agID, localIssueID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, device_info, metadata, owner_id)
			VALUES ($1, 'claim-rt', 'local', 'codex', 'online', 'test', '{}', $2)
			RETURNING id::text
		`, guestLocalWS.ID, guestUser.ID).Scan(&rtID); err != nil {
			t.Fatalf("insert claim runtime: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id)
			VALUES ($1, 'claim-agent', 'local', $2, $3)
			RETURNING id::text
		`, guestLocalWS.ID, rtID, guestUser.ID).Scan(&agID); err != nil {
			t.Fatalf("insert claim agent: %v", err)
		}
		if err := testPool.QueryRow(ctx, `
			INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, number)
			VALUES ($1, 'Claim Peer Brief Issue', 'todo', 'medium', 'member', $2, 2)
			RETURNING id::text
		`, guestLocalWS.ID, guestUser.ID).Scan(&localIssueID); err != nil {
			t.Fatalf("insert claim issue: %v", err)
		}
		rawPAT, err := auth.GeneratePATToken()
		if err != nil {
			t.Fatalf("GeneratePATToken: %v", err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO personal_access_token (user_id, name, token_hash, token_prefix)
			VALUES ($1, 'peer-claim-pat', $2, $3)
		`, guestUser.ID, auth.HashToken(rawPAT), rawPAT[:12]); err != nil {
			t.Fatalf("insert PAT: %v", err)
		}

		// First: task originated by another user must NOT receive owner's PeerWorkspaces.
		if _, err := testPool.Exec(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, originator_user_id, accountable_user_id, originator_source)
			VALUES ($1, $2, $3, 'queued', 0, $4, $4, 'member')
		`, agID, rtID, localIssueID, otherGuest.ID); err != nil {
			t.Fatalf("insert other-originator queued task: %v", err)
		}
		rClaimOther := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/daemon/runtimes/"+rtID+"/tasks/claim", rawPAT, nil, map[string]any{})
		if rClaimOther.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rClaimOther.Body)
			t.Fatalf("claim other task = %d: %s", rClaimOther.StatusCode, b)
		}
		var claimedOther struct {
			Task struct {
				PeerWorkspaces []handler.PeerWorkspaceBrief `json:"peer_workspaces"`
			} `json:"task"`
		}
		_ = json.NewDecoder(rClaimOther.Body).Decode(&claimedOther)
		rClaimOther.Body.Close()
		if len(claimedOther.Task.PeerWorkspaces) != 0 {
			t.Fatalf("other-originator task must not receive owner PeerWorkspaces, got %+v", claimedOther.Task.PeerWorkspaces)
		}

		// Second: task originated by the runtime owner (on a distinct issue so
		// idx_one_pending_task_per_issue_agent_thread stays satisfied) receives PeerWorkspaces.
		var localIssueID2 string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, number)
			VALUES ($1, 'Claim Peer Brief Issue 2', 'todo', 'medium', 'member', $2, 3)
			RETURNING id::text
		`, guestLocalWS.ID, guestUser.ID).Scan(&localIssueID2); err != nil {
			t.Fatalf("insert claim issue 2: %v", err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, originator_user_id, accountable_user_id, originator_source)
			VALUES ($1, $2, $3, 'queued', 0, $4, $4, 'member')
		`, agID, rtID, localIssueID2, guestUser.ID); err != nil {
			t.Fatalf("insert owner-originator queued task: %v", err)
		}
		rClaim := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/daemon/runtimes/"+rtID+"/tasks/claim", rawPAT, nil, map[string]any{})
		if rClaim.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(rClaim.Body)
			t.Fatalf("claim task = %d: %s", rClaim.StatusCode, b)
		}
		var claimed struct {
			Task struct {
				PeerWorkspaces []handler.PeerWorkspaceBrief `json:"peer_workspaces"`
			} `json:"task"`
		}
		_ = json.NewDecoder(rClaim.Body).Decode(&claimed)
		rClaim.Body.Close()
		if len(claimed.Task.PeerWorkspaces) != 1 || claimed.Task.PeerWorkspaces[0].Slug != mount.LocalSlug || claimed.Task.PeerWorkspaces[0].Origin != hostSrv.URL {
			t.Fatalf("expected claimed task PeerWorkspaces=[%s], got %+v", mount.LocalSlug, claimed.Task.PeerWorkspaces)
		}
	})

	// --- 3.5 Security Guards: Workspace-Bound PAT, WeTalk Human-Only, Peer Context Private Doc Isolation ---
	t.Run("SecurityGuardsAndPrivacy", func(t *testing.T) {
		// P0-1: A workspace-bound PAT (mul_) scoped to guestLocalWS must be
		// rejected on PeerProxyMiddleware, /api/peer/context/*, and /api/peer/mounts/*.
		rPAT := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/tokens", guestJWT, nil, map[string]any{
			"name":         "bound-local-pat",
			"workspace_id": util.UUIDToString(guestLocalWS.ID),
		})
		if rPAT.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rPAT.Body)
			t.Fatalf("create workspace-bound PAT = %d: %s", rPAT.StatusCode, b)
		}
		var patResp struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(rPAT.Body).Decode(&patResp)
		rPAT.Body.Close()

		for _, tc := range []struct {
			name    string
			method  string
			url     string
			headers map[string]string
		}{
			{"PeerProxyMiddleware", http.MethodGet, guestSrv.URL + "/api/issues", map[string]string{"X-Workspace-Slug": mount.LocalSlug}},
			{"PeerContextWorkspaces", http.MethodGet, guestSrv.URL + "/api/peer/context/workspaces", nil},
			{"PeerContextIssues", http.MethodGet, guestSrv.URL + "/api/peer/context/" + mount.LocalSlug + "/issues", nil},
			{"PeerMountsList", http.MethodGet, guestSrv.URL + "/api/peer/mounts", nil},
		} {
			resp := peerTestRequest(t, tc.method, tc.url, patResp.Token, tc.headers, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("workspace-bound PAT on %s = %d, want 403", tc.name, resp.StatusCode)
			}
		}

		// P0-2: WeTalk management routes must reject machine actors (mpt_).
		rWTList := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/wetalk/installations", guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}, nil)
		rWTList.Body.Close()
		if rWTList.StatusCode != http.StatusForbidden {
			t.Fatalf("proxied mpt_ GET /wetalk/installations = %d, want 403", rWTList.StatusCode)
		}

		// P0-5: Peer Context docs gateway must never expose the Host user's
		// private docs, even if caller sends ?scope=private or ?scope=all.
		rPrivDoc := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/docs", guestJWT, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
			"title":      "Guest Private Draft On Host",
			"content":    "top secret draft",
			"visibility": "private",
		})
		if rPrivDoc.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rPrivDoc.Body)
			t.Fatalf("create private doc on host = %d: %s", rPrivDoc.StatusCode, b)
		}
		var privDoc struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(rPrivDoc.Body).Decode(&privDoc)
		rPrivDoc.Body.Close()

		rPubDoc := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/docs", guestJWT, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, map[string]any{
			"title":      "Guest Workspace Doc On Host",
			"content":    "shared team spec",
			"visibility": "workspace",
		})
		if rPubDoc.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rPubDoc.Body)
			t.Fatalf("create workspace doc on host = %d: %s", rPubDoc.StatusCode, b)
		}
		var pubDoc struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(rPubDoc.Body).Decode(&pubDoc)
		rPubDoc.Body.Close()

		rListDocs := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/docs?scope=private", guestJWT, nil, nil)
		rawListDocs, _ := io.ReadAll(rListDocs.Body)
		rListDocs.Body.Close()
		if rListDocs.StatusCode != http.StatusOK {
			t.Fatalf("peer context list docs = %d: %s", rListDocs.StatusCode, rawListDocs)
		}
		if strings.Contains(string(rawListDocs), privDoc.ID) {
			t.Fatalf("peer context list docs leaked private doc %s: %s", privDoc.ID, rawListDocs)
		}
		if !strings.Contains(string(rawListDocs), pubDoc.ID) {
			t.Fatalf("peer context list docs missing workspace doc %s: %s", pubDoc.ID, rawListDocs)
		}

		rGetPriv := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/docs/"+privDoc.ID, guestJWT, nil, nil)
		rGetPriv.Body.Close()
		if rGetPriv.StatusCode != http.StatusNotFound {
			t.Fatalf("peer context get private doc = %d, want 404", rGetPriv.StatusCode)
		}

		rGetPub := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/context/"+mount.LocalSlug+"/docs/"+pubDoc.ID, guestJWT, nil, nil)
		rGetPub.Body.Close()
		if rGetPub.StatusCode != http.StatusOK {
			t.Fatalf("peer context get workspace doc = %d, want 200", rGetPub.StatusCode)
		}
	})

	// --- 4. Host Revocation Marks Mount Revoked Immediately, Guest Disconnect Calls revoke-self ---
	rGrants := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/grants", hostOwnerJWT, nil, nil)
	var grants []handler.PeerGrantResponse
	_ = json.NewDecoder(rGrants.Body).Decode(&grants)
	rGrants.Body.Close()
	var activeGrantID string
	for _, g := range grants {
		if g.RevokedAt == nil && g.PeerInstanceName == guestSrv.URL {
			activeGrantID = g.ID
			break
		}
	}
	if activeGrantID == "" {
		t.Fatalf("expected an active peer grant for %s on host, got %+v", guestSrv.URL, grants)
	}

	// P0-5: Open a live WS tunnel BEFORE revoking the active grant and verify
	// that host revocation immediately drops the existing connection.
	wsRevokeURL := "ws" + strings.TrimPrefix(guestSrv.URL, "http") + "/ws?workspace_slug=" + mount.LocalSlug
	liveWS, _, err := websocket.DefaultDialer.Dial(wsRevokeURL, nil)
	if err != nil {
		t.Fatalf("dial live WS before revoke: %v", err)
	}
	defer liveWS.Close()
	authFrame, _ := json.Marshal(map[string]any{
		"type":    "auth",
		"payload": map[string]string{"token": guestJWT},
	})
	if err := liveWS.WriteMessage(websocket.TextMessage, authFrame); err != nil {
		t.Fatalf("write auth frame before revoke: %v", err)
	}
	_ = liveWS.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, ackRaw, err := liveWS.ReadMessage(); err != nil || !strings.Contains(string(ackRaw), `"auth_ack"`) {
		t.Fatalf("expected auth_ack before revoke, got %q err=%v", ackRaw, err)
	}

	// Revoke on Host A.
	rRev := peerTestRequest(t, http.MethodDelete, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/grants/"+activeGrantID, hostOwnerJWT, nil, nil)
	if rRev.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke active grant = %d", rRev.StatusCode)
	}
	rRev.Body.Close()

	// The pre-existing WS connection must close promptly after grant revocation.
	_ = liveWS.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, msg, readErr := liveWS.ReadMessage(); readErr == nil {
		t.Fatalf("expected live WS to disconnect on grant revocation, but read message: %s", msg)
	}

	// Next request via Guest B returns 401 and updates mount status to "revoked".
	rAfter := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/issues", guestJWT, map[string]string{"X-Workspace-Slug": mount.LocalSlug}, nil)
	if rAfter.StatusCode != http.StatusUnauthorized {
		t.Fatalf("proxied GET after host revoke = %d, want 401", rAfter.StatusCode)
	}
	rAfter.Body.Close()

	rMounts := peerTestRequest(t, http.MethodGet, guestSrv.URL+"/api/peer/mounts", guestJWT, nil, nil)
	var mountsAfter []handler.PeerMountResponse
	_ = json.NewDecoder(rMounts.Body).Decode(&mountsAfter)
	rMounts.Body.Close()
	if len(mountsAfter) != 1 || mountsAfter[0].Status != "revoked" {
		t.Fatalf("expected mount status=revoked after 401, got %+v", mountsAfter)
	}

	// Reconnect cleanly, then test guest-side DELETE triggers host revoke-self.
	rInv2 := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
		"invitee_email": guestUser.Email,
		"role":          "member",
		"access_mode":   "read_write",
	})
	var rwInv2 handler.PeerInviteResponse
	_ = json.NewDecoder(rInv2.Body).Decode(&rwInv2)
	rInv2.Body.Close()

	rConn2 := peerTestRequest(t, http.MethodPost, guestSrv.URL+"/api/peer/mounts/connect", guestJWT, nil, map[string]any{
		"pairing_code": rwInv2.PairingCode,
	})
	if rConn2.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(rConn2.Body)
		t.Fatalf("reconnect mount = %d: %s", rConn2.StatusCode, b)
	}
	var mount2 handler.PeerMountResponse
	_ = json.NewDecoder(rConn2.Body).Decode(&mount2)
	rConn2.Body.Close()

	rDelMount := peerTestRequest(t, http.MethodDelete, guestSrv.URL+"/api/peer/mounts/"+mount2.ID, guestJWT, nil, nil)
	if rDelMount.StatusCode != http.StatusNoContent {
		t.Fatalf("delete mount = %d, want 204", rDelMount.StatusCode)
	}
	rDelMount.Body.Close()

	// Verify all grants belonging to guestSrv on Host A are now revoked (including the one revoked via async revoke-self).
	deadline := time.Now().Add(3 * time.Second)
	for {
		rGrantsFinal := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/grants", hostOwnerJWT, nil, nil)
		var grantsFinal []handler.PeerGrantResponse
		_ = json.NewDecoder(rGrantsFinal.Body).Decode(&grantsFinal)
		rGrantsFinal.Body.Close()
		allRevoked := true
		for _, g := range grantsFinal {
			if g.PeerInstanceName == guestSrv.URL && g.RevokedAt == nil {
				allRevoked = false
				break
			}
		}
		if allRevoked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected all guestSrv grants to be revoked via async revoke-self, got %+v", grantsFinal)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// P0-3: Verify removing a workspace member revokes their peer_grants so a
	// re-invited user cannot silently resurrect an old mpt_ token.
	t.Run("RemoveMemberRevokesPeerGrants", func(t *testing.T) {
		rInvRM := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "member",
			"access_mode":   "read_only",
		})
		var invRM handler.PeerInviteResponse
		_ = json.NewDecoder(rInvRM.Body).Decode(&invRM)
		rInvRM.Body.Close()
		pRM, _ := peer.DecodePairingCode(invRM.PairingCode)
		rRedRM := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               pRM.Code,
			"peer_instance_name": "member-revoke-test",
			"requester_email":    guestUser.Email,
		})
		var redRM struct {
			PeerToken string `json:"peer_token"`
		}
		_ = json.NewDecoder(rRedRM.Body).Decode(&redRM)
		rRedRM.Body.Close()

		memberRow, err := queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
			UserID:      guestUser.ID,
			WorkspaceID: sharedWS.ID,
		})
		if err != nil {
			t.Fatalf("lookup guestUser member row: %v", err)
		}
		rDelMem := peerTestRequest(t, http.MethodDelete, hostSrv.URL+"/api/workspaces/"+util.UUIDToString(sharedWS.ID)+"/members/"+util.UUIDToString(memberRow.ID), hostOwnerJWT, nil, nil)
		if rDelMem.StatusCode != http.StatusNoContent {
			b, _ := io.ReadAll(rDelMem.Body)
			t.Fatalf("remove member = %d: %s", rDelMem.StatusCode, b)
		}
		rDelMem.Body.Close()

		// Re-add member directly to simulate a later re-invite: old mpt_ MUST stay 401.
		_, _ = queries.CreateMember(ctx, db.CreateMemberParams{WorkspaceID: sharedWS.ID, UserID: guestUser.ID, Role: "member"})
		rRevived := peerTestRequest(t, http.MethodGet, hostSrv.URL+"/api/issues", redRM.PeerToken, map[string]string{"X-Workspace-Slug": sharedWS.Slug}, nil)
		rRevived.Body.Close()
		if rRevived.StatusCode != http.StatusUnauthorized {
			t.Fatalf("old mpt_ after member removal + re-add = %d, want 401", rRevived.StatusCode)
		}
	})

	// P0-6: Verify DeleteWorkspace sweeps peer_invites and peer_grants cleanly
	// without relying on foreign key cascades.
	t.Run("DeleteWorkspaceSweepsPeerTables", func(t *testing.T) {
		rCreate := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces", hostOwnerJWT, nil, map[string]any{
			"name": "Temp Sweep Lab",
			"slug": "temp-sweep-" + suffix,
		})
		if rCreate.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(rCreate.Body)
			t.Fatalf("create temp workspace = %d: %s", rCreate.StatusCode, b)
		}
		var tempWS handler.WorkspaceResponse
		_ = json.NewDecoder(rCreate.Body).Decode(&tempWS)
		rCreate.Body.Close()

		rInvTmp := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/workspaces/"+tempWS.ID+"/peer/invites", hostOwnerJWT, nil, map[string]any{
			"invitee_email": guestUser.Email,
			"role":          "member",
			"access_mode":   "read_only",
		})
		var invTmp handler.PeerInviteResponse
		_ = json.NewDecoder(rInvTmp.Body).Decode(&invTmp)
		rInvTmp.Body.Close()
		pTmp, _ := peer.DecodePairingCode(invTmp.PairingCode)
		rRedTmp := peerTestRequest(t, http.MethodPost, hostSrv.URL+"/api/peer/pair/redeem", "", nil, map[string]any{
			"code":               pTmp.Code,
			"peer_instance_name": "sweep-test",
			"requester_email":    guestUser.Email,
		})
		rRedTmp.Body.Close()

		rDelWS := peerTestRequest(t, http.MethodDelete, hostSrv.URL+"/api/workspaces/"+tempWS.ID, hostOwnerJWT, nil, nil)
		if rDelWS.StatusCode != http.StatusNoContent {
			b, _ := io.ReadAll(rDelWS.Body)
			t.Fatalf("DELETE temp workspace = %d: %s", rDelWS.StatusCode, b)
		}
		rDelWS.Body.Close()

		var invCnt, grantCnt int
		_ = testPool.QueryRow(ctx, `SELECT count(*) FROM peer_invites WHERE workspace_id = $1`, util.MustParseUUID(tempWS.ID)).Scan(&invCnt)
		_ = testPool.QueryRow(ctx, `SELECT count(*) FROM peer_grants WHERE workspace_id = $1`, util.MustParseUUID(tempWS.ID)).Scan(&grantCnt)
		if invCnt != 0 || grantCnt != 0 {
			t.Fatalf("expected 0 peer_invites and 0 peer_grants after DeleteWorkspace, got invites=%d grants=%d", invCnt, grantCnt)
		}
	})
}
