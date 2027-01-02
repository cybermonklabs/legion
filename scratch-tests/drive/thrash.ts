import { check, failures, say, Server, sql, startBus } from "./rig";

// How long the commit takes of one transaction that changes links of many comments in turn.
const B = process.env.BINS as string;
const rounds = Number(process.env.ROUNDS ?? "5");
await startBus(`${B}/natsd`, 13713);
const head = new Server("head", `${B}/dispatch-head`, 13712);
await head.start({ DISPATCH_TABLE_COPIES: "off" });
await head.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const issue = (await head.must("POST", "/api/v2/issues", { project: "AAA", title: "Hot", spec: "A.\n", force: true })).key as string;
for (let n = 0; n < 500; n++) await head.must("POST", `/api/v1/issues/${issue}/comments`, { body: `Words ${n}.` });
for (const mode of ["off", "on", "on", "off"]) {
  for (const { name } of (await sql`select tgname as name from pg_trigger where tgrelid = 'public.comment_block_refs'::regclass and tgname like 'text_links_follow%'`) as any[])
    await sql.unsafe(`alter table comment_block_refs ${mode === "off" ? "disable trigger" : "enable always trigger"} ${name}`);
  let deadlocks = 0;
  const places = new Set<string>();
  const turns = 15;
  for (let n = 0; n < turns; n++) for (const text of [
    `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select id, 't1', 'n', 'issue', 'THR-' || k from generate_series(1, 24) k, comments order by k, md5(id::text) on conflict do nothing`,
    `delete from comment_block_refs where block_id = 't1'`,
  ]) await sql.unsafe(text).catch((error: any) => {
    if (error.errno !== "40P01") throw error;
    deadlocks++;
    places.add(/relation "([a-z_]+)"/.exec(error.where ?? "")?.[1] ?? String(error.where).slice(0, 80));
  });
  say(`DEADLOCKS beside the server's index, triggers ${mode}: ${deadlocks} in ${2 * turns} bulk writes, at ${[...places].join(", ") || "none"}`);
}
await sql`delete from comment_block_refs where block_id = 't1'`.catch(() => undefined);
// The server stops here: its index pass and this script's bulk writes would take the same rows of refs_forms_owed.
await head.stop();
await sql`delete from comment_block_refs where block_id = 't1'`;
await sql`truncate text_links`;
await sql`delete from table_copy_open`;
await sql`analyze`;
say("500 comments, and no server runs");
const one = await sql.reserve();
const [{ whole }] = await one`select pg_get_functiondef('public.text_links_follow_row'::regproc) as whole`;
const line = " and (held.why, held.detail, held.at) is distinct from (excluded.why, excluded.detail, excluded.at)";
if (whole.split(line).length !== 2) throw new Error("the repaired line is not in the function");
const triggers = await one`select tgname as name from pg_trigger where tgrelid = 'public.comment_block_refs'::regclass and tgname like 'text_links_follow%'`;
if (triggers.length !== 3) throw new Error(`triggers ${JSON.stringify(triggers)}`);
async function time(what: string, text: string) {
  await one.unsafe("begin");
  const a = performance.now();
  await one.unsafe(text);
  const b = performance.now();
  await one.unsafe("commit");
  const c = performance.now();
  return { what, statement: b - a, commit: c - b };
}
const longest: Record<string, number> = {};
const added: Record<string, Record<string, number>> = {};
for (const [texts, links] of [[60, 200], [500, 24], [20, 600], [200, 60]] as const) {
  for (const mode of ["final", "off", "without the repair"]) {
    if (mode === "without the repair" && texts !== 60) continue;
    if (mode === "without the repair") await one.unsafe(whole.replace(line, ""));
    for (const { name } of triggers) await one.unsafe(`alter table comment_block_refs ${mode === "off" ? "disable trigger" : "enable always trigger"} ${name}`);
    const seen: Record<string, { statement: number[]; commit: number[] }> = {};
    for (let n = 0; n < (mode === "final" ? rounds : 2); n++) {
      const many = `(select id, row_number() over (order by md5(id::text)) as n from comments order by md5(id::text) limit ${texts}) many`;
      for (const step of [
        await time("insert", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select id, 't1', 'n', 'issue', 'THR-' || k from generate_series(1, ${links}) k, ${many} order by k, n`),
        await time("update", `update comment_block_refs r set created_at = '2026-10-02Z' where r.block_id = 't1'`),
        await time("delete", `delete from comment_block_refs r where r.block_id = 't1'`),
      ]) {
        const held = (seen[step.what] ??= { statement: [], commit: [] });
        held.statement.push(step.statement);
        held.commit.push(step.commit);
      }
      await one.unsafe("truncate text_links");
      await one.unsafe("delete from table_copy_open");
    }
    for (const [what, { statement, commit }] of Object.entries(seen)) {
      const most = Math.max(...commit);
      longest[`${mode} ${texts}x${links} ${what}`] = most;
      (added[`${texts}x${links} ${what}`] ??= {})[mode] = Math.max(...statement.map((ms, n) => ms + commit[n]!));
      say(`${texts} comments x ${links} links, ${what}, ${mode}: statement at most ${Math.round(Math.max(...statement))} ms, commit ${commit.map(Math.round).join(" ")} ms`);
    }
    if (mode === "without the repair") await one.unsafe(whole);
  }
}
for (const [name, ms] of Object.entries(added)) say(`RESULT ${name}: with the triggers at most ${Math.round(ms.final ?? 0)} ms for statement and commit, without ${Math.round(ms.off ?? 0)} ms, so ${Math.round((ms.final ?? 0) - (ms.off ?? 0))} ms more`);
check("the triggers add less than 3 s to each transaction", Object.values(added).every((ms) => (ms.final ?? 0) - (ms.off ?? 0) < 3000));
const worst = Math.max(...Object.entries(longest).filter(([name]) => name.startsWith("final")).map(([, ms]) => ms));
check("no such commit takes 3 s", worst < 3000, `${Math.round(worst)} ms`);
const control = Math.max(...Object.entries(longest).filter(([name]) => name.startsWith("without")).map(([, ms]) => ms));
say(`RESULT longest commit ${Math.round(worst)} ms; without the repaired line ${Math.round(control)} ms`);
say(`VERDICT: ${failures.length ? "FAIL" : "PASS"}`);
process.exit(failures.length ? 1 : 0);
