import { check, say, type Server, sleep, sql } from "./rig";

// Comments with an edition whose words nobody kept, in which a part was first made. The server keeps the
// words of each edit, so each comment is made through the API and then loses the kept words by SQL.
const shapes: { name: string; words: string[]; lose: number[] }[] = [
  { name: "a part made in the lost edition and changed later", words: ["One a.", "One a.\n\nTwo a.", "One a.\n\nTwo b.\n\nThree a."], lose: [1] },
  { name: "a part made in the lost edition and gone later", words: ["One a.", "One a.\n\nTwo a.", "One a.\n\nThree a."], lose: [1] },
  { name: "two lost editions, a part made in each", words: ["One a.", "One a.\n\nTwo a.", "One a.\n\nTwo b.\n\nThree a.", "One b.\n\nTwo b.\n\nThree b.\n\nFour a."], lose: [1, 2] },
  { name: "every earlier wording lost", words: ["One a.", "One a.\n\nTwo a.", "One b.\n\nTwo b."], lose: [0, 1] },
  { name: "a part before the first one, made in the lost edition", words: ["One a.", "Zero a.\n\nOne a.", "Zero b.\n\nOne a."], lose: [1] },
];
const made: { id: string; shape: number }[] = [];

const settled = async () => {
  for (let n = 0; n < 600; n++) {
    const [{ owed }] = await sql`select count(*)::int as owed from comment_block_state where owed_at is not null and comment_id in (select unnest(${sql.array(made.map(({ id }) => id), "uuid")}))`;
    if (owed === 0) return;
    await sleep(100);
  }
  throw new Error("the block index of the comments with lost words did not settle");
};

export async function seedLost(server: Server, issue: string, each = 3) {
  for (let n = 0; n < each; n++)
    for (const [shape, { words }] of shapes.entries()) made.push({ id: (await server.must("POST", `/api/v1/issues/${issue}/comments`, { body: words[0] })).id, shape });
  await settled();
  for (let step = 1; step < Math.max(...shapes.map(({ words }) => words.length)); step++) {
    for (const { id, shape } of made) if (shapes[shape].words[step]) await server.must("PATCH", `/api/v1/comments/${id}`, { body: shapes[shape].words[step] });
    await settled();
  }
  let lost = 0;
  for (const { id, shape } of made)
    for (const index of shapes[shape].lose) lost += (await sql`delete from post_body_history where comment_id = ${id}::uuid and body = ${shapes[shape].words[index]} returning id`).length;
  const want = made.reduce((sum, { shape }) => sum + shapes[shape].lose.length, 0);
  check("the seed took away the words of the earlier editions", lost === want, `${lost} of ${want} wordings of ${made.length} comments`);
}

const rows = async () =>
  new Map(((await sql`select comment_id::text as id, string_agg((to_jsonb(e) - 'id')::text, chr(10) order by place) as said from text_editions e
    where comment_id in (select unnest(${sql.array(made.map(({ id }) => id), "uuid")})) group by 1`) as any[]).map(({ id, said }) => [id as string, said as string]));
const parts = async (id: string) =>
  ((await sql`select number, words_in, part_ids, part_made, part_from from text_editions where comment_id = ${id}::uuid order by place`) as any[]).map((row) => `${row.number} ${row.words_in} ${[...(row.part_ids ?? [])].map((part: string, n: number) => `${part}:${row.part_made[n]}@${row.part_from[n]}`).join(" ")}`).join(" | ");

export async function buildAgain(when: string, edit?: Server[]) {
  const [{ n: first }] = await sql`select count(*)::int as n from text_editions e cross join lateral unnest(e.part_ids, e.part_made, e.part_from) as p (id, made, place)
    where e.comment_id in (select unnest(${sql.array(made.map(({ id }) => id), "uuid")})) and e.words_in = 'lost' and e.number > 1 and p.made = e.number and p.place is null`;
  check(`${when}: there are parts first made in an edition without kept words`, first >= made.length, `${first} parts in ${made.length} comments`);
  const [{ lost, event }] = await sql`select count(*) filter (where words_in = 'lost')::int as lost, count(*) filter (where words_in = 'event' and number = 1)::int as event from text_editions e where not exists (select from messages m where m.id = e.comment_id)`;
  const gone = made.reduce((sum, { shape }) => sum + shapes[shape].lose.filter((index) => index > 0).length, 0);
  const inEvent = made.filter(({ shape }) => shapes[shape].lose.includes(0)).length;
  check(`${when}: no edition but these is lost, and a first wording comes from its event`, lost === gone && event >= inEvent, `${lost} lost, want ${gone}; ${event} in an event, want ${inEvent} or more`);
  for (const round of [1, 2]) {
    const before = await rows();
    const shown = await Promise.all(made.slice(0, shapes.length).map(({ id }) => parts(id)));
    for (const { id } of made) await sql`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', ${id}, 'to_build', 'the tester asks for it') on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail`;
    let open = -1;
    for (let n = 0; n < 900 && open !== 0; n++) {
      await sleep(200);
      open = (await sql`select count(*)::int as n from table_copy_open where copy = 'text_editions' and why <> 'differs' and id in (select unnest(${sql.array(made.map(({ id }) => id), "text")}))`)[0].n;
    }
    const after = await rows();
    const changed = made.filter(({ id }) => before.get(id) !== after.get(id));
    check(`${when}: build ${round} more changes no row`, open === 0 && after.size === made.length && changed.length === 0, `${changed.length} of ${made.length} comments changed, ${open} still open`);
    for (const [index, { id, shape }] of made.slice(0, shapes.length).entries()) if (changed.some((row) => row.id === id)) say(`   ${shapes[shape].name}\n      before ${shown[index]}\n      after  ${await parts(id)}`);
  }
  for (const [n, server] of (edit ?? []).entries())
    for (const { id } of made.filter((_, index) => index % 4 === n)) await server.must("PATCH", `/api/v1/comments/${id}`, { body: `One c.\n\nTwo a.\n\nA new part of ${when}.` });
  if (edit) await settled();
}
