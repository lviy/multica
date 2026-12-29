package peer

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPairingCodeRoundTripAndValidation(t *testing.T) {
	code, err := GenerateOneTimeCode()
	if err != nil {
		t.Fatalf("GenerateOneTimeCode: %v", err)
	}
	if len(code) < 20 {
		t.Fatalf("expected high-entropy code, got len=%d", len(code))
	}

	encoded, err := EncodePairingCode("http://10.0.0.5:8080/", code)
	if err != nil {
		t.Fatalf("EncodePairingCode: %v", err)
	}
	if !strings.HasPrefix(encoded, PairingCodePrefix) {
		t.Fatalf("expected prefix %q, got %q", PairingCodePrefix, encoded)
	}

	decoded, err := DecodePairingCode("  " + encoded + "\n")
	if err != nil {
		t.Fatalf("DecodePairingCode: %v", err)
	}
	if decoded.URL != "http://10.0.0.5:8080" || decoded.Code != code {
		t.Fatalf("unexpected decoded payload: %+v", decoded)
	}

	badInputs := []string{
		"",
		"not-a-code",
		"mpeer1_!!!notbase64!!!",
		"mpeer1_" + base64.RawURLEncoding.EncodeToString([]byte(`{"u":"file:///etc/passwd","c":"abc"}`)),
		"mpeer1_" + base64.RawURLEncoding.EncodeToString([]byte(`{"u":"http://169.254.169.254","c":"abc"}`)),
		"mpeer1_" + base64.RawURLEncoding.EncodeToString([]byte(`{"u":"http://10.0.0.5:8080","c":""}`)),
	}
	for _, bad := range badInputs {
		if _, err := DecodePairingCode(bad); err == nil {
			t.Errorf("expected error for bad pairing code %q, got nil", bad)
		}
	}
}

func TestValidateRemoteURL(t *testing.T) {
	good := []struct {
		in   string
		want string
	}{
		{"http://127.0.0.1:8080/", "http://127.0.0.1:8080"},
		{"HTTPS://peer.example.com/sub/", "https://peer.example.com/sub"},
		{"http://192.168.1.20:8080", "http://192.168.1.20:8080"},
	}
	for _, tc := range good {
		got, err := validateRemoteURL(tc.in)
		if err != nil {
			t.Errorf("validateRemoteURL(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("validateRemoteURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	bad := []string{
		"",
		"ftp://example.com",
		"javascript:alert(1)",
		"http://user:pass@example.com",
		"http://example.com?foo=bar",
		"http://example.com#frag",
		"http://169.254.169.254",
		"http://169.254.170.2",
		"http://100.100.100.200",
		"http://metadata.google.internal",
		"http://[fd00:ec2::254]",
	}
	for _, in := range bad {
		if _, err := validateRemoteURL(in); err == nil {
			t.Errorf("validateRemoteURL(%q) expected error, got nil", in)
		}
	}
}

func TestIsSelfURL(t *testing.T) {
	if !IsSelfURL("http://127.0.0.1:8080", "http://127.0.0.1:8080/") {
		t.Fatal("expected exact match to be detected as self")
	}
	if !IsSelfURL("http://example.com", "example.com:80") {
		t.Fatal("expected default port match to be detected as self")
	}
	if !IsSelfURL("https://example.com:443", "https://example.com") {
		t.Fatal("expected https default port match to be detected as self")
	}
	if IsSelfURL("http://127.0.0.1:8081", "http://127.0.0.1:8080", "127.0.0.1:8080") {
		t.Fatal("different port on loopback must not be detected as self")
	}
}

func TestLoadSecretBoxPriorityAndDerivation(t *testing.T) {
	key1 := make([]byte, 32)
	key2 := make([]byte, 32)
	_, _ = rand.Read(key1)
	_, _ = rand.Read(key2)
	b64Key1 := base64.StdEncoding.EncodeToString(key1)
	b64Key2 := base64.StdEncoding.EncodeToString(key2)

	t.Setenv(peerSecretKeyEnv, "")
	t.Setenv(vcsSecretKeyEnv, "")
	if _, _, err := LoadSecretBox(); err == nil {
		t.Fatal("expected error when neither key is set")
	}

	t.Setenv(vcsSecretKeyEnv, b64Key1)
	boxDerived, src, err := LoadSecretBox()
	if err != nil {
		t.Fatalf("LoadSecretBox derived failed: %v", err)
	}
	if !strings.Contains(src, vcsSecretKeyEnv) {
		t.Fatalf("expected VCS derived source, got %q", src)
	}
	sealed, err := boxDerived.Seal([]byte("mpt_secret"))
	if err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	opened, err := boxDerived.Open(sealed)
	if err != nil || string(opened) != "mpt_secret" {
		t.Fatalf("Open failed: %q, err=%v", opened, err)
	}

	// Explicit MULTICA_PEER_SECRET_KEY takes priority over VCS key.
	t.Setenv(peerSecretKeyEnv, b64Key2)
	boxExplicit, src, err := LoadSecretBox()
	if err != nil {
		t.Fatalf("LoadSecretBox explicit failed: %v", err)
	}
	if src != peerSecretKeyEnv {
		t.Fatalf("expected source %q, got %q", peerSecretKeyEnv, src)
	}
	if _, err := boxExplicit.Open(sealed); err == nil {
		t.Fatal("explicit key must not decrypt ciphertext sealed by derived VCS key")
	}

	// Malformed MULTICA_PEER_SECRET_KEY must fail fast instead of silently
	// falling back to MULTICA_VCS_SECRET_KEY.
	t.Setenv(peerSecretKeyEnv, "not-valid-base64-key")
	if _, _, err := LoadSecretBox(); err == nil {
		t.Fatal("expected LoadSecretBox to fail fast when MULTICA_PEER_SECRET_KEY is malformed")
	}
}

func TestUnrewriteJSONBodyAndPreservesMarkdown(t *testing.T) {
	input := `{"description":"> Quote & see ![img](/api/peer/mounts/m-1/assets/api/attachments/att-1/download) and ![av](/api/peer/mounts/m-1/assets/api/avatars/s1/k.png) and other /api/peer/mounts/m-2/assets/api/attachments/att-2/download"}`
	out := unrewriteJSONBody([]byte(input), "m-1")
	if strings.Contains(string(out), `\u003e`) || strings.Contains(string(out), `\u0026`) {
		t.Fatalf("unrewriteJSONBody unexpectedly HTML-escaped markdown: %s", out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("Unmarshal unrewritten JSON: %v", err)
	}
	want := "> Quote & see ![img](/api/attachments/att-1/download) and ![av](/api/avatars/s1/k.png) and other /api/peer/mounts/m-2/assets/api/attachments/att-2/download"
	if got["description"] != want {
		t.Fatalf("description = %q, want %q", got["description"], want)
	}
}

func TestCrossHostRedirectToLoopbackBlocked(t *testing.T) {
	loopbackTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("internal-secret"))
	}))
	defer loopbackTarget.Close()

	// Simulate a cross-host redirect by hitting a distinct loopback host:port
	// (different Host triggers cross-host redirect check -> loopback blocked).
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loopbackTarget.URL+"/health/realtime", http.StatusFound)
	}))
	defer redirector.Close()

	client := NewHTTPClient(0, true)
	resp, err := client.Get(redirector.URL + "/asset")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected cross-host redirect to loopback to be blocked")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("unexpected redirect error: %v", err)
	}
}

