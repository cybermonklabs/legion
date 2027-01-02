import { copies, editionsDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// A corrected message has an earlier wording that never was an edition (the spec's table of old data, 223 rows): it has no
// number. Each group comes to that in another way, and the index of the build before has read all of them before this
// build starts. Then the job builds each once more.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const old = new Server("old", `${B}/dispatch-old`, 13710);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const until = async (what: string, seconds: number, ready: () => Promise<boolean>) => {
  for (let n = 0; n < seconds * 5; n++) {
    if (await ready()) return true;
    await sleep(200);
  }
  check(what, false, JSON.stringify(await openRows().catch(() => [])));
  return false;
};
const settled = () => until("the block index", 300, async () => (await sql`select (select count(*) from comment_block_state where owed_at is not null)::int + (select count(*) from message_block_state where owed_at is not null and ${old.up})::int as n`)[0].n === 0);
await old.start();
await old.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const issue = (await old.must("POST", "/api/v2/issues", { project: "AAA", title: "Issue", spec: "A.\n", force: true })).key;
const words = (n: number, step: number) => `Part one of ${n}, wording ${step}.\n\nPart two of ${n}.`;
const groups = {
  "fits: corrected at once": { misfit: false, indexedFirst: false, edit: false },
  "fits: corrected after its index": { misfit: false, indexedFirst: true, edit: false },
  "parts do not fit: corrected at once": { misfit: true, indexedFirst: false, edit: false },
  "parts do not fit: corrected after its index": { misfit: true, indexedFirst: true, edit: false },
  "parts do not fit: corrected at once, edited as a comment": { misfit: true, indexedFirst: false, edit: true },
} as const;
const all: { id: string; n: number; group: keyof typeof groups }[] = [];
let n = 0;
for (const group of Object.keys(groups) as (keyof typeof groups)[]) for (let k = 0; k < 10; k++) all.push({ id: (await old.must("POST", `/api/v1/issues/${issue}/messages`, { body: words(n, 0) })).id, n: n++, group });
for (const { id, n, group } of all) if (!groups[group].indexedFirst) await old.must("PATCH", `/api/v1/messages/${id}`, { body: words(n, 1) });
await settled();
for (const { id, n, group } of all) if (groups[group].indexedFirst) await old.must("PATCH", `/api/v1/messages/${id}`, { body: words(n, 1) });
await settled();
await old.keyFillEnds();
await old.stop();
const misfits = sql.array(all.filter(({ group }) => groups[group].misfit).map(({ id }) => id), "uuid");
const ids = sql.array(all.map(({ id }) => id), "uuid");
await sql`update message_blocks set text_sha256 = 'sha-' || block_id, excerpt = left(excerpt, 12) where message_id in (select unnest(${misfits}))`;
await base.migrate();
await base.start();
const held = async (when: string) => {
  for (const group of Object.keys(groups) as (keyof typeof groups)[]) {
    const id = all.find((one) => one.group === group)?.id as string;
    say(`HELD ${when}: ${group}`);
    say(`   comments: ${JSON.stringify(await sql`select moved, left(body, 26) as body, created_at, edited_at from comments where id = ${id}::uuid`)}`);
    say(`   comment_block_state: ${JSON.stringify(await sql`select revision, next_block, left(body_sha256, 8) as sum from comment_block_state where comment_id = ${id}::uuid`)}`);
    say(`   post_body_history: ${JSON.stringify(await sql`select id::text as id, left(body, 26) as body, edited_at from post_body_history where comment_id = ${id}::uuid order by edited_at, id`)}`);
    say(`   comment_blocks: ${JSON.stringify(await sql`select block_id, type, position, changed_revision, changed_at, made_at, removed_at from comment_blocks where comment_id = ${id}::uuid order by block_id`)}`);
    say(`   comment_block_texts: ${JSON.stringify(await sql`select block_id, revision, text from comment_block_texts where comment_id = ${id}::uuid order by revision, block_id`)}`);
    say(`   events: ${JSON.stringify(await sql`select type, created_at, left(payload ->> 'body', 26) as body from events where payload ->> 'id' = ${id} order by id`)}`);
  }
};
await held("after the copy of the messages, before the index read them again");
await until("the index of the messages whose parts did not fit", 600, async () => (await sql`select count(*)::int as n from comment_blocks b where b.comment_id in (select unnest(${misfits})) and b.position is not null
  and not exists (select from comment_block_texts t where t.comment_id = b.comment_id and t.block_id = b.block_id and t.text is not null)`)[0].n === 0);
await settled();
for (const { id, n, group } of all) if (groups[group].edit) await base.must("PATCH", `/api/v1/comments/${id}`, { body: words(n, 2) });
await settled();
say(`the comments before this build starts: ${JSON.stringify(await sql`select s.revision, count(*)::int as n from comment_block_state s where s.comment_id in (select unnest(${ids})) group by 1 order by 1`)}`);
await held("as the first fill finds them");
await head.migrate();
await head.start();
await until("both copies", 300, async () => (await copies()).every(({ copied_at }) => copied_at));
const judge = async (when: string) => {
  await until("no open text", 180, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0);
  await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
  await until("both comparisons", 300, async () => (await copies()).every(({ place }) => place?.compare_ended_at));
  say(`${when}: the product's comparison is clean: ${(await openRows()).length === 0}; mine: ${(await editionsDiff(false)).differ.length === 0}`);
  for (const group of Object.keys(groups) as (keyof typeof groups)[]) {
    const mine = all.filter((one) => one.group === group);
    const rows = (await sql`select comment_id::text as id, place, number, words_in, words from text_editions where comment_id in (select unnest(${sql.array(mine.map(({ id }) => id), "uuid")})) order by comment_id, place`) as any[];
    const numbered = rows.filter((row) => row.number !== null && row.words?.includes("wording 0"));
    const one = mine.find(({ id }) => numbered.some((row) => row.id === id)) ?? mine[0];
    const pin = await base.call("GET", `/api/v1/references?view=node&to=${encodeURIComponent(`dispatch://${issue}/comment/${one.id}#b-b1@v1`)}`);
    say(`   ${group}: ${rows.filter((row) => row.id === one.id).map((row) => `${row.place}/${row.number ?? "-"} ${row.words_in} ${row.words ? JSON.stringify(row.words.slice(0, 26)) : ""}`).join(" | ")}; the API on b1@v1 today: ${pin.status} ${JSON.stringify(pin.json?.node?.pin ?? pin.text.slice(0, 120))}`);
    check(`${when}: ${group}: the wording before the correction has no number`, rows.length > mine.length && numbered.length === 0, `${mine.length} comments, ${numbered.length} with a number`);
  }
};
await judge("the first fill");
await sql`insert into table_copy_open (copy, kind, id, why, detail) select 'text_editions', 'comment', id::text, 'to_build', 'the tester asks for it' from comments where id in (select unnest(${ids})) on conflict (copy, kind, id) do update set why = excluded.why`;
await judge("built once more");
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
process.exit(failures.length === 0 ? 0 : 1);
