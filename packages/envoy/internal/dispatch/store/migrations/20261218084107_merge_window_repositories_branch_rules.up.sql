-- 20261218084107_merge_window_repositories_branch_rules.up.sql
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
-- as they are, so it rolls beside this one (cmd/dispatch/README.md, "Database migrations").
alter table merge_window_repositories
    add column required_check_apps jsonb,
    add column merge_queue boolean;
