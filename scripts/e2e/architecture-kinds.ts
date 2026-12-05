// The driver of architecture-kinds.sh: it drives a real envoy-dispatch over HTTP as one person (the
// dev sign-in cookie), seeds the run's fake GitHub with the architecture notes as one repository,
// adds that repository as a project's architecture source and syncs it, and holds what the
// server's readers answer about each depends_on edge to the kind the checkout's notes write for it.
//
//   [ARCHITECTURE_KINDS_E2E_NOTES=<directory>] [ARCHITECTURE_KINDS_E2E_FACTS=<file>] \
//     bun scripts/e2e/architecture-kinds.ts <dispatch-url> <fake-github-url>
//
// The kind each edge must carry is always the one the checkout's own notes write,
// .dispatch/architecture/*.md, whose front matter the driver decodes itself with Bun's YAML parser
// rather than the server's (notes.Parse). The fake GitHub serves the `*.md` files of the directory
// ARCHITECTURE_KINDS_E2E_NOTES names, else those same notes. A directory named there must hold the
// checkout's file names, each note with the checkout's depends_on targets written in either form,
// so a run on it differs from a run on the checkout's notes in how each note writes its kinds
// alone: the negative control names the checkout's notes rewritten in the list form the base
// commit's parser reads, and a base server, which answers no kind, then fails at the edge
// comparison rather than at the sync (scripts/e2e/README.md, architecture-kinds.sh).
//
// ARCHITECTURE_KINDS_E2E_FACTS names a file the driver keeps one line of facts in, which the shell
// script's last line carries: the source's commit and last_error, and the edges by kind, as the
// tree answered them and as the checkout's notes write them.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; a summary
// follows, and the exit status is 1 when any case failed. The first case syncs the source: when it
// fails, as it does when a note writes an edge with no kind, which the parser refuses, the run stops
// there, since every later case reads what the sync imported. A step outside the cases that fails
// (the notes' decode, the fake GitHub's seed, the sign-in, the project) exits 2 naming it.
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

