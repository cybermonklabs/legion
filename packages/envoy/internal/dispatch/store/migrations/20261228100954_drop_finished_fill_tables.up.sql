-- 20261228100954_drop_finished_fill_tables.up.sql
-- replaces: 20261228100954_drop_finished_fill_tables.up.sql sha256:d33b71b7bf8508a6f7667e79168db0509a51011f14b0bd8e5749a9d2f735e0ae
--
-- Drops the progress records of ten finished one-time fills, and three tables no server reads.
-- broker_revocations_notify() stays: the trigger machine_login_revocations_notify calls it.
--
-- No .down.sql: no release at or above the rollback floor reads these tables, and nothing keeps a
-- copy of what they recorded.

-- legion-envoy-v51.5.9 stopped using session_titles_backfill.
-- squawk-ignore ban-drop-table
drop table public.session_titles_backfill;

-- legion-envoy-v51.5.9 stopped using document_search_backfill.
-- squawk-ignore ban-drop-table
drop table public.document_search_backfill;

-- legion-envoy-v51.5.9 stopped using issue_sessions_fill.
-- squawk-ignore ban-drop-table
drop table public.issue_sessions_fill;

-- legion-envoy-v51.5.9 stopped using embeddings_project_key_backfill.
-- squawk-ignore ban-drop-table
drop table public.embeddings_project_key_backfill;

-- legion-envoy-v51.5.9 stopped using search_coverage_filled.
-- squawk-ignore ban-drop-table
drop table public.search_coverage_filled;

-- legion-envoy-v51.5.9 stopped using issue_resolved_fill.
-- squawk-ignore ban-drop-table
drop table public.issue_resolved_fill;

-- legion-envoy-v51.5.9 stopped using search_items_fill.
-- squawk-ignore ban-drop-table
drop table public.search_items_fill;

-- legion-envoy-v51.5.9 stopped using priority_members_fill.
-- squawk-ignore ban-drop-table
drop table public.priority_members_fill;

-- legion-envoy-v51.5.9 stopped using priority_members_fields_fill.
-- squawk-ignore ban-drop-table
drop table public.priority_members_fields_fill;

-- legion-envoy-v51.5.9 stopped using priority_members_order_fill.
-- squawk-ignore ban-drop-table
drop table public.priority_members_order_fill;

-- legion-envoy-v42.0.0 stopped using parent_status_fix.
-- squawk-ignore ban-drop-table
drop table public.parent_status_fix;

-- legion-envoy-v51.5.9 has shipped, and no release up to it ever used broker_revocations.
-- squawk-ignore ban-drop-table
drop table public.broker_revocations;

-- legion-envoy-v51.5.9 has shipped, and no release up to it ever used access_events_scrubbed.
-- squawk-ignore ban-drop-table
drop table public.access_events_scrubbed;

-- The refusals of owner-lock protocol 0 tell the operator which build to start instead, so they name
-- the rollback floor: a release below it cannot start without the tables above.
create or replace function public.owner_lock_legacy_arrival() returns trigger language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use legion-envoy-v51.5.9 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name);
end $$;

create or replace function public.owner_lock_legacy_registration() returns trigger language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use legion-envoy-v51.5.9 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name);
end $$;
