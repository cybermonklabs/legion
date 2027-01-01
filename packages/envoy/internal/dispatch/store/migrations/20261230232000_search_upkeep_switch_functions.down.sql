-- Run by hand: no runner applies a rollback script, and a rollback of the application needs none.
-- It refuses, before it changes anything, once search_upkeep_switched holds its row. From then on
-- the old shape misses every later write, and the functions below would serve it as current again.
--
-- The lock comes first. An activation writes search_upkeep_state before search_upkeep_switched, so
-- an open one commits before the test of the row, and none commits between that test and the end.
-- The lock holds back no write of an issue or an embedding, and the script is run again where it
-- ends on its lock_timeout. Its version's row of schema_migrations goes too, so the next boot of a
-- build that holds the migration applies it again.
begin;
set local lock_timeout = '500ms';
lock table public.search_upkeep_state in share row exclusive mode;

do $$
begin
  if exists (select from public.search_upkeep_switched) then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'search upkeep has been activated on this database, so its old shape is stale; keep this schema and roll back the image alone';
  end if;
end
$$;

create or replace function public.embeddings_enqueue_issue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform embeddings_enqueue('issue', new.key, issue_embedding_text(new.title, issue_embedding_spec(new.key)));
  return new;
end;
$$;

create or replace function public.embeddings_enqueue_issue_spec() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;

create or replace function public.search_coverage_issues_refresh() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    perform public.search_coverage_issue_refresh(old.key);
    return null;
  end if;
  perform public.search_coverage_issue_refresh(new.key);
  if tg_op = 'UPDATE' then
    if old.key <> new.key then
      perform public.search_coverage_issue_refresh(old.key);
    end if;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_artifacts_refresh() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_old text;
  v_new text;
begin
  if tg_op <> 'INSERT' then
    if old.is_primary then
      v_old := old.issue_key;
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.is_primary then
      v_new := new.issue_key;
    end if;
  end if;
  if v_old is not null and v_old is distinct from v_new then
    perform public.search_coverage_issue_refresh(v_old);
  end if;
  if v_new is not null then
    perform public.search_coverage_issue_refresh(v_new);
  end if;
  return null;
end $$;

create or replace function public.search_coverage_artifact_versions_refresh() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_old text;
  v_new text;
begin
  if tg_op = 'UPDATE' and old.markdown is not null and new.markdown is null
    and new.artifact_id = old.artifact_id and new.number = old.number then
    return null;
  end if;
  if tg_op <> 'INSERT' then
    select a.issue_key into v_old from public.artifacts a where a.id = old.artifact_id and a.is_primary;
  end if;
  if tg_op <> 'DELETE' then
    select a.issue_key into v_new from public.artifacts a where a.id = new.artifact_id and a.is_primary;
  end if;
  if v_old is not null and v_old is distinct from v_new then
    perform public.search_coverage_issue_refresh(v_old);
  end if;
  if v_new is not null then
    perform public.search_coverage_issue_refresh(v_new);
  end if;
  return null;
end $$;

create or replace function public.search_coverage_issue_classes() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' then
    if (old.has_text, old.model, old.matched, old.dead) is not distinct from (new.has_text, new.model, new.matched, new.dead) then
      return null;
    end if;
  end if;
  if tg_op <> 'INSERT' then
    if old.has_text then
      insert into public.search_coverage_deltas (kind, model, matched, dead, items)
      values ('issue', old.model, old.matched, old.dead, -1);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.has_text then
      insert into public.search_coverage_deltas (kind, model, matched, dead, items)
      values ('issue', new.model, new.matched, new.dead, 1);
    end if;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_count_embeddings() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from new_rows r where r.kind = 'issue') k
    order by k.id;
  elsif tg_op = 'UPDATE' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, -1 as items
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), 1
          from new_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4
    having pg_catalog.sum(w.items) <> 0;
    perform public.search_coverage_issue_refresh(k.id)
    from (select coalesce(o.id, n.id) as id
          from (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                from old_rows r where r.kind = 'issue') o
          full join (select r.id, r.embedding is null as unembedded, r.embedded_hash, r.model, r.dead, r.pending_since
                     from new_rows r where r.kind = 'issue') n on n.id = o.id
          where (o.id, o.unembedded, o.embedded_hash, o.model, o.dead, o.pending_since)
            is distinct from (n.id, n.unembedded, n.embedded_hash, n.model, n.dead, n.pending_since)) k
    order by k.id;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select w.kind, case when w.matched then coalesce(w.model, '') else '' end, w.matched, w.dead, -pg_catalog.count(*)
    from (select r.kind, r.model, r.dead, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched
          from old_rows r
          where r.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4;
    perform public.search_coverage_issue_refresh(k.id)
    from (select distinct r.id from old_rows r where r.kind = 'issue') k
    order by k.id;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_count_rows() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, pg_catalog.count(*) from new_rows having pg_catalog.count(*) > 0;
  else
    insert into public.search_coverage_deltas (kind, model, matched, dead, items)
    select tg_argv[0], '', false, false, -pg_catalog.count(*) from old_rows having pg_catalog.count(*) > 0;
  end if;
  return null;
end $$;

create or replace function public.search_coverage_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_coverage_counts set items = 0 where kind = any (tg_argv) and items <> 0;
    delete from public.search_coverage_deltas where kind = any (tg_argv);
  end if;
  if tg_table_name = 'issues' then
    delete from public.search_coverage_issues;
  elsif tg_table_name in ('embeddings', 'artifacts', 'artifact_versions') then
    perform public.search_coverage_issue_refresh(i.key) from public.issues i order by i.key;
  end if;
  return null;
end $$;

create or replace function public.search_upkeep_off() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if exists (select from public.server_process_search_upkeep s where s.instance = new.instance) then
    return null;
  end if;
  update public.search_upkeep_state
  set marking = false, activated_at = null, older_seen_at = pg_catalog.clock_timestamp() where id;
  return null;
end $$;

create or replace function public.search_upkeep_kept_triggers_stand() returns boolean
language plpgsql stable as $$
begin
  return exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::pg_catalog.regclass
                 and tgname = 'issues_embeddings_enqueue');
end $$;

delete from public.schema_migrations where version = 20261230232000;
commit;
