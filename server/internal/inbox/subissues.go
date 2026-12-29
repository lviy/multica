package inbox

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type subissueQuietReader interface {
	GetIssue(ctx context.Context, id pgtype.UUID) (db.Issue, error)
	ListIssueSubscribers(ctx context.Context, issueID pgtype.UUID) ([]db.IssueSubscriber, error)
}

// This opt-in applies to human inbox delivery only. Agent wakeups and the
// underlying issue events must still run, including parent-stage handoffs.
//
// Sub-issues stay quiet for opted-in recipients while they are only passively
// attached (no active subscription on the sub-issue, or reason == "delegated").
// Once the recipient actively participates — commenting, creating, being
// mentioned, being assigned, or manually subscribing — replies and updates on
// that sub-issue deliver normally until they explicitly unsubscribe.
func suppressSubissueNotification(ctx context.Context, queries subissueQuietReader, params db.CreateInboxItemParams) (bool, error) {
	if params.RecipientType != "member" || !params.IssueID.Valid {
		return false, nil
	}
	configured := false
	for _, id := range strings.Split(os.Getenv("MULTICA_QUIET_SUBISSUE_RECIPIENTS"), ",") {
		if strings.EqualFold(strings.TrimSpace(id), util.UUIDToString(params.RecipientID)) {
			configured = true
			break
		}
	}
	if !configured {
		return false, nil
	}
	// Explicit requests remain visible even without a subscription.
	switch params.Type {
	case "mentioned", "issue_assigned", "unassigned":
		return false, nil
	}
	issue, err := queries.GetIssue(ctx, params.IssueID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if !issue.ParentIssueID.Valid {
		return false, nil
	}
	if issue.AssigneeType.String == "member" && issue.AssigneeID == params.RecipientID {
		return false, nil
	}
	subs, err := queries.ListIssueSubscribers(ctx, params.IssueID)
	if err != nil {
		return false, err
	}
	for _, sub := range subs {
		if sub.UserType == "member" && sub.UserID == params.RecipientID && sub.Reason != "delegated" {
			return false, nil
		}
	}
	return true, nil
}
