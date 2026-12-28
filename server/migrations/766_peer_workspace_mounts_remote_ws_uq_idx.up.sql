CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_peer_workspace_mounts_user_remote_ws
    ON peer_workspace_mounts (user_id, remote_server_url, remote_workspace_id);
