/**
 * Inline HTML that opens the first line of a paragraph, or of a heading of level 1 or 2 that
 * remark writes setext, as both of this package's writers write it (`src/html-first-line.ts`):
 * where that line as written would open a block of HTML in either reader, `[]()` right before a
 * node both readers keep after it, and else the node as text of its characters, as the Go renderer
 * writes it.
 *
 * The mark-span rule, which writes no `[]()` before a span a reader's recognizer takes as a mark's
 * opening, is the union of Go's recognizer (`goTakesAsMark`, the twin of `parseAnchorMark`) and
 * the engine's own transforms (`engineTakesAsMark`), held to the list Go's rule is held to
 * (testdata/html-mark-spans.json in packages/envoy/internal/dispatch/pmdoc).
 *
 * The controls, shapes the rule does not reach, keep the bytes both writers wrote at the recorded
 * base (testdata/html-first-line-controls-main-browser.json): mid-line HTML, HTML after a hard
 * break, a value holding a line ending, a task item's first paragraph, an ATX heading and a table
 * cell opening with each value the grid holds in every container (`every`), the one atom
 * `<kbd>Ctrl</kbd>`, each mark span in the middle of a line, and, in the live editor alone, which
 * alone puts a mark on an html node, `<div>` under emphasis.
 *
 * The editor sequence on the corpus file inline-html-split-in-a-list-item.md (case 32304): Enter
 * right after `Ctrl` leaves the tree the Go golden holds after Enter; a second Enter leaves a tree
 * each writer's writing of which the engine reads back as it, `Bravo` still a sublist's item under
 * the `</kbd>` item; Undo after the first Enter gives back the loaded tree, which the live editor
 * writes as it did at the base. The tree after the second Enter and both writings of it go into
 * the browser golden (`enter.second`), for Go's reader.
 *
 * The grid: one headless engine and one live editor write every probe and every row of the grid
 * Go's test writes (testdata/html-first-line-grid.json,
 * `TestEachWriterKeepsABlockThatOpensWithHTML`), and the tree after Enter. With
 * HTML_FIRST_LINE_UPDATE=1 the test writes their writings into the browser golden
 * (testdata/html-first-line-grid-browser.json), which Go's test reads with Go's reader; otherwise
 * it fails on any byte that differs from that golden. A writer that throws on a tree fails the
 * test, and no golden is written. The engine reads every row's writings in both goldens: Go's
 * first and second writing, and each browser writer's. Of the probes, it reads back only those of a
 * container with a following block, in every writer's writing, as the probe's tree; every other
 * probe is held to its bytes alone. Where a writer's line puts the row in R1, that writing must
 * read back as the row's tree for that writer (`wantTree`): Go's line by the Go
 * golden's `r1`, the browser writers' by their own verdict on the line they write
 * (`firstLineHtml.opensHtmlBlock` over what each writes after a probe's text there), which must be
 * the Go golden's `editorR1` once that golden holds it (`editorVerdicts`), the goldmark part of it
 * Go's reader's (`goOpens`). Each browser writer then writes the engine's reading of its first
 * writing, and the row's tree, and the two must agree: a row with no soft break or line feed in
 * text after the node gives its first writing again, and a row with either gives one second
 * writing, which the engine reads back as the tree and which the writer writes again as it is.
 * Outside R1 no tree is wanted, and the browser golden records the engine's reading of each
 * writing (`readingRecord`).
 */

import { afterAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { TextSelection } from "@milkdown/kit/prose/state";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { firstLineHtml } from "../src/hard-break-before-html";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  BROWSER_GRID_PATH,
  type BrowserGrid,
  type BrowserWritings,
  CONTROLS_MAIN_BROWSER_PATH,
  CONTROLS_PATH,
  enterProbe,
  firstLineRest,
  followersOf,
  type GridRow,
  MARK_SPANS_PATH,
  PMDOC_TESTDATA,
  probeTree,
  readBrowserGrid,
  readGoGrid,
  readingRecord,
  rowName,
  rowTree,
  verdictAt,
  wantTree,
} from "./html-first-line-grid";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

/** Whether this run writes the browser golden rather than holding the writers to it. */
const UPDATE = process.env.HTML_FIRST_LINE_UPDATE === "1";

/** How many of the grid's rows each test writes: a test of the whole grid would outlast the
 *  command's `--timeout`. */
const GRID_CHUNK = 50;

/** The options of every editor here, those main's writings of the controls were recorded with. */
const EDITOR_OPTIONS = { blockSchema: serverBlockSchema, access: "edit" } as const;

