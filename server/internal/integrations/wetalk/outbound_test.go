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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type fakeOutboundStore struct {
	bindings       []db.WetalkDiscussionIssueBinding
	installation   db.ChannelInstallation
	issue          db.Issue
	agents         map[string]db.Agent
	member         *db.Member
	hiddenProjects []pgtype.UUID
}

func (f *fakeOutboundStore) GetMemberByUserAndWorkspace(_ context.Context, _ db.GetMemberByUserAndWorkspaceParams) (db.Member, error) {
	if f.member == nil {
		return db.Member{}, pgx.ErrNoRows
	}
	return *f.member, nil
}

func (f *fakeOutboundStore) ListHiddenProjectIDsForUser(_ context.Context, _ db.ListHiddenProjectIDsForUserParams) ([]pgtype.UUID, error) {
	return f.hiddenProjects, nil
}

func (f *fakeOutboundStore) ListHiddenProjectIDsForGuest(_ context.Context, _ db.ListHiddenProjectIDsForGuestParams) ([]pgtype.UUID, error) {
	return f.hiddenProjects, nil
}

func (f *fakeOutboundStore) ListPrivateProjectIDs(_ context.Context, _ pgtype.UUID) ([]pgtype.UUID, error) {
	return f.hiddenProjects, nil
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

func (f *fakeOutboundStore) GetAgent(_ context.Context, id pgtype.UUID) (db.Agent, error) {
	return f.agents[util.UUIDToString(id)], nil
}

func TestOutboundPushesAgentReplyAndFiltersNonAgent(t *testing.T) {
	box := newConfigTestBox(t)
	var mu sync.Mutex
	var received []whiteboardPushRequest
	pushedCh := make(chan struct{}, 4)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req whiteboardPushRequest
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
	rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
	if err != nil {
		t.Fatal(err)
	}

	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	instID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	tutuID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	andaID := util.MustParseUUID("44444444-4444-4444-8444-444444444444")
	installerID := util.MustParseUUID("55555555-5555-4555-8555-555555555555")
	issueID := util.MustParseUUID("66666666-6666-4666-8666-666666666543")

	store := &fakeOutboundStore{
		bindings: []db.WetalkDiscussionIssueBinding{
			{InstallationID: instID, DiscussionID: "doc-1", IssueID: issueID},
		},
		installation: db.ChannelInstallation{
			ID:              instID,
			WorkspaceID:     wsID,
			AgentID:         tutuID,
			InstallerUserID: installerID,
			ChannelType:     string(typeWeTalk),
			Status:          "active",
			Config:          rawCfg,
		},
		issue:     db.Issue{ID: issueID, WorkspaceID: wsID, Number: 543},
		agents: map[string]db.Agent{
			util.UUIDToString(tutuID): {ID: tutuID, Name: "兔兔"},
			util.UUIDToString(andaID): {ID: andaID, Name: "安达"},
		},
		member: &db.Member{WorkspaceID: wsID, UserID: installerID, Role: "member"},
	}

	var recordedID string
	recordedCh := make(chan struct{}, 1)
	outbound := NewOutbound(store, box, server.Client(), func(_ pgtype.UUID, msgID string) {
		mu.Lock()
		recordedID = msgID
		mu.Unlock()
		select {
		case recordedCh <- struct{}{}:
		default:
		}
	}, nil)
	defer outbound.WaitWithTimeout(5 * time.Second)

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

	// Agent comment (as a struct like handler.CommentResponse) with long body must push in full without truncation.
	type commentStruct struct {
		IssueID    string `json:"issue_id"`
		AuthorType string `json:"author_type"`
		AuthorID   string `json:"author_id"`
		Content    string `json:"content"`
		Type       string `json:"type"`
	}
	longBody := strings.Repeat("测", 12000) + "结尾标记"
	bus.Publish(events.Event{
		Type: protocol.EventCommentCreated,
		Payload: map[string]any{
			"comment": commentStruct{
				IssueID:    util.UUIDToString(issueID),
				AuthorType: "agent",
				AuthorID:   util.UUIDToString(andaID),
				Content:    longBody,
				Type:       "comment",
			},
		},
	})

	select {
	case <-recordedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for outbound push")
	}
	if !outbound.WaitWithTimeout(5 * time.Second) {
		t.Fatal("outbound.WaitWithTimeout timed out")
	}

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
	if !strings.HasSuffix(got.Content, "结尾标记") || strings.Contains(got.Content, "http") || strings.Contains(got.Content, "LVIY-543") {
		t.Fatalf("expected full body without truncation or issue link/footer, got tail: %q", got.Content[len(got.Content)-120:])
	}
	if recordedID != "out-msg-1" {
		t.Fatalf("recordedID = %q, want out-msg-1", recordedID)
	}
}

func TestSplitOutboundChunks(t *testing.T) {
	short := "hello world"
	if got := splitOutboundChunks(short, 100); len(got) != 1 || got[0] != short {
		t.Fatalf("short split = %+v, want [%q]", got, short)
	}

	p1 := strings.Repeat("甲", 60)
	p2 := strings.Repeat("乙", 60)
	p3 := strings.Repeat("丙", 35)
	full := p1 + "\n\n" + p2 + "\n\n" + p3
	chunks := splitOutboundChunks(full, 100)
	if len(chunks) != 2 {
		t.Fatalf("len(chunks) = %d, want 2: %+v", len(chunks), chunks)
	}
	if chunks[0] != p1 || chunks[1] != p2+"\n\n"+p3 {
		t.Fatalf("unexpected paragraph split: chunk0=%d runes, chunk1=%d runes", len([]rune(chunks[0])), len([]rune(chunks[1])))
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
	rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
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
			ID:              instID,
			WorkspaceID:     wsID,
			AgentID:         tutuID,
			InstallerUserID: util.MustParseUUID("55555555-5555-4555-8555-555555555555"),
			ChannelType:     string(typeWeTalk),
			Status:          "active",
			Config:          rawCfg,
		},
		issue:  db.Issue{ID: issueID, WorkspaceID: wsID, Number: 543},
		agents: map[string]db.Agent{},
		member: &db.Member{WorkspaceID: wsID, UserID: util.MustParseUUID("55555555-5555-4555-8555-555555555555"), Role: "member"},
	}

	outbound := NewOutbound(store, box, server.Client(), nil, nil)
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
	if !outbound.WaitWithTimeout(5 * time.Second) {
		t.Fatal("outbound.WaitWithTimeout timed out")
	}

	if pushed {
		t.Fatal("outbound pushed despite reply_back=false")
	}
}

