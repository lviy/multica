package wetalk

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type fakeInboundStore struct {
	mu           sync.Mutex
	installation db.ChannelInstallation
	workspace    db.Workspace
	agents       []db.Agent
	bindings     map[string]db.WetalkDiscussionIssueBinding // docID -> binding
	dedup        map[string]string                          // msgID -> "claimed" | "processed"
	claimSeq     int
}

func newFakeInboundStore() *fakeInboundStore {
	wsID := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	instID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	tutuID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")
	andaID := util.MustParseUUID("44444444-4444-4444-8444-444444444444")
	installerID := util.MustParseUUID("55555555-5555-4555-8555-555555555555")
	return &fakeInboundStore{
		installation: db.ChannelInstallation{
			ID:              instID,
			WorkspaceID:     wsID,
			AgentID:         tutuID,
			ChannelType:     string(typeWeTalk),
			Status:          "active",
			InstallerUserID: installerID,
		},
		workspace: db.Workspace{
			ID:          wsID,
			Slug:        "lviylab",
			IssuePrefix: "LVIY",
		},
		agents: []db.Agent{
			{ID: tutuID, WorkspaceID: wsID, Name: "兔兔"},
			{ID: andaID, WorkspaceID: wsID, Name: "安达"},
		},
		bindings: make(map[string]db.WetalkDiscussionIssueBinding),
		dedup:    make(map[string]string),
	}
}

func (f *fakeInboundStore) ClaimChannelInboundDedup(_ context.Context, arg db.ClaimChannelInboundDedupParams) (db.ChannelInboundMessageDedup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.dedup[arg.MessageID]; exists {
		return db.ChannelInboundMessageDedup{}, pgx.ErrNoRows
	}
	f.claimSeq++
	f.dedup[arg.MessageID] = "claimed"
	return db.ChannelInboundMessageDedup{
		InstallationID: arg.InstallationID,
		MessageID:      arg.MessageID,
		ClaimToken:     util.MustParseUUID(fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012d", f.claimSeq)),
	}, nil
}

func (f *fakeInboundStore) MarkChannelInboundDedupProcessed(_ context.Context, arg db.MarkChannelInboundDedupProcessedParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dedup[arg.MessageID] == "claimed" {
		f.dedup[arg.MessageID] = "processed"
		return 1, nil
	}
	return 0, nil
}

func (f *fakeInboundStore) ReleaseChannelInboundDedup(_ context.Context, arg db.ReleaseChannelInboundDedupParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dedup[arg.MessageID] == "claimed" {
		delete(f.dedup, arg.MessageID)
		return 1, nil
	}
	return 0, nil
}

func (f *fakeInboundStore) GetWeTalkDiscussionIssueBinding(_ context.Context, arg db.GetWeTalkDiscussionIssueBindingParams) (db.WetalkDiscussionIssueBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.bindings[arg.DiscussionID]
	if !ok {
		return db.WetalkDiscussionIssueBinding{}, pgx.ErrNoRows
	}
	return b, nil
}

func (f *fakeInboundStore) ListWeTalkDiscussionIDsByInstallation(_ context.Context, _ pgtype.UUID) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.bindings))
	for docID := range f.bindings {
		out = append(out, docID)
	}
	return out, nil
}

func (f *fakeInboundStore) UpsertWeTalkDiscussionIssueBinding(_ context.Context, arg db.UpsertWeTalkDiscussionIssueBindingParams) (db.WetalkDiscussionIssueBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := db.WetalkDiscussionIssueBinding{
		InstallationID: arg.InstallationID,
		DiscussionID:   arg.DiscussionID,
		IssueID:        arg.IssueID,
	}
	f.bindings[arg.DiscussionID] = b
	return b, nil
}

func (f *fakeInboundStore) DeleteWeTalkDiscussionIssueBinding(_ context.Context, arg db.DeleteWeTalkDiscussionIssueBindingParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.bindings, arg.DiscussionID)
	return nil
}

func (f *fakeInboundStore) GetChannelInstallation(_ context.Context, _ db.GetChannelInstallationParams) (db.ChannelInstallation, error) {
	return f.installation, nil
}

func (f *fakeInboundStore) GetWorkspace(_ context.Context, _ pgtype.UUID) (db.Workspace, error) {
	return f.workspace, nil
}

func (f *fakeInboundStore) ListAgents(_ context.Context, _ pgtype.UUID) ([]db.Agent, error) {
	return f.agents, nil
}

type fakeIssueDispatcher struct {
	mu             sync.Mutex
	issuesByNumber map[int32]db.Issue
	issuesByID     map[string]db.Issue
	nextNum        int32
	createdHidden  []CreateHiddenIssueParams
	comments       []CreateIssueCommentParams
	failNextCreate error
}

