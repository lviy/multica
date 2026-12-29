-- P2P cross-instance workspace sharing (LVIY-827).
-- Data stays in each instance's own PostgreSQL; no cross-DB replication.
-- Relationships are validated and cleaned up in application code (no FKs per
-- repo rule; DeleteWorkspace sweeps peer_invites and peer_grants explicitly).
-- All secondary and unique indexes are built concurrently in 1068-1075.

CREATE TABLE IF NOT EXISTS peer_invites (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id  UUID NOT NULL,
    created_by    UUID NOT NULL,
    invitee_email TEXT NOT NULL,
    role          TEXT NOT NULL CHECK (role IN ('member', 'guest')),
    access_mode   TEXT NOT NULL CHECK (access_mode IN ('read_write', 'read_only')),
    code_hash     TEXT NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL,
    redeemed_at   TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS peer_grants (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id       UUID NOT NULL,
    invite_id          UUID,
    user_id            UUID NOT NULL,
    invitee_email      TEXT NOT NULL,
    peer_instance_name TEXT NOT NULL DEFAULT '',
    role               TEXT NOT NULL CHECK (role IN ('member', 'guest')),
    access_mode        TEXT NOT NULL CHECK (access_mode IN ('read_write', 'read_only')),
    token_hash         TEXT NOT NULL,
    token_prefix       TEXT NOT NULL,
    last_used_at       TIMESTAMPTZ,
    revoked_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS peer_workspace_mounts (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               UUID NOT NULL,
    remote_server_url     TEXT NOT NULL,
    remote_workspace_id   UUID NOT NULL,
    remote_workspace_slug TEXT NOT NULL,
    local_slug            TEXT NOT NULL,
    remote_workspace_name TEXT NOT NULL,
    remote_issue_prefix   TEXT NOT NULL,
    remote_description    TEXT,
    remote_avatar_url     TEXT,
    remote_user_id        UUID NOT NULL,
    remote_grant_id       UUID,
    role                  TEXT NOT NULL CHECK (role IN ('member', 'guest')),
    access_mode           TEXT NOT NULL CHECK (access_mode IN ('read_write', 'read_only')),
    encrypted_token       BYTEA NOT NULL,
    allow_agent_read      BOOLEAN NOT NULL DEFAULT false,
    status                TEXT NOT NULL DEFAULT 'connected' CHECK (status IN ('connected', 'revoked', 'unreachable')),
    last_error            TEXT,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
