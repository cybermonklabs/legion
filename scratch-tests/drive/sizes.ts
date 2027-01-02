import { linksDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// Which documents does the real copy job finish, by their number of links?
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const off = { DISPATCH_TABLE_COPIES: "off" };
await head.start(off);
await head.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
for (const letter of letters) {
  await head.must("POST", "/api/v2/projects", { key: `K${letter}`, name: `K${letter}`, default_assignee: "alice@example.com" });
  await Promise.all(Array.from({ length: 9 }, (_, n) => head.must("POST", "/api/v2/issues", { project: `K${letter}`, title: `Target ${letter} ${n}`, spec: "A.\n", force: true })));
}
const block = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `K${letter}-${n + 1}`)).slice(0, 195).join(" ");
type Doc = { id: string; key: string; links: number };
const docs: Doc[] = [];
for (const blocks of [57, 129, 160, 192, 256, 384, 512, 768, 1070]) {
  const made = await head.must("POST", "/api/v2/issues", { project: "AAA", title: `Document ${blocks}`, spec: `# D\n\n${Array.from({ length: blocks }, () => block).join("\n\n")}\n`, force: true });
  const [{ id }] = await sql`select id::text from artifacts where issue_key = ${made.key} order by created_at limit 1`;
  let links = -1;
  for (let last = -2, same = 0; same < 8; ) {
    links = (await sql`select count(*)::int as n from block_refs where artifact_id = ${id}::uuid`)[0].n;
    same = links === last && links > 0 ? same + 1 : 0;
    last = links;
    await sleep(1000);
  }
  docs.push({ id, key: made.key, links });
  say(`${made.key}: ${links} links in the index`);
}
const have = async (doc: Doc) => (await sql`select count(*)::int as n from text_links where from_id = ${doc.id}::uuid and block_id <> ''`)[0].n as number;
await sql`truncate text_links`;
await sql`delete from table_copy_open where copy = 'text_links'`;
await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy = 'text_links'`;
await sql`analyze`;
await head.stop();
await head.start();
const began = Date.now();
const done = new Map<string, number>();
while (Date.now() - began < 200_000 && done.size < docs.length) {
  const open = new Set(((await sql`select id from table_copy_open where copy = 'text_links' and kind = 'artifact'`) as any[]).map(({ id }) => id));
  for (const doc of docs) if (!done.has(doc.id) && !open.has(doc.id) && (await have(doc)) === doc.links) done.set(doc.id, Date.now() - began);
  await sleep(200);
}
const [copy] = await sql`select copied_at is not null as filled, compared_at is not null as compared, counts from table_copies where copy = 'text_links'`;
say(`the copy: ${JSON.stringify(copy)}`);
say(`open: ${JSON.stringify(await openRows())}`);
await head.stop();
for (const doc of docs) say(`JOB a document with ${doc.links} links: ${done.has(doc.id) ? `copied by the job after ${done.get(doc.id)} ms` : `NOT copied after ${Date.now() - began} ms, ${await have(doc)} links are there`}`);
const finished = docs.filter(({ id }) => done.has(id));
if (finished.length) say(`differences in those that are copied: ${JSON.stringify(await linksDiff(true, finished.map(({ id }) => id))).slice(0, 300)}`);
for (const doc of docs) {
  await sql`delete from text_links where from_id = ${doc.id}::uuid`;
  const ms: number[] = [];
  for (let more = true; more && ms.length < 60; ) {
    const at = performance.now();
    more = (await sql`select text_links_follow('artifact', ${doc.id}::uuid, true) as more`)[0].more;
    ms.push(performance.now() - at);
  }
  say(`STEP a document with ${doc.links} links: ${ms.length} steps with no limit, first ${Math.round(ms[0]!)} ms, longest ${Math.round(Math.max(...ms))} ms`);
}
check("the job copies a document of 25,000 links", docs.some(({ id, links }) => links >= 25_000 && links < 26_000 && done.has(id)));
check("the largest document was the control: the job does not copy it", !done.has(docs.at(-1)!.id));
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
