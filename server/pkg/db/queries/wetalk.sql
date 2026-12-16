-- name: UpsertWeTalkDiscussionIssueBinding :one
INSERT INTO wetalk_discussion_issue_binding (installation_id, discussion_id, issue_id, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (installation_id, discussion_id) DO UPDATE
    SET issue_id = EXCLUDED.issue_id,
        updated_at = now()
RETURNING *;

-- name: GetWeTalkDiscussionIssueBinding :one
SELECT * FROM wetalk_discussion_issue_binding
WHERE installation_id = $1
  AND discussion_id = $2;

-- name: ListWeTalkDiscussionIssueBindingsByIssue :many
SELECT * FROM wetalk_discussion_issue_binding
WHERE issue_id = $1
ORDER BY updated_at DESC;

-- name: ListWeTalkDiscussionIDsByInstallation :many
SELECT discussion_id FROM wetalk_discussion_issue_binding
WHERE installation_id = $1
ORDER BY updated_at DESC;

-- name: DeleteWeTalkDiscussionIssueBinding :exec
DELETE FROM wetalk_discussion_issue_binding
WHERE installation_id = $1
  AND discussion_id = $2;
