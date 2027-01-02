import { copies, editionsDiff, linksDiff, movedDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// A message that was corrected before anything indexed it, and then became a comment: its first wording never was an
// edition, and its parts have no time. Some are edited as comments, some are deleted, before this build starts or after.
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
const issues: string[] = [];
for (let n = 0; n < 3; n++) issues.push((await old.must("POST", "/api/v2/issues", { project: "AAA", title: `Issue ${n}`, spec: "A.\n", force: true })).key);
const words = (n: number, step: number) => `Part one of ${n}, wording ${step}, names dispatch://${issues[step % 3]}.\n\nPart two of ${n}${step > 1 ? `, wording ${step}` : ""}.`;
const made: { id: string; edits: number; gone: "" | "before" | "after" }[] = [];
for (let n = 0; n < 36; n++) {
  const id = (await old.must("POST", `/api/v1/issues/${issues[1]}/messages`, { body: words(n, 0) })).id;
  await old.must("PATCH", `/api/v1/messages/${id}`, { body: words(n, 1) });
  made.push({ id, edits: n % 3, gone: (["", "", "before", "after"] as const)[n % 4] as "" });
}
await settled();
await old.stop();
const ids = sql.array(made.map(({ id }) => id), "uuid");
// The state that the index has not reached: no part, revision 0 and the mark that it owes the index.
await sql`delete from message_block_refs where message_id in (select unnest(${ids}))`;
await sql`delete from message_blocks where message_id in (select unnest(${ids}))`;
await sql`delete from refs where from_kind = 'message' and from_id in (select unnest(${ids})::text)`;
await sql`update message_block_state set body_sha256 = null, owed_at = now() where message_id in (select unnest(${ids}))`;
await base.migrate();
const [{ n: fresh }] = await sql`select count(*)::int as n from comment_block_state where comment_id in (select unnest(${ids})) and revision = 0`;
await base.start();
await settled();
const [{ n: timeless }] = await sql`select count(distinct comment_id)::int as n from comment_blocks where comment_id in (select unnest(${ids})) and made_at is null`;
check("the comments stand as the index finds a corrected message", fresh === made.length && timeless === made.length, `${fresh} without an index after the copy, ${timeless} whose parts have no time, of ${made.length}`);
for (const [n, { id, edits }] of made.entries()) for (let step = 2; step < 2 + edits; step++) {
  await base.must("PATCH", `/api/v1/comments/${id}`, { body: words(n, step) });
  if (step === 2) await settled();
}
await settled();
for (const { id, gone } of made) if (gone === "before") await base.must("DELETE", `/api/v1/comments/${id}`);
await settled();
await head.migrate();
await head.start();
await until("both copies", 300, async () => (await copies()).every(({ copied_at }) => copied_at));
for (const { id, gone } of made) if (gone === "after") await base.must("DELETE", `/api/v1/comments/${id}`);
await settled();
const quiet = () => until("no open text", 120, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0);
const rows = async () => JSON.stringify(await sql`select (to_jsonb(e) - 'id')::text as row from text_editions e order by comment_id, ask_id, place`);
const judge = async (when: string) => {
  await quiet();
  await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
  await until("both comparisons", 300, async () => (await copies()).every(({ place }) => place?.compare_ended_at));
  const open = (await sql`select copy, kind, why, detail, count(*)::int as n from table_copy_open group by 1, 2, 3, 4`) as any[];
  check(`${when}: the comparison of each new table is clean`, open.length === 0 && (await copies()).every(({ compared_at }) => compared_at), JSON.stringify(open));
  const links = await linksDiff(false);
  const editions = await editionsDiff(false);
  const moved = await movedDiff();
  check(`${when}: my comparison is clean`, links.differ.length + editions.differ.length + moved.links.length + moved.editions.length + moved.count.no_comment === 0, `${links.rows} links ${JSON.stringify(links.differ.slice(0, 2))} ${editions.rows} editions ${JSON.stringify(editions.differ.slice(0, 3))} ${JSON.stringify(moved.editions.slice(0, 2))}`);
  const placed = (await sql`select e.comment_id::text as id, array_agg(coalesce(e.number, 0) order by e.place) as numbers, max(s.revision) as revision, array_agg(e.words_in order by e.place) as words from text_editions e join comment_block_state s on s.comment_id = e.comment_id where e.comment_id in (select unnest(${ids})) group by 1`) as any[];
  const wrong = placed.filter(({ numbers, revision }) => JSON.stringify([...numbers]) !== JSON.stringify(Array.from({ length: revision + 1 }, (_, n) => n)));
  check(`${when}: the first wording is no edition, and each later one has its number`, placed.length === made.length && wrong.length === 0, `${placed.length} comments, ${wrong.length} wrong ${JSON.stringify(wrong.slice(0, 3).map((row) => ({ ...row, gone: made.find(({ id }) => id === row.id)?.gone })))}`);
};
await judge("as the fill and the triggers wrote them");
const first = await rows();
await sql`insert into table_copy_open (copy, kind, id, why, detail) select 'text_editions', 'comment', id::text, 'to_build', 'the tester asks for it' from comments where id in (select unnest(${ids})) on conflict (copy, kind, id) do update set why = excluded.why`;
await judge("after the job built each once more");
check("the job writes the same rows again", first === (await rows()));
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 1200)}`);
process.exit(failures.length === 0 ? 0 : 1);
