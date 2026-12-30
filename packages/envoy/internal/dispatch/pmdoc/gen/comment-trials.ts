import { readFileSync } from "node:fs";
import { availableParallelism } from "node:os";
import { isMainThread, parentPort, Worker, workerData } from "node:worker_threads";
import * as Y from "yjs";
import { parseScriptArgs } from "./args.ts";

const USAGE =
  "usage: bun run gen/comment-trials.ts [--workers <count>] <base file> <head file> [<seed>...]";
const FULL_COUNT = 6000;
const UNDO_EVERY = 3;
const CONNECTION = "the connection";

type SetName = "first" | "edges" | "second";
type Case = { client: number; state: string; write: string };
type Trial = { case: number; seed: number };
type Run = { text: string; marks: Record<string, unknown> | null };
type RewrittenState = { shape: string; state: string; paragraphs: Run[][] };
type TrialsFile = {
  commit: string;
  set: SetName;
  cases: Case[];
  trials: Trial[];
  rewritten: RewrittenState[];
};

type Marks = ReadonlyMap<string, unknown>;
type Letter = { id: string; text: string; paragraph: number; marks: Marks };
type Page = { doc: Y.Doc; unsent: Letter[] };

type Finding =
  | "typed word"
  | "text"
  | "comment"
  | "undone comment"
  | "comment of one side"
  | "text after an undo"
  | "mark"
  | "undone mark"
  | "typed word inside"
  | "page and server differ"
  | "letter twice";
type Result = { seed: number; base: Finding[]; head: Finding[] };
type Share = { base: Case[]; head: Case[]; trials: Trial[] };

type Row = {
  title: string;
  finding: Finding;
  undone?: Finding;
  noneAtBase?: true;
  most: (base: number, set: SetName) => number;
};

const ROWS: Row[] = [
  {
    title: "a typed word is missing with no undo, or left the words that it was typed between",
    finding: "typed word",
    most: () => 0,
  },
  {
    title: "text is missing with no undo, or text that the undo does not concern",
    finding: "text",
    most: () => 0,
  },
  {
    title: "a comment covers wrong text or loses words",
    finding: "comment",
    undone: "undone comment",
    most: (base) => base,
  },
  {
    title: "a comment of one side alone is missing from its text, or covers nothing",
    finding: "comment of one side",
    most: (base) => base + 20,
  },
  {
    title: "text that an undo should bring back is missing",
    finding: "text after an undo",
    most: (base) => base + 20,
  },
  {
    title: "another mark is missing or covers other text",
    finding: "mark",
    undone: "undone mark",
    most: (base, set) => base + (set === "edges" ? 100 : 60),
  },
  {
    title: "a typed word stands inside the server's new text",
    finding: "typed word inside",
    most: () => 0,
  },
  {
    title: "the page and the server end with other text or marks",
    finding: "page and server differ",
    noneAtBase: true,
    most: () => 0,
  },
  {
    title: "a letter stands twice",
    finding: "letter twice",
    noneAtBase: true,
    most: () => 0,
  },
];

function randomFrom(seed: number): () => number {
  let state = seed * 2654435761 + 1;
  return () => {
    state = (Math.imul(state ^ (state >>> 15), 2246822519) + 0x9e3779b9) >>> 0;
    return ((state ^ (state >>> 13)) >>> 0) / 4294967296;
  };
}

function bytesOf(encoded: string): Uint8Array {
  return Buffer.from(encoded, "base64");
}

function paragraphsOf(doc: Y.Doc): Y.XmlText[] {
  return doc
    .getXmlFragment("prosemirror")
    .toArray()
    .map((block) => {
      const text = block instanceof Y.XmlElement ? block.get(0) : undefined;
      if (!(text instanceof Y.XmlText)) throw new Error("a block of the document holds no text");
      return text;
    });
}

function lettersOf(doc: Y.Doc, firstId = (id: string) => id): Letter[] {
  const letters: Letter[] = [];
  for (const [paragraph, text] of paragraphsOf(doc).entries()) {
    let marks = new Map<string, unknown>();
    for (let item = text._start; item; item = item.right) {
      if (item.deleted) continue;
      const { content, id } = item;
      if (content instanceof Y.ContentFormat) {
        marks = new Map(marks);
        if (content.value === null) marks.delete(content.key);
        else marks.set(content.key, content.value);
      } else if (content instanceof Y.ContentString) {
        for (const [at, unit] of content.str.split("").entries()) {
          letters.push({
            id: firstId(`${id.client}:${id.clock + at}`),
            text: unit,
            paragraph,
            marks,
          });
        }
      }
    }
  }
  return letters;
}

function byId(letters: Letter[]): Map<string, Letter> {
  return new Map(letters.map((letter) => [letter.id, letter]));
}

