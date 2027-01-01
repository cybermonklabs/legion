-- Run this before a release that reads issues.search for its searches serves again, as the login that
-- runs the server's migrations: psql -v ON_ERROR_STOP=1 -f <file>
-- Leave out --single-transaction: this file commits as it goes, and PostgreSQL refuses that inside a
-- transaction. It gives the trigger's function its work back, then builds issues.search again for
-- each issue whose stored vector differs from its title and its current primary document.
--
-- A run that stops early keeps what it committed: from the first commit on, the function works and
-- each new version builds its issue's words. Version 20261231101500 stays in schema_migrations until
-- every issue is current, so while it is there, run this file again; each run takes up what is left.
-- To stay on the newer release after a run that stopped, finish this file, then run that release's
-- migrations, which turn the function off again.
--
-- The switch waits at most 2 s for its lock on artifact_versions, and new versions queue behind that
-- wait. The limit must exceed deadlock_timeout, 1 s by default: only then does PostgreSQL cancel a
-- routine autovacuum of the table for the waiting lock. It never cancels an autovacuum that prevents
-- transaction ID wraparound this way, so beside one the file ends on the lock timeout and has changed
-- nothing. Run it again once that autovacuum has ended. Or end its process first, as a superuser or
-- as a member of both pg_signal_autovacuum_worker and pg_read_all_stats (without the second, this
-- query finds no row), and run the file at once, before PostgreSQL starts another:
--   select pg_terminate_backend(v.pid)
--   from pg_stat_progress_vacuum v join pg_stat_activity a using (pid)
--   where v.datname = current_database() and v.relid = 'artifact_versions'::regclass
--     and a.backend_type = 'autovacuum worker';
--
-- Each write of an issue's words waits at most 500 ms for a lock. Its commit has no such limit: it
-- notifies, so it waits for the notifying commits ahead of it, and a timeout there would end the run.
-- This file sets no limit for its reads or its last delete either.
--
-- A release that carries this migration applies it again when it next runs its migrations: by its
-- migrate command, by a maintenance command that migrates first, and at a start unless
-- DISPATCH_MIGRATE_STEP is on. A release that reads issues.search can then miss words written while
-- the function does nothing, without reporting an error. Once none of these migration runs can
-- happen, look for the version in schema_migrations again.
set default_transaction_isolation = 'read committed';
set statement_timeout = 0;

do $repair$
declare
  v_key text;
  v_words tsvector;
  v_left text[];
  v_locked text[];
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'run this file at READ COMMITTED, on one session';
  end if;

  set local lock_timeout = '2s';
  lock table artifact_versions in share row exclusive mode;

  create or replace function artifact_versions_issues_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $function$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
      and (v.markdown is not null
           or exists (select 1 from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
  ) then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $function$;
  commit and chain;

  v_left := array(select key from issues order by key);
  for pass in 1..3 loop
    v_locked := '{}';
    foreach v_key in array v_left loop
      perform 1 from issues i
       where i.key = v_key
         and i.search is distinct from issue_search_vector(i.key, i.title, issue_embedding_spec(i.key));
      if found then
        begin
          set local lock_timeout = '500ms';
          perform 1 from issues where key = v_key for no key update;
          select issue_search_vector(key, title, issue_embedding_spec(key)) into v_words
            from issues where key = v_key;
          update issues set search = v_words where key = v_key and search is distinct from v_words;
        exception when lock_not_available then
          v_locked := v_locked || v_key;
        end;
      end if;
      set local lock_timeout = 0;
      commit and chain;
    end loop;
    v_left := v_locked;
    exit when v_left = '{}';
  end loop;

  if v_left = '{}' then
    v_left := array(
      select i.key from issues i
       where i.search is distinct from issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
       order by i.key);
  end if;
  if v_left <> '{}' then
    raise exception 'issues.search is not current for %: run this file again', array_to_string(v_left, ', ');
  end if;
  delete from schema_migrations where version = 20261231101500;
end $repair$;
