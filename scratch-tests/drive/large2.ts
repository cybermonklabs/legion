import { linksDiff, openRows } from "./compare";
import { failures, check, say, Server, sleep, sql, startBus } from "./rig";

const B = process.env.BINS as string;
const rounds = Number(process.env.ROUNDS ?? "4");
const bytes = Number(process.env.BYTES ?? "1000000");
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await head.start();
await head.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const issue = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "One", spec: "# One\n\nA.\n", force: true })).key;
const followers = (await sql`select c.relname as on_table, t.tgname as name from pg_trigger t join pg_class c on c.oid = t.tgrelid where t.tgname ~ '^text_(links|editions)_(follow|changed)'`) as { on_table: string; name: string }[];
say(`${followers.length} triggers of the two new tables`);
const set = async (on: boolean) => {
  for (const { on_table, name } of followers) await sql.unsafe(`alter table ${on_table} ${on ? "enable always" : "disable"} trigger ${name}`);
};
let made = 0;
const links = (from: number, perBlock: number, most: number) => {
  const blocks: string[] = [];
  let size = 0;
  for (let n = from; ; ) {
    const words: string[] = [];
    for (let k = 0; k < perBlock && size < most; k++, n++) {
      const word = `dispatch://AAA-${n}`;
      words.push(word);
      size += word.length + 1;
    }
    size++;
    blocks.push(words.join(" "));
    if (size >= most) return blocks.join("\n\n");
  }
};
const parts = (salt: number, most: number) => {
  const blocks: string[] = [];
  let size = 0;
  for (let n = 0; size < most; n++) {
    const block = ((salt * 7919 + n) % 1_679_616).toString(36);
    blocks.push(block);
    size += block.length + 2;
  }
  return blocks.join("\n\n");
};
const times = new Map<string, { on: number[]; off: number[]; rows: number }>();
async function run(name: string, on: boolean, method: string, path: string, payload: unknown) {
  const began = performance.now();
  const answer = await head.call(method, path, payload);
  const ms = performance.now() - began;
  const held = times.get(name) ?? { on: [], off: [], rows: 0 };
  times.set(name, held);
  if (answer.status >= 300) {
    say(`${name} ${on ? "on" : "off"}: ${Math.round(ms)} ms, refused ${answer.status} ${answer.text.slice(0, 300)}`);
    return undefined;
  }
  (on ? held.on : held.off).push(ms);
  say(`${name} ${on ? "on " : "off"}: ${Math.round(ms)} ms`);
  return answer.json;
}
// The body of a request holds at most 1 MiB. In JSON, the line between two parts takes 4 bytes. A bare key is a link if its issue exists.
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
const dense = (key: string) => {
  const blocks: string[] = [];
  const block = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `${key}${letter}-${n + 1}`)).slice(0, 195).join(" ");
  for (let size = 0; size + block.length + 4 < bytes; size += block.length + 4) blocks.push(block);
  return blocks.join("\n\n");
};
const many = (salt: number) => {
  const blocks: string[] = [];
  for (let size = 0, n = 0; n < 32_000 && size + 30 < bytes; n++) {
    const block = `${((salt * 7919 + n) % 1_679_616).toString(36)} ${"word ".repeat(Math.max(1, Math.floor(bytes / 32_000 / 5) - 3))}`.trim();
    size += block.length + 4;
    blocks.push(block);
  }
  return blocks.join("\n\n");
};
for (const key of ["K", "L"]) for (const letter of letters) {
  await head.must("POST", "/api/v2/projects", { key: key + letter, name: key + letter, default_assignee: "alice@example.com" });
  for (let n = 0; n < 9; n++) await head.must("POST", "/api/v2/issues", { project: key + letter, title: `Target ${key}${letter} ${n}`, spec: "A.\n", force: true });
}
const count = async (table: string, column: string, id: string) => (await sql.unsafe(`select count(*)::int as n from ${table} where ${column} = '${id}'`))[0].n;
for (let round = 0; round < rounds * 2; round++) {
  const on = round % 4 === 0 || round % 4 === 3;
  await set(on);
  const [one, two] = round % 2 ? ["K", "L"] : ["L", "K"];
  await run("new issue with the most links", on, "POST", "/api/v2/issues", { project: "AAA", title: `Dense ${round}`, spec: `# L\n\n${dense(one)}\n`, force: true });
  for (const [what, post, patch, field, table, column] of [
    ["comment", `/api/v1/issues/${issue}/comments`, "/api/v1/comments", "body", "comment_block_refs", "comment_id"],
    ["message", `/api/v1/issues/${issue}/messages`, "/api/v1/messages", "body", "message_block_refs", "message_id"],
  ] as const) {
    const made = await run(`new ${what} with the most links`, on, "POST", post, { [field]: dense(one), ...(what === "question" ? { options: [{ label: "Yes" }, { label: "No" }] } : {}) });
    const id = made?.id ?? made?.[what === "question" ? "ask" : what]?.id;
    if (!id) continue;
    if (round === 0) say(`   ${what}: ${await count(table, column, id)} links`);
    await run(`edit of the ${what} that replaces each link`, on, "PATCH", `${patch}/${id}`, { [field]: dense(two) });
    await sleep(3000);
  }
  const text = await run("new comment with the most parts", on, "POST", `/api/v1/issues/${issue}/comments`, { body: many(made++) });
  if (text) {
    if (round === 0) say(`   ${await count("comment_blocks", "comment_id", text.id)} parts`);
    await run("edit of it that changes each part", on, "PATCH", `/api/v1/comments/${text.id}`, { body: many(made++) });
  }
  await sleep(3000);
  if (round % 2 === 1) say(`open: ${JSON.stringify(await openRows())}`);
}
await set(true);
const [{ n }] = await sql`select count(*)::int as n from refs`;
say(`refs rows ${n}`);
const middle = (list: number[]) => Math.round([...list].sort((a, b) => a - b)[Math.floor(list.length / 2)] ?? 0);
for (const [name, { on, off }] of times) {
  say(`RESULT ${name}: with the triggers ${on.map(Math.round).join(" ")} (median ${middle(on)}), without ${off.map(Math.round).join(" ")} (median ${middle(off)}), adds ${middle(on) - middle(off)} ms`);
  check(`${name}: adds less than 3 s`, on.length > 0 && off.length > 0 && middle(on) - middle(off) < 3000);
}
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
const end = Date.now();
while ((await openRows()).length > 0 && Date.now() - end < 240_000) await sleep(1000);
say(`open after ${Math.round((Date.now() - end) / 1000)} s: ${JSON.stringify(await openRows())}`);
await head.stop();
process.exit(failures.length ? 1 : 0);
