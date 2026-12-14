// compare-writers.ts - every pmdoc fixture, and every editor state of editor-states.ts, written by
// each of this repository's Markdown writers at two checkouts, and each block whose writing
// changed between them, classified by the span marks and shapes the head may write otherwise.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]
//
//   bun run gen/compare-writers.ts --read-back --before <497e31d8 checkout> \
//     --base <8d26bf9c checkout> --head <checkout> [--fixtures <file>] [--read-back-out <file>]
//
// Read-back selects a fixture block when any writer changed it from --before at --base or --head,
// then reads every writer's head writing with Go's Parse and ParseForWrite and the head's engine.
// It compares the authored tree, with only the exact expectations and exempt paths recorded in
// testdata/changed-blocks.json, and fails on a misread or a block listing that differs from the
// selection. Listed but unselected blocks are read too, so a historical control diagnoses their
// misreads as well as its expected listing mismatch. --skip-list-check is only for the historical
// negative control whose selection predates the fixes. Refusals still fail there.
// --read-back-out retains the selection and raw reader trees. Without --fixtures, read-back takes
// fixtures.json alone, not span-escape.json, unparsed trees or runtime editor states.
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH. The base is the commit the head
// changes, checked out on its own.
//
// What it compares. The fixtures are the head's testdata/fixtures.json and, after them, the
// `comparisonFixtures` of the head's testdata/span-escape.json: text under each mark the Proof
// editor writes as a span, holding each character its writer escapes; a link, a code span and a
// strong under each such mark, in forms the base writes otherwise inside a span than outside it;
// three controls: marked text that holds no such character, a code span under each mark, and an
// ask inside a comment; marked text after text that ends in a character escaped only by the
// character after it (`AT&` before `T*`, `see p:` before `/Zed*`, `a <` before `b*`); a span
// whose words set the width of bytes outside it: a comment over `**Zed**` in the middle row of a
// one-column table, and a comment over `**Z**` in a setext heading, on its last line after `A`
// or `Alpha Bravo` and a hard break, or on its first line, after `Alpha` and before a hard break
// and `Bravo`; and two authors' spans side by side, over `**AT&` and over `T`.
// --fixtures names one file to compare in their place: a list in fixtures.json's shape, or an
// object whose `comparisonFixtures` is one. Only each entry's name and pm_json are read. After
// the fixtures come trees no Markdown reads back as: the entries of `unparsedFixtures` below, and
// each state of editor-states.ts under its name, a seed and one edit made once, in the head's live
// editor, at run time, whose document JSON both checkouts' writers take. Each top-level block of
// each entry's tree is put in a document of its own, and each of those documents, and each
// entry's whole document, is written by three writers, once with the base checkout's code and
// once with the head's:
//   go        pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, which runs with
//             `go test` in the checkout's pmdoc;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
//
// How it classifies. The head may change how the words under a span mark are written, and the
// bytes the writer sizes from their written width, and how six shapes are written, and the bytes
// of whitespace that Milkdown moves out of a mark that holds words, and make no other edit. The
// span marks are the six marks the Proof editor writes as a `<span>` around their words
// (SPAN_MARKS: Proof's authorship, flag, approval, comment and suggestion, and Dispatch's
// ask). The head writes the words of each span, their text and each mark in them, in the bytes it
// writes them in at the same place with that span's own mark taken off and every other mark kept,
// with one exception: a backslash that ends them, and so would escape the closing tag's `<`, is
// written as two (writeSpanMark, packages/proof-editor/src/proof-mark-writer.ts). A Proof mark
// writes an ask inside it as the ask's words alone (withoutAsks there), so its words may instead
// take the bytes they take with that ask taken off them too. Every byte outside the spans keeps
// the base's writing, the text right before a span included: that text sees the span's opening
// tag after it, not the span's words, so an escape that rests on the next character, as of `&`
// before `T`, may differ from the block's writing without the mark. The one exception is the
// bytes the writer sizes from the written width of the words (sizedByWidth). The GFM table writer
// (markdown-table, called by mdast-util-gfm-table with the defaults the Proof editor keeps) pads
// every cell of a column, the delimiter row's included, to the column's widest written cell, the
// padding standing after the cell's words, before them in a right-aligned column and around them
// in a centred one (the odd space before); the delimiter cell is its alignment's colons around at
// least one dash. mdast-util-to-markdown writes a setext heading's underline as long as the
// heading's last written line (lib/handle/heading.js).
// Each table or setext heading that the head writes otherwise than the base must be written at the
// head's own width: its rows exactly the rows markdown-table pads its cells to, or its underline
// exactly as long as its last line. Every other comparison then leaves those bytes out: each cell
// with one space each side, each delimiter cell one dash between its colons, each underline one
// character.
// The seven shapes are:
//   empty-first-paragraph    a list item whose first child is an empty paragraph and that holds
//                            another block after it;
//   quote-line               a paragraph or a heading inside a quote, at any depth, whose last
//                            text ends in a line feed followed only by whitespace;
//   end-break                a paragraph's or a heading's final run of hard breaks;
//   space-only-text          a text of U+0020 spaces or U+0009 tabs alone in a paragraph or a
//                            heading: making up a whole mark (nested marks included); the first
//                            or last node of one of its marks' runs, beside a node that carries a
//                            mark it does not; at a textblock's edge or after a hard break; or
//                            making up a task's first paragraph. A space between words inside a
//                            mark, inside all its marks' runs, is none of these;
//   block-after-empty-item   a list item that holds a list whose last item holds only an empty
//                            paragraph (as Go's endsInEmptyItem), followed by another block;
//   block-after-a-container  a list item that holds a table, or a quote, a list or a footnote
//                            definition that ends in a paragraph holding something (directly, or
//                            in a quote, a list or a definition it ends in, as Go's
//                            blockEndsInParagraph), followed by another block. Go's copy keeps
//                            the blank line after such a definition inside a quote, where Go
//                            keeps main's bytes, so a change there is other;
//   code-in-definition       a block that holds a code block in a footnote definition, with no
//                            quote between them, whose text holds a line of only spaces or tabs.
//                            It is a shape a writer's cell decides: the two browser writers'
//                            cells hold it, and Go's do not, so a change of Go's writing of such a
//                            line is other.
// A document's copy without its shapes (withoutShapes) has the shapes taken out everywhere in it:
// each qualifying text of spaces or tabs alone is replaced by the word `neutral`, keeping its
// marks; each line of only spaces or tabs is taken out of the text of a code block of
// code-in-definition, in the browser writers' copy alone (Go's copy keeps those lines); then each
// final run of hard breaks and each quote line's whitespace, line feed included, is taken off (its
// text dropped where nothing is left); then each empty first paragraph is given `neutral`, a
// task's among them; then each empty item that ends a list before another block is given that
// word too; then each item that holds a block after a container is made spread, and its list, so
// every writer writes a blank line between its blocks at base and head alike. A document holds the
// shapes these passes find in the tree the earlier passes left: a first paragraph of hard breaks
// alone becomes an empty first paragraph, and a list whose empty last item is given words ends in
// a paragraph holding something, so the block after it is a block after a container.
// A block whose writing differs between base and head is, for each writer:
//   span-content  when the block holds a span mark, on any node inside it, and these hold of the
//                 two writings, those bytes left out, cut at their span tags (cutAtSpanTags). Base
//                 and head write the same span tags in the same order, and the same bytes outside
//                 every span. Each span of the head's writing is read beside the head's writing,
//                 those bytes left out too, of a copy of the block with that span's own mark taken
//                 off (withoutEachSpanMark): the stretch inside the span, any inner span's tags
//                 included, is that copy's bytes at the same place, but may end in one backslash
//                 more; every other span tag is that copy's tag there; and each stretch
//                 outside the span stands for the same characters as that copy's bytes there,
//                 each unit read as the character it stands for (ownInside). The head's own reader
//                 reads each span of the head's writing over the characters the block's span mark
//                 covers, so no span, an inner one included, moved over other words, whatever bytes
//                 the words beside it take at the base (spansKept). No closing tag of the head's
//                 writing stands right after an odd run of backslashes, which escapes it
//                 (escapesAClosingTag); with ownInside, this puts the one more backslash exactly
//                 where the copy's words end in an odd run of backslashes before the span's closing
//                 tag and nowhere else, since one more where that run is even makes it odd. And
//                 base and head write a copy of the block with every span mark taken off
//                 (neutralized) alike, so that the head changed nothing but the words inside the
//                 spans;
//   <shapes>      when it is not span-content, it holds one or more shapes, the head writes
//                 Markdown for it and for its copy without its shapes, and that copy is written
//                 alike at base and head: the names of the shapes it holds, joined with "+" in the
//                 order above (a base refusal the head writes is classed so too). Original
//                 R5-only writings may differ only at container/following-block separators, not
//                 before a definition after paragraph content; a mixed-shape block keeps that
//                 preceding gap too. R8 may change only authored whitespace-only
//                 lines. Where the block holds space-only-text, the copies' two writings compare
//                 each character past U+FFFF written as a reference after a delimiter run as that
//                 character (withAstralReferencesRead); every other byte stays exact;
//   moved-edge-space
//                 when it is neither, the head writes Markdown for it and it holds a run of a mark
//                 that holds words (a code span excepted) whose first text starts with a space or
//                 whose last text ends with one: Milkdown's serializer moves the whitespace at that
//                 edge out of the mark, so the writer is given it as a text of its own
//                 (movedEdgeSpaces). The head's writing is the base's but for the bytes of such
//                 moved whitespace, found where it and a copy of the block with that run's mark
//                 taken off part, at the mark's opening or after its closing: those bytes are the
//                 copy's, and the base's bytes in their place stand for the same characters
//                 (isMovedEdgeSpace). A space between words inside a mark is no such whitespace, so
//                 its block must keep the base's bytes. It is a class of its own, and neither a
//                 shape nor part of span-content: a shape's copy takes the shape out and so lets
//                 the head write it in any bytes, and span-content takes only span marks and keeps
//                 the base's bytes outside every span, where this whitespace stands;
//   other         for anything else, which is what the comparison is there to catch: a change to
//                 a block that holds neither a span mark, nor a shape, nor such a mark; where the
//                 block holds a span mark, a span tag added, dropped, changed or moved over other
//                 words (an ask inside a comment is written without a span of its own, at base and
//                 head alike), a byte outside the spans changed, a table's padding or delimiter row
//                 or a setext underline of another width than the head's written one, a closing tag
//                 escaped by a backslash, a span's words written in other bytes than without its
//                 own mark, a mark inside a span written in other bytes than outside one, an error
//                 at one side only; where it holds a shape, the head's refusal of the block or of
//                 its copy without its shapes, or that copy written otherwise at base and head; and
//                 where it holds such a mark, a byte changed other than its moved whitespace, or
//                 that whitespace written otherwise than in the copy without the mark. A block
//                 that holds more than one of these is other only where no class holds.
// A block written alone does not show a writer's choice that rests on the block before it (the
// marker of a list after a list, the lines between two blocks), so each entry's whole document is
// compared too, by the same rules, through copies of the whole document when it holds a span mark,
// a shape or such a mark: a whole writing that fails them is listed as block "whole", class other.
//
// It prints one line per differing block: its entry, block, writer and class, base's and head's
// writings, and where it is other, its copies' writings: where it holds a span mark, its
// neutralized copy's at base and head and the head's of each copy without one span mark, where
// it holds a shape, its copy without its shapes' at base and head, and where it holds a mark whose
// edge whitespace Milkdown moves, the head's of each copy without one such mark. Then a count per
// writer and class. When any block is other, it then lists each such block and exits 1. Otherwise
// its last lines list, for each class, each block whose writing changed in it, with the writers
// that changed it, and it exits 0.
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
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import { Window } from "happy-dom";
import type * as YProsemirror from "y-prosemirror";
import type * as Yjs from "yjs";
import { parseScriptArgs } from "./args.ts";
import {
  type EditorState,
  editorStates,
  makeEdit,
  type TextSelectionClass,
} from "./editor-states.ts";

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>] [--read-back --before <checkout> [--skip-list-check] [--read-back-out <file>]]";
const { values } = parseScriptArgs(usage, {
  options: {
    base: { type: "string" },
    head: { type: "string" },
    fixtures: { type: "string" },
    "read-back": { type: "boolean" },
    before: { type: "string" },
    "skip-list-check": { type: "boolean" },
    "read-back-out": { type: "string" },
  },
  allowPositionals: false,
});
if (values.base === undefined || values.head === undefined) {
  console.error(usage);
  process.exit(2);
}
if (values["read-back"] && values.before === undefined) {
  console.error(
    `--read-back needs --before naming the checkout before the writer changes\n${usage}`
  );
  process.exit(2);
}
const checkouts = { base: resolve(values.base), head: resolve(values.head) };

