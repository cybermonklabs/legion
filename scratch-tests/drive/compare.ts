import { sql } from "./rig";

// A message that #11493 made a comment of: its blocks came with no time and, where the sum no longer fits, with no text.
const moved = (id: string) => `exists (select from messages m where m.id = ${id})`;
const uuid = "'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'";

export async function linksDiff(ignoreOpen: boolean, ids?: string[], from: typeof sql = sql) {
  const list = `'{${(ids ?? []).join(",")}}'::uuid[]`;
  const only = (column: string) => (ids ? ` and ${column} = any(${list})` : "");
  const rows = await from.unsafe(`
    with b as materialized (
      select 'artifact' as fk, artifact_id as fid, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, node_kind, node_address from block_refs where kind <> 'decided_by'${only('artifact_id')}
      union all select 'comment', comment_id, block_id, kind, to_kind, to_id, created_at, null, source_seq, null, null from comment_block_refs where kind <> 'decided_by'${only('comment_id')}
      union all select 'ask', ask_id, block_id, kind, to_kind, to_id, created_at, null, source_seq, null, null from ask_block_refs where kind <> 'decided_by'${only('ask_id')}
      union all select 'message', message_id, block_id, kind, to_kind, to_id, created_at, null, source_seq, null, null from message_block_refs where kind <> 'decided_by'${only('message_id')}
    ), l as (
      select * from b
      union all
      select f.from_kind, f.from_id::uuid, '', 'mentions', f.to_kind, f.to_id, f.created_at, null, f.source_seq, null, null
      from (select * from refs where from_kind in ('artifact', 'comment', 'ask', 'message') and from_id ~ ${uuid}${ids ? ` and from_id = any(${list}::text[])` : ""}) f
      left join (select distinct fk, fid::text as fid, to_kind, to_id from b) k on k.fk = f.from_kind and k.fid = f.from_id and k.to_kind = f.to_kind and k.to_id = f.to_id
      where k.fk is null
    ), newest as (
      select distinct on (from_kind, from_id, kind, to_kind, to_id) from_kind, from_id, kind, to_kind, to_id, seq, at, legacy_source_seq, source_event
      from graph_tuples where to_kind <> 'value'${ids ? " and (from_kind, from_id) in (select node_kind, node_address from b where node_kind is not null)" : ""} order by from_kind, from_id, kind, to_kind, to_id, seq desc
    ), want as (
      select l.fk, l.fid, l.block_id, l.kind, l.to_kind, l.to_id, l.created_version,
        case when g.seq is null then l.created_at else g.at end as created_at,
        case when g.seq is null then l.source_seq else g.legacy_source_seq end as source_seq,
        nullif(case when g.seq is not null then g.source_event
          when e.id is null then l.source_seq
          when e.type = 'references.published' then coalesce((e.payload ->> 'version_event_id')::bigint, 0)
          else e.id end, 0) as source_event
      from l
      left join newest g on l.node_kind is not null and g.from_kind = l.node_kind and g.from_id = l.node_address and g.kind = l.kind and g.to_kind = l.to_kind and g.to_id = l.to_id
      left join events e on e.id = l.source_seq
    ), have as (
      select from_kind as fk, from_id as fid, block_id, kind, to_kind, to_id, created_version, created_at, source_seq, source_event from text_links where true${only('from_id')}
    ), differ as (
      select 'old only' as side, x.* from (select * from want except all select * from have) x
      union all
      select 'new only', x.* from (select * from have except all select * from want) x
    )
    select d.*, o.why, o.detail, (select count(*)::int from have) as rows_now from differ d
    left join table_copy_open o on o.copy = 'text_links' and o.kind = d.fk and o.id = d.fid::text
    where ${ignoreOpen ? "o.why is null" : "true"}`);
  if (ids) return { rows: 0, differ: rows as any[] };
  const [{ n }] = await sql`select count(*)::int as n from text_links`;
  return { rows: n as number, differ: rows as any[] };
}

