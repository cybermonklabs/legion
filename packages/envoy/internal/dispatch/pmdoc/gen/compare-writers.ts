// compare-writers.ts - every pmdoc fixture written by each of this repository's Markdown writers
// at two checkouts, and each block whose writing changed between them, classified.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH.
//
// What it compares. The fixtures are the head's testdata/fixtures.json, or the file --fixtures
// names, in the same shape (only each entry's name and pm_json are read). Each top-level block of
// each entry's pm_json is put in a document of its own, and each of those documents, and each
// entry's whole document, is written by three writers, once with the base checkout's code and once
// with the head's:
//   go        pmdoc.Render, through gen/render-blocks, which runs with `go run` in the checkout's
//             packages/envoy;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
//
// How it classifies. A block whose writing differs between base and head is, for each writer:
//   r5           when the block holds, anywhere inside it, the shape R5 changes - a list item, not
//                a task, whose first child is an empty paragraph and whose second is a bullet or
//                ordered list (the shape Tab makes when it moves an item into an empty sub-item) -
//                and nothing else in it changed: a copy of the block with that shape taken out,
//                each such item's empty first paragraph given the word R5 (neutralized), is written
//                alike at base and head, or but for the bare-marker edit and the blank lines the
//                word itself makes (withoutNeutralJoins);
//   bare-marker  when it is the one other edit R5 names: an empty list item written as its bare
//                marker in place of the HTML line break the base wrote after it (bareMarkerEdit);
//   other        for anything else, which is what the comparison is there to catch.
// A block written alone does not show a writer's choice that rests on the block before it (the
// marker of a list after a list, the lines between two blocks), so each entry's whole document is
// compared too: an entry whose whole writing differs while none of its blocks' does is listed as
// block "whole", class other.
//
// It prints one line per differing block, then a count per writer and class, and exits 1 when
// any block is other, naming each.
import { copyFileSync, existsSync, mkdirSync, readFileSync, rmdirSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import type * as Live from "@legion/proof-editor";
import type * as DocumentJSONModule from "@legion/proof-editor/document-json";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import { Window } from "happy-dom";
import type * as YProsemirror from "y-prosemirror";
import type * as Yjs from "yjs";
import { parseScriptArgs } from "./args.ts";

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]";
const { values } = parseScriptArgs(usage, {
  options: { base: { type: "string" }, head: { type: "string" }, fixtures: { type: "string" } },
  allowPositionals: false,
});
if (values.base === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkouts = { base: resolve(values.base), head: resolve(values.head) };

type Rendering = { markdown: string } | { error: string };
type Writer = "go" | "headless" | "live";
type Class = "r5" | "bare-marker" | "other";
const writers: Writer[] = ["go", "headless", "live"];
const classes: Class[] = ["r5", "bare-marker", "other"];

const pmdocPath = (checkout: string, ...path: string[]) =>
  join(checkout, "packages", "envoy", "internal", "dispatch", "pmdoc", ...path);

/** Writes each document in turn, a throw being that document's rendering. */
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

// The Go writer. gen/render-blocks is this script's companion, and a checkout older than the
// script does not have it: that checkout runs this script's copy, put at the same path so that it
// compiles against that checkout's own pmdoc, and removed again however the run ends.
const renderProgram = join("internal", "dispatch", "pmdoc", "gen", "render-blocks");
const ownRenderProgram = join(import.meta.dir, "render-blocks", "main.go");

async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const envoy = join(checkout, "packages", "envoy");
  const directory = join(envoy, renderProgram);
  const program = join(directory, "main.go");
  let removeCopy = () => {};
  if (!existsSync(program)) {
    const madeDirectory = !existsSync(directory);
    mkdirSync(directory, { recursive: true });
    copyFileSync(ownRenderProgram, program);
    console.error(`copied ${ownRenderProgram} to ${program} for this run`);
    removeCopy = () => {
      removeCopy = () => {};
      rmSync(program, { force: true });
      if (madeDirectory) rmdirSync(directory);
      console.error(`removed ${program}`);
    };
  }
  // A signal ends the process without running `finally`, so an interrupted run removes it here.
  const interrupted = () => {
    removeCopy();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    const run = Bun.spawn(["go", "run", `./${renderProgram}`], {
      cwd: envoy,
      env: { ...process.env, GOFLAGS: "-p=2", GOMAXPROCS: "2" },
      stdin: new Blob([JSON.stringify(documents)]),
      stdout: "pipe",
      stderr: "inherit",
    });
    const [output, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0) throw new Error(`go run ./${renderProgram} in ${envoy} exited ${status}`);
    const results: { markdown: string; error?: string }[] = JSON.parse(output);
    return results.map((result) =>
      result.error === undefined ? { markdown: result.markdown } : { error: result.error }
    );
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    removeCopy();
  }
}

