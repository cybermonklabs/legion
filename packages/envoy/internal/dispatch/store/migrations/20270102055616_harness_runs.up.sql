-- 20270102055616_harness_runs.up.sql — the runs of Rewrite and Define on a harness session, and their grants.
--
-- A row of harness_runs is one Rewrite or one Define that Dispatch runs on a session of the Legion
-- harness (INFRA-9156, Slice C, shared contract 1). Its id is the feature's run: ask_rewrites.run for
-- a Rewrite, the definition's id for a Define, and ref names the ask or the definition. actor_grant is
-- the person the run acts for, as the run's grant names them, and every call of the run resolves it
-- again. session, winning_attempt and bearer_sha256 are null together until the run is bound to the
-- one root session that the harness made for it, and binding sets them together (the two checks).
-- Only the bearer whose SHA-256 is bearer_sha256, while state is open, authenticates a call of the
-- run, and only at POST /api/v2/mcp. result is what the run's tool wrote, rewrite_basis the wording a
-- Rewrite was shown. consumer, consumer_expires_at and starters are the lease of the worker that starts
-- the run's attempts, and starts counts them.
--
-- A row of harness_run_attempts is one attempt to start the run's session: the hash of the bearer
-- it carries and nothing else of it. An attempt row commits before its start.
--
-- The server reads and writes both tables as their owner; a request reads neither. The read role
-- reads every column but the bearer hashes.
--
-- This makes two new tables. It reads and changes no stored row, and the release before names them
-- nowhere, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create table public.harness_runs (
  id uuid primary key,
  kind text not null check (kind in ('rewrite', 'define')),
  ref text not null,
  session uuid unique,
  winning_attempt uuid unique,
  bearer_sha256 bytea unique,
  actor_grant jsonb not null,
  state text not null default 'open' check (state in ('open', 'ended')),
  result jsonb,
  rewrite_basis jsonb,
  ends_at timestamptz not null,
  seen_seq bigint not null default 0,
  starts integer not null default 0,
  consumer text,
  starters text[] not null default '{}',
  consumer_expires_at timestamptz,
  created_at timestamptz not null default now(),
  check ((session is null) = (winning_attempt is null)),
  check ((session is null) = (bearer_sha256 is null))
);

create table public.harness_run_attempts (
  id uuid primary key,
  run_id uuid not null references public.harness_runs (id) on delete cascade,
  starter text not null,
  bearer_sha256 bytea unique not null,
  unique (run_id, starter)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, kind, ref, session, winning_attempt, actor_grant, state, result, rewrite_basis, ends_at, seen_seq,
      starts, consumer, starters, consumer_expires_at, created_at) on public.harness_runs to dispatch_reader;
    grant select (id, run_id, starter) on public.harness_run_attempts to dispatch_reader;
  end if;
end
$$;

revoke all on public.harness_runs from public, dispatch_app;
alter table public.harness_runs enable row level security;
create policy dispatch_row_security on public.harness_runs to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.harness_runs using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));

revoke all on public.harness_run_attempts from public, dispatch_app;
alter table public.harness_run_attempts enable row level security;
create policy dispatch_row_security on public.harness_run_attempts to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.harness_run_attempts using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
