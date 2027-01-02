import { copies, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long the two copy jobs take on a seeded database, at the pace that production has, with no other load.
const B = process.env.BINS as string;
const most = Number(process.env.WATCH ?? "4000");
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const size = async () => (await sql`select (select count(*) from comments)::int as comments, (select count(*) from asks)::int as questions, (select count(*) from block_refs)::int as document_links,
  (select count(*) from comment_block_refs)::int as comment_links, (select count(*) from ask_block_refs)::int as question_links, (select count(*) from refs)::int as refs,
  (select count(*) from comment_block_state where revision > 1)::int as comments_with_a_history, (select count(*) from comment_block_state)::int as indexed_comments, (select count(*) from comment_block_state where owed_at is not null)::int as owed`)[0];
await base.start();
say(`seeded: ${JSON.stringify(await size())}`);
let last = -1;
for (let n = 0, calm = 0; n < Number(process.env.INDEX_WAIT ?? "1500") && calm < 5; n++) {
  const [{ owed }] = await sql`select ((select count(*) from comment_block_state where owed_at is not null) + (select count(*) from ask_block_state where owed_at is not null))::int as owed`;
  calm = owed === 0 ? calm + 1 : 0;
  if (n % 30 === 0 && owed !== last) say(`the build before still has to index ${owed}`), (last = owed);
  await sleep(1000);
}
say(`indexed: ${JSON.stringify(await size())}`);
const migrated = await head.migrate();
say(`migrate took ${migrated.ended - migrated.began} ms`);
await base.stop();
await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy in ('text_links', 'text_editions')`;
const began = Date.now();
await head.start();
const times = async () => (await sql`select copy, round(extract(epoch from copy_started_at - to_timestamp(${began / 1000})))::int as started, round(extract(epoch from copied_at - to_timestamp(${began / 1000})))::int as filled,
  round(extract(epoch from compare_started_at - to_timestamp(${began / 1000})))::int as comparing, round(extract(epoch from compared_at - to_timestamp(${began / 1000})))::int as compared, counts from table_copies where copy in ('text_links', 'text_editions') order by copy`) as any[];
const rows = async () => (await sql`select (select count(*) from text_links)::int as links, (select count(*) from text_editions)::int as editions, (select count(*) from table_copy_open)::int as open`)[0];
let empty = 0;
for (let n = 0; Date.now() - began < most * 1000; n++) {
  const open = (await openRows()).length;
  const now = await copies();
  if (now.every((row) => row.copied_at) && open === 0 && !empty) (empty = Date.now()), say(`the last text left the queue after ${Math.round((empty - began) / 1000)} s: ${JSON.stringify(await rows())}`);
  if (now.every((row) => row.compared_at)) break;
  if (n % 60 === 0) say(`after ${Math.round((Date.now() - began) / 1000)} s: ${JSON.stringify(await rows())} ${JSON.stringify((await times()).map(({ counts, ...row }) => row))}`);
  await sleep(1000);
}
for (const row of await times()) say(`RESULT seconds from the start of the head: ${JSON.stringify(row)}`);
say(`RESULT rows: ${JSON.stringify(await rows())}, open ${JSON.stringify(await openRows()).slice(0, 600)}, size ${JSON.stringify(await size())}`);
check("both copies were compared and equal", (await copies()).every((row) => row.compared_at), "see above");
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
process.exit(failures.length === 0 ? 0 : 1);
