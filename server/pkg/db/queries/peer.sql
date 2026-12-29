-- name: CreatePeerInvite :one
INSERT INTO peer_invites (
    workspace_id, created_by, invitee_email, role, access_mode, code_hash, expires_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: ListPeerInvitesByWorkspace :many
SELECT * FROM peer_invites
WHERE workspace_id = $1
ORDER BY created_at DESC;

-- name: GetPeerInviteByWorkspaceAndID :one
SELECT * FROM peer_invites
WHERE id = $1 AND workspace_id = $2;

-- name: RevokePeerInvite :one
UPDATE peer_invites
SET revoked_at = now()
WHERE id = $1
  AND workspace_id = $2
  AND redeemed_at IS NULL
  AND revoked_at IS NULL
RETURNING *;

-- name: RedeemPeerInviteByCodeHash :one
-- Atomically marks a one-time pairing code as redeemed so concurrent callers
-- cannot mint two grants from the same code.
UPDATE peer_invites
SET redeemed_at = now()
WHERE code_hash = $1
  AND redeemed_at IS NULL
  AND revoked_at IS NULL
  AND expires_at > now()
RETURNING *;

-- name: GetPeerInviteByCodeHash :one
SELECT * FROM peer_invites
WHERE code_hash = $1;

-- name: CreatePeerGrant :one
INSERT INTO peer_grants (
    workspace_id, invite_id, user_id, invitee_email, peer_instance_name,
    role, access_mode, token_hash, token_prefix
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: ListPeerGrantsByWorkspace :many
SELECT * FROM peer_grants
WHERE workspace_id = $1
ORDER BY created_at DESC;

-- name: GetActivePeerGrantByTokenHash :one
SELECT * FROM peer_grants
WHERE token_hash = $1
  AND revoked_at IS NULL;

-- name: IsPeerGrantActive :one
SELECT EXISTS (
    SELECT 1 FROM peer_grants
    WHERE id = $1
      AND revoked_at IS NULL
);

-- name: DeletePeerInvitesByWorkspace :exec
DELETE FROM peer_invites
WHERE workspace_id = $1;

-- name: DeletePeerGrantsByWorkspace :exec
DELETE FROM peer_grants
WHERE workspace_id = $1;

-- name: UpdatePeerGrantLastUsed :exec
UPDATE peer_grants
SET last_used_at = now()
WHERE id = $1;

-- name: RevokePeerGrant :one
UPDATE peer_grants
SET revoked_at = COALESCE(revoked_at, now())
WHERE id = $1 AND workspace_id = $2
RETURNING id;

-- name: RevokePeerGrantByTokenHash :one
UPDATE peer_grants
SET revoked_at = COALESCE(revoked_at, now())
WHERE token_hash = $1
RETURNING id;

-- name: RevokePeerGrantsByWorkspaceAndUser :many
UPDATE peer_grants
SET revoked_at = now()
WHERE workspace_id = $1
  AND user_id = $2
  AND revoked_at IS NULL
RETURNING id;

-- name: RevokePeerGrantsByUser :many
UPDATE peer_grants
SET revoked_at = now()
WHERE user_id = $1
  AND revoked_at IS NULL
RETURNING id;

-- name: RevokePendingPeerInvitesByWorkspace :exec
UPDATE peer_invites
SET revoked_at = now()
WHERE workspace_id = $1
  AND redeemed_at IS NULL
  AND revoked_at IS NULL;

-- name: UpsertPeerWorkspaceMount :one
INSERT INTO peer_workspace_mounts (
    user_id, remote_server_url, remote_workspace_id, remote_workspace_slug,
    local_slug, remote_workspace_name, remote_issue_prefix, remote_description,
    remote_avatar_url, remote_user_id, remote_grant_id, role, access_mode,
    encrypted_token, allow_agent_read, status, last_error
)
VALUES (
    $1, $2, $3, $4,
    $5, $6, $7, $8,
    $9, $10, $11, $12, $13,
    $14, $15, 'connected', NULL
)
ON CONFLICT (user_id, remote_server_url, remote_workspace_id) DO UPDATE SET
    remote_workspace_slug = EXCLUDED.remote_workspace_slug,
    local_slug            = EXCLUDED.local_slug,
    remote_workspace_name = EXCLUDED.remote_workspace_name,
    remote_issue_prefix   = EXCLUDED.remote_issue_prefix,
    remote_description    = EXCLUDED.remote_description,
    remote_avatar_url     = EXCLUDED.remote_avatar_url,
    remote_user_id        = EXCLUDED.remote_user_id,
    remote_grant_id       = EXCLUDED.remote_grant_id,
    role                  = EXCLUDED.role,
    access_mode           = EXCLUDED.access_mode,
    encrypted_token       = EXCLUDED.encrypted_token,
    allow_agent_read      = EXCLUDED.allow_agent_read,
    status                = 'connected',
    last_error            = NULL,
    updated_at            = now()
RETURNING *;

-- name: ListPeerWorkspaceMountsByUser :many
SELECT * FROM peer_workspace_mounts
WHERE user_id = $1
ORDER BY created_at ASC;

-- name: ListAgentReadablePeerMountsByUser :many
SELECT * FROM peer_workspace_mounts
WHERE user_id = $1
  AND allow_agent_read = true
  AND status <> 'revoked'
ORDER BY created_at ASC;

-- name: GetPeerWorkspaceMountByID :one
SELECT * FROM peer_workspace_mounts
WHERE id = $1 AND user_id = $2;

-- name: GetPeerWorkspaceMountByUserAndLocalSlug :one
SELECT * FROM peer_workspace_mounts
WHERE user_id = $1 AND local_slug = $2;

-- name: GetPeerWorkspaceMountByUserAndRemoteWorkspaceID :one
SELECT * FROM peer_workspace_mounts
WHERE user_id = $1 AND remote_workspace_id = $2
ORDER BY created_at ASC
LIMIT 1;

-- name: UpdatePeerWorkspaceMount :one
UPDATE peer_workspace_mounts
SET allow_agent_read = COALESCE(sqlc.narg('allow_agent_read'), allow_agent_read),
    local_slug       = COALESCE(sqlc.narg('local_slug'), local_slug),
    updated_at       = now()
WHERE id = $1 AND user_id = $2
RETURNING *;

-- name: UpdatePeerWorkspaceMountStatus :exec
UPDATE peer_workspace_mounts
SET status     = $3,
    last_error = $4,
    updated_at = now()
WHERE id = $1 AND user_id = $2;

-- name: DeletePeerWorkspaceMount :one
DELETE FROM peer_workspace_mounts
WHERE id = $1 AND user_id = $2
RETURNING *;

-- name: DeletePeerWorkspaceMountsByUser :exec
DELETE FROM peer_workspace_mounts
WHERE user_id = $1;
