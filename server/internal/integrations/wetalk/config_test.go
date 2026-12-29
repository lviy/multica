package wetalk

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/util/secretbox"
)

func TestConfigSecretboxRoundTrip(t *testing.T) {
	box := newConfigTestBox(t)
	cfg := validInstallConfig()
	cfg.AppID = "  a_knot_b8b40eb670  "
	cfg.ServerURL = " https://testweb.weread.qq.com/oden/// "
	cfg.BotName = " 丑橘 "
	cfg.ProjectIDs = []string{" project-1 "}
	cfg.DocIDs = []string{" doc-1 "}
	cfg.AllowedSenderVIDs = []string{" 2199025088954 "}
	const apiKey = "oden_ak_test_secret"

	raw, err := encodeConfig(cfg, "  "+apiKey+"  ", box)
	if err != nil {
		t.Fatalf("encodeConfig: %v", err)
	}
	if bytes.Contains(raw, []byte(apiKey)) {
		t.Fatal("stored config contains the plaintext API key")
	}
	var stored installConfig
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("decode stored JSON: %v", err)
	}
	if stored.APIKeyEncrypted == "" {
		t.Fatal("api_key_encrypted is empty")
	}
	if _, err := base64.StdEncoding.DecodeString(stored.APIKeyEncrypted); err != nil {
		t.Fatalf("api_key_encrypted is not base64: %v", err)
	}

	credentials, err := decodeCredentials(raw, box)
	if err != nil {
		t.Fatalf("decodeCredentials: %v", err)
	}
	if credentials.APIKey != apiKey {
		t.Fatalf("API key = %q, want %q", credentials.APIKey, apiKey)
	}
	if credentials.AppID != "a_knot_b8b40eb670" {
		t.Errorf("AppID = %q", credentials.AppID)
	}
	if credentials.ServerURL != "https://testweb.weread.qq.com/oden" {
		t.Errorf("ServerURL = %q", credentials.ServerURL)
	}
	if credentials.BotName != "丑橘" {
		t.Errorf("BotName = %q", credentials.BotName)
	}
	if !reflect.DeepEqual(credentials.ProjectIDs, []string{"project-1"}) ||
		!reflect.DeepEqual(credentials.DocIDs, []string{"doc-1"}) ||
		!reflect.DeepEqual(credentials.AllowedSenderVIDs, []string{"2199025088954"}) {
		t.Errorf("normalized IDs were not preserved: %+v", credentials.installConfig)
	}
	if !credentials.ReplyBack {
		t.Error("ReplyBack was not preserved")
	}
}

func TestDecodePublicConfigOmitsSecrets(t *testing.T) {
	box := newConfigTestBox(t)
	raw, err := encodeConfig(validInstallConfig(), "oden_ak_test_secret", box)
	if err != nil {
		t.Fatalf("encodeConfig: %v", err)
	}
	var stored installConfig
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}

	public := DecodePublicConfig(raw)
	publicJSON, err := json.Marshal(public)
	if err != nil {
		t.Fatalf("marshal PublicConfig: %v", err)
	}
	for _, forbidden := range []string{"api_key", "oden_ak_test_secret", stored.APIKeyEncrypted} {
		if bytes.Contains(publicJSON, []byte(forbidden)) {
			t.Errorf("public config contains %q: %s", forbidden, publicJSON)
		}
	}
	if public.AppID != "a_knot_b8b40eb670" || public.ServerURL != "https://testweb.weread.qq.com/oden" ||
		public.BotName != "丑橘" || !public.ReplyBack {
		t.Errorf("unexpected public identity fields: %+v", public)
	}
	if !reflect.DeepEqual(public.ProjectIDs, []string{"project-1"}) ||
		!reflect.DeepEqual(public.AllowedSenderVIDs, []string{"2199025088954"}) {
		t.Errorf("unexpected public subscription fields: %+v", public)
	}
	if got := DecodePublicConfig(json.RawMessage("not-json")); !reflect.DeepEqual(got, PublicConfig{}) {
		t.Errorf("malformed config should produce zero PublicConfig, got %+v", got)
	}
}

