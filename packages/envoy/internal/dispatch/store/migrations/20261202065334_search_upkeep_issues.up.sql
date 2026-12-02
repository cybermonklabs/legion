-- Record which issue text changed, without enqueueing or folding coverage in its write.
-- Keep the trigger lock on issues alone, and bound the wait as the kept coverage migration does.
set local lock_timeout = '500ms';

-- Issue text writers and the worker share a slot; take it before reading the current text.
create function public.search_upkeep_touch_issues(p_keys text[]) returns void
language sql volatile as $$
  select public.search_upkeep_touch_slots(array(
    select distinct pg_catalog.hashtext('issue:' || key) & 65535 from pg_catalog.unnest(p_keys) as k(key)
  ))
$$;

-- Read the title and newest primary version after the slots are taken. On a delete the key
-- still names the removed issue, but its text and version are gone.
create function public.search_upkeep_emit_issue_text(p_keys text[]) returns void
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
  if found then
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
end $$;

create function public.search_upkeep_issues_mark() returns trigger
language plpgsql as $$
declare
  v_keys text[];
begin
  if (select marking from public.search_upkeep_state where id) is not true then
    return null;
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(key) into v_keys from new_rows;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(key) into v_keys from old_rows;
  else
    v_keys := array[old.key, new.key];
  end if;
  perform public.search_upkeep_touch_issues(v_keys);
  perform public.search_upkeep_emit_issue_text(v_keys);
  return null;
end $$;

-- The source text, not an older queued or embedded text, decides the issue's class.
-- A null argument reads all issues; a key that no longer exists returns no row.
create function public.search_upkeep_issue_classes(p_keys text[])
returns table (key text, has_text boolean, matched boolean, model text, dead boolean, waited_since timestamptz)
language sql stable as $$
  select i.key, src.body ~ '[^[:space:]]',
         m.matched, case when m.matched then coalesce(e.model, '') else '' end,
         coalesce(q.dead, false), greatest(i.created_at, coalesce(q.pending_since, e.pending_since))
  from (
    select i.key, i.title, i.created_at from public.issues i where p_keys is null
    union all
    select i.key, i.title, i.created_at
    from (select distinct k.key from pg_catalog.unnest(p_keys) as k(key)) keys
    cross join lateral (
      select i.key, i.title, i.created_at from public.issues i where i.key = keys.key
      offset 0
    ) i
  ) i
  cross join lateral (
    select public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) as body
    offset 0
  ) src
  cross join lateral (
    select pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(src.body, 'UTF8')), 'hex') as hash
    offset 0
  ) h
  left join public.embeddings e on e.kind = 'issue' and e.id = i.key
  left join public.embedding_queue q on q.kind = 'issue' and q.id = i.key and q.content_hash = h.hash
  cross join lateral (
    select coalesce(e.embedding is not null and e.embedded_hash = h.hash, false) as matched
  ) m
$$;

-- TRUNCATE has no transition rows. Replace the affected groups' base in its transaction
-- and remove their numeric marks, which now describe a base that no longer exists. Keep issue
-- marks for the worker's text replay and leave the keyword worker's marks alone.
create function public.search_upkeep_truncated() returns trigger
language plpgsql as $$
begin
  if tg_nargs > 0 then
    update public.search_upkeep_counts set items = 0 where kind = any(tg_argv) and items <> 0;
    delete from public.search_upkeep_marks
    where source = any(array['count', 'window']) and kind = any(tg_argv);
  end if;
  if tg_table_name = 'embeddings' then
    truncate public.search_upkeep_window_ages;
    -- A queue-only window still has text and can be dead, but no vector is matched.
    insert into public.search_upkeep_counts as c (kind, model, matched, dead, items)
    select q.kind, '', false, q.dead, pg_catalog.count(*)
    from public.embedding_queue q where q.kind = any(tg_argv) and q.text_snapshot ~ '[^[:space:]]'
    group by q.kind, q.dead
    on conflict (kind, model, matched, dead) do update set items = excluded.items;
  end if;
  if tg_table_name in ('issues', 'artifacts', 'artifact_versions', 'embeddings') then
    delete from public.search_upkeep_issues;
    -- All tables in a cascading TRUNCATE are already empty when the AFTER triggers fire.
    insert into public.search_upkeep_issues (key, has_text, matched, model, dead, waited_since)
    select key, has_text, matched, model, dead, waited_since
    from public.search_upkeep_issue_classes(null) order by key;
    update public.search_upkeep_counts set items = 0 where kind = 'issue' and items <> 0;
    insert into public.search_upkeep_counts as c (kind, model, matched, dead, items)
    select 'issue', s.model, s.matched, s.dead, pg_catalog.count(*)
    from public.search_upkeep_issues s where s.has_text
    group by s.model, s.matched, s.dead
    on conflict (kind, model, matched, dead) do update set items = excluded.items;
  end if;
  return null;
end $$;

create trigger search_upkeep_issues_insert after insert on public.issues
  referencing new table as new_rows for each statement execute function public.search_upkeep_issues_mark();
create trigger search_upkeep_issues_delete after delete on public.issues
  referencing old table as old_rows for each statement execute function public.search_upkeep_issues_mark();
create trigger search_upkeep_issues_update after update of title, created_at on public.issues
  for each row when ((old.title, old.created_at) is distinct from (new.title, new.created_at))
  execute function public.search_upkeep_issues_mark();
create trigger search_upkeep_issues_truncate after truncate on public.issues
  for each statement execute function public.search_upkeep_truncated();