func TestValidateAssetSubpath(t *testing.T) {
	good := []struct {
		in   string
		want string
	}{
		{"api/attachments/123/download", "/api/attachments/123/download"},
		{"/api/attachments/123/thumbnail", "/api/attachments/123/thumbnail"},
		{"api/avatars/sig123/workspaces/abc/a.png", "/api/avatars/sig123/workspaces/abc/a.png"},
	}
	for _, tc := range good {
		got, ok := validateAssetSubpath(tc.in)
		if !ok || got != tc.want {
			t.Errorf("validateAssetSubpath(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	bad := []string{
		"",
		"api/issues",
		"/api/tokens",
		"api/attachments/../issues",
		"api/avatars/../../etc/passwd",
		"api/attachments/123\\download",
		"api/attachments/123\x00",
	}
	for _, in := range bad {
		if got, ok := validateAssetSubpath(in); ok {
			t.Errorf("validateAssetSubpath(%q) expected false, got (%q, true)", in, got)
		}
	}
}

func TestRewriteJSONBodyAndWorkspaceOverlay(t *testing.T) {
	input := `{
		"id": "ws-1",
		"slug": "lviylab",
		"number": 42,
		"avatar_url": "/api/avatars/sig/key.png",
		"download_url": "http://host-a:8080/api/attachments/att-1/download",
		"description": "Look ![img](/api/attachments/att-2/download) and ![abs](http://host-a:8080/api/avatars/s2/k2.jpg) and already /api/peer/mounts/m-1/assets/api/attachments/att-3/download"
	}`

	out := rewriteJSONBody([]byte(input), "m-1", "http://host-a:8080", &workspaceOverlay{
		LocalSlug:      "lviylab-peer",
		MountID:        "m-1",
		Origin:         "http://host-a:8080",
		Role:           "member",
		AccessMode:     "read_write",
		Status:         "connected",
		AllowAgentRead: true,
	})

	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("Unmarshal rewritten JSON: %v", err)
	}
	if got["slug"] != "lviylab-peer" {
		t.Errorf("slug = %v, want lviylab-peer", got["slug"])
	}
	if got["is_peer"] != true || got["peer_mount_id"] != "m-1" || got["allow_agent_read"] != true {
		t.Errorf("missing peer overlay fields: %+v", got)
	}
	if got["avatar_url"] != "/api/peer/mounts/m-1/assets/api/avatars/sig/key.png" {
		t.Errorf("avatar_url = %v", got["avatar_url"])
	}
	if got["download_url"] != "/api/peer/mounts/m-1/assets/api/attachments/att-1/download" {
		t.Errorf("download_url = %v", got["download_url"])
	}
	desc := got["description"].(string)
	if !strings.Contains(desc, "![img](/api/peer/mounts/m-1/assets/api/attachments/att-2/download)") {
		t.Errorf("relative markdown attachment not rewritten: %s", desc)
	}
	if !strings.Contains(desc, "![abs](/api/peer/mounts/m-1/assets/api/avatars/s2/k2.jpg)") {
		t.Errorf("absolute markdown avatar not rewritten: %s", desc)
	}
	if strings.Contains(desc, "/assets/api/peer/mounts/") {
		t.Errorf("double-rewrote already-rewritten asset path: %s", desc)
	}
}

func TestProxyContextRejectsPrivateDocAndStripsCORS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "https://evil.example")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.URL.Path == "/api/docs/private-1" {
			_, _ = w.Write([]byte(`{"id":"private-1","title":"Secret","visibility":"private"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"public-1","title":"Shared","visibility":"workspace"}`))
	}))
	defer srv.Close()

	target := ProxyTarget{
		MountID:             "m-1",
		RemoteServerURL:     srv.URL,
		RemoteWorkspaceID:   "ws-1",
		RemoteWorkspaceSlug: "lab",
		PeerToken:           "mpt_test",
		RejectPrivateDoc:    true,
	}

	reqPriv := httptest.NewRequest(http.MethodGet, "/api/peer/context/lab/docs/private-1", nil)
	recPriv := httptest.NewRecorder()
	ProxyContextGET(srv.Client(), recPriv, reqPriv, "/api/docs/private-1", "scope=workspace", target)
	if recPriv.Code != http.StatusNotFound {
		t.Fatalf("private doc status = %d, want 404 (body=%s)", recPriv.Code, recPriv.Body.String())
	}
	if recPriv.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("remote CORS header leaked on private doc rejection: %q", recPriv.Header().Get("Access-Control-Allow-Origin"))
	}

	reqPub := httptest.NewRequest(http.MethodGet, "/api/peer/context/lab/docs/public-1", nil)
	recPub := httptest.NewRecorder()
	ProxyContextGET(srv.Client(), recPub, reqPub, "/api/docs/public-1", "scope=workspace", target)
	if recPub.Code != http.StatusOK {
		t.Fatalf("workspace doc status = %d, want 200", recPub.Code)
	}
	if recPub.Header().Get("Access-Control-Allow-Origin") != "" || recPub.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("remote CORS headers leaked: origin=%q creds=%q", recPub.Header().Get("Access-Control-Allow-Origin"), recPub.Header().Get("Access-Control-Allow-Credentials"))
	}
}

