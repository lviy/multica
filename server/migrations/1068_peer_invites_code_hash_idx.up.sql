CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_peer_invites_code_hash
    ON peer_invites (code_hash);
