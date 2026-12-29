package wetalk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxSSELineSize           = 1 << 20
	maxResponseBodySize      = 8 << 20
	maxStreamErrorSize       = 64 << 10
	defaultStreamIdleTimeout = 90 * time.Second
)

// errAuthRejected marks an authoritative credential rejection (e.g. HTTP 401
// or HTTP 200 with a JSON 401 error instead of an SSE stream). Callers must
// not retry that response in a reconnect loop.
var errAuthRejected = errors.New("wetalk: authentication rejected")

// errTargetForbidden marks a single-target authorization rejection (HTTP 403
// or HTTP 200 JSON code 403) so a multi-target installation can isolate one
// forbidden project/docId without tearing down healthy sibling streams.
var errTargetForbidden = errors.New("wetalk: subscription target forbidden")

// client calls WeTalk's authenticated HTTP and SSE APIs.
type client struct {
	serverURL         string
	apiKey            string
	httpClient        *http.Client
	streamIdleTimeout time.Duration
}

func newClient(serverURL, apiKey string, httpClient *http.Client) *client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &client{
		serverURL:         strings.TrimRight(strings.TrimSpace(serverURL), "/"),
		apiKey:            strings.TrimSpace(apiKey),
		httpClient:        httpClient,
		streamIdleTimeout: defaultStreamIdleTimeout,
	}
}

type sessionInfo struct {
	ID      string `json:"id"`
	EngName string `json:"engName"`
	Name    string `json:"name"`
}

type subscribeTarget struct {
	ProjectID string
	DocIDs    []string
}

type discussionMessage struct {
	DocID            string   `json:"docId"`
	MessageID        string   `json:"messageId"`
	AuthorVID        string   `json:"authorVid"`
	AuthorName       string   `json:"authorName"`
	Content          string   `json:"content"`
	MsgKind          string   `json:"msgKind"`
	Mentions         []string `json:"mentions"`
	ReplyTo          string   `json:"replyTo"`
	ReplyToAuthorVID string   `json:"replyToAuthorVid,omitempty"`
	Timestamp        int64    `json:"timestamp"`
}

type sseEvent struct {
	Kind string `json:"kind"`
	discussionMessage
}

type whiteboardPushRequest struct {
	AgentVID string   `json:"agentVid"`
	DocID    string   `json:"docId"`
	Content  string   `json:"content"`
	Mentions []string `json:"mentions,omitempty"`
}

type whiteboardPushResult struct {
	Started   bool   `json:"started"`
	MessageID string `json:"messageId"`
}

func (c *client) validateSession(ctx context.Context) (sessionInfo, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/auth/session", nil, nil)
	if err != nil {
		return sessionInfo{}, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("wetalk: validate session: %w", err)
	}
	body, err := readResponse(resp)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("wetalk: validate session: %w", err)
	}
	inner, err := unwrapEnvelope(body)
	if err != nil {
		return sessionInfo{}, err
	}
	var payload struct {
		sessionInfo
		VID  string       `json:"vid"`
		User *sessionInfo `json:"user"`
	}
	if err := json.Unmarshal(inner, &payload); err != nil {
		return sessionInfo{}, fmt.Errorf("wetalk: decode session response: %w", err)
	}
	info := payload.sessionInfo
	if payload.User != nil {
		info = *payload.User
	}
	if info.ID == "" {
		info.ID = firstNonEmpty(payload.VID, payload.sessionInfo.ID)
	}
	if info.ID == "" && info.EngName == "" && info.Name == "" {
		return sessionInfo{}, errors.New("wetalk: session response has no current user")
	}
	return info, nil
}

