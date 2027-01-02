-- 20270101063133_check_run_journal_mirror.up.sql: the merge window's journal moves into the tables
-- that hold every other check's. merge_window_verdicts becomes the rows of check_run_verdicts with the
-- check name merge-window, and merge_window_post_attempts those of check_run_post_attempts.
--
-- The release before this one writes the merge_window_* pair, and this release writes the check_run_*
-- pair. Triggers copy each write into the other pair, so each build reads what the other one wrote.
--
--   - Order of writes: a write of an attempt, in either table, takes one advisory lock
--     (check-run-journal) before it locks a row, so two builds that write one attempt do not wait for
--     each other. The lock is one for every installation, so PostgreSQL ends a transaction that took it
--     and then sends nothing for a second. A process that stops can have two connections at the lock,
--     the merge window's and the merge bot's, and each gets its second in turn.
--   - A holder that waits: the receipt of a post holds the lock while it waits for its attempt's row, and
--     a stalled confirmation can hold that row for longer. Two seconds after its own transaction began, a
--     write therefore passes a holder that waits for a lock. The time counts from there because a
--     reservation has several statements, and waits for the one before it at its installation's budget.
--     No write passes a holder that is only slow. It could write the same attempt, and PostgreSQL would
--     end one of the two as a deadlock. If that were the recovery of a lost post, the window would post
--     again. Such a write cannot meet a receipt that waits: the confirmation is open on the session that
--     holds the window's lease, so no other process recovers or observes an attempt of the window.
--   - No lock for GitHub's answer: a write of a verdict, and one that changes only an attempt's
--     unresolved, take no lock and so get no such second. A build stores GitHub's answer with these two,
--     in one transaction. If it were ended there, the next pass could post the same verdict again. They
--     need no lock: each build writes the merge window's verdicts only on the session that holds the
--     window's lease, and until that transaction commits, no other write takes its unresolved attempt.
--   - Numbers: GitHub holds an attempt's id in its run's external_id, so each row keeps its id. Both
--     tables take new ids from one sequence, which starts above the last id of either.
--   - Budget: a build before this release adds the attempts of both tables for an installation. The
--     copy of a row therefore carries its installation behind "mirrored:", and only the row that a
--     build wrote counts there. This release reads one table, under both names.
--   - GitHub App: a row that a build before this release wrote has app_id 0, which stands for the
--     App that the server signs as.
--
-- All of this ends in the release whose rollback floor is this release, so that no build it runs beside writes
-- the merge_window_* pair. That release compares the two pairs once more, takes "mirrored:" off, and drops the
-- pair with the copies and the lock.
set local lock_timeout = '3s';

lock table public.merge_window_verdicts, public.merge_window_post_attempts,
  public.check_run_verdicts, public.check_run_post_attempts in share row exclusive mode nowait;

insert into public.check_run_verdicts
  (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
select repo, head_sha, 'merge-window', check_run_id, conclusion, title, summary_sha256, posted_at, confirmed
from public.merge_window_verdicts;

insert into public.check_run_post_attempts
  (id, installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, received_run_id,
   observe_after, success_held_until)
overriding system value
select id, 'mirrored:' || installation, attempted_at, repo, head_sha, 'merge-window', unresolved, creates_run,
  received_run_id, observe_after, success_held_until
from public.merge_window_post_attempts;

do $$
declare
  verdicts bigint;
  attempts bigint;
  apart bigint;
begin
  with was as (
    select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed
    from public.merge_window_verdicts
  ), is_now as (
    select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed
    from public.check_run_verdicts where check_name = 'merge-window'
  ) select (select count(*) from was),
    (select count(*) from (select * from was except select * from is_now) missing)
      + (select count(*) from (select * from is_now except select * from was) surplus)
  into verdicts, apart;
  if apart > 0 then
    raise exception 'check_run_verdicts and merge_window_verdicts differ in % rows after the copy', apart;
  end if;

  with was as (
    select id, 'mirrored:' || installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id,
      observe_after, success_held_until
    from public.merge_window_post_attempts
  ), is_now as (
    select id, installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id,
      observe_after, success_held_until
    from public.check_run_post_attempts where check_name = 'merge-window'
  ) select (select count(*) from was),
    (select count(*) from (select * from was except select * from is_now) missing)
      + (select count(*) from (select * from is_now except select * from was) surplus)
  into attempts, apart;
  if apart > 0 then
    raise exception 'check_run_post_attempts and merge_window_post_attempts differ in % rows after the copy', apart;
  end if;

  if verdicts + attempts > 0 then
    raise warning 'copied % rows of merge_window_verdicts and % rows of merge_window_post_attempts, with no difference',
      verdicts, attempts;
  end if;

  perform setval('public.check_run_post_attempts_id_seq', greatest(was.last_value, is_now.last_value),
    was.is_called or is_now.is_called)
  from public.merge_window_post_attempts_id_seq was, public.check_run_post_attempts_id_seq is_now;
end
$$;

create function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.transaction_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    if not exists (select from pg_catalog.pg_locks held join pg_catalog.pg_locks waits using (pid)
      where held.locktype = 'advisory' and held.granted and not waits.granted
        and held.classid = 1128811338 and held.objid = 1380860236 and held.objsubid = 1
        and held.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())) then
      perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    end if;
  end;
  return null;
end
$$;

create function public.merge_window_post_attempts_number() returns trigger language plpgsql as $$
begin
  new.id := nextval('public.check_run_post_attempts_id_seq');
  return new;
end
$$;

