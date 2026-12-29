package peer

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"github.com/multica-ai/multica/server/internal/util/secretbox"
)

const (
	// PairingCodePrefix versions the self-contained pairing token exchanged
	// out-of-band between host and guest instances.
	PairingCodePrefix = "mpeer1_"

	// PeerHopHeader marks outbound proxied requests so an instance receiving a
	// peer-proxied request never proxies it a second time (prevents A->B->A loops).
	PeerHopHeader = "X-Multica-Peer-Hop"

	peerSecretKeyEnv = "MULTICA_PEER_SECRET_KEY"
	vcsSecretKeyEnv  = "MULTICA_VCS_SECRET_KEY"
)

// PairingPayload is the JSON object encoded inside an mpeer1_ pairing code.
type PairingPayload struct {
	URL  string `json:"u"`
	Code string `json:"c"`
}

// GenerateOneTimeCode generates 192 bits of cryptographically random entropy
// encoded as unpadded base64url.
func GenerateOneTimeCode() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("peer: generate pairing code: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// EncodePairingCode packs a normalized host URL and one-time redemption code
// into an mpeer1_<base64url> string.
func EncodePairingCode(serverURL, oneTimeCode string) (string, error) {
	normURL, err := validateRemoteURL(serverURL)
	if err != nil {
		return "", err
	}
	oneTimeCode = strings.TrimSpace(oneTimeCode)
	if oneTimeCode == "" {
		return "", errors.New("pairing code secret is empty")
	}
	raw, err := json.Marshal(PairingPayload{URL: normURL, Code: oneTimeCode})
	if err != nil {
		return "", fmt.Errorf("peer: marshal pairing payload: %w", err)
	}
	return PairingCodePrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodePairingCode parses and validates an mpeer1_ pairing code.
func DecodePairingCode(raw string) (PairingPayload, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, PairingCodePrefix) {
		return PairingPayload{}, errors.New("invalid pairing code format")
	}
	encoded := strings.TrimPrefix(s, PairingCodePrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(encoded)
		if err != nil {
			return PairingPayload{}, errors.New("invalid pairing code encoding")
		}
	}
	var payload PairingPayload
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return PairingPayload{}, errors.New("invalid pairing code payload")
	}
	normURL, err := validateRemoteURL(payload.URL)
	if err != nil {
		return PairingPayload{}, fmt.Errorf("invalid remote server URL in pairing code: %w", err)
	}
	payload.URL = normURL
	payload.Code = strings.TrimSpace(payload.Code)
	if payload.Code == "" {
		return PairingPayload{}, errors.New("missing one-time code in pairing payload")
	}
	return payload, nil
}

// validateRemoteURL ensures the remote peer URL is an http(s) origin without
// credentials, query, fragment, or cloud metadata host, and returns its
// normalized form with any trailing slash removed.
func validateRemoteURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("remote server URL is required")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("malformed remote server URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("remote server URL must use http or https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("remote server URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("remote server URL must not contain credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("remote server URL must not contain query or fragment")
	}
	if isBlockedMetadataHost(u.Hostname()) {
		return "", errors.New("remote server URL host is not allowed")
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// IsSelfURL reports whether remoteURL resolves to the same scheme+host(+port)
// as any of the local instance's known URLs or request Host.
func IsSelfURL(remoteURL string, selfCandidates ...string) bool {
	ru, err := url.Parse(strings.TrimSpace(remoteURL))
	if err != nil || ru.Host == "" {
		return false
	}
	rHost := canonicalHostPort(ru.Scheme, ru.Host)
	for _, cand := range selfCandidates {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		if strings.Contains(cand, "://") {
			if cu, err := url.Parse(cand); err == nil && cu.Host != "" {
				if strings.EqualFold(canonicalHostPort(cu.Scheme, cu.Host), rHost) {
					return true
				}
			}
		} else {
			if strings.EqualFold(canonicalHostPort(ru.Scheme, cand), rHost) {
				return true
			}
		}
	}
	return false
}

func canonicalHostPort(scheme, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host = strings.Trim(hostport, "[]")
		if strings.EqualFold(scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	return strings.ToLower(host) + ":" + port
}

// isBlockedMetadataHost rejects well-known cloud instance metadata endpoints
// while permitting private LAN/loopback addresses needed for self-hosted P2P.
func isBlockedMetadataHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if h == "" {
		return true
	}
	if h == "metadata.google.internal" || h == "metadata.goog" || h == "instance-data" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		return isBlockedMetadataIP(addr)
	}
	return false
}

func isBlockedMetadataIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.Is4() {
		// 169.254.0.0/16 (link-local / AWS+GCP+Azure IMDS) and 100.100.100.200 (Alibaba/Tencent metadata)
		b := addr.As4()
		if b[0] == 169 && b[1] == 254 {
			return true
		}
		if b == [4]byte{100, 100, 100, 200} {
			return true
		}
	}
	if addr.Is6() {
		if addr.String() == "fd00:ec2::254" {
			return true
		}
	}
	return false
}

// deriveSecretBoxFromVCSKey derives a domain-separated 32-byte AES-256-GCM box
// from MULTICA_VCS_SECRET_KEY bytes.
func deriveSecretBoxFromVCSKey(vcsKey []byte) (*secretbox.Box, error) {
	if len(vcsKey) == 0 {
		return nil, errors.New("peer: empty VCS key")
	}
	buf := make([]byte, 0, len("peer-mount-secret:")+len(vcsKey))
	buf = append(buf, "peer-mount-secret:"...)
	buf = append(buf, vcsKey...)
	derived := sha256.Sum256(buf)
	return secretbox.New(derived[:])
}

// LoadSecretBox constructs the peer mount encryption box using
// MULTICA_PEER_SECRET_KEY first, falling back to a SHA-256 domain-separated
// derivation from MULTICA_VCS_SECRET_KEY only when MULTICA_PEER_SECRET_KEY is
// unset. If MULTICA_PEER_SECRET_KEY is explicitly set to an invalid value,
// LoadSecretBox fails fast instead of silently switching keys (which would make
// existing encrypted peer tokens unreadable once the typo is fixed).
func LoadSecretBox() (*secretbox.Box, string, error) {
	if strings.TrimSpace(os.Getenv(peerSecretKeyEnv)) != "" {
		key, err := secretbox.LoadKey(peerSecretKeyEnv)
		if err != nil {
			return nil, "", fmt.Errorf("invalid %s: %w", peerSecretKeyEnv, err)
		}
		box, boxErr := secretbox.New(key)
		if boxErr != nil {
			return nil, "", boxErr
		}
		return box, peerSecretKeyEnv, nil
	}
	vcsKey, vcsErr := secretbox.LoadKey(vcsSecretKeyEnv)
	if vcsErr != nil {
		return nil, "", fmt.Errorf("neither %s nor %s is configured (%w)", peerSecretKeyEnv, vcsSecretKeyEnv, vcsErr)
	}
	box, err := deriveSecretBoxFromVCSKey(vcsKey)
	if err != nil {
		return nil, "", err
	}
	return box, vcsSecretKeyEnv + " (derived)", nil
}