const grid = readGoGrid();
const committed = readBrowserGrid();

/** A writing of both browser writers, by name. */
type Writings = { readonly name: string; readonly live: string; readonly headless: string };

/** Main's writings of the controls by both writers, recorded at the base. */
type ControlsMain = {
  readonly base: string;
  readonly controls: readonly Writings[];
  readonly corpus: Writings;
  readonly htmlUnderAMark: { readonly tree: DocumentJSON; readonly live: string };
};

const main: ControlsMain = JSON.parse(readFileSync(CONTROLS_MAIN_BROWSER_PATH, "utf8"));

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

/** A reading as a failure shows it. */
function shown(reading: Reading): string {
  return "json" in reading ? reading.json : `refused: ${reading.refused}`;
}

/** A reading as the browser golden records it (`readingRecord`). */
function recorded(reading: Reading): string {
  return readingRecord("json" in reading ? reading.json : reading);
}

/** `tree` as the engine's schema builds it, as JSON with its block ids left out: what a reading
 *  of a writing of it is compared with. */
function treeJSON(engine: HeadlessProofEditor, tree: DocumentJSON): string {
  const built = documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON;
  return JSON.stringify(withoutBlockIds(built));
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

describe("the mark-span rule", () => {
  type Span = {
    readonly html: string;
    readonly takenBy: readonly string[];
    readonly markSpan: boolean;
  };
  const spans: readonly Span[] = JSON.parse(readFileSync(MARK_SPANS_PATH, "utf8")).spans;

  for (const span of spans) {
    test(`is the union of the readers' recognizers for ${span.html}`, () => {
      const engineTakes = ["parseProofSpanToken", "parseDispatchSpanToken"];
      expect({
        markSpan: firstLineHtml.htmlMarkSpan(span.html),
        go: firstLineHtml.goTakesAsMark(span.html),
        engine: firstLineHtml.engineTakesAsMark(span.html),
      }).toEqual({
        markSpan: span.markSpan,
        go: span.takenBy.includes("parseAnchorMark"),
        engine: span.takenBy.some((recognizer) => engineTakes.includes(recognizer)),
      });
    });
  }
});

describe("the controls", () => {
  type Control = { readonly name: string; readonly pm_json: DocumentJSON };
  const controls: readonly Control[] = JSON.parse(
    readFileSync(CONTROLS_PATH, "utf8")
  ).comparisonFixtures;

  test("main's writings hold every control of the controls file", () => {
    const names = controls.map((control) => control.name);
    expect(main.controls.map((control) => control.name)).toEqual(names);
  });

  test("both writers write each control, and the live editor an html node under a mark, as at the base", async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const headless = headlessWriter(engine);
    const written: Writings[] = [];
    let underAMark: string | undefined;
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const live = liveWriter(handle);
        for (const { name, pm_json } of controls) {
          written.push({ name, live: live.write(pm_json), headless: headless.write(pm_json) });
        }
        // A transaction of its own, as a mark command's, keeps the mark on the html node that
        // every import (`setDocumentJSON` among them) takes off an inline leaf.
        const { state } = view;
        const content = documentFromJSON(state.schema, main.htmlUnderAMark.tree).content;
        view.dispatch(state.tr.replaceWith(0, state.doc.content.size, content));
        underAMark = handle.getMarkdown();
      },
      EDITOR_OPTIONS
    );
    expect(written).toEqual(
      main.controls.map(({ name, live, headless }) => ({ name, live, headless }))
    );
    expect(underAMark).toBe(main.htmlUnderAMark.live);
  });
});

