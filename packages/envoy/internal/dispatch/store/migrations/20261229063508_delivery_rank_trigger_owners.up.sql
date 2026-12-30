-- 20261229063508_delivery_rank_trigger_owners.up.sql - the triggers that count and stage changes of the delivery rank
-- run as their owner.
--
-- A write of one issue can move the order of a project that its writer does not see: the project of an issue that it
-- blocks. With the writer's rights the functions below pass over that project, and its order stays old without an
-- error. As their owner they stage and count the same rows for every writer. They answer nothing to it. No body
-- changes. Each has a fixed search_path and is closed to PUBLIC, so only its trigger calls it.
--
-- That alone does not let the tables of rank revisions be closed to requests: the insert of an event and the list of
-- projects read them on a request, and the save of an issue reads and writes them.
--
-- A role that has bound one of these functions to a table of its own would run code as the owner from here on. Two
-- files before this one exclude that. 20261229060000_trigger_functions_closed takes EXECUTE from PUBLIC, so only a role
-- that holds it by name can still make such a trigger. 20261229060001_check_scope_trigger_owners refuses to go on beside
-- such a role, beside an open transaction that can have made a trigger, and beside a trigger on another owner's table
-- that runs a function of public. The six revokes below say the first again, where the rights of the owner begin.
--
-- `create or replace function` drops `security definer` and the search_path and keeps the revoked right, so a later
-- migration that replaces one of these functions states those two again.
--
-- The file changes functions alone and locks no table. A server of the release before writes as the owner, so its
-- writes store the same rows as before.

-- When an issue's rank, priority, status or parent changes:
alter function public.delivery_rank_issue_revision() security definer;
alter function public.delivery_rank_issue_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_issue_revision() from public;
-- When an issue gets or loses a blocker:
alter function public.delivery_rank_link_revision() security definer;
alter function public.delivery_rank_link_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_link_revision() from public;
-- When a project's rank order changes:
alter function public.delivery_rank_setting_revision() security definer;
alter function public.delivery_rank_setting_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_setting_revision() from public;
-- When a project's visibility changes:
alter function public.delivery_rank_visibility_revision() security definer;
alter function public.delivery_rank_visibility_revision() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_visibility_revision() from public;
-- When a task, a run, a report, a pull request, a finalized merge or a default branch can deliver a blocker:
alter function public.delivery_rank_queue_inputs() security definer;
alter function public.delivery_rank_queue_inputs() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_queue_inputs() from public;
-- At the commit of a write that staged an order:
alter function public.delivery_rank_commit_inputs() security definer;
alter function public.delivery_rank_commit_inputs() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_commit_inputs() from public;

-- The functions above call these three as the owner, so they keep the rights of their caller. The server also calls the
-- last two itself, on the save of an issue, and the last one when it records a finalized pull request. That works while
-- every request runs as the owner. Before requests run as dispatch_app, those calls need the owner's rights, or
-- PostgreSQL refuses them. The last function names the projects of hidden issues.
alter function public.delivery_rank_advance_issue(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_issue(text) from public;
alter function public.delivery_rank_advance_project(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_project(text) from public;
alter function public.delivery_rank_order_projects(text[]) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_order_projects(text[]) from public;
