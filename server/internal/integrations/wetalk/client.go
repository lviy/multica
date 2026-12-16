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
)

const (
	maxSSELineSize      = 1 << 20
	maxResponseBodySize = 8 << 20
	maxStreamErrorSize  = 64 << 10
)

// ErrAuthRejected marks an authoritative credential or subscription rejection.
// In particular, WeTalk can return HTTP 200 with a JSON error instead of an SSE
// stream; callers must not retry that response in a reconnect loop.
var ErrAuthRejected = errors.New("wetalk: authentication or subscription rejected")

// Client calls WeTalk's authenticated HTTP and SSE APIs.
type Client struct {
	serverURL  string
	apiKey     string
	httpClient *http.Client
}

// NewClient constructs a WeTalk client. A nil httpClient uses
// http.DefaultClient; tests inject the httptest server's client.
func NewClient(serverURL, apiKey string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{
		serverURL:  strings.TrimRight(strings.TrimSpace(serverURL), "/"),
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: httpClient,
	}
}

// SessionInfo identifies the user authenticated by the API key.
type SessionInfo struct {
	ID      string `json:"id"`
	EngName string `json:"engName"`
	Name    string `json:"name"`
}

// SubscribeTarget selects either one project or an explicit set of discussion
// documents. DocIDs follows WeTalk's 50-document subscription limit.
type SubscribeTarget struct {
	ProjectID string
	DocIDs    []string
}