create function public.merge_window_verdicts_mirror() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    delete from public.check_run_verdicts
    where repo = old.repo and head_sha = old.head_sha and check_name = 'merge-window';
    return null;
  end if;
  insert into public.check_run_verdicts as v
    (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
  values (new.repo, new.head_sha, 'merge-window', new.check_run_id, new.conclusion, new.title, new.summary_sha256,
    new.posted_at, new.confirmed)
  on conflict (repo, head_sha, check_name) do update set check_run_id = excluded.check_run_id,
    conclusion = excluded.conclusion, title = excluded.title, summary_sha256 = excluded.summary_sha256,
    posted_at = excluded.posted_at, confirmed = excluded.confirmed,
    app_id = case when v.check_run_id = excluded.check_run_id then v.app_id else 0 end;
  return null;
end
$$;

create function public.check_run_verdicts_mirror() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.check_name = 'merge-window' then
      delete from public.merge_window_verdicts where repo = old.repo and head_sha = old.head_sha;
    end if;
    return null;
  end if;
  if new.check_name = 'merge-window' then
    insert into public.merge_window_verdicts
      (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
    values (new.repo, new.head_sha, new.check_run_id, new.conclusion, new.title, new.summary_sha256,
      new.posted_at, new.confirmed)
    on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id,
      conclusion = excluded.conclusion, title = excluded.title, summary_sha256 = excluded.summary_sha256,
      posted_at = excluded.posted_at, confirmed = excluded.confirmed;
  end if;
  return null;
end
$$;

create function public.merge_window_post_attempts_mirror() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    delete from public.check_run_post_attempts where id = old.id;
    return null;
  end if;
  insert into public.check_run_post_attempts
    (id, installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, received_run_id,
     observe_after, success_held_until)
  overriding system value
  values (new.id, 'mirrored:' || new.installation, new.attempted_at, new.repo, new.head_sha, 'merge-window',
    new.unresolved, new.creates_run, new.received_run_id, new.observe_after, new.success_held_until)
  on conflict (id) do update set attempted_at = excluded.attempted_at, repo = excluded.repo,
    head_sha = excluded.head_sha, unresolved = excluded.unresolved, creates_run = excluded.creates_run,
    received_run_id = excluded.received_run_id, observe_after = excluded.observe_after,
    success_held_until = excluded.success_held_until;
  return null;
end
$$;

create function public.check_run_post_attempts_mirror() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.check_name = 'merge-window' then
      delete from public.merge_window_post_attempts where id = old.id;
    end if;
    return null;
  end if;
  if new.check_name = 'merge-window' then
    insert into public.merge_window_post_attempts
      (id, installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id,
       observe_after, success_held_until)
    overriding system value
    values (new.id, 'mirrored:' || new.installation, new.attempted_at, new.repo, new.head_sha,
      new.unresolved, new.creates_run, new.received_run_id, new.observe_after, new.success_held_until)
    on conflict (id) do update set attempted_at = excluded.attempted_at, repo = excluded.repo,
      head_sha = excluded.head_sha, unresolved = excluded.unresolved, creates_run = excluded.creates_run,
      received_run_id = excluded.received_run_id, observe_after = excluded.observe_after,
      success_held_until = excluded.success_held_until;
  end if;
  return null;
end
$$;

revoke execute on function public.check_run_journal_lock(), public.merge_window_post_attempts_number(),
  public.merge_window_verdicts_mirror(), public.check_run_verdicts_mirror(),
  public.merge_window_post_attempts_mirror(), public.check_run_post_attempts_mirror() from public;

create trigger merge_window_post_attempts_journal_lock
  before insert or delete or update of installation, attempted_at, repo, head_sha, creates_run, received_run_id,
    observe_after, success_held_until
  on public.merge_window_post_attempts
  for each statement when (pg_trigger_depth() = 0) execute function public.check_run_journal_lock();
create trigger check_run_post_attempts_journal_lock
  before insert or delete or update of installation, attempted_at, repo, head_sha, check_name, creates_run,
    received_run_id, observe_after, success_held_until
  on public.check_run_post_attempts
  for each statement when (pg_trigger_depth() = 0) execute function public.check_run_journal_lock();

create trigger merge_window_post_attempts_number before insert on public.merge_window_post_attempts
  for each row when (pg_trigger_depth() = 0) execute function public.merge_window_post_attempts_number();

create trigger merge_window_verdicts_mirror
  after insert or update of check_run_id, conclusion, title, summary_sha256, posted_at, confirmed or delete
  on public.merge_window_verdicts
  for each row when (pg_trigger_depth() = 0) execute function public.merge_window_verdicts_mirror();
create trigger check_run_verdicts_mirror
  after insert or update of check_run_id, conclusion, title, summary_sha256, posted_at, confirmed or delete
  on public.check_run_verdicts
  for each row when (pg_trigger_depth() = 0) execute function public.check_run_verdicts_mirror();
create trigger merge_window_post_attempts_mirror
  after insert or update of attempted_at, repo, head_sha, unresolved, creates_run, received_run_id,
    observe_after, success_held_until or delete
  on public.merge_window_post_attempts
  for each row when (pg_trigger_depth() = 0) execute function public.merge_window_post_attempts_mirror();
create trigger check_run_post_attempts_mirror
  after insert or update of attempted_at, repo, head_sha, unresolved, creates_run, received_run_id,
    observe_after, success_held_until or delete
  on public.check_run_post_attempts
  for each row when (pg_trigger_depth() = 0) execute function public.check_run_post_attempts_mirror();
