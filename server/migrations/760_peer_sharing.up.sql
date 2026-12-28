-- P2P cross-instance workspace sharing (LVIY-827).
-- Data stays in each instance's own PostgreSQL; no cross-DB replication.
-- Host stores peer_invites (one-time pairing codes) and peer_grants (mpt_ tokens
-- strictly bound to one workspace and access_mode). Guest stores
-- peer_workspace_mounts with secretbox-encrypted remote tokens.

CREATE TABLE peer_invites (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id  UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    created_by    UUID NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    invitee_email TEXT NOT NULL,
    role          TEXT NOT NULL CHECK (role IN ('member', 'guest')),
    access_mode   TEXT NOT NULL CHECK (access_mode IN ('read_write', 'read_only')),
    code_hash     TEXT NOT NULL UNIQUE,
    expires_at    TIMESTAMPTZ NOT NULL,
    redeemed_at   TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_peer_invites_workspace_id ON peer_invites(workspace_id, created_at DESC);

CREATE TABLE peer_grants (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id       UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    invite_id          UUID REFERENCES peer_invites(id) ON DELETE SET NULL,
    user_id            UUID NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    invitee_email      TEXT NOT NULL,
    peer_instance_name TEXT NOT NULL DEFAULT '',
    role               TEXT NOT NULL CHECK (role IN ('member', 'guest')),
    access_mode        TEXT NOT NULL CHECK (access_mode IN ('read_write', 'read_only')),
    token_hash         TEXT NOT NULL UNIQUE,
    token_prefix       TEXT NOT NULL,
    last_used_at       TIMESTAMPTZ,
    revoked_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_peer_grants_workspace_id ON peer_grants(workspace_id, created_at DESC);

CREATE TABLE peer_workspace_mounts (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               UUID NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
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
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, local_slug),
    UNIQUE (user_id, remote_server_url, remote_workspace_id)
);

CREATE INDEX idx_peer_workspace_mounts_user_id ON peer_workspace_mounts(user_id, created_at ASC);
CREATE INDEX idx_peer_workspace_mounts_user_remote_ws ON peer_workspace_mounts(user_id, remote_workspace_id);
