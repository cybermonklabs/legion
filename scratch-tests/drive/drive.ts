import { writeFileSync } from "node:fs";
import { copies, editionsDiff, linksDiff, movedDiff, openRows } from "./compare";
import { buildAgain, seedLost } from "./lost";
import { body, burst, load, pool, refusals, samples, summary, waits, watchLocks } from "./load";
import { oracle } from "./oracle";
import { check, failures, say, Server, sleep, sql, startBus, work } from "./rig";

const B = process.env.BINS as string;
const scale = Number(process.env.SCALE ?? "1");
const loadSeconds = Number(process.env.LOAD_SECONDS ?? "20");
const workers = Number(process.env.WORKERS ?? "6");
const limitSeconds = Number(process.env.LIMIT_SECONDS ?? "900");

await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
// Release 102.6.0, which still writes messages. The build before makes a comment of each.
const old = process.env.OLD ? new Server("old", `${B}/dispatch-old`, 13710) : undefined;
const first = old ?? base;
// The build before is release 102.6.0 itself: it writes messages beside this build, whose migrations carry them over.
const direct = Boolean(process.env.DIRECT);

const waitFor = async (what: string, seconds: number, ready: () => Promise<boolean>) => {
  const began = Date.now();
  while (Date.now() - began < seconds * 1000) {
    if (await ready()) return Date.now() - began;
    await sleep(200);
  }
  throw new Error(`waited ${seconds} s for ${what}`);
};
const indexSettled = () =>
  waitFor("the block index", limitSeconds, async () => {
    const [row] = await sql`select (select count(*) from comment_block_state where owed_at is not null)::int + (select count(*) from message_block_state where owed_at is not null and ${direct ? base.up : !old || old.up})::int as owed`;
    return row.owed === 0;
  });
async function sqlEqual(when: string, ignoreOpen: boolean) {
  const links = await linksDiff(ignoreOpen);
  const editions = await editionsDiff(ignoreOpen);
  check(`${when}: text_links equals the old tables`, links.differ.length === 0, `${links.rows} rows, ${links.differ.length} differ ${JSON.stringify(links.differ.slice(0, 4))}`);
  check(`${when}: text_editions equals the old tables`, editions.differ.length === 0, `${editions.rows} rows, ${editions.differ.length} differ ${JSON.stringify(editions.differ.slice(0, 6))}`);
  return { links, editions };
}
async function forceComparison() {
  await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
  await waitFor("both comparisons", limitSeconds, async () => (await copies()).every((row) => row.place?.compare_ended_at));
  return await copies();
}
async function ownComparison(when: string) {
  const rows = await forceComparison();
  const open = await openRows();
  check(`${when}: the comparison of each new table is clean`, rows.every((row) => row.compared_at) && open.length === 0,
    JSON.stringify({ rows: rows.map(({ copy, compared_at, counts }) => ({ copy, compared_at, counts })), open }));
  return open;
}

