-- Extend issue.origin_type for hidden issues automatically created by the
-- WeTalk channel adapter. origin_id stores the channel_installation id.
--
-- Recreate the CHECK as NOT VALID so the ACCESS EXCLUSIVE lock is held briefly;
-- migration 1064 validates the constraint under SHARE UPDATE EXCLUSIVE.
ALTER TABLE issue DROP CONSTRAINT IF EXISTS issue_origin_type_check;
ALTER TABLE issue ADD CONSTRAINT issue_origin_type_check
    CHECK (origin_type IN ('autopilot', 'quick_create', 'lark_chat', 'slack_chat', 'agent_create', 'dingtalk_chat', 'wecom_chat', 'telegram_chat', 'weixin_chat', 'wetalk_chat'))
    NOT VALID;
