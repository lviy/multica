CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_wetalk_discussion_issue_binding_issue_id
    ON wetalk_discussion_issue_binding (issue_id);