function firstIds(page: Y.Doc): (id: string) => string {
  const restored = new Map<string, string>();
  for (const items of page.store.clients.values()) {
    for (const item of items) {
      if (!(item instanceof Y.Item) || !item.redone) continue;
      for (let at = 0; at < item.length; at++) {
        restored.set(
          `${item.redone.client}:${item.redone.clock + at}`,
          `${item.id.client}:${item.id.clock + at}`
        );
      }
    }
  }
  return (id) => {
    let first = id;
    for (let before = restored.get(first); before; before = restored.get(first)) first = before;
    return first;
  };
}

function playPage(seed: number, state: Uint8Array, write?: Uint8Array): Page {
  const random = randomFrom(seed + 1);
  const doc = new Y.Doc({ gc: false });
  doc.clientID = 1000 + Math.floor(random() * 2 ** 31);
  Y.applyUpdate(doc, state, CONNECTION);
  const undo = new Y.UndoManager(doc.getXmlFragment("prosemirror"), { captureTimeout: 0 });
  const edits = 1 + Math.floor(random() * 6);
  for (let edit = 0; edit < edits; edit++) {
    const paragraphs = paragraphsOf(doc);
    const text = paragraphs[Math.floor(random() * paragraphs.length)];
    const from = Math.floor(random() * text.length);
    const size = Math.min(1 + Math.floor(random() * 40), text.length - from);
    const kind = Math.floor(random() * 5);
    if (kind < 2) text.insert(from, `{${seed}-${edit}}`);
    else if (kind === 2) text.delete(from, size);
    else if (kind === 3) text.format(from, size, { strong: {} });
    else {
      text.format(from, size, {
        [`proofComment--page${edit}`]: { id: `p${edit}`, by: "user:bob" },
      });
    }
    undo.stopCapturing();
  }
  const unsent = lettersOf(doc);
  if (write) Y.applyUpdate(doc, write, CONNECTION);
  if (seed % UNDO_EVERY === 0) {
    for (let step = Math.floor(random() * edits); step >= 0; step--) undo.undo();
  }
  return { doc, unsent };
}

function sameMarks(left: Marks, right: Marks): boolean {
  if (left.size !== right.size) return false;
  for (const [key, value] of left) {
    if (!right.has(key) || JSON.stringify(right.get(key)) !== JSON.stringify(value)) return false;
  }
  return true;
}

function sameLetters(left: Letter[], right: Letter[]): boolean {
  return (
    left.length === right.length &&
    left.every((letter, at) => {
      const other = right[at];
      return (
        letter.id === other.id &&
        letter.text === other.text &&
        letter.paragraph === other.paragraph &&
        sameMarks(letter.marks, other.marks)
      );
    })
  );
}

function placeFindings(
  old: Map<string, Letter>,
  server: Map<string, Letter>,
  page: Letter[],
  end: Letter[]
): Finding[] {
  const findings: Finding[] = [];
  const places = new Map(end.map((letter, at) => [letter.id, at]));
  const neighbour = (from: number, step: 1 | -1) => {
    const { paragraph } = page[from];
    for (let at = from + step; page[at]?.paragraph === paragraph; at += step) {
      const place = old.has(page[at].id) ? places.get(page[at].id) : undefined;
      if (place !== undefined) return place;
    }
    return undefined;
  };
  const written = new Map<number, { first: number; last: number }>();
  for (const [at, { id, paragraph }] of end.entries()) {
    if (old.has(id) || !server.has(id)) continue;
    const { first } = written.get(paragraph) ?? { first: at };
    written.set(paragraph, { first, last: at });
  }
  for (const [from, { id, paragraph }] of page.entries()) {
    const place = old.has(id) ? undefined : places.get(id);
    if (place === undefined) continue;
    const left = neighbour(from, -1) ?? -1;
    const right = neighbour(from, 1) ?? end.length;
    if (end[place].paragraph !== paragraph || place < left || place > right) {
      findings.push("typed word");
    }
    const around = written.get(end[place].paragraph);
    if (around && around.first < place && place < around.last) findings.push("typed word inside");
  }
  return findings;
}

