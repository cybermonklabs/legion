import { writeFileSync } from "node:fs";
import { copies, editionsDiff, linksDiff, openRows } from "./compare";
import { burst, fills, holder, holds, load, madeOn, pool, refusals, type Sample, samples, summary, timed, waits, watchHolds, watchLocks } from "./load";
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

// c-moved-over, version 16: no save waits over 3 seconds longer than the longest save of its kind by two servers of the
// build before alone. Among them are comments of 8,000 parts that both builds save at one time.
const second = new Server("second", `${B}/dispatch-base`, 13714);
let salt = 0;
const text = (parts: number) => {
  salt++;
  return Array.from({ length: parts }, (_, n) => `${((salt * 7919 + n) % 1_679_616).toString(36)} ${"word ".repeat(23)}`.trim()).join("\n\n");
};
const own = { base: pool.issues[8] as string, other: pool.issues[9] as string };
const gap = Number(process.env.GAP ?? "0");
// Each size as "parts:edits". A comment with more than 2,000 rows of parts, removed ones counted, is left to the job.
const sizes = (process.env.SIZES ?? "8000:3").split(",").map((size) => size.split(":").map(Number) as [number, number]);
const isBig = (op: string) => /^comment\.\d+\./.test(op);
// The comment that many edit gets a new one in its place now and then, so that its removed parts do not pass the border.
const fresh = async (done: () => boolean) => {
  for (let n = 0; !done(); n++) {
    if (n % 200 === 199) {
      const made = await base.must("POST", `/api/v1/issues/${pool.issues[0]}/comments`, { body: "A comment that many edit at one time." });
      pool.hot = { id: made.id, issue: pool.issues[0] as string, body: "" };
    }
    await sleep(200);
  }
};
// Long questions, which the trigger leaves to the job too: one kind that comes over 100 parts by its edits, since each that
// drops six of the eight options leaves them as removed parts, and one question with more
// than 300 events. They stand on two issues without a large comment.
const longAsks = Boolean(process.env.LONG_ASKS);
const askOn = { parts: pool.issues[7] as string, events: pool.issues[6] as string };
const many = (parts: number) => {
  salt++;
  return Array.from({ length: parts }, (_, n) => ({ label: `Choice ${((salt * 7919 + n) % 1_679_616).toString(36)}` }));
};
const ask = async (issue: string, question: string) => {
  const made = await base.must("POST", `/api/v1/issues/${issue}/asks`, { question, options: [{ label: "Yes" }, { label: "No" }] });
  return String(made.id ?? made.ask?.id);
};
let often = "";
let oftenEdits = 0;
const mostEvents = Number(process.env.EVENTS ?? "1000000");
const askMarks = new Set<string>();
const questions = async (phase: () => string, server: Server, done: () => boolean) => {
  if (!longAsks) return;
  often ||= await ask(askOn.events, "Which of the two?");
  const longOnes = (async () => {
    while (!done()) {
      if (!server.up) { await sleep(100); continue; }
      const made = await timed(phase(), server, "ask.long.create", "POST", `/api/v1/issues/${askOn.parts}/asks`, { question: "Which of these many?", options: many(8) });
      const id = made.json?.id ?? made.json?.ask?.id;
      for (let n = 0; id && n < 80 && !done(); n++) {
        await sleep(100);
        await timed(phase(), server, "ask.long.edit", "PATCH", `/api/v1/asks/${id}`, { options: many(n % 2 ? 8 : 2) });
      }
      await sleep(200);
    }
  })();
  for (let n = 0; !done(); n++) {
    if (++oftenEdits > mostEvents) {
      oftenEdits = 0;
      often = await ask(askOn.events, "Which of the two?");
    }
    if (server.up) await timed(phase(), server, "ask.events.edit", "PATCH", `/api/v1/asks/${often}`, { question: `Which of the two, in turn ${server.name} ${n}?` });
    await sleep(100);
  }
  await longOnes;
};
// Small comments saved all the time on the issues of the large comments and of the long questions. The load makes new issues
// and spreads its saves over them, so without these few small saves would stand beside the large texts.
const steady = async (phase: () => string, server: Server, done: () => boolean) => {
  const on = [own.base, own.other, ...(longAsks ? [askOn.parts, askOn.events] : [])];
  await Promise.all(on.map(async (issue) => {
    while (!done()) {
      if (!server.up) { await sleep(100); continue; }
      const made = await timed(phase(), server, "small.create", "POST", `/api/v1/issues/${issue}/comments`, { body: `A small comment beside the large texts of dispatch://${issue}.` });
      await sleep(250);
      if (made.json?.id && !done()) await timed(phase(), server, "small.edit", "PATCH", `/api/v1/comments/${made.json.id}`, { body: `An edited small comment beside dispatch://${issue}.` });
      await sleep(250);
    }
  }));
};
const watchMarks = async (done: () => boolean) => {
  while (!done()) {
    for (const row of await sql`select coalesce((select string_agg(id || ' ' || why || ' ' || coalesce(detail, ''), ',') from table_copy_open where kind = 'ask'), '') as open`.catch(() => [])) for (const mark of String(row.open).split(",").filter(Boolean)) askMarks.add(mark);
    await sleep(100);
  }
};
const big = async (phase: () => string, server: Server, done: () => boolean) => {
  const issue = server === base ? own.base : own.other;
  for (let n = 0; !done(); n++) {
    if (!server.up) {
      await sleep(100);
      continue;
    }
    const [parts, edits] = sizes[n % sizes.length] as [number, number];
    const made = await timed(phase(), server, `comment.${parts}.create`, "POST", `/api/v1/issues/${issue}/comments`, { body: text(parts) });
    await sleep(gap);
    const id = made.json?.id;
    for (let edit = 0; id && edit < edits && !done(); edit++) {
      await timed(phase(), server, `comment.${parts}.edit`, "PATCH", `/api/v1/comments/${id}`, { body: text(parts) });
      await sleep(gap);
    }
    if (id && Math.floor(n / sizes.length) % 2 === 1 && !done()) await timed(phase(), server, `comment.${parts}.delete`, "DELETE", `/api/v1/comments/${id}`);
  }
};
// The judge: each kind of save against the longest of its kind by two servers of the build before alone. A save belongs
// to an issue, and the large comments stand on two of them, so the saves on the other issues are judged on their own too.
const good = (sample: Sample) => sample.status > 0 && sample.status < 300;
const issueOf = new Map<string, string>();
const learnIssues = async () => {
  for (const [id, issue] of madeOn) issueOf.set(id, issue);
  for (const row of await sql`select c.id::text as id, coalesce(c.issue_key, a.issue_key, 'no issue') as issue from comments c left join artifacts a on a.id = c.artifact_id
    union all select id::text, issue_key from asks union all select id::text, coalesce(issue_key, 'no issue') from artifacts`) if (row.issue) issueOf.set(row.id, row.issue);
};
const where = (sample: Sample) => {
  const path = sample.path ?? "";
  const named = /\/issues\/([A-Z]+-\d+)\//.exec(path)?.[1] ?? issueOf.get(/[0-9a-f]{8}-[0-9a-f-]{27}/.exec(path)?.[0] ?? "");
  return named ?? (path.includes("/agents/") || path === "/api/v2/issues" ? "no issue" : "not known");
};
const onLarge = (sample: Sample) => [own.base, own.other].includes(where(sample));
const before = (of: (sample: Sample) => boolean) => {
  const longest = new Map<string, number>();
  for (const sample of samples) if (sample.phase === "two-of-the-build-before" && good(sample) && of(sample)) longest.set(sample.op, Math.max(longest.get(sample.op) ?? 0, sample.ms));
  return longest;
};
const judge = (of: Sample[], among: (sample: Sample) => boolean = () => true) => {
  const limit = before(among);
  const mine = of.filter((sample) => good(sample) && among(sample));
  const table = [...new Set(mine.map(({ op }) => op))].sort().map((op) => {
    const saves = mine.filter((sample) => sample.op === op).sort((x, y) => y.ms - x.ms);
    return { op, before: limit.has(op) ? Math.round(limit.get(op) as number) : null, saves: saves.length, longest: Math.round(saves[0]?.ms ?? 0), on: where(saves[0] as Sample) };
  });
  return { table, late: table.filter(({ before, longest }) => before !== null && longest > before + 3000), unknown: table.filter(({ before }) => before === null).map(({ op }) => op) };
};
await indexSettled();
summary(["seed"]);

