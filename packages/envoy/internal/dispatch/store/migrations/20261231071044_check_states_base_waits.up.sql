-- A held task-head return (api/delivery/gate_task_ordinary_head.go) found GitHub's head of a
-- repository's default branch other than merge_window_repositories.base_sha. Its check states mark
-- then waits for a change that can alter the return, a write of that base or one of the two changes
-- below, instead of reading GitHub on each step of the settler's backoff.
--
-- check_states_base_waits holds one row for each repository that such a mark waits on. While a row
-- of the issue for a repository has held_until ahead, no settle of the issue reads that
-- repository's branch head; held_until is an hour after the last read of that head that held
-- (CheckStatesSchedule.HeldBackstop). chain is the times at which the backoff would have read
-- again, up to the first one at or after the mark's earliest held_until; the mark is due at the
-- last of them, a backstop for a base move whose event was lost.
--
-- Main's backoff starts again at each settle of the issue with a due mark, and main leaves one mark
-- for each such settle. So does the settler: a settle that holds the return, or that passes over a
-- waiting repository (for an owe or for another mark that comes due), leaves one mark that waits on
-- it. If the settle also leaves a mark to retry or recheck its other reads, that mark holds the
-- rows, with an empty chain, and is due when main's retry is; else the settle stores a mark with a
-- chain that starts at that settle with the settle's failures. The chain is main's backoff from
-- that settle without the time of main's later settles, so each step can come a little before
-- main's retry, and a write that lands between the two makes the mark due one step later than
-- main would read. Main also joins two of its retries that come due in one settle; waiting marks
-- do not settle while they wait, and after a wake each comes due at its own chain's step, so two
-- marks that main would join can settle apart. A repository that the settle passed over keeps the
-- latest held_until still ahead among the issue's rows for it, or the settle's time if none is
-- left.
--
-- Each insert or update of a repository's default_branch or base_sha, one that changes nothing
-- included, wakes the marks that wait on it (check_states_base_moved): the wake drops their rows and
-- makes each mark due at the first time of its chain still ahead, with the failures the backoff
-- would have counted there, so a wake never makes the mark due sooner than the backoff would have.
-- A mark with an empty chain keeps its due time and failures.
-- The settler calls check_states_wake_base_wait itself after it commits a wait, if the row of the
-- base it read was written before the wait was stored (a write of the same commit included: the
-- row's xmin), or if the issue's count of changes below moved.
--
-- Two changes write no base and still wake each mark of the issue the same way
-- (check_states_wake_issue), because the return judges a pull request on another base against
-- GitHub's head of that branch: a change of the base branch of an open pull request of the issue
-- (check_states_pull_base_moved, which 20270101031803_check_states_pull_base_moved binds), and a
-- push that the merge window records to a branch other than the default one that an open pull
-- request of the issue is on (check_states_wake_pushed_branch, delivery/window_facts.go).
-- check_states_issue_moves counts these changes for each issue; the wake raises the count before
-- it wakes the marks. It has no foreign key: a count takes no lock on the issue's row.
--
-- The wake passes over a mark that another transaction holds, so a write of the base never waits
-- for a settle. A settle that holds the mark is deleting it, and if it waits again, it compares
-- after its commit what it read in the same statement as the pull requests with what is stored:
-- the row of the base, and the issue's count of changes, which it reads for share so that it
-- waits for a transaction that raised the count and has not committed. Another wake that holds
-- the mark drops its rows.
create table check_states_base_waits (
  mark bigint not null references check_states_owed (id) on delete cascade,
  repo text not null,
  chain timestamptz[] not null,
  held_until timestamptz not null,
  primary key (mark, repo)
);

create index check_states_base_waits_repo on check_states_base_waits (repo);

grant select (mark, repo, chain, held_until) on check_states_base_waits to dispatch_reader;
alter table only check_states_base_waits enable row level security;
create policy dispatch_row_security on check_states_base_waits to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on check_states_base_waits using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on check_states_base_waits from dispatch_app;

create table check_states_issue_moves (
  issue_key text primary key,
  moves bigint not null
);

grant select (issue_key, moves) on check_states_issue_moves to dispatch_reader;
alter table only check_states_issue_moves enable row level security;
create policy dispatch_row_security on check_states_issue_moves to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on check_states_issue_moves using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on check_states_issue_moves from dispatch_app;

create function check_states_wake_base_wait(p_mark bigint) returns void
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  waited timestamptz[];
  step bigint;
  due timestamptz;
begin
  perform from check_states_owed where id = p_mark for update skip locked;
  if not found then
    return;
  end if;
  select w.chain into waited from check_states_base_waits w where w.mark = p_mark limit 1;
  if waited is null then
    return;
  end if;
  delete from check_states_base_waits where mark = p_mark;
  select c.step, c.at into step, due from unnest(waited) with ordinality as c (at, step)
  where c.at >= clock_timestamp() order by c.step limit 1;
  if due is null then
    return;
  end if;
  update check_states_owed set due_at = due, failures = failures - (cardinality(waited) - step) where id = p_mark;
  perform pg_notify('dispatch_check_states_owed', '');
end $$;

create function check_states_base_moved() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  parked bigint;
begin
  for parked in select distinct w.mark from check_states_base_waits w where w.repo = new.repo order by w.mark loop
    perform check_states_wake_base_wait(parked);
  end loop;
  return null;
end $$;

revoke execute on function check_states_base_moved() from public;

create function check_states_wake_issue(p_issue text) returns void
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  parked bigint;
begin
  insert into check_states_issue_moves as counted (issue_key, moves) values (p_issue, 1)
  on conflict (issue_key) do update set moves = counted.moves + 1;
  for parked in select distinct w.mark from check_states_base_waits w join check_states_owed o on o.id = w.mark
      where o.issue_key = p_issue order by w.mark loop
    perform check_states_wake_base_wait(parked);
  end loop;
  if exists (select from check_states_owed where issue_key = p_issue and due_at <= clock_timestamp()) then
    perform check_states_owe(p_issue);
  end if;
end $$;

create function check_states_pull_base_moved() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform check_states_wake_issue(new.issue_key);
  return null;
end $$;

revoke execute on function check_states_pull_base_moved() from public;

create function check_states_wake_pushed_branch(p_repo text, p_ref text) returns void
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  owed text;
begin
  if exists (select from merge_window_repositories b where b.repo = lower(p_repo) and 'refs/heads/' || b.default_branch = p_ref) then
    return;
  end if;
  for owed in select distinct o.issue_key from check_states_owed o
      where (o.due_at <= clock_timestamp() or exists (select from check_states_base_waits w where w.mark = o.id))
        and exists (select from pull_request_heads h where h.issue_key = o.issue_key and lower(h.repo) = lower(p_repo)
          and h.state = 'open' and 'refs/heads/' || h.base_ref = p_ref)
      order by o.issue_key loop
    perform check_states_wake_issue(owed);
  end loop;
end $$;

create trigger check_states_base_moved
  after insert or update of default_branch, base_sha on merge_window_repositories
  for each row execute function check_states_base_moved();