/**
 * The two Proof editor writers of one checkout. Its modules are imported by a path known only at
 * run time, so the imports cannot be static; the types are the head's.
 *
 * Both take a fixture's JSON as the headless engine's parse built it, through `documentFromJSON`:
 * `Schema.nodeFromJSON` refuses an attribute that parse writes (an image's null title,
 * src/document-json.ts).
 */
async function proofWriters(checkout: string, window: Window) {
  const proofEditor = join(checkout, "packages", "proof-editor");
  const { createHeadlessProof }: typeof Headless = await import(
    join(proofEditor, "src", "lib-headless.ts")
  );
  const { documentFromJSON }: typeof DocumentJSONModule = await import(
    join(proofEditor, "src", "document-json.ts")
  );
  const { createProofEditor }: typeof Live = await import(join(proofEditor, "src", "lib.ts"));
  // The checkout's own Yjs and y-prosemirror, the ones its editor binds: a Y.Doc of another copy
  // fails Yjs's constructor checks. Two checkouts load two copies, so Yjs warns that it "was
  // already imported"; each editor only ever meets its own.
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
    // A fresh editor for each document, built as tests/marks-editor.ts builds one: Dispatch's
    // margin configuration, over a Y.Doc seeded with the document, as a browser's editor is seeded
    // from the stored one. Only the window is shared.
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
  };
}

/** Whether `node` is an item of R5's shape: a list item, not a task (whose `checked` is set),
 *  whose first child is an empty paragraph and whose second is a bullet or ordered list. */
function isR5Item(node: DocumentJSON): boolean {
  const [first, second] = node.content ?? [];
  return (
    node.type === "list_item" &&
    node.attrs?.checked == null &&
    first?.type === "paragraph" &&
    !first.content?.length &&
    (second?.type === "bullet_list" || second?.type === "ordered_list")
  );
}

function holdsR5Shape(node: DocumentJSON): boolean {
  return isR5Item(node) || (node.content ?? []).some(holdsR5Shape);
}

const neutralWord = "R5";

/**
 * `node` with R5's shape taken out: each item of that shape has `neutralWord` in its first
 * paragraph. R5 changes how those items are written and nothing else, so the rest of the block,
 * written in this copy, must not change: a block whose copy changes is other, though it holds the
 * shape.
 */
function neutralized(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  const content = node.content.map(neutralized);
  if (isR5Item(node))
    content[0] = { ...content[0], content: [{ type: "text", text: neutralWord }] };
  return { ...node, content };
}

// An empty list item as main's live editor writes it, measured at d679cfeb: its marker, one space
// and `<br />` - `* <br />`, `1. <br />`, `7. <br />` - and in a task item the box between them -
// `* [ ] <br />`, `* [x] <br />`, `1. [ ] <br />`. The line may open with the containers around
// the list: an indent, a blockquote's `>`, a footnote definition's label (`[^a]: * <br />`). The
// head writes the marker alone (`*`, `1.`), and an empty task item's box goes with the `<br />`:
// no markdown reads an empty task back as a task, as the Go renderer's list writer says where it
// writes a task holding only an empty paragraph as a plain empty item (`emptyTask`, render.go).
const containers = String.raw`(?:[>\s]|\[\^[^\]]+\]:)*`;
const marker = String.raw`(?:[*+-]|\d{1,9}[.)])`;
const emptyItemBreak = new RegExp(String.raw`^(${containers}${marker})(?: \[[ xX]\])? <br />$`);
const bareMarkerLine = new RegExp(`^${containers}${marker}$`);
const listMarkerLine = new RegExp(`^${containers}${marker}(?: |$)`);
const leadingContainers = new RegExp(`^${containers}`);
const blankLine = /^[>\s]*$/;
const neutralItemLine = new RegExp(`^${containers}${marker} ${neutralWord}$`);

