import { copies, editionsDiff, linksDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// What the whole run never did: documents that are really removed, typed links (a check's serves, a question's shaped)
// and old links of a document that name a block which is gone.
const B = process.env.BINS as string;
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const until = async (what: string, seconds: number, ready: () => Promise<boolean>) => {
  for (let n = 0; n < seconds * 5; n++) {
    if (await ready()) return true;
    await sleep(200);
  }
  check(what, false, JSON.stringify(await openRows().catch(() => [])).slice(0, 600));
  return false;
};
const indexed = () => until("the index of the documents", 180, async () => {
  const count = async () => JSON.stringify(await sql`select count(*)::int as n, count(distinct artifact_id)::int as d, max(created_version) as v, max(created_at) as at from block_refs`);
  const one = await count();
  await sleep(3000);
  return one === (await count()) && (await sql`select count(*)::int as n from refs_forms_owed`)[0].n === 0;
});
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const requirements = [1, 2, 3].map((n) => `:::requirement{#r${n}}\nRequirement ${n}.\n:::`).join("\n\n");
const issues: string[] = [];
for (let n = 0; n < 4; n++) issues.push((await base.must("POST", "/api/v2/issues", { project: "AAA", title: `Issue ${n}`, spec: `# Spec ${n}\n\n${requirements}\n`, force: true })).key);
const typed = (n: number, to: number) => `# Document ${n}\n\nA text that names dispatch://${issues[1]}.\n\n:::check{#c${n} serves="dispatch://${issues[2]}/spec#b-r${to}" surface="cli" run="true" when="before_merge"}\nA check.\n:::\n\n:::ask{#a${n} shaped="dispatch://${issues[2]}/spec#b-r${to}"}\nWhich way?\n:::\n`;
const made: { id: string; n: number }[] = [];
const document = async (server: Server, n: number) => {
  const whole = typed(n, 1 + (n % 3));
  const noQuestion = whole.slice(0, whole.indexOf(":::ask"));
  for (const content of [whole, noQuestion]) {
    const answer = await server.call("POST", `/api/v1/issues/${issues[2]}/artifacts`, { name: `typed-${n}.md`, content });
    if (answer.status < 300) return void made.push({ id: answer.json.artifact?.id ?? answer.json.id, n });
    say(`REFUSED document ${n}: ${answer.status} ${answer.text.slice(0, 400)}`);
  }
  check("a document with typed links is taken", false, `document ${n}`);
};
const edit = async (server: Server, id: string, ops: unknown[]) => {
  const answer = await server.call("POST", `/api/v1/artifacts/${id}/edits`, { ops });
  check("an edit of typed links is taken", answer.status < 300, answer.status < 300 ? "" : `${answer.status} ${answer.text.slice(0, 400)}`);
};
for (let n = 0; n < 8; n++) await document(base, n);
await indexed();
say(`the links of documents before: ${JSON.stringify(await sql`select kind, to_kind, count(*)::int as n from block_refs group by 1, 2 order by 1, 2`)}`);

// Links that name a block which no version has, as the 873 of production: in four documents, beside their right links.
const gone = made.slice(0, 4);
for (const { id } of gone) await sql`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values (${id}::uuid, 'gone', '', 'issue', ${issues[3]}, 'mentions', 1), (${id}::uuid, 'gone', '', 'issue', ${issues[1]}, 'mentions', 1)`;
const left = async () => (await sql`select (select count(*) from block_refs where block_id = 'gone')::int as old, (select count(*) from text_links where block_id = 'gone')::int as new`)[0];

const removed = { base: 0, head: 0 };
const ids: string[] = [];
let refusals = 0;
const remove = async (server: Server, build: "base" | "head") => {
  const answer = await server.call("POST", `/api/v1/issues/${issues[3]}/artifacts`, { name: `empty-${crypto.randomUUID().slice(0, 8)}.md`, content: "" });
  const id = answer.json?.artifact?.id ?? answer.json?.id;
  if (!id) {
    if (refusals++ < 3) say(`REFUSED an empty document by ${build}: ${answer.status} ${answer.text.slice(0, 300)}`);
    return;
  }
  const gone = await server.call("DELETE", `/api/v1/artifacts/${id}`);
  if (gone.status === 204) removed[build]++;
  else if (refusals++ < 3) say(`REFUSED ${build}: ${gone.status} ${gone.text.slice(0, 300)}`);
  ids.push(id);
};
const judge = async (when: string, jobs: boolean) => {
  await indexed();
  if (jobs) {
    await until("no open text", 180, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0);
    await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
    await until("both comparisons", 300, async () => (await copies()).every(({ place }) => place?.compare_ended_at));
    check(`${when}: the product's comparison is clean`, (await openRows()).length === 0 && (await copies()).every(({ compared_at }) => compared_at), `${JSON.stringify(await openRows()).slice(0, 400)} ${JSON.stringify((await copies()).map(({ copy, counts }) => ({ copy, counts })))}`);
  }
  const links = await linksDiff(!jobs);
  const editions = await editionsDiff(!jobs);
  check(`${when}: mine is clean`, links.differ.length + editions.differ.length === 0, `${links.rows} links, ${editions.rows} editions ${JSON.stringify(links.differ.slice(0, 3))} ${JSON.stringify(editions.differ.slice(0, 2))}`);
  const kinds = (await sql`select kind, to_kind, count(*)::int as n from text_links where from_kind = 'artifact' group by 1, 2 order by 1, 2`) as any[];
  check(`${when}: the typed links of documents stand in the new table`, kinds.filter(({ kind }) => kind !== "mentions").length >= 2, JSON.stringify(kinds));
};

let copying = true;
await head.migrate();
const before = await left();
const starting = head.start();
const load = Promise.all([
  (async () => { while (copying) { await remove(base, "base"); await sleep(60); } })(),
  (async () => { await starting; while (copying) { await remove(head, "head"); await sleep(60); } })(),
]);
await starting;
for (let n = 8; n < 14; n++) await document(n % 2 ? head : base, n);
await until("both copies", 300, async () => (await copies()).every(({ copied_at }) => copied_at));
// Each typed link of half of the documents goes to another requirement, and one in four loses its check.
for (const { id, n } of made) {
  const server = n % 2 ? head : base;
  if (n % 2 === 0) await edit(server, id, [{ op: "delete", block: `c${n}` }, { op: "insert", after: "end", markdown: `:::check{#d${n} serves="dispatch://${issues[2]}/spec#b-r${1 + ((n + 1) % 3)}" surface="cli" run="true" when="before_merge"}\nAnother check.\n:::` }]);
  if (n % 4 === 1) await edit(server, id, [{ op: "delete", block: `c${n}` }]);
}
await sleep(2000);
copying = false;
await load;
await judge("both builds", true);
const after = await left();
check("the links to a gone block went from both tables once the document was indexed again", before.old === 8 && after.old === 0 && after.new === 0, `before ${JSON.stringify(before)}, after ${JSON.stringify(after)}`);
check("documents were removed by each build while the jobs copied", removed.base > 5 && removed.head > 5, JSON.stringify(removed));
const [{ n: rest }] = await sql`select ((select count(*) from artifacts where id in (select unnest(${sql.array(ids, "uuid")}))) + (select count(*) from text_links where from_id in (select unnest(${sql.array(ids, "uuid")}))))::int as n`;
check("nothing of a removed document is left", rest === 0, `${ids.length} documents, ${rest} rows`);
await head.stop();
for (let n = 14; n < 18; n++) await document(base, n);
for (const { id, n } of made.filter(({ n }) => [3, 11, 14, 15].includes(n))) await edit(base, id, [{ op: "delete", block: `c${n}` }]);
for (let n = 0; n < 5; n++) await remove(base, "base");
await judge("the build before alone", false);
await head.start();
await judge("after the return", true);
// Control: one typed link taken out of the new table by hand is named.
await sql`delete from text_links where ctid = (select ctid from text_links where from_kind = 'artifact' and kind <> 'mentions' limit 1)`;
await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy = 'text_links'`;
await until("the comparison of the control", 300, async () => (await copies()).every(({ place }) => place?.compare_ended_at));
const named = await openRows();
check("control: a typed link that is missing is named", named.some(({ copy, why }) => copy === "text_links" && why === "differs") && (await linksDiff(false)).differ.length > 0, JSON.stringify(named).slice(0, 300));
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 900)}`);
process.exit(failures.length === 0 ? 0 : 1);