const jobsOff = Boolean(process.env.JOBS_OFF);
const unwatch = watchLocks();
const unwatchHolds = process.env.HOLDS ? await watchHolds([own.base, own.other]) : undefined;
say("== two servers of the build before alone");
await second.start();
let phase = "two-of-the-build-before";
let stopAt = Date.now() + Number(process.env.BEFORE_SECONDS ?? "75") * 1000;
const passed = () => Date.now() > stopAt;
await Promise.all([load(() => phase, () => [base, second], workers, passed), big(() => phase, base, passed), big(() => phase, second, passed), fresh(passed), questions(() => phase, base, passed), questions(() => phase, second, passed), steady(() => phase, base, passed), steady(() => phase, second, passed)]);
await indexSettled();
await second.stop();

say("== this build's migrate while the build before saves, then both builds while the jobs run");
phase = "head-migrates";
const changeFrom = Date.now();
let finish = false;
const over = () => finish;
const running = Promise.all([load(() => phase, () => [base, head], workers, over), big(() => phase, base, over), big(() => phase, head, over), fresh(over), questions(() => phase, base, over), questions(() => phase, head, over), steady(() => phase, base, over), steady(() => phase, head, over), watchMarks(() => finish || !longAsks)]);
await sleep(3000);
const migrated = await head.migrate();
say(`migrate took ${migrated.ended - migrated.began} ms`);
for (const line of migrated.log.split("\n").filter((line) => /again|timeout|waited|lock/i.test(line)).slice(-14)) say(`   migrate: ${line.slice(0, 420)}`);
const during = samples.filter((sample) => sample.at < migrated.ended && sample.at + sample.ms > migrated.began);
check("the build before saves during migrate", during.length > 0, `${during.length} saves, longest ${Math.round(Math.max(0, ...during.map(({ ms }) => ms)))} ms`);
await sleep(8000);
phase = "head-starts";
await head.start(jobsOff ? { DISPATCH_TABLE_COPIES: "off" } : {});
phase = "both-copying";
let told = 0;
const state = async () => {
  const open = await sql`select copy, why, detail, count(*)::int as n from table_copy_open group by 1, 2, 3 order by 1, 2, 3`;
  const at = await sql`select copy, copied_at, place->'fill' as fill from table_copies where copy in ('text_links', 'text_editions')`;
  return `${JSON.stringify(at)} open ${JSON.stringify(open)}`;
};
const filled = await waitFor("both copies", Number(process.env.FILL_SECONDS ?? "240"), async () => {
  if (Date.now() - told > 20_000) (told = Date.now()), say(`   the copies: ${(await state()).slice(0, 700)}`);
  return (await copies()).every((row) => row.copied_at);
}).then(() => true, () => false);
if (!filled) say(`NOT FILLED under this load: ${(await state()).slice(0, 900)}`);
const eightWhile = samples.filter(({ phase, op }) => phase === "both-copying" && isBig(op)).length;
say(`${filled ? "both tables filled" : "the load goes on with the copy still open"}; ${eightWhile} large saves in this phase`);
phase = "both-copied";
stopAt = Math.max(Date.now() + Number(process.env.AFTER_SECONDS ?? "90") * 1000, changeFrom + Number(process.env.BEFORE_SECONDS ?? "75") * 1000);
while (!passed()) await sleep(200);
finish = true;
await running;
await unwatch();
await unwatchHolds?.();
if (jobsOff) {
  await head.stop();
  await head.start();
}
if (!filled) {
  const took = await waitFor("both copies without load", limitSeconds, async () => (await copies()).every((row) => row.copied_at));
  say(`both tables filled ${took} ms after the load had ended`);
}
for (const sample of samples.filter(({ phase, op }) => phase === "head-migrates" && !isBig(op)).sort((a, b) => b.ms - a.ms).slice(0, 12)) say(`   during migrate: ${sample.op} on ${sample.build} ${Math.round(sample.ms)} ms at ${new Date(sample.at).toISOString().slice(11, 23)}, ${sample.status}`);
summary(["two-of-the-build-before", "head-migrates", "head-starts", "both-copying", "both-copied"]);

