import { burst, pool } from "./load";
import { copies, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// Each row of text_editions has the access keys of its comment or question, whoever wrote it: the copy job, a trigger
// under each build, and after the comment or its document went to another project.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const tried = async (what: string, run: () => Promise<unknown>) => {
  try {
    return await run();
  } catch (error) {
    check(what, false, String(error).slice(0, 600));
  }
};
const done = async (what: string, ready: () => Promise<boolean>, seconds = 180) => {
  for (let n = 0; n < seconds * 5; n++) {
    if (await ready()) return;
    await sleep(200);
  }
  check(what, false, JSON.stringify(await openRows()));
};
const settled = () => done("the block index", async () => (await sql`select count(*)::int as n from comment_block_state where owed_at is not null`)[0].n === 0);
const quiet = () => done("no open text", async () => (await openRows()).filter(({ copy, why }) => copy === "text_editions" && why !== "differs").length === 0);
const keys = ["project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties"];
const columns = new Map<string, string[]>();
const shared = async (table: string) => {
  if (!columns.has(table)) columns.set(table, ((await sql`select attname from pg_attribute where attrelid = ${table}::regclass and attnum > 0 and not attisdropped`) as any[]).map(({ attname }) => attname as string).filter((name) => keys.includes(name)).sort());
  return columns.get(table) as string[];
};
const held = (row: string, names: string[]) => `jsonb_build_array(${names.map((key) => `to_jsonb(${row}.${key})`).join(", ")})`;
let said = false;
const same = async (when: string) => {
  const [{ n, none, kinds }] = (await sql.unsafe(`select count(*)::int as n, count(*) filter (where project_key is null and owner is null)::int as none,
    (select jsonb_object_agg(k, c) from (select coalesce(project_key, split_part(owner, ':', 1)) as k, count(*) as c from text_editions group by 1) x where k is not null) as kinds from text_editions`)) as any[];
  const apart: any[] = [];
  const compared: string[] = [];
  for (const [kind, table, id, item] of [["comment", "comments", "id", "comment_id"], ["question", "asks", "id", "ask_id"], ["part of a comment", "comment_block_texts", "comment_id", "comment_id"], ["part of a question", "ask_block_texts", "ask_id", "ask_id"]]) {
    const own = (await shared("text_editions")).filter((name) => !name.startsWith("copied_"));
    const names = (await shared(table)).filter((name) => own.includes(name) && (id !== "id" || ["project_key", "owner", "parties"].includes(name)));
    compared.push(`${table}: ${names.join(" ")}`);
    apart.push(...((await sql.unsafe(`select '${kind}' as kind, e.${item}::text as id, e.place, ${held("e", names)} as edition, ${held("o", names)} as item from text_editions e
      join lateral (select * from ${table} t where t.${id} = e.${item} limit 1) o on true where ${held("e", names)} is distinct from ${held("o", names)}`)) as any[]));
  }
  if (!said) say(`compared ${JSON.stringify(compared)}`);
  said = true;
  check(`${when}: each edition has the keys of its text`, n > 0 && apart.length === 0, `${n} editions, ${none} with no key, ${JSON.stringify(kinds)}, ${apart.length} apart ${JSON.stringify(apart.slice(0, 3))}`);
  return apart.length;
};
await base.start();
for (const key of ["AAA", "BBB"]) await base.must("POST", "/api/v2/projects", { key, name: key, default_assignee: "alice@example.com" });
for (let n = 0; n < 6; n++) pool.issues.push((await base.must("POST", "/api/v2/issues", { project: n % 2 ? "AAA" : "BBB", title: `Issue ${n}`, spec: "A.\n", force: true })).key);
const hot = await base.must("POST", `/api/v1/issues/${pool.issues[0]}/comments`, { body: "A comment that many edit." });
pool.hot = { id: hot.id, issue: pool.issues[0], body: "" };
await burst("seed", [base], 500, 6);
await settled();
await head.migrate();
await head.start();
await done("the copy of the parts ends", async () => Boolean((await copies()).find(({ copy }) => copy === "text_editions")?.copied_at));
await quiet();
await done("the key fill ends", async () => (await sql`select count(*)::int as n from key_fills where table_name = 'text_editions' and done_at is not null`)[0].n === 1, 420);
say(`key fill ${JSON.stringify(await sql`select table_name, started_at, done_at from key_fills where table_name in ('text_editions', 'comments', 'asks', 'comment_block_texts')`)}`);
await same("after the copy and the key fill");
await burst("both", [base, head], 300, 6);
await settled();
await quiet();
await same("after saves of both builds");

