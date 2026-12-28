-- 20261228201200_issues_search_spec_trigger_off.up.sql — a new version of an issue's primary document
-- no longer builds issues.search.
--
-- artifact_versions_issues_search built the words of the issue's whole document again inside each
-- write of a version, so the writer waited longer the longer its document was. Search, the near-copy
-- gate and the search_items worker make those words themselves, from the issue's key, its title and
-- the newest version (issue_search_vector over issue_embedding_spec). The issues_search trigger stays,
-- so issues.search holds the document as it was at the issue's last insert, new key or new title.
--
-- A release that reads issues.search for its searches must not serve on this schema: it finds no
-- version of a primary document written since. The down file is the way back to such a release.
--
-- The trigger and its function stay, turned off on purpose. drop trigger takes ACCESS EXCLUSIVE on
-- artifact_versions, and every later read of the table waits behind that request. The migration that
-- drops issues.search drops both.
--
-- disable trigger takes SHARE ROW EXCLUSIVE, which waits for the version writes in flight and holds
-- back every later one, and no read. lock_timeout is below deadlock_timeout, so this migration gives
-- up first, with 55P03 and nothing applied, and the runner applies it again.
set local lock_timeout = '500ms';

alter table artifact_versions disable trigger artifact_versions_issues_search;
