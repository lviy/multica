package wetalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestClientValidateSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/auth/session" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer api-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]string{"id": "2199025088954", "engName": "xeryliu", "name": "刘"},
		})
	}))
	defer server.Close()

	client := newClient(server.URL+"/", " api-key ", server.Client())
	info, err := client.validateSession(context.Background())
	if err != nil {
		t.Fatalf("ValidateSession: %v", err)
	}
	want := sessionInfo{ID: "2199025088954", EngName: "xeryliu", Name: "刘"}
	if info != want {
		t.Fatalf("sessionInfo = %+v, want %+v", info, want)
	}
}

func TestClientValidateSessionUnauthorized(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "HTTP 401", status: http.StatusUnauthorized, body: `{"code":401,"message":"invalid token"}`},
		{name: "HTTP 200 JSON 401", status: http.StatusOK, body: `{"code":401,"message":"invalid token"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := newClient(server.URL, "bad-key", server.Client())
			if _, err := client.validateSession(context.Background()); !errors.Is(err, errAuthRejected) {
				t.Fatalf("error = %v, want errAuthRejected", err)
			}
		})
	}
}

func TestClientSubscribeEvents(t *testing.T) {
	longContent := strings.Repeat("x", 128*1024)
	message := discussionMessage{
		DocID:      "doc-1",
		MessageID:  "message-1",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    longContent,
		MsgKind:    "text",
		Mentions:   []string{"a_knot_b8b40eb670"},
		ReplyTo:    "message-0",
		Timestamp:  1700000000001,
	}
	messageJSON := marshalEventJSON(t, "message", message)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/disc-events/subscribe" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("projectId"); got != "project-1" {
			t.Errorf("projectId = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer api-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "text/event-stream" {
			t.Errorf("Accept = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = fmt.Fprintf(w, "event: subscribed\ndata: {\"projectId\":\"project-1\"}\n\n")
		_, _ = fmt.Fprint(w, ": ping\n\n")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", messageJSON)
		_, _ = fmt.Fprint(w, "event: mutation\ndata: {\"docId\":\"doc-1\",\"timestamp\":1700000000002}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"kind\":\"doc_edit\",\"docId\":\"doc-2\",\"timestamp\":1700000000003}\n\n")
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	var events []sseEvent
	var subscribedCalled bool
	err := client.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "project-1"}, func() {
		subscribedCalled = true
	}, func(event sseEvent) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("subscribeEvents: %v", err)
	}
	if !subscribedCalled {
		t.Fatal("onSubscribed callback was not invoked")
	}
	if len(events) != 3 {
		t.Fatalf("received %d events, want 3 (subscribed and ping must be ignored): %+v", len(events), events)
	}
	if events[0].Kind != "message" || !reflect.DeepEqual(events[0].discussionMessage, message) {
		t.Errorf("message event mismatch: kind=%q message=%+v", events[0].Kind, events[0].discussionMessage)
	}
	if len(events[0].Content) != 128*1024 {
		t.Errorf("long content length = %d", len(events[0].Content))
	}
	if events[1].Kind != "mutation" || events[1].DocID != "doc-1" || events[1].Timestamp != 1700000000002 {
		t.Errorf("mutation event = %+v", events[1])
	}
	if events[2].Kind != "doc_edit" || events[2].DocID != "doc-2" {
		t.Errorf("doc_edit event = %+v", events[2])
	}
}

func TestClientSubscribeEventsDocIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("docIds"); got != "doc-1,doc-2" {
			t.Errorf("docIds = %q", got)
		}
		if got := r.URL.Query().Get("projectId"); got != "" {
			t.Errorf("unexpected projectId = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"kind\":\"doc_edit\",\"docId\":\"doc-2\"}\n\n")
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	var events []sseEvent
	if err := client.subscribeEvents(context.Background(), subscribeTarget{DocIDs: []string{"doc-1", "doc-2"}}, nil, func(event sseEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	if len(events) != 1 || events[0].DocID != "doc-2" {
		t.Fatalf("events = %+v", events)
	}
}

func TestClientSubscribeEventsRejectsHTTP200JSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = fmt.Fprint(w, `{"code":401,"message":"invalid token"}`)
	}))
	defer server.Close()

	client := newClient(server.URL, "bad-key", server.Client())
	called := false
	err := client.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "project-1"}, nil, func(sseEvent) error {
		called = true
		return nil
	})
	if !errors.Is(err, errAuthRejected) {
		t.Fatalf("error = %v, want errAuthRejected", err)
	}
	if called {
		t.Fatal("onEvent was called for a JSON auth rejection")
	}
}

func TestClientSubscribeEventsContextCancel(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newClient(server.URL, "api-key", server.Client())
	errCh := make(chan error, 1)
	go func() {
		errCh <- client.subscribeEvents(ctx, subscribeTarget{ProjectID: "project-1"}, nil, func(sseEvent) error { return nil })
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not start")
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("SubscribeEvents after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubscribeEvents did not exit after cancellation")
	}
}

func TestClientFetchMessagesSince(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/documents/doc-1/messages" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("since"); got != "1700000000000" {
			t.Errorf("since = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer api-key" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"messages":[{"docId":"doc-1","messageId":"message-1","authorVid":"vid-1","authorName":"Alice","content":"hello","msgKind":"text","mentions":["a_knot_b8b40eb670"],"replyTo":"message-0","timestamp":1700000000001}]}`)
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	messages, err := client.fetchMessagesSince(context.Background(), "doc-1", 1700000000000)
	if err != nil {
		t.Fatalf("FetchMessagesSince: %v", err)
	}
	want := []discussionMessage{{
		DocID: "doc-1", MessageID: "message-1", AuthorVID: "vid-1", AuthorName: "Alice",
		Content: "hello", MsgKind: "text", Mentions: []string{"a_knot_b8b40eb670"},
		ReplyTo: "message-0", Timestamp: 1700000000001,
	}}
	if !reflect.DeepEqual(messages, want) {
		t.Fatalf("messages = %+v, want %+v", messages, want)
	}
}

