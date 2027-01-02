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
const issue = async (title: string) => (await base.must("POST", "/api/v2/issues", { project: "AAA", title, spec: "A.\n", force: true })).key as string;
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
await write(base, "warm up", await issue("Warm up"), 1);
await settled();
await write(base, "before the change", await issue("Before the change"), 3);
await settled();
tell("before the change");
await head.migrate();
await head.start();
for (let n = 0; n < 600 && !(await copies()).every((row) => row.copied_at); n++) await sleep(200);
say(`both copies ended: ${JSON.stringify((await copies()).map(({ copy, copied_at }) => ({ copy, copied_at })))}`);
await write(head, "warm up", await issue("Warm up the head"), 1);
await settled();
const alone = await issue("One at a time");
for (const [round, server] of [base, head, head, base, base, head].entries()) {
  await write(server, "with the change, one at a time", alone, 1);
  say(`round ${round + 1} ended`);
}
tell("with the change, one at a time");
const [one, two] = [await issue("Both, one"), await issue("Both, two")];
await Promise.all([write(base, "with the change, both at one time", one, 2), write(head, "with the change, both at one time", two, 2)]);
tell("with the change, both at one time");
await settled();
for (let n = 0; n < 900 && (await openRows()).length > 0; n++) await sleep(200);
check("nothing is left for the job", (await openRows()).length === 0, JSON.stringify(await openRows()).slice(0, 500));
const [links, editions] = [await linksDiff(false), await editionsDiff(false)];
check("both places are equal", links.differ.length === 0 && editions.differ.length === 0, `${links.rows} links, ${editions.rows} editions ${JSON.stringify(editions.differ.slice(0, 3))}`);
const median = (server: string, phase: string, parts: number) => {
  const ms = saves.filter((save) => save.server === server && save.phase === phase && save.parts === parts).map((save) => save.ms).sort((a, b) => a - b);
  return ms[Math.floor(ms.length / 2)];
};
say(`RESULT median of all saves: ${JSON.stringify(sizes.map(({ parts }) => ({ parts, main_before: median("base", "before the change", parts), main_after: median("base", "with the change, one at a time", parts), head: median("head", "with the change, one at a time", parts) })))}`);
await base.stop();
await head.stop();
say(`VERDICT: ${failures.length === 0 ? "PASS" : `FAIL (${failures.length})`}`);
for (const failure of failures) say(`  ${failure}`);
process.exit(failures.length === 0 ? 0 : 1);
