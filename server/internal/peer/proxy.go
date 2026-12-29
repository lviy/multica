package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxJSONRewriteBytes   = 32 << 20 // 32 MiB safety cap for JSON body rewriting
	maxPeerWSMessageBytes = 4 << 20  // 4 MiB safety cap for inbound upstream WS frames
	defaultHTTPTimeout    = 60 * time.Second
	wsDialTimeout         = 10 * time.Second
	wsAuthTimeout         = 10 * time.Second
)

const defaultAssetProxyCSP = "default-src 'none'; img-src 'self' data:; media-src 'self'; frame-ancestors 'self'; object-src 'none'; base-uri 'none'; form-action 'none'"

// ProxyTarget holds the decrypted peer mount details required to forward an
// HTTP request, asset fetch, or WebSocket stream to the remote host instance.
type ProxyTarget struct {
	MountID                string
	RemoteServerURL        string
	RemoteWorkspaceID      string
	RemoteWorkspaceSlug    string
	LocalSlug              string
	Role                   string
	AccessMode             string
	Status                 string
	AllowAgentRead         bool
	PeerToken              string
	AssetCSP               string
	RewriteWorkspaceObject bool
	RejectPrivateDoc       bool
	OnStatus               func(status, lastErr string)
}

// NewHTTPClient returns an HTTP client for peer-to-peer communication that
// refuses cloud metadata IPs and does not auto-follow redirects by default.
func NewHTTPClient(timeout time.Duration, followRedirects bool) *http.Client {
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		// Deliberately do not honor HTTP(S)_PROXY env vars so every outbound
		// peer connection passes through safeDialContext's metadata IP checks.
		Proxy:               nil,
		MaxIdleConns:        64,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return safeDialContext(ctx, dialer, network, addr)
		},
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}
	if !followRedirects {
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else {
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if isBlockedMetadataHost(req.URL.Hostname()) {
				return errors.New("redirect target host is not allowed")
			}
			// Never leak the peer bearer token across origins or scheme
			// downgrades (e.g., https -> http or redirect to S3), and refuse
			// cross-host redirects into loopback / link-local / unspecified
			// addresses so a compromised peer cannot SSRF local endpoints.
			if len(via) > 0 && (!strings.EqualFold(req.URL.Scheme, via[0].URL.Scheme) || !strings.EqualFold(req.URL.Host, via[0].URL.Host)) {
				req.Header.Del("Authorization")
				req.Header.Del(PeerHopHeader)
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				if isUnsafeCrossHostRedirectHost(req.Context(), req.URL.Hostname()) {
					return errors.New("cross-host redirect to loopback or link-local address is not allowed")
				}
			}
			return nil
		}
	}
	return client
}

