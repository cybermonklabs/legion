-- 20270101235500_drop_graph_copies_run.down.sql
--
-- Only `envoy-dispatch graph-copies` of a release before legion-envoy-v102.0.0 needs the table. Run this file before that
-- command, and not for a rollback of the servers. The record of an earlier run stays lost: the command then compares with
-- what it finds at its own first start.
set local lock_timeout = '500ms';

create table public.graph_copies_run (
  singleton boolean primary key default true check (singleton),
  started_at timestamptz not null default now(),
  top_seq bigint not null,
  counted jsonb not null,
  sample jsonb not null,
  after_id text not null default '',
  after_kind text not null default '',
  batches bigint not null default 0,
  deleted jsonb not null default '{}',
  kept jsonb not null default '{}',
  walked_at timestamptz,
  compared_at timestamptz
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, started_at, top_seq, counted, sample, after_id, after_kind, batches, deleted, kept, walked_at, compared_at)
      on public.graph_copies_run to dispatch_reader;
  end if;
end
$$;

revoke all on public.graph_copies_run from public, dispatch_app;
alter table public.graph_copies_run enable row level security;
create policy dispatch_row_security on public.graph_copies_run to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.graph_copies_run using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));

delete from public.schema_migrations where version = 20270101235500;
