-- 20270102071500_search_upkeep_marks_unannounced.up.sql: a title, a document's version and a check's result notify no
-- search upkeep.
--
-- A commit that notifies holds one lock of the whole PostgreSQL instance until its WAL is flushed, so under load each such
-- write waits for the flushes of the writes before it. The two functions write the same marks as before. The worker
-- (upkeep.Run) reads the marks each second, so a mark usually waits one second at most. It waits for a later read while
-- another transaction holds its issue. The embedder's own writes still notify the worker (search_upkeep_embedding_rows).
--
-- Before the switch to search upkeep the triggers of the release before queue a title themselves, which still notifies.
--
-- The release before reads the marks each second too, so it serves beside this file, and an image rollback needs nothing.
-- Both functions keep their rights, and run as their caller. Only functions change, which locks no table.
set local lock_timeout = '1s';

create or replace function public.search_upkeep_emit_count(p_kind text, p_items bigint) returns void
language plpgsql as $$
begin
  if p_items <> 0 then
    insert into public.search_upkeep_marks (source, kind, items) values ('count', p_kind, p_items);
  end if;
end $$;

create or replace function public.search_upkeep_emit_issue_text(p_keys text[]) returns void
language plpgsql as $$
begin
  insert into public.search_upkeep_marks (source, kind, key, title, version_id, spec_version)
  select 'issue_text', 'issue', k.key, i.title, v.id, v.number
  from (select distinct key from pg_catalog.unnest(p_keys) as keys(key) where key is not null) k
  left join public.issues i on i.key = k.key
  left join lateral (
    select av.id, av.number from public.artifacts a
    join public.artifact_versions av on av.artifact_id = a.id
    where a.issue_key = i.key and a.is_primary order by av.number desc limit 1
  ) v on true
  order by k.key;
end $$;
