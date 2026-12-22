-- 20261218084107_merge_window_repositories_branch_rules.up.sql
-- replaces: 20261218084107_merge_window_repositories_branch_rules.up.sql sha256:36b854e807d2de78b28419f7b5fce60fba7f606b1f22f97ccb0ee9ed83da0e83
--
-- What the reconcile's last complete read of each merge window repository's default-branch rules
-- found beside the names they require:
--   required_check_apps  a JSON object: by required status check, the integration_id of each App
--                        a rule takes it from alone, ascending; a check no rule pins to an App has
--                        no key.
--   merge_queue          whether a merge_queue rule applies to the branch.
-- The merge bot's land mode posts no merge-bot check and merges nothing until they say the rules
-- require merge-bot from its App and hold no merge_queue rule.
--
-- Two nullable columns, added with no default and no check: no row is read or rewritten. Null is
-- a row no read of this release recorded, which the bot reads as rules it does not know. The
-- release before this one neither reads nor writes them, and its reconcile's upsert leaves them
-- as they are, so it rolls beside this one (internal/dispatch/store/README.md, "Rolling releases").
alter table merge_window_repositories
    add column required_check_apps jsonb,
    add column merge_queue boolean;