describe("the directive-like line escape", () => {
  // The first-line rule wraps the paragraph and heading handlers the writer holds, and
  // ./directive-like-lines writes paragraphs and headings through an extension of the writer's,
  // whose handlers a handler named in remark-stringify's options would replace: each line that
  // reads as a directive keeps its backslash beside a hard break and inline HTML, on a line the
  // rule leaves, keeps with `[]()`, or writes again with the node as text. The colon stands before
  // a digit, which no unsafe pattern of the writer escapes, so only that module's escape keeps the
  // line from reading as a directive, which the engine refuses. Each row is a block, its writing by
  // both writers, and, where it is not the block, the block the engine reads that writing back as:
  // the composite value's node as text of its characters.
  const text = (value: string): DocumentJSON => ({ type: "text", text: value });
  const html = (value: string): DocumentJSON => ({ type: "html", attrs: { value } });
  const hardBreak: DocumentJSON = { type: "hardbreak" };
  const rows: readonly (readonly [string, DocumentJSON, string, DocumentJSON?])[] = [
    ["a paragraph", { type: "paragraph", content: [text(":1{b} y")] }, "\\:1{b} y\n"],
    [
      "a paragraph that opens with <div> and a hard break",
      { type: "paragraph", content: [html("<div>"), text(" x"), hardBreak, text(":1{b} y")] },
      "[]()<div> x\\\n\\:1{b} y\n",
    ],
    [
      "a paragraph that opens with <div>x</div> and a hard break",
      {
        type: "paragraph",
        content: [html("<div>x</div>"), text(" x"), hardBreak, text(":1{b} y")],
      },
      "\\<div>x\\</div> x\\\n\\:1{b} y\n",
      { type: "paragraph", content: [text("<div>x</div> x"), hardBreak, text(":1{b} y")] },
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
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const headless = headlessWriter(engine);
    type Row = readonly [name: string, live: string, headless: string, reading: string];
    const got: Row[] = [];
    const want: Row[] = [];
    await withMarksEditor(
      "",
      ({ handle }) => {
        const live = liveWriter(handle);
        for (const [name, block, written, read = block] of rows) {
          const tree: DocumentJSON = { type: "doc", content: [block] };
          const wanted = treeJSON(engine, { type: "doc", content: [read] });
          const liveWriting = live.write(tree);
          const headlessWriting = headless.write(tree);
          const readings = [liveWriting, headlessWriting].map((markdown) =>
            shown(engineRead(engine, markdown))
          );
          const readsBack = readings.every((reading) => reading === wanted);
          got.push([
            name,
            liveWriting,
            headlessWriting,
            readsBack ? "reads back" : readings.join(" | "),
          ]);
          want.push([name, written, written, "reads back"]);
        }
      },
      EDITOR_OPTIONS
    );
    expect(got).toEqual(want);
  });
});