export async function editionsDiff(ignoreOpen: boolean) {
  const open = (kind: string, id: string) =>
    ignoreOpen ? `not exists (select from table_copy_open o where o.copy = 'text_editions' and o.kind = '${kind}' and o.id = ${id}::text)` : "true";
  const found: any[] = [];
  const ask = async (what: string, query: string) => {
    for (const row of await sql.unsafe(query)) found.push({ what, ...row });
  };
  const words = `words as materialized (
      select e.*, coalesce(e.words, case when e.words_in = 'item' then c.body end, (select v.payload ->> 'body' from events v where v.id = e.words_event), later.words) as said
      from text_editions e join comments c on c.id = e.comment_id
      left join lateral (
        select coalesce(n.words, case when n.words_in = 'item' then c.body end, (select v.payload ->> 'body' from events v where v.id = n.words_event)) as words from text_editions n
        where n.comment_id = e.comment_id and n.place > e.place and n.words_in <> 'next' order by n.place limit 1
      ) later on e.words_in = 'next'
      where e.comment_id is not null and ${open("comment", "e.comment_id")})`;
  await ask("comment: the present row is not the state's", `
    select s.comment_id as id, s.revision, e.number, s.next_block, e.next_part, s.body_sha256 = e.text_sha256 as same_sum
    from comment_block_state s join comments c on c.id = s.comment_id
    left join text_editions e on e.comment_id = s.comment_id and e.words_in = 'item'
    where s.revision > 0 and s.owed_at is null and ${open("comment", "s.comment_id")}
      and (e.number, e.next_part, e.text_sha256) is distinct from (s.revision, s.next_block, s.body_sha256)`);
  await ask("comment: editions are not 1 to the present one", `
    select s.comment_id as id, s.revision, array_agg(e.number order by e.place) as numbers
    from comment_block_state s left join text_editions e on e.comment_id = s.comment_id and e.number is not null
    where s.revision > 0 and s.owed_at is null and ${open("comment", "s.comment_id")}
    group by 1, 2 having array_agg(e.number order by e.place) is distinct from array(select generate_series(1, s.revision))`);
  await ask("comment: a correction is not the earlier wording", `
    with ${words}
    select h.comment_id as id, h.id::text as correction, w.place, w.said = h.body as same_words, w.words_in
    from (select * from post_body_history h where h.comment_id is not null and ${open("comment", "h.comment_id")}
      and exists (select from comment_block_state s where s.comment_id = h.comment_id and s.revision > 0 and s.owed_at is null)) h
    full join (select * from words where correction_id is not null) w on w.comment_id = h.comment_id and w.correction_id = h.id
    where (w.said, w.replaced_by, w.replaced_at, w.text_sha256) is distinct from (h.body, h.edited_by, h.edited_at, encode(sha256(convert_to(h.body, 'UTF8')), 'hex'))`);
  await ask("comment: a part's place does not hold its text", `
    with ${words}
    select w.comment_id as id, w.number, p.id as part, p.at_from, p.at_to, t.revision, left(t.text, 60) as old_text,
      left(substr(w.said, p.at_from + 1, p.at_to - p.at_from), 60) as new_text, w.words_in
    from words w cross join lateral unnest(w.part_ids, w.part_changed, w.part_from, w.part_to) as p (id, changed, at_from, at_to)
    left join lateral (select t.revision, t.text from comment_block_texts t where t.comment_id = w.comment_id and t.block_id = p.id and t.revision <= w.number
      order by t.revision desc limit 1) t on true
    where w.number is not null and w.words_in <> 'lost' and not (t.text is null and exists (select from comments d where d.id = w.comment_id and d.deleted_at is not null))
      and not (t.revision is null and ${moved("w.comment_id")} and exists (select from comment_blocks b where b.comment_id = w.comment_id and b.block_id = p.id)) and (t.text is null or p.changed <> t.revision
      or replace(substr(w.said, p.at_from + 1, p.at_to - p.at_from), E'\\r\\n', E'\\n') is distinct from replace(t.text, E'\\r\\n', E'\\n'))`);
  await ask("comment: the parts of the present edition", `
    select e.comment_id as id, e.number, e.part_ids, old.ids, e.part_changed, old.changed from text_editions e
    cross join lateral (select coalesce(array_agg(b.block_id order by b.position), '{}') as ids, coalesce(array_agg(b.type order by b.position), '{}') as types, coalesce(array_agg(b.changed_revision order by b.position), '{}') as changed
      from comment_blocks b where b.comment_id = e.comment_id and b.position is not null) old
    where e.words_in = 'item' and e.comment_id is not null and ${open("comment", "e.comment_id")}
      and (select s.owed_at is null from comment_block_state s where s.comment_id = e.comment_id)
      and (e.part_ids, e.part_types, e.part_changed) is distinct from (old.ids, old.types, old.changed)`);
  await ask("comment: the parts of an earlier edition", `
    select e.comment_id as id, e.number, array(select unnest(e.part_ids) order by 1) as new_parts, old.parts as old_parts from text_editions e
    cross join lateral (select array_agg(x.block_id order by x.block_id) as parts from (
      select distinct on (t.block_id) t.block_id, t.text from comment_block_texts t where t.comment_id = e.comment_id and t.revision <= e.number order by t.block_id, t.revision desc) x where x.text is not null) old
    where e.comment_id is not null and e.number is not null and ${open("comment", "e.comment_id")} and exists (select from comments d where d.id = e.comment_id and d.deleted_at is null)
      and array(select u from unnest(e.part_ids) u where not (${moved("e.comment_id")} and not exists (select from comment_block_texts t where t.comment_id = e.comment_id and t.block_id = u and t.revision <= e.number)) order by 1) is distinct from coalesce(old.parts, '{}')`);
  for (const [what, kind, item, items] of [["comment", "comment", "comment_id", "comments"], ["question", "ask", "ask_id", "asks"]]) {
    const saved = kind === "comment" ? "coalesce(i.deleted_at, i.edited_at, i.created_at)" : "coalesce(i.edited_at, i.created_at)";
    await ask(`${what}: the time of an edition`, `
      select e.${item} as id, e.number, e.words_in, e.at, old.changed, ${saved} as saved, before.replaced_at from text_editions e join ${items} i on i.id = e.${item}
      cross join lateral (select max(greatest(case when b.changed_revision = e.number then b.changed_at end, case when t.first = e.number then b.made_at end, case when t.last = e.number and t.ended then b.removed_at end)) as changed
        from ${kind}_blocks b left join lateral (select min(t.revision) as first, max(t.revision) as last, (array_agg(t.text order by t.revision desc))[1] is null as ended from ${kind}_block_texts t where t.${item} = b.${item} and t.block_id = b.block_id) t on true where b.${item} = e.${item}) old
      left join lateral (select n.replaced_at from text_editions n where n.${item} = e.${item} and n.place < e.place and n.replaced_at is not null order by n.place desc limit 1) before on true
      where e.${item} is not null and e.number is not null and e.words_in <> 'lost' and ${open(kind, `e.${item}`)}
        and e.at is distinct from old.changed and not (e.at is null and old.changed is null and before.replaced_at is not null)${kind === "comment" ? ` and not (e.number = 1 and ${moved("e.comment_id")})` : ""}
        and not (old.changed is null and e.at is not null and (e.at = ${saved} or e.at = i.created_at or abs(extract(epoch from e.at - before.replaced_at)) < 2
          or exists (select from events v where v.payload ->> 'id' = e.${item}::text and abs(extract(epoch from coalesce((v.payload ->> 'edited_at')::timestamptz, v.created_at) - e.at)) < 0.001)))`);
    await ask(`${what}: the type of a part, or the edition that made it`, `
      select e.${item} as id, e.number, p.id as part, p.type, b.type as old_type, p.made, t.first as old_made, b.made_at from text_editions e
      cross join lateral unnest(e.part_ids, e.part_types, e.part_made) as p (id, type, made)
      left join ${kind}_blocks b on b.${item} = e.${item} and b.block_id = p.id
      left join lateral (select min(t.revision) as first from ${kind}_block_texts t where t.${item} = e.${item} and t.block_id = p.id) t on true
      where e.${item} is not null and ${open(kind, `e.${item}`)} and (p.type is distinct from b.type or p.made is distinct from case when b.made_at is null then 0 else t.first end)${kind === "comment" ? ` and not (p.type is not distinct from b.type and ${moved("e.comment_id")} and p.made in (1, t.first))` : ""}`);
  }
  await ask("question: the present row is not the state's", `
    select s.ask_id as id, s.revision, e.number, s.next_block, e.next_part
    from ask_block_state s left join text_editions e on e.ask_id = s.ask_id and e.words_in = 'item'
    where s.revision > 0 and ${open("ask", "s.ask_id")}
      and (e.number, e.next_part, e.text_sha256) is distinct from (s.revision, s.next_block, s.body_sha256)`);
  await ask("question: editions are not 1 to the present one", `
    select s.ask_id as id, s.revision, array_agg(e.number order by e.place) as numbers
    from ask_block_state s left join text_editions e on e.ask_id = s.ask_id where s.revision > 0 and ${open("ask", "s.ask_id")}
    group by 1, 2 having array_agg(e.number order by e.place) is distinct from array(select generate_series(1, s.revision))`);
  await ask("question: the words of a part", `
    select e.ask_id as id, e.number, e.words_in, p.id as part, p.type, old.text as old_text, new.text as new_text
    from text_editions e cross join lateral (select u.id, u.type, u.changed, u.step, row_number() over (partition by u.type order by u.step) as nth
      from unnest(e.part_ids, e.part_types, e.part_changed) with ordinality as u (id, type, changed, step)) p
    left join events v on v.id = e.words_event
    left join lateral (select t.revision, t.text from ask_block_texts t where t.ask_id = e.ask_id and t.block_id = p.id and t.revision <= e.number order by t.revision desc limit 1) old on true
    cross join lateral (select case e.words_in when 'here' then e.part_words[p.step] when 'event' then
      case p.type when 'question' then v.payload ->> 'question'
        when 'option' then (v.payload -> 'options' -> (p.nth - 1)::int ->> 'label') || coalesce(' — ' || nullif(v.payload -> 'options' -> (p.nth - 1)::int ->> 'description', ''), '')
        when 'answer' then concat_ws(' - ', nullif((select string_agg(l.s, ', ' order by l.n) from jsonb_array_elements_text(coalesce(v.payload -> 'answer' -> 'selected', '[]')) with ordinality as l (s, n)), ''), nullif(v.payload -> 'answer' ->> 'text', '')) end
      else (select b.text from ask_block_texts b where b.ask_id = e.ask_id and b.block_id = p.id order by b.revision desc limit 1) end as text) new
    where e.ask_id is not null and ${open("ask", "e.ask_id")}
      and (old.text is null or old.revision <> p.changed or replace(old.text, E'\\r\\n', E'\\n') is distinct from replace(new.text, E'\\r\\n', E'\\n'))`);
  await ask("question: the parts of an edition", `
    select e.ask_id as id, e.number, e.part_ids, old.parts from text_editions e
    cross join lateral (select array_agg(x.block_id order by x.block_id) as parts from (
      select distinct on (t.block_id) t.block_id, t.text from ask_block_texts t where t.ask_id = e.ask_id and t.revision <= e.number order by t.block_id, t.revision desc) x where x.text is not null) old
    where e.ask_id is not null and ${open("ask", "e.ask_id")} and array(select unnest(e.part_ids) order by 1) is distinct from coalesce(old.parts, '{}')`);
  await ask("a row of no text", `
    select coalesce(e.comment_id, e.ask_id) as id from text_editions e
    where not exists (select from comment_block_state s where s.comment_id = e.comment_id) and not exists (select from ask_block_state s where s.ask_id = e.ask_id)`);
  const [{ n }] = await sql`select count(*)::int as n from text_editions`;
  return { rows: n as number, differ: found };
}

