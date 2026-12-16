package wetalk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
)

func TestChannelConnectMultiProjectCatchUpAndSend(t *testing.T) {
	box := newConfigTestBox(t)
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	proc := NewInboundProcessor(store, disp, "https://multica.local", nil)

	var sseCalls atomic.Int32
	var catchUpCalls atomic.Int32
	var pushCalls atomic.Int32
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/disc-events/subscribe":
			call := sseCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			pid := r.URL.Query().Get("projectId")
			_, _ = fmt.Fprintf(w, "event: subscribed\ndata: {\"projectId\":%q}\n\n", pid)
			if flusher != nil {
				flusher.Flush()
			}
			if call <= 2 {
				if pid == "proj-1" {
					ev := marshalEventJSON(t, "message", discussionMessage{
						DocID: "doc-1", MessageID: "sse-msg-1", AuthorVID: "2199025088954",
						AuthorName: "xeryliu", Content: "@丑橘 第一条消息",
						Mentions: []string{"a_knot_b8b40eb670"}, Timestamp: 1700000001000,
					})
					_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
					if flusher != nil {
						flusher.Flush()
					}
					select {
					case <-firstDone:
					default:
						close(firstDone)
					}
				}
				// Wait for proj-1 event to be processed then simulate disconnect.
				<-firstDone
				return
			}
			// Second Connect: stay open until cancelled.
			select {
			case <-secondDone:
			default:
				close(secondDone)
			}
			<-r.Context().Done()
		case "/api/documents/doc-1/messages":
			catchUpCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			// Includes already-seen sse-msg-1 (must be deduped) + missed msg-2.
			_, _ = fmt.Fprint(w, `{"messages":[
				{"id":"sse-msg-1","authorId":"2199025088954","authorName":"xeryliu","content":"@丑橘 第一条消息","mentions":["a_knot_b8b40eb670"],"timestamp":1700000001000},
				{"id":"missed-msg-2","authorId":"2199025088954","authorName":"xeryliu","content":"@丑橘 断线补拉消息","mentions":["a_knot_b8b40eb670"],"timestamp":1700000002000}
			]}`)
		case "/api/knot-agents/whiteboard-push":
			n := pushCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"started":true,"messageId":"push-%d"}`, n)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	cfg.ProjectIDs = []string{"proj-1", "proj-2"}
	rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}

	reg := channel.NewRegistry()
	RegisterWeTalk(reg, ChannelDeps{
		Box:              box,
		Inbound:          proc,
		HTTPClient:       server.Client(),
		StreamHTTPClient: server.Client(),
	})

	// First Connect: receives sse-msg-1, creates hidden issue, then disconnects.
	ch1, err := reg.Build(channel.Config{Type: typeWeTalk, ID: store.installation.ID, Raw: rawCfg})
	if err != nil {
		t.Fatalf("Build ch1: %v", err)
	}
	if ch1.Type() != typeWeTalk || ch1.Capabilities() != channel.CapText {
		t.Fatalf("unexpected type/caps: %v / %v", ch1.Type(), ch1.Capabilities())
	}
	if err := ch1.Connect(context.Background()); err == nil {
		t.Fatal("expected non-nil error when SSE stream closed unexpectedly")
	}
	if err := ch1.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}

	// Second Connect (rebuilt channel simulating Supervisor reconnect): must
	// backfill doc-1 using shared lastSeenMs, dedup sse-msg-1, and dispatch missed-msg-2.
	ch2, err := reg.Build(channel.Config{Type: typeWeTalk, ID: store.installation.ID, Raw: rawCfg})
	if err != nil {
		t.Fatalf("Build ch2: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- ch2.Connect(ctx)
	}()
	select {
	case <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for second Connect")
	}
	// Wait for async post-subscribed catchUp to finish before cancelling.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		disp.mu.Lock()
		nComments := len(disp.comments)
		disp.mu.Unlock()
		if catchUpCalls.Load() >= 1 && nComments >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("second Connect after cancel = %v, want nil", err)
	}

	if catchUpCalls.Load() != 1 {
		t.Fatalf("catchUpCalls = %d, want 1", catchUpCalls.Load())
	}
	if len(disp.createdHidden) != 1 {
		t.Fatalf("createdHidden = %d, want 1", len(disp.createdHidden))
	}
	if len(disp.comments) != 1 {
		t.Fatalf("comments = %d, want 1 (missed-msg-2)", len(disp.comments))
	}

	// Verify Send method implements channel.Channel outbound path.
	sendRes, err := ch2.Send(context.Background(), channel.OutboundMessage{
		ChatID: "doc-1",
		Text:   "direct send test",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if sendRes.MessageID == "" {
		t.Fatal("Send returned empty MessageID")
	}
}

func TestChannelConnectParksOnAuthRejectedWithoutStorm(t *testing.T) {
	box := newConfigTestBox(t)
	store := newFakeInboundStore()
	proc := NewInboundProcessor(store, newFakeIssueDispatcher(), "", nil)

	var attempts atomic.Int32
	rejected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			close(rejected)
		}
		// WeTalk's HTTP 200 + JSON 401 quirk.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"code":401,"message":"invalid api key"}`)
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	rawCfg, err := encodeConfig(cfg, "oden_ak_bad", box)
	if err != nil {
		t.Fatal(err)
	}

	reg := channel.NewRegistry()
	RegisterWeTalk(reg, ChannelDeps{
		Box:              box,
		Inbound:          proc,
		HTTPClient:       server.Client(),
		StreamHTTPClient: server.Client(),
	})
	ch, err := reg.Build(channel.Config{Type: typeWeTalk, ID: store.installation.ID, Raw: rawCfg})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- ch.Connect(ctx)
	}()

	select {
	case <-rejected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth rejection")
	}

	// Ensure Connect stays parked (no retry storm) until ctx is cancelled.
	select {
	case err := <-errCh:
		t.Fatalf("Connect returned early (%v); should park on ErrAuthRejected until rotation/cancel", err)
	case <-time.After(100 * time.Millisecond):
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (must not reconnect on auth rejection)", got)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Connect after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Connect did not exit after cancel")
	}
}

