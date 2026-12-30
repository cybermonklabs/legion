-- 20261229063508_delivery_rank_trigger_owners.up.sql - the triggers that count and stage changes of the delivery rank
-- run as their owner.
--
-- A write of one issue can move the order of a project that its writer does not see: the project of an issue that it
-- blocks. With the writer's rights the functions below pass over that project, and its order stays old without an
-- error. As their owner they stage and count the same rows for every writer. They answer nothing to it. No body
-- changes. Each has a fixed search_path and is closed to PUBLIC, so only its trigger calls it, and the tables that they
-- write can be closed to requests.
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

-- The functions above and the server's own statements call these three with the owner's rights, so they keep those of
-- their caller. The last one names the projects of hidden issues.
alter function public.delivery_rank_advance_issue(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_issue(text) from public;
alter function public.delivery_rank_advance_project(text) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_advance_project(text) from public;
alter function public.delivery_rank_order_projects(text[]) set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.delivery_rank_order_projects(text[]) from public;

do $$ begin execute format('revoke update on public.issues from %I', current_user); end $$;