await first.start();
for (const key of ["AAA", "BBB"]) await first.must("POST", "/api/v2/projects", { key, name: key, default_assignee: "alice@example.com" });
for (let n = 0; n < 10; n++) {
  const issue = await first.must("POST", "/api/v2/issues", { project: n % 2 ? "AAA" : "BBB", title: `Issue ${n}`, spec: `# Issue ${n}\n\nA line.\n`, force: true });
  pool.issues.push(issue.key);
}
const hot = await first.must("POST", `/api/v1/issues/${pool.issues[0]}/comments`, { body: "A comment that many edit at one time." });
pool.hot = { id: hot.id, issue: pool.issues[0], body: "" };
say("seed: the first writes");
await burst("seed", [first], Math.round(600 * scale), workers);
const movedClean = async (when: string) => {
  if (!old && !direct) return;
  if (direct) await waitFor("each message is a comment", 180, async () => (await movedDiff()).count.no_comment === 0).catch((error) => say(String(error)));
  const { count, links, editions } = await movedDiff();
  for (const { id } of [...new Map(links.map((row: any) => [row.id, row])).values()].slice(0, 3) as any[]) {
    say(`MISSING ${id}`);
    for (const [what, rows] of Object.entries({
      bodies: await sql`select m.body = c.body as same, c.body, m.created_at, m.edited_at, c.edited_at as comment_edited_at from messages m join comments c on c.id = m.id where m.id = ${id}::uuid`,
      states: await sql`select (select to_jsonb(s) from message_block_state s where s.message_id = ${id}::uuid) as message, (select to_jsonb(s) from comment_block_state s where s.comment_id = ${id}::uuid) as comment`,
      message_parts: await sql`select block_id, position, changed_at, removed_at, excerpt from message_blocks where message_id = ${id}::uuid order by block_id`,
      comment_parts: await sql`select block_id, position, changed_revision, changed_at, removed_at, excerpt from comment_blocks where comment_id = ${id}::uuid order by block_id`,
      message_links: await sql`select block_id, kind, to_kind, to_id from message_block_refs where message_id = ${id}::uuid order by 1, 2, 3, 4`,
      comment_links: await sql`select block_id, kind, to_kind, to_id from comment_block_refs where comment_id = ${id}::uuid order by 1, 2, 3, 4`,
      new_links: await sql`select block_id, kind, to_kind, to_id from text_links where from_kind = 'comment' and from_id = ${id}::uuid order by 1, 2, 3, 4`,
      history: await sql`select id::text as id, left(body, 160) as body, edited_at from post_body_history where comment_id = ${id}::uuid or message_id = ${id}::uuid order by id`.catch((error: unknown) => String(error).slice(0, 200)),
      events: await sql`select id::text as id, type, created_at, left(payload ->> 'body', 160) as body from events where payload ->> 'id' = ${id} order by id`,
    })) say(`   ${what}: ${JSON.stringify(rows).slice(0, 3000)}`);
  }
  check(`${when}: each message is a comment with its links and its edition`, count.messages > 0 && count.no_comment === 0 && links.length === 0 && editions.length === 0, `${JSON.stringify(count)} links missing ${links.length} ${JSON.stringify(links.slice(0, 3))} editions wrong ${editions.length} ${JSON.stringify(editions.slice(0, 3))}`);
};
const seedMessages = async (writer: Server) => {
  let next = 0;
  const messages = Number(process.env.MESSAGES ?? "1500");
  await Promise.all(Array.from({ length: 12 }, async () => {
    while (next < messages) {
      const at = next++;
      const issue = pool.issues[at % pool.issues.length];
      let words = at % 300 === 0 ? Array.from({ length: 300 }, () => body(1)).join("\n\n") : body();
      const id = (await writer.must("POST", `/api/v1/issues/${issue}/messages`, { body: words })).id;
      for (let edit = 0; edit < [0, 0, 0, 1, 3][at % 5]; edit++) await writer.must("PATCH", `/api/v1/messages/${id}`, { body: (words = `${body(1)}\n\n${words}`) });
      if (at % 31 === 0) await writer.must("DELETE", `/api/v1/messages/${id}`);
      else pool.messages.push({ id, issue, body: words, by: writer.name });
    }
  }));
};
if (direct) {
  await seedMessages(base);
  await indexSettled();
}
if (old) {
  say("== the build before moves the messages while release 102.6.0 saves");
  await seedMessages(old);
  await indexSettled();
  let over = false;
  const beside = load(() => "seed-moves", () => [old, base], workers, () => over);
  const took = await base.migrate();
  say(`its migrate took ${took.ended - took.began} ms: ${took.log.split("\n").filter((line) => /moved posts/.test(line)).map((line) => line.slice(0, 300)).join(" | ")}`);
  await base.start();
  await sleep(loadSeconds * 300);
  over = true;
  await beside;
  await indexSettled();
  await old.stop();
  summary(["seed-moves"]);
}
const many = Array.from({ length: 2600 }, (_, n) => `dispatch://${pool.issues[0]}/artifact/gone-${n}`);
const large = [
  await base.must("POST", `/api/v1/issues/${pool.issues[1]}/comments`, { body: Array.from({ length: 26 }, (_, n) => many.slice(n * 100, n * 100 + 100).join(" ")).join("\n\n") }),
  await base.must("POST", `/api/v1/issues/${pool.issues[1]}/comments`, { body: Array.from({ length: 2300 }, (_, n) => `Part ${n}.`).join("\n\n") }),
];
say(`large comments ${large.map(({ id }) => id).join(" ")}`);
const wide = await base.must("POST", `/api/v1/issues/${pool.issues[2]}/comments`, { body: "start" });
for (let n = 0; n < Math.round(30 * Math.max(1, scale)); n++)
  await base.must("PATCH", `/api/v1/comments/${wide.id}`, { body: Array.from({ length: 300 }, (_, part) => `Edition ${part % 7 === n % 7 ? n : 0}, part ${part}: ${"many words of this part ".repeat(12)}`).join("\n\n") });