await tried("a conversation with an agent", async () => {
  const session = crypto.randomUUID();
  await sql`insert into agent_sessions (id, project_key, placed_by_broker, person) values (${session}, 'BBB', true, 'bob')`;
  for (const server of [base, head]) {
    const post = await server.must("POST", `/api/v1/agents/${session}/messages`, { body: `A direct post that names dispatch://${pool.issues[1]}.\n\nA second part.`, delivery: "steer" });
    await settled();
    await server.must("PATCH", `/api/v1/comments/${post.id}`, { body: `An edited direct post that names dispatch://${pool.issues[2]}.` }).catch((error) => say(`the edit of a direct post: ${String(error).slice(0, 200)}`));
  }
  await settled();
  const direct = (await sql`select id::text as id, owner, parties, project_key from comments where direct_session_id is not null`) as any[];
  say(`direct posts: ${direct.length}, keys ${JSON.stringify([...new Set(direct.map(({ owner, parties, project_key }) => JSON.stringify([project_key, owner?.split(":")[0], parties])))].slice(0, 6))}`);
  const count = async () => (await sql`select count(*)::int as n, count(*) filter (where e.owner is not null and e.project_key is null)::int as owned from text_editions e join comments c on c.id = e.comment_id where c.direct_session_id is not null`)[0];
  const followed = await count();
  await sql`insert into table_copy_open (copy, kind, id, why, detail) select 'text_editions', 'comment', id::text, 'to_build', 'the tester asks for it' from comments where direct_session_id is not null on conflict (copy, kind, id) do nothing`;
  await quiet();
  const built = await count();
  const owned = direct.filter(({ owner, project_key }) => owner && !project_key).length;
  check("the editions of direct posts have the owner, or the project, of their post, from the triggers and from the job", owned > 0 && owned < direct.length && followed.n >= direct.length && followed.owned >= owned && built.n === followed.n && built.owned === followed.owned, JSON.stringify({ direct: direct.length, followed, built }));
  await same("with the direct posts");
});

await tried("another project", async () => {
  const [issue] = await sql`select key from issues where project_key = 'AAA' limit 1`;
  const moved = (await sql`select id::text as id from comments where project_key = 'BBB' and issue_key is not null limit 5`) as any[];
  for (const { id } of moved) await sql`update comments set issue_key = ${issue.key} where id = ${id}::uuid`;
  const [{ n }] = await sql`select count(*)::int as n from text_editions where project_key = 'AAA' and comment_id in (select unnest(${sql.array(moved.map(({ id }) => id), "uuid")}))`;
  check("the editions of a comment that goes to another project go with it", n >= moved.length && moved.length > 0, `${n} editions of ${moved.length} comments`);
  const notes = (await sql`select a.id::text as id from artifacts a where a.project_key = 'BBB' and a.issue_key is null and a.kind = 'doc' limit 4`) as any[];
  for (const [step, { id }] of notes.entries()) {
    const note = await (step % 2 ? head : base).must("POST", `/api/v1/artifacts/${id}/comments`, { body: `A note on a document that names dispatch://${issue.key}.\n\nA second part.` });
    await settled();
    await base.must("PATCH", `/api/v1/comments/${note.id}`, { body: `An edited note on a document that names dispatch://${issue.key}.` });
  }
  await settled();
  await quiet();
  const documents = notes;
  const where = async () => (await sql`select e.project_key, count(*)::int as n from text_editions e join comments c on c.id = e.comment_id where c.artifact_id in (select unnest(${sql.array(documents.map(({ id }) => id), "uuid")})) group by 1 order by 1`) as any[];
  const before = await where();
  for (const { id } of documents) await sql`update artifacts set slug = slug || '-moved', project_key = 'AAA' where id = ${id}::uuid`;
  const after = await where();
  check("the editions of the comments on a document that goes to another project go with it", documents.length > 1 && before.length === 1 && before[0].project_key === "BBB" && after.length === 1 && after[0].project_key === "AAA" && after[0].n === before[0].n, `${documents.length} documents; before ${JSON.stringify(before)}, after ${JSON.stringify(after)}`);
  await same("after comments and documents went to another project");
});

