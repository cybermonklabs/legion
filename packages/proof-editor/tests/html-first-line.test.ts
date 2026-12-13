/**
 * Inline HTML that opens the first line of a paragraph, or of a heading of level 1 or 2 that
 * remark writes setext, as both of this package's writers write it (`src/html-first-line.ts`):
 * where that line as written would open a block of HTML in either reader, `[]()` right before a
 * node the engine keeps after it, and every other node as main wrote it.
 *
 * The mark-span rule writes no `[]()` before a span a reader's recognizer takes as a mark's
 * opening. The engine's recognizers are read here, through its reading of each span of the list
 * Go's rule is held to (testdata/html-mark-spans.json in packages/envoy/internal/dispatch/pmdoc), and
 * the headless writer writes `[]()` before a span alone exactly where it is of no class.
 *
 * The controls, shapes the guard does not reach, keep the bytes both writers wrote at main
 * (testdata/html-first-line-main-browser.json): mid-line HTML, HTML after a hard break, a value
 * holding a line ending, a task item's first paragraph, an ATX heading and a table cell opening
 * with each value the grid holds in every container, the one atom `<kbd>Ctrl</kbd>`, and each mark
 * span in the middle of a line.
 *
 * The editor sequence on the reported list: Enter right after `Ctrl` leaves the tree the Go golden
 * holds after Enter.
 *
 * The original inputs (testdata/html-first-line-original-inputs.json): each writer writes a row of
 * a guarded value as its recorded browser writing with `[]()` before the node, which the engine
 * reads back as the authored tree and each writer writes a second and a third time as it is; the
 * engine reads Go's guarded writing back as that tree too. Every other row keeps its recorded
 * browser writing, or main's where none was recorded.
 *
 * The grid: one headless engine and one live editor write every probe and every row of the Go
 * golden, and the tree after Enter, and the engine reads every writing, Go's among them: whether it
 * opens a block of HTML on each writer's line, whether it reads each writing back as the tree that
 * writer's writing must read back as, its reading of each, and, where a writer writes that reading
 * otherwise, whether the second writing settles. With HTML_FIRST_LINE_UPDATE=1 the test writes all
 * of it into the browser golden (testdata/html-first-line-grid-browser.json), which pmdoc's
 * `TestEachWriterKeepsABlockThatOpensWithHTML` judges with Go's reader; otherwise it fails on any
 * byte that differs from that golden. With HTML_FIRST_LINE_MAIN_PINS=1, at main alone, it writes
 * the writers' writings into the browser pins instead (pmdoc's html_first_line_grid_test.go, step
 * 2). A writer that throws on a tree fails the test, and no golden is written.
 */

import { afterAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { TextSelection } from "@milkdown/kit/prose/state";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { applyParseRemarkPlugins } from "../src/remark-plugins";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  BROWSER_GRID_PATH,
  EMPTY_LINK,
  enterProbe,
  firstHtmlValue,
  firstLineRest,
  followersOf,
  type GridRow,
  GUARDED_ORIGINALS,
  guarded,
  held,
  MAIN_BASE,
  MAIN_BROWSER_PATH,
  MARK_SPANS_PATH,
  originalLine,
  probeTree,
  readBrowserGrid,
  readBrowserPins,
  readGoGrid,
  readingRecord,
  readOriginals,
  rowName,
  rowTree,
  type Verdicts,
  valueAt,
  type WriterPins,
  wantTree,
  writingsDigest,
} from "./html-first-line-grid";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

/** Whether this run writes the browser golden rather than holding the writers to it. */
const UPDATE = process.env.HTML_FIRST_LINE_UPDATE === "1";

/** Whether this run, at main, writes the writers' writings into the browser pins. */
const MAIN_PINS = process.env.HTML_FIRST_LINE_MAIN_PINS === "1";

/** How many of the grid's rows each test writes: a test of the whole grid would outlast the
 *  command's `--timeout`. */
const GRID_CHUNK = 50;

/** The options of every editor here, those main's writings were recorded with. */
const EDITOR_OPTIONS = { blockSchema: serverBlockSchema, access: "edit" } as const;

const grid = readGoGrid();
const committed = readBrowserGrid();
const pins = readBrowserPins();
const originals = readOriginals();

