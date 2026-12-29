CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_peer_grants_token_hash
    ON peer_grants (token_hash);