func TestEncodeConfigValidation(t *testing.T) {
	box := newConfigTestBox(t)
	tests := []struct {
		name   string
		mutate func(*installConfig)
	}{
		{name: "missing app id", mutate: func(c *installConfig) { c.AppID = " " }},
		{name: "missing server URL", mutate: func(c *installConfig) { c.ServerURL = "" }},
		{name: "relative server URL", mutate: func(c *installConfig) { c.ServerURL = "/oden" }},
		{name: "non-http server URL", mutate: func(c *installConfig) { c.ServerURL = "ftp://example.com/oden" }},
		{name: "server URL without host", mutate: func(c *installConfig) { c.ServerURL = "https:///oden" }},
		{name: "AWS/GCP IMDS metadata IP", mutate: func(c *installConfig) { c.ServerURL = "http://169.254.169.254/latest/meta-data" }},
		{name: "Tencent/Alibaba metadata IP", mutate: func(c *installConfig) { c.ServerURL = "http://100.100.100.200/latest/meta-data" }},
		{name: "GCP metadata hostname", mutate: func(c *installConfig) { c.ServerURL = "http://metadata.google.internal/computeMetadata/v1" }},
		{name: "no subscription target", mutate: func(c *installConfig) { c.ProjectIDs = nil; c.DocIDs = nil }},
		{name: "blank project ID", mutate: func(c *installConfig) { c.ProjectIDs = []string{" "} }},
		{name: "blank doc ID", mutate: func(c *installConfig) { c.DocIDs = []string{"doc-1", ""} }},
		{name: "too many doc IDs", mutate: func(c *installConfig) {
			c.DocIDs = make([]string, maxSubscriptionDocIDs+1)
			for i := range c.DocIDs {
				c.DocIDs[i] = "doc"
			}
		}},
		{name: "missing sender allowlist", mutate: func(c *installConfig) { c.AllowedSenderVIDs = nil }},
		{name: "blank sender VID", mutate: func(c *installConfig) { c.AllowedSenderVIDs = []string{"vid-1", " "} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validInstallConfig()
			tc.mutate(&cfg)
			if _, err := encodeConfig(cfg, "api-key", box); err == nil {
				t.Fatal("encodeConfig succeeded, want validation error")
			}
		})
	}

	if _, err := encodeConfig(validInstallConfig(), " ", box); err == nil {
		t.Fatal("empty API key was accepted")
	}
	if _, err := encodeConfig(validInstallConfig(), "api-key", nil); err == nil {
		t.Fatal("nil secretbox was accepted")
	}
}

func TestEncodeConfigAcceptsDocIDBoundary(t *testing.T) {
	cfg := validInstallConfig()
	cfg.ProjectIDs = nil
	cfg.DocIDs = make([]string, maxSubscriptionDocIDs)
	for i := range cfg.DocIDs {
		cfg.DocIDs[i] = "doc"
	}
	box := newConfigTestBox(t)
	raw, err := encodeConfig(cfg, "api-key", box)
	if err != nil {
		t.Fatalf("exactly %d doc IDs should be valid: %v", maxSubscriptionDocIDs, err)
	}
	credentials, err := decodeCredentials(raw, box)
	if err != nil {
		t.Fatalf("decodeCredentials: %v", err)
	}
	if len(credentials.DocIDs) != maxSubscriptionDocIDs {
		t.Fatalf("decoded %d doc IDs, want %d", len(credentials.DocIDs), maxSubscriptionDocIDs)
	}

	otherBox, err := secretbox.New(bytes.Repeat([]byte{0x24}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeCredentials(raw, otherBox); err == nil {
		t.Fatal("decrypting with a different key should fail")
	}
}

func TestDecodeCredentialsRejectsMalformedInput(t *testing.T) {
	box := newConfigTestBox(t)
	for _, raw := range []json.RawMessage{nil, json.RawMessage("not-json")} {
		if _, err := decodeCredentials(raw, box); err == nil {
			t.Fatalf("decodeCredentials(%q) succeeded", raw)
		}
	}
	if _, err := decodeCredentials(json.RawMessage(`{"app_id":"a"}`), box); err == nil {
		t.Fatal("missing encrypted key was accepted")
	}
	cfg := validInstallConfig()
	cfg.APIKeyEncrypted = "not base64!"
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeCredentials(raw, box); err == nil {
		t.Fatal("invalid base64 ciphertext was accepted")
	}
	if _, err := decodeCredentials(raw, nil); err == nil {
		t.Fatal("nil secretbox was accepted")
	}
}

func TestIsSenderAllowed(t *testing.T) {
	cfg := validInstallConfig()
	cfg.AllowedSenderVIDs = []string{"vid-1", " vid-2 "}
	for _, vid := range []string{"vid-1", "vid-2", " vid-1 "} {
		if !cfg.isSenderAllowed(vid) {
			t.Errorf("isSenderAllowed(%q) = false, want true", vid)
		}
	}
	for _, vid := range []string{"", " ", "vid-3", "VID-1"} {
		if cfg.isSenderAllowed(vid) {
			t.Errorf("isSenderAllowed(%q) = true, want false", vid)
		}
	}
}

func validInstallConfig() installConfig {
	return installConfig{
		AppID:             "a_knot_b8b40eb670",
		ServerURL:         "https://testweb.weread.qq.com/oden",
		BotName:           "丑橘",
		ProjectIDs:        []string{"project-1"},
		AllowedSenderVIDs: []string{"2199025088954"},
		ReplyBack:         true,
	}
}

func newConfigTestBox(t *testing.T) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{0x42}, secretbox.KeySize))
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	return box
}

func TestStoredConfigDoesNotContainPlaintextKeyField(t *testing.T) {
	raw, err := encodeConfig(validInstallConfig(), "api-key", newConfigTestBox(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"apiKey"`) || strings.Contains(string(raw), `"api_key":`) {
		t.Fatalf("stored config contains a plaintext-key field: %s", raw)
	}
}
