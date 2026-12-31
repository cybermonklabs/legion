-- A held task-head return (api/delivery/gate_task_ordinary_head.go) found GitHub's head of a
-- repository's default branch other than merge_window_repositories.base_sha. Its check states mark
-- then waits for the next write of that base instead of reading GitHub on each step of the
-- settler's backoff.
--
-- check_states_base_waits holds one row for each repository that such a mark waits on. chain is the
-- times at which the backoff would have read again, up to the first one an hour or more after the
-- hold; the mark is due at the last of them, a backstop for a base move whose event was lost.
--
-- Each insert or update of a repository's default_branch or base_sha, one that changes nothing
-- included, wakes the marks that wait on it (check_states_base_moved): the wake drops their rows and
-- makes each mark due at the first time of its chain still ahead, with the failures the backoff
-- would have counted there, so a wake never makes the mark due sooner than the backoff would have.
-- The settler calls check_states_wake_base_wait itself after it commits a wait, if the base it read
-- moved before the wait was stored.
--
-- The wake passes over a mark that another transaction holds, so a write of the base never waits
-- for a settle. A settle that holds the mark is deleting it, and if it waits again, it compares the
-- base it read with the stored one after its commit; another wake that holds it drops its rows.
create table check_states_base_waits (
  mark bigint not null references check_states_owed (id) on delete cascade,
  repo text not null,
  chain timestamptz[] not null,
  primary key (mark, repo)
);

create index check_states_base_waits_repo on check_states_base_waits (repo);

grant select (mark, repo, chain) on check_states_base_waits to dispatch_reader;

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

create trigger check_states_base_moved
  after insert or update of default_branch, base_sha on merge_window_repositories
  for each row execute function check_states_base_moved();
