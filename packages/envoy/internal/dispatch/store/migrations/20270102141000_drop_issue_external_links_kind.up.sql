-- Drops the stored kind of an external link: the address says what it is (model.ExternalLinkAt).
--
-- The drop changes the catalog alone and rewrites no row. No value is lost, because no release from the rollback floor on
-- reads or writes the column, and each of them takes the kind of a stored link from its address.
--
-- No .down.sql: no release at or above the rollback floor names this column.
--
-- Locks: ACCESS EXCLUSIVE on issue_external_links alone. A try gives up after half a second, with nothing applied, and the
-- runner tries again.
set local lock_timeout = '500ms';

alter table public.issue_external_links
  -- legion-envoy-v109.0.0 stopped using issue_external_links.kind.
  -- squawk-ignore ban-drop-column
  drop column kind;
