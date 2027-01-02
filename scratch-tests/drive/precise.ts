import { openRows } from "./compare";
import { watchLocks } from "./load";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

const B = process.env.BINS as string;
const bytes = Number(process.env.BYTES ?? "1040000");
const pairs = Number(process.env.PAIRS ?? "8");
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const off = { DISPATCH_TABLE_COPIES: "off" };
await head.start(off);
await head.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
for (const key of ["K", "L"]) for (const letter of letters) {
  await head.must("POST", "/api/v2/projects", { key: key + letter, name: key + letter, default_assignee: "alice@example.com" });
  await Promise.all(Array.from({ length: 9 }, (_, n) => head.must("POST", "/api/v2/issues", { project: key + letter, title: `Target ${key}${letter} ${n}`, spec: "A.\n", force: true })));
}
const block = (key: string) => letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `${key}${letter}-${n + 1}`)).slice(0, 195).join(" ");
const dense = (key: string, blocks = Math.floor(bytes / (block(key).length + 4))) => Array.from({ length: blocks }, () => block(key)).join("\n\n");
const issue = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "One", spec: "A.\n", force: true })).key as string;
const followers = (await sql`select c.relname as on_table, t.tgname as name from pg_trigger t join pg_class c on c.oid = t.tgrelid where t.tgname ~ '^text_(links|editions)_(follow|changed)'`) as any[];
const set = async (on: boolean) => {
  for (const { on_table, name } of followers) await sql.unsafe(`alter table ${on_table} ${on ? "enable always" : "disable"} trigger ${name}`);
};
const middle = (list: number[]) => [...list].sort((a, b) => a - b)[Math.floor(list.length / 2)] ?? 0;
const mean = (list: number[]) => list.reduce((a, b) => a + b, 0) / list.length;
function compare(what: string, on: number[], without: number[]) {
  const gaps = on.map((ms, n) => ms - without[n]!);
  const spread = Math.sqrt(gaps.reduce((a, g) => a + (g - mean(gaps)) ** 2, 0) / (gaps.length - 1) / gaps.length);
  say(`RESULT ${what}: with ${on.map(Math.round).join(" ")}; without ${without.map(Math.round).join(" ")}; mean ${Math.round(mean(gaps))} ms more, standard error ${Math.round(spread)}, medians ${Math.round(middle(on) - middle(without))} ms apart`);
  return mean(gaps);
}
async function timed(method: string, path: string, payload: unknown) {
  const began = performance.now();
  const answer = await head.call(method, path, payload);
  const ms = performance.now() - began;
  if (answer.status >= 300) throw new Error(`${method} ${path}: ${answer.status} ${answer.text.slice(0, 300)}`);
  return { ms, json: answer.json };
}
const balanced = Array.from({ length: pairs }, (_, n) => (n % 2 ? [false, true] : [true, false]));

const first = await timed("POST", `/api/v1/issues/${issue}/messages`, { body: dense("K") });
const message = (first.json.id ?? first.json.message?.id) as string;
const [{ n: links }] = await sql`select count(*)::int as n from message_block_refs where message_id = ${message}`;
say(`a message with ${links} links`);

const one = await sql.reserve();
await one.unsafe(`create temporary table kept as select * from message_block_refs where message_id = '${message}'`);
const columns = (await one`select string_agg(quote_ident(attname), ', ' order by attnum) as names from pg_attribute where attrelid = 'public.message_block_refs'::regclass and attnum > 0 and not attisdropped and attgenerated = ''`)[0].names;
const rows = { on: [] as number[], off: [] as number[] };
for (const pair of balanced) for (const on of pair) {
  await set(on);
  const began = performance.now();
  await one.unsafe("begin");
  await one.unsafe(`delete from message_block_refs where message_id = '${message}'`);
  await one.unsafe(`insert into message_block_refs (${columns}) select ${columns} from kept`);
  await one.unsafe("commit");
  rows[on ? "on" : "off"].push(performance.now() - began);
}
const inRows = compare(`the rows of that message alone, each deleted and added again in one transaction`, rows.on, rows.off);
one.release();