function markFindings(
  old: Map<string, Letter>,
  server: Map<string, Letter>,
  page: Map<string, Letter>,
  unsent: Map<string, Letter>,
  end: Letter[]
): Finding[] {
  const findings: Finding[] = [];
  const isComment = (key: string) => key.startsWith("proofComment--");
  const standing = new Set<string>();
  const expected = new Set<string>();
  for (const { id, marks } of end) {
    const atServer = server.get(id)?.marks;
    const onPage = page.get(id)?.marks;
    for (const key of marks.keys()) {
      if (isComment(key)) standing.add(key);
      if (atServer?.has(key) || onPage?.has(key)) continue;
      const undone = unsent.get(id)?.marks.has(key);
      if (isComment(key)) findings.push(undone ? "undone comment" : "comment");
      else findings.push(undone ? "undone mark" : "mark");
    }
    for (const key of new Set([...(atServer?.keys() ?? []), ...(onPage?.keys() ?? [])])) {
      const both = atServer?.has(key) && onPage?.has(key);
      if (!both && old.get(id)?.marks.has(key)) continue;
      if (isComment(key)) expected.add(key);
      if (marks.has(key)) continue;
      if (!isComment(key)) findings.push("mark");
      else findings.push(both ? "comment" : "comment of one side");
    }
  }
  if ([...expected].some((key) => !standing.has(key))) findings.push("comment of one side");
  return findings;
}

function judge(seed: number, state: Uint8Array, write: Uint8Array, old: Letter[], alone: Page) {
  const server = new Y.Doc();
  Y.applyUpdate(server, state);
  Y.applyUpdate(server, write);
  const atServer = byId(lettersOf(server));
  const { doc } = playPage(seed, state, write);
  Y.applyUpdate(server, Y.encodeStateAsUpdate(doc, Y.encodeStateVector(server)));

  const before = byId(old);
  const unsent = byId(alone.unsent);
  const pageLetters = lettersOf(alone.doc, firstIds(alone.doc));
  const onPage = byId(pageLetters);
  const firstId = firstIds(doc);
  const letters = lettersOf(server, firstId);
  const end = byId(letters);

  const findings = [
    ...placeFindings(before, atServer, pageLetters, letters),
    ...markFindings(before, atServer, onPage, unsent, letters),
  ];
  if (!sameLetters(letters, lettersOf(doc, firstId))) findings.push("page and server differ");
  if (end.size !== letters.length) findings.push("letter twice");
  for (const id of atServer.keys()) {
    if (end.has(id)) continue;
    if (!before.has(id)) findings.push("text");
    else if (onPage.has(id)) findings.push(unsent.has(id) ? "text" : "text after an undo");
  }
  for (const id of onPage.keys()) {
    if (end.has(id) || before.has(id)) continue;
    findings.push(unsent.has(id) ? "typed word" : "text after an undo");
  }
  return [...new Set(findings)];
}

function runShare({ base, head, trials }: Share): Result[] {
  return trials.map(({ case: index, seed }) => {
    const state = bytesOf(base[index].state);
    const start = new Y.Doc();
    Y.applyUpdate(start, state);
    const old = lettersOf(start);
    const alone = playPage(seed, state);
    const judged = ({ write }: Case) => judge(seed, state, bytesOf(write), old, alone);
    return { seed, base: judged(base[index]), head: judged(head[index]) };
  });
}

async function runTrials(share: Share, workers: number): Promise<Result[]> {
  const shares = Array.from({ length: Math.min(workers, share.trials.length) }, (_, index) => ({
    ...share,
    trials: share.trials.filter((_, at) => at % workers === index),
  }));
  const results = await Promise.all(
    shares.map((one) => {
      const { promise, resolve, reject } = Promise.withResolvers<Result[]>();
      const worker = new Worker(new URL(import.meta.url), { workerData: one });
      worker.once("message", resolve);
      worker.once("error", reject);
      worker.once("exit", (code) =>
        reject(new Error(`a worker ended with ${code} and no results`))
      );
      return promise;
    })
  );
  return results.flat().sort((left, right) => left.seed - right.seed);
}

function refuse(message: string): never {
  console.error(`comment-trials.ts: ${message}`);
  process.exit(2);
}

function readTrials(path: string): TrialsFile {
  return JSON.parse(readFileSync(path, "utf8"));
}

function refuseUnlike(base: TrialsFile, head: TrialsFile) {
  if (base.commit === head.commit) refuse(`both files name the commit ${base.commit}`);
  if (base.set !== head.set) refuse(`the sets differ: ${base.set} and ${head.set}`);
  for (const { commit, trials } of [base, head]) {
    if (trials.length < FULL_COUNT) {
      refuse(`the file of ${commit} holds ${trials.length} trials, fewer than ${FULL_COUNT}`);
    }
  }
  if (base.trials.length !== head.trials.length || base.cases.length !== head.cases.length) {
    refuse("the files hold different numbers of trials or cases");
  }
  for (const [index, one] of base.cases.entries()) {
    const other = head.cases[index];
    if (one.state !== other.state) refuse(`the first states of case ${index} differ`);
    if (one.client !== other.client) refuse(`the server's client ids of case ${index} differ`);
  }
  for (const [index, one] of base.trials.entries()) {
    const other = head.trials[index];
    if (one.seed !== other.seed || one.case !== other.case) refuse(`the trials ${index} differ`);
  }
}