await tried("who reads", async () => {
  await sql`update projects set visibility = 'private' where key = 'BBB'`;
  const policies = (await sql`select tablename, policyname, qual, with_check from pg_policies where tablename in ('text_editions', 'comment_block_texts') order by 2, 1`) as any[];
  const of = (table: string) => JSON.stringify(policies.filter(({ tablename }) => tablename === table).map(({ policyname, qual, with_check }) => [policyname, qual, with_check]));
  check("text_editions has the policies of comment_block_texts", of("text_editions") === of("comment_block_texts") && policies.length > 0, `${policies.length / 2} each`);
  const [{ may }] = await sql`select has_any_column_privilege('dispatch_app', 'text_editions', 'select') as may`;
  say(`dispatch_app may read columns of text_editions: ${may}`);
  await sql`grant select on text_editions to dispatch_app`;
  for (const [name, sees, person, session] of [["reads AAA alone", "AAA", "carol", ""], ["reads nothing", "", "carol", ""], ["bob, whose session has a conversation", "", "bob", ""], ["reads both", "AAA,BBB", "alice", ""], ["has the conversations", "", "alice@example.com", ""]]) {
    const row = await sql.begin(async (tx) => {
      await tx`select set_config('dispatch.viewer_sees', ${sees}, true), set_config('dispatch.viewer_person', ${person}, true), set_config('dispatch.viewer_session', ${session}, true), set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', 'false', true),
        set_config('role', set_config('dispatch.request_role', 'dispatch_app', true), true)`;
      const [seen] = await tx`select current_user as role, count(*)::int as editions, count(*) filter (where project_key = 'BBB')::int as private, count(*) filter (where owner is not null and project_key is null)::int as conversations,
        count(*) filter (where (comment_id is not null and not exists (select from comments c where c.id = comment_id)) or (ask_id is not null and not exists (select from asks a where a.id = ask_id)))::int as too_many from text_editions`;
      const [few] = await tx`select (select count(*)::int from comments c where exists (select from comment_block_state s where s.comment_id = c.id and s.revision > 0) and not exists (select from text_editions e where e.comment_id = c.id)) + (select count(*)::int from asks a where not exists (select from text_editions e where e.ask_id = a.id)) as too_few`;
      const [parts] = await tx`select count(distinct comment_id)::int as of_parts from comment_block_texts`;
      const [own] = await tx`select count(distinct comment_id)::int as of_editions from text_editions where comment_id is not null`;
      return { ...seen, ...parts, ...own, ...few };
    });
    check(`who ${name} sees the editions of each text that they may read, and no other`, row.role === "dispatch_app" && row.too_many === 0 && row.too_few === 0 && (sees.includes("BBB") || row.private === 0) && (row.conversations > 0) === (person === "alice@example.com"), JSON.stringify(row));
  }
});

say("== negative control: an edition that loses its keys");
await sql`alter table text_editions disable trigger zz_row_security_stamp`;
await sql`alter table text_editions disable trigger zz_row_security_stamp_unfilled`;
await sql`update text_editions set project_key = 'AAA' where ctid = (select ctid from text_editions where project_key = 'BBB' limit 1)`;
const before = failures.length;
const apart = await same("the control, which must fail");
failures.length = before;
check("the control names the edition with a wrong key", apart >= 1, `${apart}`);
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 1200)}`);
process.exit(failures.length === 0 ? 0 : 1);