const [dispatchUrl, githubUrl] = process.argv.slice(2);
if (dispatchUrl === undefined || githubUrl === undefined) {
  process.stderr.write(
    "usage: [ARCHITECTURE_KINDS_E2E_NOTES=<directory>] [ARCHITECTURE_KINDS_E2E_FACTS=<file>] bun architecture-kinds.ts <dispatch-url> <fake-github-url>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;
const factsFile = process.env.ARCHITECTURE_KINDS_E2E_FACTS ?? "";

/** The checkout's notes, whose front matter writes the kind every edge must carry. */
const checkoutNotes = resolve(import.meta.dir, "../../.dispatch/architecture");
/** The notes the fake GitHub serves: the input's directory, else the checkout's. */
const servedNotes = resolve(process.env.ARCHITECTURE_KINDS_E2E_NOTES || checkoutNotes);

const person = "alice";
const project = "ACME";
/** The repository the fake GitHub serves the notes from, and its one branch. */
const repo = "acme/architecture";
const branch = "main";

/** What an edge reads as where its note writes no kind for it, or an answer carries none. */
const noKind = "-";
/** The kinds an edge may have. */
const edgeKinds = ["build", "runtime"];

type Json = Record<string, unknown>;

/** One architecture note: its file's name and text, and each depends_on target its front matter
 *  writes with the kind it writes for it, `noKind` where it writes none. */
interface ArchitectureNote {
  readonly file: string;
  readonly text: string;
  readonly edges: ReadonlyMap<string, string>;
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

function note(line: string): void {
  console.log(`   ${line}`);
}

/** The member `key` of `value` where `value` is a JSON object, else undefined. */
function member(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)[key]
    : undefined;
}

/** The depends_on edges the front matter of `file` writes, decoded with Bun's YAML parser: a
 *  mapping of each target to its kind, or the list form of the commit before the kinds, each of
 *  whose edges has no kind. A note with no depends_on, or a null one, has no edge. */
function edgesOf(file: string, text: string): Map<string, string> {
  const front = /^---\r?\n([\s\S]*?)\r?\n---\r?(?:\n|$)/.exec(text);
  if (front === null) setupFailed(`the notes' decode`, `${file} opens with no front matter`);
  let fields: unknown;
  try {
    fields = Bun.YAML.parse(front[1] ?? "");
  } catch (error) {
    setupFailed(`the notes' decode`, `the front matter of ${file}: ${error}`);
  }
  const written = member(fields, "depends_on");
  const edges = new Map<string, string>();
  if (written === undefined || written === null) return edges;
  if (Array.isArray(written)) {
    for (const target of written) edges.set(String(target), noKind);
    return edges;
  }
  if (typeof written === "object") {
    for (const [target, kind] of Object.entries(written)) {
      edges.set(target, kind === null || kind === "" ? noKind : String(kind));
    }
    return edges;
  }
  setupFailed(
    `the notes' decode`,
    `${file} writes depends_on as ${JSON.stringify(written)}, neither a mapping of each target to its kind nor a list`
  );
}

/** Every `*.md` of `directory`, by id (the file's name without `.md`), in name order. */
function readNotes(directory: string): Map<string, ArchitectureNote> {
  let files: string[];
  try {
    files = readdirSync(directory)
      .filter((file) => file.endsWith(".md"))
      .sort();
  } catch (error) {
    setupFailed(`the notes' read`, `${directory}: ${error}`);
  }
  if (files.length === 0) setupFailed(`the notes' read`, `${directory} holds no *.md file`);
  const notes = new Map<string, ArchitectureNote>();
  for (const file of files) {
    const text = readFileSync(join(directory, file), "utf8");
    notes.set(file.slice(0, -".md".length), { edges: edgesOf(file, text), file, text });
  }
  return notes;
}

/** A note's targets, sorted, as one comparable text. */
function targetsOf(written: ArchitectureNote): string {
  return [...written.edges.keys()].sort().join(" ");
}

/** How many of `kinds` are each edge kind, and how many are none of them, in one phrase. */
function tally(kinds: readonly string[]): string {
  const counts = edgeKinds.map((kind) => `${kinds.filter((each) => each === kind).length} ${kind}`);
  const others = kinds.filter((kind) => !edgeKinds.includes(kind)).length;
  return others === 0
    ? counts.join(" and ")
    : `${counts.join(", ")} and ${others} with no kind of build or runtime`;
}

// --- setup ---------------------------------------------------------------------------------------

const notes = readNotes(checkoutNotes);
// The ids in the order a sort of the ids gives, which is not the files' order: `daemon-api.md`
// sorts before `daemon.md`, and `daemon` before `daemon-api`.
const ids = [...notes.keys()].sort();
const notesKinds = [...notes.values()].flatMap((written) => [...written.edges.values()]);
note(
  `the checkout's notes: ${notes.size} components, ${notesKinds.length} edges in ${[...notes.values()].filter((written) => written.edges.size > 0).length} of them, ${tally(notesKinds)}`
);

// The notes the fake serves. Another directory must be the checkout's components and targets, so
// the only thing it may change is how each note writes its kinds.
const served = servedNotes === checkoutNotes ? notes : readNotes(servedNotes);
if (served !== notes) {
  const problems: string[] = [];
  const servedIDs = [...served.keys()].sort();
  if (servedIDs.join(" ") !== ids.join(" ")) {
    problems.push(`it holds the notes ${servedIDs.join(" ")}, the checkout ${ids.join(" ")}`);
  }
  for (const [id, written] of notes) {
    const other = served.get(id);
    if (other !== undefined && targetsOf(other) !== targetsOf(written)) {
      problems.push(
        `${other.file} depends on [${targetsOf(other)}], the checkout's on [${targetsOf(written)}]`
      );
    }
  }
  if (problems.length > 0) {
    setupFailed(
      `the notes of ARCHITECTURE_KINDS_E2E_NOTES=${servedNotes}`,
      `they are not the checkout's components and targets: ${problems.join("; ")}`
    );
  }
  const servedKinds = [...served.values()].flatMap((written) => [...written.edges.values()]);
  note(
    `the fake serves ${servedNotes}: the same components and targets, written ${tally(servedKinds)}`
  );
} else {
  note(`the fake serves the checkout's notes, ${checkoutNotes}`);
}

/** The facts the run's last line carries, each as it was last read. */
const facts = { commit: "not read", lastError: "not read", tree: "the tree not read" };

/** Writes the facts to the file ARCHITECTURE_KINDS_E2E_FACTS names, when it names one. */
function keepFacts(): void {
  if (factsFile === "") return;
  writeFileSync(
    factsFile,
    `commit ${facts.commit}, last_error ${facts.lastError}, edges by kind: ${facts.tree}, the notes write ${tally(notesKinds)}`
  );
}
keepFacts();

const seeded = await fetch(new URL("/__fixture/repos", githubUrl), {
  body: JSON.stringify({
    [repo]: {
      contents: "read",
      default_branch: branch,
      files: Object.fromEntries([...served.values()].map((each) => [each.file, each.text])),
      installation_id: 301,
    },
  }),
  headers: { "Content-Type": "application/json" },
  method: "PUT",
}).catch((error: unknown) => setupFailed("fake GitHub seed", error));
if (!seeded.ok) setupFailed("fake GitHub seed", `${seeded.status} ${await seeded.text()}`);

/** The commit the fake answers for the branch, which the sync must record. */
const fakeCommit = await (async () => {
  const path = `/repos/${repo}/git/ref/heads/${branch}`;
  const response = await fetch(new URL(path, githubUrl));
  const sha = member(member(await response.json(), "object"), "sha");
  if (!response.ok || typeof sha !== "string") throw new Error(`GET ${path}: ${response.status}`);
  return sha;
})().catch((error: unknown) => setupFailed("the fake's commit", error));
note(`the fake serves ${served.size} notes as ${repo}@${branch} at ${fakeCommit}`);

async function signIn(login: string): Promise<string> {
  const path = `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
  const response = await fetch(new URL(path, dispatchUrl), { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  }
  return cookie;
}

const personCookie = await signIn(person).catch((error: unknown) => setupFailed("sign-in", error));

/** The person's request: the session cookie, and the dashboard origin every cookie write needs. */
async function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  const headers: Record<string, string> = { Cookie: personCookie, Origin: origin };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(new URL(path, dispatchUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers,
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}

await asPerson("POST", "/api/v1/projects", { key: project, name: "Architecture kinds" }).catch(
  (error: unknown) => setupFailed(`project ${project}`, error)
);

// --- reads ---------------------------------------------------------------------------------------

/** The components of `GET /api/v1/projects/{key}/architecture`. */
async function treeComponents(): Promise<Json[]> {
  const path = `/api/v1/projects/${project}/architecture`;
  const components = member(await asPerson("GET", path), "components");
  if (!Array.isArray(components)) throw new Error(`GET ${path} answers no list components`);
  return components as Json[];
}

/** The two versions of the references read, each with the list its answer holds the edges in. */
const referencesReads = {
  v1: { list: "edges", path: "/api/v1/references", query: "" },
  v2: { list: "items", path: "/api/v2/references", query: "&limit=200" },
} as const;

/** The edges of the references read of `version` from component `id`, of kind depends_on. The
 *  /api/v2 read pages, so its one page must hold the whole total. */
async function edgesFrom(version: keyof typeof referencesReads, id: string): Promise<Json[]> {
  const read = referencesReads[version];
  const from = encodeURIComponent(`dispatch://${project}/component/${id}`);
  const path = `${read.path}?from=${from}&kind=depends_on${read.query}`;
  const answer = await asPerson("GET", path);
  const edges = member(answer, read.list);
  if (!Array.isArray(edges)) throw new Error(`GET ${path} answers no list ${read.list}`);
  if (version === "v2" && member(answer, "total") !== edges.length) {
    throw new Error(
      `GET ${path} answers ${edges.length} items of a total of ${JSON.stringify(member(answer, "total"))}`
    );
  }
  return edges as Json[];
}

/** An answer's kind of an edge, `noKind` where it carries none. */
function kindOf(value: unknown): string {
  return typeof value === "string" && value !== "" ? value : noKind;
}

/** The failure of an answer whose `kinds` hold one that is no edge kind, else undefined. */
function kindlessFailure(kinds: readonly string[]): string | undefined {
  const kindless = kinds.filter((kind) => !edgeKinds.includes(kind)).length;
  return kindless === 0 ? undefined : `${kindless} edges answer no kind of build or runtime`;
}

/**
 * Holds each note's answer to the note's own edges, as whole sets: `answered` reads the lines the
 * server answers for note `id` and `wanted` makes the lines its note writes. Prints each note whose
 * answer differs, and answers the failure, or undefined when every note's answer is its note's.
 */
async function eachNoteAnswers(
  what: string,
  answered: (id: string) => Promise<string[]>,
  wanted: (written: ArchitectureNote) => string[]
): Promise<string | undefined> {
  const differ: string[] = [];
  for (const [id, written] of notes) {
    const got = (await answered(id)).sort();
    const want = wanted(written);
    if (JSON.stringify(got) === JSON.stringify(want)) continue;
    differ.push(`${id}: ${what} answers [${got.join(", ")}], the note writes [${want.join(", ")}]`);
    note(differ.at(-1) ?? "");
  }
  if (differ.length === 0) return undefined;
  return `${differ.length} of ${notes.size} notes differ, the first ${differ[0]}`;
}

// --- cases ---------------------------------------------------------------------------------------

const results: { name: string; ok: boolean }[] = [];

async function runCase(name: string, body: () => Promise<string | undefined>): Promise<void> {
  console.log(`== ${name}`);
  let failure: string | undefined;
  try {
    failure = await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  console.log(failure === undefined ? `ok ${name}` : `FAIL ${name}: ${failure}`);
}

function summarise(stopped?: string): never {
  const failed = results.filter((result) => !result.ok).map((result) => result.name);
  if (stopped !== undefined) console.log(`   ${stopped}`);
  console.log(
    `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}`
  );
  process.exit(failed.length === 0 ? 0 : 1);
}

/** A source row's last_error as the facts write it: null, or its text, cut at 200 characters. */
function lastErrorOf(row: unknown): string {
  const error = member(row, "last_error");
  if (error === null) return "null";
  const text = String(error);
  return text.length > 200 ? `${JSON.stringify(text.slice(0, 200))}…` : JSON.stringify(text);
}

// The sync. The source's row, as the sync answers it and as the sources list reads it back, must
// say the import took the notes: no last_error, the fake's commit and one component per note; and
// the tree must answer exactly the notes' ids.
await runCase("the-source-takes-the-notes", async () => {
  const source = `/api/v1/projects/${project}/architecture-sources/${repo}`;
  await asPerson("PUT", source, { branch });
  note(`PUT ${source} {"branch":"${branch}"}: 200`);
  const synced = await asPerson("POST", `${source}/sync`);
  const rows = await asPerson("GET", `/api/v1/projects/${project}/architecture-sources`);
  const listed = Array.isArray(rows) ? rows.find((row) => member(row, "repo") === repo) : undefined;
  facts.commit = String(member(listed ?? synced, "last_commit"));
  facts.lastError = lastErrorOf(listed ?? synced);
  keepFacts();
  for (const [read, row] of [
    ["the sync answers", synced],
    ["the sources list reads", listed],
  ] as const) {
    note(
      `${read}: last_commit ${String(member(row, "last_commit"))}, last_error ${lastErrorOf(row)}, components ${String(member(row, "components"))}`
    );
    if (row === undefined) return `${read} no row of ${repo}`;
    if (member(row, "last_error") !== null) {
      return `${read} last_error ${JSON.stringify(member(row, "last_error"))}`;
    }
    if (member(row, "last_commit") !== fakeCommit) {
      return `${read} last_commit ${String(member(row, "last_commit"))}, want the fake's ${fakeCommit}`;
    }
    if (member(row, "components") !== notes.size) {
      return `${read} ${String(member(row, "components"))} components, want one per note, ${notes.size}`;
    }
  }
  const projected = (await treeComponents()).map((component) => String(component.id)).sort();
  note(`the tree answers ${projected.length} components`);
  if (projected.join(" ") !== ids.join(" ")) {
    return `the tree answers the components ${projected.join(" ")}, want the notes' ids ${ids.join(" ")}`;
  }
  return undefined;
});
if (results.at(-1)?.ok !== true) summarise("the sync took no notes, so no later case runs");

// The tree. Each component's dependencies must be its note's edges, each with its kind.
await runCase("the-tree-answers-each-kind", async () => {
  const components = await treeComponents();
  const answered = new Map<string, string[]>();
  for (const component of components) {
    const id = String(component.id);
    const dependencies = component.dependencies;
    // A component that answers no list dependencies answers each depends_on target with no kind.
    const lines = Array.isArray(dependencies)
      ? dependencies.map(
          (dependency) => `${member(dependency, "id")} ${kindOf(member(dependency, "kind"))}`
        )
      : (Array.isArray(component.depends_on) ? component.depends_on : []).map(
          (target) => `${target} ${noKind}`
        );
    answered.set(id, lines.sort());
    if (lines.length > 0) note(`${id}: ${lines.join(", ")}`);
  }
  const kinds = [...answered.values()].flat().map((line) => line.slice(line.lastIndexOf(" ") + 1));
  facts.tree = `the tree answered ${tally(kinds)}`;
  keepFacts();
  note(`the tree answers ${kinds.length} edges, ${tally(kinds)}`);
  const differ = await eachNoteAnswers(
    "the tree",
    async (id) => answered.get(id) ?? [],
    (written) => [...written.edges].map(([target, kind]) => `${target} ${kind}`).sort()
  );
  if (differ !== undefined) return differ;
  return kindlessFailure(kinds);
});

// The references reads, from each note's node with kind=depends_on. Each edge must be one of its
// note's, with the kind its note writes, and every one of them must be there.
for (const version of ["v1", "v2"] as const) {
  await runCase(`the-${version}-references-answer-each-kind`, async () => {
    const kinds: string[] = [];
    const differ = await eachNoteAnswers(
      `GET ${referencesReads[version].path}`,
      async (id) =>
        (await edgesFrom(version, id)).map((edge) => {
          kinds.push(kindOf(edge.dependency_kind));
          return `${member(edge.node, "id")} ${kindOf(edge.dependency_kind)}`;
        }),
      (written) => [...written.edges].map(([target, kind]) => `${project}/${target} ${kind}`).sort()
    );
    note(
      `GET ${referencesReads[version].path} from each of the ${notes.size} notes' nodes answers ${kinds.length} edges, ${tally(kinds)}`
    );
    if (differ !== undefined) return differ;
    return kindlessFailure(kinds);
  });
}

// What a client of main reads: the tree's depends_on is each component's targets, sorted, and each
// graph edge keeps its kind depends_on, its direction out and the other end's node.id, with
// dependency_kind beside them.
await runCase("a-client-of-main-reads-as-before", async () => {
  const problems: string[] = [];
  for (const component of await treeComponents()) {
    const id = String(component.id);
    const written = notes.get(id);
    const want = written === undefined ? [] : [...written.edges.keys()].sort();
    if (JSON.stringify(component.depends_on) !== JSON.stringify(want)) {
      problems.push(
        `the tree's ${id} answers depends_on ${JSON.stringify(component.depends_on)}, want ${JSON.stringify(want)}`
      );
      note(problems.at(-1) ?? "");
    }
  }
  note(
    `the tree's depends_on of ${notes.size} components read against each note's targets, sorted`
  );
  for (const version of ["v1", "v2"] as const) {
    const read = `GET ${referencesReads[version].path}`;
    let edges = 0;
    let besides = 0;
    const differ = await eachNoteAnswers(
      read,
      async (id) =>
        (await edgesFrom(version, id)).map((edge) => {
          edges++;
          if (typeof edge.dependency_kind === "string") besides++;
          return `${edge.kind} ${edge.direction} ${member(edge.node, "id")}`;
        }),
      (written) =>
        [...written.edges.keys()].map((target) => `depends_on out ${project}/${target}`).sort()
    );
    note(
      `${read}: ${edges} edges, ${besides} of them with dependency_kind beside kind, direction and node`
    );
    if (differ !== undefined) problems.push(differ);
    if (besides !== edges) {
      problems.push(`${read}: ${edges - besides} of ${edges} edges carry no dependency_kind`);
    }
  }
  return problems.length === 0 ? undefined : problems.join("; ");
});

summarise();
