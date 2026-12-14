// shared-inputs.ts - the shared input set of cmd/dispatch's two-build witness,
// testdata/twobuild-shared-inputs.json: one input for each distinct writing by which the head's
// Markdown writers depart from main's.
//
//   bun run gen/shared-inputs.ts --main <checkout> --head <checkout> [--seeds <inputs.jsonl>] \
//     [--fixtures <file>] [--out <file>]
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH. --main is the `main` commit the head
// last merged forward, checked out on its own, never a merge made for the run: the file records
// each checkout's HEAD commit as it stands.
//
// The sources, in this order: the inputs --out already holds, whose seeds are the set's own record
// of c-writer-record's inputs; each line of --seeds, a c-writer-record input ({"name", "pm"}), which
// the first run takes; and each top-level block of each fixture of --fixtures (by default the
// head's testdata/fixtures.json), in a document of its own as compare-writers.ts writes it. A seed
// is the source's tree as it stands, block ids and all: the writers refuse a typed block without
// one. Each seed is written by each of writers.ts's writers at main and at the head; a writer
// alters a seed where its two writings (or refusals) differ. A seed is kept where the head writes
// one of its altered writings in bytes that no seed kept before it, and no seed of the witness's
// default file (cmd/dispatch/testdata/twobuild-writer-transition.json at the head), is written in
// by any writer. The bytes hold every container's markers, so the set is de-duplicated by writing
// and by container.
//
// Each kept input holds:
//   name           its name in --out where it has one, else its source's name in lower-case words
//                  joined by `-`, a fixture block's as fixture-<fixture>-block-<index>, made unique
//                  across both files;
//   seed           the room's tree;
//   expected       the seed as Markdown holds it (asMarkdownHoldsIt), with each list's and item's
//                  spread as Go's Parse reads it from the head's Go writing: "Limits" leaves spread
//                  to the blank lines a writer writes;
//   allowed        the same tree with each other set of spreads that Parse reads from a writing of
//                  the seed, by each writer at main or at the head; nothing else may differ;
//   room_expected  the seed, where it differs from expected: the room keeps what an operation that
//                  writes nothing leaves it;
//   unasserted     each cell whose reading c-writer-trees leaves unasserted: its writer, its reader,
//                  the path of the subtree it leaves out (child indices from the seed's document,
//                  "" for the whole document) and the c-writer-trees sentence that leaves it out.
// An input --out already holds keeps its place and every other member it holds; a new input is
// added after them, and an input whose writing no longer changes, or is now another input's, is
// taken out. The file is rewritten only where the set changes, under `recorded`: the head commit
// and main's commit it was computed at.
//
// Every writing of a kept seed is then read by the head's Parse and ParseForWrite
// (read_back_blocks_test.go). The script prints each input whose writers' Markdown reads back with
// different spreads, and fails (exit 1) after writing the file where the head's writing does not
// read back as expected or as an allowed tree, outside a marked cell.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";
import { Window } from "happy-dom";
import { parseScriptArgs } from "./args.ts";
import {
  browserWriters,
  pmdocPath,
  type Rendering,
  renderWithGo,
  runGoCompanion,
  type Writer,
  writers,
} from "./writers.ts";

const usage =
  "usage: bun run gen/shared-inputs.ts --main <checkout> --head <checkout> [--seeds <inputs.jsonl>] [--fixtures <file>] [--out <file>]";