func safeDialContext(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if isBlockedMetadataHost(host) {
		return nil, errors.New("peer dial blocked: host is not allowed")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var allowed []netip.Addr
	for _, ip := range ips {
		if !isBlockedMetadataIP(ip) {
			allowed = append(allowed, ip)
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("peer dial blocked: resolved address is not allowed")
	}
	var lastErr error
	for _, ip := range allowed {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// hopByHopHeaders must not be forwarded between proxies (RFC 7230 §6.1).
var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailers":            {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

// isUnsafeCrossHostRedirectHost blocks cross-host redirects to loopback,
// link-local, or unspecified addresses (both literal and DNS-resolved).
func isUnsafeCrossHostRedirectHost(ctx context.Context, host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return isUnsafeRedirectIP(addr)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip", h)
	if err != nil || len(ips) == 0 {
		return true
	}
	for _, ip := range ips {
		if isUnsafeRedirectIP(ip) {
			return true
		}
	}
	return false
}

func isUnsafeRedirectIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	return isBlockedMetadataIP(addr) || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified()
}

// strippedRequestHeaders are local auth/actor headers that must never leak to
// the remote peer instance.
var strippedRequestHeaders = map[string]struct{}{
	"Authorization":     {},
	"Cookie":            {},
	"X-Csrf-Token":      {},
	"X-User-Id":         {},
	"X-User-Email":      {},
	"X-Actor-Source":    {},
	"X-Agent-Id":      {},
	"X-Task-Id":       {},
	"Accept-Encoding": {},
	"Host":              {},
}

// ProxyHTTP forwards a workspace-scoped HTTP request to the remote host
// instance, rewriting workspace selectors, JSON asset URLs, and optionally the
// top-level workspace response object.
func ProxyHTTP(client *http.Client, w http.ResponseWriter, r *http.Request, target ProxyTarget) {
	if client == nil {
		client = NewHTTPClient(defaultHTTPTimeout, false)
	}
	upstreamURL, err := buildUpstreamURL(target.RemoteServerURL, rewriteWorkspacePath(r.URL.Path, target.RemoteWorkspaceID), rewriteWorkspaceQuery(r.URL.RawQuery, target.RemoteWorkspaceID, target.RemoteWorkspaceSlug))
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "invalid peer remote URL")
		return
	}
	forwardHTTP(client, w, r, upstreamURL, target, true)
}

// ProxyContextGET forwards a read-only Agent context GET request to an exact
// remote path on the host instance.
func ProxyContextGET(client *http.Client, w http.ResponseWriter, r *http.Request, remotePath, rawQuery string, target ProxyTarget) {
	if client == nil {
		client = NewHTTPClient(defaultHTTPTimeout, false)
	}
	upstreamURL, err := buildUpstreamURL(target.RemoteServerURL, remotePath, rawQuery)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "invalid peer remote URL")
		return
	}
	forwardHTTP(client, w, r, upstreamURL, target, false)
}