// subscribeEvents streams events until the server closes the stream, ctx is
// cancelled, the read-idle watchdog expires, or onEvent returns an error.
// Context cancellation is a graceful shutdown and returns nil. Heartbeat
// comments reset the idle watchdog without invoking onEvent. When a
// "subscribed" control frame arrives, onSubscribed (if non-nil) is invoked.
func (c *client) subscribeEvents(
	ctx context.Context,
	target subscribeTarget,
	onSubscribed func(),
	onEvent func(sseEvent) error,
) error {
	if onEvent == nil {
		return errors.New("wetalk: onEvent is required")
	}
	query, err := subscriptionQuery(target)
	if err != nil {
		return err
	}

	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()

	var idleTriggered atomic.Bool
	var idleTimer *time.Timer
	if c.streamIdleTimeout > 0 {
		idleTimer = time.AfterFunc(c.streamIdleTimeout, func() {
			idleTriggered.Store(true)
			reqCancel()
		})
		defer idleTimer.Stop()
	}
	resetIdle := func() {
		if idleTimer != nil {
			idleTimer.Reset(c.streamIdleTimeout)
		}
	}

	req, err := c.newRequest(reqCtx, http.MethodGet, "/api/disc-events/subscribe", query, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if idleTriggered.Load() && ctx.Err() == nil {
			return fmt.Errorf("wetalk: SSE stream idle timeout after %s", c.streamIdleTimeout)
		}
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("wetalk: subscribe events: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	resetIdle()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStreamErrorSize))
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%w: HTTP 401", errAuthRejected)
		}
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: HTTP 403", errTargetForbidden)
		}
		return fmt.Errorf("wetalk: subscribe events: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	contentType := resp.Header.Get("Content-Type")
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStreamErrorSize))
		detail := strings.TrimSpace(string(body))
		var errBody struct {
			Code int `json:"code"`
		}
		if json.Unmarshal(body, &errBody) == nil && errBody.Code == http.StatusForbidden {
			return fmt.Errorf("%w: HTTP %d returned code=403: %s", errTargetForbidden, resp.StatusCode, detail)
		}
		if detail == "" {
			return fmt.Errorf("%w: HTTP %d returned Content-Type %q", errAuthRejected, resp.StatusCode, contentType)
		}
		return fmt.Errorf("%w: HTTP %d returned Content-Type %q: %s", errAuthRejected, resp.StatusCode, contentType, detail)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), maxSSELineSize)
	eventName := ""
	var dataLines []string
	dispatch := func() error {
		if eventName == "subscribed" {
			if onSubscribed != nil {
				onSubscribed()
			}
			return nil
		}
		if len(dataLines) == 0 {
			return nil
		}
		rawData := []byte(strings.Join(dataLines, "\n"))
		var envelope struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(rawData, &envelope); err != nil {
			return fmt.Errorf("wetalk: decode SSE event: %w", err)
		}
		msg, active, err := decodeDiscussionMessage(rawData, "", false)
		if err != nil {
			return fmt.Errorf("wetalk: decode SSE event: %w", err)
		}
		if !active {
			return nil
		}
		event := sseEvent{
			Kind:              envelope.Kind,
			discussionMessage: msg,
		}
		if event.Kind == "" {
			event.Kind = eventName
		}
		if err := onEvent(event); err != nil {
			return fmt.Errorf("wetalk: handle SSE event: %w", err)
		}
		return nil
	}

	for scanner.Scan() {
		resetIdle()
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			eventName = ""
			dataLines = dataLines[:0]
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field, value = line, ""
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventName = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}
	if idleTriggered.Load() && ctx.Err() == nil {
		return fmt.Errorf("wetalk: SSE stream idle timeout after %s", c.streamIdleTimeout)
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("wetalk: read event stream: %w", err)
	}
	return nil
}

func (c *client) fetchMessagesSince(ctx context.Context, docID string, sinceMs int64) ([]discussionMessage, error) {
	query := url.Values{"since": {fmt.Sprintf("%d", sinceMs)}}
	path := "/api/documents/" + url.PathEscape(strings.TrimSpace(docID)) + "/messages"
	req, err := c.newRequest(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("wetalk: fetch messages: %w", err)
	}
	body, err := readResponse(resp)
	if err != nil {
		return nil, fmt.Errorf("wetalk: fetch messages: %w", err)
	}
	inner, err := unwrapEnvelope(body)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(inner, &payload); err != nil {
		return nil, fmt.Errorf("wetalk: decode messages response: %w", err)
	}
	return decodeDiscussionMessages(payload.Messages, strings.TrimSpace(docID))
}

