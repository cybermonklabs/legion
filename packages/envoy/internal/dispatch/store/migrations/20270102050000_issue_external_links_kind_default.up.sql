-- 20270102050000_issue_external_links_kind_default.up.sql: an address that is saved with no kind gets the kind url.
--
-- The address says what it is (model.ExternalLinkAt), so this release neither reads nor writes the column. The release
-- before reads it beside this one and after a rollback, and it cannot read an empty one: so the column stays NOT NULL.
--
-- Locks: ACCESS EXCLUSIVE on issue_external_links alone, for a change of the catalog that writes no stored row. A try gives
-- up after half a second, with nothing applied, and the runner tries again.
set local lock_timeout = '500ms';
alter table public.issue_external_links alter column kind set default 'url';