func TestProxyAssetCrossOrigin401DoesNotRevokeMount(t *testing.T) {
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer s3Srv.Close()

	hostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/attachments/s3/download" {
			http.Redirect(w, r, s3Srv.URL+"/signed-expired", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer hostSrv.Close()

	var statuses []string
	target := ProxyTarget{
		MountID:         "m-1",
		RemoteServerURL: hostSrv.URL,
		PeerToken:       "mpt_test",
		Status:          "connected",
		OnStatus: func(status, _ string) {
			statuses = append(statuses, status)
		},
	}

	// Redirected 401 from external object storage must NOT revoke the mount.
	rec1 := httptest.NewRecorder()
	ProxyAsset(hostSrv.Client(), rec1, httptest.NewRequest(http.MethodGet, "/", nil), "api/attachments/s3/download", target)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("s3 asset status = %d, want 401", rec1.Code)
	}
	if len(statuses) != 0 {
		t.Fatalf("cross-origin 401 unexpectedly updated mount status: %v", statuses)
	}

	// Direct same-origin 401 from the peer host MUST mark the mount revoked.
	rec2 := httptest.NewRecorder()
	ProxyAsset(hostSrv.Client(), rec2, httptest.NewRequest(http.MethodGet, "/", nil), "api/attachments/direct/download", target)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("host asset status = %d, want 401", rec2.Code)
	}
	if len(statuses) != 1 || statuses[0] != "revoked" {
		t.Fatalf("same-origin 401 statuses = %v, want [revoked]", statuses)
	}
}