// ProxyAsset streams an attachment or avatar asset from the remote host
// instance after the caller has verified local mount ownership.
func ProxyAsset(client *http.Client, w http.ResponseWriter, r *http.Request, assetPath string, target ProxyTarget) {
	cleaned, ok := validateAssetSubpath(assetPath)
	if !ok {
		writeProxyError(w, http.StatusForbidden, "asset path not allowed")
		return
	}
	if client == nil {
		client = NewHTTPClient(defaultHTTPTimeout, true)
	}
	upstreamURL, err := buildUpstreamURL(target.RemoteServerURL, cleaned, r.URL.RawQuery)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "invalid peer remote URL")
		return
	}

	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "failed to construct peer asset request")
		return
	}
	upReq.Header.Set("Authorization", "Bearer "+target.PeerToken)
	upReq.Header.Set(PeerHopHeader, "1")
	for _, hdr := range []string{"Accept", "If-None-Match", "If-Modified-Since", "Range", "If-Range"} {
		if val := r.Header.Get(hdr); val != "" {
			upReq.Header.Set(hdr, val)
		}
	}

	resp, err := client.Do(upReq)
	if err != nil {
		reportStatus(target, "unreachable", err.Error())
		writeProxyError(w, http.StatusBadGateway, "peer instance unreachable")
		return
	}
	defer resp.Body.Close()

	// Only let 401 from the peer host itself mark the mount revoked. Asset
	// downloads often 302-redirect to external object storage (e.g., S3), where
	// an expired presigned URL returns 401 unrelated to the peer grant.
	if resp.Request == nil || isSameOriginURL(resp.Request.URL, target.RemoteServerURL) {
		handleUpstreamStatus(target, resp.StatusCode)
	}

	for _, hdr := range []string{"Content-Type", "Content-Disposition", "Cache-Control", "ETag", "Last-Modified", "Content-Length", "Accept-Ranges", "Content-Range"} {
		if val := resp.Header.Get(hdr); val != "" {
			w.Header().Set(hdr, val)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	csp := target.AssetCSP
	if csp == "" {
		csp = defaultAssetProxyCSP
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func forwardHTTP(client *http.Client, w http.ResponseWriter, r *http.Request, upstreamURL string, target ProxyTarget, forwardBody bool) {
	var body io.Reader
	var contentLength int64 = -1
	if forwardBody && r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		reqContentType := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.Contains(reqContentType, "application/json") && target.MountID != "" {
			rawReq, readErr := io.ReadAll(io.LimitReader(r.Body, maxJSONRewriteBytes+1))
			if readErr != nil {
				writeProxyError(w, http.StatusBadRequest, "failed to read request body")
				return
			}
			if len(rawReq) <= maxJSONRewriteBytes {
				outReq := unrewriteJSONBody(rawReq, target.MountID)
				body = bytes.NewReader(outReq)
				contentLength = int64(len(outReq))
			} else {
				body = io.MultiReader(bytes.NewReader(rawReq), r.Body)
				if r.ContentLength > 0 {
					contentLength = r.ContentLength
				}
			}
		} else {
			body = r.Body
			if r.ContentLength > 0 {
				contentLength = r.ContentLength
			}
		}
	}
	method := r.Method
	if !forwardBody {
		method = http.MethodGet
	}

	upReq, err := http.NewRequestWithContext(r.Context(), method, upstreamURL, body)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "failed to construct peer request")
		return
	}
	if contentLength >= 0 {
		upReq.ContentLength = contentLength
	}

	// Copy safe client headers, stripping local auth & hop-by-hop headers.
	connectionTokens := parseConnectionTokens(r.Header.Values("Connection"))
	for k, vals := range r.Header {
		ck := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[ck]; skip {
			continue
		}
		if _, skip := strippedRequestHeaders[ck]; skip {
			continue
		}
		if _, skip := connectionTokens[strings.ToLower(ck)]; skip {
			continue
		}
		if ck == "X-Workspace-Slug" || ck == "X-Workspace-Id" {
			continue
		}
		for _, v := range vals {
			upReq.Header.Add(ck, v)
		}
	}

	upReq.Header.Set("Authorization", "Bearer "+target.PeerToken)
	upReq.Header.Set(PeerHopHeader, "1")
	upReq.Header.Set("X-Workspace-Slug", target.RemoteWorkspaceSlug)
	upReq.Header.Set("X-Workspace-ID", target.RemoteWorkspaceID)

	resp, err := client.Do(upReq)
	if err != nil {
		reportStatus(target, "unreachable", err.Error())
		writeProxyError(w, http.StatusBadGateway, "peer instance unreachable")
		return
	}
	defer resp.Body.Close()

	handleUpstreamStatus(target, resp.StatusCode)

	respConnTokens := parseConnectionTokens(resp.Header.Values("Connection"))
	for k, vals := range resp.Header {
		ck := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[ck]; skip {
			continue
		}
		if _, skip := respConnTokens[strings.ToLower(ck)]; skip {
			continue
		}
		// Never allow a remote host to set cookies or override CORS headers on
		// the guest origin.
		if ck == "Set-Cookie" || strings.HasPrefix(ck, "Access-Control-Allow-") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(ck, v)
		}
	}

	// Rewrite relative/remote Location header on redirects if it points to assets.
	if loc := resp.Header.Get("Location"); loc != "" {
		w.Header().Set("Location", RewriteAssetURLsInString(loc, target.MountID, target.RemoteServerURL))
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") {
		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxJSONRewriteBytes+1))
		if readErr != nil {
			writeProxyError(w, http.StatusBadGateway, "failed to read peer response")
			return
		}
		if target.RejectPrivateDoc && resp.StatusCode == http.StatusOK {
			var docMeta struct {
				Visibility string `json:"visibility"`
			}
			if json.Unmarshal(rawBody, &docMeta) == nil && docMeta.Visibility == "private" {
				writeProxyError(w, http.StatusNotFound, "doc not found")
				return
			}
		}
		var overlay *workspaceOverlay
		if target.RewriteWorkspaceObject && resp.StatusCode == http.StatusOK {
			overlay = &workspaceOverlay{
				LocalSlug:      target.LocalSlug,
				MountID:        target.MountID,
				Origin:         target.RemoteServerURL,
				Role:           target.Role,
				AccessMode:     target.AccessMode,
				Status:         "connected",
				AllowAgentRead: target.AllowAgentRead,
			}
		}
		outBody := rawBody
		if len(rawBody) <= maxJSONRewriteBytes {
			outBody = rewriteJSONBody(rawBody, target.MountID, target.RemoteServerURL, overlay)
		}
		w.Header().Del("Content-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(outBody)
		return
	}

	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// ProxyWebSocket establishes an authenticated WebSocket connection to the
