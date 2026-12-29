package inbox

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type fakeSubissueReader struct {
	issue    db.Issue
	issueErr error
	subs     []db.IssueSubscriber
}

func (f fakeSubissueReader) GetIssue(context.Context, pgtype.UUID) (db.Issue, error) {
	if f.issueErr != nil {
		return db.Issue{}, f.issueErr
	}
	return f.issue, nil
}

func (f fakeSubissueReader) ListIssueSubscribers(context.Context, pgtype.UUID) ([]db.IssueSubscriber, error) {
	return f.subs, nil
}

func TestSuppressSubissueNotification(t *testing.T) {
	recipient := util.MustParseUUID("2149bc48-e35b-4703-93a0-51070101c01b")
	otherUser := util.MustParseUUID("11111111-1111-4111-8111-111111111111")
	parentID := util.MustParseUUID("22222222-2222-4222-8222-222222222222")
	issueID := util.MustParseUUID("33333333-3333-4333-8333-333333333333")

	for _, tc := range []struct {
		name      string
		env       string
		notifType string
		isRoot    bool
		assigned  bool
		subReason string // empty means no active subscriber row (parent-only or unsubscribed)
		wantQuiet bool
	}{
		{name: "delegated subissue comment stays quiet", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", subReason: "delegated", wantQuiet: true},
		{name: "delegated subissue status stays quiet", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "status_changed", subReason: "delegated", wantQuiet: true},
		{name: "delegated subissue failure stays quiet", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "task_failed", subReason: "delegated", wantQuiet: true},
		{name: "parent-only or unsubscribed subissue stays quiet", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "status_changed", subReason: "", wantQuiet: true},
		{name: "commenter subissue reply delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", subReason: "commenter", wantQuiet: false},
		{name: "mentioned subscriber reply delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", subReason: "mentioned", wantQuiet: false},
		{name: "creator subissue delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", subReason: "creator", wantQuiet: false},
		{name: "manual subscriber delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", subReason: "manual", wantQuiet: false},
		{name: "root issue delivers even when delegated", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "new_comment", isRoot: true, subReason: "delegated", wantQuiet: false},
		{name: "current member assignee delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "status_changed", assigned: true, subReason: "delegated", wantQuiet: false},
		{name: "direct mention always delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "mentioned", subReason: "delegated", wantQuiet: false},
		{name: "direct assignment always delivers", env: "2149bc48-e35b-4703-93a0-51070101c01b", notifType: "issue_assigned", subReason: "delegated", wantQuiet: false},
		{name: "other users unaffected", env: util.UUIDToString(otherUser), notifType: "new_comment", subReason: "delegated", wantQuiet: false},
		{name: "empty env unaffected", env: "", notifType: "new_comment", subReason: "delegated", wantQuiet: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_QUIET_SUBISSUE_RECIPIENTS", tc.env)
			issue := db.Issue{ID: issueID}
			if !tc.isRoot {
				issue.ParentIssueID = parentID
			}
			if tc.assigned {
				issue.AssigneeType = util.StrToText("member")
				issue.AssigneeID = recipient
			}
			var subs []db.IssueSubscriber
			if tc.subReason != "" {
				subs = append(subs, db.IssueSubscriber{
					IssueID:  issueID,
					UserType: "member",
					UserID:   recipient,
					Reason:   tc.subReason,
				})
			}
			quiet, err := suppressSubissueNotification(context.Background(), fakeSubissueReader{issue: issue, subs: subs}, db.CreateInboxItemParams{
				RecipientType: "member",
				RecipientID:   recipient,
				IssueID:       issueID,
				Type:          tc.notifType,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if quiet != tc.wantQuiet {
				t.Fatalf("quiet = %v, want %v", quiet, tc.wantQuiet)
			}
		})
	}

	t.Run("deleted issue returns false without error", func(t *testing.T) {
		t.Setenv("MULTICA_QUIET_SUBISSUE_RECIPIENTS", util.UUIDToString(recipient))
		quiet, err := suppressSubissueNotification(context.Background(), fakeSubissueReader{issueErr: pgx.ErrNoRows}, db.CreateInboxItemParams{
			RecipientType: "member",
			RecipientID:   recipient,
			IssueID:       issueID,
			Type:          "new_comment",
		})
		if err != nil || quiet {
			t.Fatalf("got (%v, %v), want (false, nil)", quiet, err)
		}
	})
}
