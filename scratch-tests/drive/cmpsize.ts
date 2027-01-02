import { existsSync, readFileSync } from "node:fs";
import { check, failures, say, Server, sleep, sql, startBus, work } from "./rig";

// Does the comparison of the real job get past one text with very many links? Each text alone.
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
const issue = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "One", spec: "A.\n", force: true })).key as string;
const block = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `K${letter}-${n + 1}`)).slice(0, 195).join(" ");
const dense = (blocks: number) => Array.from({ length: blocks }, () => block).join("\n\n");
const log = `${work}/logs/head.log`;
const read = () => (existsSync(log) ? readFileSync(log, "utf8") : "");
const tables = { artifact: ["block_refs", "artifact_id"], comment: ["comment_block_refs", "comment_id"], message: ["message_block_refs", "message_id"] } as const;
const results: Record<string, boolean> = {};
for (const [kind, blocks] of [["artifact", 0], ["artifact", 57], ["artifact", 129], ["artifact", 256], ["artifact", 512], ["comment", 129], ["comment", 512], ["comment", 1070], ["message", 1070], ["artifact", 1070]] as const) {
  const [table, column] = tables[kind];
  let id = "";
  if (blocks && kind === "artifact") {
    const made = await head.must("POST", "/api/v2/issues", { project: "AAA", title: `Document ${blocks}`, spec: `# D\n\n${dense(blocks)}\n`, force: true });
    id = (await sql`select id::text from artifacts where issue_key = ${made.key} order by created_at limit 1`)[0].id;
  } else if (blocks) {
    const made = await head.must("POST", `/api/v1/issues/${issue}/${kind}s`, { body: dense(blocks) });
    id = made.id ?? made[kind].id;
  }
  let links = 0;
  if (id) for (let last = -2, same = 0; same < 6; ) {
    links = (await sql.unsafe(`select count(*)::int as n from ${table} where ${column} = '${id}'`))[0].n;
    same = links === last && links > 0 ? same + 1 : 0;
    last = links;
    await sleep(1000);
  }
  await head.stop();
  await sql`truncate text_links`;
  await sql`delete from table_copy_open where copy = 'text_links'`;
  await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy = 'text_links'`;
  await sql`analyze`;
  const from = read().length;
  await head.start();
  const began = Date.now();
  let compared = -1, still = began, place = "", slowest = 0;
  while (Date.now() - began < 100_000) {
    const [row] = await sql`select place::text as place, copied_at is not null as filled, place ->> 'ended_at' as ended from table_copies where copy = 'text_links'`;
    if (row.place !== place) (place = row.place), (still = Date.now());
    const [{ ms }] = await sql`select coalesce(max(extract(epoch from clock_timestamp() - query_start) * 1000), 0)::int as ms from pg_stat_activity
      where state = 'active' and pid <> pg_backend_pid() and query like '%block_link as materialized%' and query like '%full join%'`;
    slowest = Math.max(slowest, ms);
    const line = read().slice(from).split("\n").find((l) => l.includes("a table copy is compared") && l.includes('"copy":"text_links"'));
    if (line && compared < 0) {
      compared = Date.now() - began;
      say(`   ${line.slice(0, 420)}`);
      break;
    }
    await sleep(50);
  }
  const lines = read().slice(from).split("\n").filter((l) => l.includes("table copy") && l.includes('"copy":"text_links"') && l.includes("ERROR"));
  const tally = new Map<string, number>();
  for (const l of lines) {
    const { message, error, texts } = JSON.parse(l);
    const what = `${message} ${error ?? JSON.stringify(texts ?? "")}`;
    tally.set(what, (tally.get(what) ?? 0) + 1);
  }
  const [{ open }] = await sql`select count(*)::int as open from table_copy_open where copy = 'text_links'`;
  const [{ have }] = await sql.unsafe(`select count(*)::int as have from text_links where from_id::text = '${id}' and block_id <> ''`);
  results[`${kind} ${blocks}`] = compared >= 0;
  say(`RESULT ${kind} with ${links} links: ${have === links ? "copied" : `${have} links copied`}, ${open} open; ${compared >= 0 ? `compared after ${compared} ms` : `NOT compared in ${Date.now() - began} ms, the place stood still for the last ${Date.now() - still} ms at ${place.slice(0, 200)}`}; slowest statement of the comparison seen ${slowest} ms; errors ${[...tally].map(([what, n]) => `${n}x ${what}`).join("; ") || "none"}`);
  await head.stop();
  if (id) {
    await sql.unsafe(`delete from ${table} where ${column} = '${id}'`);
    await sql`delete from refs where from_id = ${id}`;
  }
  await head.start(off);
}
check("the control with no large text is compared", results["artifact 0"] === true);
check("a document of 25,000 links is compared", results["artifact 129"] === true);
check("each text that Dispatch takes is compared", Object.values(results).every(Boolean), Object.entries(results).filter(([, ok]) => !ok).map(([name]) => name).join(", "));
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