/** The engine's own reader, its parse list's syntax extensions without its transforms: where a
 *  line opens a block of HTML, the root's first child is an `html` node. */
const engineSyntax = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "refuse",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

/** Whether the engine opens a block of HTML on `line`, a textblock's first line from its node on. */
function engineOpens(line: string): boolean {
  return engineSyntax.parse(line).children[0]?.type === "html";
}

/** `node` without the block ids, which each parse mints afresh. */
function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return {
    ...node,
    ...(node.attrs === undefined ? {} : { attrs }),
    ...(node.content === undefined ? {} : { content: node.content.map(withoutBlockIds) }),
  };
}

/** The engine's reading of a writing: its tree, and that tree as JSON with its block ids left
 *  out, which is what a reading is compared by; or the engine's refusal. */
type Reading =
  | { readonly json: string; readonly tree: DocumentJSON }
  | { readonly refused: string };

function engineRead(engine: HeadlessProofEditor, markdown: string): Reading {
  try {
    const tree = engine.parseMarkdown(markdown).toJSON() as DocumentJSON;
    return { json: JSON.stringify(withoutBlockIds(tree)), tree };
  } catch (error) {
    return { refused: error instanceof Error ? error.message : String(error) };
  }
}

function shown(reading: Reading): string {
  return "json" in reading ? reading.json : `refused: ${reading.refused}`;
}

function recorded(reading: Reading): string {
  return readingRecord("json" in reading ? reading.json : reading);
}

/** A tree on one line: each node's type, and a text's or an html node's value, its marks before
 *  it. */
function outline(node: DocumentJSON): string {
  const marks = (node.marks ?? []).map((mark) => `${mark.type} `).join("");
  if (node.type === "text") return `${marks}${JSON.stringify(node.text ?? "")}`;
  if (node.type === "html") return `${marks}html ${JSON.stringify(node.attrs?.value ?? "")}`;
  const content = node.content ?? [];
  return content.length === 0 ? node.type : `${node.type}(${content.map(outline).join(" ")})`;
}

/** A reading as the browser golden outlines it. */
function readingOutline(reading: Reading): string {
  return "json" in reading ? outline(withoutBlockIds(reading.tree)) : `refused: ${reading.refused}`;
}

/** `tree` as the engine's schema builds it, as JSON with its block ids left out: what a reading
 *  of a writing of it is compared with. */
function treeJSON(engine: HeadlessProofEditor, tree: DocumentJSON): string {
  const built = documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON;
  return JSON.stringify(withoutBlockIds(built));
}

/** Whether the engine reads `[]()` and `value` as one paragraph of one unmarked html node of that
 *  exact value: what a guarded writing of the value must read back as. */
function engineKeeps(engine: HeadlessProofEditor, value: string): boolean {
  const reading = engineRead(engine, EMPTY_LINK + value);
  if (!("json" in reading)) return false;
  const [paragraph, ...others] = reading.tree.content ?? [];
  const [node, ...more] = paragraph?.content ?? [];
  return (
    others.length === 0 &&
    more.length === 0 &&
    paragraph?.type === "paragraph" &&
    node?.type === "html" &&
    node.attrs?.value === value &&
    (node.marks ?? []).length === 0
  );
}

/** One of the browser editor's writers. */
interface Writer {
  readonly name: "the live editor" | "the headless engine";
  write(tree: DocumentJSON): string;
}

function headlessWriter(engine: HeadlessProofEditor): Writer {
  return {
    name: "the headless engine",
    write: (tree) => engine.serializeMarkdown(documentFromJSON(engine.schema, tree)),
  };
}

function liveWriter(handle: MarksEditor["handle"]): Writer {
  return {
    name: "the live editor",
    write: (tree) => {
      handle.setDocumentJSON(tree);
      return handle.getMarkdown();
    },
  };
}

/** `writer`'s writing of `tree`, or a U+0000 and its message where it throws, which no writing
 *  holds (`htmlFirstLineWriting` in pmdoc). */
function writing(writer: Writer, tree: DocumentJSON): string {
  try {
    return writer.write(tree);
  } catch (error) {
    return `\u0000${error instanceof Error ? error.message : String(error)}`;
  }
}

/** The engine and both browser writers every test here writes with, opened by the first that
 *  asks, and the live editor closed after the file. */
