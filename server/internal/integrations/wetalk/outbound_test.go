package wetalk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type fakeOutboundStore struct {
	bindings     []db.WetalkDiscussionIssueBinding
	installation db.ChannelInstallation
	issue        db.Issue
	workspace    db.Workspace
	agents       map[string]db.Agent
}

func (f *fakeOutboundStore) ListWeTalkDiscussionIssueBindingsByIssue(_ context.Context, _ pgtype.UUID) ([]db.WetalkDiscussionIssueBinding, error) {
	return f.bindings, nil
}

func (f *fakeOutboundStore) GetChannelInstallation(_ context.Context, _ db.GetChannelInstallationParams) (db.ChannelInstallation, error) {
	return f.installation, nil
}

func (f *fakeOutboundStore) GetIssue(_ context.Context, _ pgtype.UUID) (db.Issue, error) {
	return f.issue, nil
}

func (f *fakeOutboundStore) GetWorkspace(_ context.Context, _ pgtype.UUID) (db.Workspace, error) {
	return f.workspace, nil
}

func (f *fakeOutboundStore) GetAgent(_ context.Context, id pgtype.UUID) (db.Agent, error) {
	return f.agents[util.UUIDToString(id)], nil
}

func TestOutboundPushesAgentReplyAndFiltersNonAgent(t *testing.T) {
	box := newConfigTestBox(t)
	var mu sync.Mutex
	var received []WhiteboardPushRequest
	pushedCh := make(chan struct{}, 4)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req WhiteboardPushRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode push: %v", err)
		}
		mu.Lock()
		received = append(received, req)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"started":true,"messageId":"out-msg-1"}`))
		pushedCh <- struct{}{}
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	cfg.ReplyBack = true
	rawCfg, err := EncodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}

	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	instID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	tutuID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	andaID := util.MustParseUUID("44444444-4444-4444-8444-444444444444")
	issueID := util.MustParseUUID("66666666-6666-4666-8666-666666666543")

	store := &fakeOutboundStore{
		bindings: []db.WetalkDiscussionIssueBinding{
			{InstallationID: instID, DiscussionID: "doc-1", IssueID: issueID},
		},
		installation: db.ChannelInstallation{
			ID:          instID,
			WorkspaceID: wsID,
			AgentID:     tutuID,
			ChannelType: string(TypeWeTalk),
			Status:      "active",
			Config:      rawCfg,
		},
		issue:     db.Issue{ID: issueID, WorkspaceID: wsID, Number: 543},
		workspace: db.Workspace{ID: wsID, Slug: "lviylab", IssuePrefix: "LVIY"},
		agents: map[string]db.Agent{
			util.UUIDToString(tutuID): {ID: tutuID, Name: "兔兔"},
			util.UUIDToString(andaID): {ID: andaID, Name: "安达"},
		},
	}

	var recordedID string
	recordedCh := make(chan struct{}, 1)
	outbound := NewOutbound(store, box, "https://multica.local", server.Client(), func(_ pgtype.UUID, msgID string) {
		mu.Lock()
		recordedID = msgID
		mu.Unlock()
		select {
		case recordedCh <- struct{}{}:
		default:
		}
	}, nil)
	defer outbound.Close()

	bus := events.New()
	outbound.Register(bus)

	// Member comment and status_change comment must be ignored.
	bus.Publish(events.Event{
		Type: protocol.EventCommentCreated,
		Payload: map[string]any{
			"comment": map[string]any{
				"issue_id":    util.UUIDToString(issueID),
				"author_type": "member",
				"author_id":   "55555555-5555-4555-8555-555555555555",
				"content":     "human prompt",
				"type":        "comment",
			},
		},
	})
	bus.Publish(events.Event{
		Type: protocol.EventCommentCreated,
		Payload: map[string]any{
			"comment": map[string]any{
				"issue_id":    util.UUIDToString(issueID),
				"author_type": "agent",
				"author_id":   util.UUIDToString(tutuID),
				"content":     "changed status",
				"type":        "status_change",
			},
		},
	})

	// Agent comment (as a struct like handler.CommentResponse) with long body must push + truncate + append link.
	type commentStruct struct {
		IssueID    string `json:"issue_id"`
		AuthorType string `json:"author_type"`
		AuthorID   string `json:"author_id"`
		Content    string `json:"content"`
		Type       string `json:"type"`
	}
	bus.Publish(events.Event{
		Type: protocol.EventCommentCreated,
		Payload: map[string]any{
			"comment": commentStruct{
				IssueID:    util.UUIDToString(issueID),
				AuthorType: "agent",
				AuthorID:   util.UUIDToString(andaID),
				Content:    strings.Repeat("测", maxOutboundBodyRunes+50),
				Type:       "comment",
			},
		},
	})

	select {
	case <-recordedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for outbound push")
	}
	outbound.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("received %d pushes, want 1", len(received))
	}
	got := received[0]
	if got.AgentVID != cfg.AppID || got.DocID != "doc-1" {
		t.Fatalf("unexpected target: %+v", got)
	}
	if !strings.HasPrefix(got.Content, "**[安达]**\n") {
		t.Fatalf("expected non-default agent prefix: %q", got.Content[:min(40, len(got.Content))])
	}
	if !strings.Contains(got.Content, "…\n\n— LVIY-543 https://multica.local/lviylab/issues/66666666-6666-4666-8666-666666666543") {
		t.Fatalf("expected truncated body and issue link, got tail: %q", got.Content[len(got.Content)-120:])
	}
	if recordedID != "out-msg-1" {
		t.Fatalf("recordedID = %q, want out-msg-1", recordedID)
	}
}

func TestOutboundSilentWhenReplyBackDisabled(t *testing.T) {
	box := newConfigTestBox(t)
	pushed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushed = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := validInstallConfig()
	cfg.ServerURL = server.URL
	cfg.ReplyBack = false
	rawCfg, err := EncodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}

	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	instID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	tutuID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	issueID := util.MustParseUUID("66666666-6666-4666-8666-666666666543")

	store := &fakeOutboundStore{
		bindings: []db.WetalkDiscussionIssueBinding{
			{InstallationID: instID, DiscussionID: "doc-1", IssueID: issueID},
		},
		installation: db.ChannelInstallation{
			ID:          instID,
			WorkspaceID: wsID,
			AgentID:     tutuID,
			ChannelType: string(TypeWeTalk),
			Status:      "active",
			Config:      rawCfg,
		},
		issue:     db.Issue{ID: issueID, WorkspaceID: wsID, Number: 543},
		workspace: db.Workspace{ID: wsID, Slug: "lviylab", IssuePrefix: "LVIY"},
		agents:    map[string]db.Agent{},
	}

	outbound := NewOutbound(store, box, "", server.Client(), nil, nil)
	bus := events.New()
	outbound.Register(bus)
	bus.Publish(events.Event{
		Type: protocol.EventCommentCreated,
		Payload: map[string]any{
			"comment": map[string]any{
				"issue_id":    util.UUIDToString(issueID),
				"author_type": "agent",
				"author_id":   util.UUIDToString(tutuID),
				"content":     "done",
				"type":        "comment",
			},
		},
	})
	outbound.Close()

	if pushed {
		t.Fatal("outbound pushed despite reply_back=false")
	}
}