say(`wide comment ${wide.id}`);
await seedLost(base, pool.issues[3]);
await indexSettled();
if (process.env.DRY) {
  say(`DRY refusals ${JSON.stringify(refusals(samples))}`);
  process.exit(0);
}
summary(["seed"]);

say("== the build before alone, under load");
let phase = "base-alone";
let stopAt = Date.now() + loadSeconds * 1000;
await load(() => phase, () => [base], workers, () => Date.now() > stopAt);

say("== this build's migrate while the build before saves");
phase = "head-migrates";
const unwatch = watchLocks();
let finish = false;
const running = load(() => phase, () => [base, head], workers, () => finish);
await sleep(1000);
const [{ n: migrationsBefore }] = await sql`select count(*)::int as n from schema_migrations`.catch(() => [{ n: -1 }]);
const migrated = await head.migrate();
const [{ n: migrationsAfter }] = await sql`select count(*)::int as n from schema_migrations`.catch(() => [{ n: -1 }]);
const [{ n: followers }] = await sql`select count(*)::int as n from pg_trigger where tgname ~ '^text_(links|editions)_follow' and tgenabled = 'A'`;
say(`migrate took ${migrated.ended - migrated.began} ms, ${migrationsAfter - migrationsBefore} migrations, ${followers} triggers that follow`);
phase = "migrated-alone";
await sleep(Math.max(4000, loadSeconds * 300));
{
  const during = samples.filter((sample) => sample.at < migrated.ended && sample.at + sample.ms > migrated.began);
  const ops: Record<string, number> = {};
  for (const { op } of during) ops[op] = (ops[op] ?? 0) + 1;
  const has = (word: RegExp) => Object.keys(ops).some((op) => word.test(op));
  check("the build before saves, edits and deletes during migrate", has(/create/) && has(/edit/) && has(/delete/), `${during.length} writes, longest ${Math.round(Math.max(0, ...during.map(({ ms }) => ms)))} ms ${JSON.stringify(ops)}`);
}
say("== this build starts under load");
phase = "head-starts";
await head.start();
phase = "both-copying";
let killed = false;
for (let n = 0; n < 1200; n++) {
  const row = (await copies()).find(({ copy }) => copy === "text_editions");
  if (row?.copied_at) break;
  if (row && Object.keys(row.place ?? {}).length > 0) {
    await head.stop("SIGKILL");
    killed = true;
    say(`killed this build in the fill at ${JSON.stringify(row.place)}`);
    break;
  }
  await sleep(10);
}
if (!killed) {
  say("the fill of text_editions ended before the kill");
  await head.stop();
}
await sleep(2000);
await head.start();
await waitFor("both copies", limitSeconds, async () => (await copies()).every((row) => row.copied_at));
say(`both tables filled: ${JSON.stringify((await copies()).map(({ copy, counts }) => ({ copy, counts })))}`);
phase = "both-copied";
stopAt = Date.now() + loadSeconds * 1000;
while (Date.now() < stopAt) await sleep(200);
await waitFor("a first comparison under load", limitSeconds, async () => (await copies()).every((row) => row.place?.compare_ended_at));
say(`compared under load: ${JSON.stringify((await copies()).map(({ copy, compared_at, counts }) => ({ copy, compared_at, counts })))} open ${JSON.stringify(await openRows())}`);
finish = true;
await running;
summary(["base-alone", "head-migrates", "migrated-alone", "head-starts", "both-copying", "both-copied"]);

