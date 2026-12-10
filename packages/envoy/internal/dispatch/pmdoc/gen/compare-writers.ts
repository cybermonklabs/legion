// compare-writers.ts - every pmdoc fixture written by each of this repository's Markdown writers
// at two checkouts, and each block whose writing changed between them, classified.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> [--fixtures <file>]
//
// Run it from pmdoc. Each checkout is the root of a checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH.
//
// What it compares. The fixtures are the head's testdata/fixtures.json and, after them, the
// `comparisonFixtures` of the head's testdata/span-escape.json: text under each mark the Proof
// editor writes as a span, holding each character its writer escapes; a link, a code span and a
// strong under each such mark, in forms the base writes otherwise inside a span than outside it;
// three controls: marked text that holds no such character, a code span under each mark, and an
// ask inside a comment; and marked text after text that ends in a character escaped only by the
// character after it (`AT&` before `T*`, `see p:` before `/Zed*`, `a <` before `b*`).
// --fixtures names one file to compare in their place: a list in fixtures.json's shape, or an
// object whose `comparisonFixtures` is one. Only each entry's name and pm_json are read. Each
// top-level block of each entry's pm_json is put in a document of its own, and each of those
// documents, and each entry's whole document, is written by three writers, once with the base
// checkout's code and once with the head's:
//   go        pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, which runs with
//             `go test` in the checkout's pmdoc;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
//
// How it classifies. The head may change how the words under a span mark are written, and make
// no other edit. The span marks are the six marks the Proof editor writes as a `<span>` around
// their words (SPAN_MARKS: Proof's authorship, flag, approval, comment and suggestion, and
// Dispatch's ask). The head writes those words, their text and each mark in them, in the bytes it
// writes them in at the same place without the mark, with one exception: a backslash that ends
// them, and so would escape the closing tag's `<`, is written as two (writeSpanMark,
// packages/proof-editor/src/proof-mark-writer.ts). Every byte outside the spans keeps the base's
// writing, the text right before a span included: that text sees the span's opening tag after it,
// not the span's words, so an escape that rests on the next character, as of `&` before `T`, may
// differ from the block's writing without the marks. A block whose writing differs between base
// and head is, for each writer:
//   span-content  when the block holds a span mark, on any node inside it, and these hold of the
//                 two writings cut at their span tags (cutAtSpanTags). Base and head write the
//                 same span tags in the same order, and the same bytes outside every span. Read
//                 beside the head's writing of a copy of the block with the span marks taken off
//                 (neutralized), each stretch inside a span is that copy's bytes at the same place,
//                 but that one right before a closing tag may end in one more backslash, and each
//                 stretch outside the spans stands for the same characters as that copy's bytes
//                 there, each unit read as the character it stands for (insideAsNeutral). The
//                 head's own reader reads each span of the head's writing over the characters the
//                 block's span mark covers, so no span, an inner one included, moved over other
//                 words, whatever bytes the words beside it take at the base (spansKept). No
//                 closing tag of the head's writing stands right after an odd run of backslashes,
//                 which escapes it (escapesAClosingTag); with insideAsNeutral, this puts the one
//                 more backslash exactly where the neutralized writing's words end in an odd run
//                 of backslashes before a closing tag and nowhere else, since one more where that
//                 run is even makes it odd. And base and head write the neutralized copy alike, so
//                 that the head changed nothing but the words inside the spans;
//   other         for anything else, which is what the comparison is there to catch: a change to
//                 a block that holds no span mark, a span tag added, dropped, changed or moved
//                 over other words (an ask inside a comment is written without a span of its own,
//                 at base and head alike), a byte outside the spans changed, a closing tag escaped
//                 by a backslash, a mark inside a span written in other bytes than outside one, an
//                 error at one side only.
// A block written alone does not show a writer's choice that rests on the block before it (the
// marker of a list after a list, the lines between two blocks), so each entry's whole document is
// compared too, by the same rules, through a neutralized copy of the whole document when it holds
// a span mark: a whole writing that fails them is listed as block "whole", class other.
//
// It prints one line per differing block, then a count per writer and class. When any block is
// other, it then lists each such block and exits 1. Otherwise its last lines list each entry and
// block whose writing changed as span-content, and it exits 0.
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
type Class = "span-content" | "other";
const writers: Writer[] = ["go", "headless", "live"];
const classes: Class[] = ["span-content", "other"];
/** The blocks whose writing the head may change, and the one change it may make to them, as the
 *  run's closing lines name them. */
const spanMarked = "a mark written as a span (Proof's five marks and Dispatch's ask)";
const spanContentEdit =
  "a rewrite of the words inside spans to the bytes the head writes for them in place without the span marks, but for one more backslash before each closing tag that an odd run of backslashes would otherwise escape, every byte outside the spans and every span tag as at the base";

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
 * The two Proof editor writers of one checkout. Its modules are imported by a path known only at
 * run time, so the imports cannot be static; the types are the head's.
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

/**
 * `node` with the span marks taken off each node that carries one, and every other mark kept. The
 * head writes the words of a span in the bytes it writes for this copy, which writes no span, and
 * may change nothing else, so this copy must be written alike at base and head.
 */
