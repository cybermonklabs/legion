import { check, say, type Server, sql } from "./rig";

const most = Number(process.env.ORACLE_TEXTS ?? "150");
const micro = (time: string) => new Date(time).getTime() + (time.match(/\.\d{3}(\d+)/)?.[1] ?? "").padEnd(3, "0").slice(0, 3);
const ref = (path: string) => encodeURIComponent(path);

export async function oracle(when: string, base: Server, head: Server | undefined) {
  const texts = (await sql`
    select * from (
      select 'comment' as kind, c.id, 'dispatch://' || coalesce(c.issue_key, a.issue_key, a.project_key || '') || case when c.issue_key is null and a.id is not null then '/artifact/' || a.slug else '' end || '/comment/' || c.id as ref, c.deleted_at is not null as gone
        from comments c left join artifacts a on a.id = c.artifact_id
      union all select 'ask', k.id, 'dispatch://' || coalesce(k.issue_key, a.issue_key, a.project_key) || case when k.issue_key is null then '/artifact/' || a.slug else '' end || '/ask/' || k.id, false from asks k left join artifacts a on a.id = k.artifact_id
      union all select 'message', m.id, 'dispatch://' || m.issue_key || '/message/' || m.id, m.deleted_at is not null from messages m where m.issue_key is not null and ${!process.env.OLD}
      union all select 'artifact', a.id, 'dispatch://' || coalesce(a.issue_key, a.project_key) || '/artifact/' || a.slug, false from artifacts a where a.slug is not null and a.kind = 'doc'
    ) t where t.ref is not null and not exists (select from table_copy_open o where o.kind = t.kind and o.id = t.id::text) order by md5(t.id::text || ${when}) limit ${most}`) as any[];
  const unequal: any[] = [];
  let edges = 0;
  let parts = 0;
  let wordings = 0;
  let unread = 0;
  let lost = 0;
  const turn = async (text: any) => {
    const answer = await base.call("GET", `/api/v1/references?kind=mentions&from=${ref(text.ref)}`);
    if (answer.status !== 200) {
      unread++;
      if (!text.gone) unequal.push({ ref: text.ref, status: answer.status, said: answer.text.slice(0, 200) });
      return;
    }
    if (head) {
      const same = await head.call("GET", `/api/v1/references?kind=mentions&from=${ref(text.ref)}`);
      if (same.text !== answer.text) unequal.push({ ref: text.ref, what: "the two builds answer apart" });
    }
    const rows = (await sql`select block_id, to_kind, to_id, to_char(created_at at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') as at, source_seq::text as seq,
        case when to_kind = 'comment_block' then exists (select from comment_blocks b where 'comment/' || b.comment_id || '#' || b.block_id = to_id and b.position is not null)
          when to_kind = 'ask_block' then exists (select from ask_blocks b where 'ask/' || b.ask_id || '#' || b.block_id = to_id and b.position is not null) else true end as stands
      from text_links where from_kind = ${text.kind} and from_id = ${text.id}::uuid and kind = 'mentions'`) as any[];
    const have = new Map(rows.map((row) => [`${row.block_id} ${row.to_kind} ${row.to_id}`, `${micro(row.at)} ${row.seq}`]));
    const gone = new Set(rows.filter(({ stands }) => !stands).map((row) => `${row.block_id} ${row.to_kind} ${row.to_id}`));
    const seen = new Set<string>();
    for (const edge of (answer.json.edges as any[]).filter(({ direction }) => direction === "out")) {
      edges++;
      const block = edge.block?.block_id ?? "";
      const to = edge.node.kind === "artifact" ? String(edge.node.ref).replace("dispatch://", "").replace("/artifact/", "/") : edge.node.id;
      const key = `${block} ${edge.node.kind} ${to}`;
      const found = [key, `${block} ${to.split("/")[0]}_block ${to.replace(/^[^/]*\//, "")}`, `${block} ${to.split("/")[0]}_block ${to}`, `${block} block ${to}`].find((name) => have.has(name));
      if (!found) unequal.push({ ref: text.ref, lacks: key, holds: [...have.keys()].slice(0, 6) });
      else {
        seen.add(found);
        if (have.get(found) !== `${micro(edge.created_at)} ${edge.source_seq}`) unequal.push({ ref: text.ref, key, table: have.get(found), answer: `${micro(edge.created_at)} ${edge.source_seq}` });
      }
    }
    for (const key of have.keys()) if (!seen.has(key) && !gone.has(key) && !/gone-|GONE|NOWHERE/.test(key)) unequal.push({ ref: text.ref, more: key, edges: answer.json.edges.length });
    if (text.kind !== "comment" && text.kind !== "ask") return;
    const own = (await sql`
      select e.number, e.words_in, e.part_ids, e.part_words, e.part_from, e.part_to, e.correction_id::text as correction, e.replaced_at,
        coalesce(e.words, case when e.words_in = 'item' then c.body end, case when e.comment_id is not null then v.payload ->> 'body' end, later.words) as said, v.payload as event, e.place
      from text_editions e left join comments c on c.id = e.comment_id left join events v on v.id = e.words_event
      left join lateral (select coalesce(n.words, case when n.words_in = 'item' then c.body end, (select w.payload ->> 'body' from events w where w.id = n.words_event)) as words from text_editions n
        where n.comment_id = e.comment_id and n.place > e.place and n.words_in <> 'next' order by n.place limit 1) later on e.words_in = 'next'
      where (${text.kind} = 'comment' and e.comment_id = ${text.id}::uuid) or (${text.kind} = 'ask' and e.ask_id = ${text.id}::uuid) order by e.place`) as any[];
    if (text.kind === "comment") {
      const history = await base.call("GET", `/api/v1/comments/${text.id}/history`);
      const former = (history.json?.entries ?? []) as any[];
      const mine = own.filter(({ correction }) => correction);
      wordings += former.length;
      if (history.status !== 200 || former.length !== mine.length) unequal.push({ ref: text.ref, history: former.length, rows: mine.length, status: history.status });
      const key = (said: string) => said;
      const left = former.map((entry) => key(entry.body)).sort();
      const right = mine.map((row) => key(row.said)).sort();
      if (text.gone) {
        if (left.some((said) => said !== "")) unequal.push({ ref: text.ref, what: "a deleted comment shows its words" });
        return;
      }
      if (JSON.stringify(left) !== JSON.stringify(right)) unequal.push({ ref: text.ref, what: "earlier wordings", answer: left.slice(0, 2), table: right.slice(0, 2) });
    }
    for (const edition of own.filter(({ number }) => number).slice(-6)) {
      for (const [step, part] of (edition.part_ids as string[]).entries()) {
        if (step > 4) break;
        if (edition.words_in === "lost") {
          lost++;
          continue;
        }
        const pin = await base.call("GET", `/api/v1/references?view=node&to=${ref(`${text.ref}#b-${part}@v${edition.number}`)}`);
        parts++;
        if (pin.status !== 200) {
          unequal.push({ ref: text.ref, pin: `${part}@v${edition.number}`, status: pin.status, said: pin.text.slice(0, 160) });
          continue;
        }
        let said: string;
        if (text.kind === "comment") said = [...(edition.said ?? "")].slice(edition.part_from[step], edition.part_to[step]).join("");
        else if (edition.words_in === "here") said = edition.part_words[step];
        else if (edition.words_in === "item") said = (await sql`select text from ask_block_texts where ask_id = ${text.id}::uuid and block_id = ${part} order by revision desc limit 1`)[0]?.text;
        else {
          const event = typeof edition.event === "string" ? JSON.parse(edition.event) : edition.event;
          const all = [event.question, ...(event.options ?? []).map((option: any) => option.label + (option.description ? ` — ${option.description}` : "")), ...(event.answer ? [[(event.answer.selected ?? []).join(", "), event.answer.text].filter(Boolean).join(" - ")] : [])];
          said = all[step];
        }
        if ((pin.json.node.pin?.text ?? "") !== said) unequal.push({ ref: text.ref, pin: `${part}@v${edition.number}`, answer: (pin.json.node.pin?.text ?? "").slice(0, 80), table: String(said).slice(0, 80), words_in: edition.words_in });
      }
    }
  };
  let next = 0;
  await Promise.all(Array.from({ length: 4 }, async () => {
    while (next < texts.length) await turn(texts[next++]);
  }));
  const what = new Map<string, number>();
  for (const row of unequal) what.set(Object.keys(row).join(","), (what.get(Object.keys(row).join(",")) ?? 0) + 1);
  say(`the API's answers of ${texts.length} texts: ${edges} links, ${wordings} earlier wordings, ${parts} pinned parts, ${unread} texts that it refuses, ${lost} parts of editions without kept words left out`);
  check(`${when}: the answers of the build before equal the new tables`, unequal.length === 0, `${unequal.length} apart ${JSON.stringify([...what])} ${JSON.stringify(unequal.slice(0, 6))}`);
}
