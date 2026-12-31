-- The older upkeep ends where search_upkeep_switched holds its row. Without the row, the triggers
-- kept for the release before go on writing its queue shape and its counts. With it, each of them
-- returns at once, search_upkeep_kept_triggers_stand answers false, and the registration of an
-- older process no longer turns upkeep off. The old shape is stale from the first write after
-- that, so nothing may read it as current again: search_upkeep_state can be reset, the row cannot.
--
-- The triggers stay in place, because dropping or disabling one waits for every open write of its
-- table and holds back the writes behind it, on issues, artifacts, artifact_versions, embeddings
-- and components among others. Replacing the functions locks no table.
--
-- create or replace function takes a function's owner rights and settings away where the new text
-- does not name them. Nine of these functions run as their owner, so that what they write does not
-- depend on the rows that the writer may see. Each of the nine names both.
--
-- The row stays as it is found, also where search_upkeep_state has been reset since. That needs
-- every process from before search upkeep to be gone before the table exists, because the
-- registration of one turns marking off, and from here on no trigger writes the old shape in its
-- place. The lock on search_upkeep_state lets an activation or a registration that has written it
-- commit before the functions change.
--
-- An image rollback needs no schema change, but only to a build that reads a window's current text
-- from embedding_queue and that restores the text of a stored vector whose queue row it settles.
-- Every writer must already use the window repair before this migration deploys: an invocation
-- started under the original body can resume after the probe swap and miss that repair even if
-- the repair migration committed earlier in the same migrate run.
lock table public.search_upkeep_state in share row exclusive mode;
lock table public.comments in access exclusive mode;

create or replace function public.search_upkeep_kept_triggers_stand() returns boolean
language plpgsql stable as $$
begin
  return not public.search_upkeep_has_switched()
    and exists (select from pg_catalog.pg_trigger where tgrelid = 'public.issues'::pg_catalog.regclass
                and tgname = 'issues_embeddings_enqueue');
end $$;

-- The update needs both of its guards. A registration that waited for an activation's row still
-- reads search_upkeep_switched as it stood before the wait, and only activated_at is read again
-- from the row it waited for. Once activated_at is reset, only search_upkeep_switched still tells.
create or replace function public.search_upkeep_off() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if exists (select from public.server_process_search_upkeep s where s.instance = new.instance) then
    return null;
  end if;
  update public.search_upkeep_state
  set marking = false, activated_at = null, older_seen_at = pg_catalog.clock_timestamp()
  where id and activated_at is null and not public.search_upkeep_has_switched();
  return null;
end $$;

create or replace function public.embeddings_enqueue_issue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if public.search_upkeep_has_switched() then
    return new;
  end if;
  perform public.embeddings_enqueue('issue', new.key, public.issue_embedding_text(new.title, public.issue_embedding_spec(new.key)));
  return new;
end;
$$;

create or replace function public.embeddings_enqueue_issue_spec() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_key text;
  v_title text;
begin
  if public.search_upkeep_has_switched() then
    return new;
  end if;
  select i.key, i.title into v_key, v_title
  from public.artifacts a join public.issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from public.artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform public.embeddings_enqueue('issue', v_key, public.issue_embedding_text(v_title, public.issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;

create or replace function public.search_coverage_issues_refresh() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
  if public.search_upkeep_has_switched() then
    return null;
  end if;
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
