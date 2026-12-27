drop trigger graph_nodes_hydration_truncate on public.graph_nodes;
drop trigger artifacts_hydration_truncate on public.artifacts;
drop trigger asks_hydration_truncate on public.asks;
drop trigger message_blocks_hydration_truncate on public.message_blocks;
drop trigger messages_hydration_truncate on public.messages;
drop trigger comments_hydration_truncate on public.comments;
drop trigger graph_nodes_hydration_collect_update on public.graph_nodes;
drop trigger graph_nodes_hydration_collect_delete on public.graph_nodes;
drop trigger graph_nodes_hydration_collect_insert on public.graph_nodes;
drop trigger artifacts_hydration_collect on public.artifacts;
drop trigger messages_hydration_collect on public.messages;
drop trigger message_blocks_hydration_collect on public.message_blocks;
drop trigger asks_hydration_collect on public.asks;
drop trigger comment_deliveries_hydration_collect on public.comment_deliveries;
drop trigger comment_mentions_hydration_collect on public.comment_mentions;
drop trigger comments_hydration_collect on public.comments;

create or replace function public.comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql as $$
declare
  raised bigint;
begin
  if mark_issue_key is not null then
    insert into public.comment_watermarks as w (issue_key, seq)
      values (mark_issue_key, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0) + 1)
      on conflict (issue_key) where issue_key is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (issue_key, comment_id, seq) values (mark_issue_key, mark_comment_id, raised)
      on conflict (issue_key, comment_id) where issue_key is not null
      do update set seq = excluded.seq;
  elsif mark_artifact_id is not null then
    insert into public.comment_watermarks as w (artifact_id, seq)
      values (mark_artifact_id, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0) + 1)
      on conflict (artifact_id) where artifact_id is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (artifact_id, comment_id, seq) values (mark_artifact_id, mark_comment_id, raised)
      on conflict (artifact_id, comment_id) where artifact_id is not null
      do update set seq = excluded.seq;
  end if;
end $$;

create or replace function public.comment_list_mark_scope(seeds uuid[]) returns void
language plpgsql as $$
declare
  reached record;
begin
  for reached in
    with recursive moved (id) as (
      select c.id from public.comments c where c.id = any(seeds)
      union
      select below.id from moved
      cross join lateral (
        select c.id from public.comments c where c.reply_to = moved.id
        union all
        select c.id from public.comments c
        where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = moved.id
      ) below
    )
    select c.issue_key, c.artifact_id, c.id
    from moved join public.comments c on c.id = moved.id
    order by c.issue_key, c.artifact_id, c.id
  loop
    perform public.comment_list_mark(reached.issue_key, reached.artifact_id, reached.id);
  end loop;
end $$;

create or replace function public.comments_watermark() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end $$;

create or replace function public.comment_side_table_watermark() returns trigger language plpgsql as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select c.issue_key, c.artifact_id from public.comments c where c.id = written_comment loop
      perform public.comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end $$;

create or replace function public.comments_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.reply_to is not distinct from new.reply_to
      and old.ask_id is not distinct from new.ask_id and old.artifact_id is not distinct from new.artifact_id
      and old.issue_key is not distinct from new.issue_key
      and (old.anchor ->> 'artifact_id') is not distinct from (new.anchor ->> 'artifact_id') then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create or replace function public.asks_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.block_artifact_id is not distinct from new.block_artifact_id
      and old.artifact_id is not distinct from new.artifact_id and old.issue_key is not distinct from new.issue_key
      and (old.anchor ->> 'artifact_id') is not distinct from (new.anchor ->> 'artifact_id') then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create or replace function public.messages_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.issue_key is not distinct from new.issue_key then
    return null;
  end if;
  perform public.comment_list_mark_below(array[old.id, new.id]);
  return null;
end $$;

create or replace function public.artifacts_scope_marks() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and old.id = new.id and old.ref_key is not distinct from new.ref_key
      and old.issue_key is not distinct from new.issue_key and old.is_primary is not distinct from new.is_primary then
    return null;
  end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark_document(old.id, case when old.is_primary then old.issue_key end);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark_document(new.id, case when new.is_primary then new.issue_key end);
  end if;
  return null;
end $$;

create or replace function public.graph_nodes_scope_marks() returns trigger language plpgsql as $$
declare
  node record;
  item uuid;
  document record;
begin
  for node in select v.kind, v.id from (values (old.kind, old.id), (new.kind, new.id)) as v(kind, id) where v.kind is not null loop
    if node.kind = 'artifact' then
      for document in select a.id, a.issue_key, a.is_primary from public.artifacts a where a.ref_key = node.id loop
        perform public.comment_list_mark_document(document.id, case when document.is_primary then document.issue_key end);
      end loop;
      continue;
    end if;
    item := case when pg_catalog.pg_input_is_valid(node.id, 'uuid') then node.id::uuid end;
    if node.kind = 'comment' then
      perform public.comment_list_mark_scope(array[item]);
    else
      perform public.comment_list_mark_below(array[item]);
    end if;
  end loop;
  return null;
end $$;

drop function public.comment_hydration_collect();
drop function public.comment_hydration_reach(text,text,text);
drop function public.comment_hydration_change(text,boolean);
drop function public.comment_hydration_settle();
drop function public.comment_hydration_refresh();
drop function public.comment_scope_walk(uuid[]);
drop function public.comment_scope_own(uuid);
drop function public.comment_hydration_guard();
drop function public.comment_hydration_acquire(boolean);
drop function public.comment_hydration_discover(boolean);
drop function public.comment_hydration_quote_dependencies(uuid);
drop function public.comment_hydration_expand_marks();
drop function public.comment_hydration_schedule();
drop function public.comment_hydration_tables_ready();
drop function public.comment_list_mark_raw(text,uuid,uuid);
drop function public.comment_scope_status_projects(text);
drop function public.comment_scope_author(jsonb);
drop function public.comment_scope_uuid(text);
drop table public.comment_scope_dependencies;
drop table public.comment_scope_facts;