interface Writers {
  readonly engine: HeadlessProofEditor;
  readonly live: Writer;
  readonly headless: Writer;
}

let opened: Promise<Writers> | undefined;
const release = Promise.withResolvers<void>();
let closed: Promise<void> = Promise.resolve();
function writers(): Promise<Writers> {
  opened ??= (async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const live = Promise.withResolvers<Writer>();
    closed = withMarksEditor(
      "",
      ({ handle }) => {
        live.resolve(liveWriter(handle));
        return release.promise;
      },
      EDITOR_OPTIONS
    );
    closed.catch(live.reject);
    return { engine, live: await live.promise, headless: headlessWriter(engine) };
  })();
  return opened;
}
afterAll(async () => {
  release.resolve();
  await closed;
});

describe.skipIf(MAIN_PINS)("the mark-span rule", () => {
  type Span = {
    readonly html: string;
    readonly takenBy: readonly string[];
    readonly markSpan: boolean;
  };
  const spans: readonly Span[] = JSON.parse(readFileSync(MARK_SPANS_PATH, "utf8")).spans;

  for (const span of spans) {
    test(`the engine takes ${span.html} as a mark's opening where the list names its recognizer, and the writer keeps it where it is of no class`, async () => {
      const { engine, headless } = await writers();
      // In the middle of a line no block of HTML opens, so a recognizer that takes the span turns
      // it into a mark, or refuses the document where its kind is one no schema carries.
      const reading = engineRead(engine, `x ${span.html} y`);
      const holdsNode = (node: DocumentJSON): boolean =>
        (node.type === "html" && node.attrs?.value === span.html) ||
        (node.content ?? []).some(holdsNode);
      const keptAsNode = "json" in reading && holdsNode(reading.tree);
      const engineNamed = span.takenBy.some(
        (recognizer) =>
          recognizer === "parseProofSpanToken" || recognizer === "parseDispatchSpanToken"
      );
      const alone: DocumentJSON = {
        type: "doc",
        content: [
          { type: "paragraph", content: [{ type: "html", attrs: { value: span.html } }] },
          { type: "paragraph", content: [{ type: "text", text: "After" }] },
        ],
      };
      expect({
        engineTakes: !keptAsNode,
        guarded: writing(headless, alone).startsWith(EMPTY_LINK + span.html),
      }).toEqual({ engineTakes: engineNamed, guarded: !span.markSpan });
    });
  }
});

describe.skipIf(MAIN_PINS)("the controls", () => {
  test("both writers write each control as at main", async () => {
    const { live, headless } = await writers();
    const written: { name: string; live?: string; headless?: string }[] = grid.controls.map(
      ({ name, pm_json }) => ({
        name,
        live: writing(live, pm_json),
        headless: writing(headless, pm_json),
      })
    );
    expect(pins).toBeDefined();
    expect(written).toEqual(
      grid.controls.map(({ name }, index) => ({
        name,
        live: pins?.live.controls[index],
        headless: pins?.headless.controls[index],
      }))
    );
  });
});

