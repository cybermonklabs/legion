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
const base2 = new Server("base2", `${B}/dispatch-base`, 13714);
const of = (...parts: number[]) => sizes.splice(0, sizes.length, ...parts.map((n) => ({ parts: n, bytes: n < 8_000 ? 400_000 : 1_038_000 })));
const ended = async () => {
  for (let n = 0; n < 1200 && !((await copies()).every((row) => row.copied_at) && (await openRows()).length === 0); n++) await sleep(200);
};
const two = async (phase: string, one: Server, other: Server) => {
  const [a, b] = [await issue(`${phase}, one`), await issue(`${phase}, two`)];
  await Promise.all([write(one, phase, a, 2), write(other, phase, b, 2)]);
  tell(phase);
};
await base2.start();
of(8_000);
await write(base, "warm up", await issue("Warm up"), 1);
of(8_000, 30_000);
await two("two writers, main alone before the change", base, base2);
await settled();
await two("two writers, main alone before the change, again", base, base2);
await settled();
await base2.stop();
await head.migrate();
await head.start();
await ended();
await two("two writers, main and the head", base, head);
await settled();
await two("two writers, main and the head, again", base, head);
await settled();
await ended();
await head.stop();
const before = (await sql`select count(*)::int as n from comments`)[0].n;
of(2_500, 8_000, 30_000);
await write(base, "main alone after the change", await issue("Main alone"), 1);
tell("main alone after the change");
await settled();
const waiting = await openRows();
say(`what waits for the job while only main runs: ${JSON.stringify(waiting)}`);
check("main's large comments wait for the job", waiting.some((row: any) => row.copy === "text_editions" && row.detail === "parts" && row.n >= 3), JSON.stringify(waiting));
await head.start();
await ended();
check("nothing is left for the job", (await openRows()).length === 0, JSON.stringify(await openRows()).slice(0, 500));
await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
for (let n = 0; n < 3000 && !(await copies()).every((row) => row.place?.compare_ended_at); n++) await sleep(200);
const rows = await copies();
const [large] = await sql`select count(*)::int as comments, max(n)::int as most, sum(editions)::int as editions from (select b.comment_id, count(*) as n, (select count(*) from text_editions e where e.comment_id = b.comment_id) as editions from comment_blocks b group by 1 having count(*) > 2000) x`;
say(`comments above 2,000 parts: ${JSON.stringify(large)}, ${before} before main was alone`);
check("the product's comparison is clean", rows.every((row) => row.compared_at) && (await openRows()).length === 0,
  JSON.stringify({ rows: rows.map(({ copy, compared_at, counts }) => ({ copy, compared_at, counts })), open: await openRows() }).slice(0, 900));
await base.stop();
await head.stop();
say(`VERDICT: ${failures.length === 0 ? "PASS" : `FAIL (${failures.length})`}`);
for (const failure of failures) say(`  ${failure}`);
process.exit(failures.length === 0 ? 0 : 1);
