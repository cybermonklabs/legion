-- 20261218001200_coverage_refresh_owner_run.up.sql — the search coverage bookkeeping runs as its
-- owner, so a request repairs a coverage row its own policy hides.
--
-- public.search_coverage_issue_refresh(key) keeps one search_coverage_issues row per issue
-- (20261124011834). It runs inside the writer's own transaction: search_coverage_issues_refresh,
-- search_coverage_artifacts_refresh, search_coverage_artifact_versions_refresh and
-- search_coverage_truncated call it from triggers on issues, artifacts and artifact_versions, so
-- an issue create, a title edit and a primary document's edit each run it as the writer. From
-- slice 1c that writer is dispatch_app, and from flip slice 2 this table's viewer policy admits
-- the rows of the viewer's projects alone.
--
-- A row keyed by another project is then invisible to such a writer, and the function cannot get
-- past its first loop: the `select … for update` finds no row, the insert meets the hidden row
-- and does nothing, and the loop reads again under a new snapshot, forever, until the statement
-- timeout. A row on another project's key is not hypothetical: an issue's move re-keys this table
-- `for update skip locked` (20261217063010), and a row the move skipped keeps the old project
-- until a later refresh writes it. The repair is the refresh's own update, which the key trigger
-- re-derives the key on (20261217063004) — the update the spinning loop never reaches.
--
-- So the bookkeeping runs as its owner, the login that migrates the database, which is the login
-- the server runs as: the loop's function and the four trigger functions that call it take
-- security definer with search_path pinned to pg_catalog, public, pg_temp, as this slice's key functions do
-- (20261217062945). EXECUTE is revoked from PUBLIC, which the read login is part of, and granted
-- to dispatch_app (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin); a trigger's function is not
-- checked for EXECUTE when it fires, so every writer's statement still runs it. None of the five
-- answers a caller anything of a row: the refresh returns void and each trigger function returns
-- null, so no caller reads through them what its policy hides.
-- store.TestACoverageRefreshRepairsARowTheWritersPolicyHides holds both halves, its control the
-- same five functions as security invoker.
--
-- The other coverage trigger functions keep running as the writer: search_coverage_issue_classes,
-- search_coverage_count_rows and search_coverage_count_embeddings write search_coverage_counts and
-- search_coverage_deltas, which carry no project and whose rows no policy hides
-- (store.RowSecurityClasses, class X), and the one that fires on this table's own writes fires
-- inside the refresh, as its owner, with it.
--
-- This alters five pg_proc rows. ALTER FUNCTION takes no table lock, changes no body and reads,
-- rewrites and refuses no row. The release before this one runs as the functions' owner, so
-- running them as that owner changes nothing it does; rollback is an image rollback, and the
-- functions stay as this leaves them.
alter function public.search_coverage_issue_refresh(text) security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_coverage_issue_refresh(text) from public;
grant execute on function public.search_coverage_issue_refresh(text) to dispatch_app;

alter function public.search_coverage_issues_refresh() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_coverage_issues_refresh() from public;
grant execute on function public.search_coverage_issues_refresh() to dispatch_app;

alter function public.search_coverage_artifacts_refresh() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_coverage_artifacts_refresh() from public;
grant execute on function public.search_coverage_artifacts_refresh() to dispatch_app;

alter function public.search_coverage_artifact_versions_refresh() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_coverage_artifact_versions_refresh() from public;
grant execute on function public.search_coverage_artifact_versions_refresh() to dispatch_app;

alter function public.search_coverage_truncated() security definer set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.search_coverage_truncated() from public;
grant execute on function public.search_coverage_truncated() to dispatch_app;
