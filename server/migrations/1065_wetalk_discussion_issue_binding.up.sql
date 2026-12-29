-- Bidirectional binding between a WeTalk discussion (docId) on a given
-- channel_installation and a Multica issue. Inbound @bot messages resolve
-- (installation_id, discussion_id) -> issue_id; outbound comment replies
-- reverse-lookup issue_id -> bindings via idx_wetalk_discussion_issue_binding_issue_id.
-- Relationships are validated and cleaned up in application code (no FKs).
CREATE TABLE IF NOT EXISTS wetalk_discussion_issue_binding (
    installation_id UUID NOT NULL,
    discussion_id   TEXT NOT NULL,
    issue_id        UUID NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (installation_id, discussion_id)
);