type Rendering = { markdown: string } | { error: string };
type Writer = "go" | "headless" | "live";
const writers: Writer[] = ["go", "headless", "live"];
/** The shapes whose writing the head may change, in the order a class names them. */
const shapes = [
  "empty-first-paragraph",
  "quote-line",
  "end-break",
  "space-only-text",
  "block-after-empty-item",
  "block-after-a-container",
  "code-in-definition",
] as const;
type Shape = (typeof shapes)[number];
/** The blocks whose writing the head may change, and the changes it may make to them, as the
 *  run's closing lines name them: span-content's, then the shapes' classes', then
 *  moved-edge-space's. */
const spanMarked = "a mark written as a span (Proof's five marks and Dispatch's ask)";
const spanContentEdit =
  "a rewrite of the words inside each span to the bytes the head writes for them in place with that span's own mark taken off, but for one more backslash before each closing tag that an odd run of backslashes would otherwise escape, and of each table's padding and delimiter row and each setext underline to the head's written width; every other byte outside the spans and every span tag as at the base";
const shapeEdit =
  "in a block that holds a shape, written alike at base and head once the shapes are taken out";
const spaceMoving = "a mark that holds words with whitespace at its edge, which Milkdown moves out";
const movedSpaceEdit =
  "a rewrite of the whitespace that Milkdown moves out of a mark that holds words to the bytes the head writes for it with that mark taken off, every other byte as at the base";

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

