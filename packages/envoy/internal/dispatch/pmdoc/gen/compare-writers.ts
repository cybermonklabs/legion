import {
  copyFileSync,
  cpSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type * as Live from "@legion/proof-editor";
import type * as DocumentJSONModule from "@legion/proof-editor/document-json";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import { Window } from "happy-dom";
import type * as YProsemirror from "y-prosemirror";
import type * as Yjs from "yjs";
import { parseScriptArgs } from "./args.ts";
import {
  type Class,
  type Rendering,
  type Unit,
  type Verdict,
  type Writer,
  writeReport,
} from "./writers-report.ts";
import {
  characters,
  holdsSpanMark,
  neutralized,
  spansKept,
  withoutEachSpanMark,
} from "./writers-span-marks.ts";

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>] [--report <file>]";
const { values } = parseScriptArgs(usage, {
  options: {
    base: { type: "string" },
    head: { type: "string" },
    fixtures: { type: "string" },
    report: { type: "string" },
  },
  allowPositionals: false,
});
if (values.base === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkouts = { base: resolve(values.base), head: resolve(values.head) };

const writers: Writer[] = ["go", "headless", "live"];
const classes: Class[] = ["span-content", "other"];
const spanMarked = "a mark written as a span (Proof's five marks and Dispatch's ask)";
const spanContentEdit =
  "a rewrite of the words inside each span to the bytes the head writes for them in place with that span's own mark taken off, but for one more backslash before each closing tag that an odd run of backslashes would otherwise escape, and of each table's padding and delimiter row and each setext underline to the head's written width; every other byte outside the spans and every span tag as at the base";

const pmdocPath = (checkout: string, ...path: string[]) =>
  join(checkout, "packages", "envoy", "internal", "dispatch", "pmdoc", ...path);

async function renderEach(
  documents: DocumentJSON[],
  write: (doc: DocumentJSON) => string | Promise<string>
): Promise<Rendering[]> {
  const renderings: Rendering[] = [];
  for (const doc of documents) {
    try {
      renderings.push({ markdown: await write(doc) });
    } catch (error) {
      renderings.push({ error: String(error) });
    }
  }
  return renderings;
}

// The Go writer's renderings come from the program gen/renderblocks, run in each checkout's pmdoc
// package. A checkout from before the program gets this checkout's copy for the run, with
// from_json.go, since such a checkout holds pmdoc.FromJSON only in a test file.
const renderProgram = "gen/renderblocks";
const ownRenderProgram = join(import.meta.dir, "renderblocks");
const fromJSON = "from_json.go";
const ownFromJSON = join(import.meta.dir, "..", fromJSON);

async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const pmdoc = pmdocPath(checkout);
  const program = join(pmdoc, renderProgram);
  const reader = join(pmdoc, fromJSON);
  const scratch = mkdtempSync(join(tmpdir(), "compare-writers-"));
  const copied: string[] = [];
  const cleanUp = () => {
    for (const path of copied.splice(0)) {
      rmSync(path, { recursive: true, force: true });
      console.error(`removed ${path}`);
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  const interrupted = () => {
    cleanUp();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    if (!existsSync(program)) {
      cpSync(ownRenderProgram, program, { recursive: true });
      copied.push(program);
      console.error(`copied ${ownRenderProgram} to ${program} for this run`);
      if (!existsSync(reader)) {
        copyFileSync(ownFromJSON, reader);
        copied.push(reader);
        console.error(`copied ${ownFromJSON} to ${reader} for this run`);
      }
    }
    const input = join(scratch, "documents.json");
    const output = join(scratch, "renderings.json");
    writeFileSync(input, JSON.stringify(documents));
    const run = Bun.spawn(["go", "run", `./${renderProgram}`, input, output], {
      cwd: pmdoc,
      env: { ...process.env, GOFLAGS: "-p=2", GOMAXPROCS: "2" },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go run ./${renderProgram} in ${pmdoc} exited ${status}:\n${log}`);
    const results: { markdown: string; error?: string }[] = JSON.parse(
      readFileSync(output, "utf8")
    );
    return results.map((result) =>
      result.error === undefined ? { markdown: result.markdown } : { error: result.error }
    );
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    cleanUp();
  }
}

async function proofWriters(checkout: string, window: Window) {
  const proofEditor = join(checkout, "packages", "proof-editor");
  const { createHeadlessProof }: typeof Headless = await import(
    join(proofEditor, "src", "lib-headless.ts")
  );
  const { documentFromJSON }: typeof DocumentJSONModule = await import(
    join(proofEditor, "src", "document-json.ts")
  );
  const { createProofEditor }: typeof Live = await import(join(proofEditor, "src", "lib.ts"));
  const { Doc }: typeof Yjs = await import(Bun.resolveSync("yjs", proofEditor));
  const { prosemirrorToYXmlFragment }: typeof YProsemirror = await import(
    Bun.resolveSync("y-prosemirror", proofEditor)
  );
  const blockSchema = JSON.parse(
    readFileSync(pmdocPath(checkout, "schema", "blocks.json"), "utf8")
  );
  const engine = await createHeadlessProof({ blockSchema });
  return {
    headless: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) =>
        engine.serializeMarkdown(documentFromJSON(engine.schema, doc))
      ),
    live: (documents: DocumentJSON[]) =>
      renderEach(documents, async (doc) => {
        const ydoc = new Doc();
        prosemirrorToYXmlFragment(
          documentFromJSON(engine.schema, doc),
          ydoc.getXmlFragment("prosemirror")
        );
        const root = window.document.createElement("div");
        window.document.body.appendChild(root);
        try {
          const handle = await createProofEditor(root as unknown as HTMLElement, {
            heatMapMode: "hidden",
            onMarkClick: () => {},
            onMarkHover: () => {},
            user: { color: "#0369a1", name: "alice" },
            ydoc,
            blockSchema,
          });
          try {
            return handle.getMarkdown();
          } finally {
            await handle.destroy();
          }
        } finally {
          root.remove();
        }
      }),
    charactersOf: (doc: DocumentJSON) => characters(documentFromJSON(engine.schema, doc)),
    charactersRead: (markdown: string) => characters(engine.parseMarkdown(markdown)),
  };
}

const spanTag = /<span data-(?:proof|dispatch)="[^"]*"(?: [a-z-]+="[^"]*")*>|<\/span>/g;
const closingTag = "</span>";

type Cut = { stretches: string[]; tags: string[]; depths: number[] };

function cutAtSpanTags(markdown: string): Cut | undefined {
  const cut: Cut = { stretches: [], tags: [], depths: [] };
  let from = 0;
  let depth = 0;
  for (const tag of markdown.matchAll(spanTag)) {
    cut.stretches.push(markdown.slice(from, tag.index));
    cut.depths.push(depth);
    cut.tags.push(tag[0]);
    depth += tag[0] === closingTag ? -1 : 1;
    if (depth < 0) return undefined;
    from = tag.index + tag[0].length;
  }
  cut.stretches.push(markdown.slice(from));
  cut.depths.push(depth);
  return depth === 0 ? cut : undefined;
}

const reference = /&#(?:[xX]([0-9a-fA-F]{1,6})|([0-9]{1,7}));/y;

function unitAt(markdown: string, at: number): { char: string; length: number } {
  if (markdown[at] === "\\" && /[!-/:-@[-`{-~]/.test(markdown[at + 1] ?? "")) {
    return { char: markdown[at + 1], length: 2 };
  }
  reference.lastIndex = at;
  const found = reference.exec(markdown);
  const code = found && (found[1] ? Number.parseInt(found[1], 16) : Number(found[2]));
  if (found && code !== null && code <= 0x10ffff) {
    return { char: String.fromCodePoint(code), length: found[0].length };
  }
  return { char: markdown[at], length: 1 };
}

function textOf(markdown: string): string {
  let text = "";
  for (let at = 0; at < markdown.length; ) {
    const unit = unitAt(markdown, at);
    text += unit.char;
    at += unit.length;
  }
  return text;
}

function pastText(copy: string, at: number, text: string): number | undefined {
  let end = at;
  for (let read = 0; read < text.length; ) {
    if (end >= copy.length) return undefined;
    const unit = unitAt(copy, end);
    if (!text.startsWith(unit.char, read)) return undefined;
    read += unit.char.length;
    end += unit.length;
  }
  return end;
}

function ownInside(head: Cut, open: number, copy: string): boolean {
  let close = open;
  for (let depth = 0; ; close++) {
    depth += head.tags[close] === closingTag ? -1 : 1;
    if (depth === 0) break;
  }
  let reached = new Set([0]);
  head.stretches.forEach((stretch, index) => {
    const ends = new Set<number>();
    for (const at of reached) {
      if (index <= open || index > close) {
        const end = pastText(copy, at, textOf(stretch));
        if (end !== undefined) ends.add(end);
        continue;
      }
      if (copy.startsWith(stretch, at)) ends.add(at + stretch.length);
      const shorter = stretch.slice(0, -1);
      if (index === close && stretch.endsWith("\\") && copy.startsWith(shorter, at)) {
        ends.add(at + shorter.length);
      }
    }
    const tag = head.tags[index];
    reached =
      tag === undefined || index === open || index === close
        ? ends
        : new Set(
            [...ends].filter((end) => copy.startsWith(tag, end)).map((end) => end + tag.length)
          );
  });
  return reached.has(copy.length);
}

function escapesAClosingTag(markdown: string): boolean {
  for (const tag of markdown.matchAll(spanTag)) {
    if (tag[0] !== closingTag) continue;
    let start = tag.index;
    while (start > 0 && markdown[start - 1] === "\\") start--;
    if ((tag.index - start) % 2 === 1) return true;
  }
  return false;
}

const spanTagAt = new RegExp(spanTag.source, "y");

function tableRow(line: string): { prefix: string; cells: string[] } | undefined {
  const start = line.indexOf("|");
  if (start < 0) return undefined;
  const cells: string[] = [];
  let from = start + 1;
  for (let at = from; at < line.length; at++) {
    spanTagAt.lastIndex = at;
    const tag = spanTagAt.exec(line);
    if (tag) at += tag[0].length - 1;
    else if (line[at] === "\\") at++;
    else if (line[at] === "|") {
      cells.push(line.slice(from, at));
      from = at + 1;
    }
  }
  return cells.length > 0 && from === line.length
    ? { prefix: line.slice(0, start), cells }
    : undefined;
}

type Alignment = { left: boolean; right: boolean };

function cellWords(cell: string, { left, right }: Alignment): string {
  const inner = cell.slice(1, -1);
  if (!right) return inner.replace(/ +$/, "");
  return left ? inner.replace(/^ +| +$/g, "") : inner.replace(/^ +/, "");
}

function alignedTable(rows: string[][], alignments: Alignment[]): string[] {
  const colons = alignments.map(({ left, right }) => Number(left) + Number(right));
  const widths = alignments.map((_, column) =>
    Math.max(colons[column] + 1, ...rows.map((row) => row[column].length))
  );
  const delimiter = alignments.map(
    ({ left, right }, column) =>
      `${left ? ":" : ""}${"-".repeat(widths[column] - colons[column])}${right ? ":" : ""}`
  );
  const line = (cells: string[]) =>
    `|${cells
      .map((cell, column) => {
        const room = widths[column] - cell.length;
        const { left, right } = alignments[column];
        const before = right ? (left ? Math.ceil(room / 2) : room) : 0;
        return ` ${" ".repeat(before)}${cell}${" ".repeat(room - before)} `;
      })
      .join("|")}|`;
  return [line(rows[0]), line(delimiter), ...rows.slice(1).map(line)];
}

type Sized = { text: string; fits: boolean };

const blank = /^[ >]*$/;
const listItemStart = /^(?:[*+-]|\d{1,9}[.)])(?: |$)/;

function sizedByWidth(markdown: string): { rest: string; sized: Sized[] } {
  const lines = markdown.split("\n");
  const rest = [...lines];
  const sized: Sized[] = [];
  let free = 0;
  for (let at = 1; at < lines.length; at++) {
    const delimiter = tableRow(lines[at]);
    const header = at > free ? tableRow(lines[at - 1]) : undefined;
    if (
      delimiter &&
      header &&
      blank.test(delimiter.prefix) &&
      delimiter.cells.every((cell) => /^ :?-+:? $/.test(cell)) &&
      header.prefix.length === delimiter.prefix.length &&
      header.cells.length === delimiter.cells.length
    ) {
      const rows = [header];
      let end = at + 1;
      for (; end < lines.length; end++) {
        const row = tableRow(lines[end]);
        if (row?.prefix !== delimiter.prefix || row.cells.length !== header.cells.length) break;
        rows.push(row);
      }
      const padded = rows.every((row) =>
        row.cells.every((cell) => cell.length > 1 && cell.startsWith(" ") && cell.endsWith(" "))
      );
      if (padded) {
        const alignments = delimiter.cells.map((cell) => ({
          left: cell[1] === ":",
          right: cell[cell.length - 2] === ":",
        }));
        const words = rows.map((row) =>
          row.cells.map((cell, column) => cellWords(cell, alignments[column]))
        );
        const written = lines.slice(at - 1, end);
        const markers = written.map((line) => line.slice(0, delimiter.prefix.length));
        const aligned = alignedTable(words, alignments);
        sized.push({
          text: written.join("\n"),
          fits: aligned.every((row, index) => markers[index] + row === written[index]),
        });
        const unpadded = (cells: string[]) => `|${cells.map((cell) => ` ${cell} `).join("|")}|`;
        const dashes = alignments.map(
          ({ left, right }) => `${left ? ":" : ""}-${right ? ":" : ""}`
        );
        [unpadded(words[0]), unpadded(dashes), ...words.slice(1).map(unpadded)].forEach(
          (row, index) => {
            rest[at - 1 + index] = markers[index] + row;
          }
        );
        free = end;
        at = end - 1;
        continue;
      }
    }
    const underline = /^([ >]*)(=+|-+)$/.exec(lines[at]);
    const last = lines[at - 1];
    if (
      underline &&
      at > free &&
      last.startsWith(underline[1]) &&
      !blank.test(last) &&
      !listItemStart.test(last.slice(underline[1].length))
    ) {
      const [, markers, run] = underline;
      let first = at - 1;
      while (first > free && !blank.test(lines[first - 1])) first--;
      sized.push({
        text: lines.slice(first, at + 1).join("\n"),
        fits: run.length === last.length - markers.length,
      });
      rest[at] = markers + run[0];
    }
  }
  return { rest: rest.join("\n"), sized };
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

function classify(
  base: Rendering,
  head: Rendering,
  copies: { neutral: { base: Rendering; head: Rendering }; ownMarkOff: Rendering[] } | undefined,
  spansIn: (markdown: string) => boolean
): Class {
  if (copies === undefined) return "other";
  const { neutral } = copies;
  if (show(neutral.base) !== show(neutral.head)) return "other";
  if (!("markdown" in base && "markdown" in head && "markdown" in neutral.head)) return "other";
  if (escapesAClosingTag(head.markdown)) return "other";
  const was = sizedByWidth(base.markdown);
  const is = sizedByWidth(head.markdown);
  if (was.sized.length !== is.sized.length) return "other";
  if (is.sized.some(({ text, fits }, index) => !fits && text !== was.sized[index].text)) {
    return "other";
  }
  const before = cutAtSpanTags(was.rest);
  const after = cutAtSpanTags(is.rest);
  if (before === undefined || after === undefined) return "other";
  if (JSON.stringify(before.tags) !== JSON.stringify(after.tags)) return "other";
  const outsideChanged = after.stretches.some(
    (stretch, index) => after.depths[index] === 0 && stretch !== before.stretches[index]
  );
  if (outsideChanged) return "other";
  const ownMarkOff = copies.ownMarkOff.flatMap((copy) =>
    "markdown" in copy ? [sizedByWidth(copy.markdown).rest] : []
  );
  const eachSpanOwn = after.tags.every(
    (tag, open) => tag === closingTag || ownMarkOff.some((copy) => ownInside(after, open, copy))
  );
  return eachSpanOwn && spansIn(head.markdown) ? "span-content" : "other";
}

const window = new Window();
Object.assign(globalThis, { document: window.document, window });
const proof = {
  base: await proofWriters(checkouts.base, window),
  head: await proofWriters(checkouts.head, window),
};

type Fixture = { name: string; pm_json: DocumentJSON };
function readFixtures(path: string): Fixture[] {
  const file: Fixture[] | { comparisonFixtures?: Fixture[] } = JSON.parse(
    readFileSync(path, "utf8")
  );
  const entries = Array.isArray(file) ? file : file.comparisonFixtures;
  if (!Array.isArray(entries))
    throw new Error(
      `${path} is neither a list of fixtures nor an object whose comparisonFixtures is one`
    );
  return entries;
}
const fixturePaths = values.fixtures
  ? [resolve(values.fixtures)]
  : [
      pmdocPath(checkouts.head, "testdata", "fixtures.json"),
      pmdocPath(checkouts.head, "testdata", "span-escape.json"),
    ];
const fixtures = fixturePaths.flatMap(readFixtures);

const units: Unit[] = fixtures.flatMap(({ name, pm_json }) => [
  { entry: name, block: "whole" as const, doc: pm_json, ownMarkOff: [] },
  ...(pm_json.content ?? []).map((block, index) => ({
    entry: name,
    block: index,
    doc: { type: "doc", content: [block] },
    ownMarkOff: [],
  })),
]);
const documents = units.map((unit) => unit.doc);
const listedCopies = new Map<string, number>();
const listed = (copy: DocumentJSON) => {
  const key = JSON.stringify(copy);
  const index = listedCopies.get(key) ?? documents.push(copy) - 1;
  listedCopies.set(key, index);
  return index;
};
const marked = units.filter((unit) => holdsSpanMark(unit.doc));
for (const unit of marked) unit.neutral = listed(neutralized(unit.doc));
const atBoth = documents.length;
for (const unit of marked) unit.ownMarkOff = withoutEachSpanMark(unit.doc).map(listed);

const renderings = {} as Record<Writer, { base: Rendering[]; head: Rendering[] }>;
for (const writer of writers) {
  const sides = {} as { base: Rendering[]; head: Rendering[] };
  for (const side of ["base", "head"] as const) {
    const started = performance.now();
    const written = side === "base" ? documents.slice(0, atBoth) : documents;
    sides[side] =
      writer === "go"
        ? await renderWithGo(checkouts[side], written)
        : await proof[side][writer](written);
    const seconds = ((performance.now() - started) / 1000).toFixed(1);
    console.error(`${writer} ${side}: ${written.length} documents in ${seconds} s`);
  }
  renderings[writer] = sides;
}
await window.happyDOM.close();

const counts = Object.fromEntries(
  writers.map((writer) => [writer, Object.fromEntries(classes.map((name) => [name, 0]))])
) as Record<Writer, Record<Class, number>>;
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
const verdicts: Record<Writer, Verdict[]> = { go: [], headless: [], live: [] };
const failures: string[] = [];
const edits = new Map<string, Writer[]>();
const blocksFirst = [...units.entries()].sort(
  ([, left], [, right]) => Number(left.block === "whole") - Number(right.block === "whole")
);
for (const writer of writers) {
  const { base, head } = renderings[writer];
  for (const [index, unit] of blocksFirst) {
    if (show(base[index]) === show(head[index])) {
      const refused = "error" in base[index];
      verdicts[writer][index] = { verdict: refused ? "refused at both" : "equal" };
      if (refused && unit.block !== "whole") refusedByBoth[writer]++;
      continue;
    }
    const { neutral } = unit;
    const kind = classify(
      base[index],
      head[index],
      neutral === undefined
        ? undefined
        : {
            neutral: { base: base[neutral], head: head[neutral] },
            ownMarkOff: unit.ownMarkOff.map((copy) => head[copy]),
          },
      (markdown) => {
        try {
          return spansKept(proof.head.charactersOf(unit.doc), proof.head.charactersRead(markdown));
        } catch {
          return false;
        }
      }
    );
    verdicts[writer][index] = { verdict: "differs", class: kind };
    if (unit.block === "whole" && kind !== "other") continue;
    counts[writer][kind]++;
    const copiesWritten =
      neutral !== undefined && kind === "other"
        ? ` neutralized base ${show(base[neutral])} head ${show(head[neutral])} each without its own mark ${unit.ownMarkOff.map((copy) => show(head[copy])).join(" ")}`
        : "";
    console.log(
      `${unit.entry} block ${unit.block} ${writer} ${kind} base ${show(base[index])} head ${show(head[index])}${copiesWritten}`
    );
    if (kind === "other") failures.push(`${unit.entry} block ${unit.block} (${writer})`);
    else {
      const key = `${unit.entry} block ${unit.block}`;
      edits.set(key, [...(edits.get(key) ?? []), writer]);
    }
  }
}

if (values.report !== undefined) {
  writeReport(resolve(values.report), {
    checkouts,
    fixtures: fixturePaths,
    units,
    writers,
    renderings,
    verdicts,
  });
}

const blocks = units.length - fixtures.length;
const markedBlocks = units.filter((unit) => unit.block !== "whole" && unit.neutral !== undefined);
console.log(
  `\nsummary: ${blocks} blocks of ${fixtures.length} entries, ${markedBlocks.length} of them holding ${spanMarked}`
);
console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
for (const writer of writers) {
  const line = classes.map((name) => `${name} ${counts[writer][name]}`).join(", ");
  console.log(`  ${writer}: ${line}; refused at both: ${refusedByBoth[writer]}`);
}
if (failures.length > 0) {
  console.log(`\nFAIL: ${failures.length} changed other than by ${spanContentEdit}:`);
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log(`\nOK: every change is ${spanContentEdit}. The blocks it edits:`);
for (const [block, editors] of edits) console.log(`  ${block} (${editors.join(", ")})`);
process.exit(0);
