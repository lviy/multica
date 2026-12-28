CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_peer_workspace_mounts_user_remote_ws
    ON peer_workspace_mounts (user_id, remote_workspace_id);