describe.skipIf(MAIN_PINS)("the directive-like line escape", () => {
  // The guard wraps the paragraph and heading handlers the writer holds, and
  // ./directive-like-lines writes paragraphs and headings through an extension of the writer's,
  // whose handlers a handler named in remark-stringify's options would replace: each line that
  // reads as a directive keeps its backslash beside a hard break and a guarded node. The colon
  // stands before a digit, which no unsafe pattern of the writer escapes, so only that module's
  // escape keeps the line from reading as a directive, which the engine refuses.
  const text = (value: string): DocumentJSON => ({ type: "text", text: value });
  const html = (value: string): DocumentJSON => ({ type: "html", attrs: { value } });
  const hardBreak: DocumentJSON = { type: "hardbreak" };
  const rows: readonly (readonly [string, DocumentJSON, string])[] = [
    ["a paragraph", { type: "paragraph", content: [text(":1{b} y")] }, "\\:1{b} y\n"],
    [
      "a paragraph that opens with <div> and a hard break",
      { type: "paragraph", content: [html("<div>"), text(" x"), hardBreak, text(":1{b} y")] },
      "[]()<div> x\\\n\\:1{b} y\n",
    ],
    [
      "a heading of level 1 that opens with <div> and a hard break",
      {
        type: "heading",
        attrs: { level: 1 },
        content: [html("<div>"), hardBreak, text(":1{b} y")],
      },
      "[]()<div>\\\n\\:1{b} y\n=======\n",
    ],
    [
      "a heading of level 2 holding a hard break",
      { type: "heading", attrs: { level: 2 }, content: [text("T"), hardBreak, text(":1{b} y")] },
      "T\\\n\\:1{b} y\n-------\n",
    ],
  ];

  test("both writers keep the escape of a line that reads as a directive, and the engine reads each writing back", async () => {
    const { engine, live, headless } = await writers();
    type Row = readonly [name: string, live: string, headless: string, reading: string];
    const got: Row[] = [];
    const want: Row[] = [];
    for (const [name, block, written] of rows) {
      const tree: DocumentJSON = { type: "doc", content: [block] };
      const wanted = treeJSON(engine, tree);
      const liveWriting = writing(live, tree);
      const headlessWriting = writing(headless, tree);
      const readings = [liveWriting, headlessWriting].map((markdown) =>
        shown(engineRead(engine, markdown))
      );
      got.push([
        name,
        liveWriting,
        headlessWriting,
        readings.every((reading) => reading === wanted) ? "reads back" : readings.join(" | "),
      ]);
      want.push([name, written, written, "reads back"]);
    }
    expect(got).toEqual(want);
  });
});

describe.skipIf(MAIN_PINS)("the editor sequence", () => {
  test("Enter after Ctrl leaves the golden's tree after Enter", async () => {
    const { engine } = await writers();
    await withMarksEditor(
      grid.enter.input,
      (editor) => {
        const { view } = editor;
        let caret = -1;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.endsWith("Ctrl")) caret = pos + node.nodeSize;
          return caret < 0;
        });
        expect(caret).toBeGreaterThan(0);
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        editor.press("Enter");
        expect(treeJSON(engine, view.state.doc.toJSON() as DocumentJSON)).toBe(
          treeJSON(engine, grid.enter.tree)
        );
      },
      EDITOR_OPTIONS
    );
  });
});

/** Each browser writer's writing of an original input and the engine's reading of every writing
 *  of it, as the browser golden records them (`htmlFirstLineBrowserOriginal` in pmdoc). */
const originalRecords: unknown[] = [];

