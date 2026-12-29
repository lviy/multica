CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_peer_invites_workspace_id
    ON peer_invites (workspace_id, created_at DESC);