export async function openRows() {
  return (await sql`select copy, kind, why, detail, count(*)::int as n from table_copy_open group by 1, 2, 3, 4 order by 1, 2, 3, 4`) as any[];
}
export async function copies() {
  return (await sql`select copy, copied_at, compare_started_at, compared_at, counts, place from table_copies where copy in ('text_links', 'text_editions') order by copy`) as any[];
}

// Each comment that was made of a message has the links that the message had, and its words as an edition.
export async function movedDiff() {
  const [count] = (await sql`select (select count(*)::int from messages) as messages, (select count(*)::int from messages m where not exists (select from comments c where c.id = m.id)) as no_comment,
    (select count(*)::int from comments c join messages m on m.id = c.id join comment_block_state s on s.comment_id = c.id where s.revision > 0) as indexed,
    (select count(*)::int from text_links l join messages m on m.id = l.from_id where l.from_kind = 'comment') as links, (select count(*)::int from text_editions e join messages m on m.id = e.comment_id) as editions,
    (select count(*)::int from text_editions e join messages m on m.id = e.comment_id cross join lateral unnest(e.part_ids) p where e.words_in <> 'lost' and not exists (select from comment_block_texts t where t.comment_id = e.comment_id and t.block_id = p)) as parts_without_text`) as any[];
  const links = (await sql`select m.id, r.block_id, r.to_kind, r.to_id from message_block_refs r join messages m on m.id = r.message_id and m.issue_key is not null join comments c on c.id = m.id
    where c.deleted_at is null and c.body = m.body and m.deleted_at is null and c.edited_at is not distinct from m.edited_at and r.kind <> 'decided_by'
      and not exists (select from message_block_state s where s.message_id = m.id and s.owed_at is not null)
      and not exists (select from text_links l where l.from_kind = 'comment' and l.from_id = m.id and l.block_id = r.block_id and l.kind = r.kind and l.to_id = r.to_id)`) as any[];
  const editions = (await sql`select c.id, s.revision, s.owed_at, e.number, e.text_sha256 from messages m join comments c on c.id = m.id left join comment_block_state s on s.comment_id = c.id
    left join text_editions e on e.comment_id = c.id and e.words_in = 'item'
    where s.comment_id is null or (s.owed_at is null and s.revision > 0 and (e.number is distinct from s.revision or e.text_sha256 is distinct from encode(sha256(convert_to(c.body, 'UTF8')), 'hex')))`) as any[];
  return { count, links, editions };
}
