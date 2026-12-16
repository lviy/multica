package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/wetalk"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWeTalkHandlersWhenUnconfigured(t *testing.T) {
	h := &Handler{}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/installations", nil)
	h.ListWeTalkInstallations(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListWeTalkInstallations status = %d, want 200", rec.Code)
	}
	var listResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp["configured"] != false || listResp["install_supported"] != false {
		t.Fatalf("unexpected unconfigured response: %+v", listResp)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/install", strings.NewReader(`{}`))
	h.RegisterWeTalkBot(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("RegisterWeTalkBot status = %d, want 503", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/installations/22222222-2222-4222-8222-222222222222", nil)
	h.RevokeWeTalkInstallation(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("RevokeWeTalkInstallation status = %d, want 503", rec.Code)
	}
}

func TestWeTalkInstallationResponseOmitsSecrets(t *testing.T) {
	box, err := secretbox.New(bytes.Repeat([]byte{0x42}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, err := wetalk.EncodeConfig(wetalk.InstallConfig{
		AppID:             "a_knot_b8b40eb670",
		ServerURL:         "https://testweb.weread.qq.com/oden",
		BotName:           "丑橘",
		ProjectIDs:        []string{"proj-1"},
		AllowedSenderVIDs: []string{"2199025088954"},
		ReplyBack:         true,
	}, "oden_ak_super_secret", box)
	if err != nil {
		t.Fatal(err)
	}
	resp := wetalkInstallationToResponse(db.ChannelInstallation{
		ID:              util.MustParseUUID("22222222-2222-4222-8222-222222222222"),
		WorkspaceID:     util.MustParseUUID("11111111-1111-4111-8111-111111111111"),
		AgentID:         util.MustParseUUID("33333333-3333-4333-8333-333333333333"),
		InstallerUserID: util.MustParseUUID("55555555-5555-4555-8555-555555555555"),
		Status:          "active",
		Config:          rawCfg,
	})
	wire, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "oden_ak_super_secret") || strings.Contains(string(wire), "api_key") {
		t.Fatalf("response leaked secret material: %s", wire)
	}
	if resp.AppID != "a_knot_b8b40eb670" || resp.BotName != "丑橘" || !resp.ReplyBack {
		t.Fatalf("unexpected response fields: %+v", resp)
	}
}

// TestIssueListingQueriesExcludeWeTalkChat guards that all default issue board
// and search queries filter out hidden origin_type = 'wetalk_chat' issues.
func TestIssueListingQueriesExcludeWeTalkChat(t *testing.T) {
	issueGo, err := os.ReadFile("issue.go")
	if err != nil {
		t.Fatalf("read issue.go: %v", err)
	}
	const predicate = "i.origin_type IS DISTINCT FROM 'wetalk_chat'"
	if got := strings.Count(string(issueGo), predicate); got != 3 {
		t.Fatalf("expected %q in SearchIssues, ListIssues, and ListGroupedIssues (3 places), found %d", predicate, got)
	}
	issueSQL, err := os.ReadFile("../../pkg/db/queries/issue.sql")
	if err != nil {
		t.Fatalf("read issue.sql: %v", err)
	}
	if got := strings.Count(string(issueSQL), predicate); got != 3 {
		t.Fatalf("expected %q in ListIssues, ListOpenIssues, and CountIssues (3 places), found %d", predicate, got)
	}
}