describe("the first-write repair witnesses", () => {
  const text = (value: string): DocumentJSON => ({ type: "text", text: value });
  const html = (value: string): DocumentJSON => ({ type: "html", attrs: { value } });
  const hardBreak: DocumentJSON = { type: "hardbreak" };
  const after: DocumentJSON = { type: "paragraph", content: [text("After")] };
  const blocks: readonly DocumentJSON[] = [
    { type: "paragraph" },
    { type: "heading", attrs: { level: 1 } },
    { type: "heading", attrs: { level: 2 } },
  ];

  for (const value of ["<script\f>", "<PRE\fx", "<style\f"]) {
    test(`both writers substitute the form-feed raw start ${JSON.stringify(value)} without changing the block or later paragraph`, async () => {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const got: unknown[] = [];
      const want: unknown[] = [];
      await withMarksEditor(
        "",
        ({ handle }) => {
          for (const writer of [headlessWriter(engine), liveWriter(handle)]) {
            for (const block of blocks) {
              const tree: DocumentJSON = {
                type: "doc",
                content: [
                  { ...block, content: [html(value), text(" tail"), hardBreak, text("next")] },
                  after,
                ],
              };
              const expected: DocumentJSON = {
                type: "doc",
                content: [
                  { ...block, content: [text(`${value} tail`), hardBreak, text("next")] },
                  after,
                ],
              };
              const written = writer.write(tree);
              // The engine reads these lines as text either way: only the escaped `<` keeps
              // Goldmark, whose `\s` takes a form feed, from opening a raw-text block there.
              got.push([
                writer.name,
                block,
                written.split("\n", 1)[0],
                shown(engineRead(engine, written)),
              ]);
              want.push([writer.name, block, `\\${value} tail\\`, treeJSON(engine, expected)]);
            }
          }
        },
        EDITOR_OPTIONS
      );
      expect(got).toEqual(want);
    });
  }

  // A tag of kind 7 opens a block only with nothing but spaces or tabs after it on its line, so
  // `</kbd>` with its trailing space or tab is in R1 alone.
  const substitutions: readonly (readonly [string, readonly string[]])[] = [
    [
      "<div> ",
      [
        "alone",
        "before strong text",
        "before linked text",
        "before inline code",
        "before a hard break and next",
        "before the html node <i>",
      ],
    ],
    ["</kbd> ", ["alone"]],
    ["</kbd>\t", ["alone"]],
  ];

  for (const [value, followerNames] of substitutions) {
    test(`both writers substitute whitespace-ending HTML ${JSON.stringify(value)} and keep its followers and sublist separate`, async () => {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const witnesses = { ...grid, values: [{ html: value, class: "composite" as const }] };
      const row: GridRow = {
        value: 0,
        container: grid.containers.findIndex(
          ({ name }) => name === "in a bullet item before its sublist and a sibling"
        ),
        markdown: [],
      };
      const got: unknown[] = [];
      const want: unknown[] = [];
      await withMarksEditor(
        "",
        ({ handle }) => {
          for (const writer of [headlessWriter(engine), liveWriter(handle)]) {
            for (const name of followerNames) {
              const follower = grid.followers.findIndex((candidate) => candidate.name === name);
              const written = writer.write(rowTree(witnesses, row, follower));
              got.push([writer.name, name, shown(engineRead(engine, written))]);
              want.push([
                writer.name,
                name,
                treeJSON(engine, wantTree(witnesses, row, follower, true)),
              ]);
            }
          }
        },
        EDITOR_OPTIONS
      );
      expect(got).toEqual(want);
    });
  }

  for (const ending of [" ", "\t"]) {
    test(`both writers keep every character of a ${JSON.stringify(ending)}-ending follower in a block opening with preserved HTML`, async () => {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const got: unknown[] = [];
      const want: unknown[] = [];
      await withMarksEditor(
        "",
        ({ handle }) => {
          for (const writer of [headlessWriter(engine), liveWriter(handle)]) {
            for (const block of blocks) {
              const content = [
                html("<div>"),
                ...(block.type === "heading" ? [hardBreak] : []),
                text(`${block.type === "heading" ? "tail" : " tail"}${ending}`),
              ];
              const tree: DocumentJSON = {
                type: "doc",
                content: [{ ...block, content }, after],
              };
              const written = writer.write(tree);
              got.push([writer.name, block, shown(engineRead(engine, written))]);
              want.push([writer.name, block, treeJSON(engine, tree)]);
            }
          }
        },
        EDITOR_OPTIONS
      );
      expect(got).toEqual(want);
    });
  }

  test("both writers judge multiline HTML after the safe text before it on a hard break's line", async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    // The live editor's own text writer leaves the `#` of this whitespace-ending text unescaped,
    // so its first writing opens a heading on the line above `c">`; the safe second writing does
    // not, and must not keep the indentation chosen for that first writing.
    const tree: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [html("<div>"), hardBreak, text("# x "), html('<span a="b\nc">')],
        },
        after,
      ],
    };
    const got: unknown[] = [];
    await withMarksEditor(
      "",
      ({ handle }) => {
        for (const writer of [headlessWriter(engine), liveWriter(handle)]) {
          const written = writer.write(tree);
          got.push([writer.name, written, shown(engineRead(engine, written))]);
        }
      },
      EDITOR_OPTIONS
    );
    const written = '[]()<div>\\\n\\# x <span a="b\nc">\n\nAfter\n';
    const want = treeJSON(engine, tree);
    expect(got).toEqual([
      ["the headless engine", written, want],
      ["the live editor", written, want],
    ]);
  });

  test("the live writer keeps ordinary text-first space and tab bytes unchanged", async () => {
    const got: string[] = [];
    await withMarksEditor(
      "",
      ({ handle }) => {
        const writer = liveWriter(handle);
        for (const ending of [" ", "\t"]) {
          got.push(
            writer.write({
              type: "doc",
              content: [{ type: "paragraph", content: [text(`Q tail${ending}`)] }, after],
            })
          );
        }
      },
      EDITOR_OPTIONS
    );
    expect(got).toEqual(["Q tail \n\nAfter\n", "Q tail\t\n\nAfter\n"]);
  });
});

/** The tree after the second Enter and both writers' writing of it, for the browser golden. */
let secondEnter: BrowserGrid["enter"]["second"];

