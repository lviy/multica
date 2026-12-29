CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_peer_workspace_mounts_user_local_slug
    ON peer_workspace_mounts (user_id, local_slug);