func TestOutboundSuppressesReplyWhenInstallerLacksAccess(t *testing.T) {
	box := newConfigTestBox(t)
	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	instID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	tutuID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	installerID := util.MustParseUUID("55555555-5555-4555-8555-555555555555")
	privateProjID := util.MustParseUUID("77777777-7777-4777-8777-777777777777")
	issueID := util.MustParseUUID("66666666-6666-4666-8666-666666666543")

	for _, tc := range []struct {
		name           string
		member         *db.Member
		hiddenProjects []pgtype.UUID
		issueProjectID pgtype.UUID
	}{
		{name: "removed member", member: nil},
		{name: "downgraded guest", member: &db.Member{WorkspaceID: wsID, UserID: installerID, Role: "guest"}},
		{name: "private project hidden from member", member: &db.Member{WorkspaceID: wsID, UserID: installerID, Role: "owner"}, hiddenProjects: []pgtype.UUID{privateProjID}, issueProjectID: privateProjID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pushed := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pushed = true
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			cfg := validInstallConfig()
			cfg.ServerURL = server.URL
			cfg.ReplyBack = true
			rawCfg, err := encodeConfig(cfg, "oden_ak_secret", box)
			if err != nil {
				t.Fatal(err)
			}

			store := &fakeOutboundStore{
				bindings: []db.WetalkDiscussionIssueBinding{
					{InstallationID: instID, DiscussionID: "doc-1", IssueID: issueID},
				},
				installation: db.ChannelInstallation{
					ID:              instID,
					WorkspaceID:     wsID,
					AgentID:         tutuID,
					InstallerUserID: installerID,
					ChannelType:     string(typeWeTalk),
					Status:          "active",
					Config:          rawCfg,
				},
				issue:          db.Issue{ID: issueID, WorkspaceID: wsID, ProjectID: tc.issueProjectID, Number: 543},
				agents:         map[string]db.Agent{},
				member:         tc.member,
				hiddenProjects: tc.hiddenProjects,
			}

			outbound := NewOutbound(store, box, server.Client(), nil, nil)
			bus := events.New()
			outbound.Register(bus)
			bus.Publish(events.Event{
				Type: protocol.EventCommentCreated,
				Payload: map[string]any{
					"comment": map[string]any{
						"issue_id":    util.UUIDToString(issueID),
						"author_type": "agent",
						"author_id":   util.UUIDToString(tutuID),
						"content":     "secret reply",
						"type":        "comment",
					},
				},
			})
			if !outbound.WaitWithTimeout(5 * time.Second) {
				t.Fatal("WaitWithTimeout timed out")
			}
			if pushed {
				t.Fatalf("outbound leaked reply for case %q", tc.name)
			}
		})
	}
}