const { values } = parseScriptArgs(usage, {
  options: {
    main: { type: "string" },
    head: { type: "string" },
    seeds: { type: "string" },
    fixtures: { type: "string" },
    out: { type: "string" },
  },
  allowPositionals: false,
});
if (values.main === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkouts = { main: resolve(values.main), head: resolve(values.head) };
const sides = ["main", "head"] as const;
type Side = (typeof sides)[number];
const outPath = resolve(
  values.out ?? join(import.meta.dir, "..", "testdata", "twobuild-shared-inputs.json")
);

type Tree = DocumentJSON;
type Reader = "parse" | "parseForWrite" | "engine";
type Mark = { writer: Writer; reader: Reader; path: string; sentence: string };
type SharedInput = { name: string; seed: Tree; unasserted?: Mark[]; [member: string]: unknown };
type SharedFile = { recorded: { head: string; main: string }; inputs: SharedInput[] };
type ByWriter = Partial<Record<Writer, Tree>>;
type Source = { name: string; seed: Tree; marks: Mark[]; byWriter?: ByWriter; held?: SharedInput };

const readers: Reader[] = ["parse", "parseForWrite", "engine"];
// The sentences of c-writer-trees that leave a cell unasserted: for a record input's member, and
// for each decision changed-blocks.json's `exempt` names.
const liveUnreadInGo =
  "The live writer's unencoded `x` after `***😀***` belongs to the inline-writer repair (dispatch://LINUX-3461), which fixes a delimiter at a punctuation boundary between a mark that holds words and the text outside it, so its writing of this input is not asserted in Go's reader.";
// No sentence of c-writer-trees names writers_keep_tree_test.go's ancestor-spread controls, which
// assert only their bytes, so their mark quotes that test's own words.
const bytesOnlyRow =
  "bytesOnly makes the row assert only the exact Markdown each writer writes (goWrites and proofWrites), and no reading of it.";
const firstWritingBytesOnly =
  "The span-mark first writing keeps `main`'s bytes and readings, and is held to no R1 tree and to no `ParseForWrite` result.";
const exemptSentences: Record<string, string> = {
  "dispatch://LINUX-2406/comment/9a937774-a9e7-4ffb-b691-c209adde6d27":
    "The live editor's reading of the list item at child path 2.3.0 of `generated-indented-code-g21-g6243-round6`, counted from 0 (the callout's fourth block, a bullet list, and its first item, whose paragraph starts `1. 1. code `), is such a path (dispatch://LINUX-2406/comment/9a937774-a9e7-4ffb-b691-c209adde6d27).",
};

function commitOf(checkout: string): string {
  const run = Bun.spawnSync(["git", "-C", checkout, "rev-parse", "HEAD"]);
  if (run.exitCode !== 0) throw new Error(`git rev-parse HEAD in ${checkout}: ${run.stderr}`);
  return run.stdout.toString().trim();
}

const sortedAttrs = (attrs: Record<string, unknown> | undefined) =>
  Object.fromEntries(
    Object.entries(attrs ?? {})
      .filter(([name, value]) => name !== "blockId" && value !== null && value !== undefined)
      .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
  );

/** `node` as the witness compares it: block ids and null attributes left out, which the room
 *  encoding does not hold, and attributes in one order. */
function canonical(node: Tree): Tree {
  const attrs = sortedAttrs(node.attrs);
  const marks = (node.marks ?? []).map((mark): DocumentMarkJSON => {
    const markAttrs = sortedAttrs(mark.attrs);
    return { type: mark.type, ...(Object.keys(markAttrs).length > 0 ? { attrs: markAttrs } : {}) };
  });
  return {
    type: node.type,
    ...(Object.keys(attrs).length > 0 ? { attrs } : {}),
    ...(node.content?.length ? { content: node.content.map(canonical) } : {}),
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(marks.length > 0 ? { marks } : {}),
  };
}

const same = (left: Tree, right: Tree) =>
  JSON.stringify(canonical(left)) === JSON.stringify(canonical(right));

const spreadHolders = new Set(["bullet_list", "ordered_list", "list_item"]);

function withoutSpread(node: Tree): Tree {
  const { spread: _, ...attrs } = node.attrs ?? {};
  return {
    ...node,
    ...(spreadHolders.has(node.type) ? { attrs } : {}),
    ...(node.content === undefined ? {} : { content: node.content.map(withoutSpread) }),
  };
}

const sameButSpread = (left: Tree, right: Tree) => same(withoutSpread(left), withoutSpread(right));

/** `tree` with each list's and item's spread as `reading` holds it at the same place; the two
 *  differ in nothing else. */
function withSpreadOf(tree: Tree, reading: Tree): Tree {
  return {
    ...tree,
    ...(spreadHolders.has(tree.type)
      ? { attrs: { ...tree.attrs, spread: reading.attrs?.spread ?? false } }
      : {}),
    ...(tree.content === undefined
      ? {}
      : {
          content: tree.content.map((child, index) =>
            withSpreadOf(child, (reading.content ?? [])[index])
          ),
        }),
  };
}

/** Each list's and item's spread in `tree`, by its path. */
function spreads(tree: Tree, path = ""): string[] {
  const own = spreadHolders.has(tree.type) ? [`${path}=${tree.attrs?.spread ?? false}`] : [];
  return [
    ...own,
    ...(tree.content ?? []).flatMap((child, index) =>
      spreads(child, path === "" ? `${index}` : `${path}.${index}`)
    ),
  ];
}

const emptyParagraph = (node: Tree) => node.type === "paragraph" && !node.content?.length;

/** `texts` with each run of adjacent texts whose marks are the same joined into one text. */
function joinTexts(texts: Tree[]): Tree[] {
  const joined: Tree[] = [];
  for (const node of texts) {
    const last = joined.at(-1);
    if (
      node.type === "text" &&
      last?.type === "text" &&
      JSON.stringify(canonical({ type: "text", marks: last.marks }).marks) ===
        JSON.stringify(canonical({ type: "text", marks: node.marks }).marks)
    )
      joined[joined.length - 1] = { ...last, text: `${last.text ?? ""}${node.text ?? ""}` };
    else joined.push(node);
  }
  return joined;
}

/** The label of each footnote definition `tree` holds. */
function definedLabels(tree: Tree): Set<string> {
  const labels = new Set<string>();
  const walk = (node: Tree) => {
    if (node.type === "footnote_definition") labels.add(String(node.attrs?.label));
    for (const child of node.content ?? []) walk(child);
  };
  walk(tree);
  return labels;
}

/** `tree` as c-writer-record compares a reading: each node's type, each text with its mark types,
 *  an item's checked state, an ordered list's start, a code block's language and a heading's
 *  level; adjacent texts are already joined. */
function outline(tree: Tree): unknown {
  const held = ["checked", "order", "language", "level"].filter(
    (name) => tree.attrs?.[name] != null
  );
  return [
    tree.type,
    tree.text,
    (tree.marks ?? []).map((mark) => mark.type).sort(),
    held.map((name) => [name, tree.attrs?.[name]]),
    (tree.content ?? []).map(outline),
  ];
}

/**
 * `node` as Markdown holds it: the tree Go's Parse reads back from every writer's Markdown of it, as
 * c-writer-record judges its inputs and writers_keep_tree_test.go's asMarkdownHoldsIt builds it.
 * Markdown holds no item's label or list type (its list's kind holds that), no heading id, no
 * alignment of `none` and no empty code language, so they read back as the reader's own. Every
 * strong and emphasis mark reads back with the marker `*`, and texts whose marks are then the same
 * read as one. A paragraph's and a heading's final hard breaks are written as nothing (R4), and a
 * paragraph's final whitespace too, but for a text of spaces or tabs alone, kept as character
 * references (R6), and a code span's. An
 * empty paragraph reads back only as the leading run of an item of the class (two or more empty
 * paragraphs, or one before a paragraph, R1), as the first child of another item, or as the only
 * child of its container. A task whose first paragraph is empty reads back as a plain item, but for
 * one of the class, which keeps its box. A footnote reference whose definition the document does
 * not hold, as in a fixture block written alone, reads back as its text. Spread is left as the
 * tree holds it.
 */
function asMarkdownHoldsIt(node: Tree, defined = definedLabels(node)): Tree {
  if (node.type === "footnote_reference" && !defined.has(String(node.attrs?.label)))
    return asMarkdownHoldsIt(
      { type: "text", text: `[^${node.attrs?.label}]`, marks: node.marks },
      defined
    );
  if (node.type === "text")
    return {
      ...node,
      ...(node.marks === undefined
        ? {}
        : {
            marks: node.marks.map((mark) =>
              mark.type === "strong" || mark.type === "emphasis"
                ? { ...mark, attrs: { ...mark.attrs, marker: "*" } }
                : mark
            ),
          }),
    };
  const attrs: Record<string, unknown> = { ...node.attrs };
  if (node.type === "list_item") Object.assign(attrs, { label: "•", listType: "bullet" });
  if (node.type === "heading") attrs.id = "";
  if (attrs.alignment === "none") delete attrs.alignment;
  if (node.type === "code_block" && attrs.language === "") delete attrs.language;
  let content = (node.content ?? []).map((child) => asMarkdownHoldsIt(child, defined));
  if (node.type === "paragraph" || node.type === "heading") {
    while (content.at(-1)?.type === "hardbreak") content = content.slice(0, -1);
  }
  const last = content.at(-1);
  if (
    node.type === "paragraph" &&
    last?.type === "text" &&
    !last.marks?.some((mark) => mark.type === "inlineCode") &&
    !/^[ \t]+$/u.test(last.text ?? "")
  ) {
    const text = (last.text ?? "").replace(/\s+$/u, "");
    content = [...content.slice(0, -1), ...(text === "" ? [] : [{ ...last, text }])];
  }
  if (node.type === "paragraph" || node.type === "heading") content = joinTexts(content);
  let run = 0;
  if (node.type === "list_item") while (run < content.length && emptyParagraph(content[run])) run++;
  const ofTheClass = run >= 2 || (run === 1 && content[1]?.type === "paragraph");
  const leading = ofTheClass ? run : node.type === "list_item" ? 1 : 0;
  const only = content.length === 1;
  content = content.filter((child, index) => !emptyParagraph(child) || index < leading || only);
  if (run > 0 && !ofTheClass) delete attrs.checked;
  return { ...node, attrs, content };
}

/** `tree` with the subtree at `path` replaced by a node that takes part in no comparison. */
function withoutSubtree(tree: Tree, path: number[]): Tree {
  if (path.length === 0) return { type: "unasserted" };
  const [index, ...rest] = path;
  return {
    ...tree,
    content: (tree.content ?? []).map((child, at) =>
      at === index ? withoutSubtree(child, rest) : child
    ),
  };
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

const slug = (text: string) =>
  text
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");

const headCommit = commitOf(checkouts.head);
const mainCommit = commitOf(checkouts.main);
const held: SharedFile | undefined = existsSync(outPath)
  ? JSON.parse(readFileSync(outPath, "utf8"))
  : undefined;
const defaultInputs: { name: string; seed?: Tree }[] = JSON.parse(
  readFileSync(
    join(
      checkouts.head,
      "packages",
      "envoy",
      "cmd",
      "dispatch",
      "testdata",
      "twobuild-writer-transition.json"
    ),
    "utf8"
  )
).inputs;

const sources: Source[] = (held?.inputs ?? []).map((input) => ({
  name: input.name,
  seed: input.seed,
  marks: input.unasserted ?? [],
  byWriter: input.expected_by_writer as ByWriter | undefined,
  held: input,
}));
const counts = { held: sources.length, seeds: 0, fixtureBlocks: 0, altered: 0 };
if (values.seeds !== undefined) {
  for (const line of readFileSync(resolve(values.seeds), "utf8").split("\n")) {
    if (line.trim() === "") continue;
    const row: {
      name: string;
      pm: Tree;
      liveGoReadException?: string;
      judge?: string;
      readsAs?: Tree;
      goReadsAs?: Tree;
      goReaderReadsAs?: Tree;
    } = JSON.parse(line);
    const marks: Mark[] = [];
    if (row.liveGoReadException !== undefined)
      for (const reader of ["parse", "parseForWrite"] as const)
        marks.push({ writer: "live", reader, path: "", sentence: liveUnreadInGo });
    // The record names the ancestor-spread controls by name alone.
    const sentence =
      row.judge === "bytes"
        ? firstWritingBytesOnly
        : row.name.startsWith("ancestor-spread/ancestor spread control: ")
          ? bytesOnlyRow
          : undefined;
    if (sentence !== undefined)
      for (const writer of writers)
        for (const reader of readers) marks.push({ writer, reader, path: "", sentence });
    // The record's own trees for a writer: Go's reading of a browser writer's Markdown, else the
    // browser writers' reading, and Go's of its own.
    const browser = row.goReaderReadsAs ?? row.readsAs;
    const byWriter: ByWriter = {
      ...(row.goReadsAs === undefined ? {} : { go: row.goReadsAs }),
      ...(browser === undefined ? {} : { live: browser, headless: browser }),
    };
    sources.push({ name: slug(row.name), seed: row.pm, marks, byWriter });
    counts.seeds++;
  }
}
const changedBlocks: {
  fixture: string;
  block: number;
  exempt?: { writer: Writer; path: string; decision: string }[];
}[] = JSON.parse(
  readFileSync(pmdocPath(checkouts.head, "testdata", "changed-blocks.json"), "utf8")
);
const fixtures: { name: string; pm_json: Tree }[] = JSON.parse(
  readFileSync(
    resolve(values.fixtures ?? pmdocPath(checkouts.head, "testdata", "fixtures.json")),
    "utf8"
  )
);
// A seed's marks are those of every source that holds its tree, and a fixture's whole document,
// which a record input can hold, takes those of each of its blocks: so an input the file holds
// takes a cell changed-blocks.json leaves out since.
const marksOf = new Map<string, Mark[]>();
const addMarks = (tree: Tree, marks: Mark[]) => {
  const key = JSON.stringify(canonical(tree));
  marksOf.set(key, [...(marksOf.get(key) ?? []), ...marks]);
};
for (const { name, pm_json } of fixtures) {
  for (const [index, block] of (pm_json.content ?? []).entries()) {
    const exempt =
      changedBlocks.find((entry) => entry.fixture === name && entry.block === index)?.exempt ?? [];
    const marks = exempt.flatMap(({ writer, path, decision }) => {
      const sentence = exemptSentences[decision];
      if (sentence === undefined)
        throw new Error(`no c-writer-trees sentence for ${decision} (${name} block ${index})`);
      return readers.map((reader) => ({ writer, reader, path, sentence }));
    });
    addMarks(pm_json, marks);
    const seed = { type: "doc", content: [block] };
    // changed-blocks.json counts a path from the fixture's document, the block's seed from its own.
    const local = marks.map((mark) => ({
      ...mark,
      path: ["0", ...mark.path.split(".").slice(1)].join("."),
    }));
    sources.push({ name: `fixture-${slug(name)}-block-${index}`, seed, marks: local });
    counts.fixtureBlocks++;
  }
}
for (const source of sources) addMarks(source.seed, source.marks);
// Likewise a seed's own trees for a writer, which an input the file held before had none of.
const byWriterOf = new Map<string, ByWriter>();
for (const { seed, byWriter } of sources) {
  const key = JSON.stringify(canonical(seed));
  byWriterOf.set(key, { ...byWriterOf.get(key), ...byWriter });
}

// Every seed is written once, at the index where it was first listed.
const documents: Tree[] = [];
const listedDocuments = new Map<string, number>();
const listed = (doc: Tree) => {
  const key = JSON.stringify(doc);
  const index = listedDocuments.get(key) ?? documents.push(doc) - 1;
  listedDocuments.set(key, index);
  return index;
};
const sourceDocs = sources.map((source) => listed(source.seed));
const defaultDocs = defaultInputs.flatMap((input) =>
  input.seed === undefined ? [] : [listed(input.seed)]
);

// One happy-dom window serves every editor of both checkouts, installed as compare-writers.ts
// installs it.
const window = new Window();
Object.assign(globalThis, {
  document: window.document,
  window,
  KeyboardEvent: window.KeyboardEvent,
});
const written = {} as Record<Side, Record<Writer, Rendering[]>>;
for (const side of sides) {
  const browsers = await browserWriters(checkouts[side], window);
  written[side] = {} as Record<Writer, Rendering[]>;
  for (const writer of writers) {
    const started = performance.now();
    written[side][writer] =
      writer === "go"
        ? await renderWithGo(checkouts[side], documents)
        : await browsers[writer](documents);
    console.error(
      `${writer} ${side}: ${documents.length} documents in ${((performance.now() - started) / 1000).toFixed(1)} s`
    );
  }
}
await window.happyDOM.close();

const seen = new Set<string>();
for (const doc of defaultDocs)
  for (const writer of writers) seen.add(show(written.head[writer][doc]));
const kept: { source: Source; doc: number }[] = [];
for (const [index, source] of sources.entries()) {
  const doc = sourceDocs[index];
  const changers = writers.filter(
    (writer) => show(written.main[writer][doc]) !== show(written.head[writer][doc])
  );
  if (changers.length === 0) continue;
  counts.altered++;
  if (changers.every((writer) => seen.has(show(written.head[writer][doc])))) continue;
  for (const writer of writers) seen.add(show(written.head[writer][doc]));
  kept.push({ source, doc });
}

// Each writing of each kept seed, read by the head's Parse and ParseForWrite.
type Reading = { tree?: Tree; error?: string };
const readsAt = new Map<string, number>();
const markdowns: string[] = [];
for (const { doc } of kept)
  for (const side of sides)
    for (const writer of writers) {
      const rendering = written[side][writer][doc];
      if ("markdown" in rendering && !readsAt.has(rendering.markdown))
        readsAt.set(rendering.markdown, markdowns.push(rendering.markdown) - 1);
    }
const goReadings = await runGoCompanion<Record<"parse" | "parseForWrite", Reading>>(
  checkouts.head,
  "read_back_blocks_test.go",
  "TestReadBackBlocks",
  "PMDOC_READ_BACK_BLOCKS",
  markdowns
);
function readingOf(side: Side, writer: Writer, doc: number, reader: "parse" | "parseForWrite") {
  const rendering = written[side][writer][doc];
  return "markdown" in rendering
    ? goReadings[readsAt.get(rendering.markdown) as number][reader]
    : { error: `${writer} refuses the seed at ${side}: ${rendering.error}` };
}

// An input the file holds keeps its name unless the default file has taken it since.
const defaultNames = new Set(defaultInputs.map((input) => input.name));
const keepsName = (source: Source) => source.held !== undefined && !defaultNames.has(source.name);
const taken = new Set([
  ...defaultNames,
  ...kept.flatMap(({ source }) => (keepsName(source) ? [source.name] : [])),
]);
const failures: string[] = [];
const spreadRows: string[] = [];
const inputs: SharedInput[] = [];
for (const { source, doc } of kept) {
  let name = source.name;
  if (!keepsName(source)) {
    for (let suffix = 2; taken.has(name); suffix++) name = `${source.name}-${suffix}`;
    taken.add(name);
  }
  const authored = canonical(asMarkdownHoldsIt(source.seed));
  const variants: Tree[] = [];
  const spreadsRead: Partial<Record<`${Side} ${Writer}`, string>> = {};
  for (const side of ["head", "main"] as const)
    for (const writer of writers) {
      const reading = readingOf(side, writer, doc, "parse").tree;
      if (reading === undefined || !sameButSpread(reading, authored)) continue;
      const variant = canonical(withSpreadOf(authored, reading));
      spreadsRead[`${side} ${writer}`] = spreads(variant).join(" ");
      if (!variants.some((each) => same(each, variant))) variants.push(variant);
    }
  const [expected = authored, ...allowed] = variants;
  // A writer the record holds to a tree of its own (c-writer-trees' mark-edge normalization and
  // span-mark readings) is held to that tree. The record compares only an outline (types, texts,
  // mark types and the attributes Markdown holds), so where the writer's Markdown reads back as that
  // outline, the reading's attributes and spreads complete it.
  const ownTrees: ByWriter = {};
  for (const writer of writers) {
    const raw = byWriterOf.get(JSON.stringify(canonical(source.seed)))?.[writer];
    if (raw === undefined) continue;
    const own = canonical(asMarkdownHoldsIt(raw));
    const reading = readingOf("head", writer, doc, "parse").tree;
    ownTrees[writer] =
      reading !== undefined &&
      JSON.stringify(outline(canonical(reading))) === JSON.stringify(outline(own))
        ? canonical(reading)
        : own;
  }
  if (new Set(writers.flatMap((writer) => spreadsRead[`head ${writer}`] ?? [])).size > 1)
    spreadRows.push(
      `${name}\n${Object.entries(spreadsRead)
        .map(([writing, read]) => `    ${writing}: ${read}`)
        .join("\n")}`
    );
  const marks = [
    ...new Map(
      (marksOf.get(JSON.stringify(canonical(source.seed))) ?? []).map((mark) => [
        JSON.stringify(mark),
        mark,
      ])
    ).values(),
  ];
  for (const writer of writers)
    for (const reader of ["parse", "parseForWrite"] as const) {
      const cuts = marks.filter((mark) => mark.writer === writer && mark.reader === reader);
      if (cuts.some((mark) => mark.path === "")) continue;
      const cut = (tree: Tree) =>
        cuts.reduce((each, mark) => withoutSubtree(each, mark.path.split(".").map(Number)), tree);
      const reading = readingOf("head", writer, doc, reader);
      const { tree } = reading;
      const ownTree = ownTrees[writer];
      const wants = ownTree === undefined ? [expected, ...allowed] : [ownTree];
      if (tree !== undefined && wants.some((want) => same(cut(want), cut(tree)))) continue;
      failures.push(
        `${name} ${writer} ${reader}: ${show(written.head[writer][doc])} reads back as ${tree === undefined ? `a refusal: ${reading.error}` : JSON.stringify(canonical(tree))}, want ${JSON.stringify(expected)}`
      );
    }
  const computed = [
    "name",
    "seed",
    "expected",
    "allowed",
    "expected_by_writer",
    "room_expected",
    "unasserted",
  ];
  inputs.push({
    name,
    seed: source.seed,
    expected,
    ...(allowed.length > 0 ? { allowed } : {}),
    ...(Object.keys(ownTrees).length > 0 ? { expected_by_writer: ownTrees } : {}),
    ...(same(source.seed, expected) ? {} : { room_expected: canonical(source.seed) }),
    ...(marks.length > 0 ? { unasserted: marks } : {}),
    ...Object.fromEntries(
      Object.entries(source.held ?? {}).filter(([member]) => !computed.includes(member))
    ),
  });
}
for (const input of inputs)
  for (const tree of (input.allowed as Tree[] | undefined) ?? [])
    if (!sameButSpread(tree, input.expected as Tree))
      throw new Error(`${input.name}: an allowed tree differs from expected beyond spread`);

// One member of an input per line, as cmd/dispatch's default input file is written.
const encoded = (list: SharedInput[]) =>
  list
    .map(
      (input) =>
        `    {\n${Object.entries(input)
          .map(([member, value]) => `      ${JSON.stringify(member)}: ${JSON.stringify(value)}`)
          .join(",\n")}\n    }`
    )
    .join(",\n");
const unchanged = held !== undefined && encoded(held.inputs) === encoded(inputs);
const text = `{\n  "recorded": ${JSON.stringify({ head: headCommit, main: mainCommit })},\n  "inputs": [\n${encoded(inputs)}\n  ]\n}\n`;
if (!unchanged) writeFileSync(outPath, text);

console.log(
  `sources: ${counts.held} inputs of ${outPath}, ${counts.seeds} seeds, ${counts.fixtureBlocks} fixture blocks; ${counts.altered} altered by the head, ${inputs.length} kept`
);
console.log(`  head ${checkouts.head} at ${headCommit}\n  main ${checkouts.main} at ${mainCommit}`);
console.log(
  unchanged
    ? `${outPath}: the set is unchanged, as recorded at head ${held?.recorded.head}, main ${held?.recorded.main}`
    : `${outPath}: ${inputs.length} inputs, ${Buffer.byteLength(text)} bytes, recorded at head ${headCommit}, main ${mainCommit}`
);
for (const input of inputs)
  for (const mark of input.unasserted ?? [])
    console.log(
      `unasserted: ${input.name} ${mark.writer} ${mark.reader} at "${mark.path}": ${mark.sentence}`
    );
console.log(
  `\n${spreadRows.length} inputs whose head writers' Markdown Parse reads with different spreads (each list's and item's spread by path, from each writing that reads as expected but for spread):`
);
for (const row of spreadRows) console.log(`  ${row}`);
if (failures.length > 0) {
  console.log(
    `\nFAIL: ${failures.length} readings of the head's writings are neither expected nor allowed:`
  );
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log("\nOK: every reading of the head's writings is expected or allowed");