describe("the editor sequence", () => {
  const corpus = readFileSync(new URL(`corpus/${grid.enter.corpus}`, PMDOC_TESTDATA), "utf8");

  /** Puts the caret right after `Ctrl` and presses Enter. */
  function enterAfterCtrl(editor: MarksEditor): void {
    const { view } = editor;
    let caret = -1;
    view.state.doc.descendants((node, pos) => {
      if (node.isText && node.text?.endsWith("Ctrl")) caret = pos + node.nodeSize;
      return caret < 0;
    });
    expect(caret).toBeGreaterThan(0);
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
    editor.press("Enter");
  }

  /** The editor's tree, as the engine's schema builds it, without block ids (`treeJSON`). */
  function editorTree(engine: HeadlessProofEditor, editor: MarksEditor): string {
    return treeJSON(engine, editor.view.state.doc.toJSON() as DocumentJSON);
  }

  /** Whether `tree` holds an item whose paragraph is the html node `</kbd>` alone, followed by a
   *  bullet list whose item's paragraph is the text `Bravo`. */
  function bravoUnderTheKbdItem(tree: DocumentJSON): boolean {
    if (tree.type === "list_item") {
      const [paragraph, sublist] = tree.content ?? [];
      const kbd = paragraph?.content;
      const bravo = sublist?.content?.some(
        (item) => item.content?.[0]?.content?.[0]?.text === "Bravo"
      );
      if (
        kbd?.length === 1 &&
        kbd[0]?.type === "html" &&
        kbd[0].attrs?.value === "</kbd>" &&
        sublist?.type === "bullet_list" &&
        bravo === true
      )
        return true;
    }
    return (tree.content ?? []).some(bravoUnderTheKbdItem);
  }

  test("Enter after Ctrl leaves the golden's tree, and Enter again a tree both writers' writing of which reads back as it", async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const headless = headlessWriter(engine);
    await withMarksEditor(
      corpus,
      (editor) => {
        expect(editor.handle.getMarkdown()).toBe(main.corpus.live);
        enterAfterCtrl(editor);
        expect(editorTree(engine, editor)).toBe(treeJSON(engine, grid.enter.tree));

        editor.press("Enter");
        const tree = withoutBlockIds(editor.view.state.doc.toJSON() as DocumentJSON);
        expect(bravoUnderTheKbdItem(tree)).toBe(true);
        const want = treeJSON(engine, tree);
        const second = { tree, live: editor.handle.getMarkdown(), headless: headless.write(tree) };
        const readings = [second.live, second.headless].map((markdown) =>
          shown(engineRead(engine, markdown))
        );
        expect(readings).toEqual([want, want]);
        if (!UPDATE && committed !== undefined) expect(committed.enter.second).toEqual(second);
        secondEnter = second;
      },
      EDITOR_OPTIONS
    );
  });

  test("Undo after Enter gives back the loaded tree, written as at the base", async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const loaded = shown(engineRead(engine, corpus));
    expect(shown(engineRead(engine, main.corpus.live))).toBe(loaded);
    await withMarksEditor(
      corpus,
      (editor) => {
        enterAfterCtrl(editor);
        expect(editorTree(engine, editor)).not.toBe(loaded);
        editor.press("Mod-z");
        expect(editorTree(engine, editor)).toBe(loaded);
        expect(editor.handle.getMarkdown()).toBe(main.corpus.live);
      },
      EDITOR_OPTIONS
    );
  });
});

/** The engine both readings and the headless writer come from, and both browser writers. */
interface GridWriters {
  readonly engine: HeadlessProofEditor;
  readonly live: Writer;
  readonly headless: Writer;
}