func TestClientPushWhiteboardMessage(t *testing.T) {
	wantRequest := whiteboardPushRequest{
		AgentVID: "a_knot_b8b40eb670",
		DocID:    "doc-1",
		Content:  "已派单 LVIY-543",
		Mentions: []string{"2199025088954"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/knot-agents/whiteboard-push" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer api-key" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		var got whiteboardPushRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !reflect.DeepEqual(got, wantRequest) {
			t.Errorf("request body = %+v, want %+v", got, wantRequest)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"started":true,"messageId":"message-ack"}`)
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	result, err := client.pushWhiteboardMessage(context.Background(), wantRequest)
	if err != nil {
		t.Fatalf("PushWhiteboardMessage: %v", err)
	}
	if !result.Started || result.MessageID != "message-ack" {
		t.Fatalf("result = %+v", result)
	}
}

func TestClientPushWhiteboardMessageOmitsEmptyMentions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if _, exists := body["mentions"]; exists {
			t.Errorf("empty mentions was not omitted: %+v", body)
		}
		_, _ = fmt.Fprint(w, `{"started":true,"messageId":"message-ack"}`)
	}))
	defer server.Close()
	client := newClient(server.URL, "api-key", server.Client())
	_, err := client.pushWhiteboardMessage(context.Background(), whiteboardPushRequest{AgentVID: "agent", DocID: "doc", Content: "ack"})
	if err != nil {
		t.Fatalf("PushWhiteboardMessage: %v", err)
	}
}

func TestClientPushWhiteboardMessageErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		authError bool
	}{
		{name: "HTTP error", status: http.StatusInternalServerError, body: `{"message":"failed"}`},
		{name: "JSON auth error", status: http.StatusOK, body: `{"code":401,"message":"invalid token"}`, authError: true},
		{name: "not started", status: http.StatusOK, body: `{"started":false,"messageId":"message-ack"}`},
		{name: "missing message ID", status: http.StatusOK, body: `{"started":true}`},
		{name: "malformed JSON", status: http.StatusOK, body: `not-json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := newClient(server.URL, "api-key", server.Client())
			_, err := client.pushWhiteboardMessage(context.Background(), whiteboardPushRequest{AgentVID: "agent", DocID: "doc", Content: "ack"})
			if err == nil {
				t.Fatal("PushWhiteboardMessage succeeded, want error")
			}
			if tc.authError != errors.Is(err, errAuthRejected) {
				t.Fatalf("errors.Is(errAuthRejected) = %v, want %v (error %v)", errors.Is(err, errAuthRejected), tc.authError, err)
			}
		})
	}
}

func marshalEventJSON(t *testing.T, kind string, message discussionMessage) string {
	t.Helper()
	raw, err := json.Marshal(sseEvent{Kind: kind, discussionMessage: message})
	if err != nil {
		t.Fatalf("marshal SSE event: %v", err)
	}
	return string(raw)
}

func TestClientValidateSessionTopLevelVID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"vid":"2199025088954","user":{"engName":"xeryliu","name":"刘"}}`)
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	info, err := client.validateSession(context.Background())
	if err != nil {
		t.Fatalf("ValidateSession: %v", err)
	}
	if info.ID != "2199025088954" || info.EngName != "xeryliu" || info.Name != "刘" {
		t.Fatalf("sessionInfo = %+v", info)
	}
}

func TestClientSubscribeEvents502IsRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprint(w, "<html>502 Bad Gateway</html>")
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	err := client.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "project-1"}, nil, func(sseEvent) error { return nil })
	if err == nil {
		t.Fatal("expected error for HTTP 502")
	}
	if errors.Is(err, errAuthRejected) {
		t.Fatalf("HTTP 502 must be retryable, not errAuthRejected: %v", err)
	}
}

func TestClientFetchMessagesSinceAlternateWireShapes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"messages":[
			{"id":"m1","authorId":"2199025088954","authorName":"xeryliu","content":"hi","kind":"text","mentions":[{"vid":"a_knot_b8b40eb670"}],"replyTo":{"id":"m0","authorVid":"a_knot_b8b40eb670"},"timestamp":1700000000010},
			{"id":"m2","authorId":"2199025088954","content":"recalled","recalled":true,"timestamp":1700000000011}
		]}`)
	}))
	defer server.Close()

	client := newClient(server.URL, "api-key", server.Client())
	msgs, err := client.fetchMessagesSince(context.Background(), "doc-42", 1700000000000)
	if err != nil {
		t.Fatalf("FetchMessagesSince: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want 1 (recalled must be skipped): %+v", len(msgs), msgs)
	}
	got := msgs[0]
	if got.DocID != "doc-42" || got.MessageID != "m1" || got.AuthorVID != "2199025088954" ||
		got.MsgKind != "text" || got.ReplyTo != "m0" || got.ReplyToAuthorVID != "a_knot_b8b40eb670" ||
		!reflect.DeepEqual(got.Mentions, []string{"a_knot_b8b40eb670"}) {
		t.Fatalf("unexpected decoded message: %+v", got)
	}
}