// remote host instance and pumps frames bidirectionally until either side closes.
func ProxyWebSocket(ctx context.Context, clientConn *websocket.Conn, sendAuthAck bool, target ProxyTarget) {
	defer clientConn.Close()

	wsURL, err := buildUpstreamWSURL(target.RemoteServerURL, target.RemoteWorkspaceSlug)
	if err != nil {
		slog.Warn("peer ws: invalid remote URL", "mount_id", target.MountID, "error", err)
		if sendAuthAck {
			_ = clientConn.WriteMessage(websocket.TextMessage, []byte(`{"error":"invalid peer remote URL"}`))
		}
		return
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: wsDialTimeout,
		NetDialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			nd := &net.Dialer{Timeout: wsDialTimeout, KeepAlive: 30 * time.Second}
			return safeDialContext(dctx, nd, network, addr)
		},
	}
	reqHeaders := http.Header{}
	reqHeaders.Set(PeerHopHeader, "1")

	upstreamConn, resp, err := dialer.DialContext(ctx, wsURL, reqHeaders)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			reportStatus(target, "revoked", "peer websocket unauthorized (401)")
		} else {
			reportStatus(target, "unreachable", err.Error())
		}
		slog.Warn("peer ws: upstream dial failed", "mount_id", target.MountID, "url", wsURL, "error", err)
		if sendAuthAck {
			_ = clientConn.WriteMessage(websocket.TextMessage, []byte(`{"error":"peer instance unreachable"}`))
		}
		return
	}
	defer upstreamConn.Close()
	upstreamConn.SetReadLimit(maxPeerWSMessageBytes)

	// Authenticate with host using first-frame mpt_ token.
	authFrame, _ := json.Marshal(map[string]any{
		"type":    "auth",
		"payload": map[string]string{"token": target.PeerToken},
	})
	_ = upstreamConn.SetWriteDeadline(time.Now().Add(wsAuthTimeout))
	if err := upstreamConn.WriteMessage(websocket.TextMessage, authFrame); err != nil {
		reportStatus(target, "unreachable", err.Error())
		return
	}
	_ = upstreamConn.SetWriteDeadline(time.Time{})

	_ = upstreamConn.SetReadDeadline(time.Now().Add(wsAuthTimeout))
	_, ackRaw, err := upstreamConn.ReadMessage()
	_ = upstreamConn.SetReadDeadline(time.Time{})
	if err != nil {
		reportStatus(target, "unreachable", "peer websocket auth read failed: "+err.Error())
		if sendAuthAck {
			_ = clientConn.WriteMessage(websocket.TextMessage, []byte(`{"error":"peer authentication failed"}`))
		}
		return
	}

	var ack struct {
		Type  string `json:"type"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack.Type != "auth_ack" {
		errMsg := ack.Error
		if errMsg == "" {
			errMsg = "peer websocket authentication rejected"
		}
		if strings.Contains(strings.ToLower(errMsg), "invalid token") || strings.Contains(strings.ToLower(errMsg), "revoked") {
			reportStatus(target, "revoked", errMsg)
		}
		if sendAuthAck {
			_ = clientConn.WriteMessage(websocket.TextMessage, ackRaw)
		}
		return
	}

	if target.Status != "connected" {
		reportStatus(target, "connected", "")
	}
	if sendAuthAck {
		if err := clientConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"auth_ack"}`)); err != nil {
			return
		}
	}

	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = clientConn.Close()
			_ = upstreamConn.Close()
		})
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			closeBoth()
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)

	// client -> upstream
	go func() {
		defer wg.Done()
		defer closeBoth()
		for {
			mt, data, readErr := clientConn.ReadMessage()
			if readErr != nil {
				return
			}
			if writeErr := upstreamConn.WriteMessage(mt, data); writeErr != nil {
				return
			}
		}
	}()

	// upstream -> client
	go func() {
		defer wg.Done()
		defer closeBoth()
		for {
			mt, data, readErr := upstreamConn.ReadMessage()
			if readErr != nil {
				return
			}
			if mt == websocket.TextMessage {
				data = rewriteJSONBody(data, target.MountID, target.RemoteServerURL, nil)
			}
			if writeErr := clientConn.WriteMessage(mt, data); writeErr != nil {
				return
			}
		}
	}()

	wg.Wait()
}

