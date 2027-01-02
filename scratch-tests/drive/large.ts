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
for (let round = 0; round < rounds * 2; round++) {
  const on = round % 4 === 0 || round % 4 === 3;
  await set(on);
  for (const perBlock of [1, 40]) {
    const first = 1000 + made++ * 60_000;
    await run(`new issue, a spec full of links, ${perBlock} each block`, on, "POST", "/api/v2/issues", { project: "AAA", title: `Large ${round} ${perBlock}`, spec: `# L\n\n${links(first, perBlock, bytes)}\n`, force: true });
    const comment = await run(`new comment full of links, ${perBlock} each block`, on, "POST", `/api/v1/issues/${issue}/comments`, { body: links(first, perBlock, bytes) });
    if (comment) await run(`edit that replaces each link, ${perBlock} each block`, on, "PATCH", `/api/v1/comments/${comment.id}`, { body: links(1000 + made++ * 60_000, perBlock, bytes) });
    const small = links(first, perBlock, Math.min(bytes, 1900 * 20));
    const under = await run(`new comment just under 2,000 links, ${perBlock} each block`, on, "POST", `/api/v1/issues/${issue}/comments`, { body: small });
    if (under) await run(`edit of it that replaces each link, ${perBlock} each block`, on, "PATCH", `/api/v1/comments/${under.id}`, { body: links(first + 30_000, perBlock, 1900 * 20) });
    await sleep(2000);
  }
  for (const most of [Math.min(bytes, 120_000), bytes]) {
    const body = parts(made++, most);
    const count = body.split("\n\n").length;
    const text = await run(`new comment of ${count > 100_000 ? "the most" : "many"} small parts`, on, "POST", `/api/v1/issues/${issue}/comments`, { body });
    if (text) await run(`edit of it that changes each part (${count > 100_000 ? "the most" : "many"})`, on, "PATCH", `/api/v1/comments/${text.id}`, { body: parts(made++, most) });
    if (round === 0) say(`${count} parts`);
    await sleep(2000);
  }
  if (round % 2 === 1) say(`open: ${JSON.stringify(await openRows())}`);
}
await set(true);
const [{ n }] = await sql`select count(*)::int as n from refs`;
say(`refs rows ${n}`);
const middle = (list: number[]) => Math.round([...list].sort((a, b) => a - b)[Math.floor(list.length / 2)] ?? 0);
for (const [name, { on, off }] of times) {
  say(`RESULT ${name}: with the triggers ${on.map(Math.round).join(" ")} (median ${middle(on)}), without ${off.map(Math.round).join(" ")} (median ${middle(off)}), adds ${middle(on) - middle(off)} ms`);
  check(`${name}: adds less than 3 s`, on.length > 0 && middle(on) - middle(off) < 3000);
}
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
await head.stop();
process.exit(failures.length ? 1 : 0);