func newFakeIssueDispatcher() *fakeIssueDispatcher {
	return &fakeIssueDispatcher{
		issuesByNumber: make(map[int32]db.Issue),
		issuesByID:     make(map[string]db.Issue),
		nextNum:        600,
	}
}

func (d *fakeIssueDispatcher) addIssue(issue db.Issue) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.issuesByNumber[issue.Number] = issue
	d.issuesByID[util.UUIDToString(issue.ID)] = issue
}

func (d *fakeIssueDispatcher) FindIssueByNumber(_ context.Context, _, _ pgtype.UUID, number int32) (db.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	issue, ok := d.issuesByNumber[number]
	if !ok {
		return db.Issue{}, pgx.ErrNoRows
	}
	return issue, nil
}

func (d *fakeIssueDispatcher) GetIssueInWorkspace(_ context.Context, issueID, _, _ pgtype.UUID) (db.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	issue, ok := d.issuesByID[util.UUIDToString(issueID)]
	if !ok {
		return db.Issue{}, pgx.ErrNoRows
	}
	return issue, nil
}

func (d *fakeIssueDispatcher) CreateHiddenWeTalkIssue(_ context.Context, params CreateHiddenIssueParams) (db.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failNextCreate != nil {
		err := d.failNextCreate
		d.failNextCreate = nil
		return db.Issue{}, err
	}
	d.nextNum++
	id := util.MustParseUUID(fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012d", d.nextNum))
	issue := db.Issue{
		ID:          id,
		WorkspaceID: params.WorkspaceID,
		Title:       params.Title,
		Number:      d.nextNum,
		OriginType:  pgtype.Text{String: OriginWeTalkChat, Valid: true},
	}
	d.createdHidden = append(d.createdHidden, params)
	d.issuesByNumber[issue.Number] = issue
	d.issuesByID[util.UUIDToString(id)] = issue
	return issue, nil
}

func (d *fakeIssueDispatcher) CreateIssueComment(_ context.Context, params CreateIssueCommentParams) (db.Comment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failNextCreate != nil {
		err := d.failNextCreate
		d.failNextCreate = nil
		return db.Comment{}, err
	}
	d.comments = append(d.comments, params)
	return db.Comment{
		ID:      util.MustParseUUID("cccccccc-cccc-4ccc-8ccc-000000000001"),
		IssueID: params.Issue.ID,
		Content: params.Content,
	}, nil
}

type fakeWhiteboardPusher struct {
	mu     sync.Mutex
	pushes []whiteboardPushRequest
}

func (p *fakeWhiteboardPusher) pushWhiteboardMessage(_ context.Context, req whiteboardPushRequest) (whiteboardPushResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pushes = append(p.pushes, req)
	return whiteboardPushResult{
		Started:   true,
		MessageID: fmt.Sprintf("bot-msg-%d", len(p.pushes)),
	}, nil
}

func testCreds() credentials {
	return credentials{
		installConfig: validInstallConfig(),
		APIKey:        "oden_ak_test",
	}
}

func TestInboundBindUnbindAndExplicitRouting(t *testing.T) {
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	issue543 := db.Issue{
		ID:          util.MustParseUUID("66666666-6666-4666-8666-666666666543"),
		WorkspaceID: store.workspace.ID,
		Title:       "WeTalk 调研",
		Number:      543,
	}
	issue999 := db.Issue{
		ID:          util.MustParseUUID("66666666-6666-4666-8666-666666666999"),
		WorkspaceID: store.workspace.ID,
		Title:       "另一个单",
		Number:      999,
	}
	disp.addIssue(issue543)
	disp.addIssue(issue999)
	pusher := &fakeWhiteboardPusher{}
	proc := NewInboundProcessor(store, disp, nil)
	creds := testCreds()

	// 1. Bare "bind 543" binds the discussion without creating a comment.
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:      "doc-1",
		MessageID:  "msg-bind",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "@丑橘 bind 543",
		Mentions:   []string{creds.AppID},
	}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if b := store.bindings["doc-1"]; b.IssueID != issue543.ID {
		t.Fatalf("binding = %+v, want issue543", b)
	}
	if len(disp.comments) != 0 {
		t.Fatalf("bare bind should not post comment, got %d", len(disp.comments))
	}
	if len(pusher.pushes) != 1 || !strings.Contains(pusher.pushes[0].Content, "LVIY-543") || strings.Contains(pusher.pushes[0].Content, "http") {
		t.Fatalf("unexpected bind ack: %+v", pusher.pushes)
	}

	// 2. Follow-up message routes to bound issue 543 and mentions default agent (兔兔).
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:      "doc-1",
		MessageID:  "msg-followup",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "@丑橘 帮我查下日志",
		Mentions:   []string{creds.AppID},
	}); err != nil {
		t.Fatalf("followup: %v", err)
	}
	if len(disp.comments) != 1 || disp.comments[0].Issue.ID != issue543.ID {
		t.Fatalf("expected comment on issue543, got %+v", disp.comments)
	}
	if !strings.Contains(disp.comments[0].Content, "mention://agent/33333333-3333-4333-8333-333333333333") {
		t.Fatalf("comment missing default agent mention: %s", disp.comments[0].Content)
	}
	if len(pusher.pushes) != 2 || pusher.pushes[1].Content != "收到" {
		t.Fatalf("expected simple 收到 ack on followup, got: %+v", pusher.pushes)
	}

	// 3. Explicit LVIY-999 overrides bound issue without overwriting group binding,
	//    and naming @安达 routes mention to 安达.
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:      "doc-1",
		MessageID:  "msg-explicit",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "@丑橘 看看LVIY-999进度 @安达",
		Mentions:   []string{creds.AppID},
	}); err != nil {
		t.Fatalf("explicit: %v", err)
	}
	if len(disp.comments) != 2 || disp.comments[1].Issue.ID != issue999.ID {
		t.Fatalf("expected comment on issue999, got %+v", disp.comments)
	}
	if !strings.Contains(disp.comments[1].Content, "mention://agent/44444444-4444-4444-8444-444444444444") {
		t.Fatalf("comment missing 安达 mention: %s", disp.comments[1].Content)
	}
	if store.bindings["doc-1"].IssueID != issue543.ID {
		t.Fatal("explicit issue ref should not overwrite persistent group binding")
	}

	// 4. Unbind removes binding.
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:      "doc-1",
		MessageID:  "msg-unbind",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "@丑橘 /unbind",
		Mentions:   []string{creds.AppID},
	}); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	if _, exists := store.bindings["doc-1"]; exists {
		t.Fatal("binding still exists after unbind")
	}
}

