-- 20270102054500_merge_bot_own_ci_records.up.sql: what the merge bot read from GitHub about a pull
-- request's own ci, kept past the end of a process, so that a server that starts does not pay GitHub
-- for it again.
--
-- merge_bot_own_ci_attempts holds the fact that the bot read from one finished attempt of a ci.yaml
-- run (mergebot.OwnCIAttemptFact). GitHub does not change a finished attempt: a re-run is a new
-- attempt, with a row of its own. rule is the version of the bot's rule that made the fact
-- (mergebotgithub.OwnCIRule), and a server with another rule reads the attempt again and replaces the
-- row.
--
-- merge_bot_own_ci_lists holds the body of GitHub's answer that lists the runs at a pull request's
-- head, byte for byte, in gzip. It is no fact: the bot sends the ETag of these bytes, and uses them
-- only once GitHub answers 304. gzip's checksum and length show a damaged body. A pull request with
-- more than ten runs at its head has no row, since its list has more than one page.
--
-- Each write to a table also deletes its rows read more than 14 days ago, and a write of a list those
-- of pull requests that pull_request_heads holds as closed or merged.
--
-- The release before neither reads nor writes these tables. Locks: none on a table that exists.
create table public.merge_bot_own_ci_attempts (
  repo text not null,
  number bigint not null,
  head_sha text not null,
  base_ref text not null,
  run_id bigint not null,
  attempt bigint not null,
  conclusion text not null,
  rule bigint not null,
  state text not null,
  why text not null,
  draft_skipped boolean not null,
  read_at timestamptz not null default now(),
  primary key (repo, number, head_sha, base_ref, run_id, attempt, conclusion)
);

create table public.merge_bot_own_ci_lists (
  repo text not null,
  number bigint not null,
  head_sha text not null,
  body bytea storage external not null,
  read_at timestamptz not null default now(),
  primary key (repo, number)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, number, head_sha, base_ref, run_id, attempt, conclusion, rule, state, why, draft_skipped, read_at)
      on public.merge_bot_own_ci_attempts to dispatch_reader;
    grant select (repo, number, head_sha, body, read_at) on public.merge_bot_own_ci_lists to dispatch_reader;
  end if;
end
$$;

revoke all on public.merge_bot_own_ci_attempts, public.merge_bot_own_ci_lists from public, dispatch_app;
alter table public.merge_bot_own_ci_attempts enable row level security;
create policy dispatch_row_security on public.merge_bot_own_ci_attempts to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_bot_own_ci_attempts using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
alter table public.merge_bot_own_ci_lists enable row level security;
create policy dispatch_row_security on public.merge_bot_own_ci_lists to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_bot_own_ci_lists using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
