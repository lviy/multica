-- Bidirectional binding between a WeTalk discussion (docId) on a given
-- channel_installation and a Multica issue. Inbound @bot messages resolve
-- (installation_id, discussion_id) -> issue_id; outbound comment replies
-- reverse-lookup issue_id -> bindings via idx_wetalk_discussion_issue_binding_issue_id.
CREATE TABLE wetalk_discussion_issue_binding (
    installation_id UUID NOT NULL REFERENCES channel_installation(id) ON DELETE CASCADE,
    discussion_id   TEXT NOT NULL,
    issue_id        UUID NOT NULL REFERENCES issue(id) ON DELETE CASCADE,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (installation_id, discussion_id)
);

CREATE INDEX idx_wetalk_discussion_issue_binding_issue_id
    ON wetalk_discussion_issue_binding (issue_id);
