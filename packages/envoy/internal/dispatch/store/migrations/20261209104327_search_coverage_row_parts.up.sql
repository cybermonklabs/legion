-- replaces: 20261209104327_search_coverage_row_parts.up.sql sha256:3d1568ef6ae2541a5c60897cf504789f08d2ccd773ca5b99311a75a469965b4e
-- Document versions, results and handoffs are recounted by fixed primary-key range, never by one
-- count over a whole table. artifact_versions, check_results and handoffs each gain a row with
-- every version, run result or handoff written and keep it, and the absolute recount's one
-- count(*) of artifact_versions ran past the counts transaction's 3.5 s at 865,656 versions.
-- components keeps its absolute count: an import replaces a source's components, one per note,
-- and a source holds at most 1,000 notes. This insert-only ledger keeps each of the three kinds'
-- row effects by part, one of 256 ranges of the table's uuid primary key: part n holds the ids
-- whose first byte is n (search_coverage_row_part), which in uuid order are the ids from n's two
-- hex digits followed by zeros to the same two digits followed by f's. A not-indexed kind is one
-- class (model '', matched and dead false), so a ledger row carries no class. Writers update no
-- shared counter row and take no advisory lock. Old builds' folds and absolute recounts leave
-- this ledger alone.
--
-- A repair replaces one part's visible ledger rows with its exact row count at one snapshot.
-- An open writer's rows and ledger inserts are both invisible there, so its inserts stay and
-- apply at commit. After every part of the three kinds has been repaired, the counts lock excludes
-- folds while each kind's base is replaced by its ledger sum and its visible deltas are deleted
-- together. Thus base + visible deltas stays exact for triggered writes; a completed pass also
-- repairs writes made with triggers disabled. An old build's absolute recount replaces the base
-- and deletes the deltas at one snapshot of its own, which keeps base + visible deltas exact
-- beside the ledger. TRUNCATE clears all three representations together.
--
-- Wait for writers that ran the old function body before installing its additive replacement.
-- Otherwise an old-body writer could commit after its part was repaired without a ledger row.
-- Why the SHARE lock is safe during a roll, while the previous build still serves and writes
-- these tables: SHARE conflicts with their writers' ROW EXCLUSIVE and with no read, so no read
-- of either build waits. A write waits only while the migration waits for its lock and while it
-- holds it. The wait is bounded by the migration's own lock_timeout of 500 ms, after the runner's
-- first lock (SHARE UPDATE EXCLUSIVE on the three tables, which no read or write waits for, under
-- pgmigrate.FirstLockTimeout's 2 s); a busy attempt gives up with 55P03 having applied nothing,
-- holds nothing during the runner's pause, and is tried again within pgmigrate.LockTimeoutRetryBudget.
-- Once granted, the lock is held to the commit, through statements that write only the catalog
-- and read no row of the three tables, so the hold does not grow with them. 500 ms is shorter
-- than deadlock_timeout (1 s by default), so against a writer that holds one of the three and
-- waits for another, the migration gives up first and the writer finishes. The three tables are
-- locked in one statement in the order 20261124011834 takes them in. components' writers run the
-- same delta statement in the new body as in the old, so it is not locked.
-- No existing row is read or rewritten: all statements change only the catalog or take a lock,
-- so the lock hold does not grow with the three tables.
--
-- The counting function is shared by the triggers of the four not-indexed tables; it keeps the
-- original delta statement in each branch and adds the ledger insert for the three kinds alone,
-- and plpgsql plans a statement only when it first runs it, so the ledger insert is never planned
-- against components' rows. The truncate function keeps its body and also deletes the truncated
-- kinds' rows of this ledger.
set local lock_timeout = '500ms';
lock table public.artifact_versions, public.check_results, public.handoffs in share mode;

create table public.search_coverage_row_parts (
  kind text not null,
  -- A part is the first byte of a UUID, always 0 through 255.
  -- squawk-ignore prefer-bigint-over-smallint
  part smallint not null,
  id bigint generated always as identity,
  items bigint not null,
  primary key (kind, part, id)
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create function public.search_coverage_row_part(p_id uuid) returns smallint
language sql immutable parallel safe as $$
  select pg_catalog.get_byte(pg_catalog.uuid_send(p_id), 0)::smallint
$$;

create or replace function public.search_coverage_count_rows() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, pg_catalog.count(*) from new_rows having pg_catalog.count(*) > 0;
    if tg_argv[0] in ('document_version', 'result', 'handoff') then
      insert into public.search_coverage_row_parts (kind, part, items)
      select tg_argv[0], public.search_coverage_row_part(r.id), pg_catalog.count(*)
      from new_rows r
      group by 2;
    end if;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, -pg_catalog.count(*) from old_rows having pg_catalog.count(*) > 0;
    if tg_argv[0] in ('document_version', 'result', 'handoff') then
      insert into public.search_coverage_row_parts (kind, part, items)
      select tg_argv[0], public.search_coverage_row_part(r.id), -pg_catalog.count(*)
      from old_rows r
      group by 2;
    end if;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_coverage_counts set items = 0 where kind = any (tg_argv) and items <> 0;
    delete from public.search_coverage_deltas where kind = any (tg_argv);
    delete from public.search_coverage_window_parts where kind = any (tg_argv);
    delete from public.search_coverage_row_parts where kind = any (tg_argv);
  end if;
  if tg_table_name = 'issues' then
    delete from public.search_coverage_issues;
  elsif tg_table_name in ('embeddings', 'artifacts', 'artifact_versions') then
    perform public.search_coverage_issue_refresh(i.key) from public.issues i order by i.key;
  end if;
  return null;
end $$;
