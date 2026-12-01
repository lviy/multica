package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// resolveIssueDelegator names the agent that handed this issue to the agent
// running task — the one that assigned it, or created it already assigned —
// so the assignee knows whom it can ask when it gets stuck on something the
// delegator knows (environment, credentials, the intent behind the task).
//
// Only the issue's own agent assignee has a delegator: a mention or squad
// leader run already sees who pulled it in through its trigger. A human
// handoff, a self-assignment, an archived delegator, or one the run's
// originator may not invoke all return false, because pointing the run at an
// agent its @mention cannot reach would only produce a blocked comment.
func (h *Handler) resolveIssueDelegator(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) (db.Agent, bool) {
	if !issue.AssigneeType.Valid || issue.AssigneeType.String != "agent" ||
		!issue.AssigneeID.Valid || issue.AssigneeID != task.AgentID || task.IsLeaderTask {
		return db.Agent{}, false
	}

	delegatorType, delegatorID := issue.CreatorType, issue.CreatorID
	last, err := h.Queries.GetLastAssignmentTo(ctx, db.GetLastAssignmentToParams{
		IssueID:    issue.ID,
		AssigneeID: uuidToString(issue.AssigneeID),
	})
	switch {
	case err == nil:
		delegatorType, delegatorID = last.ActorType.String, last.ActorID
	case !errors.Is(err, pgx.ErrNoRows):
		slog.Debug("claim: could not resolve issue delegator",
			"task_id", uuidToString(task.ID), "issue_id", uuidToString(issue.ID), "error", err)
		return db.Agent{}, false
	}
	if delegatorType != "agent" || !delegatorID.Valid || delegatorID == task.AgentID {
		return db.Agent{}, false
	}

	delegator, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{
		ID:          delegatorID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil || delegator.ArchivedAt.Valid || !delegator.RuntimeID.Valid {
		return db.Agent{}, false
	}
	if !h.canInvokeAgent(ctx, delegator, "agent", uuidToString(task.AgentID), uuidToString(task.OriginatorUserID), uuidToString(issue.WorkspaceID)) {
		return db.Agent{}, false
	}
	return delegator, true
}