describe("the grid", () => {
  /** The writers every test of the grid writes with, opened by the first that asks. */
  let opened: Promise<GridWriters> | undefined;
  const held = Promise.withResolvers<void>();
  let closed: Promise<void> = Promise.resolve();
  function gridWriters(): Promise<GridWriters> {
    opened ??= (async () => {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const live = Promise.withResolvers<Writer>();
      closed = withMarksEditor(
        "",
        ({ handle }) => {
          live.resolve(liveWriter(handle));
          return held.promise;
        },
        EDITOR_OPTIONS
      );
      closed.catch(live.reject);
      return { engine, live: await live.promise, headless: headlessWriter(engine) };
    })();
    return opened;
  }
  afterAll(async () => {
    held.resolve();
    await closed;
  });

  /** Each probe's writings by both writers, by `${container} ${follower}`. */
  const probeWritings = new Map<string, { readonly live: string; readonly headless: string }>();
  /** What the update writes. */
  const probes: BrowserWritings[] = [];
  const rows: (BrowserWritings | undefined)[] = new Array(grid.rows.length).fill(undefined);
  let enter: Omit<BrowserGrid["enter"], "second"> | undefined;
  /** Each writing a writer threw on, so that no golden is written. */
  const thrown: string[] = [];

  /** `writer`'s writing of `tree`, or "" and a line in `thrown` and in `mismatches` where it
   *  throws. */
  function write(name: string, writer: Writer, tree: DocumentJSON, mismatches: string[]): string {
    try {
      return writer.write(tree);
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      const line = `${name}: ${writer.name} throws: ${message}`;
      thrown.push(line);
      mismatches.push(line);
      return "";
    }
  }

  /** `writer`'s writing `first` of a tree it must read back as, `tree` (a row's in R1, the tree
   *  after Enter, the probe of a container with a following block), held to it, and the writer's
   *  second writings, of the engine's reading of `first` and of `tree`, which must agree. Without
   *  a soft break or a line feed in text after the node (`breaks`), the second writing is the
   *  first; with either, it reads back as `tree` and is written again as it is. Its answer is the
   *  second writing where it is not the first, and else "". */
  function holdToTree(
    engine: HeadlessProofEditor,
    name: string,
    writer: Writer,
    first: string,
    tree: DocumentJSON,
    breaks: boolean,
    mismatches: string[]
  ): string {
    const want = treeJSON(engine, tree);
    const reading = engineRead(engine, first);
    if (!("json" in reading) || reading.json !== want) {
      mismatches.push(
        `${name}: ${writer.name} writes ${JSON.stringify(first)}, which the engine reads as ${shown(reading)}, want ${want}`
      );
      return "";
    }
    const second = write(`${name}, written again`, writer, reading.tree, mismatches);
    const ofTree = write(`${name}, the tree written`, writer, tree, mismatches);
    if (ofTree !== second) {
      mismatches.push(
        `${name}: ${writer.name} writes the engine's reading of ${JSON.stringify(first)} as ${JSON.stringify(second)}, and the tree as ${JSON.stringify(ofTree)}`
      );
    }
    if (!breaks) {
      if (second !== first) {
        mismatches.push(
          `${name}: ${writer.name} writes ${JSON.stringify(first)}, and its reading as ${JSON.stringify(second)}`
        );
      }
    } else {
      const again = engineRead(engine, second);
      if (!("json" in again) || again.json !== want) {
        mismatches.push(
          `${name}: ${writer.name}'s second writing ${JSON.stringify(second)} reads as ${shown(again)}, want ${want}`
        );
      } else {
        const third = write(`${name}, written a third time`, writer, again.tree, mismatches);
        if (third !== second) {
          mismatches.push(
            `${name}: ${writer.name}'s third writing is ${JSON.stringify(third)}, its second ${JSON.stringify(second)}`
          );
        }
      }
    }
    return second === first ? "" : second;
  }

  /** Writes row `index` with both writers, holds each writing of both goldens in R1 to its tree,
   *  and records the engine's reading of each outside it. */
  function writeRow(
    { engine, live, headless }: GridWriters,
    index: number,
    row: GridRow,
    mismatches: string[]
  ): BrowserWritings {
    const value = grid.values[row.value]?.html ?? "";
    const taskBox = grid.containers[row.container]?.taskBox === true;
    const written = { live: [] as string[], headless: [] as string[] };
    const again = { live: [] as string[], headless: [] as string[] };
    const records = { go: [] as string[], live: [] as string[], headless: [] as string[] };
    for (const [at, follower] of followersOf(grid, row).entries()) {
      const name = `row ${index + 1}, ${rowName(grid, row.value, row.container, follower)}`;
      const tree = rowTree(grid, row, follower);
      const breaks = grid.followers[follower]?.breaks === true;
      const liveWriting = write(name, live, tree, mismatches);
      const headlessWriting = write(name, headless, tree, mismatches);
      written.live.push(liveWriting);
      written.headless.push(headlessWriting);

      // Each writer's verdict on its own line: the value, then what it writes after a probe's
      // text there.
      const probe = probeWritings.get(`${row.container} ${follower}`);
      if (probe === undefined) throw new Error(`${name}: no probe was written before it`);
      const liveLine = value + firstLineRest(grid, probe.live);
      const headlessLine = value + firstLineRest(grid, probe.headless);
      const inR1 = !taskBox && firstLineHtml.opensHtmlBlock(liveLine);
      if (!taskBox && firstLineHtml.opensHtmlBlock(headlessLine) !== inR1) {
        mismatches.push(
          `${name}: the live editor's line ${JSON.stringify(liveLine)} and the headless engine's ${JSON.stringify(headlessLine)} are judged apart`
        );
      }
      if (grid.editorVerdicts) {
        const goR1 = verdictAt(row.editorR1, at);
        if (goR1 !== inR1) {
          mismatches.push(
            `${name}: the browser writers judge their line ${JSON.stringify(liveLine)} in R1: ${inR1}, Go's test: ${goR1}`
          );
        }
        if (!firstLineHtml.engineOpensHtmlBlock(liveLine)) {
          const goldmark = firstLineHtml.goldmarkOnlyOpens(liveLine);
          const goOpens = verdictAt(row.goOpens, at);
          if (goldmark !== goOpens) {
            mismatches.push(
              `${name}: the goldmark rule opens a block on ${JSON.stringify(liveLine)}: ${goldmark}, Go's reader: ${goOpens}`
            );
          }
        }
      }

      // Go's writings, held to Go's tree where Go's line is in R1.
      const goWriting = row.markdown[at] ?? "";
      if (verdictAt(row.r1, at)) {
        const want = treeJSON(engine, wantTree(grid, row, follower, false));
        for (const markdown of [goWriting, row.again?.[at] ?? ""]) {
          if (markdown === "") continue;
          const reading = shown(engineRead(engine, markdown));
          if (reading !== want) {
            mismatches.push(
              `${name}: Go writes ${JSON.stringify(markdown)}, which the engine reads as ${reading}, want ${want}`
            );
          }
        }
        records.go.push("");
      } else {
        records.go.push(recorded(engineRead(engine, goWriting)));
      }

      // The browser writers' writings, held to their tree where their line is in R1.
      if (inR1) {
        const want = wantTree(grid, row, follower, true);
        again.live.push(holdToTree(engine, name, live, liveWriting, want, breaks, mismatches));
        again.headless.push(
          holdToTree(engine, name, headless, headlessWriting, want, breaks, mismatches)
        );
        records.live.push("");
        records.headless.push("");
      } else {
        again.live.push("");
        again.headless.push("");
        records.live.push(recorded(engineRead(engine, liveWriting)));
        records.headless.push(recorded(engineRead(engine, headlessWriting)));
      }
    }
    const some = (list: readonly string[]): boolean => list.some((entry) => entry !== "");
    return {
      live: written.live,
      headless: written.headless,
      ...(some(again.live) ? { liveAgain: again.live } : {}),
      ...(some(again.headless) ? { headlessAgain: again.headless } : {}),
      ...(some(records.go) || some(records.live) || some(records.headless)
        ? { engine: records }
        : {}),
    };
  }

  test("the browser golden was written from the Go golden's inputs, probe for probe and row for row", () => {
    if (UPDATE) return;
    expect(committed).toBeDefined();
    expect({
      inputs: committed?.inputs,
      probes: committed?.probes.length,
      rows: committed?.rows.length,
    }).toEqual({ inputs: grid.inputs, probes: grid.probes.length, rows: grid.rows.length });
  });

  test("both writers write every probe as the browser golden holds it", async () => {
    const { live, headless } = await gridWriters();
    const mismatches: string[] = [];
    for (const [index, probe] of grid.probes.entries()) {
      const writings = { live: [] as string[], headless: [] as string[] };
      for (const follower of followersOf(grid, probe)) {
        const name = `probe ${index + 1}, ${rowName(grid, undefined, probe.container, follower)}`;
        const tree = probeTree(grid, probe.container, follower);
        const written = {
          live: write(name, live, tree, mismatches),
          headless: write(name, headless, tree, mismatches),
        };
        writings.live.push(written.live);
        writings.headless.push(written.headless);
        probeWritings.set(`${probe.container} ${follower}`, written);
      }
      probes.push(writings);
      const pinned = committed?.probes[index];
      if (
        !UPDATE &&
        committed !== undefined &&
        JSON.stringify(writings) !== JSON.stringify(pinned)
      ) {
        mismatches.push(
          `probe ${index + 1}: ${JSON.stringify(writings)}, the golden ${JSON.stringify(pinned)}`
        );
      }
    }
    expect(mismatches).toEqual([]);
  });

  // The probe of a container with a following block reads back as it from every writer, in the
  // engine here and in Go's reader in pmdoc's test, and each browser writer writes its reading
  // again as it is: where it did not, the container's input would hold a field no writer keeps
  // (htmlFirstLineProbeInputs in pmdoc's html_first_line_grid_test.go).
  test("every writer's writing of the probe of each container with a following block reads back in the engine as the probe", async () => {
    const { engine, live, headless } = await gridWriters();
    const mismatches: string[] = [];
    for (const [index, probe] of grid.probes.entries()) {
      if (grid.containers[probe.container]?.block === undefined) continue;
      for (const [at, follower] of followersOf(grid, probe).entries()) {
        const name = `probe ${index + 1}, ${rowName(grid, undefined, probe.container, follower)}`;
        const tree = probeTree(grid, probe.container, follower);
        const want = treeJSON(engine, tree);
        const goWriting = probe.markdown[at] ?? "";
        const goReading = shown(engineRead(engine, goWriting));
        if (goReading !== want) {
          mismatches.push(
            `${name}: Go writes the probe as ${JSON.stringify(goWriting)}, which the engine reads as ${goReading}, want ${want}`
          );
        }
        const written = probeWritings.get(`${probe.container} ${follower}`);
        if (written === undefined) throw new Error(`${name}: no probe was written before it`);
        holdToTree(engine, name, live, written.live, tree, false, mismatches);
        holdToTree(engine, name, headless, written.headless, tree, false, mismatches);
      }
    }
    expect(mismatches).toEqual([]);
  });

  for (let start = 0; start < grid.rows.length; start += GRID_CHUNK) {
    const end = Math.min(start + GRID_CHUNK, grid.rows.length);
    test(`both writers write rows ${start + 1} to ${end} as the browser golden holds them, and the engine reads every writing`, async () => {
      const writers = await gridWriters();
      const mismatches: string[] = [];
      for (let index = start; index < end; index++) {
        const row = grid.rows[index];
        if (row === undefined) continue;
        const writings = writeRow(writers, index, row, mismatches);
        rows[index] = writings;
        const pinned = committed?.rows[index];
        if (
          !UPDATE &&
          committed !== undefined &&
          JSON.stringify(writings) !== JSON.stringify(pinned)
        ) {
          mismatches.push(
            `row ${index + 1}: ${JSON.stringify(writings)}, the golden ${JSON.stringify(pinned)}`
          );
        }
      }
      expect(mismatches).toEqual([]);
    });
  }

  test("both writers write the tree after Enter, which the engine reads back, as the browser golden holds it", async () => {
    const { engine, live, headless } = await gridWriters();
    const mismatches: string[] = [];
    const name = "the tree after Enter";
    const tree = grid.enter.tree;
    const want = treeJSON(engine, tree);
    const probe = enterProbe(grid, tree);
    const written = {
      live: write(name, live, tree, mismatches),
      headless: write(name, headless, tree, mismatches),
      probeLive: write(`${name}'s probe`, live, probe, mismatches),
      probeHeadless: write(`${name}'s probe`, headless, probe, mismatches),
    };
    for (const writing of [written.probeLive, written.probeHeadless]) {
      if (!firstLineHtml.opensHtmlBlock(`</kbd>${firstLineRest(grid, writing)}`)) {
        mismatches.push(
          `${name}: the probe's writing ${JSON.stringify(writing)} puts </kbd> on a line that opens no block of HTML`
        );
      }
    }
    const goReading = shown(engineRead(engine, grid.enter.markdown));
    if (goReading !== want) {
      mismatches.push(
        `${name}: Go writes ${JSON.stringify(grid.enter.markdown)}, which the engine reads as ${goReading}`
      );
    }
    const liveAgain = holdToTree(engine, name, live, written.live, tree, false, mismatches);
    const headlessAgain = holdToTree(
      engine,
      name,
      headless,
      written.headless,
      tree,
      false,
      mismatches
    );
    enter = {
      live: written.live,
      headless: written.headless,
      ...(liveAgain === "" ? {} : { liveAgain }),
      ...(headlessAgain === "" ? {} : { headlessAgain }),
      probeLive: written.probeLive,
      probeHeadless: written.probeHeadless,
    };
    if (!UPDATE && committed !== undefined) {
      const { second: _, ...pinned } = committed.enter;
      if (JSON.stringify(enter) !== JSON.stringify(pinned)) {
        mismatches.push(`${name}: ${JSON.stringify(enter)}, the golden ${JSON.stringify(pinned)}`);
      }
    }
    expect(mismatches).toEqual([]);
  });

  test.if(UPDATE)("writes the browser golden from every writing of every probe and row", () => {
    expect(thrown).toEqual([]);
    expect(rows.flatMap((row, index) => (row === undefined ? [index + 1] : []))).toEqual([]);
    expect(probes.length).toBe(grid.probes.length);
    expect(enter).toBeDefined();
    expect(secondEnter).toBeDefined();
    const line = (item: unknown): string => `    ${JSON.stringify(item)}`;
    writeFileSync(
      BROWSER_GRID_PATH,
      [
        "{",
        `  "inputs": ${JSON.stringify(grid.inputs)},`,
        '  "probes": [',
        probes.map(line).join(",\n"),
        "  ],",
        '  "rows": [',
        rows.map(line).join(",\n"),
        "  ],",
        `  "enter": ${JSON.stringify({ ...enter, second: secondEnter })}`,
        "}",
        "",
      ].join("\n")
    );
  });
});
