-- The kept values' temporary tables outlive the commit, and their settlement keeps its plans.
--
-- Ten temporary tables hold what a transaction owes the kept values, and no commit empties them. One
-- that did would rebuild their indexes inside the lock that every write of one issue waits for, and
-- each rebuild discards the session's plans of the statements that read them. So each transaction
-- empties the tables itself, before its first use.
--
-- Not at a settlement: user_agent_unread_parents holds the chain that other transactions see until
-- this one commits, and a transaction can settle more than once. A flag of the transaction, apart
-- from the one a settlement clears, tells the first use. It rolls back with the savepoint that set
-- it, as the emptying does.
--
-- A session can hold tables that the functions before this migration made, and a transaction open
-- while it commits can already have written to them. Their rows are always the open transaction's,
-- since its commit empties them, so nothing else may. An empty marker table beside each group tells
-- the tables made here from those.
--
-- Nothing vacuums a temporary table, so each deleted row leaves its line pointer behind and every
-- later scan passes it. Past half a megabyte a group is truncated instead.
--
-- Deleting a row, or making a table, gives the transaction its id, and no write may hold one while it
-- waits for its owner's lock: the readers of events wait for the oldest id. So a write reaches
-- kept_values_begin only through the triggers, after its lock. Before the first transaction that
-- Pool.Begin or Pool.BeginTx opens to write on a connection, the server calls it once there, in a
-- transaction of its own (store.setUpForWrites). A write that comes to a connection another way
-- first, or from an older build, makes the tables in its own transaction.
--
-- A connection's first settlement also plans its statements, inside the lock. The server has most
-- of them planned in the same place, with kept_values_warm, which runs three of the settlement's
-- functions for a comment and a session that do not exist, so the statements that write a fact stay
-- unplanned. The commit that makes the tables discards the plans that read them, so the server calls
-- it in the next transaction. All that it does rolls back at its end, but plans do not roll back.
create function public.kept_values_warm() returns void language plpgsql
  set plan_cache_mode = force_generic_plan as $$
declare
  nothing text := pg_catalog.gen_random_uuid()::text;
begin
  insert into pg_temp.comment_hydration_changed (identity, dependents) values ('comment/' || nothing, true);
  perform public.comment_hydration_discover(true);
  perform public.comment_hydration_refresh();
  perform public.agent_activity_refresh(array[nothing]);
  raise exception 'the kept values are warm' using errcode = 'KVW01';
exception when sqlstate 'KVW01' then
  null;
end $$;

create function public.kept_values_begin() returns void language plpgsql as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_begun', true), '') = 'on' then
    return;
  end if;
  if pg_catalog.to_regclass('pg_temp.user_agent_unread_parents') is null then
    create temporary table agent_activity_owed (
      session_id text not null,
      counted boolean not null,
      primary key (session_id, counted)
    );
    create temporary table user_agent_unread_owed (
      login text not null,
      session_id text not null,
      primary key (login, session_id)
    );
    create temporary table user_agent_unread_seeds (
      seed uuid not null,
      reader text not null,
      exclusive_guard boolean not null,
      old_view boolean not null,
      primary key (seed, reader, exclusive_guard, old_view)
    );
    create temporary table user_agent_unread_parents (
      node uuid primary key,
      parent uuid,
      inserted boolean not null
    );
    create temporary table kept_values_tables_stay ();
  elsif pg_catalog.to_regclass('pg_temp.kept_values_tables_stay') is null then
    null;
  elsif pg_catalog.pg_relation_size('pg_temp.agent_activity_owed')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_owed')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_seeds')
        + pg_catalog.pg_relation_size('pg_temp.user_agent_unread_parents') > 524288 then
    truncate pg_temp.agent_activity_owed, pg_temp.user_agent_unread_owed,
             pg_temp.user_agent_unread_seeds, pg_temp.user_agent_unread_parents;
  else
    delete from pg_temp.agent_activity_owed;
    delete from pg_temp.user_agent_unread_owed;
    delete from pg_temp.user_agent_unread_seeds;
    delete from pg_temp.user_agent_unread_parents;
  end if;
  if pg_catalog.to_regclass('pg_temp.comment_hydration_due') is null then
    create temporary table comment_hydration_changed (
      identity text primary key, dependents boolean not null
    );
    create temporary table comment_hydration_mark_seeds (
      operation text not null, item text not null, spec text not null, primary key (operation, item, spec)
    );
    create temporary table comment_hydration_marks (
      owner_kind text not null, owner_key text not null, comment_id uuid not null,
      primary key (owner_kind, owner_key, comment_id)
    );
    create temporary table comment_hydration_affected (id uuid primary key);
    create temporary table comment_hydration_identities (
      identity text primary key, exclusive_guard boolean not null
    );
    create temporary table comment_hydration_due (
      singleton boolean primary key default true check (singleton)
    );
    create constraint trigger comment_hydration_due after insert on pg_temp.comment_hydration_due
      deferrable initially deferred for each row execute function public.kept_values_settle();
    alter table pg_temp.comment_hydration_due enable always trigger comment_hydration_due;
    create temporary table comment_hydration_tables_stay ();
  elsif pg_catalog.to_regclass('pg_temp.comment_hydration_tables_stay') is null then
    null;
  elsif pg_catalog.pg_relation_size('pg_temp.comment_hydration_changed')
        + pg_catalog.pg_relation_size('pg_temp.comment_hydration_mark_seeds')
        + pg_catalog.pg_relation_size('pg_temp.comment_hydration_marks')
        + pg_catalog.pg_relation_size('pg_temp.comment_hydration_affected')
        + pg_catalog.pg_relation_size('pg_temp.comment_hydration_identities')
        + pg_catalog.pg_relation_size('pg_temp.comment_hydration_due') > 524288 then
    truncate pg_temp.comment_hydration_changed, pg_temp.comment_hydration_mark_seeds, pg_temp.comment_hydration_marks,
             pg_temp.comment_hydration_affected, pg_temp.comment_hydration_identities, pg_temp.comment_hydration_due;
  else
    delete from pg_temp.comment_hydration_changed;
    delete from pg_temp.comment_hydration_mark_seeds;
    delete from pg_temp.comment_hydration_marks;
    delete from pg_temp.comment_hydration_affected;
    delete from pg_temp.comment_hydration_identities;
    delete from pg_temp.comment_hydration_due;
  end if;
  perform pg_catalog.set_config('dispatch.kept_values_begun', 'on', true);
end $$;

create or replace function public.kept_values_owed_ready() returns void language plpgsql as $$
begin
  if coalesce(pg_catalog.current_setting('dispatch.kept_values_owed', true), '') = 'on' then
    return;
  end if;
  perform public.kept_values_begin();
  perform pg_catalog.set_config('dispatch.kept_values_owed', 'on', true);
end;
$$;

create or replace function public.comment_hydration_tables_ready() returns void language plpgsql as $$
begin
  perform public.kept_values_begin();
end $$;

-- The planner expects ten ids of an array it cannot see, so it prefers a new plan for each short
-- one, and planning is most of what the settlement of one comment costs.
alter function public.kept_values_settle_now() set plan_cache_mode = force_generic_plan;
