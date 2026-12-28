CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_peer_workspace_mounts_user_id
    ON peer_workspace_mounts (user_id, created_at ASC);