const after = samples.filter(({ phase }) => ["head-migrates", "head-starts", "both-copying", "both-copied"].includes(phase));
await learnIssues();
const result = judge(after);
const others = judge(after, (sample) => !onLarge(sample));
const notKnown = after.filter((sample) => where(sample) === "not known");
say(`the large comments stand on ${own.base} and ${own.other}; saves whose issue is not known: ${notKnown.length} ${JSON.stringify([...new Set(notKnown.map(({ op }) => op))])}`);
for (const row of result.table) {
  const other = others.table.find(({ op }) => op === row.op);
  say(`   kind ${row.op}: longest before ${row.before} ms, with the change ${row.longest} ms in ${row.saves} saves, on ${row.on}; on the other issues ${other ? `before ${other.before} ms, with the change ${other.longest} ms in ${other.saves} saves` : "none"}`);
}
check("no save on an issue without a large comment waits over 3 s longer than the longest of its kind there before", others.late.length === 0 && others.table.length > 12, JSON.stringify(others.late));
check("no save waits over 3 s longer than the longest of its kind by two servers of the build before alone", result.late.length === 0 && result.table.length > 15, JSON.stringify(result.late));
check("each kind has its longest save of the build before", result.unknown.length === 0, JSON.stringify(result.unknown));
if (longAsks) {
  const onAsks = judge(after, (sample) => [askOn.parts, askOn.events].includes(where(sample)));
  for (const row of onAsks.table) say(`   on the issues of the long questions, ${row.op}: longest before ${row.before} ms, with the change ${row.longest} ms in ${row.saves} saves`);
  check("no save on an issue with a long question waits over 3 s longer than the longest of its kind there before", onAsks.late.length === 0, JSON.stringify(onAsks.late));
  const why = new Map<string, number>();
  for (const mark of askMarks) why.set(mark.split(" ").slice(1).join(" "), (why.get(mark.split(" ").slice(1).join(" ")) ?? 0) + 1);
  const [sized] = await sql`select (select count(*) from (select from ask_blocks group by ask_id having count(*) > 100) x)::int as above_100_parts, (select max(n) from (select count(*) as n from ask_blocks group by ask_id) x)::int as most_parts,
    (select count(*) from events where type in ('ask.opened', 'ask.edited') and payload->>'id' = ${often})::int as events_of_one`;
  say(`long questions: ${JSON.stringify(sized)}; questions that waited for the job: ${JSON.stringify(Object.fromEntries(why))}`);
  check("the job got long questions of both sorts", [...why.keys()].filter((name) => name.startsWith("to_build")).length > 1, JSON.stringify([...why.keys()]));
}
for (const build of ["base", "head"]) for (const op of sizes.flatMap(([parts]) => ["create", "edit", "delete"].map((what) => `comment.${parts}.${what}`))) {
  const n = after.filter((sample) => sample.build === build && sample.op === op && good(sample)).length;
  check(`${build} did ${op} with the change`, n > 0, `${n}`);
}
const broken = after.filter(({ status }) => status === 0 || status >= 500);
check("no save fails", broken.length === 0, `${after.length} saves, ${broken.length} failed ${JSON.stringify(broken.slice(0, 8).map((sample) => ({ ...sample, on: where(sample), large: onLarge(sample) })))}`);
const refused = refusals(after);
check("no save is refused, but by Dispatch's rules for two writers that meet", Object.keys(refused.unusual).length === 0, `unusual ${JSON.stringify(refused.unusual)}; usual ${JSON.stringify(refused.usual)}`);

