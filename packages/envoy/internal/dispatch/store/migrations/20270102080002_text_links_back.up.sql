-- 20270102080002_text_links_back.up.sql — the four old tables of links and the facts follow each write of text_links.
--
-- From this release on a save writes the links of a text into text_links alone. The release before reads the old
-- tables and the facts of the graph, beside this one in the roll and alone after a rollback. So text_links_back
-- writes what a save changed there too.
--
-- It runs at the end of each statement and takes only the rows that the statement wrote, so a save of one link costs
-- the same in a text of any size. It leaves no text open in table_copy_open: the job would then build text_links
-- from the old tables and undo the save.
--
-- A row of block_refs names its node once its link has a position, which is at its insert or at the stamp behind it,
-- and gets its fact with it. Until then the release before reads the row itself. A document that records no event, as
-- one of a session, leaves its links so. A node that a row has stays, because the delete needs it to end the fact.
-- The fact has the author of the version and the event of the link. A link that goes away takes its fact
-- back at the time of the newest version. Such a retraction names no event, because the statement does not know that
-- of its save. A link whose node is too long for an index, or does not stand yet, names no node and has no fact.
--
-- A shaped link of a block hangs on the question that the block asks. The question outlives the turn of its block into
-- a decision, and then the link hangs on the block. A save that turns the block deletes the link and adds it again.
--
-- refs holds one row for each target of a text, and of a question only those of the question itself. The row of the
-- whole text gives it its time and position. For any other target the first row stays, and only a missing position
-- is filled in. The passage stays empty, and the release before cuts it in its own pass.
--
-- Both directions stand side by side, and a write of one must not start the other. The triggers of text_links do
-- nothing while the setting dispatch.copy_mirrors is on, which text_links_follow sets for its writes. text_links_back
-- names its texts in dispatch.text_links_queued, so the triggers of the old tables queue no follow for them. The
-- functions that owe a text another index (refs_forms_owe_deleted_* and the like) act on what a server wrote
-- there, so they do nothing under dispatch.copy_mirrors either.
--
-- text_links calls each part of a text and each finding a block. The old tables and the facts keep the three names of
-- the release before, which text_link_old_kind takes from the address.
--
-- PostgreSQL keeps the plan that a session made for its first call, and that call may have had one row. So the
-- function joins by nested loops alone, each of which looks up one key in an index, and it brings no two lists of
-- links together. A comparison of rows names the whole key of one index, so that no plan can take another one, whose
-- first columns find every link of the text or every link to its target. The planner takes such a comparison for one of
-- the first column alone. Where an index can answer without the table, as for a link of the text to the same target, the
-- target is named by equality, because a scan of a whole index would look as good. The tables of blocks have a second
-- index that begins with the text, so there the first row in the order of the key is asked for. That index cannot give
-- it without a sort, and sorts are off. Every writer of a text holds its lock, so the place of that row does not
-- change before the delete. An exists behind an or ends in offset 0, because without it PostgreSQL can read the
-- whole table once into a hash, and would do so in each later call of the session.
--
-- A trigger with transition tables takes no list of columns. An update of the keys alone ends in the first query, and
-- writes nothing.
--
-- The triggers do not fire in a session with session_replication_role = replica, as those of the old tables do. A
-- restore loads the old tables too, and their rows would stand twice.
--
-- The release before writes the old tables as it did, so a rollback is an image rollback.
set local lock_timeout = '500ms';

do $guards$
declare
  definition text;
begin
  for definition in
    select pg_catalog.pg_get_functiondef(p.oid) from pg_catalog.pg_proc p
    where p.pronamespace = 'public'::regnamespace and p.proname ~ '^refs_forms_owe_deleted|^refs_decisions_forms_owe_inserted_'
  loop
    execute replace(definition, E'\nbegin\n', E'\nbegin\n  if current_setting(''dispatch.copy_mirrors'', true) = ''on'' then\n    return null;\n  end if;\n');
  end loop;