// Old checkouts need the companion compiled against their own pmdoc, not this checkout's.
async function runGoCompanion<T>(
  checkout: string,
  filename: string,
  testName: string,
  environment: string,
  documents: DocumentJSON[] | string[]
): Promise<T[]> {
  const pmdoc = pmdocPath(checkout);
  const test = join(pmdoc, filename);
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
      const ownTest = join(import.meta.dir, "..", filename);
      copyFileSync(ownTest, test);
      copied = true;
      console.error(`copied ${ownTest} to ${test} for this run`);
    }
    const input = join(scratch, "documents.json");
    const output = join(scratch, "renderings.json");
    writeFileSync(input, JSON.stringify(documents));
    // -count=1: a cached pass would run no test and write no renderings.
    const run = Bun.spawn(["go", "test", "-count=1", "-run", `^${testName}$`, "."], {
      cwd: pmdoc,
      env: {
        ...process.env,
        GOFLAGS: "-p=2",
        GOMAXPROCS: "2",
        [`${environment}_IN`]: input,
        [`${environment}_OUT`]: output,
      },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go test -run '^${testName}$' in ${pmdoc} exited ${status}:\n${log}`);
    return JSON.parse(readFileSync(output, "utf8")) as T[];
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    cleanUp();
  }
}

async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const results = await runGoCompanion<{ markdown: string; error?: string }>(
    checkout,
    "render_blocks_test.go",
    "TestRenderBlocks",
    "PMDOC_RENDER_BLOCKS",
    documents
  );
  return results.map((result) =>
    result.error === undefined ? { markdown: result.markdown } : { error: result.error }
  );
}

/**
 * The two Proof editor writers of one checkout, its headless engine's reader, which builds
 * `unparsedFixtures`, and its live editor's edit, which makes the editor states. Its modules are
 * imported by a path known only at run time, so the imports cannot be static; the types are the
 * head's.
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
  // The checkout's own Yjs, y-prosemirror and prosemirror-state, the ones its editor binds: a
  // Y.Doc of another copy fails Yjs's constructor checks, and a selection of another copy is no
  // caret to the editor's commands. Two checkouts load two copies, so Yjs warns that it "was
  // already imported"; each editor only ever meets its own.
  const { Doc }: typeof Yjs = await import(Bun.resolveSync("yjs", proofEditor));
  const { prosemirrorToYXmlFragment }: typeof YProsemirror = await import(
    Bun.resolveSync("y-prosemirror", proofEditor)
  );
  const { TextSelection }: { TextSelection: TextSelectionClass } = await import(
    Bun.resolveSync("@milkdown/kit/prose/state", proofEditor)
  );
  const blockSchema = JSON.parse(
    readFileSync(pmdocPath(checkout, "schema", "blocks.json"), "utf8")
  );
  const engine = await createHeadlessProof({ blockSchema });
  const sourceEditor = join(checkouts.head, "packages", "proof-editor");
  const { unified } = await import(Bun.resolveSync("unified", sourceEditor));
  const { default: remarkParse } = await import(Bun.resolveSync("remark-parse", sourceEditor));
  const { applyParseRemarkPlugins } = await import(join(sourceEditor, "src", "remark-plugins.ts"));
  const sourceParser = applyParseRemarkPlugins(unified().use(remarkParse), {
    rawHtml: "refuse",
    softBreaks: "space",
    typedBlocks: { mode: "none" },
  });
  const writtenAttrs = new Map<string, string[]>(
    (blockSchema as Headless.BlockSchema).types.map((type) => [
      type.name,
      Object.entries(type.attributes)
        .filter(([, attribute]) => attribute.markdown !== false)
        .map(([name]) => name),
    ])
  );

  /**
   * Runs `run` on a fresh live editor over `ydoc`, built as tests/marks-editor.ts builds one:
   * Dispatch's margin configuration, over a Y.Doc seeded with the document, as a browser's editor
   * is seeded from the stored one. Only the window is shared.
   */
  async function withEditor<T>(
    ydoc: Yjs.Doc,
    proofMarks: boolean,
    run: (handle: Live.ProofEditorHandle) => T
  ): Promise<T> {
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
        proofMarks,
      });
      try {
        return run(handle);
      } finally {
        await handle.destroy();
      }
    } finally {
      root.remove();
    }
  }

  return {
    writtenAttrs,
    source: (markdown: string): SourceNode => sourceParser.parse(markdown),
    tree: (doc: DocumentJSON) => documentFromJSON(engine.schema, doc),
    read: (markdown: string) => engine.parseMarkdown(markdown).toJSON() as DocumentJSON,
    headless: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) =>
        engine.serializeMarkdown(documentFromJSON(engine.schema, doc))
      ),
    live: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) => {
        const ydoc = new Doc();
        prosemirrorToYXmlFragment(
          documentFromJSON(engine.schema, doc),
          ydoc.getXmlFragment("prosemirror")
        );
        return withEditor(ydoc, true, (handle) => handle.getMarkdown());
      }),
    // An editor state: its seed read by the headless engine into a Y.Doc, a live editor over it,
    // and its edit made there. The editor writes no proof marks of its own, so the text an edit
    // types carries no authorship mark, which every writer would write as markup around it.
    edited: (state: EditorState) => {
      const ydoc = new Doc();
      prosemirrorToYXmlFragment(
        engine.parseMarkdown(state.seed),
        ydoc.getXmlFragment("prosemirror")
      );
      return withEditor(ydoc, false, (handle) => {
        makeEdit(handle.view, state.edit, TextSelection);
        return handle.view.state.doc.toJSON() as DocumentJSON;
      });
    },
    // Each textblock of a fixture's document, and of a writing as this checkout's own reader reads
    // it, as characters with the marks over each (characters).
    charactersOf: (doc: DocumentJSON) => characters(documentFromJSON(engine.schema, doc)),
    charactersRead: (markdown: string) => characters(engine.parseMarkdown(markdown)),
  };
}

/** The marks the Proof editor writes as a `<span>` around their words: Proof's authorship, flag,
 *  approval, comment and suggestion, and Dispatch's ask. */
const SPAN_MARKS = new Set([
  "proofAuthored",
  "proofFlagged",
  "proofApproved",
  "proofComment",
  "proofSuggestion",
  "dispatchAsk",
]);

/** Whether `node`, or a node anywhere inside it, carries a span mark. */
function holdsSpanMark(node: DocumentJSON): boolean {
  return (
    (node.marks ?? []).some((mark) => SPAN_MARKS.has(mark.type)) ||
    (node.content ?? []).some(holdsSpanMark)
  );
}

/** `node` with each mark that `drop` picks, given the node that carries it, taken off that node,
 *  and every other mark kept. */
function withoutMarks(
  node: DocumentJSON,
  drop: (mark: DocumentMarkJSON, carrier: DocumentJSON) => boolean
): DocumentJSON {
  const { marks, content, ...rest } = node;
  const kept = marks?.filter((mark) => !drop(mark, node)) ?? [];
  return {
    ...rest,
    ...(kept.length > 0 ? { marks: kept } : {}),
    ...(content === undefined
      ? {}
      : { content: content.map((child) => withoutMarks(child, drop)) }),
  };
}

/**
 * `node` with the span marks taken off each node that carries one, and every other mark kept. It
 * writes no span, and the head may change nothing but the words of a span and the bytes their width
 * sizes, so this copy must be written alike at base and head.
 */
const neutralized = (node: DocumentJSON) => withoutMarks(node, (mark) => SPAN_MARKS.has(mark.type));

/** A mark as one key: its type and attributes. */
const markKey = (mark: DocumentMarkJSON) => `${mark.type} ${JSON.stringify(mark.attrs ?? {})}`;

/** Each run in `node` of a mark that `picks`: the mark's key (markKey) and the inline nodes side
 *  by side in one textblock that carry it, which the writer writes as one mark, a span mark as one
 *  span. */
function markRuns(
  node: DocumentJSON,
  picks: (mark: DocumentMarkJSON) => boolean,
  runs: { key: string; nodes: Set<DocumentJSON> }[] = []
): { key: string; nodes: Set<DocumentJSON> }[] {
  const open = new Map<string, Set<DocumentJSON>>();
  for (const child of node.content ?? []) {
    const keys = new Set((child.marks ?? []).filter(picks).map(markKey));
    for (const key of open.keys()) if (!keys.has(key)) open.delete(key);
    for (const key of keys) {
      let nodes = open.get(key);
      if (nodes === undefined) {
        nodes = new Set();
        open.set(key, nodes);
        runs.push({ key, nodes });
      }
      nodes.add(child);
    }
    markRuns(child, picks, runs);
  }
  return runs;
}

/**
 * For each run of a span mark in `node` (markRuns), a copy of `node` with that mark taken off
 * that run and every other mark kept: the head writes the words of each span in the bytes it writes
 * for them in the copy without the span's own mark. A Proof mark writes an ask inside it as the
 * ask's words alone (withoutAsks, packages/proof-editor/src/proof-mark-writer.ts), so a Proof
 * mark's run has a second copy, with each ask on that run's nodes taken off them too.
 */
function withoutEachSpanMark(node: DocumentJSON): DocumentJSON[] {
  return markRuns(node, (mark) => SPAN_MARKS.has(mark.type)).flatMap(({ key, nodes }) => {
    const own = (mark: DocumentMarkJSON, carrier: DocumentJSON) =>
      nodes.has(carrier) && markKey(mark) === key;
    const copies = [withoutMarks(node, own)];
    if (key.startsWith("proof")) {
      copies.push(
        withoutMarks(
          node,
          (mark, carrier) =>
            own(mark, carrier) || (mark.type === "dispatchAsk" && nodes.has(carrier))
        )
      );
    }
    return copies;
  });
}

/** A run of a mark whose edge whitespace Milkdown moves out of it (movedEdgeSpaces): the
 *  whitespace moved from its start and from its end, either of them empty, and the block's copy
 *  without that run's mark, as a document, its index in the list written, or its writing. */
type MovedSpaces<Copy> = { leading: string; trailing: string; copy: Copy };

/**
 * For each run in `node` of a mark that holds words (markRuns), a node other than a text of spaces
 * or tabs alone, whose first node is a text that starts with a space or whose last node is a text
 * that ends with one: the whitespace that Milkdown's serializer moves out of the mark at each of
 * those edges, and a copy of `node` with that run's mark taken off and every other mark kept. The
 * serializer (`#moveSpaces` in @milkdown/transformer) takes all the whitespace at such an edge out
 * of the mark; the repository's patch of it leaves the spaces and tabs of a mark that holds
 * nothing else inside that mark. It writes a code mark's text as the code span's value, and moves
 * nothing out of it.
 */
function movedEdgeSpaces(node: DocumentJSON): MovedSpaces<DocumentJSON>[] {
  return markRuns(node, (mark) => mark.type !== "inlineCode").flatMap(({ key, nodes }) => {
    const run = [...nodes];
    // A node other than a text has no text, and so no whitespace to move.
    const first = run[0].text ?? "";
    const last = run[run.length - 1].text ?? "";
    const leading = first.startsWith(" ")
      ? first.slice(0, first.length - first.trimStart().length)
      : "";
    const trailing = last.endsWith(" ") ? last.slice(last.trimEnd().length) : "";
    const holdsWords = run.some(
      (child) => child.type !== "text" || !/^[ \t]+$/.test(child.text ?? "")
    );
    if (!holdsWords || (leading === "" && trailing === "")) return [];
    const own = (mark: DocumentMarkJSON, carrier: DocumentJSON) =>
      nodes.has(carrier) && markKey(mark) === key;
    return [{ leading, trailing, copy: withoutMarks(node, own) }];
  });
}

/** A character of a textblock: the span marks over it, each its type and attributes, and every
 *  mark over it as one key. An inline node other than text is one character. */
type Character = { char: string; spans: string[]; marks: string };

/** Each textblock of `doc`, in order, as its characters. */
function characters(doc: Live.ProseMirrorNode): Character[][] {
  const blocks: Character[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    const block: Character[] = [];
    node.forEach((inline) => {
      const keys = inline.marks.map((mark) => `${mark.type.name} ${JSON.stringify(mark.attrs)}`);
      const spans = keys.filter((_, index) => SPAN_MARKS.has(inline.marks[index].type.name));
      for (const char of inline.isText ? (inline.text ?? "") : "\ufffc") {
        block.push({ char, spans, marks: keys.join("\n") });
      }
    });
    blocks.push(block);
    return false;
  });
  return blocks;
}

/** The characters of `source` and `read` that their longest common subsequence pairs, as pairs of
 *  indices; the characters before the first difference and after the last are paired as they
 *  stand. */
function paired(source: Character[], read: Character[]): [number, number][] {
  let start = 0;
  while (start < source.length && start < read.length && source[start].char === read[start].char)
    start++;
  let end = 0;
  while (
    end < source.length - start &&
    end < read.length - start &&
    source[source.length - 1 - end].char === read[read.length - 1 - end].char
  )
    end++;
  const pairs: [number, number][] = [];
  for (let at = 0; at < start; at++) pairs.push([at, at]);
  // longest[i * width + j]: the longest common subsequence of the differing middles from i and j.
  const rows = source.length - start - end;
  const width = read.length - start - end + 1;
  const longest = new Int32Array((rows + 1) * width);
  const same = (i: number, j: number) => source[start + i].char === read[start + j].char;
  for (let i = rows - 1; i >= 0; i--) {
    for (let j = width - 2; j >= 0; j--) {
      longest[i * width + j] = same(i, j)
        ? longest[(i + 1) * width + j + 1] + 1
        : Math.max(longest[(i + 1) * width + j], longest[i * width + j + 1]);
    }
  }
  for (let i = 0, j = 0; i < rows && j < width - 1; ) {
    if (same(i, j)) pairs.push([start + i++, start + j++]);
    else if (longest[(i + 1) * width + j] >= longest[i * width + j + 1]) i++;
    else j++;
  }
  for (let back = end; back > 0; back--) pairs.push([source.length - back, read.length - back]);
  return pairs;
}

/**
 * Whether `read`, the textblocks of the head's writing of a block as the head's reader reads it,
 * holds each span mark over the characters over which `source`, the block's own textblocks, holds
 * it, so that no span was added, dropped or moved over other words, whatever bytes the words
 * around and inside the spans take. Each textblock's characters are paired by `paired`: one that a
 * lossy writing outside this comparison drops or adds pairs with none and is not compared. A
 * paired character carries no span mark that the source does not, and carries each one the source
 * does but in two writings of the same source that move no span over words: whitespace that
 * Milkdown's serializer moves out of a mark where the marks over the text change, which is
 * whitespace whose run holds or touches such a change or the textblock's edge; and an ask inside
 * a Proof mark, written as its words alone (proofMarkHandler,
 * packages/proof-editor/src/proof-mark-writer.ts), whose characters keep the Proof mark.
 */
function spansKept(source: Character[][], read: Character[][]): boolean {
  if (source.length !== read.length) return false;
  return source.every((block, index) => {
    const movable = block.map(() => false);
    for (let from = 0; from < block.length; ) {
      let to = from;
      while (to < block.length && /\s/u.test(block[to].char)) to++;
      const edge = (at: number) =>
        at === 0 || at === block.length || block[at - 1].marks !== block[at].marks;
      let touches = false;
      for (let at = from; at <= to && !touches; at++) touches = edge(at);
      if (to > from && touches) movable.fill(true, from, to);
      from = Math.max(to, from + 1);
    }
    return paired(block, read[index]).every(([from, to]) => {
      const had = block[from].spans;
      const has = read[index][to].spans;
      if (has.some((span) => !had.includes(span))) return false;
      const inProof = has.some((span) => span.startsWith("proof"));
      return had.every(
        (span) =>
          has.includes(span) || movable[from] || (inProof && span.startsWith("dispatchAsk "))
      );
    });
  });
}

// A tag the writers write around a span mark's words: a Proof mark's or an ask's opening tag, or
// `</span>`.
const spanTag = /<span data-(?:proof|dispatch)="[^"]*"(?: [a-z-]+="[^"]*")*>|<\/span>/g;
const closingTag = "</span>";

/** A writing cut at its span tags: the tags in order, the stretches of bytes around them (one more
 *  than the tags), and how many spans are open over each stretch, 0 outside every span. */
type Cut = { stretches: string[]; tags: string[]; depths: number[] };

/** `markdown` cut at its span tags, or undefined where a closing tag closes no span or a span is
 *  left open. */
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

/** The unit of Markdown at `at` and the character it stands for: a backslash escape of ASCII
 *  punctuation, a numeric character reference, or one character as it is. */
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

/** The characters `markdown`'s units stand for: the same text whichever escapes it takes. */
function textOf(markdown: string): string {
  let text = "";
  for (let at = 0; at < markdown.length; ) {
    const unit = unitAt(markdown, at);
    text += unit.char;
    at += unit.length;
  }
  return text;
}

/** Where the units of `copy` from `at` that stand for `text` end, or undefined where they stand
 *  for other characters. */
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

/**
 * Whether `head`, the head's writing of a block cut at its span tags, writes the words of the span
 * whose opening tag is `head.tags[open]` in the bytes that `copy`, the head's writing of the block
 * with that span's own mark taken off, writes for them at the same place. Both are read from their
 * starts, stretch by stretch and tag by tag. A stretch inside the span, at any depth, must be
 * `copy`'s next bytes, but the one right before the span's closing tag may end in one backslash
 * more: the one writeSpanMark adds to a backslash that ends a span's words, so that it does not
 * escape the closing tag. Every span tag but the span's own two must be `copy`'s next bytes, since
 * `copy` writes every other span. A stretch outside the span saw the span's tag next to it where
 * `copy` has the span's words, so an escape that rests on the next character may differ: it must
 * stand for the same characters as `copy`'s next bytes. Where both readings of a stretch fit (a run
 * of backslashes), both are followed, and one must read all of `copy`.
 */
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
    // The tag after this stretch: the span's own, which `copy` does not write, or another span's.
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

/**
 * Whether a closing tag in `markdown` stands right after an odd run of backslashes: the last of
 * them escapes the tag's `<`, so a reader reads no tag there. writeSpanMark writes a backslash that
 * ends a span's words as two so that no closing tag is escaped.
 */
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

/** The cells of a line written as a table row: the bytes before its first `|` (the markers of the
 *  quotes and list items around the table), and the bytes between each two pipes; undefined where
 *  the line does not end in the pipe after its last cell. A pipe escaped by a backslash, as the
 *  writer escapes one inside a cell, or inside a span tag separates no cells. */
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

