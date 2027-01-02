import { copies, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long a save of one issue waits at most while both copy jobs work on the texts of that issue.
const B = process.env.BINS as string;
const rounds = Number(process.env.ROUNDS ?? "4");
const bytes = Number(process.env.BYTES ?? "1040000");
const few = Number(process.env.FEW ?? "1");
await startBus(`${B}/natsd`, 13713);
const off = { DISPATCH_TABLE_COPIES: "off" };
const head = new Server("head", `${B}/dispatch-head`, 13712);
const second = new Server("second", `${B}/dispatch-head`, 13711);
await head.start(off);
await head.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
for (const letter of letters) {
  await head.must("POST", "/api/v2/projects", { key: `K${letter}`, name: `K${letter}`, default_assignee: "alice@example.com" });
  await Promise.all(Array.from({ length: 9 }, (_, n) => head.must("POST", "/api/v2/issues", { project: `K${letter}`, title: `Target ${letter} ${n}`, spec: "A.\n", force: true })));
}
const keys = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `K${letter}-${n + 1}`)).slice(0, 195).join(" ");
const dense = (most: number) => Array.from({ length: Math.max(1, Math.floor(most / (keys.length + 4))) }, () => keys).join("\n\n");
const many = (salt: number, most: number, parts: number) =>
  Array.from({ length: parts }, (_, n) => `${((salt * 7919 + n) % 1_679_616).toString(36)} ${"word ".repeat(Math.max(1, Math.floor(most / parts / 5) - 3))}`.trim()).join("\n\n");
const began = Date.now();
const hot = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "Hot", spec: `# Hot\n\n${dense(Number(process.env.SPEC_BLOCKS ?? "1060") * (keys.length + 4))}\n`, force: true })).key as string;
say(`${hot}: a spec with the most links`);
const comment = async (body: string) => (await head.must("POST", `/api/v1/issues/${hot}/comments`, { body })).id as string;
const reword = (id: string, body: string) => head.must("PATCH", `/api/v1/comments/${id}`, { body });
for (let n = 0; n < 3 * few; n++) {
  const id = await comment(many(n, bytes - 2000, 30_000));
  for (let k = 1; k <= 6; k++) await reword(id, many(n * 10 + k, bytes - 2000, 30_000));
}
say("three comments of the most parts, seven wordings each");
for (let n = 0; n < 6 * few; n++) {
  const id = await comment(many(n, 150_000, 300));
  for (let k = 1; k <= 30; k++) await reword(id, many(n * 50 + k, 150_000, 300));
}
say("six comments of 150 KB, 31 wordings each");
for (let n = 0; n < 30 * few; n++) await comment(dense(9 * (keys.length + 4)));
say("thirty comments just under 2,000 links");
for (let n = 0; n < 200 * few; n++) {
  const id = await comment(`Words ${n} with KA-1.`);
  for (let k = 0; k < 5; k++) await reword(id, `Words ${n}, wording ${k} with KB-${1 + (k % 9)}.`);
}
for (let last = -1, same = 0; same < 15; ) {
  const [{ n }] = await sql`select (select count(*) from block_refs)::int + (select count(*) from comment_block_state where owed_at is not null)::int as n`;
  same = n === last ? same + 1 : 0;
  last = n;
  await sleep(1000);
}
const [size] = await sql`select (select count(*) from block_refs)::int as document_links, (select count(*) from comment_block_refs)::int as comment_links, (select count(*) from comments)::int as comments,
  (select sum(revision) from comment_block_state)::int as wordings, (select count(*) from table_copy_open)::int as open`;
say(`the issue after ${Math.round((Date.now() - began) / 1000)} s: ${JSON.stringify(size)}`);

