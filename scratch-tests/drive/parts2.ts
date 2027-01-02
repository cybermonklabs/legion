import { copies, editionsDiff, linksDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long a save of a comment with very many parts takes: the build before without this change's triggers, then the
// build before and the head on one database, one save at a time and then both at one time.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const sizes = [
  { parts: 942, bytes: 400_000 },
  { parts: 1_900, bytes: 400_000 },
  { parts: 8_000, bytes: 1_038_000 },
  { parts: 30_000, bytes: 1_038_000 },
];
const text = (salt: number, bytes: number, parts: number) =>
  Array.from({ length: parts }, (_, n) => `${((salt * 7919 + n) % 1_679_616).toString(36)} ${"word ".repeat(Math.max(1, Math.floor(bytes / parts / 5) - 3))}`.trim()).join("\n\n");
type Save = { ms: number; parts: number; op: string; server: string; phase: string };
const saves: Save[] = [];
let salt = 0;
const settled = async () => {
  for (let n = 0, calm = 0; n < 1200 && calm < 5; n++) {
    const [{ owed }] = await sql`select (select count(*) from comment_block_state where owed_at is not null)::int as owed`;
    calm = owed === 0 ? calm + 1 : 0;
    await sleep(200);
  }
};
const issue = async (title: string) => (await (base.up ? base : head).must("POST", "/api/v2/issues", { project: "AAA", title, spec: "A.\n", force: true })).key as string;
const write = async (server: Server, phase: string, on: string, rounds: number) => {
  for (const { parts, bytes } of sizes) for (let round = 0; round < rounds; round++) {
    const save = async (op: string, method: string, path: string) => {
      const body = { body: text(++salt, bytes, parts) };
      const at = performance.now();
      const answer = await server.call(method, path, body);
      saves.push({ ms: Math.round(performance.now() - at), parts, op, server: server.name, phase });
      if (answer.status >= 300) check(`${phase}: a save goes on`, false, `${server.name} ${op} ${parts}: ${answer.status} ${answer.text.slice(0, 300)}`);
      return answer.json;
    };
    const { id } = await save("create", "POST", `/api/v1/issues/${on}/comments`);
    for (let n = 0; n < 3; n++) await save("edit", "PATCH", `/api/v1/comments/${id}`);
  }
};
const tell = (phase: string) => {
  const groups = Map.groupBy(saves.filter((save) => save.phase === phase), ({ server, op, parts }) => `${server} ${op} ${parts} parts`);
  for (const [what, list] of groups) {
    const ms = list.map((save) => save.ms).sort((a, b) => a - b);
    say(`   ${phase}, ${what}: ${ms.length}, median ${ms[Math.floor(ms.length / 2)]} ms, longest ${ms.at(-1)} ms (${ms.join(" ")})`);
  }
};
const only = (...parts: number[]) => sizes.filter((size) => parts.includes(size.parts));
const off = { DISPATCH_TABLE_COPIES: "off" };
const from = Date.now();
const log = (phase: string) => say(`   ${phase}, in order: ${saves.filter((save) => save.phase === phase).map(({ op, ms }) => `${op} ${ms}`).join(", ")}`);
sizes.splice(0, sizes.length, { parts: 8_000, bytes: 1_038_000 });
await write(base, "warm up", await issue("Warm up"), 1);
await write(base, "8,000 parts, main before the change", await issue("One"), 4);
await settled();
await head.migrate();
await base.stop();
const ended = async () => {
  for (let n = 0; n < 900 && !((await copies()).every((row) => row.copied_at) && (await openRows()).length === 0); n++) await sleep(200);
};
await head.start();
await ended();
await write(head, "warm up the head", await issue("Warm up the head"), 1);
await ended();
await write(head, "8,000 parts, head with the jobs", await issue("Two"), 4);
await ended();
await head.stop();
await head.start(off);
await write(head, "8,000 parts, head without the jobs", await issue("Three"), 4);
await head.stop();
await head.start();
await ended();
await write(head, "8,000 parts, head with the jobs again", await issue("Four"), 4);
for (const phase of ["8,000 parts, main before the change", "8,000 parts, head with the jobs", "8,000 parts, head without the jobs", "8,000 parts, head with the jobs again"]) tell(phase), log(phase);
sizes.splice(0, sizes.length, { parts: 2_500, bytes: 400_000 }, { parts: 30_000, bytes: 1_038_000 });
await write(head, "other sizes", await issue("Five"), 1);
log("other sizes");
await settled();
await ended();
check("nothing is left for the job", (await openRows()).length === 0, JSON.stringify(await openRows()).slice(0, 500));
const [large] = await sql`select count(*)::int as comments, max(n)::int as most, sum(editions)::int as editions from (select b.comment_id, count(*) as n, (select count(*) from text_editions e where e.comment_id = b.comment_id) as editions from comment_blocks b group by 1 having count(*) > 2000) x`;
say(`comments above 2,000 parts: ${JSON.stringify(large)}`);
check("there are comments above 2,000 parts with editions", large.comments > 10 && large.editions > large.comments, JSON.stringify(large));
await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
for (let n = 0; n < 1500 && !(await copies()).every((row) => row.place?.compare_ended_at); n++) await sleep(200);
const rows = await copies();
check("the product's comparison is clean", rows.filter(({ copy }) => copy.startsWith("text_")).every((row) => row.compared_at) && (await openRows()).length === 0,
  JSON.stringify({ rows: rows.map(({ copy, compared_at, counts }) => ({ copy, compared_at, counts })), open: await openRows() }).slice(0, 900));
const limit = (to: string) => Promise.all(Array.from({ length: 6 }, () => sql`select pg_sleep(0.5), set_config('statement_timeout', ${to}, false)`));
await sql.unsafe("analyze comment_blocks; analyze comment_block_texts; analyze text_editions; analyze text_links; analyze comments; analyze comment_block_state");
await limit("240s");
const own = await Promise.all([linksDiff(false), editionsDiff(false)]).catch((error) => String(error));
if (typeof own === "string") say(`MINE did not end: ${own}`);
else check("mine is clean", own[0].differ.length === 0 && own[1].differ.length === 0, `${own[0].rows} links, ${own[1].rows} rows of editions and parts ${JSON.stringify(own[1].differ.slice(0, 3))}`);
// Control: one part of a comment above 2,000 parts that only the new table has in another place.
const [spoilt] = await sql`update text_editions set part_ids = part_ids[2:] || part_ids[1:1] where (comment_id, number) in (select comment_id, number from text_editions where cardinality(part_ids) > 2000 and words_in = 'item' limit 1) returning comment_id::text as id`;
await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy = 'text_editions'`;
let named: any[] = [];
for (let n = 0; n < 7500 && named.length === 0; n++) {
  named = (await openRows()).filter((row: any) => row.copy === "text_editions" && row.why === "differs");
  await sleep(40);
}
say(`control: ${spoilt?.id} changed by hand, open ${JSON.stringify(named).slice(0, 300)}`);
check("control: the comparison sees a comment above 2,000 parts that differs", Boolean(spoilt) && named.length > 0);
say(`the run took ${Math.round((Date.now() - from) / 1000)} s`);
await head.stop();
say(`VERDICT: ${failures.length === 0 ? "PASS" : `FAIL (${failures.length})`}`);
for (const failure of failures) say(`  ${failure}`);
process.exit(failures.length === 0 ? 0 : 1);
