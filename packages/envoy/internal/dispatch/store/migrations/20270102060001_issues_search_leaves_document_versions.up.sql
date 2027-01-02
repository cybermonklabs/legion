-- 20270102060001_issues_search_leaves_document_versions.up.sql: a new document version no longer calls a function that does nothing.
--
-- The trigger filled issues.search from the spec, which no request reads. The file that drops that column locks issues, and a
-- migration that stops the reads of a busy table locks no other, so this one is apart.
--
-- No .down.sql: no release at or above the rollback floor needs the trigger.
set local lock_timeout = '1s';

drop trigger artifact_versions_issues_search on public.artifact_versions;
-- squawk-ignore ban-drop-function
drop function public.artifact_versions_issues_search();