const edits = { on: [] as number[], off: [] as number[] };
let turn = 0;
for (const pair of balanced) for (const on of pair) {
  await set(on);
  edits[on ? "on" : "off"].push((await timed("PATCH", `/api/v1/messages/${message}`, { body: dense(turn++ % 2 ? "K" : "L") })).ms);
}
const inEdits = compare("an edit of the message that replaces each link, no job runs", edits.on, edits.off);
check("the triggers alone add less than 3 s", inRows < 3000 && inEdits < 3000, `${Math.round(inRows)} and ${Math.round(inEdits)} ms`);
await set(true);

const after = { on: [] as number[], off: [] as number[] };
const waits = { on: [] as number[], off: [] as number[] };
for (const on of [true, false, false, true, true, false, false, true]) {
  await head.stop();
  await sql`delete from table_copy_open`;
  await head.start(on ? {} : off);
  await sleep(3000);
  const made = (await timed("POST", `/api/v1/issues/${issue}/messages`, { body: dense("K") })).json;
  const seen: { ms: number; at: number; waiting: string; holder: string }[] = [];
  const end = watchLocks(sql, seen);
  // The job tries its open texts each 30 seconds, so the edit starts when it has begun on this one.
  for (let n = 0; on && n < 400; n++) {
    const [{ n: done }] = await sql`select count(*)::int as n from text_links where from_id = ${made.id ?? made.message.id}`;
    if (done > 0) break;
    await sleep(100);
  }
  const ms = (await timed("PATCH", `/api/v1/messages/${made.id ?? made.message.id}`, { body: dense("L") })).ms;
  await end();
  after[on ? "on" : "off"].push(ms);
  const top = seen.sort((a, b) => b.ms - a.ms).slice(0, 3);
  waits[on ? "on" : "off"].push(top[0]?.ms ?? 0);
  say(`edit beside ${on ? "the jobs" : "no job"}: ${Math.round(ms)} ms; lock waits ${top.map(({ ms, waiting, holder }) => `${ms} ms [${waiting.replace(/\s+/g, " ").slice(0, 70)}] for [${holder.replace(/\s+/g, " ").slice(0, 90)}]`).join("; ") || "none"}`);
}
const beside = compare("an edit while the job copies the same message", after.on, after.off);
say(`RESULT longest lock wait beside the jobs ${Math.max(...waits.on)} ms, beside no job ${Math.max(...waits.off)} ms; together with the triggers' own cost about ${Math.round(Math.max(...waits.on) + inEdits)} ms`);
check("beside the jobs such an edit waits less than 3 s longer", beside + Math.max(0, inEdits) < 3000, `${Math.round(beside)} ms more than with the triggers alone, and the triggers ${Math.round(inEdits)} ms`);

await head.stop();
await head.start(off);
const sizes: [number, string][] = [];
for (const blocks of [57, 128, 256, 512, 1070]) {
  const made = await timed("POST", "/api/v2/issues", { project: "AAA", title: `Document ${blocks}`, spec: `# D\n\n${dense("K", blocks)}\n`, force: true });
  const [{ id }] = await sql`select id::text from artifacts where issue_key = ${made.json.key} order by created_at limit 1`;
  let count = -1;
  for (let last = -2, same = 0; same < 10; ) {
    count = (await sql`select count(*)::int as n from block_refs where artifact_id = ${id}::uuid`)[0].n;
    same = count === last && count > 0 ? same + 1 : 0;
    last = count;
    await sleep(1000);
  }
  say(`${made.json.key}: ${count} links in the index, saved in ${Math.round(made.ms)} ms`);
  sizes.push([count, id]);
}
await sql`analyze`;
for (const [count, id] of sizes) {
  const ms: number[] = [];
  for (let more = true; more && ms.length < 60; ) {
    const began = performance.now();
    more = (await sql`select text_links_follow('artifact', ${id}::uuid, true) as more`)[0].more;
    ms.push(performance.now() - began);
  }
  const [{ n }] = await sql`select count(*)::int as n from text_links where from_id = ${id}::uuid`;
  say(`RESULT a document with ${count} links: ${ms.length} steps, first ${Math.round(ms[0]!)} ms, longest ${Math.round(Math.max(...ms))} ms, and the limit is 2000 ms; ${n} links copied with no limit`);
}
say(`open ${JSON.stringify(await openRows())}`);
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
