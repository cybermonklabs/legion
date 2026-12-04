-- 20261204124951_events_issue_sessions.up.sql
--
-- Keeps 20261204124950's issue_sessions in step with events (dispatch://INFRA-7766): one row per
-- (issue_key, session_id) pair that an event matching main's sessionWrote predicate
-- (legion/phase_work.go:108: issue_key is not null and actor->>'kind' = 'session' and
-- actor->>'id' is not null) names, holding the earliest created_at of that pair's events.
--
-- Deferred constraint triggers and ordering: each row trigger is a constraint trigger deferred to
-- the transaction's commit (deferrable initially deferred), so Postgres runs a transaction's
-- queued events at commit after every statement of the transaction has taken its locks, never
-- holding a lock on issue_sessions while the transaction waits for another owner's lock. Every
-- trigger name here starts with events_issue_sessions_, which sorts before events_session_title
-- (20261117100015): deferred triggers on one row fire in name order, so a commit that triggers
-- both takes its lock on issue_sessions (and waits for any fill batch) before it takes a row lock
-- on session_titles.
--
-- The gate with the boot fill: each batch of store.FillIssueSessions takes
-- `lock table issue_sessions in exclusive mode nowait` at its start. Every trigger's first
-- statement on issue_sessions takes ROW EXCLUSIVE, which conflicts with EXCLUSIVE: the insert
-- trigger's upsert, recompute_issue_session's first statement (creating or locking the pair's row
-- in one statement), and the truncate trigger's delete. Readers take ACCESS SHARE, which
-- EXCLUSIVE allows. When a writer commits while a batch holds EXCLUSIVE, its first deferred
-- trigger waits for that batch; when the batch commits, Postgres grants ROW EXCLUSIVE to the
-- waiting writer, so a later batch's nowait fails with 55P03 and the writer waits for at most one
-- batch whatever issues and sessions it touches. Because a fill batch takes all its table locks
-- with nowait and waits for no lock after them, no wait cycle forms between writers and the fill.
--
-- Write cost and production paths: the insert trigger runs one guarded upsert on
-- issue_sessions_pkey (where excluded.first_at < public.issue_sessions.first_at), reading at most
-- one row and writing none when an event is later than the stored first_at (R4). The update
-- trigger is restricted to `after update of issue_key, actor, created_at` with a `when` clause
-- checking `(old.issue_key, old.actor, old.created_at) is distinct from (new.issue_key, new.actor,
-- new.created_at)` and that at least one side satisfies sessionWrote, so payload-only updates,
-- outbox publish updates (published_at and published_destinations), no-op updates (`set actor =
-- actor`), and updates of project or person events run no part of any trigger. No production path
-- updates issue_key, actor or created_at, deletes an event or truncates events, so production runs
-- only the insert trigger; the update, delete and truncate triggers keep issue_sessions exact for
-- seeds and tests.
--
-- Its own migration of only create function and create trigger statements, so the pre-deploy
-- census exempts it from pgmigrate.CensusTableLimit (internal/pgmigrate/exempt.go): none of these
-- statements reads a row of events. create trigger takes SHARE ROW EXCLUSIVE on events under the
-- runner's lock_timeout, waiting only for in-flight writers of events. No reviewedTriggers entry
-- is added in internal/pgmigrate/bounded_writes.go, as events_session_title has none.
create function recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
declare
  earliest timestamptz;
begin
  -- Create or lock the pair's row atomically in one statement so concurrent inserts, updates and
  -- deletes of the pair serialize on this row with no gap between existence check and lock.
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (p_issue_key, p_session_id, 'infinity')
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;

create function events_issue_sessions_inserted() returns trigger language plpgsql as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (new.issue_key, new.actor->>'id', new.created_at)
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;

create function events_issue_sessions_updated() returns trigger language plpgsql as $$
declare
  old_ok boolean := old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null;
  new_ok boolean := new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null;
  old_session text := old.actor->>'id';
  new_session text := new.actor->>'id';
begin
  if old_ok and new_ok then
    if (old.issue_key, old_session) = (new.issue_key, new_session) then
      perform public.recompute_issue_session(new.issue_key, new_session);
    elsif (old.issue_key, old_session) < (new.issue_key, new_session) then
      perform public.recompute_issue_session(old.issue_key, old_session);
      perform public.recompute_issue_session(new.issue_key, new_session);
    else
      perform public.recompute_issue_session(new.issue_key, new_session);
      perform public.recompute_issue_session(old.issue_key, old_session);
    end if;
  elsif old_ok then
    perform public.recompute_issue_session(old.issue_key, old_session);
  elsif new_ok then
    perform public.recompute_issue_session(new.issue_key, new_session);
  end if;
  return null;
end;
$$;

create function events_issue_sessions_deleted() returns trigger language plpgsql as $$
begin
  perform public.recompute_issue_session(old.issue_key, old.actor->>'id');
  return null;
end;
$$;

create function events_issue_sessions_truncated() returns trigger language plpgsql as $$
begin
  delete from public.issue_sessions;
  return null;
end;
$$;

create constraint trigger events_issue_sessions_inserted
  after insert on events
  deferrable initially deferred
  for each row
  when (new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null)
  execute function events_issue_sessions_inserted();

create constraint trigger events_issue_sessions_updated
  after update of issue_key, actor, created_at on events
  deferrable initially deferred
  for each row
  when ((old.issue_key, old.actor, old.created_at) is distinct from (new.issue_key, new.actor, new.created_at)
        and ((old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null)
          or (new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null)))
  execute function events_issue_sessions_updated();

create constraint trigger events_issue_sessions_deleted
  after delete on events
  deferrable initially deferred
  for each row
  when (old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null)
  execute function events_issue_sessions_deleted();

create trigger events_issue_sessions_truncated
  after truncate on events
  for each statement
  execute function events_issue_sessions_truncated();