/** A table column's alignment, as its delimiter cell's colons give it. */
type Alignment = { left: boolean; right: boolean };

/** `cell`'s written words: the cell without the space each side and the spaces that pad it to its
 *  column's width, which stand after the words, before them in a right-aligned column and around
 *  them in a centred one. Spaces of the words' own at that edge go with them, as a GFM reader drops
 *  them from the cell too. */
function cellWords(cell: string, { left, right }: Alignment): string {
  const inner = cell.slice(1, -1);
  if (!right) return inner.replace(/ +$/, "");
  return left ? inner.replace(/^ +| +$/g, "") : inner.replace(/^ +/, "");
}

/**
 * The rows of a table whose cells' written words are `rows`, header first, as markdown-table writes
 * them with the settings mdast-util-gfm-table passes it when `tablePipeAlign`, `tableCellPadding`
 * and `stringLength` are left unset, as the Proof editor leaves them: the header row, then the
 * delimiter row, then the others. Every cell of a column, the delimiter cell included, is padded to
 * the column's widest cell, measured in UTF-16 units: after the words, before them where the column
 * is right-aligned, and around them where it is centred, the odd space before. The delimiter cell
 * holds its alignment's colons around as many dashes as fill that width, and at least one.
 */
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

/** A table or setext heading of a writing: its lines as written, and whether the bytes the writer
 *  sizes by the written width of its words are exactly that width. */
type Sized = { text: string; fits: boolean };

// A blank line, inside the quotes around it too; the start of a list item.
const blank = /^[ >]*$/;
const listItemStart = /^(?:[*+-]|\d{1,9}[.)])(?: |$)/;

/**
 * The tables and setext headings of `markdown` (Sized), and `markdown` with the bytes the writer
 * sizes from the written width of their words left out: each table cell as its words with one
 * space each side, each delimiter cell as one dash between its alignment's colons, and each setext
 * underline as one `=` or `-`.
 *
 * A table is a delimiter row (its cells `-` runs, each with a colon or none at either end, written
 * with a space each side) under a header row of as many cells, and every row after it of as many
 * cells behind the same markers; it fits when its rows are alignedTable's for its cells' words. A
 * setext underline is a run of `=` or of `-` right under a line behind the same markers that is not
 * blank and starts no list item (an empty item `-` under another item is no underline); it fits
 * when it is as long as that line, the heading's last, without the markers. The heading's lines run
 * up from it to the first blank line.
 */
