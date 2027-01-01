-- 20261231002000_graph_copies_run.up.sql — the record of the run that deletes the copies in graph_tuples.
--
-- A block of a document used to store its document's project and visibility once more in
-- graph_tuples. `envoy-dispatch graph-copies --delete` deletes these rows in batches, and the one
-- row here is what it keeps of that run. The first start writes top_seq, counted and sample, before
-- it deletes anything: the highest seq of the rows that it judges, how many rows there were up to
-- it, and what reads of some documents answered. No later start writes them again, so that a loss
-- before a restart still shows. Each batch then moves the place (after_id, after_kind) and adds to
-- batches, deleted and kept in the transaction that deletes its rows. walked_at says that the last
-- batch is done, and compared_at that the run then found no difference from what it had kept.
--
-- This makes a new table. It reads and changes no stored row, and the release before names it
-- nowhere, so a rollback is an image rollback.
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