function neutralized(node: DocumentJSON): DocumentJSON {
  const { marks, content, ...rest } = node;
  const kept = marks?.filter((mark) => !SPAN_MARKS.has(mark.type)) ?? [];
  return {
    ...rest,
    ...(kept.length > 0 ? { marks: kept } : {}),
    ...(content === undefined ? {} : { content: content.map(neutralized) }),
  };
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

/** Where the units of `neutral` from `at` that stand for `text` end, or undefined where they stand
 *  for other characters. */
function pastText(neutral: string, at: number, text: string): number | undefined {
  let end = at;
  for (let read = 0; read < text.length; ) {
    if (end >= neutral.length) return undefined;
    const unit = unitAt(neutral, end);
    if (!text.startsWith(unit.char, read)) return undefined;
    read += unit.char.length;
    end += unit.length;
  }
  return end;
}

/**
 * Whether `head`, the head's writing of a block cut at its span tags, writes each span's words in
 * the bytes that `neutral`, the head's writing of the block's neutralized copy, writes for them at
 * the same place. Both are read from their starts, stretch by stretch. A stretch inside a span must
 * be `neutral`'s next bytes, but that one right before a closing tag may end in one backslash more:
 * the one writeSpanMark adds to a backslash that ends a span's words, so that it does not escape
 * the closing tag. A stretch outside every span holds the base's bytes, which saw a span tag next
 * to them where `neutral` has the span's words, so an escape that rests on the next character may
 * differ: it must stand for the same characters as `neutral`'s next bytes. Where both readings of a
 * stretch fit (a run of backslashes), both are followed, and one must read all of `neutral`.
 */
function insideAsNeutral(head: Cut, neutral: string): boolean {
  let reached = new Set([0]);
  head.stretches.forEach((stretch, index) => {
    const next = new Set<number>();
    for (const at of reached) {
      if (head.depths[index] === 0) {
        const end = pastText(neutral, at, textOf(stretch));
        if (end !== undefined) next.add(end);
        continue;
      }
      if (neutral.startsWith(stretch, at)) next.add(at + stretch.length);
      const shorter = stretch.slice(0, -1);
      if (
        head.tags[index] === closingTag &&
        stretch.endsWith("\\") &&
        neutral.startsWith(shorter, at)
      ) {
        next.add(at + shorter.length);
      }
    }
    reached = next;
  });
  return reached.has(neutral.length);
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

const show = (rendering: Rendering) =>
  "error" in rendering
    ? `error ${JSON.stringify(rendering.error)}`
    : JSON.stringify(rendering.markdown);

/**
 * The class of a writing that differs between base and head, given the writings of its
 * neutralized copy where it holds a span mark, and `spansIn`, which answers whether the head's
 * reader reads each span of the block over the words it covers in the block (spansKept).
 * insideAsNeutral allows one more backslash before each closing tag and escapesAClosingTag refuses
 * an odd run there, so that backslash must stand exactly where the neutralized writing's words end
 * in an odd run before a closing tag.
 */
function classify(
  base: Rendering,
  head: Rendering,
  neutral: { base: Rendering; head: Rendering } | undefined,
  spansIn: (markdown: string) => boolean
): Class {
  if (neutral === undefined || show(neutral.base) !== show(neutral.head)) return "other";
  const unmarked = neutral.head;
  if (!("markdown" in base && "markdown" in head && "markdown" in unmarked)) return "other";
  if (escapesAClosingTag(head.markdown)) return "other";
  const before = cutAtSpanTags(base.markdown);
  const after = cutAtSpanTags(head.markdown);
  if (before === undefined || after === undefined) return "other";
  if (JSON.stringify(before.tags) !== JSON.stringify(after.tags)) return "other";
  // Outside every span: the base's bytes, the text right before a span included.
  const outsideChanged = after.stretches.some(
    (stretch, index) => after.depths[index] === 0 && stretch !== before.stretches[index]
  );
  if (outsideChanged) return "other";
  return insideAsNeutral(after, unmarked.markdown) && spansIn(head.markdown)
    ? "span-content"
    : "other";
}

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, because the editor draws from `globalThis.document`.
const window = new Window();
Object.assign(globalThis, { document: window.document, window });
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
      ...readFixtures(pmdocPath(checkouts.head, "testdata", "span-escape.json")),
    ];

// Every document written, in one list each writer takes whole: per entry its whole document, then
// each of its blocks alone, and after them all the neutralized copy of each whole document and
// each block holding a span mark (`neutral`, its index in that list). Every block of every entry
// is written, not only the blocks of an entry whose whole writing differs: a run writes about
// 2,900 documents per checkout in about a minute, most of it in the live editor (a fresh editor
// for each), and each checkout's `go test` takes 1.5 s with its build cached (9 s without).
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
  if (holdsSpanMark(unit.doc)) unit.neutral = documents.push(neutralized(unit.doc)) - 1;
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

const counts = Object.fromEntries(
  writers.map((writer) => [writer, Object.fromEntries(classes.map((name) => [name, 0]))])
) as Record<Writer, Record<Class, number>>;
// Blocks a writer refuses at both checkouts alike: no difference, but nothing compared either.
const refusedByBoth: Record<Writer, number> = { go: 0, headless: 0, live: 0 };
const failures: string[] = [];
// Each block written as span-content, with the writers that write it so, in the order listed.
const edits = new Map<string, Writer[]>();
// Each writer's blocks are listed first, then its whole documents, as their units stand in order.
const blocksFirst = [...units.entries()].sort(
  ([, left], [, right]) => Number(left.block === "whole") - Number(right.block === "whole")
);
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
      neutral === undefined ? undefined : { base: base[neutral], head: head[neutral] },
      (markdown) => {
        try {
          return spansKept(proof.head.charactersOf(unit.doc), proof.head.charactersRead(markdown));
        } catch {
          return false; // the head's reader refuses the head's writing
        }
      }
    );
    // A whole document is listed only when it fails: each of its blocks that changed is listed.
    if (unit.block === "whole" && kind !== "other") continue;
    counts[writer][kind]++;
    // A failing block that holds a span mark shows its neutralized copy's writings too: the head's
    // is the one its writing without span tags is held to.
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