// DiscussionMessage is the common message shape used by SSE and catch-up reads.
type DiscussionMessage struct {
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

// SSEEvent is an event-stream envelope. Message events populate the embedded
// DiscussionMessage; mutation and doc_edit events retain their kind and common
// document/timestamp fields.
type SSEEvent struct {
	Kind string `json:"kind"`
	DiscussionMessage
}

// WhiteboardPushRequest asks a whiteboard bot to post final content to a group.
type WhiteboardPushRequest struct {
	AgentVID string   `json:"agentVid"`
	DocID    string   `json:"docId"`
	Content  string   `json:"content"`
	Mentions []string `json:"mentions,omitempty"`
}

// WhiteboardPushResult reports whether WeTalk started the push and its message.
type WhiteboardPushResult struct {
	Started   bool   `json:"started"`
	MessageID string `json:"messageId"`
}

// ValidateSession verifies the API key and returns its current user.
func (c *Client) ValidateSession(ctx context.Context) (SessionInfo, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/auth/session", nil, nil)
	if err != nil {
		return SessionInfo{}, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return SessionInfo{}, fmt.Errorf("wetalk: validate session: %w", err)
	}
	body, err := readResponse(resp)
	if err != nil {
		return SessionInfo{}, fmt.Errorf("wetalk: validate session: %w", err)
	}
	var payload struct {
		SessionInfo
		VID     string       `json:"vid"`
		User    *SessionInfo `json:"user"`
		Code    int          `json:"code"`
		Message string       `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return SessionInfo{}, fmt.Errorf("wetalk: decode session response: %w", err)
	}
	if err := apiResponseError(payload.Code, payload.Message); err != nil {
		return SessionInfo{}, err
	}
	info := payload.SessionInfo
	if payload.User != nil {
		info = *payload.User
	}
	if info.ID == "" {
		info.ID = firstNonEmpty(payload.VID, payload.SessionInfo.ID)
	}
	if info.ID == "" && info.EngName == "" && info.Name == "" {
		return SessionInfo{}, errors.New("wetalk: session response has no current user")
	}
	return info, nil
}

// SubscribeEvents streams events until the server closes the stream, ctx is
// cancelled, or onEvent returns an error. Context cancellation is a graceful
// shutdown and returns nil. Heartbeat comments and subscribed control frames
// are consumed without invoking onEvent.
func (c *Client) SubscribeEvents(ctx context.Context, target SubscribeTarget, onEvent func(SSEEvent) error) error {
	if onEvent == nil {
		return errors.New("wetalk: onEvent is required")
	}
	query, err := subscriptionQuery(target)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodGet, "/api/disc-events/subscribe", query, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("wetalk: subscribe events: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStreamErrorSize))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: HTTP %d", ErrAuthRejected, resp.StatusCode)
		}
		return fmt.Errorf("wetalk: subscribe events: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	contentType := resp.Header.Get("Content-Type")
	if !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStreamErrorSize))
		detail := strings.TrimSpace(string(body))
		if detail == "" {
			return fmt.Errorf("%w: HTTP %d returned Content-Type %q", ErrAuthRejected, resp.StatusCode, contentType)
		}
		return fmt.Errorf("%w: HTTP %d returned Content-Type %q: %s", ErrAuthRejected, resp.StatusCode, contentType, detail)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), maxSSELineSize)
	eventName := ""
	var dataLines []string
	dispatch := func() error {
		if len(dataLines) == 0 || eventName == "subscribed" {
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
		event := SSEEvent{
			Kind:              envelope.Kind,
			DiscussionMessage: msg,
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
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("wetalk: read event stream: %w", err)
	}
	return nil
}

// FetchMessagesSince retrieves discussion messages at or after sinceMs for
// reconnect catch-up.
func (c *Client) FetchMessagesSince(ctx context.Context, docID string, sinceMs int64) ([]DiscussionMessage, error) {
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
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("wetalk: empty messages response")
	}
	var payload struct {
		Messages []json.RawMessage `json:"messages"`
		Code     int               `json:"code"`
		Message  string            `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, fmt.Errorf("wetalk: decode messages response: %w", err)
	}
	if err := apiResponseError(payload.Code, payload.Message); err != nil {
		return nil, err
	}
	return decodeDiscussionMessages(payload.Messages, strings.TrimSpace(docID))
}

func decodeDiscussionMessages(raws []json.RawMessage, fallbackDocID string) ([]DiscussionMessage, error) {
	out := make([]DiscussionMessage, 0, len(raws))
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
func decodeDiscussionMessage(raw json.RawMessage, fallbackDocID string, allowKindFallback bool) (DiscussionMessage, bool, error) {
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
		return DiscussionMessage{}, false, err
	}
	if wire.Deleted || wire.IsDeleted || wire.Recalled || wire.IsRecalled {
		return DiscussionMessage{}, false, nil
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

	return DiscussionMessage{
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

// PushWhiteboardMessage posts bot content and validates that WeTalk accepted
// and started the push.
func (c *Client) PushWhiteboardMessage(ctx context.Context, push WhiteboardPushRequest) (WhiteboardPushResult, error) {
	requestBody, err := json.Marshal(push)
	if err != nil {
		return WhiteboardPushResult{}, fmt.Errorf("wetalk: encode whiteboard push: %w", err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/knot-agents/whiteboard-push", nil, bytes.NewReader(requestBody))
	if err != nil {
		return WhiteboardPushResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return WhiteboardPushResult{}, fmt.Errorf("wetalk: push whiteboard message: %w", err)
	}
	body, err := readResponse(resp)
	if err != nil {
		return WhiteboardPushResult{}, fmt.Errorf("wetalk: push whiteboard message: %w", err)
	}
	var payload struct {
		WhiteboardPushResult
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return WhiteboardPushResult{}, fmt.Errorf("wetalk: decode whiteboard push response: %w", err)
	}
	if err := apiResponseError(payload.Code, payload.Message); err != nil {
		return WhiteboardPushResult{}, err
	}
	result := payload.WhiteboardPushResult
	if !result.Started {
		return result, errors.New("wetalk: whiteboard push was not started")
	}
	if result.MessageID == "" {
		return result, errors.New("wetalk: whiteboard push response has no messageId")
	}
	return result, nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, query url.Values, body io.Reader) (*http.Request, error) {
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

func subscriptionQuery(target SubscribeTarget) (url.Values, error) {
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
		return nil, fmt.Errorf("%w: HTTP %d", ErrAuthRejected, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	return body, nil
}

func apiResponseError(code int, message string) error {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return fmt.Errorf("%w: code=%d", ErrAuthRejected, code)
	}
	if code >= 400 {
		if message != "" {
			return fmt.Errorf("wetalk: API error %d: %s", code, message)
		}
		return fmt.Errorf("wetalk: API error %d", code)
	}
	return nil
}