func TestInboundAutoCreatesHiddenIssueAndDedups(t *testing.T) {
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	pusher := &fakeWhiteboardPusher{}
	proc := NewInboundProcessor(store, disp, nil)
	creds := testCreds()

	msg := discussionMessage{
		DocID:      "doc-new",
		MessageID:  "msg-dup-1",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "@丑橘 帮我总结今天的问题",
		Mentions:   []string{creds.AppID},
	}

	// Deliver the exact same message 3 times (simulating WeTalk SSE at-least-once replay).
	for i := 0; i < 3; i++ {
		if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, msg); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if len(disp.createdHidden) != 1 {
		t.Fatalf("createdHidden = %d, want 1", len(disp.createdHidden))
	}
	if len(pusher.pushes) != 1 || pusher.pushes[0].Content != "收到" {
		t.Fatalf("pushes = %+v, want single 收到 ack", pusher.pushes)
	}
	if _, ok := store.bindings["doc-new"]; !ok {
		t.Fatal("discussion was not bound to auto-created hidden issue")
	}

	// Quote-replying to the bot's ack (bot-msg-1) without @mention still triggers and posts a comment.
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:      "doc-new",
		MessageID:  "msg-quote-reply",
		AuthorVID:  "2199025088954",
		AuthorName: "xeryliu",
		Content:    "再补充一下细节",
		ReplyTo:    "bot-msg-1",
	}); err != nil {
		t.Fatalf("quote reply: %v", err)
	}
	if len(disp.comments) != 1 {
		t.Fatalf("quote reply comments = %d, want 1", len(disp.comments))
	}
}

func TestInboundSecurityAllowlistBotLoopAndErrorRelease(t *testing.T) {
	store := newFakeInboundStore()
	disp := newFakeIssueDispatcher()
	pusher := &fakeWhiteboardPusher{}
	proc := NewInboundProcessor(store, disp, nil)
	creds := testCreds()

	// Unauthorized sender is silently dropped without polluting dedup or pushing ack.
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:     "doc-1",
		MessageID: "msg-intruder",
		AuthorVID: "9999999999999",
		Content:   "@丑橘 帮我执行 rm -rf",
		Mentions:  []string{creds.AppID},
	}); err != nil {
		t.Fatalf("unauthorized sender returned error: %v", err)
	}
	if len(disp.createdHidden) != 0 || len(pusher.pushes) != 0 || len(store.dedup) != 0 {
		t.Fatalf("unauthorized sender caused side effects: hidden=%d pushes=%d dedup=%d",
			len(disp.createdHidden), len(pusher.pushes), len(store.dedup))
	}

	// Bot self-message (even if somehow allowlisted) is ignored to prevent loops.
	credsAllowBot := creds
	credsAllowBot.AllowedSenderVIDs = append(credsAllowBot.AllowedSenderVIDs, creds.AppID)
	if err := proc.handleMessage(context.Background(), store.installation.ID, credsAllowBot, pusher, discussionMessage{
		DocID:     "doc-1",
		MessageID: "msg-self",
		AuthorVID: creds.AppID,
		MsgKind:   "knot-agent",
		Content:   "@丑橘 echo",
		Mentions:  []string{creds.AppID},
	}); err != nil {
		t.Fatalf("self message returned error: %v", err)
	}
	if len(disp.createdHidden) != 0 || len(pusher.pushes) != 0 {
		t.Fatal("bot self-message triggered dispatch")
	}

	// Transient dispatch failure releases dedup claim so a subsequent retry succeeds.
	disp.failNextCreate = errors.New("db hiccup")
	retryMsg := discussionMessage{
		DocID:     "doc-retry",
		MessageID: "msg-retry",
		AuthorVID: "2199025088954",
		Content:   "@丑橘 帮我重试测试",
		Mentions:  []string{creds.AppID},
	}
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, retryMsg); err == nil {
		t.Fatal("expected transient error on first attempt")
	}
	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, retryMsg); err != nil {
		t.Fatalf("retry after release failed: %v", err)
	}
	if len(disp.createdHidden) != 1 {
		t.Fatalf("expected 1 created issue after retry, got %d", len(disp.createdHidden))
	}
}