func decodeDiscussionMessages(raws []json.RawMessage, fallbackDocID string) ([]discussionMessage, error) {
	out := make([]discussionMessage, 0, len(raws))
	for _, raw := range raws {
		msg, active, err := decodeDiscussionMessage(raw, fallbackDocID, true)
		if err != nil {
			return nil, fmt.Errorf("wetalk: decode message item: %w", err)
		}
		if active {
			out = append(out, msg)
		}
	}
	return out, nil
}

// decodeDiscussionMessage parses both WeTalk SSE message payloads and
// /api/documents/{id}/messages history items (which may use id/authorId/kind
// and object-encoded mentions/replyTo). Deleted or recalled items return
// active=false.
func decodeDiscussionMessage(raw json.RawMessage, fallbackDocID string, allowKindFallback bool) (discussionMessage, bool, error) {
	var wire struct {
		DocID            string            `json:"docId"`
		MessageID        string            `json:"messageId"`
		ID               string            `json:"id"`
		AuthorVID        string            `json:"authorVid"`
		AuthorID         string            `json:"authorId"`
		AuthorName       string            `json:"authorName"`
		Content          string            `json:"content"`
		MsgKind          string            `json:"msgKind"`
		Kind             string            `json:"kind"`
		Mentions         []json.RawMessage `json:"mentions"`
		ReplyTo          json.RawMessage   `json:"replyTo"`
		ReplyToAuthorVID string            `json:"replyToAuthorVid"`
		Timestamp        int64             `json:"timestamp"`
		Deleted          bool              `json:"deleted"`
		IsDeleted        bool              `json:"isDeleted"`
		Recalled         bool              `json:"recalled"`
		IsRecalled       bool              `json:"isRecalled"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return discussionMessage{}, false, err
	}
	if wire.Deleted || wire.IsDeleted || wire.Recalled || wire.IsRecalled {
		return discussionMessage{}, false, nil
	}

	var mentions []string
	if len(wire.Mentions) > 0 {
		mentions = make([]string, 0, len(wire.Mentions))
		for _, item := range wire.Mentions {
			trimmed := bytes.TrimSpace(item)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				continue
			}
			var s string
			if err := json.Unmarshal(trimmed, &s); err == nil {
				if s = strings.TrimSpace(s); s != "" {
					mentions = append(mentions, s)
				}
				continue
			}
			var obj struct {
				VID string `json:"vid"`
				ID  string `json:"id"`
			}
			if err := json.Unmarshal(trimmed, &obj); err == nil {
				if v := firstNonEmpty(obj.VID, obj.ID); v != "" {
					mentions = append(mentions, v)
				}
			}
		}
	}

	replyTo := ""
	replyToAuthor := strings.TrimSpace(wire.ReplyToAuthorVID)
	if trimmed := bytes.TrimSpace(wire.ReplyTo); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			replyTo = strings.TrimSpace(s)
		} else {
			var obj struct {
				MessageID string `json:"messageId"`
				ID        string `json:"id"`
				AuthorVID string `json:"authorVid"`
				AuthorID  string `json:"authorId"`
			}
			if err := json.Unmarshal(trimmed, &obj); err == nil {
				replyTo = firstNonEmpty(obj.MessageID, obj.ID)
				if replyToAuthor == "" {
					replyToAuthor = firstNonEmpty(obj.AuthorVID, obj.AuthorID)
				}
			}
		}
	}

	msgKind := strings.TrimSpace(wire.MsgKind)
	if msgKind == "" && allowKindFallback {
		msgKind = strings.TrimSpace(wire.Kind)
	}

	return discussionMessage{
		DocID:            firstNonEmpty(wire.DocID, fallbackDocID),
		MessageID:        firstNonEmpty(wire.MessageID, wire.ID),
		AuthorVID:        firstNonEmpty(wire.AuthorVID, wire.AuthorID),
		AuthorName:       wire.AuthorName,
		Content:          wire.Content,
		MsgKind:          msgKind,
		Mentions:         mentions,
		ReplyTo:          replyTo,
		ReplyToAuthorVID: replyToAuthor,
		Timestamp:        wire.Timestamp,
	}, true, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (c *client) pushWhiteboardMessage(ctx context.Context, push whiteboardPushRequest) (whiteboardPushResult, error) {
	requestBody, err := json.Marshal(push)
	if err != nil {
		return whiteboardPushResult{}, fmt.Errorf("wetalk: encode whiteboard push: %w", err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/knot-agents/whiteboard-push", nil, bytes.NewReader(requestBody))
	if err != nil {
		return whiteboardPushResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return whiteboardPushResult{}, fmt.Errorf("wetalk: push whiteboard message: %w", err)
	}
	body, err := readResponse(resp)
	if err != nil {
		return whiteboardPushResult{}, fmt.Errorf("wetalk: push whiteboard message: %w", err)
	}
	inner, err := unwrapEnvelope(body)
	if err != nil {
		return whiteboardPushResult{}, err
	}
	var result whiteboardPushResult
	if err := json.Unmarshal(inner, &result); err != nil {
		return whiteboardPushResult{}, fmt.Errorf("wetalk: decode whiteboard push response: %w", err)
	}
	if !result.Started {
		return result, errors.New("wetalk: whiteboard push was not started")
	}
	if result.MessageID == "" {
		return result, errors.New("wetalk: whiteboard push response has no messageId")
	}
	return result, nil
}

func (c *client) newRequest(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
	endpoint := c.serverURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("wetalk: build %s %s request: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func subscriptionQuery(target subscribeTarget) (url.Values, error) {
	projectID := strings.TrimSpace(target.ProjectID)
	docIDs := normalizeIDs(target.DocIDs)
	if projectID != "" && len(docIDs) > 0 {
		return nil, errors.New("wetalk: subscribe target cannot contain both projectId and docIds")
	}
	query := make(url.Values)
	switch {
	case projectID != "":
		query.Set("projectId", projectID)
	case len(docIDs) == 0:
		return nil, errors.New("wetalk: subscribe target requires projectId or docIds")
	case len(docIDs) > maxSubscriptionDocIDs:
		return nil, fmt.Errorf("wetalk: docIds exceeds the %d-item limit", maxSubscriptionDocIDs)
	case containsBlank(docIDs):
		return nil, errors.New("wetalk: docIds cannot contain blank IDs")
	default:
		query.Set("docIds", strings.Join(docIDs, ","))
	}
	return query, nil
}

func readResponse(resp *http.Response) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodySize+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBodySize {
		return nil, errors.New("response exceeds 8 MiB")
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: HTTP %d", errAuthRejected, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	return body, nil
}

// unwrapEnvelope checks WeTalk's standard {"code":0,"msg":...,"data":...}
// JSON wrapper and returns the inner data payload when present, or the original
// body for bare JSON responses.
func unwrapEnvelope(body []byte) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("wetalk: empty JSON response")
	}
	var env struct {
		Code    int             `json:"code"`
		Msg     string          `json:"msg"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("wetalk: decode response envelope: %w", err)
	}
	if err := apiResponseError(env.Code, firstNonEmpty(env.Msg, env.Message)); err != nil {
		return nil, err
	}
	if data := bytes.TrimSpace(env.Data); len(data) > 0 && !bytes.Equal(data, []byte("null")) {
		return data, nil
	}
	return trimmed, nil
}

func apiResponseError(code int, message string) error {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return fmt.Errorf("%w: code=%d", errAuthRejected, code)
	}
	if code != 0 && code != http.StatusOK {
		if message != "" {
			return fmt.Errorf("wetalk: API error %d: %s", code, message)
		}
		return fmt.Errorf("wetalk: API error %d", code)
	}
	return nil
}