/** How far in a line's own content starts: the width of the containers and indent before it. */
const depth = (line: string) => leadingContainers.exec(line)?.[0].length ?? 0;

/**
 * Whether the bare-marker sub-item on `lines[at]` holds nothing after its empty paragraph: the
 * next line that is not blank stands no deeper than its marker, or there is none. It may also open
 * a list deeper in, where the sub-item holds R5's shape.
 */
function holdsNothingElse(lines: string[], at: number): boolean {
  const next = lines.slice(at + 1).find((line) => !blankLine.test(line));
  return next === undefined || depth(next) <= depth(lines[at]) || listMarkerLine.test(next);
}

/**
 * Whether `head` is `base` with each empty list item's `<br />` taken out, its marker kept. The
 * head may also add one blank line between an item's words and a sub-item written as a bare marker
 * that holds nothing else, as the join rule adds it (`nonInterruptingSublistJoin`,
 * src/empty-list-paragraph.ts): a bare marker cannot interrupt a paragraph, so without it the
 * sub-item would read back as more of the item's words.
 */
function bareMarkerEdit(base: string, head: string): boolean {
  const want = base.split("\n").map((line) => line.replace(emptyItemBreak, "$1"));
  const got = head.split("\n");
  let next = 0;
  for (let index = 0; index < got.length; index++) {
    if (got[index] === want[next]) {
      next++;
      continue;
    }
    const before = got[index - 1];
    const after = got[index + 1];
    const addedBlank =
      blankLine.test(got[index]) &&
      before !== undefined &&
      !blankLine.test(before) &&
      !bareMarkerLine.test(before) &&
      after !== undefined &&
      bareMarkerLine.test(after) &&
      after === want[next] &&
      holdsNothingElse(got, index + 1);
    if (!addedBlank) return false;
  }
  return next === want.length;
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

/** Whether head writes what base wrote, or the same but for the bare-marker edit. */
const alikeButBareMarkers = (base: Rendering, head: Rendering) =>
  show(base) === show(head) ||
  ("markdown" in base && "markdown" in head && bareMarkerEdit(base.markdown, head.markdown));

/**
 * A neutralized copy's writing without the blank lines its own word makes. The word gives words to
 * an item that had none, and the join rule puts a blank line between an item's words and a sublist
 * that cannot interrupt them (an ordered list that starts past 1, as well as a bare marker): the
 * block itself has no such line, since its item has no words for the rule to act on.
 */
function withoutNeutralJoins(rendering: Rendering): Rendering {
  if ("error" in rendering) return rendering;
  const lines = rendering.markdown.split("\n");
  const kept = lines.filter((line, index) => {
    const before = lines[index - 1];
    const after = lines[index + 1];
    return !(
      blankLine.test(line) &&
      before !== undefined &&
      neutralItemLine.test(before) &&
      after !== undefined &&
      listMarkerLine.test(after) &&
      depth(after) > depth(before)
    );
  });
  return { markdown: kept.join("\n") };
}

const fixturesPath = values.fixtures
  ? resolve(values.fixtures)
  : pmdocPath(checkouts.head, "testdata", "fixtures.json");
type Fixture = { name: string; pm_json: DocumentJSON };
const fixtures: Fixture[] = JSON.parse(readFileSync(fixturesPath, "utf8"));
// Every document written, in one list each writer takes whole: per entry its whole document, then
// each of its blocks alone, and after them all the neutralized copy of each block holding R5's
// shape (`neutral`, its index in that list). Every block of every entry is written, not only the
// blocks of an entry whose whole writing differs: with main at d679cfeb as the base, a run took
// 39 s, of which each checkout's live editor took 17 s for its 2,172 documents (a fresh editor for
// each).
type Unit = { entry: string; block: number | "whole"; doc: DocumentJSON; neutral?: number };
const units: Unit[] = fixtures.flatMap(({ name, pm_json }) => [
  { entry: name, block: "whole" as const, doc: pm_json },
  ...(pm_json.content ?? []).map((block, index) => ({
    entry: name,
    block: index,
    doc: { type: "doc", content: [block] },
  })),
]);
const documents = units.map((unit) => unit.doc);
for (const unit of units) {
  if (unit.block !== "whole" && holdsR5Shape(unit.doc))
    unit.neutral = documents.push(neutralized(unit.doc)) - 1;
}

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, because the editor draws from `globalThis.document`.
const window = new Window();
Object.assign(globalThis, { document: window.document, window });
const proof = {
  base: await proofWriters(checkouts.base, window),
  head: await proofWriters(checkouts.head, window),
};

const renderings = {} as Record<Writer, { base: Rendering[]; head: Rendering[] }>;
for (const writer of writers) {
  const sides = {} as { base: Rendering[]; head: Rendering[] };
  for (const side of ["base", "head"] as const) {
    const started = performance.now();
    sides[side] =
      writer === "go"
        ? await renderWithGo(checkouts[side], documents)
        : await proof[side][writer](documents);
    const seconds = ((performance.now() - started) / 1000).toFixed(1);
    console.error(`${writer} ${side}: ${documents.length} documents in ${seconds} s`);
  }
  renderings[writer] = sides;
}
await window.happyDOM.close();

const counts = Object.fromEntries(
  writers.map((writer) => [writer, Object.fromEntries(classes.map((name) => [name, 0]))])
) as Record<Writer, Record<Class, number>>;
// Blocks a writer refuses at both checkouts alike: no difference, but nothing compared either.
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
const failures: string[] = [];
for (const writer of writers) {
  const { base, head } = renderings[writer];
  const entriesWithDifferingBlocks = new Set<string>();
  const differingWholes: number[] = [];
  units.forEach((unit, index) => {
    if (show(base[index]) === show(head[index])) {
      if ("error" in base[index] && unit.block !== "whole") refusedByBoth[writer]++;
      return;
    }
    if (unit.block === "whole") {
      differingWholes.push(index);
      return;
    }
    entriesWithDifferingBlocks.add(unit.entry);
    const { neutral } = unit;
    const kind: Class =
      neutral !== undefined
        ? alikeButBareMarkers(
            withoutNeutralJoins(base[neutral]),
            withoutNeutralJoins(head[neutral])
          )
          ? "r5"
          : "other"
        : alikeButBareMarkers(base[index], head[index])
          ? "bare-marker"
          : "other";
    counts[writer][kind]++;
    // A block of R5's shape whose neutralized copy changed shows that copy's writing too.
    const neutralChange =
      neutral !== undefined && kind === "other"
        ? ` neutralized base ${show(base[neutral])} head ${show(head[neutral])}`
        : "";
    console.log(
      `${unit.entry} block ${unit.block} ${writer} ${kind} base ${show(base[index])} head ${show(head[index])}${neutralChange}`
    );
    if (kind === "other") failures.push(`${unit.entry} block ${unit.block} (${writer})`);
  });
  for (const index of differingWholes) {
    const { entry } = units[index];
    if (entriesWithDifferingBlocks.has(entry)) continue;
    counts[writer].other++;
    console.log(
      `${entry} block whole ${writer} other base ${show(base[index])} head ${show(head[index])}`
    );
    failures.push(`${entry} block whole (${writer})`);
  }
}

const blocks = units.length - fixtures.length;
const neutralCopies = documents.length - units.length;
console.log(
  `\nsummary: ${blocks} blocks of ${fixtures.length} entries, ${neutralCopies} of them of R5's shape`
);
console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
for (const writer of writers) {
  const line = classes.map((name) => `${name} ${counts[writer][name]}`).join(", ");
  console.log(`  ${writer}: ${line}; refused at both: ${refusedByBoth[writer]}`);
}
if (failures.length > 0) {
  console.log(`\nFAIL: ${failures.length} changed outside R5's shape and the bare-marker edit:`);
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log("\nOK: every change is in a block of R5's shape or is the bare-marker edit");
process.exit(0);