end
$guards$;

create function public.text_links_back() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off set enable_sort = off set enable_incremental_sort = off set enable_hashjoin = off set enable_mergejoin = off as $$
declare
  mirrored constant text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
  queued constant text := coalesce(current_setting('dispatch.text_links_queued', true), '');
  most_bytes constant integer := 1024;
  texts text;
  of_kind text;
begin
  if tg_op = 'UPDATE' then
    if not exists (
      select f.from_kind, f.from_id, f.block_id, f.kind, f.to_kind, f.to_id, f.created_at, f.created_version, f.source_seq, f.source_event from fresh f
      except
      select g.from_kind, g.from_id, g.block_id, g.kind, g.to_kind, g.to_id, g.created_at, g.created_version, g.source_seq, g.source_event from gone g
    ) then
      return null;
    end if;
    select string_agg(distinct ',' || f.from_kind || ' ' || f.from_id || ',', '') into texts from fresh f;
  elsif tg_op = 'INSERT' then
    select string_agg(distinct ',' || f.from_kind || ' ' || f.from_id || ',', '') into texts from fresh f;
  else
    select string_agg(distinct ',' || g.from_kind || ' ' || g.from_id || ',', '') into texts from gone g;
  end if;
  if texts is null then
    return null;
  end if;
  perform set_config('dispatch.copy_mirrors', 'on', true), set_config('dispatch.text_links_queued', queued || texts, true);

  if tg_op = 'DELETE' then
    with taken as (
      delete from public.block_refs r using gone g
      cross join lateral (
        select k.ctid as place from public.block_refs k
        where (k.artifact_id, k.block_id, k.to_kind, k.to_id, k.kind) >= (g.from_id, g.block_id, public.text_link_old_kind(g.to_kind, g.to_id), g.to_id, g.kind)
          and (k.artifact_id, k.block_id, k.to_kind, k.to_id, k.kind) <= (g.from_id, g.block_id, public.text_link_old_kind(g.to_kind, g.to_id), g.to_id, g.kind)
        order by k.artifact_id, k.block_id, k.to_kind, k.to_id, k.kind limit 1
      ) k
      where g.from_kind = 'artifact' and g.block_id <> '' and r.ctid = k.place
      returning r.artifact_id, r.node_kind, r.node_address, r.kind, r.to_kind, r.to_id
    ),
    version as materialized (
      select d.artifact_id, v.created_at, v.authors -> 0 as author
      from (select distinct t.artifact_id from taken t) d
      cross join lateral (
        select v.created_at, v.authors from public.artifact_versions v where v.artifact_id = d.artifact_id order by v.number desc limit 1
      ) v
    )
    insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
    select t.node_kind, t.node_address, t.kind, t.to_kind, t.to_id, v.created_at, v.author, 0, false
    from taken t join version v using (artifact_id)
    cross join lateral (
      select g.asserted from public.graph_tuples g
      where g.from_kind = t.node_kind and g.from_id = t.node_address and g.kind = t.kind and g.to_kind = t.to_kind and g.to_id = t.to_id
        and g.to_kind <> 'value' and g.kind <> 'delivered_to'
      order by g.seq desc limit 1
    ) newest
    where newest.asserted;

    foreach of_kind in array array['comment', 'ask'] loop
      if strpos(texts, ',' || of_kind || ' ') > 0 then
        execute format('
          delete from public.%1$I r using gone g
          cross join lateral (
            select k.ctid as place from public.%1$I k
            where (k.%2$I, k.block_id, k.to_kind, k.to_id, k.kind) >= (g.from_id, g.block_id, public.text_link_old_kind(g.to_kind, g.to_id), g.to_id, g.kind)
              and (k.%2$I, k.block_id, k.to_kind, k.to_id, k.kind) <= (g.from_id, g.block_id, public.text_link_old_kind(g.to_kind, g.to_id), g.to_id, g.kind)
            order by k.%2$I, k.block_id, k.to_kind, k.to_id, k.kind limit 1
          ) k
          where g.from_kind = %3$L and g.block_id <> '''' and r.ctid = k.place',
          of_kind || '_block_refs', of_kind || '_id', of_kind);
      end if;
    end loop;

    delete from public.refs r using (select distinct g.from_kind, g.from_id, g.to_kind, public.text_link_old_kind(g.to_kind, g.to_id) as old_kind, g.to_id from gone g) g
    cross join lateral (
      select k.ctid as place from public.refs k
      where (k.from_kind, k.from_id, k.to_kind, k.to_id) >= (g.from_kind, g.from_id::text, g.old_kind, g.to_id)
        and (k.from_kind, k.from_id, k.to_kind, k.to_id) <= (g.from_kind, g.from_id::text, g.old_kind, g.to_id)
      order by k.from_kind, k.from_id, k.to_kind, k.to_id limit 1
    ) k
    where r.ctid = k.place
      and not exists (
        select from public.text_links t
        where t.to_kind = g.to_kind and t.to_id collate "C" = g.to_id
          and (t.from_kind, t.from_id) >= (g.from_kind, g.from_id) and (t.from_kind, t.from_id) <= (g.from_kind, g.from_id)
          and (t.from_kind <> 'ask' or t.block_id = '' or exists (
            select from public.ask_blocks q where q.ask_id = t.from_id and q.block_id = t.block_id and q.type = 'question' offset 0))
        offset 0);
  else
    with named as materialized (
      select s.from_id, s.block_id, s.kind, l.to_kind, l.to_id, l.created_at, s.created_version, l.source_seq, l.source_event, v.author,
        a.ref_key || '#' || s.block_id as from_node,
        case when octet_length(l.to_id) <= most_bytes and l.source_seq is not null then n.kind end as node_kind,
        case when octet_length(l.to_id) <= most_bytes and l.source_seq is not null then n.id end as node_address
      from (
        select f.from_id, f.block_id, f.kind, f.created_version, array_agg(public.text_link_old_kind(f.to_kind, f.to_id)) as to_kinds, array_agg(f.to_id) as to_ids,
          array_agg(f.created_at) as created_ats, array_agg(f.source_seq) as source_seqs, array_agg(f.source_event) as source_events
        from fresh f where f.from_kind = 'artifact' and f.block_id <> ''
        group by f.from_id, f.block_id, f.kind, f.created_version
      ) s
      cross join lateral (select a.ref_key from public.artifacts a where a.id = s.from_id limit 1) a
      left join lateral (
        select k.id::text as id from public.asks k
        where k.block_artifact_id = s.from_id and public.block_id_key(k.block_id) = public.block_id_key(s.block_id)
          and not exists (
            select from public.graph_nodes d
            where d.kind = 'block' and d.id = a.ref_key || '#' || s.block_id and d.supertag = 'decision' and d.state <> 'gone')
          and not exists (
            select from public.document_blocks d
            where octet_length(a.ref_key || '#' || s.block_id) > most_bytes and d.node_id = a.ref_key || '#' || s.block_id and d.type = 'decision')
        limit 1
      ) asked on s.kind = 'shaped'
      left join lateral (
        select g.kind, g.id from public.graph_nodes g
        where g.kind = case when asked.id is null then 'block' else 'ask' end and g.id = coalesce(asked.id, a.ref_key || '#' || s.block_id)
          and octet_length(g.id) <= most_bytes
        limit 1
      ) n on true
      left join lateral (
        select v.authors -> 0 as author from public.artifact_versions v
        where v.artifact_id = s.from_id order by v.number = s.created_version desc, v.number desc limit 1
      ) v on true
      cross join lateral unnest(s.to_kinds, s.to_ids, s.created_ats, s.source_seqs, s.source_events)
        as l (to_kind, to_id, created_at, source_seq, source_event)
    ),
    put as (
      insert into public.block_refs as held
        (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, created_at, source_seq)
      select n.from_id, n.block_id, n.from_node, n.node_kind, n.node_address, n.to_kind, n.to_id, n.kind, n.created_version, n.created_at, n.source_seq
      from named n
      on conflict (artifact_id, block_id, to_kind, to_id, kind) do update set
        node_kind = coalesce(excluded.node_kind, held.node_kind), node_address = coalesce(excluded.node_address, held.node_address),
        created_at = excluded.created_at, source_seq = excluded.source_seq
      where (held.node_kind, held.node_address, held.created_at, held.source_seq) is distinct from
        (coalesce(excluded.node_kind, held.node_kind), coalesce(excluded.node_address, held.node_address), excluded.created_at, excluded.source_seq)
    )
    insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq)
    select n.node_kind, n.node_address, n.kind, n.to_kind, n.to_id, n.created_at, n.author, coalesce(n.source_event, 0), n.source_seq
    from named n
    where n.node_kind is not null
    on conflict do nothing;

    foreach of_kind in array array['comment', 'ask'] loop
      if strpos(texts, ',' || of_kind || ' ') > 0 then
        execute format('
          insert into public.%I as held (%I, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
          select f.from_id, f.block_id, f.from_kind || ''/'' || f.from_id || ''#'' || f.block_id, public.text_link_old_kind(f.to_kind, f.to_id), f.to_id, f.kind, f.created_at, f.source_seq
          from fresh f where f.from_kind = %L and f.block_id <> ''''
          on conflict (%I, block_id, to_kind, to_id, kind) do update set created_at = excluded.created_at, source_seq = excluded.source_seq
          where (held.created_at, held.source_seq) is distinct from (excluded.created_at, excluded.source_seq)',
          of_kind || '_block_refs', of_kind || '_id', of_kind, of_kind || '_id');
      end if;
    end loop;

    insert into public.refs as held (from_kind, from_id, to_kind, to_id, created_at, source_seq)
    select f.from_kind, f.from_id::text, public.text_link_old_kind(f.to_kind, f.to_id), f.to_id, f.created_at, f.source_seq from fresh f where f.block_id = ''
    on conflict (from_kind, from_id, to_kind, to_id) do update set created_at = excluded.created_at, source_seq = excluded.source_seq
    where (held.created_at, held.source_seq) is distinct from (excluded.created_at, excluded.source_seq);
    insert into public.refs as held (from_kind, from_id, to_kind, to_id, created_at, source_seq)
    select f.from_kind, f.from_id::text, public.text_link_old_kind(f.to_kind, f.to_id), f.to_id, min(f.created_at), min(f.source_seq) from fresh f
    where f.block_id <> '' and (f.from_kind <> 'ask' or exists (
      select from public.ask_blocks q where q.ask_id = f.from_id and q.block_id = f.block_id and q.type = 'question' offset 0))
    group by f.from_kind, f.from_id, f.to_kind, f.to_id
    on conflict (from_kind, from_id, to_kind, to_id) do update set source_seq = excluded.source_seq
    where held.source_seq is null and excluded.source_seq is not null;
  end if;

  perform set_config('dispatch.copy_mirrors', mirrored, true), set_config('dispatch.text_links_queued', queued, true);
  return null;
end;
$$;
revoke execute on function public.text_links_back() from public;
create trigger text_links_back_insert after insert on public.text_links
  referencing new table as fresh for each statement
  when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on') execute function public.text_links_back();
create trigger text_links_back_update after update on public.text_links
  referencing old table as gone new table as fresh for each statement
  when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on') execute function public.text_links_back();
create trigger text_links_back_delete after delete on public.text_links
  referencing old table as gone for each statement
  when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on') execute function public.text_links_back();
