import { copies, editionsDiff, linksDiff, openRows } from "./compare";
import { check, failures, say, Server, sleep, sql, startBus } from "./rig";

// A save of a text with more than 2,000 links only marks the text, and the job copies it. Both builds save such texts on
// one issue while the jobs copy. And questions that stand in a document are answered and reworded by both builds.
const B = process.env.BINS as string;
const seconds = Number(process.env.SECONDS_OF_LOAD ?? "150");
await startBus(`${B}/natsd`, 13713);
const base = new Server("base", `${B}/dispatch-base`, 13711);
const head = new Server("head", `${B}/dispatch-head`, 13712);
const until = async (what: string, limit: number, ready: () => Promise<boolean>) => {
  for (let n = 0; n < limit * 5; n++) {
    if (await ready()) return true;
    await sleep(200);
  }
  check(what, false, JSON.stringify(await openRows().catch(() => [])).slice(0, 600));
  return false;
};
await base.start();
await base.must("POST", "/api/v2/projects", { key: "AAA", name: "AAA", default_assignee: "alice@example.com" });
const letters = Array.from({ length: 22 }, (_, n) => String.fromCharCode(65 + n));
for (const letter of letters) {
  await base.must("POST", "/api/v2/projects", { key: `K${letter}`, name: `K${letter}`, default_assignee: "alice@example.com" });
  await Promise.all(Array.from({ length: 9 }, (_, n) => base.must("POST", "/api/v2/issues", { project: `K${letter}`, title: `Target ${letter} ${n}`, spec: "A.\n", force: true })));
}
const names = letters.flatMap((letter) => Array.from({ length: 9 }, (_, n) => `K${letter}-${n + 1}`)).slice(0, 195);
const dense = (blocks: number, mark = "") => Array.from({ length: blocks }, (_, n) => `${mark}${n} ${names.join(" ")}`).join("\n\n");
const hot = (await base.must("POST", "/api/v2/issues", { project: "AAA", title: "Hot", spec: "# Hot\n", force: true })).key as string;
const document = async (name: string, content: string) => (await base.must("POST", `/api/v1/issues/${hot}/artifacts`, { name, content })).artifact.id as string;
const documents = [
  { id: await document("largest.md", `# Largest\n\n${dense(57)}\n`), what: "document of 11,115 links" },
  { id: await document("large.md", `# Large\n\n${dense(13)}\n`), what: "document of 2,535 links" },
];
const comments: { id: string; what: string; step: number; gone?: boolean }[] = [];
for (let n = 0; n < 4; n++) comments.push({ id: (await base.must("POST", `/api/v1/issues/${hot}/comments`, { body: dense(13, `c${n} `) })).id, what: "comment of 2,535 links", step: 0 });
const asks = 16;
const questions = await document("questions.md", `# Questions\n\n${Array.from({ length: asks }, (_, n) => `:::ask{#q${n} urgency="med" multiple="false"}\nWhich comes first in number ${n}, KA-1 or KB-2?\n\n- One ${n}\n- Two ${n}\n:::`).join("\n\n")}\n`);
for (let n = 0; n < 1200; n += 12) await Promise.all(Array.from({ length: 12 }, (_, k) => base.must("POST", `/api/v1/issues/${hot}/comments`, { body: `Filler ${n + k} names KA-${1 + (k % 9)}.` })));
const indexed = () => until("the index", 240, async () => {
  const count = async () => JSON.stringify(await sql`select (select count(*) from block_refs)::int as a, (select count(*) from comment_block_refs)::int as b, (select count(*) from ask_block_refs)::int as c`);
  const one = await count();
  await sleep(3000);
  return one === (await count()) && (await sql`select ((select count(*) from comment_block_state where owed_at is not null) + (select count(*) from refs_forms_owed))::int as n`)[0].n === 0;
});
await indexed();
say(`before: ${JSON.stringify((await sql`select (select count(*) from block_refs)::int as document_links, (select count(*) from comment_block_refs)::int as comment_links, (select count(*) from asks)::int as questions_in_the_document`)[0])}`);

type Save = { ms: number; what: string; server: string; status: number; at: number; phase: string };
const saves: Save[] = [];
let phase = "base alone";
const timed = async (server: Server, what: string, method: string, path: string, body?: unknown) => {
  const at = Date.now();
  const answer = await server.call(method, path, body).catch((error) => ({ status: 0, text: String(error), json: undefined as any }));
  saves.push({ ms: Date.now() - at, what, server: server.name, status: answer.status, at, phase });
  if (answer.status === 0 || answer.status >= 300) say(`REFUSED ${server.name} ${what}: ${answer.status} ${answer.text.slice(0, 300)}`);
  return answer;
};
let over = false;
const edits = (server: Server) => [
  ...documents.map(({ id, what }, at) => async () => {
    for (let n = 0; !over; n++) {
      const line = `${server.name} ${at} ${n} ${crypto.randomUUID().slice(0, 8)} names KC-1 and KD-2.`;
      await timed(server, `add a line to the ${what}`, "POST", `/api/v1/artifacts/${id}/edits`, { ops: [{ op: "insert", after: "end", markdown: line }] });
      await sleep(400);
      await timed(server, `take a line from the ${what}`, "POST", `/api/v1/artifacts/${id}/edits`, { ops: [{ op: "delete", find: line }] });
      await sleep(400);
    }
  }),
  async () => {
    const mine = comments.filter((_, n) => n % 2 === (server === base ? 0 : 1));
    while (!over) for (const one of mine) {
      if (one.gone) {
        await sleep(100);
        continue;
      }
      await timed(server, `edit a ${one.what}`, "PATCH", `/api/v1/comments/${one.id}`, { body: `${dense(13, `c${comments.indexOf(one)} `)}\n\nWording ${++one.step} names KE-3.` });
      await sleep(300);
    }
  },
  async () => {
    for (let n = 0; !over; n++) {
      const made = await timed(server, "a small comment", "POST", `/api/v1/issues/${hot}/comments`, { body: `Small ${n} names KF-4.` });
      if (made.json?.id) await timed(server, "edit a small comment", "PATCH", `/api/v1/comments/${made.json.id}`, { body: `Small ${n}, again, names KG-5.` });
      await sleep(60);
    }
  },
];
await Promise.all([(async () => { await sleep(15_000); over = true; })(), ...edits(base).map((run) => run())]);
over = false;
phase = "both";
await head.migrate();
const marks = new Map<string, number>();
const starting = head.start();
const running = Promise.all([
  ...edits(base).map((run) => run()),
  starting.then(() => Promise.all(edits(head).map((run) => run()))),
  (async () => {
    while (!over) {
      for (const { copy, kind, why, detail, n } of await openRows()) marks.set(`${copy} ${kind} ${why} ${detail}`, Math.max(marks.get(`${copy} ${kind} ${why} ${detail}`) ?? 0, n));
      await sleep(50);
    }
  })(),
]);
await starting;
const own = (await sql`select id::text as id, question from asks`) as any[];
const number = (question: string) => Number(question.match(/in number (\d+)/)?.[1]);
let filled = 0;
for (const { id, question } of own) {
  const n = number(question);
  const server = n % 2 ? head : base;
  if ((await copies()).every(({ copied_at }) => copied_at)) filled++;
  if (n % 4 < 2) await timed(server, "reword a question in a document", "POST", `/api/v1/artifacts/${questions}/edits`, { ops: [{ op: "replace", find: `Which comes first in number ${n}, KA-1 or KB-2?`, with: `Which comes first in number ${n}, KH-1 or KI-2?` }] });
  const now = await server.call("GET", `/api/v1/asks/${id}`);
  const ask = now.json?.ask ?? now.json;
  await timed(server, "answer a question in a document", "POST", `/api/v1/asks/${id}/answer`, { selected: (ask?.options ?? []).slice(0, 1).map((option: any) => option.label), text: `The first, see KJ-${1 + (n % 9)}.`, expected_edited_at: ask?.edited_at ?? null });
}
check("the document's questions were found", own.length === asks, `${own.length}`);
say(`questions in the document ${own.length}, ${filled} of them written after both copies had ended`);
await until("both copies", 400, async () => (await copies()).every(({ copied_at }) => copied_at));
say("both copies have ended; the saves go on");
await sleep(seconds * 1000);
// Each build takes one large comment away while the job copies.
for (const one of comments.slice(0, 2)) one.gone = true;
await sleep(2500);
await timed(base, "delete a comment of 2,535 links", "DELETE", `/api/v1/comments/${comments[0]?.id}`);
await timed(head, "delete a comment of 2,535 links", "DELETE", `/api/v1/comments/${comments[1]?.id}`);
await sleep(4000);
over = true;
await running;
const tell = (name: string, list: Save[]) => {
  const ms = list.map(({ ms }) => ms).sort((a, b) => a - b);
  say(`${name}: ${ms.length}, p50 ${ms[Math.floor(ms.length / 2)]} ms, p99 ${ms[Math.floor(ms.length * 0.99)]} ms, longest ${ms.at(-1)} ms`);
};
for (const one of ["base alone", "both"]) for (const what of [...new Set(saves.filter((save) => save.phase === one).map(({ what }) => what))].sort()) for (const name of ["base", "head"]) {
  const list = saves.filter((save) => save.phase === one && save.what === what && save.server === name);
  if (list.length > 0) tell(`   ${one}, ${name}: ${what}`, list);
}
say(`the marks that stood at one time, at most: ${JSON.stringify([...marks])}`);
check("saves of texts above 2,000 links went to the job", [...marks.keys()].some((mark) => /text_links artifact .*large/.test(mark)) && [...marks.keys()].some((mark) => /text_links comment .*large/.test(mark)), JSON.stringify([...marks.keys()]));
const bad = saves.filter(({ status }) => status === 0 || status >= 300);
check("no save failed or was refused", bad.length === 0, `${saves.length} saves, ${bad.length} ${JSON.stringify(bad.slice(0, 4))}`);
check("no save waited 3 s", saves.every(({ ms }) => ms < 3000), `longest ${Math.max(...saves.map(({ ms }) => ms))} ms`);
await indexed();
await until("no open text", 300, async () => (await openRows()).filter(({ why }) => why !== "differs").length === 0);
await sql`update table_copies set place = place - 'compare_ended_at', compared_at = null where copy in ('text_links', 'text_editions')`;
await until("both comparisons", 300, async () => (await copies()).every(({ place }) => place?.compare_ended_at));
check("the product's comparison is clean", (await openRows()).length === 0 && (await copies()).every(({ compared_at }) => compared_at), `${JSON.stringify(await openRows()).slice(0, 500)} ${JSON.stringify((await copies()).map(({ copy, counts }) => ({ copy, counts })))}`);
const links = await linksDiff(false);
const editions = await editionsDiff(false);
check("mine is clean", links.differ.length + editions.differ.length === 0, `${links.rows} links, ${editions.rows} editions ${JSON.stringify(links.differ.slice(0, 3))} ${JSON.stringify(editions.differ.slice(0, 3))}`);
const answered = (await sql`select from_kind, kind, to_kind, count(*)::int as n from text_links where from_id in (select id from asks) or from_id = ${questions}::uuid group by 1, 2, 3 order by 1, 2, 3`) as any[];
check("the document has the links of its questions' words, and each question only those of its answer", answered.some(({ from_kind, to_kind, n }) => from_kind === "ask" && to_kind === "issue" && n === own.length) && answered.some(({ from_kind, to_kind, n }) => from_kind === "artifact" && to_kind === "issue" && n === 2 * own.length), JSON.stringify(answered));
// Control: a save that waits behind a row held for four seconds is seen as one that waits over three.
const held = comments.at(-1)?.id as string;
const [, late] = await Promise.all([
  sql.begin(async (tx) => { await tx`select from comments where id = ${held}::uuid for update`; await sleep(4000); }),
  (async () => { await sleep(300); const at = Date.now(); await base.call("PATCH", `/api/v1/comments/${held}`, { body: "Held." }); return Date.now() - at; })(),
]);
check("control: the clock sees a save that waits over 3 s", late > 3000, `${late} ms`);
await base.stop();
await head.stop();
say(failures.length === 0 ? "VERDICT: PASS" : `VERDICT: FAIL (${failures.length})`);
for (const failure of failures) say(`  ${failure.slice(0, 900)}`);
process.exit(failures.length === 0 ? 0 : 1);