function chosenTrials(file: TrialsFile, seeds: string[]): Trial[] {
  if (seeds.length === 0) return file.trials;
  return seeds.map((seed) => {
    const trial = file.trials.find((one) => String(one.seed) === seed);
    return trial ?? refuse(`no trial has the seed ${seed}`);
  });
}

function joinedRuns(runs: Iterable<{ text: string; marks: Iterable<[string, unknown]> }>): string {
  const joined: { text: string; marks: string }[] = [];
  for (const run of runs) {
    const marks = JSON.stringify([...run.marks].sort(([left], [right]) => (left < right ? -1 : 1)));
    const last = joined.at(-1);
    if (last?.marks === marks) last.text += run.text;
    else joined.push({ text: run.text, marks });
  }
  return JSON.stringify(joined);
}

function rewrittenFaults(file: TrialsFile): string[] {
  const shapes = file.set === "first" ? ["words", "paragraphs"] : [];
  return shapes.flatMap((shape) => {
    const rewritten = file.rewritten.find((one) => one.shape === shape);
    if (!rewritten) return [`${file.commit} holds no state after 50 rewrites of ${shape}`];
    const doc = new Y.Doc();
    Y.applyUpdate(doc, bytesOf(rewritten.state));
    const letters = lettersOf(doc);
    const { paragraphs } = rewritten;
    const differs = paragraphs.findIndex(
      (runs, paragraph) =>
        joinedRuns(letters.filter((letter) => letter.paragraph === paragraph)) !==
        joinedRuns(runs.map(({ text, marks }) => ({ text, marks: Object.entries(marks ?? {}) })))
    );
    if (differs < 0 && paragraphsOf(doc).length === paragraphs.length) return [];
    return [`${file.commit}: Yjs reads the state after 50 rewrites of ${shape} otherwise`];
  });
}

function reportRow(row: Row, results: Result[], set: SetName, judged: boolean): boolean {
  const seedsWith = (side: "base" | "head", findings: (Finding | undefined)[]) =>
    results.filter((result) => result[side].some((one) => findings.includes(one)));
  const base = seedsWith("base", [row.finding, row.undone]);
  const head = seedsWith("head", [row.finding, row.undone]);
  const most = row.most(base.length, set);
  const missed = head.length > most || (row.noneAtBase === true && base.length > 0);
  const verdict = missed ? "MISSED" : "kept";
  console.log(row.title);
  console.log(
    `  base ${base.length}, head ${head.length}${judged ? `, at most ${most}: ${verdict}` : ""}`
  );
  if (row.undone) {
    const [baseAlone, headAlone] = (["base", "head"] as const).map(
      (side) => seedsWith(side, [row.finding]).length
    );
    console.log(`  without what the page undid: base ${baseAlone}, head ${headAlone}`);
  }
  const listed = (name: string, of: Result[], without: Result[]) => {
    const seeds = of.filter((result) => !without.includes(result)).map((result) => result.seed);
    if (seeds.length > 0) console.log(`  ${name} ${seeds.length}: ${seeds.join(" ")}`);
  };
  listed("worse", head, base);
  listed("better", base, head);
  return judged && missed;
}

async function main() {
  const { values, positionals } = parseScriptArgs(USAGE, {
    options: { workers: { type: "string" } },
    allowPositionals: true,
  });
  const workers = values.workers === undefined ? availableParallelism() : Number(values.workers);
  const [basePath, headPath, ...seeds] = positionals;
  if (!headPath || !Number.isInteger(workers) || workers < 1) {
    console.error(USAGE);
    process.exit(2);
  }
  const base = readTrials(basePath);
  const head = readTrials(headPath);
  refuseUnlike(base, head);
  const trials = chosenTrials(head, seeds);
  const judged = seeds.length === 0;

  const results = await runTrials({ base: base.cases, head: head.cases, trials }, workers);
  console.log(
    `set ${head.set}, ${results.length} trials: base ${base.commit}, head ${head.commit}`
  );
  const missed = ROWS.filter((row) => reportRow(row, results, head.set, judged));
  const faults = [base, head].flatMap(rewrittenFaults);
  for (const fault of faults) console.log(fault);
  if (!judged) {
    console.log(
      `no result: ${results.length} of ${head.trials.length} trials ran, so no limit is judged`
    );
  } else {
    console.log(`set ${head.set}: ${missed.length} limits are missed`);
  }
  process.exit(missed.length + faults.length > 0 ? 1 : 0);
}

if (isMainThread) await main();
else parentPort?.postMessage(runShare(workerData as Share));
