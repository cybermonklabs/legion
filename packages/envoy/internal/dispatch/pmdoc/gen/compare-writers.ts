// compare-writers.ts - every pmdoc fixture written by each of this repository's Markdown writers
// at two checkouts, and each block whose writing changed between them, classified; with --exact,
// each writing that changed at all.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]
//     [--exact]
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH.
//
// What it compares. The fixtures are the head's testdata/fixtures.json, or the file --fixtures
// names, in the same shape (only each entry's name and pm_json are read), and after them the
// entries of `unparsedFixtures` below, trees that no Markdown reads back as. Each top-level block
// of each entry's pm_json is put in a document of its own, and each of those documents, and each
// entry's whole document, is written by three writers, once with the base checkout's code and once
// with the head's:
//   go        pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, which runs with
//             `go test` in the checkout's pmdoc;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
//
// How it classifies, without --exact. The head may change how one shape is written, in one of two
// ways, and make no other edit. The shape is a list item's paragraph that holds words, followed by
// a sublist whose first item is not a task and holds an empty paragraph and then a block other
// than a paragraph or a list: a code block, a footnote definition, a quote, a heading, a rule, a
// table or a typed block. In a tight sublist the head writes that first item's marker alone on its
// line, after a blank line (`nonInterruptingSublistJoin`, src/empty-list-paragraph.ts); in a
// spread one it writes the block's first line on the marker's line
// (`withSpreadSubItemsOnMarkerLine`). A block whose writing differs between base and head is, for
// each writer:
//   sublist-opening-with-a-block  when the block holds that shape anywhere inside it, the head's
//                                 writing is the base's with those two edits and nothing else
//                                 (editsOnlyTheShape): a blank line added between a line of an
//                                 item's words and the bare marker of a sub-item whose block
//                                 follows on deeper lines (isAddedBlank), or such a bare marker,
//                                 the blank line after it and the block's first line written as
//                                 one line, its bullet maybe another (movesBlockOntoMarker); and
//                                 a copy of the block with each such sub-item's empty paragraph
//                                 given the word `neutral` (neutralized) is written alike at base
//                                 and head, so that nothing else in the block changed;
//   other                         for anything else, which is what the comparison is there to
//                                 catch.
// A block written alone does not show a writer's choice that rests on the block before it (the
// marker of a list after a list, the lines between two blocks), so each entry's whole document is
// compared too, by the same rules, through a neutralized copy of the whole document when it holds
// the shape: a whole writing that fails them is listed as block "whole", class other.
//
// It prints one line per differing block, then a count per writer and class. When any block is
// other, it then lists each such block and exits 1. Otherwise its last lines list each entry and
// block whose writing changed in the shape's class, and it exits 0.
//
// With --exact it permits no class, for a change that must leave every writer's bytes as they
// were. Each writing, of a block alone or of a whole document, fails when its UTF-8 bytes differ
// between base and head, when one checkout writes it and the other throws, or when both throw
// with different errors. It prints one line per failure, naming the entry, the block, the writer
// and the first differing byte: its offset, and its value at each checkout (`end` past the last
// byte of a writing). Then it prints a count per writer, and exits 1 on any failure and 0 only
// when no writing differs. It writes no neutralized copy: only the classes read one.
import {
  copyFileSync,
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

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>] [--exact]";
const { values } = parseScriptArgs(usage, {
  options: {
    base: { type: "string" },
    head: { type: "string" },
    fixtures: { type: "string" },
    exact: { type: "boolean" },
  },
  allowPositionals: false,
});
if (values.base === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkouts = { base: resolve(values.base), head: resolve(values.head) };
const exact = values.exact ?? false;

type Rendering = { markdown: string } | { error: string };
type Writer = "go" | "headless" | "live";
type Class = "sublist-opening-with-a-block" | "other";
const writers: Writer[] = ["go", "headless", "live"];
const classes: Class[] = ["sublist-opening-with-a-block", "other"];
/** The shape whose writing the head may change, and how, as the run's closing lines name them. */
const shape =
  "an item's words followed by a sublist whose first item, not a task, holds an empty paragraph and then a block other than a paragraph or a list";
const shapeEdits =
  "a blank line between those words and that sub-item's bare marker, or, where the sub-item is spread, its block's first line moved onto its marker's line";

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

// The Go writer: TestRenderBlocks in pmdoc's render_blocks_test.go, this script's companion, run
// the way differential.sh runs differential_test.go. A checkout older than the script does not
// have it: that checkout runs this script's copy, put in its pmdoc so that it compiles against
// that checkout's own pmdoc, and removed again however the run ends.
const renderTest = "render_blocks_test.go";
const ownRenderTest = join(import.meta.dir, "..", renderTest);

async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const pmdoc = pmdocPath(checkout);
  const test = join(pmdoc, renderTest);
  const scratch = mkdtempSync(join(tmpdir(), "compare-writers-"));
  let copied = false;
  const cleanUp = () => {
    if (copied) {
      copied = false;
      rmSync(test, { force: true });
      console.error(`removed ${test}`);
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  // A signal ends the process without running `finally`, so an interrupted run cleans up here.
  const interrupted = () => {
    cleanUp();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    if (!existsSync(test)) {
      copyFileSync(ownRenderTest, test);
      copied = true;
      console.error(`copied ${ownRenderTest} to ${test} for this run`);
    }
    const input = join(scratch, "documents.json");
    const output = join(scratch, "renderings.json");
    writeFileSync(input, JSON.stringify(documents));
    // -count=1: a cached pass would run no test and write no renderings.
    const run = Bun.spawn(["go", "test", "-count=1", "-run", "^TestRenderBlocks$", "."], {
      cwd: pmdoc,
      env: {
        ...process.env,
        GOFLAGS: "-p=2",
        GOMAXPROCS: "2",
        PMDOC_RENDER_BLOCKS_IN: input,
        PMDOC_RENDER_BLOCKS_OUT: output,
      },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go test -run '^TestRenderBlocks$' in ${pmdoc} exited ${status}:\n${log}`);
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

/**
 * The two Proof editor writers of one checkout, and its headless engine's reader, which builds
 * `unparsedFixtures`. Its modules are imported by a path known only at run time, so the imports
 * cannot be static; the types are the head's.
 *
 * Both writers take a fixture's JSON as the headless engine's parse built it, through
 * `documentFromJSON`: `Schema.nodeFromJSON` refuses an attribute that parse writes (an image's
 * null title, src/document-json.ts).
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
    read: (markdown: string) => engine.parseMarkdown(markdown).toJSON() as DocumentJSON,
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

const isList = (node: DocumentJSON | undefined) =>
  node?.type === "bullet_list" || node?.type === "ordered_list";

/** Whether `item`, a sublist's first item, is written as a bare marker with its block on the lines
 *  after it: it is not a task, and it holds an empty paragraph and then a block other than a
 *  paragraph or a list. */
function opensWithABlock(item: DocumentJSON | undefined): boolean {
  const [first, second] = item?.content ?? [];
  return (
    item?.type === "list_item" &&
    typeof item.attrs?.checked !== "boolean" &&
    first?.type === "paragraph" &&
    !first.content?.length &&
    second !== undefined &&
    second.type !== "paragraph" &&
    !isList(second)
  );
}

/** The index of each child of list item `node` that is the shape's sublist: a list right after a
 *  paragraph holding words, whose first item opens with a block. */
function shapeSublists(node: DocumentJSON): number[] {
  if (node.type !== "list_item") return [];
  const content = node.content ?? [];
  return content.flatMap((child, index) => {
    const previous = content[index - 1];
    const afterWords = previous?.type === "paragraph" && Boolean(previous.content?.length);
    return afterWords && isList(child) && opensWithABlock(child.content?.[0]) ? [index] : [];
  });
}

function holdsShape(node: DocumentJSON): boolean {
  return shapeSublists(node).length > 0 || (node.content ?? []).some(holdsShape);
}

/**
 * `node` with the shape taken out: the first item of each of the shape's sublists has the word
 * `neutral` in its empty paragraph, so it opens with words and takes no blank line before it. The
 * head may change how the shape is written and nothing else, so the rest of the block, written in
 * this copy, must not change: a block whose copy changes is other, though it holds the shape.
 */
function neutralized(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  const content = node.content.map(neutralized);
  for (const index of shapeSublists(node)) {
    const [item, ...items] = content[index].content ?? [];
    const [empty, ...blocks] = item.content ?? [];
    const words = { ...empty, content: [{ type: "text", text: "neutral" }] };
    content[index] = {
      ...content[index],
      content: [{ ...item, content: [words, ...blocks] }, ...items],
    };
  }
  return { ...node, content };
}

// A line may open with the containers around a list: an indent, a blockquote's `>`, a footnote
// definition's label (`[^a]: * a`).
const containers = String.raw`(?:[>\s]|\[\^[^\]]+\]:)*`;
const marker = String.raw`(?:[*+-]|\d{1,9}[.)])`;
const bareMarkerLine = new RegExp(`^${containers}${marker}$`);
const listMarkerLine = new RegExp(`^${containers}${marker}(?: |$)`);
const leadingContainers = new RegExp(`^${containers}`);
const blankLine = /^[>\s]*$/;

/** How far in a line's own content starts: the width of the containers and indent before it. */
const depth = (line: string) => leadingContainers.exec(line)?.[0].length ?? 0;

/** Whether `line` stands deeper than the nearest list marker line above `lines[at]`, so it opens
 *  a sublist of that line's item; false where no list marker line stands above. */
function deeperThanItemAbove(lines: string[], at: number, line: string): boolean {
  let item = at - 1;
  while (item >= 0 && !listMarkerLine.test(lines[item])) item--;
  return item >= 0 && depth(line) > depth(lines[item]);
}

/**
 * Whether the blank line `lines[at]` is one the head's join rule adds before the shape's sub-item
 * (`nonInterruptingSublistJoin`, src/empty-list-paragraph.ts): it follows a line of an item's
 * words; the line after it is a bare marker, deeper than the nearest list marker line above it, so
 * it opens that item's sublist; and the line immediately after that marker is not blank and
 * stands deeper than the marker, so the sub-item holds a block after its empty paragraph.
 */
function isAddedBlank(lines: string[], at: number): boolean {
  const before = lines[at - 1];
  const after = lines[at + 1];
  if (
    !blankLine.test(lines[at]) ||
    before === undefined ||
    blankLine.test(before) ||
    bareMarkerLine.test(before) ||
    after === undefined ||
    !bareMarkerLine.test(after)
  )
    return false;
  if (!deeperThanItemAbove(lines, at, after)) return false;
  const block = lines[at + 2];
  return block !== undefined && !blankLine.test(block) && depth(block) > depth(after);
}

/**
 * Whether base's lines `lines[at]` to `lines[at + 2]` are a spread sub-item that the head writes as
 * the one line `head` (`withSpreadSubItemsOnMarkerLine`, src/empty-list-paragraph.ts): a bare
 * marker under a line of an item's words (a blank line between them where the item is spread),
 * deeper than the nearest list marker line above it; the blank line remark writes after its empty
 * paragraph; and its block's first line, deeper than the marker. `head` is the marker, a space and
 * that line's own content, where a bullet may be another bullet: remark writes a list whose item
 * opens with a rule with its other bullet.
 */
function movesBlockOntoMarker(lines: string[], at: number, head: string): boolean {
  let above = at - 1;
  while (above >= 0 && blankLine.test(lines[above])) above--;
  const before = lines[above];
  const [bare, blank, block] = lines.slice(at, at + 3);
  if (
    before === undefined ||
    bareMarkerLine.test(before) ||
    bare === undefined ||
    !bareMarkerLine.test(bare) ||
    blank === undefined ||
    !blankLine.test(blank) ||
    block === undefined ||
    depth(block) <= depth(bare) ||
    !blankLine.test(block.slice(0, bare.length + 1))
  )
    return false;
  if (!deeperThanItemAbove(lines, at, bare)) return false;
  const want = `${bare} ${block.slice(bare.length + 1)}`;
  const bullet = bare.length - 1;
  return (
    head.length === want.length &&
    head.slice(0, bullet) === want.slice(0, bullet) &&
    head.slice(bullet + 1) === want.slice(bullet + 1) &&
    (head[bullet] === want[bullet] || (/[*+-]/.test(head[bullet]) && /[*+-]/.test(want[bullet])))
  );
}

/** Whether head's writing is base's with one or more of the shape's edits, each one isAddedBlank
 *  or movesBlockOntoMarker allows, and no other change. */
function editsOnlyTheShape(base: Rendering, head: Rendering): boolean {
  if (!("markdown" in base && "markdown" in head)) return false;
  const want = base.markdown.split("\n");
  const got = head.markdown.split("\n");
  let next = 0;
  let edits = 0;
  for (let index = 0; index < got.length; index++) {
    if (got[index] === want[next]) {
      next++;
    } else if (isAddedBlank(got, index) && got[index + 1] === want[next]) {
      edits++;
    } else if (movesBlockOntoMarker(want, next, got[index])) {
      next += 3;
      edits++;
    } else {
      return false;
    }
  }
  return next === want.length && edits > 0;
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

/**
 * The class of a writing that differs between base and head, given the writings of its
 * neutralized copy where it holds the shape.
 */
function classify(
  base: Rendering,
  head: Rendering,
  neutral: { base: Rendering; head: Rendering } | undefined
): Class {
  const neutralAlike = neutral !== undefined && show(neutral.base) === show(neutral.head);
  return neutralAlike && editsOnlyTheShape(base, head) ? "sublist-opening-with-a-block" : "other";
}

const utf8 = new TextEncoder();
/** The byte at `offset` as --exact names it: its value in hex, or `end` past the last byte. */
const byteAt = (bytes: Uint8Array, offset: number) =>
  offset < bytes.length ? `0x${bytes[offset].toString(16).padStart(2, "0")}` : "end";

/**
 * How head's rendering differs from base's, for --exact, or undefined when it does not: where
 * two writings' UTF-8 bytes first differ, which checkout throws where one writes and the other
 * throws, or that both throw with different errors.
 */
function exactDifference(base: Rendering, head: Rendering): string | undefined {
  if ("markdown" in base && "markdown" in head) {
    const want = utf8.encode(base.markdown);
    const got = utf8.encode(head.markdown);
    let offset = 0;
    while (offset < want.length && offset < got.length && want[offset] === got[offset]) offset++;
    if (offset === want.length && offset === got.length) return undefined;
    return `first differing byte at offset ${offset}, base ${byteAt(want, offset)} head ${byteAt(got, offset)}`;
  }
  if ("error" in base && "error" in head)
    return base.error === head.error ? undefined : "both throw, with different errors";
  return "error" in base ? "base throws, head writes" : "base writes, head throws";
}

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, because the editor draws from `globalThis.document`.
const window = new Window();
Object.assign(globalThis, { document: window.document, window });
const proof = {
  base: await proofWriters(checkouts.base, window),
  head: await proofWriters(checkouts.head, window),
};

const fixturesPath = values.fixtures
  ? resolve(values.fixtures)
  : pmdocPath(checkouts.head, "testdata", "fixtures.json");
type Fixture = { name: string; pm_json: DocumentJSON };
const fixtures: Fixture[] = JSON.parse(readFileSync(fixturesPath, "utf8"));

// The editor's Enter and Tab make tight lists.
const tight = (node: DocumentJSON): DocumentJSON => ({
  ...node,
  ...(node.attrs !== undefined && "spread" in node.attrs
    ? { attrs: { ...node.attrs, spread: false } }
    : {}),
  ...(node.content === undefined ? {} : { content: node.content.map(tight) }),
});

/** `node` with each text `X` taken out of its paragraph. */
function emptied(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  const { content: _, ...rest } = node;
  const content = node.content.filter((child) => child.text !== "X").map(emptied);
  return content.length > 0 ? { ...rest, content } : rest;
}

// Entries no Markdown reads back as, compared after the fixtures. The head's engine reads each one
// and makes its lists tight, and each text `X` is then taken out, so the task it opens is emptied,
// as when a person deletes a task's words: no Markdown reads an empty task back as a task. Each
// emptied task holds a code block, a quote or a footnote definition after its empty paragraph,
// first as a task list's second item and then as the first item of a sublist under words. None is
// the shape (a task is not), so no writer may change how any of them is written.
const unparsedFixtures: { name: string; markdown: string }[] = [
  {
    name: "emptied-task-items-before-a-block",
    markdown: [
      "- [ ] A\n- [ ] X\n  ```\n  x\n  ```\n",
      "- [ ] B\n- [ ] X\n  > q\n",
      "- [ ] C[^n]\n- [ ] X\n  [^n]: note\n",
      "- P\n  - [ ] X\n    ```\n    x\n    ```\n",
      "- P\n  - [ ] X\n    > q\n",
      "- P[^m]\n  - [ ] X\n    [^m]: note\n",
    ].join("\nNext.\n\n"),
  },
];
for (const { name, markdown } of unparsedFixtures)
  fixtures.push({ name, pm_json: emptied(tight(proof.head.read(markdown))) });

// Every document written, in one list each writer takes whole: per entry its whole document, then
// each of its blocks alone, and after them all, without --exact, the neutralized copy of each
// whole document and each block holding the shape (`neutral`, its index in that list). Every block
// of every entry is written, not only the blocks of an entry whose whole writing differs: a run
// writes about 2,200 documents per checkout in under a minute, most of it in the live editor (a
// fresh editor for each), and each checkout's `go test` takes 1.5 s with its build cached (9 s
// without).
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
// Only the classes read a neutralized copy, so --exact writes none.
if (!exact) {
  for (const unit of units) {
    if (holdsShape(unit.doc)) unit.neutral = documents.push(neutralized(unit.doc)) - 1;
  }
}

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

const blocks = units.length - fixtures.length;
// Blocks a writer refuses at both checkouts alike: no difference, but nothing compared either.
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
// Each writer's blocks are listed first, then its whole documents, as their units stand in order.
const blocksFirst = [...units.entries()].sort(
  ([, left], [, right]) => Number(left.block === "whole") - Number(right.block === "whole")
);

if (exact) {
  // No class: every writing that differs fails, a whole document's as well as a block's.
  const differing = Object.fromEntries(
    writers.map((writer) => [writer, { blocks: 0, whole: 0 }])
  ) as Record<Writer, { blocks: number; whole: number }>;
  const differences: string[] = [];
  for (const writer of writers) {
    const { base, head } = renderings[writer];
    for (const [index, unit] of blocksFirst) {
      const difference = exactDifference(base[index], head[index]);
      if (difference === undefined) {
        if ("error" in base[index] && unit.block !== "whole") refusedByBoth[writer]++;
        continue;
      }
      differing[writer][unit.block === "whole" ? "whole" : "blocks"]++;
      const failure = `${unit.entry} block ${unit.block} (${writer}): ${difference}`;
      console.log(`${failure}; base ${show(base[index])} head ${show(head[index])}`);
      differences.push(failure);
    }
  }
  console.log(
    `\nsummary (--exact): ${blocks} blocks of ${fixtures.length} entries and each entry's whole document, compared byte for byte`
  );
  console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
  for (const writer of writers) {
    const { blocks: changed, whole } = differing[writer];
    console.log(
      `  ${writer}: ${changed} blocks and ${whole} whole documents differ; refused at both: ${refusedByBoth[writer]}`
    );
  }
  if (differences.length > 0) {
    console.log(`\nFAIL: ${differences.length} writings differ between base and head:`);
    for (const difference of differences) console.log(`  ${difference}`);
    process.exit(1);
  }
  console.log("\nOK: every writing is the same at base and head, byte for byte");
  process.exit(0);
}

const counts = Object.fromEntries(
  writers.map((writer) => [writer, Object.fromEntries(classes.map((name) => [name, 0]))])
) as Record<Writer, Record<Class, number>>;
const failures: string[] = [];
// Each block the shape's class edits, with the writers that edit it, in the order listed.
const edits = new Map<string, Writer[]>();
for (const writer of writers) {
  const { base, head } = renderings[writer];
  for (const [index, unit] of blocksFirst) {
    if (show(base[index]) === show(head[index])) {
      if ("error" in base[index] && unit.block !== "whole") refusedByBoth[writer]++;
      continue;
    }
    const { neutral } = unit;
    const kind = classify(
      base[index],
      head[index],
      neutral === undefined ? undefined : { base: base[neutral], head: head[neutral] }
    );
    // A whole document is listed only when it fails: each of its blocks that changed is listed.
    if (unit.block === "whole" && kind !== "other") continue;
    counts[writer][kind]++;
    // A block holding the shape whose neutralized copy changed shows that copy's writing too.
    const neutralChange =
      neutral !== undefined && kind === "other"
        ? ` neutralized base ${show(base[neutral])} head ${show(head[neutral])}`
        : "";
    console.log(
      `${unit.entry} block ${unit.block} ${writer} ${kind} base ${show(base[index])} head ${show(head[index])}${neutralChange}`
    );
    if (kind === "other") failures.push(`${unit.entry} block ${unit.block} (${writer})`);
    else {
      const key = `${unit.entry} block ${unit.block}`;
      edits.set(key, [...(edits.get(key) ?? []), writer]);
    }
  }
}

const shapeBlocks = units.filter((unit) => unit.block !== "whole" && unit.neutral !== undefined);
console.log(
  `\nsummary: ${blocks} blocks of ${fixtures.length} entries, ${shapeBlocks.length} of them holding ${shape}`
);
console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
for (const writer of writers) {
  const line = classes.map((name) => `${name} ${counts[writer][name]}`).join(", ");
  console.log(`  ${writer}: ${line}; refused at both: ${refusedByBoth[writer]}`);
}
if (failures.length > 0) {
  console.log(`\nFAIL: ${failures.length} changed other than by ${shapeEdits}, in ${shape}:`);
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log(`\nOK: every change is ${shapeEdits}, in ${shape}. The blocks it edits:`);
for (const [block, editors] of edits) console.log(`  ${block} (${editors.join(", ")})`);
process.exit(0);
