-- 20270102065012_versions_owe_no_excerpts.up.sql: a new version of a document owes nobody its passages.
--
-- No build that can still run keeps the passage of a link beside it.
set local lock_timeout = '500ms';

drop trigger artifact_versions_owe_excerpts on public.artifact_versions;
drop function public.artifact_versions_owe_excerpts();