type Save = { at: number; ms: number; op: string; server: string };
async function saves(servers: Server[], over: () => boolean) {
  const list: Save[] = [];
  await Promise.all(servers.map(async (server) => {
    let id = "";
    for (let n = 0; !over(); n++) {
      if (!server.up) {
        await sleep(50);
        n = -1;
        continue;
      }
      const op = n % 4 === 0 ? "create" : n % 4 === 3 ? "delete" : "edit";
      const at = Date.now();
      const answer = op === "create" ? await server.call("POST", `/api/v1/issues/${hot}/comments`, { body: `A save ${n} with KC-1.` })
        : op === "edit" ? await server.call("PATCH", `/api/v1/comments/${id}`, { body: `A save ${n} with KD-2.` }) : await server.call("DELETE", `/api/v1/comments/${id}`);
      list.push({ at, ms: Date.now() - at, op, server: server.name });
      if (answer.status >= 300) check(`a save of ${op} goes on`, false, `${answer.status} ${answer.text.slice(0, 300)}`);
      if (op === "create") id = answer.json.id;
      await sleep(20);
    }
  }));
  return list;
}
const tell = (what: string, list: Save[]) => {
  const ms = list.map(({ ms }) => ms).sort((a, b) => a - b);
  const top = [...list].sort((a, b) => b.ms - a.ms).slice(0, 6);
  say(`${what}: ${list.length} saves, p50 ${ms[Math.floor(ms.length / 2)]} ms, p99 ${ms[Math.floor(ms.length * 0.99)]} ms, longest ${ms.at(-1)} ms (${top.map(({ op, ms, server, at }) => `${server} ${op} ${ms} at ${new Date(at).toISOString().slice(14, 23)}`).join(", ")})`);
  return ms.at(-1) ?? 0;
};
await second.start(off);
const until = Date.now() + 30_000;
const plain = tell("no job runs", await saves([head, second], () => Date.now() > until));
await head.stop();
await second.stop();
const longest: number[] = [];
for (let round = 0; round < rounds; round++) {
  await sql`truncate text_links, text_editions`;
  await sql`delete from table_copy_open`;
  await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy in ('text_links', 'text_editions')`;
  // Round 1 and 3: both jobs in one process. Round 2 and 4: two processes, and each can have either job.
  await second.start(round % 2 ? {} : off);
  let over = false;
  const roundEnds = Date.now() + Number(process.env.ROUND_SECONDS ?? "240") * 1000;
  let why = "both copies were done";
  const both = { samples: 0, together: 0, spans: [] as { from: number; to: number }[] };
  const watch = (async () => {
    while (!over) {
      const rows = await copies();
      const open = await sql`select copy, count(*)::int as n from table_copy_open where why = 'to_build' group by 1`;
      const on = (name: string) => {
        const row = rows.find(({ copy }) => copy === name);
        return row?.place?.fill?.owner === hot || open.some(({ copy, n }: any) => copy === name && n > 0);
      };
      both.samples++;
      if (on("text_links") && on("text_editions")) {
        both.together++;
        const last = both.spans.at(-1);
        if (last && Date.now() - last.to < 400) last.to = Date.now();
        else both.spans.push({ from: Date.now(), to: Date.now() });
      }
      if (rows.every((row) => row.copied_at) && open.length === 0) over = true;
      if (!over && Date.now() > roundEnds) (over = true), (why = `time was up, open ${JSON.stringify(open)}, filled ${rows.map((row) => `${row.copy} ${Boolean(row.copied_at)}`).join(", ")}`);
      await sleep(50);
    }
  })();
  const running = saves([head, second], () => over);
  await head.start();
  const list = await running;
  await watch;
  say(`round ${round + 1}, ${round % 2 ? "two processes with jobs" : "one process with both jobs"}: both on ${hot} in ${both.together} of ${both.samples} looks; it ended because ${why}`);
  tell("   while the jobs run", list);
  const inside = list.filter(({ at, ms }) => both.spans.some(({ from, to }) => at < to && at + ms > from));
  longest.push(inside.length ? tell("   while both are on the issue", inside) : -1);
  for (const row of await sql`select copy, copied_at - copy_started_at as took from table_copies where copy in ('text_links', 'text_editions')`) say(`   ${row.copy} took ${row.took}`);
  await head.stop();
  await second.stop();
}
say(`RESULT the longest save: ${plain} ms with no job; ${longest.join(", ")} ms while both jobs are on the issue`);
check("no save waited 3 s while both jobs are on the issue", longest.every((ms) => ms >= 0 && ms < 3000), longest.join(" "));
say(`open ${JSON.stringify(await openRows())}`);
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
