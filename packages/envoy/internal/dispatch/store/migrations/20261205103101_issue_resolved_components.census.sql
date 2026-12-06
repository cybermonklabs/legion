-- 20261205103101 creates the deferred constraint triggers on issue_components that keep
-- issue_resolved, and their trigger function: it reads no existing row, refuses none and rewrites
-- none. Attachments written before the triggers existed are filled by the boot pass
-- (store.FillIssueResolved) whose progress row 20261205103102 creates.
select 0;