const spent = (phases: string[]) => {
  const at = samples.filter((sample) => phases.includes(sample.phase)).map((sample) => sample.at);
  return `${at.length} saves in ${Math.round((Math.max(...at) - Math.min(...at)) / 1000)} s`;
};
say(`even? before: ${spent(["two-of-the-build-before"])}; with the change: ${spent(["head-migrates", "head-starts", "both-copying", "both-copied"])}`);
const quantile = (ms: number[], part: number) => Math.round(ms.sort((a, b) => a - b)[Math.min(ms.length - 1, Math.floor(ms.length * part))] ?? 0);
for (const [name, small] of [["small saves", true], ["large comments", false]] as [string, boolean][]) for (const at of [["two-of-the-build-before"], ["head-migrates"], ["head-starts", "both-copying"], ["both-copied"]]) {
  const ms = samples.filter((sample) => at.includes(sample.phase) && good(sample) && isBig(sample.op) !== small).map((sample) => sample.ms);
  say(`   spread of ${name}, ${at.join("+")}: ${ms.length} saves, p50 ${quantile(ms, 0.5)}, p90 ${quantile(ms, 0.9)}, p99 ${quantile(ms, 0.99)}, p99.9 ${quantile(ms, 0.999)}, longest ${quantile(ms, 1)} ms, over 3 s ${ms.filter((n) => n > 3000).length}, over 5 s ${ms.filter((n) => n > 5000).length}`);
}
for (const phases of [["two-of-the-build-before"], ["head-migrates"], ["both-copying", "both-copied"]]) for (const sample of samples.filter((sample) => phases.includes(sample.phase) && !isBig(sample.op)).sort((a, b) => b.ms - a.ms).slice(0, 6)) {
  say(`   slow ${sample.op} on ${sample.build} ${Math.round(sample.ms)} ms in ${sample.phase} at ${new Date(sample.at).toISOString().slice(11, 23)}, issue ${where(sample)} (${onLarge(sample) ? "large" : "other"})`);
  for (const wait of waits.filter((wait) => wait.at >= sample.at - 50 && wait.at <= sample.at + sample.ms).sort((a, b) => b.ms - a.ms).slice(0, 4)) say(`      ${wait.ms} ms: ${wait.waiting.replace(/\s+/g, " ").slice(0, 90)} <- ${wait.holder.replace(/\s+/g, " ").slice(0, 260)}`);
}

