import { openRows } from "./compare";
import { watchLocks } from "./load";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// How long the copy job holds a message without an owner, and how long an edit of it waits for that.
const B = process.env.BINS as string;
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
const issue = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "One", spec: "A.\n", force: true })).key as string;
const block = (key: string) => letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `${key}${letter}-${n + 1}`)).slice(0, 195).join(" ");
const dense = (key: string, blocks: number) => Array.from({ length: blocks }, () => block(key)).join("\n\n");
const have = async (id: string) => (await sql`select count(*)::int as n from text_links where from_id = ${id}::uuid`)[0].n as number;
const waits: Record<string, number> = {};
const holds: Record<string, number> = {};
for (const [owned, blocks] of [[false, 129], [false, 256], [false, 512], [false, 1070], [true, 1070]] as const) {
  const name = `${owned ? "a message on an issue" : "a message without an owner"}, ${blocks * 195} links`;
  await head.stop();
  await head.start(off);
  const made = await head.must("POST", owned ? `/api/v1/issues/${issue}/messages` : `/api/v1/agents/${crypto.randomUUID()}/messages`, owned ? { body: dense("K", blocks) } : { body: "Hello.", delivery: "steer" });
  const id = (made.id ?? made.message?.id) as string;
  // The server writes no links for a message to an agent, so only rows from elsewhere can have them.
  if (!owned) await sql`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
    select ${id}::uuid, 'b' || b, 'message/' || ${id} || '#b' || b, 'issue', i.key
    from generate_series(1, ${blocks}::int) b, (select key from issues where project_key like 'K_' limit 195) i`.catch(async (error) => {
      say(`the seed failed: ${error}; ${JSON.stringify(await sql`select pg_get_indexdef(indexrelid) as i from pg_index where indrelid = 'message_block_refs'::regclass and indisunique`)}`);
      throw error;
    });
  const [row] = await sql`select issue_key, (select count(*)::int from message_block_refs where message_id = ${id}::uuid) as links from messages where id = ${id}::uuid`;
  if (Boolean(row.issue_key) !== owned) throw new Error(`${name}: issue ${row.issue_key}`);
  say(`${name}: ${row.links} links in the old table`);
  check(`${name}: there is something to copy`, row.links === blocks * 195, `${row.links} links`);
  await sql`analyze`;
  await head.stop();
  await sql`delete from table_copy_open`;
  await sql`delete from text_links where from_id = ${id}::uuid`;
  await sql`update table_copies set place = '{}', copied_at = null, compared_at = null, copy_started_at = null, compare_started_at = null where copy = 'text_links'`;
  await head.start();
  const steps = new Map<string, number>();
  let stop = false;
  const sampler = (async () => {
    while (!stop) {
      const rows = (await sql`select pid, xact_start::text as since, (extract(epoch from clock_timestamp() - xact_start) * 1000)::int as ms, left(query, 60) as q from pg_stat_activity
        where datname = current_database() and pid <> pg_backend_pid() and xact_start is not null
          and (query like '%text_links_follow(text.kind%' or query like '%held_mentions%' or query like '%text_links_large($1%')`.catch(() => [])) as any[];
      for (const { pid, since, ms } of rows) steps.set(`${pid} ${since}`, Math.max(steps.get(`${pid} ${since}`) ?? 0, ms));
      await sleep(10);
    }
  })();
  const seen: { ms: number; at: number; waiting: string; holder: string }[] = [];
  const end = watchLocks(sql, seen);
  const edits: number[] = [];
  for (let n = 0; n < 3; n++) {
    let last = await have(id);
    let moving = false;
    for (let k = 0; k < 450 && !moving; k++) {
      await sleep(100);
      const now = await have(id);
      moving = now !== last;
      last = now;
    }
    if (!moving) {
      say(`   the job copies nothing of it in 45 s: ${last} links, open ${JSON.stringify(await openRows())}`);
      break;
    }
    await sleep(40 * n);
    const began = performance.now();
    const answer = await head.call("PATCH", `/api/v1/messages/${id}`, { body: owned ? dense(n % 2 ? "K" : "L", blocks) : `Hello again ${n}.` });
    edits.push(performance.now() - began);
    if (!owned) check(`${name}: nobody can edit it`, answer.status === 409 && answer.text.includes("NOT_AN_ISSUE_MESSAGE"), String(answer.status));
    else if (answer.status >= 300) check(`${name}: an edit goes on`, false, `${answer.status} ${answer.text.slice(0, 200)}`);
  }
  let whole = false;
  for (let k = 0; k < 90 && !whole; k++) {
    const old = (await sql`select count(*)::int as n from message_block_refs where message_id = ${id}::uuid`)[0].n;
    whole = old > 0 && (await have(id)) === old && (await sql`select count(*)::int as n from table_copy_open where id = ${id}`)[0].n === 0;
    if (!whole) await sleep(1000);
  }
  await end();
  stop = true;
  await sampler;
  const byJob = seen.filter(({ holder }) => /text_links_follow|held_mentions|text_links_large|for update skip locked/.test(holder)).sort((a, b) => b.ms - a.ms);
  const long = [...steps.values()].sort((a, b) => b - a);
  waits[name] = byJob[0]?.ms ?? 0;
  holds[name] = long[0] ?? 0;
  say(`RESULT ${name}: ${whole ? "copied in the end" : `NOT copied, ${await have(id)} links are there, open ${JSON.stringify(await openRows())}`}; the job's longest transactions ${long.slice(0, 5).join(" ")} ms of ${steps.size} seen; an edit waited for it at most ${waits[name]} ms in ${byJob.length} waits; edits ${edits.map(Math.round).join(" ")} ms; the longest wait for anything ${seen.sort((a, b) => b.ms - a.ms)[0]?.ms ?? 0} ms`);
}
check("the job holds no message for 3 s", Object.values(holds).every((ms) => ms < 3000), JSON.stringify(holds));
check("no edit waits 3 s for the job", Object.values(waits).every((ms) => ms < 3000), JSON.stringify(waits));
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
