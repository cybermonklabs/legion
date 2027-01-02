-- 20270102050001_text_links_walk.up.sql — a text of any size gets into text_links.
--
-- A document can hold over 200,000 links. text_links_follow read all of them, and looked up the fact of each, before
-- it wrote its 5,000 rows. For such a document each call ran into the time limit of the job and copied nothing. Now
-- text_links_walk does a large text in parts. Each call reads the next 2,000 links in the order of a key and looks
-- up only their facts, so it takes the same time for a text of any size.
--
-- The walk has four steps, each from the first key to the last. It writes the links of the blocks, deletes the rows
-- of blocks that have no old row, writes the row of the whole text for each target that no block names, and deletes
-- those that are not wanted. The third step reads the rows of the first two, so the order matters. The mark of the
-- text in table_copy_open says where the next call begins. A save marks the text anew, and then the walk begins again.
--
-- Each statement finds the row of a key through the primary key, one key at a time. For any other join the planner
-- can take a nested loop over two lists of links, where it expects few. The constant named says how a row is found: its
-- two row comparisons and the concatenation leave no other index, whose first columns can name every link of the text.
-- The constant in_a_block names the target by equality and the text by two row comparisons. The planner takes a
-- comparison of rows for one of their first column alone, so the index that begins with the target wins.
-- A row of the tables of blocks is found as the first one in the order of the key. Sorts are off, so no plan can take
-- the other index that begins with the text.
--
-- A link that went away and came back has no position until the event of its save is known. Its newest fact is still
-- the one that took it back, so the row speaks for itself until then.
--
-- text_links calls each part of a text and each finding a block, and the old tables have three more names for them.
-- The address says which one it was, so a row is found in either place.
--
-- The setting dispatch.copy_mirrors says that a copy writes, and not a save. The triggers from text_links to the
-- old tables do nothing under it. An error of the function takes its value back with everything else.
--
-- text_links_follow keeps its name and its parameters, so a rollback is an image rollback.
set local lock_timeout = '500ms';

-- text_link_kind is the name of a target in text_links: each part of a text and each finding is a block there.
create function public.text_link_kind(old_kind text) returns text language sql immutable parallel safe
return case when old_kind in ('ask_block', 'comment_block', 'lens_block') then 'block' else old_kind end;

-- text_link_old_kind is the name of the same target in the five old tables and in the facts.
create function public.text_link_old_kind(kind text, id text) returns text language sql immutable parallel safe
return case when kind <> 'block' then kind when id like 'ask/%' then 'ask_block' when id like 'comment/%' then 'comment_block'
  when id like 'lens/%' then 'lens_block' else kind end;

