package peer

import (
	"bytes"
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// validateAssetSubpath verifies that a requested subpath under
// /api/peer/mounts/{mountId}/assets/* resolves strictly inside /api/attachments/
// or /api/avatars/ with no path traversal.
func validateAssetSubpath(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, '\x00') {
		return "", false
	}
	// Reject raw dot-segments before cleaning so crafted paths like
	// /api/attachments/../issues are always refused explicitly.
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." || seg == "." {
			return "", false
		}
	}
	cleaned := path.Clean("/" + strings.TrimLeft(raw, "/"))
	if !strings.HasPrefix(cleaned, "/api/attachments/") && !strings.HasPrefix(cleaned, "/api/avatars/") {
		return "", false
	}
	return cleaned, true
}

// relativeAssetPattern matches site-relative /api/attachments/... and
// /api/avatars/... URLs either at the start of a string or after common
// delimiters in JSON/Markdown/HTML (e.g., "(", "\"", "'", "=", whitespace),
// while avoiding already-rewritten /api/peer/mounts/.../assets/api/... paths.
var relativeAssetPattern = regexp.MustCompile(`(^|[\s("'=])(/api/(?:attachments|avatars)/)`)

// RewriteAssetURLsInString rewrites remote attachment and avatar URLs (both
// relative and matching remoteOrigin) to the guest instance's authenticated
// same-origin asset proxy prefix.
func RewriteAssetURLsInString(s, mountID, remoteOrigin string) string {
	if s == "" || (!strings.Contains(s, "/api/attachments/") && !strings.Contains(s, "/api/avatars/")) {
		return s
	}
	assetPrefix := "/api/peer/mounts/" + mountID + "/assets"
	out := s

	if origin := strings.TrimRight(strings.TrimSpace(remoteOrigin), "/"); origin != "" {
		out = strings.ReplaceAll(out, origin+"/api/attachments/", assetPrefix+"/api/attachments/")
		out = strings.ReplaceAll(out, origin+"/api/avatars/", assetPrefix+"/api/avatars/")
	}

	out = relativeAssetPattern.ReplaceAllString(out, "${1}"+assetPrefix+"${2}")
	return out
}

// unrewriteAssetURLsInString reverses RewriteAssetURLsInString for a specific
// guest mount so proxied JSON write payloads restore canonical host-relative
// /api/attachments/ and /api/avatars/ URLs before persisting to the host DB.
func unrewriteAssetURLsInString(s, mountID string) string {
	if s == "" || mountID == "" {
		return s
	}
	assetPrefix := "/api/peer/mounts/" + mountID + "/assets"
	if !strings.Contains(s, assetPrefix+"/api/") {
		return s
	}
	out := strings.ReplaceAll(s, assetPrefix+"/api/attachments/", "/api/attachments/")
	out = strings.ReplaceAll(out, assetPrefix+"/api/avatars/", "/api/avatars/")
	return out
}

// unrewriteJSONBody walks a JSON request payload and restores any rewritten
// asset proxy URLs belonging to mountID back to canonical host-relative paths.
// Returns the original bytes untouched when no matching prefix is present or
// when body is not valid JSON.
func unrewriteJSONBody(body []byte, mountID string) []byte {
	if mountID == "" {
		return body
	}
	needle := []byte("/api/peer/mounts/" + mountID + "/assets/api/")
	if !bytes.Contains(body, needle) {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return body
	}
	parsed = unrewriteValue(parsed, mountID)
	encoded, err := marshalJSONNoEscape(parsed)
	if err != nil {
		return body
	}
	return encoded
}

func unrewriteValue(v any, mountID string) any {
	switch x := v.(type) {
	case string:
		return unrewriteAssetURLsInString(x, mountID)
	case []any:
		for i, item := range x {
			x[i] = unrewriteValue(item, mountID)
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = unrewriteValue(val, mountID)
		}
		return x
	default:
		return v
	}
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// workspaceOverlay contains guest-side peer metadata to overlay onto a proxied
// GET /api/workspaces/{remoteId} JSON object so local_slug and peer flags stay
// consistent with GET /api/workspaces.
type workspaceOverlay struct {
	LocalSlug      string
	MountID        string
	Origin         string
	Role           string
	AccessMode     string
	Status         string
	AllowAgentRead bool
}

// rewriteJSONBody walks a JSON payload, rewrites any remote attachment/avatar
// URLs inside string values, and optionally overlays peer metadata on a
// top-level workspace object. Returns the original bytes untouched if body is
// not valid JSON.
func rewriteJSONBody(body []byte, mountID, remoteOrigin string, overlay *workspaceOverlay) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return body
	}
	needsURLScan := bytes.Contains(trimmed, []byte("/api/attachments/")) || bytes.Contains(trimmed, []byte("/api/avatars/"))
	if !needsURLScan && overlay == nil {
		return body
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return body
	}

	if needsURLScan {
		parsed = rewriteValue(parsed, mountID, remoteOrigin)
	}
	if overlay != nil {
		if obj, ok := parsed.(map[string]any); ok {
			if overlay.LocalSlug != "" {
				obj["slug"] = overlay.LocalSlug
			}
			obj["is_peer"] = true
			obj["peer_mount_id"] = overlay.MountID
			obj["peer_origin"] = overlay.Origin
			obj["peer_role"] = overlay.Role
			obj["peer_access_mode"] = overlay.AccessMode
			obj["peer_status"] = overlay.Status
			obj["allow_agent_read"] = overlay.AllowAgentRead
		}
	}

	encoded, err := marshalJSONNoEscape(parsed)
	if err != nil {
		return body
	}
	return encoded
}

func rewriteValue(v any, mountID, remoteOrigin string) any {
	switch x := v.(type) {
	case string:
		return RewriteAssetURLsInString(x, mountID, remoteOrigin)
	case []any:
		for i, item := range x {
			x[i] = rewriteValue(item, mountID, remoteOrigin)
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = rewriteValue(val, mountID, remoteOrigin)
		}
		return x
	default:
		return v
	}
}
