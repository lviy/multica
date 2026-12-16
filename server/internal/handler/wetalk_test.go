package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/integrations/wetalk"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func TestWeTalkHandlersWhenUnconfigured(t *testing.T) {
	h := &Handler{}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/installations", nil)
	h.ListWeTalkInstallations(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListWeTalkInstallations status = %d, want 200", rec.Code)
	}
	var listResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp["configured"] != false || listResp["install_supported"] != false {
		t.Fatalf("unexpected unconfigured response: %+v", listResp)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/install", strings.NewReader(`{}`))
	h.RegisterWeTalkBot(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("RegisterWeTalkBot status = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/workspaces/11111111-1111-4111-8111-111111111111/wetalk/installations/22222222-2222-4222-8222-222222222222", nil)
	h.RevokeWeTalkInstallation(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("RevokeWeTalkInstallation status = %d, want 403", rec.Code)
	}
}

func TestWeTalkInstallationResponseOmitsSecrets(t *testing.T) {
	box, err := secretbox.New(bytes.Repeat([]byte{0x42}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal([]byte("oden_ak_super_secret"))
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, err := json.Marshal(map[string]any{
		"app_id":              "a_knot_b8b40eb670",
		"server_url":          "https://testweb.weread.qq.com/oden",
		"bot_name":            "丑橘",
		"project_ids":         []string{"proj-1"},
		"allowed_sender_vids": []string{"2199025088954"},
		"reply_back":          true,
		"api_key_encrypted":   base64.StdEncoding.EncodeToString(sealed),
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := wetalkInstallationToResponse(db.ChannelInstallation{
		ID:              util.MustParseUUID("22222222-2222-4222-8222-222222222222"),
		WorkspaceID:     util.MustParseUUID("11111111-1111-4111-8111-111111111111"),
		AgentID:         util.MustParseUUID("33333333-3333-4333-8333-333333333333"),
		InstallerUserID: util.MustParseUUID("55555555-5555-4555-8555-555555555555"),
		Status:          "active",
		Config:          rawCfg,
	})
	wire, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "oden_ak_super_secret") || strings.Contains(string(wire), "api_key") {
		t.Fatalf("response leaked secret material: %s", wire)
	}
	if resp.AppID != "a_knot_b8b40eb670" || resp.BotName != "丑橘" || !resp.ReplyBack {
		t.Fatalf("unexpected response fields: %+v", resp)
	}
}

// TestWeTalkHiddenIssueIsolatedAcrossSurfaces verifies in real Postgres that
// origin_type='wetalk_chat' issues and their comments stay invisible across
// board/table rows/groups/facets, legacy listings, local search index
// manifest/snapshot/changes, member inbox items, auto-subscribers, and sidebar
// unread notifications, while direct GetIssue lookup remains accessible.
func TestWeTalkHiddenIssueIsolatedAcrossSurfaces(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	wsID := searchIndexWorkspace(t, "WTH")
	wsUUID := util.MustParseUUID(wsID)
	userUUID := util.MustParseUUID(testUserID)

	visibleIssueID := dbfx.Issue(t, "Visible regular issue", testutil.Cols{
		"workspace_id": wsID,
		"status":       "todo",
	})
	hiddenIssueID := dbfx.Issue(t, "Hidden WeTalk backing issue", testutil.Cols{
		"workspace_id": wsID,
		"status":       "todo",
		"origin_type":  wetalk.OriginWeTalkChat,
	})
	visibleCommentID := dbfx.Comment(t, visibleIssueID, "Visible comment", testutil.Cols{"workspace_id": wsID})
	hiddenCommentID := dbfx.Comment(t, hiddenIssueID, "Hidden WeTalk comment", testutil.Cols{"workspace_id": wsID})

	// 1. Table rows / groups / facets (Web & Desktop board, list, table, saved views).
	tableSpec := issueTableQuerySpec{
		Scope: issueTableScope{Kind: "workspace"},
		Sort:  issueTableSortRequest{Field: "position", Direction: "asc"},
	}
	todoGroupKey := "status:todo"
	var rowsResp issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows,
		searchIndexRequest(http.MethodPost, "/api/issues/table/rows", wsID, issueTableRowsRequest{
			Query:    tableSpec,
			Group:    issueTableGroupSpec{Kind: "status"},
			GroupKey: &todoGroupKey,
			Page:     issueTablePageRequest{Limit: 50},
		}),
	).Want(http.StatusOK).JSON(&rowsResp)
	if len(rowsResp.Rows) != 1 || rowsResp.Rows[0].Issue.ID != visibleIssueID {
		t.Fatalf("table rows leaked hidden wetalk issue: got %d (%+v), want only %s", len(rowsResp.Rows), rowsResp.Rows, visibleIssueID)
	}

	var groupsResp issueTableGroupsResponse
	testutil.Call(t, testHandler.ListIssueTableGroups,
		searchIndexRequest(http.MethodPost, "/api/issues/table/groups", wsID, issueTableGroupsRequest{
			Query: tableSpec,
			Group: issueTableGroupSpec{Kind: "status"},
			Page:  issueTablePageRequest{Limit: 50},
		}),
	).Want(http.StatusOK).JSON(&groupsResp)
	var groupedTotal int64
	for _, g := range groupsResp.Groups {
		groupedTotal += g.Count
	}
	if groupedTotal != 1 {
		t.Fatalf("table groups count = %d, want 1 (hidden wetalk issue must be excluded)", groupedTotal)
	}

	var facetsResp issueTableFacetsResponse
	testutil.Call(t, testHandler.ListIssueTableFacets,
		searchIndexRequest(http.MethodPost, "/api/issues/table/facets", wsID, issueTableFacetsRequest{
			Query:  tableSpec,
			Facets: []issueTableFacetSpec{{Kind: "status"}},
		}),
	).Want(http.StatusOK).JSON(&facetsResp)
	if facetsResp.Total != 1 {
		t.Fatalf("table facets total = %d, want 1", facetsResp.Total)
	}

	// 2. Local search index manifest, snapshot, and incremental changes.
	manifest := searchIndexManifest(t, wsID)
	if manifest.IssueCount != 1 || manifest.CommentCount != 1 {
		t.Fatalf("search index manifest = (issues=%d, comments=%d), want (1, 1)", manifest.IssueCount, manifest.CommentCount)
	}
	snap := testutil.Decode[SearchIndexSnapshotResponse](t, testHandler.GetSearchIndexSnapshot,
		searchIndexRequest(http.MethodGet, "/api/search-index/snapshot?after_number=0&limit=50", wsID, nil),
		http.StatusOK)
	assertIDs(t, "snapshot issues", issueIDs(snap.Issues), []string{visibleIssueID})
	assertIDs(t, "snapshot comments", commentIDs(snap.Comments), []string{visibleCommentID})

	// Capture cursor, then write a new comment on the hidden WeTalk issue and
	// confirm incremental catch-up does not deliver it to the client.
	cursor := manifest.Cursor
	laterHiddenCommentID := dbfx.Comment(t, hiddenIssueID, "Later hidden WeTalk comment", testutil.Cols{"workspace_id": wsID})
	changes := searchIndexChanges(t, wsID, cursor, 50)
	for _, is := range changes.Issues {
		if is.ID == hiddenIssueID {
			t.Fatalf("search index changes leaked hidden wetalk issue %s", hiddenIssueID)
		}
	}
	for _, c := range changes.Comments {
		if c.ID == hiddenCommentID || c.ID == laterHiddenCommentID {
			t.Fatalf("search index changes leaked hidden wetalk comment %s", c.ID)
		}
	}

	// 3. Member auto-subscription, inbox delivery, and sidebar unread suppression.
	hiddenUUID := util.MustParseUUID(hiddenIssueID)
	rows, err := testHandler.Queries.AddIssueSubscriber(ctx, db.AddIssueSubscriberParams{
		IssueID:  hiddenUUID,
		UserType: "member",
		UserID:   userUUID,
		Reason:   "commenter",
	})
	if err != nil {
		t.Fatalf("AddIssueSubscriber: %v", err)
	}
	if rows != 0 {
		t.Fatalf("AddIssueSubscriber inserted %d rows for member on wetalk_chat issue, want 0", rows)
	}

	if _, err := testHandler.Queries.CreateInboxItem(ctx, db.CreateInboxItemParams{
		WorkspaceID:   wsUUID,
		RecipientType: "member",
		RecipientID:   userUUID,
		Type:          "new_comment",
		Severity:      "normal",
		IssueID:       hiddenUUID,
		Title:         "should be suppressed",
		Details:       []byte("{}"),
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("CreateInboxItem for wetalk_chat issue err = %v, want pgx.ErrNoRows (suppressed)", err)
	}

	// Even if a human explicitly subscribed later, MarkIssueUnreadForSubscribers
	// and ListIssueUnread must never surface wetalk_chat issues.
	if err := testHandler.Queries.SubscribeToIssueExplicitly(ctx, db.SubscribeToIssueExplicitlyParams{
		IssueID:  hiddenUUID,
		UserType: "member",
		UserID:   userUUID,
		Reason:   "manual",
	}); err != nil {
		t.Fatalf("SubscribeToIssueExplicitly: %v", err)
	}
	unreadRows, err := testHandler.Queries.MarkIssueUnreadForSubscribers(ctx, db.MarkIssueUnreadForSubscribersParams{
		Outcome: "completed",
		IssueID: hiddenUUID,
	})
	if err != nil {
		t.Fatalf("MarkIssueUnreadForSubscribers: %v", err)
	}
	if len(unreadRows) != 0 {
		t.Fatalf("MarkIssueUnreadForSubscribers marked %d rows for wetalk_chat issue, want 0", len(unreadRows))
	}
	// Seed an unread row directly to confirm ListIssueUnread also filters it.
	if _, err := testPool.Exec(ctx, `INSERT INTO issue_unread (workspace_id, user_id, issue_id, outcome) VALUES ($1, $2, $3, 'completed')`,
		wsUUID, userUUID, hiddenUUID); err != nil {
		t.Fatalf("seed issue_unread: %v", err)
	}
	listedUnread, err := testHandler.Queries.ListIssueUnread(ctx, db.ListIssueUnreadParams{
		WorkspaceID: wsUUID,
		UserID:      userUUID,
		PageLimit:   50,
	})
	if err != nil {
		t.Fatalf("ListIssueUnread: %v", err)
	}
	for _, u := range listedUnread {
		if u.IssueID == hiddenUUID {
			t.Fatalf("ListIssueUnread leaked wetalk_chat issue %s", hiddenIssueID)
		}
	}

	// 4. Direct GetIssue lookup still works for troubleshooting.
	gotDirect, err := testHandler.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{
		ID:          hiddenUUID,
		WorkspaceID: wsUUID,
	})
	if err != nil || gotDirect.ID != hiddenUUID {
		t.Fatalf("GetIssueInWorkspace direct lookup failed: issue=%+v err=%v", gotDirect, err)
	}
}

// TestWeTalkDispatcherAccessControlAndWakeupAttribution verifies P0-3 and P0-2
// cleanup in real Postgres: private project isolation, removed/guest member
// rejection, beginWakeupWrite member actor attribution, and DeleteIssue cleanup
// of wetalk_discussion_issue_binding rows.
func TestWeTalkDispatcherAccessControlAndWakeupAttribution(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	wsID := searchIndexWorkspace(t, "WTA")
	wsUUID := util.MustParseUUID(wsID)
	installerUUID := util.MustParseUUID(testUserID)
	dbfx.Insert(t, "member", testutil.Cols{
		"workspace_id": wsID,
		"user_id":      testUserID,
		"role":         "owner",
	})
	guestUserID := dbfx.User(t, "wetalk-guest-"+wsID+"@test.local", "WeTalk Guest")
	guestUUID := util.MustParseUUID(guestUserID)
	dbfx.Insert(t, "member", testutil.Cols{
		"workspace_id": wsID,
		"user_id":      guestUserID,
		"role":         "guest",
	})

	// Create a private project that testUserID is NOT a project_member of.
	privateProjID := dbfx.Insert(t, "project", testutil.Cols{
		"workspace_id": wsID,
		"title":        "Secret Private Project",
		"visibility":   "private",
		"status":       "in_progress",
		"priority":     "none",
	})
	privateIssueID := dbfx.Issue(t, "Secret Private Issue", testutil.Cols{
		"workspace_id": wsID,
		"project_id":   privateProjID,
		"status":       "todo",
	})
	privateIssue, err := testHandler.Queries.GetIssue(ctx, util.MustParseUUID(privateIssueID))
	if err != nil {
		t.Fatalf("load private issue: %v", err)
	}

	publicIssueID := dbfx.Issue(t, "Public Issue", testutil.Cols{
		"workspace_id": wsID,
		"status":       "todo",
	})
	publicIssue, err := testHandler.Queries.GetIssue(ctx, util.MustParseUUID(publicIssueID))
	if err != nil {
		t.Fatalf("load public issue: %v", err)
	}

	disp := testHandler.NewWeTalkIssueDispatcher()

	// 1. Private project issue must be invisible via FindIssueByNumber (returns ErrNoRows)
	//    and refused via GetIssueInWorkspace / CreateIssueComment (returns ErrAccessDenied).
	if _, err := disp.FindIssueByNumber(ctx, wsUUID, installerUUID, privateIssue.Number); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("FindIssueByNumber on hidden private issue err = %v, want pgx.ErrNoRows", err)
	}
	if _, err := disp.GetIssueInWorkspace(ctx, privateIssue.ID, wsUUID, installerUUID); !errors.Is(err, wetalk.ErrAccessDenied) {
		t.Fatalf("GetIssueInWorkspace on hidden private issue err = %v, want ErrAccessDenied", err)
	}
	if _, err := disp.CreateIssueComment(ctx, wetalk.CreateIssueCommentParams{
		Issue:        privateIssue,
		AuthorUserID: installerUUID,
		Content:      "should not post to private issue",
	}); !errors.Is(err, wetalk.ErrAccessDenied) {
		t.Fatalf("CreateIssueComment on hidden private issue err = %v, want ErrAccessDenied", err)
	}

	// 2. Non-member and guest callers are rejected across all dispatcher operations.
	strangerID := dbid.NewV7()
	if _, err := disp.FindIssueByNumber(ctx, wsUUID, strangerID, publicIssue.Number); !errors.Is(err, wetalk.ErrAccessDenied) {
		t.Fatalf("non-member FindIssueByNumber err = %v, want ErrAccessDenied", err)
	}
	if _, err := disp.FindIssueByNumber(ctx, wsUUID, guestUUID, publicIssue.Number); !errors.Is(err, wetalk.ErrAccessDenied) {
		t.Fatalf("guest FindIssueByNumber err = %v, want ErrAccessDenied", err)
	}
	if _, err := disp.CreateHiddenWeTalkIssue(ctx, wetalk.CreateHiddenIssueParams{
		WorkspaceID:     wsUUID,
		InstallationID:  dbid.NewV7(),
		AssigneeAgentID: dbid.NewV7(),
		CreatorUserID:   guestUUID,
		Title:           "unauthorized guest",
	}); !errors.Is(err, wetalk.ErrAccessDenied) {
		t.Fatalf("guest CreateHiddenWeTalkIssue err = %v, want ErrAccessDenied", err)
	}

	// 3. CreateIssueComment sets multica.actor_type='member' and multica.actor_id
	//    via beginWakeupWrite so a comment.created wakeup filtered on member
	//    actor_type/actor_id captures the receipt instead of recording 'system'.
	wakeupID := dbid.NewV7()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO issue_wakeup (
			id, workspace_id, issue_id, created_by, instruction,
			kind, mode, event_types, filter_actor_type, filter_actor_id,
			enabled, expires_at
		) VALUES ($1, $2, $3, $4, 'wake on member comment', 'event', 'once', ARRAY['comment.created'], 'member', $4, true, now() + interval '1 hour')
	`, wakeupID, wsUUID, publicIssue.ID, installerUUID); err != nil {
		t.Fatalf("seed issue_wakeup: %v", err)
	}
	comment, err := disp.CreateIssueComment(ctx, wetalk.CreateIssueCommentParams{
		Issue:        publicIssue,
		AuthorUserID: installerUUID,
		Content:      "WeTalk member prompt",
	})
	if err != nil {
		t.Fatalf("CreateIssueComment: %v", err)
	}
	var actorType, actorIDStr string
	if err := testPool.QueryRow(ctx, `
		SELECT payload->>'actor_type', payload->>'actor_id'
		FROM issue_wakeup_receipt
		WHERE wakeup_id = $1 AND event_type = 'comment.created'
		ORDER BY created_at DESC LIMIT 1
	`, wakeupID).Scan(&actorType, &actorIDStr); err != nil {
		t.Fatalf("query issue_wakeup_receipt (comment=%s): %v", uuidToString(comment.ID), err)
	}
	if actorType != "member" || actorIDStr != testUserID {
		t.Fatalf("wakeup receipt actor = (%q, %q), want (member, %q)", actorType, actorIDStr, testUserID)
	}

	// 4. DeleteIssue cleans up wetalk_discussion_issue_binding without relying on FKs.
	instID := dbid.NewV7()
	if _, err := testHandler.Queries.UpsertWeTalkDiscussionIssueBinding(ctx, db.UpsertWeTalkDiscussionIssueBindingParams{
		InstallationID: instID,
		DiscussionID:   "doc-cleanup-test",
		IssueID:        publicIssue.ID,
	}); err != nil {
		t.Fatalf("UpsertWeTalkDiscussionIssueBinding: %v", err)
	}
	if err := testHandler.Queries.DeleteIssue(ctx, db.DeleteIssueParams{
		ID:          publicIssue.ID,
		WorkspaceID: wsUUID,
	}); err != nil {
		t.Fatalf("DeleteIssue: %v", err)
	}
	if _, err := testHandler.Queries.GetWeTalkDiscussionIssueBinding(ctx, db.GetWeTalkDiscussionIssueBindingParams{
		InstallationID: instID,
		DiscussionID:   "doc-cleanup-test",
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("binding survived DeleteIssue: err=%v, want pgx.ErrNoRows", err)
	}
}