say("== quiet: this build's comparison and mine");
await indexSettled();
await waitFor("no open text", limitSeconds, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0).catch((error) => check("the open texts are done", false, String(error)));
await ownComparison("after the change-over");
await sqlEqual("after the change-over", false);
await movedClean("after the change-over");
await oracle("after the change-over", base, head);
await buildAgain("after the change-over", [base, head]);
await indexSettled();
await waitFor("no open text", limitSeconds, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0).catch((error) => check("the open texts are done", false, String(error)));
await ownComparison("after the second build");
await sqlEqual("after the second build", false);

say("== this build stops, the build before goes on alone");
await head.stop();
phase = "base-after";
stopAt = Date.now() + loadSeconds * 1000;
await load(() => phase, () => [base], workers, () => Date.now() > stopAt);
await indexSettled();
summary(["base-after"]);
say(`open while only the build before runs: ${JSON.stringify(await openRows())}`);
await sqlEqual("the build before alone", true);
await oracle("the build before alone", base, undefined);

say("== this build comes back");
await head.start();
phase = "both-again";
stopAt = Date.now() + loadSeconds * 500;
await load(() => phase, () => [base, head], workers, () => Date.now() > stopAt);
await indexSettled();
await waitFor("no open text", limitSeconds, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0).catch((error) => check("the open texts are done", false, String(error)));
await ownComparison("after the return");
await sqlEqual("after the return", false);
await buildAgain("after the return");
await ownComparison("after the last build");
await sqlEqual("after the last build", false);
await movedClean("after the last build");
summary(["both-again"]);
await unwatch();
waits.sort((a, b) => b.ms - a.ms);
for (const wait of waits.filter(({ ms }) => ms > 400).slice(0, 25)) say(`   lock wait ${wait.ms} ms at ${new Date(wait.at).toISOString().slice(11, 23)}: ${wait.waiting.replace(/\s+/g, " ").slice(0, 90)} <- ${wait.holder.replace(/\s+/g, " ").slice(0, 260)}`);
const jobs = waits.filter(({ holder }) => /text_links|text_editions|table_cop/.test(holder));
say(`lock waits seen: ${waits.length}, longest ${waits[0]?.ms ?? 0} ms (${waits[0]?.holder.replace(/\s+/g, " ")}); behind the copies: ${jobs.length}, longest ${jobs[0]?.ms ?? 0} ms (${jobs[0]?.holder.replace(/\s+/g, " ")})`);

if (process.env.CONTROLS !== "0") {
  const { controls } = await import("./controls");
  await controls(base, head, { ownComparison, sqlEqual, forceComparison, indexSettled, waitFor });
}

const writes = samples.filter(({ phase }) => !phase.startsWith("seed"));
const longest = (names: string[]) => Math.round(Math.max(0, ...writes.filter(({ phase }) => names.includes(phase)).map(({ ms }) => ms)));
say(`longest save: ${longest(["base-alone"])} ms with the build before alone, ${longest(["head-migrates", "migrated-alone", "head-starts", "both-copying", "both-copied", "both-again"])} ms with both, ${longest(["base-after"])} ms with the build before alone after`);
const broken = writes.filter(({ status }) => status === 0 || status >= 500);
check("no save failed", broken.length === 0, `${writes.length} saves, ${broken.length} failed ${JSON.stringify(broken.slice(0, 5))}`);
const refused = refusals(writes);
check("no save is refused, but by Dispatch's rules for two writers that meet", Object.keys(refused.unusual).length === 0, `unusual ${JSON.stringify(refused.unusual)}; usual ${JSON.stringify(refused.usual)}; ${pool.cut} saves were cut off by the kill of their server`);
const ended: Record<string, number> = {};
for (const { op, status, build } of writes) if (status > 0 && status < 300) ended[`${op} ${build}`] = (ended[`${op} ${build}`] ?? 0) + 1;
say(`saves that went through: ${JSON.stringify(ended)}`);
check("no save waited 3 s", writes.every(({ ms }) => ms < 3000), `longest ${Math.round(Math.max(...writes.map(({ ms }) => ms)))} ms`);
writeFileSync(`${work}/samples.json`, JSON.stringify(samples));
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 1500)}`);
process.exit(failures.length === 0 ? 0 : 1);
