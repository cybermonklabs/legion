import { copies, openRows } from "./compare";
import { waits, watchLocks } from "./load";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long a save of a comment with very many parts takes: the build before without this change's triggers, then the
// build before and the head on one database, one save at a time and then both at one time.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
// What a slow save of a very large comment waits for: the lock that the job holds, or nothing but work.
const PARTS = Number(process.env.PARTS ?? "30000");
let salt = 0;
const text = () => {
  salt++;
  return Array.from({ length: PARTS }, (_, n) => `${((salt * 7919 + n) % 1_679_616).toString(36)} ${"word ".repeat(Math.max(1, Math.floor(1_038_000 / PARTS / 5) - 3))}`.trim()).join("\n\n");
};
const issue = async (title: string) => (await base.must("POST", "/api/v2/issues", { project: "AAA", title, spec: "A.\n", force: true })).key as string;
type Save = { at: number; ms: number; server: string; phase: string; op: string };
const saves: Save[] = [];
const write = async (server: Server, phase: string, on: string, comments: number, edits: number) => {
  for (let n = 0; n < comments; n++) {
    let id = "";
    for (let k = 0; k <= edits; k++) {
      const body = text();
      const at = Date.now();
      const answer = k === 0 ? await server.call("POST", `/api/v1/issues/${on}/comments`, { body }) : await server.call("PATCH", `/api/v1/comments/${id}`, { body });
      saves.push({ at, ms: Date.now() - at, server: server.name, phase, op: k === 0 ? "create" : "edit" });
      if (answer.status >= 300) check(`${phase}: a save goes on`, false, `${answer.status} ${answer.text.slice(0, 200)}`);
      if (k === 0) id = answer.json.id;
    }
  }
};
const settled = async () => {
  for (let n = 0, calm = 0; n < 1500 && calm < 5; n++) {
    const [{ owed }] = await sql`select (select count(*) from comment_block_state where owed_at is not null)::int as owed`;
    calm = owed === 0 ? calm + 1 : 0;
    await sleep(200);
  }
};
const off = { DISPATCH_TABLE_COPIES: "off" };
const tell = (phase: string) => {
  const of = saves.filter((save) => save.phase === phase);
  const ms = of.map((save) => save.ms).sort((a, b) => a - b);
  say(`${phase}: ${ms.length} saves, middle ${ms[Math.floor(ms.length / 2)]} ms, longest ${ms.at(-1)} ms, over 7.7 s ${ms.filter((n) => n > 7700).length} (${ms.join(" ")})`);
  for (const save of [...of].sort((a, b) => b.ms - a.ms).slice(0, 6)) {
    const inside = waits.filter((wait) => wait.at >= save.at - 50 && wait.at <= save.at + save.ms).sort((a, b) => b.ms - a.ms);
    say(`   ${save.server} ${save.op} ${save.ms} ms at ${new Date(save.at).toISOString().slice(11, 23)}: ${inside.length} lock waits of anyone in that time, ${inside.reduce((sum, wait) => sum + wait.ms, 0)} ms in all`);
    for (const wait of inside.slice(0, 3)) say(`      ${wait.ms} ms: ${wait.waiting.replace(/\s+/g, " ").slice(0, 110)} <- ${wait.holder.replace(/\s+/g, " ").slice(0, 200)}`);
  }
};
const unwatch = watchLocks();
const two = async (phase: string) => {
  const [a, b] = [await issue(`${phase} a`), await issue(`${phase} b`)];
  await Promise.all([write(base, phase, a, 4, 3), write(head, phase, b, 4, 3)]);
  await sleep(500);
  tell(phase);
};
await write(base, "warm up", await issue("Warm up"), 1, 1);
await settled();
await head.migrate();
await head.start();
for (let n = 0; n < 600 && !(await copies()).every((row) => row.copied_at); n++) await sleep(200);
await two("two writers, jobs on");
await settled();
await write(base, "one comment saved again and again by main, jobs on", await issue("Again"), 1, 24);
await sleep(500);
tell("one comment saved again and again by main, jobs on");
await settled();
await head.stop();
await head.start(off);
await two("two writers, jobs off");
await settled();
await write(base, "one comment saved again and again by main, jobs off", await issue("Again, off"), 1, 24);
await sleep(500);
tell("one comment saved again and again by main, jobs off");
await settled();
await head.stop();
await head.start();
await two("two writers, jobs on again");
await unwatch();
say(`open ${JSON.stringify(await openRows())}`);
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
process.exit(failures.length === 0 ? 0 : 1);