func TestClientSubscribeEventsIdleTimeoutAndHeartbeatReset(t *testing.T) {
	silentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer silentServer.Close()

	c := newClient(silentServer.URL, "api-key", silentServer.Client())
	c.streamIdleTimeout = 60 * time.Millisecond
	start := time.Now()
	err := c.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "p1"}, nil, func(sseEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("silent stream err = %v, want idle timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("idle timeout took %s, expected prompt teardown", elapsed)
	}

	pingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 4; i++ {
			_, _ = fmt.Fprint(w, ": ping\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
		}
		_, _ = fmt.Fprint(w, "data: {\"kind\":\"doc_edit\",\"docId\":\"doc-alive\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer pingServer.Close()

	c2 := newClient(pingServer.URL, "api-key", pingServer.Client())
	c2.streamIdleTimeout = 70 * time.Millisecond
	var got []sseEvent
	if err := c2.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "p1"}, nil, func(ev sseEvent) error {
		got = append(got, ev)
		return nil
	}); err != nil {
		t.Fatalf("heartbeat stream failed: %v", err)
	}
	if len(got) != 1 || got[0].DocID != "doc-alive" {
		t.Fatalf("heartbeat stream events = %+v, want doc-alive", got)
	}
}

func TestClientSubscribeEventsDistinguishes403TargetForbidden(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		ct     string
		body   string
	}{
		{name: "HTTP 403", status: http.StatusForbidden, ct: "application/json", body: `{"code":403,"message":"forbidden"}`},
		{name: "HTTP 200 JSON 403", status: http.StatusOK, ct: "application/json", body: `{"code":403,"message":"no project access"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ct)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			c := newClient(server.URL, "api-key", server.Client())
			err := c.subscribeEvents(context.Background(), subscribeTarget{ProjectID: "p-forbidden"}, nil, func(sseEvent) error { return nil })
			if !errors.Is(err, errTargetForbidden) {
				t.Fatalf("err = %v, want errTargetForbidden", err)
			}
			if errors.Is(err, errAuthRejected) {
				t.Fatalf("403 must not be classified as global errAuthRejected: %v", err)
			}
		})
	}
}

func TestClientUnwrapsCodeDataEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/session":
			_, _ = w.Write([]byte(`{"code":0,"data":{"user":{"id":"2199025088954","engName":"xeryliu","name":"刘轩睿"}}}`))
		case "/api/documents/doc-env/messages":
			_, _ = w.Write([]byte(`{"code":0,"data":{"messages":[{"id":"m-env-1","authorId":"2199025088954","authorName":"刘轩睿","content":"hello","timestamp":1797408946993,"kind":"text"}]}}`))
		case "/api/knot-agents/whiteboard-push":
			_, _ = w.Write([]byte(`{"code":0,"data":{"started":true,"messageId":"msg-env-1"}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	c := newClient(server.URL, "api-key", server.Client())
	info, err := c.validateSession(context.Background())
	if err != nil {
		t.Fatalf("validateSession: %v", err)
	}
	if info.ID != "2199025088954" || info.EngName != "xeryliu" {
		t.Fatalf("sessionInfo = %+v", info)
	}
	msgs, err := c.fetchMessagesSince(context.Background(), "doc-env", 1000)
	if err != nil {
		t.Fatalf("fetchMessagesSince: %v", err)
	}
	if len(msgs) != 1 || msgs[0].MessageID != "m-env-1" || msgs[0].AuthorVID != "2199025088954" {
		t.Fatalf("messages = %+v", msgs)
	}
	res, err := c.pushWhiteboardMessage(context.Background(), whiteboardPushRequest{
		AgentVID: "a_knot_b8b40eb670",
		DocID:    "doc-env",
		Content:  "ack",
	})
	if err != nil {
		t.Fatalf("pushWhiteboardMessage: %v", err)
	}
	if !res.Started || res.MessageID != "msg-env-1" {
		t.Fatalf("push result = %+v", res)
	}
}