function sizedByWidth(markdown: string): { rest: string; sized: Sized[] } {
  const lines = markdown.split("\n");
  const rest = [...lines];
  const sized: Sized[] = [];
  // The first line after the last table found: a table's rows are no heading's lines.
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

const isList = (node: DocumentJSON | undefined) =>
  node?.type === "bullet_list" || node?.type === "ordered_list";

/** `node` holding `content`, and no content at all where that is empty, as Node.toJSON writes a
 *  node with no children. */
function withContent(node: DocumentJSON, content: readonly DocumentJSON[]): DocumentJSON {
  const { content: _, ...rest } = node;
  return content.length > 0 ? { ...rest, content } : rest;
}

/** `node` with `rewrite` made of each node in it, each node's children before it; `quoted` is
 *  whether a quote stands around the node. */
function rewriteTree(
  node: DocumentJSON,
  rewrite: (node: DocumentJSON, quoted: boolean) => DocumentJSON,
  quoted = false
): DocumentJSON {
  const inner = quoted || node.type === "blockquote";
  const content = node.content?.map((child) => rewriteTree(child, rewrite, inner));
  return rewrite(content === undefined ? node : { ...node, content }, quoted);
}

/** Whether `block` ends in a paragraph that holds something, directly or in a quote or a list it
 *  ends in, which a line of text right after it would continue: blockEndsInParagraph in Go's
 *  render_list_spacing.go. */
function endsInParagraph(block: DocumentJSON | undefined): boolean {
  if (isList(block)) return endsInParagraph(block?.content?.at(-1)?.content?.at(-1));
  if (block?.type === "blockquote") {
    const last = block.content?.at(-1);
    return last?.type !== "footnote_definition" && endsInParagraph(last);
  }
  if (block?.type === "footnote_definition") return endsInParagraph(block.content?.at(-1));
  return block?.type === "paragraph" && Boolean(block.content?.length);
}

/** Whether list item `item` holds a block after a container: a table, or a quote, a list or a
 *  footnote definition that ends in a paragraph holding something, followed by another block.
 *  Where `quotedDefinitionKept`, Go's copy inside a quote, a definition is no such container. */
function holdsBlockAfterContainer(item: DocumentJSON, quotedDefinitionKept = false): boolean {
  const blocks = item.content ?? [];
  return blocks.some(
    (block, index) =>
      index < blocks.length - 1 &&
      (block.type === "table" ||
        (block.type === "footnote_definition" && !quotedDefinitionKept && endsInParagraph(block)) ||
        ((block.type === "blockquote" || isList(block)) && endsInParagraph(block)))
  );
}

/** Whether `block` is a list whose last item holds only an empty paragraph: endsInEmptyItem in Go's
 *  render_list_spacing.go. */
function endsInEmptyItem(block: DocumentJSON): boolean {
  const last = isList(block) ? block.content?.at(-1)?.content : undefined;
  return last?.length === 1 && last[0]?.type === "paragraph" && !last[0].content?.length;
}

const trailingLineFeed = /\n\s*$/u;

/** Whether `node` carries a mark of `mark`'s type and attributes. */
const carriesMark = (node: DocumentJSON, mark: DocumentMarkJSON) =>
  node.marks?.some(
    (candidate) =>
      candidate.type === mark.type && JSON.stringify(candidate.attrs) === JSON.stringify(mark.attrs)
  );

/** The first and last nodes of `mark`'s run around `children[index]`, including nested marks. */
function markRunAt(
  children: readonly DocumentJSON[],
  index: number,
  mark: DocumentMarkJSON
): { first: number; last: number } {
  let first = index;
  while (first > 0 && carriesMark(children[first - 1], mark)) first--;
  let last = index;
  while (last < children.length - 1 && carriesMark(children[last + 1], mark)) last++;
  return { first, last };
}

/** Neutralize space-only texts in a paragraph or heading: a whole mark's run, a run's first or
 *  last node beside a node carrying a mark it lacks, a textblock's edge or after a hard break, or
 *  a task's entire first paragraph. Runs include adjacent nodes with nested marks. A space
 *  between words inside all its marks' runs is not at a run edge and stays unchanged. */
function neutralizeSpaces(node: DocumentJSON, found: Set<Shape>, taskWords = false): DocumentJSON {
  const children = node.content;
  if (!children) return node;
  const textblock = node.type === "paragraph" || node.type === "heading";
  const task = node.type === "list_item" && typeof node.attrs?.checked === "boolean";
  const spaceOnly = (child: DocumentJSON) =>
    child.type === "text" && /^[ \t]+$/.test(child.text ?? "");
  const wholeTaskText = taskWords && children.every(spaceOnly);
  const content = children.map((child, index) => {
    if (textblock && spaceOnly(child)) {
      const marks = child.marks ?? [];
      const runs = marks.map((mark) => markRunAt(children, index, mark));
      const wholeMark = runs.some(({ first, last }) =>
        children.slice(first, last + 1).every(spaceOnly)
      );
      const besideAnotherMark =
        runs.some(({ first, last }) => first === index || last === index) &&
        [children[index - 1], children[index + 1]].some((beside) =>
          beside?.marks?.some((mark) => !carriesMark(child, mark))
        );
      if (
        wholeMark ||
        besideAnotherMark ||
        wholeTaskText ||
        index === 0 ||
        index === children.length - 1 ||
        children[index - 1].type === "hardbreak"
      ) {
        found.add("space-only-text");
        return { ...child, text: "neutral" };
      }
    }
    return neutralizeSpaces(child, found, task && index === 0);
  });
  return { ...node, content };
}

/** `node` with each line of only spaces or tabs taken out of the text of each code block that
 *  stands in a footnote definition with no quote between them, the shape code-in-definition, which
 *  is added to `found` where such a line stands. `inDefinition` is whether such a definition stands
 *  around `node`. */
function withoutCodeInDefinitionLines(
  node: DocumentJSON,
  found: Set<Shape>,
  inDefinition = false
): DocumentJSON {
  if (node.type === "code_block") {
    const lines = (node.content?.[0]?.text ?? "").split("\n");
    const spacesOnly = (line: string) => /^[ \t]+$/.test(line);
    if (!inDefinition || !lines.some(spacesOnly)) return node;
    found.add("code-in-definition");
    const text = lines.filter((line) => !spacesOnly(line)).join("\n");
    return withContent(node, text === "" ? [] : [{ ...node.content?.[0], type: "text", text }]);
  }
  if (!node.content) return node;
  const inner = node.type === "footnote_definition" || (inDefinition && node.type !== "blockquote");
  return {
    ...node,
    content: node.content.map((child) => withoutCodeInDefinitionLines(child, found, inner)),
  };
}

/**
 * `doc` with every shape taken out, and the shapes it holds, in their order. The head may change
 * how the shapes are written, so the rest of the document, written in this copy, must not change:
 * a block whose copy changes is of no shapes' class, though it holds a shape. In `go`'s copy,
 * code-in-definition is neither taken out nor held, and neither is a definition's blank line
 * inside a quote.
 */
function withoutShapes(
  doc: DocumentJSON,
  { go }: { go: boolean }
): { doc: DocumentJSON; shapes: Shape[] } {
  const held = new Set<Shape>();
  let neutral = neutralizeSpaces(doc, held);
  if (!go) neutral = withoutCodeInDefinitionLines(neutral, held);
  // End breaks and quote lines can expose another final break or quote line.
  neutral = rewriteTree(neutral, (node, quoted) => {
    const textblock = node.type === "paragraph" || node.type === "heading";
    const original = node.content ?? [];
    let content = original;
    for (;;) {
      const last = content.at(-1);
      if (textblock && last?.type === "hardbreak") {
        held.add("end-break");
        content = content.slice(0, -1);
      } else if (
        quoted &&
        textblock &&
        last?.type === "text" &&
        trailingLineFeed.test(last.text ?? "")
      ) {
        held.add("quote-line");
        const text = (last.text ?? "").replace(trailingLineFeed, "");
        content = text === "" ? content.slice(0, -1) : [...content.slice(0, -1), { ...last, text }];
      } else break;
    }
    return content === original ? node : withContent(node, content);
  });
  neutral = rewriteTree(neutral, (node) => {
    const [first, ...blocks] = node.content ?? [];
    if (
      node.type !== "list_item" ||
      first?.type !== "paragraph" ||
      first.content?.length ||
      blocks.length === 0
    )
      return node;
    held.add("empty-first-paragraph");
    const words = { ...first, content: [{ type: "text", text: "neutral" }] };
    return { ...node, content: [words, ...blocks] };
  });
  // Each empty item that ends a list before another block of its item is given the word too, so
  // that its list ends in a paragraph holding something, which the next pass takes.
  neutral = rewriteTree(neutral, (node) => {
    const blocks = node.content ?? [];
    const endsBeforeBlock = (block: DocumentJSON, index: number) =>
      index < blocks.length - 1 && endsInEmptyItem(block);
    if (node.type !== "list_item" || !blocks.some(endsBeforeBlock)) return node;
    held.add("block-after-empty-item");
    const content = blocks.map((list, index) => {
      if (!endsBeforeBlock(list, index)) return list;
      const items = list.content ?? [];
      const empty = items.slice(-1).map((item) => ({
        ...item,
        content: item.content?.map((paragraph) => ({
          ...paragraph,
          content: [{ type: "text", text: "neutral" }],
        })),
      }));
      return { ...list, content: [...items.slice(0, -1), ...empty] };
    });
    return { ...node, content };
  });
  // Each item that holds a block after a container is made spread at the list that holds it, so
  // that the list is made spread too.
  neutral = rewriteTree(neutral, (node, quoted) => {
    const holds = (item: DocumentJSON) => holdsBlockAfterContainer(item, go && quoted);
    if (!isList(node) || !node.content?.some(holds)) return node;
    held.add("block-after-a-container");
    const content = node.content.map((item) =>
      holds(item) ? { ...item, attrs: { ...item.attrs, spread: true } } : item
    );
    return { ...node, attrs: { ...node.attrs, spread: true }, content };
  });
  return { doc: neutral, shapes: shapes.filter((shape) => held.has(shape)) };
}

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

/** A character past U+FFFF written as one character reference, decimal or hex, right after a
 *  delimiter run (`*`, `_` or `~`). */
const astralReferenceAfterRun = /(?<=[*_~])&#(?:[xX]([0-9a-fA-F]{1,6})|([0-9]{1,7}));/g;

/**
 * `rendering` with each astralReferenceAfterRun read as its character, for the comparison of a
 * block's copy without its shapes. The Go writer writes such a character as a reference beside a
 * run of touching marks that holds a text of spaces or tabs alone (closesBeforeAstralPunctuation,
 * hasSpaceOnlyDelimiter): R6's writing of it, which the head may change. The copy replaces that
 * text with `neutral` but keeps the character beside the run, where a writer can still write it as
 * a reference. Read as the character at base and head alike, it leaves every other byte of the
 * copy held to the base.
 */
function withAstralReferencesRead(rendering: Rendering): Rendering {
  if ("error" in rendering) return rendering;
  return {
    markdown: rendering.markdown.replace(astralReferenceAfterRun, (found, hex, decimal) => {
      const code = hex === undefined ? Number(decimal) : Number.parseInt(hex, 16);
      return code > 0xffff && code <= 0x10ffff ? String.fromCodePoint(code) : found;
    }),
  };
}

type SourceNode = {
  type: string;
  value?: string;
  children?: SourceNode[];
  position?: { start: { line: number; offset: number }; end: { line: number; offset: number } };
};

type ShapeCopy = {
  shapes: Shape[];
  base: Rendering;
  head: Rendering;
  doc: DocumentJSON;
  writer: Writer;
};

function sourceEndsInParagraph(node: SourceNode | undefined): boolean {
  if (node?.type === "list" || node?.type === "listItem" || node?.type === "footnoteDefinition")
    return sourceEndsInParagraph(node.children?.at(-1));
  if (node?.type === "blockquote") {
    const last = node.children?.at(-1);
    return last?.type !== "footnoteDefinition" && sourceEndsInParagraph(last);
  }
  return node?.type === "paragraph" && Boolean(node.children?.length);
}

// A definition can end on a following blank quote line, so separators use its last content line.
function sourceContentEndLine(node: SourceNode): number | undefined {
  const last = node.children?.at(-1);
  return last !== undefined &&
    ["list", "listItem", "blockquote", "footnoteDefinition"].includes(node.type)
    ? sourceContentEndLine(last)
    : node.position?.end.line;
}

function withoutContainerSeparators(markdown: string, source: SourceNode, go: boolean): string {
  const lines = markdown.split("\n");
  const omitted = new Set<number>();
  const visit = (node: SourceNode, quoted: boolean) => {
    const children = node.children ?? [];
    if (node.type === "listItem")
      for (let index = 1; index < children.length; index++) {
        const previous = children[index - 1];
        const before = sourceContentEndLine(previous);
        const after = children[index].position?.start.line;
        const container =
          previous.type === "table" ||
          ((previous.type === "list" ||
            previous.type === "blockquote" ||
            (previous.type === "footnoteDefinition" && !(go && quoted))) &&
            sourceEndsInParagraph(previous));
        if (
          container &&
          before !== undefined &&
          after === before + 2 &&
          /^[ \t]*(?:>[ \t]*)*$/.test(lines[before])
        )
          omitted.add(before);
      }
    for (const child of children) visit(child, quoted || node.type === "blockquote");
  };
  visit(source, false);
  return lines.filter((_, index) => !omitted.has(index)).join("\n");
}

function beforeDefinitions(source: SourceNode): (number | undefined)[] {
  const gaps: (number | undefined)[] = [];
  const visit = (node: SourceNode, parent?: SourceNode, previous?: SourceNode) => {
    if (node.type === "footnoteDefinition") {
      const before = previous?.position?.end.line;
      const after = node.position?.start.line;
      gaps.push(
        parent?.type === "listItem" &&
          previous?.type === "paragraph" &&
          before !== undefined &&
          after !== undefined
          ? after - before - 1
          : undefined
      );
    }
    node.children?.forEach((child, index) => {
      visit(child, node, node.children?.[index - 1]);
    });
  };
  visit(source);
  return gaps;
}

function originalShapeBytes(base: Rendering, head: Rendering, copy: ShapeCopy): boolean {
  if (!("markdown" in head)) return false;
  const definitions: boolean[] = [];
  const codes: string[] = [];
  const visit = (
    node: DocumentJSON,
    inDefinition = false,
    parent?: DocumentJSON,
    previous?: DocumentJSON
  ) => {
    // R4/R6 can change whether breaks-only or whitespace-only paragraphs occupy source lines.
    if (node.type === "footnote_definition")
      definitions.push(
        parent?.type === "list_item" &&
          previous?.type === "paragraph" &&
          Boolean(
            previous.content?.some(
              (child) =>
                child.type !== "hardbreak" && (child.type !== "text" || /\S/.test(child.text ?? ""))
            )
          )
      );
    if (
      inDefinition &&
      node.type === "code_block" &&
      node.content?.some((child) =>
        (child.text ?? "").split("\n").some((line) => /^[ \t]+$/.test(line))
      )
    )
      codes.push(node.content.map((child) => child.text ?? "").join(""));
    const inner =
      node.type === "footnote_definition" || (inDefinition && node.type !== "blockquote");
    node.content?.forEach((child, index) => {
      visit(child, inner, node, node.content?.[index - 1]);
    });
  };
  visit(copy.doc);
  if (!definitions.length && !codes.length) return true;
  const after = proof.head.source(head.markdown);
  const before = "markdown" in base ? proof.head.source(base.markdown) : undefined;
  if (copy.shapes.includes("code-in-definition")) {
    const readCodes = (source: SourceNode): SourceNode[] => {
      const found: SourceNode[] = [];
      const visitCode = (node: SourceNode, inDefinition = false) => {
        if (
          inDefinition &&
          node.type === "code" &&
          (node.value ?? "").split("\n").some((line) => /^[ \t]+$/.test(line))
        )
          found.push(node);
        const inner =
          node.type === "footnoteDefinition" || (inDefinition && node.type !== "blockquote");
        node.children?.forEach((child) => {
          visitCode(child, inner);
        });
      };
      visitCode(source);
      return found;
    };
    const writtenCodes = readCodes(after);
    const oldCodes = before === undefined ? undefined : readCodes(before);
    const rawLines = (markdown: string, node: SourceNode) =>
      node.position === undefined
        ? []
        : markdown.slice(node.position.start.offset, node.position.end.offset).split("\n");
    if (
      codes.length !== writtenCodes.length ||
      (oldCodes !== undefined && codes.length !== oldCodes.length) ||
      codes.some((text, index) => {
        const written = (writtenCodes[index].value ?? "").split("\n");
        const lines = text.split("\n");
        if ("markdown" in base && oldCodes !== undefined) {
          const was = rawLines(base.markdown, oldCodes[index]);
          const now = rawLines(head.markdown, writtenCodes[index]);
          const fence = /^[ \t]*(?:`{3,}|~{3,})/.test(now[0] ?? "") ? 1 : 0;
          if (
            was.length !== now.length ||
            was.some((line, at) =>
              /^[ \t]+$/.test(lines[at - fence] ?? "")
                ? !/^[ \t]*(?:>[ \t]*)*$/.test(line) || !/^[ \t]*(?:>[ \t]*)*$/.test(now[at])
                : line !== now[at]
            )
          )
            return true;
        }
        return (
          lines.length !== written.length ||
          lines.some((line, at) =>
            /^[ \t]+$/.test(line) ? !/^[ \t]*$/.test(written[at]) : line !== written[at]
          )
        );
      })
    )
      return false;
  }
  if (
    !("markdown" in base) ||
    before === undefined ||
    !copy.shapes.includes("block-after-a-container")
  )
    return true;
  if (definitions.some(Boolean)) {
    const was = beforeDefinitions(before);
    const now = beforeDefinitions(after);
    if (definitions.some((words, index) => words && was[index] !== now[index])) return false;
  }
  // Spreading a comparison copy also changes unrelated gaps in its item. Only the original
  // container/following-block separator may differ when R5 is the block's sole shape.
  return (
    copy.shapes.length !== 1 ||
    withoutContainerSeparators(base.markdown, before, copy.writer === "go") ===
      withoutContainerSeparators(head.markdown, after, copy.writer === "go")
  );
}

/** The writings of a block's neutralized copy, and the head's writings of its copies each without
 *  one span mark (withoutEachSpanMark), where it holds a span mark. */
type SpanCopies = { neutral: { base: Rendering; head: Rendering }; ownMarkOff: Rendering[] };

/**
 * Whether a writing that differs between base and head is span-content, given, where the block
 * holds a span mark, its span copies, and `spansIn`, which answers whether the head's reader reads
 * each span of the block over the words it covers in the block (spansKept). ownInside allows one
 * more backslash before a span's closing tag and escapesAClosingTag refuses an odd run there, so
 * that backslash must stand exactly where the copy's words end in an odd run before that tag.
 */
function isSpanContent(
  base: Rendering,
  head: Rendering,
  copies: SpanCopies | undefined,
  spansIn: (markdown: string) => boolean
): boolean {
  if (copies === undefined) return false;
  const { neutral } = copies;
  if (show(neutral.base) !== show(neutral.head)) return false;
  if (!("markdown" in base && "markdown" in head && "markdown" in neutral.head)) return false;
  if (escapesAClosingTag(head.markdown)) return false;
  // Each table and setext heading the head writes otherwise is at the head's written width, and
  // the bytes so sized are left out of what follows.
  const was = sizedByWidth(base.markdown);
  const is = sizedByWidth(head.markdown);
  if (was.sized.length !== is.sized.length) return false;
  if (is.sized.some(({ text, fits }, index) => !fits && text !== was.sized[index].text)) {
    return false;
  }
  const before = cutAtSpanTags(was.rest);
  const after = cutAtSpanTags(is.rest);
  if (before === undefined || after === undefined) return false;
  if (JSON.stringify(before.tags) !== JSON.stringify(after.tags)) return false;
  // Outside every span: the base's bytes, the text right before a span included.
  const outsideChanged = after.stretches.some(
    (stretch, index) => after.depths[index] === 0 && stretch !== before.stretches[index]
  );
  if (outsideChanged) return false;
  const ownMarkOff = copies.ownMarkOff.flatMap((copy) =>
    "markdown" in copy ? [sizedByWidth(copy.markdown).rest] : []
  );
  const eachSpanOwn = after.tags.every(
    (tag, open) => tag === closingTag || ownMarkOff.some((copy) => ownInside(after, open, copy))
  );
  return eachSpanOwn && spansIn(head.markdown);
}

/**
 * Whether a writing that differs between base and head changes nothing but whitespace that
 * Milkdown moves out of a mark that holds words, given each such run of a mark with the head's
 * writing of the block's copy without it (movedEdgeSpaces), and writes that whitespace in the
 * bytes the head writes for it in that copy. The moved whitespace of a run stands where the head's
 * writing and the copy's part: the whitespace moved from the mark's start ends where the two first
 * differ, at the mark's opening, and the whitespace moved from its end starts where the two last
 * differ, after the mark's closing. So its bytes there are the copy's, and they must stand for that
 * whitespace (pastText). Every other byte of the head's writing must be the base's, and the base's
 * bytes in place of each moved run must stand for the same characters. A space between words
 * inside a mark stands at no such place, so a change to its bytes leaves the block other.
 */
function isMovedEdgeSpace(
  base: Rendering,
  head: Rendering,
  moved: MovedSpaces<Rendering>[]
): boolean {
  if (!("markdown" in base && "markdown" in head)) return false;
  const was = base.markdown;
  const is = head.markdown;
  // Where each moved run's bytes start in the head's writing, and where they end.
  const runs = new Map<number, number>();
  for (const { leading, trailing, copy } of moved) {
    if (!("markdown" in copy)) continue;
    const without = copy.markdown;
    if (leading !== "") {
      let end = 0;
      while (end < is.length && is[end] === without[end]) end++;
      // A character is written as itself or as a character reference of at most 10 bytes.
      for (let start = end - 1; start >= Math.max(0, end - 10 * leading.length); start--) {
        if (pastText(is, start, leading) === end) {
          runs.set(start, end);
          break;
        }
      }
    }
    if (trailing !== "") {
      let kept = 0;
      while (kept < is.length && is[is.length - 1 - kept] === without[without.length - 1 - kept])
        kept++;
      const end = pastText(is, is.length - kept, trailing);
      if (end !== undefined) runs.set(is.length - kept, end);
    }
  }
  let at = 0;
  let from = 0;
  for (const [start, end] of [...runs].sort(([left], [right]) => left - right)) {
    const same = start - from;
    if (same < 0 || was.slice(at, at + same) !== is.slice(from, start)) return false;
    const past = pastText(was, at + same, textOf(is.slice(start, end)));
    if (past === undefined) return false;
    at = past;
    from = end;
  }
  return was.slice(at) === is.slice(from);
}

/**
 * The class of a writing that differs between base and head: span-content where isSpanContent
 * holds; else, where the block holds a shape, given its shapes and the writings of its copy
 * without them (withoutShapes), the names of those shapes joined with "+" when the head writes
 * Markdown for the block and for that copy and the copy is written alike at base and head, read
 * with withAstralReferencesRead where the block holds space-only-text, R6's shape, a base refusal
 * the head writes included; else moved-edge-space where isMovedEdgeSpace holds, given each run of a
 * mark that Milkdown moves whitespace out of with the head's writing of its copy
 * (movedEdgeSpaces); else other.
 */
function classify(
  base: Rendering,
  head: Rendering,
  spanCopies: SpanCopies | undefined,
  spansIn: (markdown: string) => boolean,
  shapeCopy: ShapeCopy | undefined,
  movedSpaces: MovedSpaces<Rendering>[]
): string {
  if (isSpanContent(base, head, spanCopies, spansIn)) return "span-content";
  // R6's writing of a character past U+FFFF beside a space-only text stays in a block's copy only
  // where the block holds that shape.
  const read = (rendering: Rendering) =>
    shapeCopy?.shapes.includes("space-only-text") ? withAstralReferencesRead(rendering) : rendering;
  if (
    shapeCopy !== undefined &&
    "markdown" in head &&
    "markdown" in shapeCopy.head &&
    originalShapeBytes(base, head, shapeCopy) &&
    show(read(shapeCopy.base)) === show(read(shapeCopy.head))
  )
    return shapeCopy.shapes.join("+");
  if (isMovedEdgeSpace(base, head, movedSpaces)) return "moved-edge-space";
  return "other";
}

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, with its KeyboardEvent: the editor draws from
// `globalThis.document`, and its task and link keydown handlers ask whether an event is a
// `KeyboardEvent`.
const window = new Window();
Object.assign(globalThis, {
  document: window.document,
  window,
  KeyboardEvent: window.KeyboardEvent,
});
const proof = {
  base: await proofWriters(checkouts.base, window),
  head: await proofWriters(checkouts.head, window),
};

type Fixture = { name: string; pm_json: DocumentJSON };
/** The entries of the fixture file `path`: a list of them, or an object whose
 *  `comparisonFixtures` is one. */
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
const fixtures = values.fixtures
  ? readFixtures(resolve(values.fixtures))
  : [
      ...readFixtures(pmdocPath(checkouts.head, "testdata", "fixtures.json")),
      ...(values["read-back"]
        ? []
        : readFixtures(pmdocPath(checkouts.head, "testdata", "span-escape.json"))),
    ];

// The read-back (--read-back): every fixture block whose writing by any writer, at the head or at
// --base, differs from that writer's writing at --before, read back from each writer's writing at
// the head by Go's Parse and ParseForWrite (read_back_blocks_test.go's TestReadBackBlocks, at the
// head alone) and by the head's engine, and held to the block's authored tree, or to the tree or
// the unasserted path testdata/changed-blocks.json gives it. The file lists every selected block
// by fixture and block index, with the writers whose writing changed.
type Reader = "parse" | "parseForWrite" | "engine";
type Reading = { tree: DocumentJSON } | { error: string };
/** One entry of testdata/changed-blocks.json. `expected` holds a cell to a tree built from the
 *  block's authored tree with the allowance of a record input of the same shape applied; an
 *  `unasserted` path and an `exempt` path leave that subtree out of the comparison, of the reading
 *  and of the expected tree alike, the first under a record input's allowance and the second under
 *  a decision that placed the path outside this issue, whose result is reported but fails nothing.
 *  A path counts children from 0 from the fixture's own document. */
type ChangedBlock = {
  fixture: string;
  block: number;
  writers: Writer[];
  expected?: { writer: Writer; reader: Reader; record: string; tree: DocumentJSON }[];
  unasserted?: { writer: Writer; reader: Reader; record: string; path: string }[];
  exempt?: { writer: Writer; path: string; decision: string }[];
};

/** Written semantic attributes follow the typed-block manifest's InMarkdown rule and each
 *  mark's Markdown runner. Block identity, stored delimiters and the contract's list spread
 *  allowance do not describe the authored words. */
type ComparedNode = {
  type: string;
  text?: string;
  attrs: Record<string, unknown>;
  marks: string[];
  content: ComparedNode[];
};
const comparedAttrs: Record<string, readonly string[]> = {
  list_item: ["checked"],
  ordered_list: ["order"],
  code_block: ["language"],
  heading: ["level"],
  image: ["src", "alt", "title"],
  table_cell: ["alignment"],
  table_header: ["alignment"],
  footnote_definition: ["label"],
  footnote_reference: ["label"],
  html: ["value"],
};
const comparedMarkAttrs: Record<string, readonly string[]> = {
  link: ["href", "title"],
  proofAuthored: ["id", "by"],
  proofComment: ["id", "by"],
  proofFlagged: ["id", "by"],
  proofApproved: ["id", "by"],
  proofSuggestion: ["id", "by", "kind"],
  dispatchAsk: ["id", "by"],
};
function compared(node: Live.ProseMirrorNode, inCode = false): ComparedNode {
  const attrs = Object.fromEntries(
    (proof.head.writtenAttrs.get(node.type.name) ?? comparedAttrs[node.type.name] ?? [])
      .map((name) => [name, node.attrs[name]])
      .filter(([, value]) => value !== undefined && value !== null)
  );
  const content: ComparedNode[] = [];
  node.forEach((child) => {
    const next = compared(child, inCode || node.type.name === "code_block");
    const last = content.at(-1);
    if (
      next.text !== undefined &&
      last?.text !== undefined &&
      JSON.stringify(next.marks) === JSON.stringify(last.marks)
    )
      last.text += next.text;
    else content.push(next);
  });
  return {
    type: node.type.name,
    ...(node.text === undefined ? {} : { text: node.text }),
    attrs,
    marks: node.marks.map((mark) =>
      JSON.stringify([
        mark.type.name,
        inCode && mark.type.name.startsWith("proof")
          ? mark.attrs
          : Object.fromEntries(
              (comparedMarkAttrs[mark.type.name] ?? [])
                .map((name) => [name, mark.attrs[name]])
                .filter(([, value]) => value !== undefined && value !== null)
            ),
      ])
    ),
    content,
  };
}

/** `tree` with the subtree at `path`, counted from the block's own document, replaced by a mark
 *  that takes part in no comparison; `undefined` where `tree` holds no node there. */
function withoutSubtree(tree: ComparedNode, path: number[]): ComparedNode | undefined {
  if (path.length === 0) return { type: "unasserted", attrs: {}, marks: [], content: [] };
  const [index, ...rest] = path;
  const child = tree.content[index];
  const cut = child === undefined ? undefined : withoutSubtree(child, rest);
  if (cut === undefined) return undefined;
  return { ...tree, content: tree.content.map((each, at) => (at === index ? cut : each)) };
}
const subtreeAt = (tree: ComparedNode, path: number[]): ComparedNode | undefined =>
  path.reduce<ComparedNode | undefined>((node, index) => node?.content[index], tree);

async function readBack(): Promise<number> {
  const before = resolve(values.before as string);
  const sides = { before: await proofWriters(before, window), base: proof.base, head: proof.head };
  const blocks = fixtures.flatMap(({ name, pm_json }) =>
    (pm_json.content ?? []).map((block, index) => ({
      fixture: name,
      block: index,
      doc: { type: "doc", content: [block] } as DocumentJSON,
    }))
  );
  const docs = blocks.map(({ doc }) => doc);
  const written = {} as Record<Writer, Record<keyof typeof sides, Rendering[]>>;
  for (const writer of writers) {
    written[writer] = {} as Record<keyof typeof sides, Rendering[]>;
    for (const [side, checkout] of [
      ["before", before],
      ["base", checkouts.base],
      ["head", checkouts.head],
    ] as const) {
      const started = performance.now();
      written[writer][side] =
        writer === "go" ? await renderWithGo(checkout, docs) : await sides[side][writer](docs);
      console.error(
        `read-back ${writer} ${side}: ${docs.length} blocks in ${((performance.now() - started) / 1000).toFixed(1)} s`
      );
    }
  }
  const changers = blocks.map((_, index) =>
    writers.filter((writer) => {
      const { before: old, base, head } = written[writer];
      return show(old[index]) !== show(base[index]) || show(old[index]) !== show(head[index]);
    })
  );
  const listedFile = join(import.meta.dir, "..", "testdata", "changed-blocks.json");
  const listed: ChangedBlock[] = JSON.parse(readFileSync(listedFile, "utf8"));
  const listing = new Map(listed.map((entry) => [`${entry.fixture} block ${entry.block}`, entry]));
  const failures: string[] = [];
  const read = blocks.flatMap((block, index) => {
    const name = `${block.fixture} block ${block.block}`;
    const entry = listing.get(name);
    if (changers[index].length === 0 && entry === undefined) return [];
    if (!values["skip-list-check"] && `${changers[index]}` !== `${entry?.writers ?? []}`)
      failures.push(
        `misread: ${name}: the rule selects it for writers [${changers[index]}], ${listedFile} lists [${entry?.writers ?? []}]`
      );
    return writers.map((writer) => ({ ...block, name, writer, entry }));
  });
  const inScope = new Set(fixtures.map(({ name }) => name));
  for (const entry of listed) {
    if (
      (values.fixtures === undefined || inScope.has(entry.fixture)) &&
      !blocks.some((block) => block.fixture === entry.fixture && block.block === entry.block) &&
      !values["skip-list-check"]
    )
      failures.push(`misread: listed block does not exist: ${entry.fixture} block ${entry.block}`);
  }
  if (listing.size !== listed.length) failures.push("misread: duplicate changed-blocks.json entry");
  // References can depend on definitions in other blocks. Selection uses standalone writings,
  // but a reading needs the authored document's context.
  const wantedFixtures = new Set(read.map((cell) => cell.fixture));
  const wholeFixtures = fixtures.filter(({ name }) => wantedFixtures.has(name));
  const whole: { fixture: string; writer: Writer; rendering: Rendering }[] = [];
  for (const writer of writers) {
    const docs = wholeFixtures.map(({ pm_json }) => pm_json);
    const renderings =
      writer === "go" ? await renderWithGo(checkouts.head, docs) : await proof.head[writer](docs);
    whole.push(
      ...wholeFixtures.map(({ name }, index) => ({
        fixture: name,
        writer,
        rendering: renderings[index],
      }))
    );
  }
  const readable = whole.filter(
    (cell): cell is typeof cell & { rendering: { markdown: string } } =>
      "markdown" in cell.rendering
  );
  const markdowns = readable.map(({ rendering }) => rendering.markdown);
  const go = await runGoCompanion<Record<"parse" | "parseForWrite", Reading>>(
    checkouts.head,
    "read_back_blocks_test.go",
    "TestReadBackBlocks",
    "PMDOC_READ_BACK_BLOCKS",
    markdowns
  );
  const fixtureReadings = new Map<
    string,
    {
      markdown: string;
      readings: Record<Reader, Reading>;
    }
  >();
  for (const cell of whole) {
    if ("error" in cell.rendering)
      failures.push(
        `misread: ${cell.fixture} ${cell.writer} refuses the whole fixture: ${cell.rendering.error}`
      );
  }
  for (const [index, cell] of readable.entries()) {
    const { markdown } = cell.rendering;
    let engine: Reading;
    try {
      engine = { tree: proof.head.read(markdown) };
    } catch (error) {
      engine = { error: String(error) };
    }
    fixtureReadings.set(`${cell.fixture}\0${cell.writer}`, {
      markdown,
      readings: { ...go[index], engine },
    });
  }
  const results: {
    fixture: string;
    block: number;
    writer: Writer;
    reader: Reader;
    markdown: string;
    reading: Reading;
  }[] = [];
  let passed = 0;
  for (const cell of read) {
    const fixture = fixtureReadings.get(`${cell.fixture}\0${cell.writer}`);
    if (fixture === undefined) continue;
    const { markdown, readings } = fixture;
    for (const reader of ["parse", "parseForWrite", "engine"] as const) {
      const where = `${cell.name} ${cell.writer} ${reader}`;
      const reading = readings[reader];
      results.push({
        fixture: cell.fixture,
        block: cell.block,
        writer: cell.writer,
        reader,
        markdown,
        reading,
      });
      if ("error" in reading) {
        failures.push(`misread: ${where} refuses ${JSON.stringify(markdown)}: ${reading.error}`);
        continue;
      }
      const allowance = cell.entry?.expected?.find(
        (each) => each.writer === cell.writer && each.reader === reader
      );
      let expected: ComparedNode | undefined = compared(
        proof.head.tree(allowance?.tree ?? cell.doc)
      ).content[0];
      let actual: ComparedNode | undefined = compared(proof.head.tree(reading.tree)).content[
        cell.block
      ];
      const cuts = [
        ...(cell.entry?.unasserted ?? []).filter(
          (each) => each.writer === cell.writer && each.reader === reader
        ),
        ...(cell.entry?.exempt ?? []).filter((each) => each.writer === cell.writer),
      ];
      for (const cut of cuts) {
        const [block, ...path] = cut.path.split(".").map(Number);
        if (block !== cell.block)
          throw new Error(`${listedFile}: ${cell.name} names path ${cut.path} of another block`);
        const at = path;
        if ("decision" in cut) {
          const authored =
            expected !== undefined &&
            actual !== undefined &&
            JSON.stringify(subtreeAt(expected, at)) === JSON.stringify(subtreeAt(actual, at));
          console.log(
            `exempt: ${where} at ${cut.path} (${cut.decision}) ${authored ? "reads as authored" : `reads as ${JSON.stringify(actual && subtreeAt(actual, at))}, authored ${JSON.stringify(expected && subtreeAt(expected, at))}`}`
          );
        }
        expected = expected && withoutSubtree(expected, at);
        actual = actual && withoutSubtree(actual, at);
      }
      if (expected !== undefined && JSON.stringify(actual) === JSON.stringify(expected)) {
        passed++;
        continue;
      }
      failures.push(
        `misread: ${where} reads ${JSON.stringify(markdown)} as ${JSON.stringify(actual)}, want ${JSON.stringify(expected)}${allowance ? ` (${allowance.record})` : ""}`
      );
    }
  }
  const selected = changers.filter((each) => each.length > 0).length;
  if (values["read-back-out"]) {
    writeFileSync(
      resolve(values["read-back-out"]),
      JSON.stringify(
        {
          selected: blocks.flatMap(({ fixture, block }, index) =>
            changers[index].length === 0 ? [] : [{ fixture, block, writers: changers[index] }]
          ),
          results,
          failures,
        },
        null,
        2
      ) + "\n"
    );
  }
  console.log(
    `\nread-back: ${selected} of ${blocks.length} blocks selected, ${read.length / writers.length} read, ${passed} readings as expected`
  );
  for (const failure of failures) console.log(`  ${failure}`);
  console.log(
    failures.length === 0
      ? "OK: every selected block reads back as expected"
      : `FAIL: ${failures.length}`
  );
  return failures.length === 0 ? 0 : 1;
}

if (values["read-back"]) {
  const status = await readBack();
  await window.happyDOM.close();
  process.exit(status);
}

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
  return withContent(node, node.content.filter((child) => child.text !== "X").map(emptied));
}

// Entries no Markdown reads back as, compared after the fixtures. The head's engine reads each
// `markdown` entry and makes its lists tight, and each text `X` is then taken out, so the task it
// opens is emptied, as when a person deletes a task's words: no Markdown reads an empty task back
// as a task before a block other than a paragraph. Each emptied task holds a code block, a quote
// or a footnote definition after its empty paragraph, first as a task list's second item and then
// as the first item of a sublist under words: an empty first paragraph, in a task. A `pm_json`
// entry is a tree as the record gives it, pushed as it stands, since `tight` would rewrite its
// spread: the engine's reading of each of six first writings of the browser grid, an emptied task
// before After, spread, under the names writers_keep_tree_test.go gives them; and the tree written
// as the first of those writings, a task whose first paragraph holds only a span's opening tag as
// an html node.
const emptiedTaskReading: DocumentJSON = {
  type: "doc",
  content: [
    {
      type: "bullet_list",
      attrs: { spread: false },
      content: [
        {
          type: "list_item",
          attrs: { label: "•", listType: "bullet", spread: true, checked: false },
          content: [
            { type: "paragraph", attrs: {} },
            { type: "paragraph", attrs: {}, content: [{ type: "text", text: "After" }] },
          ],
        },
      ],
    },
  ],
};
// R8's trees: a code block holding a line of only spaces and one of only a tab between lines of
// words, in a footnote definition at the top level, in a list item and in a quote, and in a list
// item inside a definition, under the names writers_keep_tree_test.go gives them.
const spacesAndTabCode: DocumentJSON = {
  type: "code_block",
  attrs: { language: null },
  content: [{ type: "text", text: "before\n  \nmiddle\n\t\nafter" }],
};
const referenceToNote: DocumentJSON = {
  type: "paragraph",
  content: [
    { type: "text", text: "Reference" },
    { type: "footnote_reference", attrs: { label: "note" } },
    { type: "text", text: "." },
  ],
};
const noteHolding = (block: DocumentJSON): DocumentJSON => ({
  type: "footnote_definition",
  attrs: { label: "note" },
  content: [{ type: "paragraph", content: [{ type: "text", text: "Definition." }] }, block],
});
const spreadItemHolding = (block: DocumentJSON): DocumentJSON => ({
  type: "bullet_list",
  attrs: { spread: false },
  content: [
    {
      type: "list_item",
      attrs: { label: "•", listType: "bullet", spread: true, checked: null },
      content: [{ type: "paragraph", content: [{ type: "text", text: "Item." }] }, block],
    },
  ],
});
const codeInDefinitionTrees: Fixture[] = (
  [
    ["in a footnote definition at the top level", noteHolding(spacesAndTabCode)],
    ["in a footnote definition in a list item", spreadItemHolding(noteHolding(spacesAndTabCode))],
    [
      "in a footnote definition in a quote",
      { type: "blockquote", content: [noteHolding(spacesAndTabCode)] },
    ],
    ["in a list item in a footnote definition", noteHolding(spreadItemHolding(spacesAndTabCode))],
  ] as const
).map(([where, block]) => ({
  name: `a code block holding lines of only spaces or tabs, ${where}`,
  pm_json: { type: "doc", content: [referenceToNote, block] },
}));
const unparsedFixtures: ({ name: string; markdown: string } | Fixture)[] = [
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
  ...[2646, 2682, 2718, 2754, 2790, 2862].map((row) => ({
    name: `the engine's reading of the first writing of browser grid row ${row}`,
    pm_json: emptiedTaskReading,
  })),
  {
    name: "a task whose first paragraph holds only a span's opening tag, before After (browser grid row 2646's first writing)",
    pm_json: {
      type: "doc",
      content: [
        {
          type: "bullet_list",
          attrs: { spread: false },
          content: [
            {
              type: "list_item",
              attrs: { label: "•", listType: "bullet", spread: true, checked: false },
              content: [
                {
                  type: "paragraph",
                  attrs: {},
                  content: [
                    {
                      type: "html",
                      attrs: { value: '<span data-proof="comment" data-id="c1" data-by="ai:x">' },
                    },
                  ],
                },
                { type: "paragraph", attrs: {}, content: [{ type: "text", text: "After" }] },
              ],
            },
          ],
        },
      ],
    },
  },
  ...codeInDefinitionTrees,
];
for (const entry of unparsedFixtures)
  fixtures.push(
    "pm_json" in entry
      ? entry
      : { name: entry.name, pm_json: emptied(tight(proof.head.read(entry.markdown))) }
  );

// The editor states, after them: each made once, in the head's live editor, and written by both
// checkouts' writers as its JSON stands.
const editing = performance.now();
for (const state of editorStates)
  fixtures.push({ name: state.name, pm_json: await proof.head.edited(state) });
console.error(
  `editor states: ${editorStates.length} made in ${((performance.now() - editing) / 1000).toFixed(1)} s`
);

// Every document written, in one list each writer takes whole: per entry its whole document, then
// each of its blocks alone, each followed by its copies without its shapes where it holds one
// (`shapeless`, by writer: Go's copy keeps code-in-definition, the browser writers' takes it out,
// so the two are one document where the block does not hold it); then the neutralized copy of each
// that holds a span mark (`neutral`); then each one's copies without one span mark (`ownMarkOff`),
// and each unit's copies without one mark that Milkdown moves whitespace out of (`movedSpaces`),
// which only the head writes. A document is listed once however many units or copies it is (an
// entry of one block is that block's document too), at the index where it was first listed. Every
// block of every entry is written, not only the blocks of an entry whose whole writing differs:
// the editor states take about 20 s to make, most of a run's time goes to the live editor (a fresh
// editor for each document), and each checkout's `go test` takes 1.5 to 3 s with its build cached
// (9 s without).
type Unit = {
  entry: string;
  block: number | "whole";
  doc: number;
  shapes: Record<Writer, Shape[]>;
  shapeless: Partial<Record<Writer, number>>;
  neutral?: number;
  ownMarkOff: number[];
  movedSpaces: MovedSpaces<number>[];
};
const documents: DocumentJSON[] = [];
const listedDocuments = new Map<string, number>();
/** The index of `doc` in `documents`, which it joins the first time it is listed. */
const listed = (doc: DocumentJSON) => {
  const key = JSON.stringify(doc);
  const index = listedDocuments.get(key) ?? documents.push(doc) - 1;
  listedDocuments.set(key, index);
  return index;
};
const units: Unit[] = fixtures.flatMap(({ name, pm_json }) =>
  [
    { block: "whole" as const, doc: pm_json },
    ...(pm_json.content ?? []).map((block, index) => ({
      block: index,
      doc: { type: "doc", content: [block] },
    })),
  ].map(({ block, doc }) => {
    const go = withoutShapes(doc, { go: true });
    const browsers = withoutShapes(doc, { go: false });
    const shapeless: Partial<Record<Writer, number>> = {};
    if (go.shapes.length > 0) shapeless.go = listed(go.doc);
    if (browsers.shapes.length > 0) shapeless.headless = shapeless.live = listed(browsers.doc);
    return {
      entry: name,
      block,
      doc: listed(doc),
      shapes: { go: go.shapes, headless: browsers.shapes, live: browsers.shapes },
      shapeless,
      ownMarkOff: [],
      movedSpaces: [],
    };
  })
);
const marked = units.filter((unit) => holdsSpanMark(documents[unit.doc]));
for (const unit of marked) unit.neutral = listed(neutralized(documents[unit.doc]));
// The documents both checkouts write.
const atBoth = documents.length;
for (const unit of marked) unit.ownMarkOff = withoutEachSpanMark(documents[unit.doc]).map(listed);
for (const unit of units) {
  unit.movedSpaces = movedEdgeSpaces(documents[unit.doc]).map(({ copy, ...edges }) => ({
    ...edges,
    copy: listed(copy),
  }));
}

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

// Each writer's count of the blocks in each class.
const counts = Object.fromEntries(writers.map((writer) => [writer, new Map<string, number>()]));
// Blocks a writer refuses at both checkouts alike: no difference, but nothing compared either.
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
const failures: string[] = [];
// Each class but other: each block it changes, with the writers that change it, in the order
// listed.
const changed = new Map<string, Map<string, Writer[]>>();
// Each writer's blocks are listed first, then its whole documents, as their units stand in order.
const blocksFirst = [...units].sort(
  (left, right) => Number(left.block === "whole") - Number(right.block === "whole")
);
for (const writer of writers) {
  const { base, head } = renderings[writer];
  for (const unit of blocksFirst) {
    const { doc, neutral } = unit;
    const shapeless = unit.shapeless[writer];
    if (show(base[doc]) === show(head[doc])) {
      if ("error" in base[doc] && unit.block !== "whole") refusedByBoth[writer]++;
      continue;
    }
    const kind = classify(
      base[doc],
      head[doc],
      neutral === undefined
        ? undefined
        : {
            neutral: { base: base[neutral], head: head[neutral] },
            ownMarkOff: unit.ownMarkOff.map((copy) => head[copy]),
          },
      (markdown) => {
        try {
          return spansKept(
            proof.head.charactersOf(documents[doc]),
            proof.head.charactersRead(markdown)
          );
        } catch {
          return false; // the head's reader refuses the head's writing
        }
      },
      shapeless === undefined
        ? undefined
        : {
            shapes: unit.shapes[writer],
            base: base[shapeless],
            head: head[shapeless],
            doc: documents[doc],
            writer,
          },
      unit.movedSpaces.map(({ copy, ...edges }) => ({ ...edges, copy: head[copy] }))
    );
    // A whole document is listed only when it fails: each of its blocks that changed is listed.
    if (unit.block === "whole" && kind !== "other") continue;
    counts[writer].set(kind, (counts[writer].get(kind) ?? 0) + 1);
    // A failing block shows its copies' writings too: where it holds a span mark, its neutralized
    // copy's at base and head, and the head's of each copy without one span mark, which the words
    // of a span are held to; where it holds a shape, its copy without its shapes' at base and head;
    // where it holds a mark that Milkdown moves whitespace out of, the head's of each copy without
    // one such mark, which that whitespace is held to.
    const spanCopiesWritten =
      neutral !== undefined && kind === "other"
        ? ` neutralized base ${show(base[neutral])} head ${show(head[neutral])} each without its own mark ${unit.ownMarkOff.map((copy) => show(head[copy])).join(" ")}`
        : "";
    const shapeCopyWritten =
      shapeless !== undefined && kind === "other"
        ? ` without its shapes base ${show(base[shapeless])} head ${show(head[shapeless])}`
        : "";
    const movedCopiesWritten =
      unit.movedSpaces.length > 0 && kind === "other"
        ? ` each without a mark it moves whitespace out of ${unit.movedSpaces.map(({ copy }) => show(head[copy])).join(" ")}`
        : "";
    const name = `${unit.entry} block ${unit.block}`;
    console.log(
      `${name} ${writer} ${kind} base ${show(base[doc])} head ${show(head[doc])}${spanCopiesWritten}${shapeCopyWritten}${movedCopiesWritten}`
    );
    if (kind === "other") failures.push(`${name} (${writer})`);
    else {
      const inClass = changed.get(kind) ?? new Map<string, Writer[]>();
      inClass.set(name, [...(inClass.get(name) ?? []), writer]);
      changed.set(kind, inClass);
    }
  }
}

/** A class's place in the order its shapes take in `shapes`, after the classes that name none of
 *  them, span-content and moved-edge-space, which keep the order they were first met in. */
const classOrder = (kind: string) =>
  kind
    .split("+")
    .map((shape) => shapes.indexOf(shape as Shape) + 1)
    .join(",");
const classes = [...changed.keys()].sort((left, right) =>
  classOrder(left).localeCompare(classOrder(right))
);
const blocks = units.filter((unit) => unit.block !== "whole");
const markedBlocks = blocks.filter((unit) => unit.neutral !== undefined);
const movingBlocks = blocks.filter((unit) => unit.movedSpaces.length > 0);
const holding = shapes.map(
  (shape) => `${shape} ${blocks.filter((unit) => unit.shapes.headless.includes(shape)).length}`
);
console.log(
  `\nsummary: ${blocks.length} blocks of ${fixtures.length} entries (${editorStates.length} of them editor states), ${markedBlocks.length} of the blocks holding ${spanMarked}, ${movingBlocks.length} holding ${spaceMoving}, and holding each shape: ${holding.join(", ")}`
);
console.log(`  base ${checkouts.base}\n  head ${checkouts.head}`);
for (const writer of writers) {
  const line = [...classes, "other"]
    .map((kind) => `${kind} ${counts[writer].get(kind) ?? 0}`)
    .join(", ");
  console.log(`  ${writer}: ${line}; refused at both: ${refusedByBoth[writer]}`);
}
if (failures.length > 0) {
  console.log(
    `\nFAIL: ${failures.length} changed other than by ${spanContentEdit}, or ${shapeEdit}, or by ${movedSpaceEdit}:`
  );
  for (const failure of failures) console.log(`  ${failure}`);
  process.exit(1);
}
console.log(
  `\nOK: every change is ${spanContentEdit}, or is ${shapeEdit}, or is ${movedSpaceEdit}. The blocks each class changes:`
);
for (const kind of classes) {
  const inClass = changed.get(kind) ?? new Map<string, Writer[]>();
  console.log(`  ${kind}: ${inClass.size} blocks`);
  for (const [name, changers] of inClass) console.log(`    ${name} (${changers.join(", ")})`);
}
process.exit(0);