if (unwatchHolds) {
  const [{ ended }] = await sql`select (extract(epoch from copied_at) * 1000)::float8 as ended from table_copies where copy = 'text_links'`;
  const [{ editions }] = await sql`select (extract(epoch from copied_at) * 1000)::float8 as editions from table_copies where copy = 'text_editions'`;
  const began = Math.min(...samples.filter((sample) => sample.phase === "both-copying").map((sample) => sample.at));
  const part = (at: number) => at < changeFrom ? "1 before" : at < began ? "2 migrate" : at < (ended ?? Infinity) ? "3 fill of the links" : at < (editions ?? Infinity) ? "4 after it, fill of the editions" : "5 after both fills";
  say(`   the fill of the links ended ${ended ? `${Math.round((ended - began) / 1000)} s` : "not at all"} and that of the editions ${editions ? `${Math.round((editions - began) / 1000)} s` : "not at all"} after the start of the jobs`);
  const loadSaves = samples.filter((sample) => ["two-of-the-build-before", "head-migrates", "head-starts", "both-copying", "both-copied"].includes(sample.phase) && good(sample));
  for (const name of [...new Set(loadSaves.map((sample) => part(sample.at)))].sort()) for (const large of [false, true]) {
    const ms = loadSaves.filter((sample) => part(sample.at) === name && isBig(sample.op) === large && onLarge(sample)).map((sample) => sample.ms);
    if (ms.length) say(`   saves on the two large issues, ${name}, ${large ? "comments of 1,000 parts and more" : "small"}: ${ms.length}, p50 ${quantile(ms, 0.5)}, p90 ${quantile(ms, 0.9)}, p99 ${quantile(ms, 0.99)}, longest ${quantile(ms, 1)} ms`);
  }
  const byKind = new Map<string, number[]>();
  for (const one of holds) byKind.set(`${part(one.from)}, ${holder(one)}`, [...(byKind.get(`${part(one.from)}, ${holder(one)}`) ?? []), one.to - one.from]);
  for (const [name, ms] of [...byKind].sort()) say(`   holds of the two large issues, ${name}: ${ms.length}, p50 ${quantile(ms, 0.5)}, p90 ${quantile(ms, 0.9)}, p99 ${quantile(ms, 0.99)}, longest ${quantile(ms, 1)} ms, over 1 s ${ms.filter((n) => n > 1000).length}`);
  const sizesOf = async (id: string) => id ? (await sql`select (select count(*) from comment_blocks where comment_id::text = ${id})::int as parts, (select count(*) from text_links where from_id::text = ${id})::int as links`)[0] : { parts: 0, links: 0 };
  for (const one of holds.filter((one) => holder(one) === "links job").sort((a, b) => b.to - b.from - (a.to - a.from)).slice(0, 25)) {
    const at = fills.findIndex((fill) => fill.at >= one.to - 30);
    const [was, now] = [fills[at - 1], fills[at]];
    const size = now && now.at < one.to + 400 ? await sizesOf(now.id) : undefined;
    say(`   a step of the links job held ${one.issue} for ${one.to - one.from} ms in ${part(one.from)}: ${size ? `up to ${was?.size ?? 1} texts, the last of them has ${size.parts} parts and ${size.links} links, the next step may take ${now?.size}` : "the place of the fill did not move, so a text from the list of the open ones"}`);
  }
  for (const one of holds.filter((one) => holder(one) === "editions job").sort((a, b) => b.to - b.from - (a.to - a.from)).slice(0, 12)) say(`   a step of the editions job held ${one.issue} for ${one.to - one.from} ms in ${part(one.from)}`);
  const words = new Map<string, number>();
  for (const one of holds.filter((one) => one.to - one.from > 300)) for (const [q, n] of one.seen) words.set(`${part(one.from)}, ${holder(one)}: ${q}`, (words.get(`${part(one.from)}, ${holder(one)}: ${q}`) ?? 0) + n * 12);
  for (const [q, ms] of [...words].sort((a, b) => b[1] - a[1]).slice(0, 36)) say(`   about ${ms} ms under the lock in ${q}`);
  for (const name of ["1 before", "3 fill of the links", "4 after it, fill of the editions", "5 after both fills"]) for (const sample of loadSaves.filter((sample) => part(sample.at) === name && !isBig(sample.op) && onLarge(sample)).sort((a, b) => b.ms - a.ms).slice(0, 7)) {
    const line = holds.filter((one) => one.issue === where(sample) && one.to > sample.at && one.from < sample.at + sample.ms).sort((a, b) => a.from - b.from);
    say(`   line of ${sample.op} on ${sample.build} ${Math.round(sample.ms)} ms in ${name}, issue ${where(sample)}: ${line.map((one) => `${holder(one)} ${Math.round(Math.min(one.to, sample.at + sample.ms) - Math.max(one.from, sample.at))}`).join(" > ")}`);
  }
}

