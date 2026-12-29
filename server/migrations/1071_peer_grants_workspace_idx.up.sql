CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_peer_grants_workspace_id
    ON peer_grants (workspace_id, created_at DESC);