func TestChannelCatchUpHaltsCursorOnMessageFailure(t *testing.T) {
	box := newConfigTestBox(t)
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	proc := NewInboundProcessor(store, disp, "https://multica.local", nil)

	var fetchCalls atomic.Int32
	var secondSince atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/documents/doc-1/messages":
			n := fetchCalls.Add(1)
			if n == 2 {
				var parsed int64
				_, _ = fmt.Sscanf(r.URL.Query().Get("since"), "%d", &parsed)
				secondSince.Store(parsed)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"messages":[
				{"id":"m1","authorId":"2199025088954","authorName":"xeryliu","content":"@丑橘 第一条","mentions":["a_knot_b8b40eb670"],"timestamp":1000},
				{"id":"m2","authorId":"2199025088954","authorName":"xeryliu","content":"@丑橘 第二条","mentions":["a_knot_b8b40eb670"],"timestamp":2000}
			]}`)
		case "/api/knot-agents/whiteboard-push":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"started":true,"messageId":"ack-1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := decodeCredentials(rawCfg, box)
	if err != nil {
		t.Fatal(err)
	}

	tracker := newLastSeenTracker()
	tracker.Update(store.installation.ID, "doc-1", 500)
	ch := &wetalkChannel{
		installationID: store.installation.ID,
		creds:          creds,
		apiClient:      newClient(creds.ServerURL, creds.APIKey, server.Client()),
		streamClient:   newClient(creds.ServerURL, creds.APIKey, server.Client()),
		inbound:        proc,
		lastSeen:       tracker,
		logger:         proc.logger,
	}

	// First catchUp: M1 fails transiently; cursor MUST stay at 500 and M2 MUST NOT be skipped.
	disp.failNextCreate = errors.New("transient db error")
	ch.catchUp(context.Background())

	snap := tracker.Snapshot(store.installation.ID)
	if snap["doc-1"] != 500 {
		t.Fatalf("lastSeen advanced past failed message: got %d, want 500", snap["doc-1"])
	}
	if len(disp.createdHidden) != 0 || len(disp.comments) != 0 {
		t.Fatalf("expected 0 dispatches after M1 failure, got hidden=%d comments=%d", len(disp.createdHidden), len(disp.comments))
	}

	// Second catchUp: retries from 500, succeeds on both M1 and M2, advances cursor to 2000.
	ch.catchUp(context.Background())
	if secondSince.Load() != 500 {
		t.Fatalf("second catchUp since = %d, want 500", secondSince.Load())
	}
	snap = tracker.Snapshot(store.installation.ID)
	if snap["doc-1"] != 2000 {
		t.Fatalf("lastSeen after successful catchUp = %d, want 2000", snap["doc-1"])
	}
	if len(disp.createdHidden) != 1 || len(disp.comments) != 1 {
		t.Fatalf("expected M1 hidden issue + M2 comment, got hidden=%d comments=%d", len(disp.createdHidden), len(disp.comments))
	}
}

func TestChannelIsolatesSingleTarget403(t *testing.T) {
	box := newConfigTestBox(t)
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	proc := NewInboundProcessor(store, disp, "https://multica.local", nil)

	okDelivered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/disc-events/subscribe":
			pid := r.URL.Query().Get("projectId")
			if pid == "proj-forbidden" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprint(w, `{"code":403,"message":"forbidden"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprintf(w, "event: subscribed\ndata: {\"projectId\":%q}\n\n", pid)
			ev := marshalEventJSON(t, "message", discussionMessage{
				DocID: "doc-ok", MessageID: "msg-ok", AuthorVID: "2199025088954",
				AuthorName: "xeryliu", Content: "@丑橘 健康项目消息",
				Mentions: []string{"a_knot_b8b40eb670"}, Timestamp: 1700000005000,
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case okDelivered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		case "/api/knot-agents/whiteboard-push":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"started":true,"messageId":"ack-ok"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	cfg.ProjectIDs = []string{"proj-forbidden", "proj-ok"}
	rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}

	reg := channel.NewRegistry()
	RegisterWeTalk(reg, ChannelDeps{
		Box:              box,
		Inbound:          proc,
		HTTPClient:       server.Client(),
		StreamHTTPClient: server.Client(),
	})
	ch, err := reg.Build(channel.Config{Type: typeWeTalk, ID: store.installation.ID, Raw: rawCfg})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- ch.Connect(ctx)
	}()

	select {
	case <-okDelivered:
	case <-time.After(5 * time.Second):
		t.Fatal("healthy sibling project stream did not deliver event after 403 on forbidden project")
	}

	// Wait until the message is processed by InboundProcessor.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		disp.mu.Lock()
		n := len(disp.createdHidden)
		disp.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Ensure Connect did NOT tear down healthy stream because of proj-forbidden's 403.
	select {
	case err := <-errCh:
		t.Fatalf("Connect exited prematurely on single-target 403: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Connect after cancel = %v, want nil", err)
	}
	if len(disp.createdHidden) != 1 {
		t.Fatalf("createdHidden = %d, want 1", len(disp.createdHidden))
	}
}