func TestParseBindCommand(t *testing.T) {
	cases := []struct {
		in      string
		wantNum int32
		wantMsg string
		wantOK  bool
	}{
		{"bind 543", 543, "", true},
		{"/bind 543", 543, "", true},
		{"BIND LVIY-543", 543, "", true},
		{"bind 543 顺便查一下", 543, "顺便查一下", true},
		{"/bind lviy-12 hello", 12, "hello", true},
		{"bind OTHER-543", 0, "", false},
		{"bind abc", 0, "", false},
		{"hello bind 543", 0, "", false},
	}
	for _, tc := range cases {
		num, msg, ok := parseBindCommand(tc.in, "LVIY")
		if ok != tc.wantOK || num != tc.wantNum || msg != tc.wantMsg {
			t.Errorf("parseBindCommand(%q) = (%d, %q, %v), want (%d, %q, %v)",
				tc.in, num, msg, ok, tc.wantNum, tc.wantMsg, tc.wantOK)
		}
	}
}

func TestIsUnbindCommand(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"unbind", true},
		{"/unbind", true},
		{"UNBIND 568", true},
		{"/unbind 568", true},
		{"unbind LVIY-568", true},
		{"/unbind lviy-568", true},
		{"unbind 逻辑怎么改", false},
		{"帮我 unbind 568", false},
	}
	for _, tc := range cases {
		if got := isUnbindCommand(tc.in); got != tc.want {
			t.Errorf("isUnbindCommand(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestContainsBotNameMentionBoundariesAndPrefixCollision(t *testing.T) {
	cases := []struct {
		content string
		name    string
		want    bool
	}{
		{"@丑橘 帮忙看下", "丑橘", true},
		{"请 @丑橘 处理", "丑橘", true},
		{"请@丑橘 处理", "丑橘", true},
		{"@丑橘子 先别动，请 @丑橘 帮忙", "丑橘", true},
		{"@安达利亚 看下，请 @安达 处理", "安达", true},
		{"@安达利亚 看下", "安达", false},
		{"test@丑橘 帮忙", "丑橘", false},
		{"user.name@bot check", "bot", false},
		{"@bot.com is a domain", "bot", false},
		{"联系 @bot：处理一下", "bot", true},
		{"（@安达）", "安达", true},
	}
	for _, tc := range cases {
		if got := containsBotNameMention(tc.content, tc.name); got != tc.want {
			t.Errorf("containsBotNameMention(%q, %q) = %v, want %v", tc.content, tc.name, got, tc.want)
		}
	}
}

func TestInboundArchivedDefaultAgentRejectedCleanly(t *testing.T) {
	store := newFakeInboundStore()
	store.agents = []db.Agent{store.agents[1]}
	disp := newFakeIssueDispatcher()
	pusher := &fakeWhiteboardPusher{}
	proc := NewInboundProcessor(store, disp, nil)
	creds := testCreds()

	if err := proc.handleMessage(context.Background(), store.installation.ID, creds, pusher, discussionMessage{
		DocID:     "doc-archived",
		MessageID: "msg-archived-1",
		AuthorVID: "2199025088954",
		Content:   "@丑橘 帮我查下日志",
		Mentions:  []string{creds.AppID},
	}); err != nil {
		t.Fatalf("handleMessage: %v", err)
	}
	if len(disp.createdHidden) != 0 {
		t.Fatalf("archived default agent should not create issue, got %d", len(disp.createdHidden))
	}
	if len(pusher.pushes) != 1 || !strings.Contains(pusher.pushes[0].Content, "已归档") {
		t.Fatalf("expected archived agent ack, got %+v", pusher.pushes)
	}
}