describe.skipIf(MAIN_PINS)("the original inputs", () => {
  test("each writer guards exactly the rows of a guarded value, which the engine reads back and the writers write again as they are, and keeps every other row's bytes", async () => {
    const { engine, live, headless } = await writers();
    const mismatches: string[] = [];
    for (const [index, row] of originals.entries()) {
      const name = `row ${index + 1}, ${row.key}`;
      const value = firstHtmlValue(row.tree) ?? "";
      const want = treeJSON(engine, row.tree);
      const goWriting = grid.originals[index] ?? "";
      const writings = { live: writing(live, row.tree), headless: writing(headless, row.tree) };
      const readings = {
        go: engineRead(engine, goWriting),
        live: engineRead(engine, writings.live),
        headless: engineRead(engine, writings.headless),
        browser:
          row.browserMarkdown === undefined ? undefined : engineRead(engine, row.browserMarkdown),
        baseline:
          row.baselineMarkdown === undefined ? undefined : engineRead(engine, row.baselineMarkdown),
      };
      const back = (reading: Reading | undefined): boolean =>
        reading !== undefined && "json" in reading && reading.json === want;
      const flags = (entries: Record<string, boolean>): Record<string, true> =>
        Object.fromEntries(Object.entries(entries).filter(([, flag]) => flag)) as Record<
          string,
          true
        >;
      originalRecords[index] = {
        live: writings.live,
        headless: writings.headless,
        opens: flags({
          go: engineOpens(originalLine(goWriting, value)),
          live: engineOpens(originalLine(writings.live, value)),
        }),
        ...(engineKeeps(engine, value) ? { keeps: true } : {}),
        back: flags({
          go: back(readings.go),
          live: back(readings.live),
          headless: back(readings.headless),
          browser: back(readings.browser),
          baseline: back(readings.baseline),
        }),
        outlines: {
          go: readingOutline(readings.go),
          live: readingOutline(readings.live),
          headless: readingOutline(readings.headless),
          ...(readings.browser === undefined ? {} : { browser: readingOutline(readings.browser) }),
          ...(readings.baseline === undefined
            ? {}
            : { baseline: readingOutline(readings.baseline) }),
        },
      };
      if (!GUARDED_ORIGINALS.includes(value)) {
        for (const writer of ["live", "headless"] as const) {
          const expected = row.browserMarkdown ?? pins?.[writer].originals[index];
          if (writings[writer] !== expected) {
            mismatches.push(
              `${name}: ${writer} writes ${JSON.stringify(writings[writer])}, want ${JSON.stringify(expected)}`
            );
          }
        }
        continue;
      }
      const expected = guarded(row.browserMarkdown ?? "", value);
      for (const writer of [live, headless]) {
        const first = writer === live ? writings.live : writings.headless;
        if (first !== expected) {
          mismatches.push(
            `${name}: ${writer.name} writes ${JSON.stringify(first)}, want ${JSON.stringify(expected)}`
          );
        }
        const reading = engineRead(engine, first);
        if (!back(reading) || !("json" in reading)) {
          mismatches.push(
            `${name}: ${writer.name} writes ${JSON.stringify(first)}, which the engine reads as ${shown(reading)}, want ${want}`
          );
          continue;
        }
        const second = writing(writer, reading.tree);
        const again = engineRead(engine, second);
        const third = "json" in again ? writing(writer, again.tree) : "";
        if (second !== first || third !== first) {
          mismatches.push(
            `${name}: ${writer.name} writes ${JSON.stringify(first)}, then ${JSON.stringify(second)} and ${JSON.stringify(third)}`
          );
        }
      }
      const goExpected = guarded(row.baselineMarkdown ?? "", value);
      if (goWriting !== goExpected || !back(readings.go)) {
        mismatches.push(
          `${name}: Go writes ${JSON.stringify(goWriting)}, which the engine reads as ${shown(readings.go)}; want ${JSON.stringify(goExpected)} read back as ${want}`
        );
      }
    }
    expect(mismatches).toEqual([]);
  });
});