func buildUpstreamURL(baseURL, reqPath, rawQuery string) (string, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(reqPath, "/") {
		reqPath = "/" + reqPath
	}
	base.Path = strings.TrimRight(base.Path, "/") + reqPath
	base.RawQuery = rawQuery
	return base.String(), nil
}

func buildUpstreamWSURL(baseURL, remoteSlug string) (string, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported peer scheme: %s", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/ws"
	q := url.Values{}
	q.Set("workspace_slug", remoteSlug)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// rewriteWorkspacePath replaces the workspace ID segment in /api/workspaces/{id}[/...]
// with remoteWorkspaceID while leaving all other paths unchanged.
func rewriteWorkspacePath(p, remoteWorkspaceID string) string {
	const prefix = "/api/workspaces/"
	if !strings.HasPrefix(p, prefix) {
		return p
	}
	rest := strings.TrimPrefix(p, prefix)
	if rest == "" {
		return p
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return prefix + remoteWorkspaceID + rest[idx:]
	}
	return prefix + remoteWorkspaceID
}

func rewriteWorkspaceQuery(rawQuery, remoteWorkspaceID, remoteSlug string) string {
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	changed := false
	if _, ok := q["workspace_slug"]; ok {
		q.Set("workspace_slug", remoteSlug)
		changed = true
	}
	if _, ok := q["workspace_id"]; ok {
		q.Set("workspace_id", remoteWorkspaceID)
		changed = true
	}
	if !changed {
		return rawQuery
	}
	return q.Encode()
}

func parseConnectionTokens(vals []string) map[string]struct{} {
	if len(vals) == 0 {
		return nil
	}
	out := make(map[string]struct{})
	for _, v := range vals {
		for _, tok := range strings.Split(v, ",") {
			if t := strings.ToLower(strings.TrimSpace(tok)); t != "" {
				out[t] = struct{}{}
			}
		}
	}
	return out
}

func isSameOriginURL(u *url.URL, remoteServerURL string) bool {
	if u == nil {
		return false
	}
	base, err := url.Parse(remoteServerURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, base.Scheme) &&
		canonicalHostPort(u.Scheme, u.Host) == canonicalHostPort(base.Scheme, base.Host)
}

func handleUpstreamStatus(target ProxyTarget, statusCode int) {
	if statusCode == http.StatusUnauthorized {
		reportStatus(target, "revoked", "remote peer rejected credentials (401)")
		return
	}
	if statusCode < 500 && target.Status != "connected" {
		reportStatus(target, "connected", "")
	}
}

func reportStatus(target ProxyTarget, status, lastErr string) {
	if target.OnStatus != nil {
		target.OnStatus(status, lastErr)
	}
}

func writeProxyError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