create function public.text_links_walk(of_kind text, of_id uuid, of_place jsonb) returns jsonb
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set enable_nestloop = on set enable_seqscan = off set enable_sort = off set enable_incremental_sort = off set enable_hashjoin = off set enable_mergejoin = off as $$
declare
  most constant integer := 2000;
  steps constant text[] := array['blocks', 'blocks left over', 'whole text', 'whole text left over'];
  named constant text := 'r.from_kind = any(array[$1]) and r.from_id = any(array[$2]) and r.block_id = p.block_id
    and (r.kind, r.to_kind, r.to_id) >= (p.kind, p.to_kind, p.to_id) and (r.kind, r.to_kind, r.to_id) <= (p.kind, p.to_kind, p.to_id)
    and (r.to_id || '''') = p.to_id';
  in_a_block constant text := '
    select from public.text_links b
    where b.to_kind = p.to_kind and b.to_id collate "C" = p.to_id and (b.from_kind, b.from_id) >= ($1, $2) and (b.from_kind, b.from_id) <= ($1, $2)
      and b.block_id <> '''' offset 0';
  step text := coalesce(of_place ->> 'step', steps[1]);
  after text[] := coalesce((select array_agg(value order by position) from jsonb_array_elements_text(of_place -> 'after') with ordinality as key (value, position)),
    array['', '', '', '']);
  links text := case of_kind when 'artifact' then 'block_refs' else of_kind || '_block_refs' end;
  item text := of_kind || '_id';
  last text[];
begin
  if step in ('blocks', 'whole text') then
    execute format('
      with part as materialized (%s limit $4),
      want as materialized (
        select p.block_id, p.kind, p.to_kind, p.to_id, p.created_version,
          case when fact.seq is null then p.created_at else fact.at end as created_at,
          case when fact.seq is null then p.source_seq else fact.legacy_source_seq end as source_seq,
          nullif(case when fact.seq is null then coalesce((
              select case when e.type = ''references.published''
                          then coalesce((e.payload ->> ''version_event_id'')::bigint, 0) else e.id end
              from public.events e where e.id = p.source_seq), p.source_seq)
            else fact.source_event end, 0) as source_event
        from part p
        left join lateral (
          select g.seq, g.at, g.legacy_source_seq, g.source_event, g.asserted
          from public.graph_tuples g
          where g.from_kind = p.node_kind and g.from_id = p.node_address and g.kind = p.kind
            and g.to_kind = p.old_kind and g.to_id = p.to_id and g.to_kind <> ''value'' and g.kind <> ''delivered_to''
          order by g.seq desc limit 1
        ) fact on p.node_kind is not null and (fact.asserted or p.source_seq is not null)
        where p.block_id <> '''' or not exists (%s)
      ),
      differ as materialized (
        select p.*, h.created_at is not null as stands
        from want p left join lateral (
          select r.created_at, r.created_version, r.source_seq, r.source_event from public.text_links r where %s limit 1
        ) h on true
        where h.created_at is null or (h.created_at, h.created_version, h.source_seq, h.source_event)
          is distinct from (p.created_at, p.created_version, p.source_seq, p.source_event)
      ),
      changed as (
        update public.text_links r set
          created_at = p.created_at, created_version = p.created_version, source_seq = p.source_seq, source_event = p.source_event
        from differ p where p.stands and %s
      ),
      put as (
        insert into public.text_links
          (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, source_event)
        select $1, $2, d.block_id, d.kind, d.to_kind, d.to_id, d.created_at, d.created_version, d.source_seq, d.source_event
        from differ d where not d.stands
        on conflict (from_kind, from_id, block_id, kind, to_kind, to_id) do update set
          created_at = excluded.created_at, created_version = excluded.created_version,
          source_seq = excluded.source_seq, source_event = excluded.source_event
      )
      select array[p.block_id, p.old_kind, p.to_id, p.kind] from part p where p.place = $4',
      case when step = 'blocks' then format('
        select r.block_id, r.kind, public.text_link_kind(r.to_kind) as to_kind, r.to_kind as old_kind, r.to_id, r.created_at, r.source_seq, %s,
          row_number() over (order by r.block_id, r.to_kind, r.to_id, r.kind) as place
        from public.%I r
        where r.%I = $2 and r.kind <> ''decided_by'' and (r.block_id, r.to_kind, r.to_id, r.kind) > ($3[1], $3[2], $3[3], $3[4])
        order by r.block_id, r.to_kind, r.to_id, r.kind',
        case of_kind when 'artifact' then 'r.created_version, r.node_kind, r.node_address'
          else 'null::integer as created_version, null::text as node_kind, null::text as node_address' end, links, item)
      else '
        select '''' as block_id, ''mentions'' as kind, public.text_link_kind(f.to_kind) as to_kind, f.to_kind as old_kind, f.to_id, f.created_at, f.source_seq,
          null::integer as created_version, null::text as node_kind, null::text as node_address,
          row_number() over (order by f.to_kind, f.to_id) as place
        from public.refs f where f.from_kind = $1 and f.from_id = $2::text and (f.to_kind, f.to_id) > ($3[2], $3[3])
        order by f.to_kind, f.to_id' end, in_a_block, named, named)
      into last using of_kind, of_id, after, most;
  else
    execute format('
      with part as materialized (
        select h.block_id, h.kind, h.to_kind, public.text_link_old_kind(h.to_kind, h.to_id) as old_kind, h.to_id, row_number() over (order by h.block_id, h.kind, h.to_kind, h.to_id) as place
        from public.text_links h
        where h.from_kind = $1 and h.from_id = $2 and h.block_id %s and (h.block_id, h.kind, h.to_kind, h.to_id) > ($3[1], $3[4], $3[2], $3[3])
        order by h.block_id, h.kind, h.to_kind, h.to_id limit $4),
      gone as materialized (select p.* from part p where p.to_kind <> public.text_link_kind(p.to_kind) or %s),
      deleted as (delete from public.text_links r using gone p where %s)
      select array[p.block_id, p.to_kind, p.to_id, p.kind] from part p where p.place = $4',
      case when step = 'blocks left over' then '> ''''' else '= ''''' end,
      case when step = 'blocks left over' then format('not exists (select from public.%I o
          where (o.%I, o.block_id, o.to_kind, o.to_id, o.kind) >= ($2, p.block_id, p.old_kind, p.to_id, p.kind)
            and (o.%I, o.block_id, o.to_kind, o.to_id, o.kind) <= ($2, p.block_id, p.old_kind, p.to_id, p.kind)
            and o.kind <> ''decided_by'' order by o.%I, o.block_id, o.to_kind, o.to_id, o.kind limit 1 offset 0)', links, item, item, item)
      else format('not exists (select from public.refs o
          where (o.from_kind, o.from_id, o.to_kind, o.to_id) >= ($1, $2::text, p.old_kind, p.to_id)
            and (o.from_kind, o.from_id, o.to_kind, o.to_id) <= ($1, $2::text, p.old_kind, p.to_id) offset 0)
        or exists (%s)', in_a_block) end, named)
      into last using of_kind, of_id, after, most;
  end if;
  if last is not null then
    return jsonb_build_object('step', step, 'after', to_jsonb(last));
  end if;
  return jsonb_build_object('step', steps[array_position(steps, step) + 1]) where step <> steps[4];
end;
$$;

revoke execute on function public.text_links_walk(text, uuid, jsonb) from public;

create or replace function public.text_links_follow(of_kind text, of_id uuid, of_any_size boolean) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set enable_nestloop = off set enable_mergejoin = off set enable_seqscan = off as $$
declare
  mirrored constant text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
  place jsonb;
  refused_column text;
  refused_constraint text;
begin
  perform set_config('dispatch.copy_mirrors', 'on', true);
  if public.text_links_large(of_kind, of_id) then
    if of_any_size then
      place := public.text_links_walk(of_kind, of_id, (
        select substr(o.detail, 6)::jsonb from public.table_copy_open o
        where o.copy = 'text_links' and o.kind = of_kind and o.id = of_id::text and o.why = 'to_build' and o.detail like 'walk %'));
    end if;
    if not of_any_size or place is not null then
      insert into public.table_copy_open as held (copy, kind, id, why, detail)
      values ('text_links', of_kind, of_id::text, 'to_build', coalesce('walk ' || place::text, 'large'))
      on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
        where held.why <> 'differs';
      perform set_config('dispatch.copy_mirrors', mirrored, true);
      return of_any_size;
    end if;
  else
    with block_link as materialized (
      select r.block_id, r.kind, r.to_kind as old_kind, r.to_id, r.created_at, r.created_version, r.source_seq, r.node_kind, r.node_address
      from public.block_refs r
      where of_kind = 'artifact' and r.artifact_id = of_id and r.kind <> 'decided_by'
      union all
      select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
      from public.comment_block_refs r
      where of_kind = 'comment' and r.comment_id = of_id and r.kind <> 'decided_by'
      union all
      select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
      from public.ask_block_refs r
      where of_kind = 'ask' and r.ask_id = of_id and r.kind <> 'decided_by'
      union all
      select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
      from public.message_block_refs r
      where of_kind = 'message' and r.message_id = of_id and r.kind <> 'decided_by'
    ),
    link as (
      select b.block_id, b.kind, public.text_link_kind(b.old_kind) as to_kind, b.old_kind, b.to_id, b.created_at, b.created_version, b.source_seq, b.node_kind, b.node_address
      from block_link b
      union all
      select '', 'mentions', public.text_link_kind(f.to_kind), f.to_kind, f.to_id, f.created_at, null, f.source_seq, null, null
      from public.refs f
      where f.from_kind = of_kind and f.from_id = of_id::text
        and not exists (select from block_link b where b.old_kind = f.to_kind and b.to_id = f.to_id)
    ),
    want as materialized (
      select l.block_id, l.kind, l.to_kind, l.to_id, l.created_version,
        case when fact.seq is null then l.created_at else fact.at end as created_at,
        case when fact.seq is null then l.source_seq else fact.legacy_source_seq end as source_seq,
        nullif(case when fact.seq is null then coalesce((
            select case when e.type = 'references.published'
                        then coalesce((e.payload ->> 'version_event_id')::bigint, 0) else e.id end
            from public.events e where e.id = l.source_seq), l.source_seq)
          else fact.source_event end, 0) as source_event
      from link l
      left join lateral (
        select g.seq, g.at, g.legacy_source_seq, g.source_event, g.asserted
        from public.graph_tuples g
        where g.from_kind = l.node_kind and g.from_id = l.node_address and g.kind = l.kind
          and g.to_kind = l.old_kind and g.to_id = l.to_id and g.to_kind <> 'value' and g.kind <> 'delivered_to'
        order by g.seq desc limit 1
      ) fact on l.node_kind is not null and (fact.asserted or l.source_seq is not null)
    ),
    gone as (
      delete from public.text_links held
      where held.from_kind = of_kind and held.from_id = of_id
        and not exists (select from want w where w.block_id = held.block_id and w.kind = held.kind
          and w.to_kind = held.to_kind and w.to_id = held.to_id)
    ),
    differ as materialized (
      select w.block_id, w.kind, w.to_kind, w.to_id, w.created_at, w.created_version, w.source_seq, w.source_event, h.from_id is not null as stands
      from want w
      left join public.text_links h on h.from_kind = of_kind and h.from_id = of_id
        and h.block_id = w.block_id and h.kind = w.kind and h.to_kind = w.to_kind and h.to_id = w.to_id
      where h.from_id is null or (h.created_at, h.created_version, h.source_seq, h.source_event)
        is distinct from (w.created_at, w.created_version, w.source_seq, w.source_event)
    ),
    changed as (
      update public.text_links held set
        created_at = d.created_at, created_version = d.created_version, source_seq = d.source_seq, source_event = d.source_event
      from differ d
      where d.stands and held.from_kind = of_kind and held.from_id = of_id and held.block_id = d.block_id and held.kind = d.kind
        and held.to_kind = d.to_kind and held.to_id = d.to_id
    )
    insert into public.text_links
      (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, source_event)
    select of_kind, of_id, d.block_id, d.kind, d.to_kind, d.to_id, d.created_at, d.created_version, d.source_seq, d.source_event
    from differ d where not d.stands
    on conflict (from_kind, from_id, block_id, kind, to_kind, to_id) do update set
      created_at = excluded.created_at, created_version = excluded.created_version,
      source_seq = excluded.source_seq, source_event = excluded.source_event;
  end if;
  delete from public.table_copy_open o
  where o.copy = 'text_links' and o.kind = of_kind and o.id = of_id::text and o.why <> 'differs';
  perform set_config('dispatch.copy_mirrors', mirrored, true);
  return false;
exception when others then
  if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then
    raise;
  end if;
  get stacked diagnostics refused_column = column_name, refused_constraint = constraint_name;
  insert into public.table_copy_open as held (copy, kind, id, why, detail)
  values ('text_links', of_kind, of_id::text, 'failed',
    concat_ws(' ', sqlstate, nullif(refused_column, ''), nullif(refused_constraint, '')))
  on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
    where held.why <> 'differs';
  return false;
end;
$$;