describe("the grid", () => {
  /** Each probe's writings by both writers, by `${container} ${follower}`. */
  const probeWritings = new Map<string, { readonly live: string; readonly headless: string }>();
  const probes: unknown[] = [];
  const rows: unknown[] = new Array(grid.rows.length).fill(undefined);
  const pinRows = { live: [] as string[], headless: [] as string[] };
  let enter: unknown;
  let keeps: boolean[] | undefined;

  /** The writings of a probe or a row, the headless engine's left out where each is the live
   *  editor's. */
  function writingsOf(live: readonly string[], headless: readonly string[]) {
    return headless.every((entry, at) => entry === live[at]) ? { live } : { live, headless };
  }

  /** What `writer` writes of the engine's reading of its writing `first`, "" where that is
   *  `first`; and, where it is not, whether the engine reads that second writing back as `want`
   *  and the writer writes it again as it is. */
  function again(
    engine: HeadlessProofEditor,
    writer: Writer,
    first: string,
    reading: Reading,
    want: string
  ): { readonly again: string; readonly settled: boolean } {
    if (!("json" in reading)) return { again: "", settled: false };
    const second = writing(writer, reading.tree);
    if (second === first) return { again: "", settled: false };
    const read = engineRead(engine, second);
    const settled = "json" in read && read.json === want && writing(writer, read.tree) === second;
    return { again: second, settled };
  }

  /** Writes row `index` with both writers, and records the engine's reading of every writing of
   *  it (`htmlFirstLineBrowserRow` in pmdoc). */
  function writeRow({ engine, live, headless }: Writers, index: number, row: GridRow): unknown {
    const value = valueAt(grid, row.value);
    const lists = {
      live: [] as string[],
      headless: [] as string[],
      liveAgain: [] as string[],
      headlessAgain: [] as string[],
    };
    const verdicts = {
      settledLive: [] as boolean[],
      settledHeadless: [] as boolean[],
      opensGo: [] as boolean[],
      opensLive: [] as boolean[],
      opensHeadless: [] as boolean[],
      backGo: [] as boolean[],
      backLive: [] as boolean[],
      backHeadless: [] as boolean[],
    };
    const readings = { go: [] as string[], live: [] as string[], headless: [] as string[] };
    const outlines = { go: [] as string[], live: [] as string[], headless: [] as string[] };
    for (const [at, follower] of followersOf(grid, row).entries()) {
      const tree = rowTree(grid, row, follower);
      const goWant = treeJSON(engine, wantTree(grid, row, follower, false));
      const editorWant = treeJSON(engine, wantTree(grid, row, follower, true));
      const goWriting = row.markdown[at] ?? "";
      const liveWriting = writing(live, tree);
      const headlessWriting = writing(headless, tree);
      lists.live.push(liveWriting);
      lists.headless.push(headlessWriting);

      const probe = probeWritings.get(`${row.container} ${follower}`);
      const goProbe =
        grid.probes[row.container]?.markdown[
          grid.probes[row.container]?.followers === undefined ? follower : 0
        ];
      if (probe === undefined || goProbe === undefined) {
        throw new Error(`row ${index + 1}: no probe was written before it`);
      }
      verdicts.opensGo.push(engineOpens(value.html + firstLineRest(grid, goProbe)));
      verdicts.opensLive.push(engineOpens(value.html + firstLineRest(grid, probe.live)));
      verdicts.opensHeadless.push(engineOpens(value.html + firstLineRest(grid, probe.headless)));

      const read = {
        go: engineRead(engine, goWriting),
        live: engineRead(engine, liveWriting),
        headless: engineRead(engine, headlessWriting),
      };
      const back = (reading: Reading, want: string) => "json" in reading && reading.json === want;
      verdicts.backGo.push(back(read.go, goWant));
      verdicts.backLive.push(back(read.live, editorWant));
      verdicts.backHeadless.push(back(read.headless, editorWant));
      const liveAgain = again(engine, live, liveWriting, read.live, editorWant);
      const headlessAgain = again(engine, headless, headlessWriting, read.headless, editorWant);
      lists.liveAgain.push(liveAgain.again);
      lists.headlessAgain.push(headlessAgain.again);
      verdicts.settledLive.push(liveAgain.settled);
      verdicts.settledHeadless.push(headlessAgain.settled);
      readings.go.push(recorded(read.go));
      readings.live.push(recorded(read.live));
      readings.headless.push(recorded(read.headless));
      if (value.class === "readerDependent") {
        outlines.go.push(readingOutline(read.go));
        outlines.live.push(readingOutline(read.live));
        outlines.headless.push(readingOutline(read.headless));
      }
    }
    const some = (list: readonly string[]): boolean => list.some((entry) => entry !== "");
    const verdictsOf = (entries: Record<string, readonly boolean[]>): Record<string, Verdicts> =>
      Object.fromEntries(
        Object.entries(entries).flatMap(([name, list]) => {
          const verdict = held(list);
          return verdict === undefined ? [] : [[name, verdict]];
        })
      );
    return {
      ...writingsOf(lists.live, lists.headless),
      ...(some(lists.liveAgain) ? { liveAgain: lists.liveAgain } : {}),
      ...(some(lists.headlessAgain) ? { headlessAgain: lists.headlessAgain } : {}),
      settled: verdictsOf({ live: verdicts.settledLive, headless: verdicts.settledHeadless }),
      opens: verdictsOf({
        go: verdicts.opensGo,
        live: verdicts.opensLive,
        headless: verdicts.opensHeadless,
      }),
      back: verdictsOf({
        go: verdicts.backGo,
        live: verdicts.backLive,
        headless: verdicts.backHeadless,
      }),
      read: {
        go: writingsDigest(readings.go),
        live: writingsDigest(readings.live),
        headless: writingsDigest(readings.headless),
      },
      ...(value.class === "readerDependent" ? { outlines } : {}),
    };
  }

  /** `entry` against the committed golden's `pinned`, a line in `mismatches` where they differ. */
  function compare(what: string, entry: unknown, pinned: unknown, mismatches: string[]): void {
    if (UPDATE || MAIN_PINS) return;
    if (JSON.stringify(entry) !== JSON.stringify(pinned)) {
      mismatches.push(`${what}: ${JSON.stringify(entry)}, the golden ${JSON.stringify(pinned)}`);
    }
  }

  test("the browser golden was written from the Go golden's inputs", () => {
    if (UPDATE || MAIN_PINS) return;
    expect(committed?.inputs).toBe(grid.inputs);
  });

  test.skipIf(MAIN_PINS)(
    "the engine keeps each value after an empty link as the browser golden holds it",
    async () => {
      const { engine } = await writers();
      keeps = grid.values.map((value) => engineKeeps(engine, value.html));
      if (!UPDATE && !MAIN_PINS) expect(keeps).toEqual(committed?.keeps as boolean[]);
    }
  );

  test.skipIf(MAIN_PINS)(
    "both writers write every probe as the browser golden holds it",
    async () => {
      const { live, headless } = await writers();
      const mismatches: string[] = [];
      for (const [index, probe] of grid.probes.entries()) {
        const written = { live: [] as string[], headless: [] as string[] };
        for (const follower of followersOf(grid, probe)) {
          const tree = probeTree(grid, probe.container, follower);
          const each = { live: writing(live, tree), headless: writing(headless, tree) };
          written.live.push(each.live);
          written.headless.push(each.headless);
          probeWritings.set(`${probe.container} ${follower}`, each);
        }
        probes[index] = writingsOf(written.live, written.headless);
        compare(
          `probe ${index + 1}`,
          probes[index],
          (committed?.probes as unknown[] | undefined)?.[index],
          mismatches
        );
      }
      expect(mismatches).toEqual([]);
    }
  );

  // The probe of a container with a following block reads back as it from every writer, in the
  // engine here and in Go's reader in pmdoc's test: where it did not, the container's input would
  // hold a field no writer keeps (htmlFirstLineProbeInputs in pmdoc's html_first_line_grid_test.go).
  test.skipIf(MAIN_PINS)(
    "every writer's writing of the probe of each container with a following block reads back in the engine as the probe",
    async () => {
      const { engine } = await writers();
      const mismatches: string[] = [];
      for (const [index, probe] of grid.probes.entries()) {
        if (grid.containers[probe.container]?.block === undefined) continue;
        for (const [at, follower] of followersOf(grid, probe).entries()) {
          const name = `probe ${index + 1}, ${rowName(grid, undefined, probe.container, follower)}`;
          const want = treeJSON(engine, probeTree(grid, probe.container, follower));
          const written = probeWritings.get(`${probe.container} ${follower}`);
          for (const markdown of [probe.markdown[at] ?? "", written?.live, written?.headless]) {
            const reading = shown(engineRead(engine, markdown ?? ""));
            if (reading !== want) {
              mismatches.push(
                `${name}: ${JSON.stringify(markdown)} reads in the engine as ${reading}, want ${want}`
              );
            }
          }
        }
      }
      expect(mismatches).toEqual([]);
    }
  );

  for (let start = 0; start < grid.rows.length; start += GRID_CHUNK) {
    const end = Math.min(start + GRID_CHUNK, grid.rows.length);
    test(`both writers write rows ${start + 1} to ${end}, and the engine reads every writing, as the browser golden holds them`, async () => {
      const writersOf = await writers();
      const mismatches: string[] = [];
      for (let index = start; index < end; index++) {
        const row = grid.rows[index];
        if (row === undefined) continue;
        if (MAIN_PINS) {
          const trees = followersOf(grid, row).map((follower) => rowTree(grid, row, follower));
          pinRows.live[index] = writingsDigest(trees.map((tree) => writing(writersOf.live, tree)));
          pinRows.headless[index] = writingsDigest(
            trees.map((tree) => writing(writersOf.headless, tree))
          );
          continue;
        }
        rows[index] = writeRow(writersOf, index, row);
        compare(
          `row ${index + 1}`,
          rows[index],
          (committed?.rows as unknown[] | undefined)?.[index],
          mismatches
        );
      }
      expect(mismatches).toEqual([]);
    });
  }

  test.skipIf(MAIN_PINS)(
    "both writers write the tree after Enter, and the engine reads every writing of it, as the browser golden holds them",
    async () => {
      const { engine, live, headless } = await writers();
      const tree = grid.enter.tree;
      const want = treeJSON(engine, tree);
      const probe = enterProbe(grid, tree);
      const written = { live: writing(live, tree), headless: writing(headless, tree) };
      const probeLive = writing(live, probe);
      const probeHeadless = writing(headless, probe);
      const read = {
        go: engineRead(engine, grid.enter.markdown),
        live: engineRead(engine, written.live),
        headless: engineRead(engine, written.headless),
      };
      const back = (reading: Reading) => "json" in reading && reading.json === want;
      const flags = (entries: Record<string, boolean>) =>
        Object.fromEntries(Object.entries(entries).filter(([, flag]) => flag));
      const liveAgain = again(engine, live, written.live, read.live, want).again;
      const headlessAgain = again(engine, headless, written.headless, read.headless, want).again;
      enter = {
        live: written.live,
        headless: written.headless,
        ...(liveAgain === "" ? {} : { liveAgain }),
        ...(headlessAgain === "" ? {} : { headlessAgain }),
        probeLive,
        probeHeadless,
        opens: flags({
          go: engineOpens(`</kbd>${firstLineRest(grid, grid.enter.probe)}`),
          live: engineOpens(`</kbd>${firstLineRest(grid, probeLive)}`),
          headless: engineOpens(`</kbd>${firstLineRest(grid, probeHeadless)}`),
        }),
        back: flags({ go: back(read.go), live: back(read.live), headless: back(read.headless) }),
      };
      const mismatches: string[] = [];
      compare("the tree after Enter", enter, committed?.enter, mismatches);
      expect(mismatches).toEqual([]);
    }
  );

  test.skipIf(MAIN_PINS)("the original inputs' records are the browser golden's", () => {
    if (UPDATE) return;
    expect(originalRecords).toEqual(committed?.originals as unknown[]);
  });

  test.if(UPDATE)("writes the browser golden from every writing of every probe and row", () => {
    expect(rows.flatMap((row, index) => (row === undefined ? [index + 1] : []))).toEqual([]);
    expect(probes.length).toBe(grid.probes.length);
    expect(originalRecords.length).toBe(originals.length);
    expect(enter).toBeDefined();
    const line = (item: unknown): string => `    ${JSON.stringify(item)}`;
    writeFileSync(
      BROWSER_GRID_PATH,
      [
        "{",
        `  "inputs": ${JSON.stringify(grid.inputs)},`,
        `  "keeps": ${JSON.stringify(keeps)},`,
        '  "probes": [',
        probes.map(line).join(",\n"),
        "  ],",
        '  "rows": [',
        rows.map(line).join(",\n"),
        "  ],",
        `  "enter": ${JSON.stringify(enter)},`,
        '  "originals": [',
        originalRecords.map(line).join(",\n"),
        "  ]",
        "}",
        "",
      ].join("\n")
    );
  });

  test.if(MAIN_PINS)("writes the browser writers' writings at main: main pins", async () => {
    const { live, headless } = await writers();
    const pinsOf = (writer: Writer, rowDigests: readonly string[]): WriterPins => ({
      enter: writing(writer, grid.enter.tree),
      controls: grid.controls.map((control) => writing(writer, control.pm_json)),
      originals: originals.map((row) => writing(writer, row.tree)),
      rows: rowDigests,
    });
    expect(pinRows.live.length).toBe(grid.rows.length);
    const written = {
      live: pinsOf(live, pinRows.live),
      headless: pinsOf(headless, pinRows.headless),
    };
    const lines = (list: readonly string[]): string =>
      list.map((item) => `      ${JSON.stringify(item)}`).join(",\n");
    const writer = (name: "live" | "headless"): string =>
      [
        `  ${JSON.stringify(name)}: {`,
        `    "enter": ${JSON.stringify(written[name].enter)},`,
        '    "controls": [',
        lines(written[name].controls),
        "    ],",
        '    "originals": [',
        lines(written[name].originals),
        "    ],",
        '    "rows": [',
        lines(written[name].rows),
        "    ]",
        "  }",
      ].join("\n");
    writeFileSync(
      MAIN_BROWSER_PATH,
      [
        "{",
        `  "base": ${JSON.stringify(MAIN_BASE)},`,
        `  "inputs": ${JSON.stringify(grid.inputs)},`,
        `${writer("live")},`,
        writer("headless"),
        "}",
        "",
      ].join("\n")
    );
  });
});