const hold = Math.round((before(() => true).get("comment.edit") ?? 0) + 4000);
say(`== control: one save of a short text on an issue without a large comment is held for ${hold} ms`);
const short = await base.must("POST", `/api/v1/issues/${pool.issues[1]}/comments`, { body: "A short text." });
await sleep(1500);
await Promise.all([
  sql.begin(async (tx) => {
    await tx`select from comments where id = ${short.id}::uuid for update`;
    await sleep(hold);
  }),
  (async () => {
    await sleep(200);
    await timed("control", base, "comment.edit", "PATCH", `/api/v1/comments/${short.id}`, { body: "A short text, held." });
  })(),
]);
await learnIssues();
const control = samples.filter(({ phase }) => phase === "control");
say(`   the held save took ${control.map(({ ms, status }) => `${Math.round(ms)} ms, ${status}`).join("; ")}`);
const heldAll = judge(control);
const heldOther = judge(control, (sample) => !onLarge(sample));
check("control: the run names the held save, by both rules", heldAll.late.length === 1 && heldOther.late.length === 1 && heldAll.late[0]?.op === "comment.edit", JSON.stringify([heldAll.late, heldOther.late]));

say("== quiet: the comparison");
await indexSettled();
await waitFor("no open text", limitSeconds, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0).catch((error) => check("the open texts are done", false, String(error)));
const [large] = await sql`select count(*)::int as comments, sum(editions)::int as editions from (select b.comment_id, (select count(*) from text_editions e where e.comment_id = b.comment_id) as editions from comment_blocks b group by 1 having count(*) > 2000) x`;
say(`comments above 2,000 parts: ${JSON.stringify(large)}`);
const [most] = await sql`select max(n)::int as rows from (select count(*) as n from comment_blocks group by comment_id) x`;
say(`comments: the most rows of parts is ${most.rows}, with the sizes ${JSON.stringify(sizes)}`);
await ownComparison("at the end");
const links = await linksDiff(false);
check("text_links equals the old tables", links.differ.length === 0, `${links.rows} rows, ${links.differ.length} differ`);
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 1500)}`);
process.exit(failures.length === 0 ? 0 : 1);
