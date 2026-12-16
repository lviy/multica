// Package wetalk implements the WeTalk integration's configuration and API
// transport. Installation secrets are encrypted at rest; only PublicConfig is
// safe to expose through management APIs.
package wetalk

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
)

// TypeWeTalk is the channel discriminator for the WeTalk adapter.
const TypeWeTalk channel.Type = "wetalk"

const maxSubscriptionDocIDs = 50

// InstallConfig is the JSON shape stored in channel_installation.config.
// AppID is the whiteboard bot's agent_vid, which also fills the generic
// (channel_type, config->>'app_id') routing slot. APIKeyEncrypted is base64-
// encoded secretbox ciphertext; plaintext API keys never belong in this struct.
type InstallConfig struct {
	AppID             string   `json:"app_id"`
	ServerURL         string   `json:"server_url"`
	BotName           string   `json:"bot_name,omitempty"`
	ProjectIDs        []string `json:"project_ids,omitempty"`
	DocIDs            []string `json:"doc_ids,omitempty"`
	AllowedSenderVIDs []string `json:"allowed_sender_vids"`
	ReplyBack         bool     `json:"reply_back"`
	APIKeyEncrypted   string   `json:"api_key_encrypted"`
}

// Credentials is the validated, decrypted configuration used by the transport.
type Credentials struct {
	InstallConfig
	APIKey string
}

// PublicConfig is the non-secret installation configuration safe to return from
// management APIs. In particular, it has no encrypted or plaintext API key.
type PublicConfig struct {
	AppID             string   `json:"app_id"`
	ServerURL         string   `json:"server_url"`
	BotName           string   `json:"bot_name,omitempty"`
	ProjectIDs        []string `json:"project_ids,omitempty"`
	DocIDs            []string `json:"doc_ids,omitempty"`
	AllowedSenderVIDs []string `json:"allowed_sender_vids"`
	ReplyBack         bool     `json:"reply_back"`
}

// EncodeConfig validates cfg and apiKey, encrypts the key, and returns the JSON
// blob to persist. The caller owns apiKey; cfg never needs a plaintext-key field.
func EncodeConfig(cfg InstallConfig, apiKey string, box *secretbox.Box) (json.RawMessage, error) {
	if box == nil {
		return nil, errors.New("wetalk: secretbox is required")
	}
	cfg = normalizeConfig(cfg)
	apiKey = strings.TrimSpace(apiKey)
	if err := validateConfig(cfg, apiKey); err != nil {
		return nil, err
	}
	sealed, err := box.Seal([]byte(apiKey))
	if err != nil {
		return nil, fmt.Errorf("wetalk: encrypt API key: %w", err)
	}
	cfg.APIKeyEncrypted = base64.StdEncoding.EncodeToString(sealed)
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("wetalk: encode installation config: %w", err)
	}
	return raw, nil
}

// DecodeCredentials parses, validates, and decrypts a stored installation
// config. A nil box is rejected rather than silently treating ciphertext as
// plaintext.
func DecodeCredentials(raw json.RawMessage, box *secretbox.Box) (Credentials, error) {
	if box == nil {
		return Credentials{}, errors.New("wetalk: secretbox is required")
	}
	if len(raw) == 0 {
		return Credentials{}, errors.New("wetalk: empty installation config")
	}
	var cfg InstallConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Credentials{}, fmt.Errorf("wetalk: decode installation config: %w", err)
	}
	cfg = normalizeConfig(cfg)
	if cfg.APIKeyEncrypted == "" {
		return Credentials{}, errors.New("wetalk: api_key_encrypted is required")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(stripWhitespace(cfg.APIKeyEncrypted))
	if err != nil {
		return Credentials{}, fmt.Errorf("wetalk: decode encrypted API key: %w", err)
	}
	plaintext, err := box.Open(ciphertext)
	if err != nil {
		return Credentials{}, fmt.Errorf("wetalk: decrypt API key: %w", err)
	}
	apiKey := strings.TrimSpace(string(plaintext))
	if err := validateConfig(cfg, apiKey); err != nil {
		return Credentials{}, err
	}
	return Credentials{InstallConfig: cfg, APIKey: apiKey}, nil
}

// DecodePublicConfig extracts the display-safe fields from a stored config. A
// decode miss returns the zero value so a malformed row does not break listing.
func DecodePublicConfig(raw json.RawMessage) PublicConfig {
	var cfg InstallConfig
	_ = json.Unmarshal(raw, &cfg)
	cfg = normalizeConfig(cfg)
	return PublicConfig{
		AppID:             cfg.AppID,
		ServerURL:         cfg.ServerURL,
		BotName:           cfg.BotName,
		ProjectIDs:        cfg.ProjectIDs,
		DocIDs:            cfg.DocIDs,
		AllowedSenderVIDs: cfg.AllowedSenderVIDs,
		ReplyBack:         cfg.ReplyBack,
	}
}

// IsSenderAllowed reports whether vid is explicitly present in the sender
// allowlist. Empty VIDs are never allowed.
func (c InstallConfig) IsSenderAllowed(vid string) bool {
	vid = strings.TrimSpace(vid)
	if vid == "" {
		return false
	}
	for _, allowed := range c.AllowedSenderVIDs {
		if vid == strings.TrimSpace(allowed) {
			return true
		}
	}
	return false
}

func validateConfig(cfg InstallConfig, apiKey string) error {
	switch {
	case cfg.AppID == "":
		return errors.New("wetalk: app_id is required")
	case apiKey == "":
		return errors.New("wetalk: api_key is required")
	case len(cfg.ProjectIDs) == 0 && len(cfg.DocIDs) == 0:
		return errors.New("wetalk: project_ids or doc_ids is required")
	case len(cfg.DocIDs) > maxSubscriptionDocIDs:
		return fmt.Errorf("wetalk: doc_ids exceeds the %d-item limit", maxSubscriptionDocIDs)
	case len(cfg.AllowedSenderVIDs) == 0:
		return errors.New("wetalk: allowed_sender_vids is required")
	}
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("wetalk: server_url must be an absolute http/https URL")
	}
	if containsBlank(cfg.ProjectIDs) || containsBlank(cfg.DocIDs) {
		return errors.New("wetalk: project_ids and doc_ids cannot contain blank IDs")
	}
	if containsBlank(cfg.AllowedSenderVIDs) {
		return errors.New("wetalk: allowed_sender_vids cannot contain blank VIDs")
	}
	return nil
}

func normalizeConfig(cfg InstallConfig) InstallConfig {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	cfg.BotName = strings.TrimSpace(cfg.BotName)
	cfg.ProjectIDs = normalizeIDs(cfg.ProjectIDs)
	cfg.DocIDs = normalizeIDs(cfg.DocIDs)
	cfg.AllowedSenderVIDs = normalizeIDs(cfg.AllowedSenderVIDs)
	return cfg
}

func normalizeIDs(ids []string) []string {
	if ids == nil {
		return nil
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strings.TrimSpace(id)
	}
	return out
}

func containsBlank(values []string) bool {
	for _, value := range values {
		if value == "" {
			return true
		}
	}
	return false
}

func stripWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r':
			return -1
		default:
			return r
		}
	}, s)
}
