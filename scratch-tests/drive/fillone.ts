import { existsSync, readFileSync } from "node:fs";
import { openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus, work } from "./rig";

// One text with very many links among small ones: does the first pass end, and does the comparison after it?
const B = process.env.BINS as string;
const blocks = Number(process.env.BLOCKS ?? "1070");
const kind = (process.env.KIND ?? "artifact") as "artifact" | "comment" | "message";
const most = Number(process.env.WATCH ?? "900") * 1000;
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await head.start({ DISPATCH_TABLE_COPIES: "off" });
for (const key of ["AAA", "ZZZ"]) await head.must("POST", "/api/v2/projects", { key, name: key, default_assignee: "alice@example.com" });
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
for (const letter of letters) {
  await head.must("POST", "/api/v2/projects", { key: `K${letter}`, name: `K${letter}`, default_assignee: "alice@example.com" });
  await Promise.all(Array.from({ length: 9 }, (_, n) => head.must("POST", "/api/v2/issues", { project: `K${letter}`, title: `Target ${letter} ${n}`, spec: "A.\n", force: true })));
}
const block = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `K${letter}-${n + 1}`)).slice(0, 195).join(" ");
const dense = Array.from({ length: blocks }, () => block).join("\n\n");
const big = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "Big", spec: kind === "artifact" ? `# D\n\n${dense}\n` : "A.\n", force: true })).key as string;
let id = "";
if (kind === "artifact") id = (await sql`select id::text from artifacts where issue_key = ${big} order by created_at limit 1`)[0].id;
else {
  const made = await head.must("POST", `/api/v1/issues/${big}/${kind}s`, { body: dense });
  id = made.id ?? made[kind].id;
}
for (let n = 0; n < 20; n++) await head.must("POST", "/api/v2/issues", { project: "ZZZ", title: `Small ${n}`, spec: `See KA-1 and KB-${1 + (n % 9)}.\n`, force: true });
const [table, column] = { artifact: ["block_refs", "artifact_id"], comment: ["comment_block_refs", "comment_id"], message: ["message_block_refs", "message_id"] }[kind] as [string, string];
let links = 0;
for (let last = -2, same = 0; same < 10; await sleep(1000)) {
  links = (await sql.unsafe(`select count(*)::int as n from ${table} where ${column} = '${id}'`))[0].n;
  const all = (await sql`select count(*)::int as n from block_refs`)[0].n;
  same = links + all === last && links > 0 ? same + 1 : 0;
  last = links + all;
}
await head.stop();
await sql`truncate text_links`;
await sql`delete from table_copy_open where copy = 'text_links'`;
await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy = 'text_links'`;
await sql`vacuum analyze`;
const [{ n: small }] = await sql`select count(distinct r.artifact_id)::int as n from block_refs r join artifacts a on a.id = r.artifact_id where a.issue_key like 'ZZZ-%'`;
say(`a ${kind} on ${big} with ${links} links, and ${small} small documents behind it`);
const log = `${work}/logs/head.log`;
const from = existsSync(log) ? readFileSync(log, "utf8").length : 0;
await head.start();
const began = Date.now();
const at: Record<string, number> = {};
let shown = 0, place = "";
while (Date.now() - began < most && !at.compared) {
  const [row] = await sql`select place -> 'fill' as fill, place ->> 'texts' as texts, copied_at is not null as filled from table_copies where copy = 'text_links'`;
  const [{ n }] = await sql`select count(distinct l.from_id)::int as n from text_links l join artifacts a on a.id = l.from_id where l.from_kind = 'artifact' and a.issue_key like 'ZZZ-%'`;
  const now = JSON.stringify([row.fill?.walk, row.fill?.owner === big ? "the big one" : "", row.filled]);
  if (now !== place) say(`   after ${Date.now() - began} ms: ${(place = now)}`);
  if (row.filled) at.filled ??= Date.now() - began;
  if (n === small) at.small ??= Date.now() - began;
  const lines = readFileSync(log, "utf8").slice(from).split("\n").filter((l) => l.includes("table copy") && l.includes('"copy":"text_links"'));
  for (const line of lines.slice(shown)) say(`   ${line.slice(0, 330)}`);
  shown = lines.length;
  if (lines.some((l) => l.includes("a table copy is compared"))) at.compared = Date.now() - began;
  await sleep(200);
}
const [{ have }] = await sql`select count(*)::int as have from text_links where from_id = ${id}::uuid and block_id <> ''`;
const [{ counts, equal }] = await sql`select counts, compared_at is not null as equal from table_copies where copy = 'text_links'`;
say(`RESULT a ${kind} with ${links} links: ${have} copied; the small documents behind it ${at.small === undefined ? "NEVER all copied" : `copied after ${at.small} ms`}; the first pass ${at.filled === undefined ? `did NOT end in ${Date.now() - began} ms` : `ended after ${at.filled} ms`}; the comparison ${at.compared === undefined ? "did NOT end" : `ended after ${at.compared} ms, equal ${equal}, ${JSON.stringify(counts)}`}; open ${JSON.stringify(await openRows())}`);
check("the small documents behind it are copied", at.small !== undefined);
check("the first pass ends", at.filled !== undefined);
check("the comparison ends", at.compared !== undefined);
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
