/**
 * A paste puts into the document what the writer pasted (INFRA-4848, R3). A pasted text goes in as
 * the engine reads that text when it loads a document: the headless engine's
 * `createHeadlessProof({ blockSchema }).parseMarkdown(text)`, with the document service's block
 * schema, which the pmdoc parity rows hold Go's reader to. Each row pastes on an empty top-level
 * line of the editor Dispatch runs, through the clipboard plugin's own `handlePaste`
 * (`tests/paste.ts`), with `globalThis.fetch` replaced by one that fails the row, since the editor
 * sends no paste to the server.
 *
 * A pasted tree is compared with the engine's reading with block ids set aside, which each parse
 * mints afresh, and with the differences R3 keeps set aside, each named where it is set aside:
 * a heading's `id` and a list item's `label` and `listType` (`SET_ASIDE`), a soft line break,
 * which a paste puts in as a hard break, and a typed block's server attributes, which an upload
 * resets. No other attribute, and no node, text or mark, is set aside.
 */

import { afterEach, beforeEach, expect, test } from "bun:test";
import type { Mark, Node as ProseMirrorNode, ResolvedPos } from "@milkdown/kit/prose/model";
import { Slice } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as proseView from "@milkdown/kit/prose/view";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema as blockSchema, blocks } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import {
  cellPositions,
  pasteClipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";

const engine = createHeadlessProof({ blockSchema });

/** The engine's reading of `markdown`, as a document's load reads it. */
async function engineReading(markdown: string): Promise<ProseMirrorNode> {
  return (await engine).parseMarkdown(markdown);
}

const realFetch = globalThis.fetch;
let fetched: string[] = [];

beforeEach(() => {
  fetched = [];
  globalThis.fetch = ((input: unknown) => {
    fetched.push(String(input));
    return Promise.reject(new Error(`a paste fetched ${String(input)}`));
  }) as unknown as typeof fetch;
});

afterEach(() => {
  globalThis.fetch = realFetch;
  expect(fetched, "the editor sends no paste to the server").toEqual([]);
});

/** Node attributes set aside, by node type. */
type SetAside = Readonly<Record<string, readonly string[]>>;

/**
 * The attributes in which a pasted tree still differs from the engine's reading, each for a cause
 * that is no part of the paste: the live editor's heading id plugin sets a heading's `id` after
 * any change, where the engine, which has no view, leaves it empty; and the live reader numbers an
 * ordered list's items (`label`, `listType`), which the engine leaves at their defaults.
 */
const SET_ASIDE: SetAside = {
  heading: ["id"],
  list_item: ["label", "listType"],
};

/** A typed block's attributes the server owns (`server` in the block schema), by type. */
const SERVER_ATTRIBUTES: SetAside = Object.fromEntries(
  blockSchema.types.map((type) => [
    type.name,
    Object.entries(type.attributes)
      .filter(([, attribute]) => attribute.server === true)
      .map(([name]) => name),
  ])
);

type NodeJson = { type: string; attrs?: Record<string, unknown>; content?: NodeJson[] };

/** `doc` as JSON without its block ids, the `SET_ASIDE` attributes, and those `also` names. */
function comparable(doc: ProseMirrorNode, also: SetAside = {}): NodeJson {
  const strip = (node: NodeJson): NodeJson => {
    const attrs = { ...node.attrs };
    delete attrs[BLOCK_ID_ATTR];
    for (const name of [...(SET_ASIDE[node.type] ?? []), ...(also[node.type] ?? [])]) {
      delete attrs[name];
    }
    return { ...node, attrs, content: node.content?.map(strip) };
  };
  return strip(doc.toJSON() as NodeJson);
}

/** Runs `run` in the editor Dispatch runs, with the document service's block schema, seeded with
 *  `markdown` (empty by default: one empty line). */
function inEditor(markdown: string, run: (editor: MarksEditor) => void): Promise<void> {
  return withMarksEditor(markdown, run, { blockSchema });
}

/** The document after a paste of `text` as plain text on an empty line of an empty document. */
async function pasted(text: string): Promise<ProseMirrorNode> {
  let doc: ProseMirrorNode | undefined;
  await inEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pastePlainText(view, text));
    doc = view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no paste");
  return doc;
}

/** Each inline node of `doc` with the marks `name` names on it. */
function marksNamed(doc: ProseMirrorNode, name: string): Mark[] {
  const found: Mark[] = [];
  doc.descendants((node) => {
    found.push(...node.marks.filter((mark) => mark.type.name === name));
    return true;
  });
  return found;
}

/** The `href` of each link mark in `doc`, in document order. */
function linkTargets(doc: ProseMirrorNode): string[] {
  return marksNamed(doc, "link").map((mark) => String(mark.attrs.href));
}

/** The value of each inline `html` node in `doc`, in document order. */
function inlineHtml(doc: ProseMirrorNode): string[] {
  const values: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "html") values.push(String(node.attrs.value));
    return true;
  });
  return values;
}

/** Each column's alignment in each table of `doc`, as its header row's cells hold it. */
function columnAlignments(doc: ProseMirrorNode): unknown[][] {
  const tables: unknown[][] = [];
  doc.descendants((node) => {
    if (node.type.name !== "table_header_row") return true;
    tables.push(node.children.map((cell) => cell.attrs.alignment));
    return false;
  });
  return tables;
}

/** Opens an empty line after the document's last line, as a reader does with Enter. */
function openLineAtEnd({ press, view }: MarksEditor): void {
  placeCaret(view, view.state.doc.content.size - 1);
  press("Enter");
}

const LINK = "[a](dispatch://CORE-1/spec)";
const ALIGNED_TABLE = "| l | c | r | n |\n| :-- | :-: | --: | --- |\n| 1 | 2 | 3 | 4 |";

/** The texts an upload stores as the engine reads them, and which a paste puts in alike. */
const ENGINE_READINGS = ["> - Hello world", ALIGNED_TABLE, "Hello<br>world", LINK];

for (const text of ENGINE_READINGS) {
  test(`a paste of ${JSON.stringify(text)} is the engine's reading of it`, async () => {
    expect(comparable(await pasted(text))).toEqual(comparable(await engineReading(text)));
  });
}

test("a pasted table keeps each column's alignment, the column aligned nowhere included", async () => {
  expect(columnAlignments(await pasted(ALIGNED_TABLE))).toEqual([
    ["left", "center", "right", null],
  ]);
});

test("a pasted Dispatch link keeps its target", async () => {
  expect(linkTargets(await pasted(LINK))).toEqual(["dispatch://CORE-1/spec"]);
});

test("a pasted soft line break is a hard break, as main's paste makes it", async () => {
  // The one difference from the engine's reading of the text: the engine reads the soft break as
  // a space, and a paste keeps each pasted line the line the editor shows. The tree is the
  // engine's reading of the same lines with the break written as a hard break.
  const doc = await pasted("First\nSecond");
  expect(blocks(doc)).toEqual([["paragraph", "First\nSecond"]]);
  expect(doc.child(0).child(1).type.name).toBe("hardbreak");
  expect(comparable(doc)).toEqual(comparable(await engineReading("First\\\nSecond")));
});

for (const text of ["_x_ beside agent-hosts@example.com", "__y__"]) {
  test(`a paste of ${JSON.stringify(text)} marks its emphasis with *, as the engine and Go read it`, async () => {
    const doc = await pasted(text);
    const marks = [...marksNamed(doc, "emphasis"), ...marksNamed(doc, "strong")];
    expect(marks.length).toBeGreaterThan(0);
    expect(marks.map((mark) => mark.attrs.marker)).toEqual(marks.map(() => "*"));
    expect(comparable(doc)).toEqual(comparable(await engineReading(text)));
  });
}

/** An answered decision as a past version's text carries it: the server writes every attribute
 *  (the text of `ANSWERED_ASK` in `tests/typed-block-drawing.test.ts`). */
const ANSWERED_ASK =
  ':::ask{#a1 urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-01T00:00:00Z" selected="[&#x22;Option A&#x22;]"}\nWhich one?\n\n- Option A\n- Option B\n:::\n';

test("a pasted answered ask holds its server attributes at their defaults, as an upload stores it", async () => {
  const doc = await pasted(ANSWERED_ASK);
  const ask = doc.child(0);
  expect(ask.type.name).toBe("ask");
  // The client's own attributes are as written.
  expect(ask.attrs.urgency).toBe("med");
  expect(ask.attrs.multiple).toBe(false);
  const askType = doc.type.schema.nodes.ask;
  if (askType === undefined) throw new Error("the schema has no ask");
  for (const name of SERVER_ATTRIBUTES.ask ?? []) {
    expect(ask.attrs[name], name).toEqual(askType.spec.attrs?.[name]?.default);
  }
  // The engine keeps them as written; an upload discards them for the ask row's.
  expect(comparable(doc, SERVER_ATTRIBUTES)).toEqual(
    comparable(await engineReading(ANSWERED_ASK), SERVER_ATTRIBUTES)
  );
});

const FRONT_MATTER = "---\ntitle: a\n---\nbody";

test("a text opening with front matter, pasted after a paragraph, reads as a fragment that does not open a document", async () => {
  // Go reads such a fragment with no front matter (`pmdoc.ParseFragment(markdown, false, …)`):
  // a thematic break, and `title: a` underlined by `---`, a heading.
  let doc: ProseMirrorNode | undefined;
  await inEditor("Lead", (editor) => {
    openLineAtEnd(editor);
    withHTMLElementGlobal(() => pastePlainText(editor.view, FRONT_MATTER));
    doc = editor.view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no paste");
  expect(blocks(doc)).toEqual([
    ["paragraph", "Lead"],
    ["hr", ""],
    ["heading", "title: a"],
    ["paragraph", "body"],
  ]);
  expect(comparable(doc)).toEqual(comparable(await engineReading(`Lead\n\n${FRONT_MATTER}`)));
});

test("a text opening with front matter, pasted into an empty document, is its front matter", async () => {
  const doc = await pasted(FRONT_MATTER);
  expect(blocks(doc)).toEqual([
    ["frontmatter", "---\ntitle: a\n---"],
    ["paragraph", "body"],
  ]);
  expect(comparable(doc)).toEqual(comparable(await engineReading(FRONT_MATTER)));
});

test("a pasted <br> on a line of its own is an empty line, as main reads it", async () => {
  const doc = await pasted("Text\n\n<br>\n\nmore");
  expect(blocks(doc)).toEqual([
    ["paragraph", "Text"],
    ["paragraph", ""],
    ["paragraph", "more"],
  ]);
  expect(doc.child(1).childCount).toBe(0);
});

test("setMarkdown keeps a <br> inside a line", async () => {
  let doc: ProseMirrorNode | undefined;
  await inEditor("", ({ handle, view }) => {
    handle.setMarkdown("Hello<br>world");
    doc = view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no markdown");
  expect(inlineHtml(doc)).toEqual(["<br>"]);
  expect(comparable(doc)).toEqual(comparable(await engineReading("Hello<br>world")));
});

/** The document after a suggestion to replace the whole of `markdown`'s one line with
 *  `replacement` is accepted. */
async function accepted(markdown: string, replacement: string): Promise<ProseMirrorNode> {
  let doc: ProseMirrorNode | undefined;
  await inEditor(markdown, ({ view }) => {
    const range = { from: 1, to: 1 + markdown.length };
    const suggestion = suggestReplace(view, markdown, "bob", replacement, range);
    if (suggestion === null) throw new Error("the suggestion was not written");
    expect(accept(view, suggestion.id)).toBe(true);
    doc = view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no suggestion");
  return doc;
}

test("an accepted suggestion keeps a <br> inside a line", async () => {
  const doc = await accepted("Replace me", "Hello<br>world");
  expect(inlineHtml(doc)).toEqual(["<br>"]);
  expect(doc.textContent).toBe("Helloworld");
});

/** The document after a paste of `html` (with `text` as its plain-text flavour) on an empty line. */
async function pastedHtml(html: string, text: string): Promise<ProseMirrorNode> {
  let doc: ProseMirrorNode | undefined;
  await inEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pasteHtml(view, html, text));
    doc = view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no paste");
  return doc;
}

test("a Dispatch link pasted as HTML from a page the editor drew keeps its target", async () => {
  const doc = await pastedHtml(
    '<p><a href="" data-dispatch-href="dispatch://CORE-1/spec">a</a></p>',
    "a"
  );
  expect(doc.textContent).toBe("a");
  expect(linkTargets(doc)).toEqual(["dispatch://CORE-1/spec"]);
});

test("a reference pasted as HTML from a comment Dispatch drew keeps its target", async () => {
  // A comment, a message or an ask body draws a reference with the dashboard's path in `href`
  // and the target in `data-dispatch-ref` (packages/dispatch/web/src/features/refs/RefLink.tsx).
  const doc = await pastedHtml(
    '<a href="/issues/CORE-1/spec" data-dispatch-ref="dispatch://CORE-1/spec">CORE-1 spec</a>',
    "CORE-1 spec"
  );
  expect(doc.textContent).toBe("CORE-1 spec");
  expect(linkTargets(doc)).toEqual(["dispatch://CORE-1/spec"]);
});

test("a paste the creation gate refuses is refused, and a paste after a refused one pastes", async () => {
  await inEditor("", ({ view }) => {
    // `merges` is staged: the document service's schema 11 reads it and creates it from 12 on.
    expect(() =>
      withHTMLElementGlobal(() =>
        pastePlainText(view, ':::plan_task{#t1 merges="true"}\nDo it.\n:::')
      )
    ).toThrow(
      'this editor cannot write "true" into typed block "plan_task" attribute "merges" yet'
    );
    // A mark span of a kind the schema has no parser for, which the reader refuses mid-parse.
    expect(() => pastePlainText(view, 'see <span data-dispatch="bogus">this</span> now')).toThrow();
    expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);

    withHTMLElementGlobal(() => pastePlainText(view, "and another"));
    expect(blocks(view.state.doc)).toEqual([["paragraph", "and another"]]);
  });
});

/** prosemirror-view's own clipboard parser, as `tests/paste.ts` reads it: marked `@internal`, so
 *  the type re-export omits it, while the runtime export is there. */
const parseFromClipboard = (
  proseView as unknown as {
    __parseFromClipboard: (
      view: EditorView,
      text: string,
      html: string | null,
      plainText: boolean,
      context: ResolvedPos
    ) => Slice | null;
  }
).__parseFromClipboard;

/**
 * A paste with Shift held, as prosemirror-view's `doPaste` makes it: the view reads the clipboard
 * as plain text (`preferPlain`), offers that slice to every `handlePaste`, and inserts it itself
 * when none takes it.
 */
function pasteWithShift(view: EditorView, html: string, text: string): void {
  const event = {
    clipboardData: {
      getData: (type: string) => (type === "text/html" ? html : type === "text/plain" ? text : ""),
    },
  } as unknown as ClipboardEvent;
  const slice = parseFromClipboard(
    view,
    text,
    html === "" ? null : html,
    true,
    view.state.selection.$from
  );
  if (
    view.someProp("handlePaste", (handlePaste) => handlePaste(view, event, slice ?? Slice.empty))
  ) {
    return;
  }
  if (slice) view.dispatch(view.state.tr.replaceSelection(slice));
}

/** A drop of `text`: prosemirror-view reads it as its own plain text, and no clipboard handler
 *  takes a drop. */
function dropText(view: EditorView, text: string): void {
  const slice = parseFromClipboard(view, text, null, false, view.state.selection.$from);
  if (slice) view.dispatch(view.state.tr.replaceSelection(slice));
}

/** `text` typed one character at a time, each offered to the input rules first. */
function typeText(view: EditorView, text: string): void {
  for (const character of text) {
    const { from, to } = view.state.selection;
    const insert = () => view.state.tr.insertText(character, from, to);
    if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, character, insert))) {
      view.dispatch(insert());
    }
  }
}

const TABLE = "| a | b |\n| --- | --- |\n| c | d |";

/** The position of the end of the text of `table`'s cell reading `text`. */
function endOfCell(view: EditorView, text: string): number {
  const cell = cellPositions(view).find((candidate) => candidate.text === text);
  if (cell === undefined)
    throw new Error(`the table holds no cell reading ${JSON.stringify(text)}`);
  return cell.pos + 2 + text.length;
}

function cellAt(view: EditorView, text: string): number {
  const cell = cellPositions(view).find((candidate) => candidate.text === text);
  if (cell === undefined)
    throw new Error(`the table holds no cell reading ${JSON.stringify(text)}`);
  return cell.pos;
}

interface WayIn {
  /** How a person's text enters the editor. */
  readonly way: string;
  /** What reads it. */
  readonly readsThrough: string;
  /** Whether R3 changes what it puts in. */
  readonly changed: boolean;
  /** One paste of that way, and what it puts in. */
  readonly run: () => Promise<void>;
}

/**
 * The ways a person's text enters the editor (plan section 6's table), one paste each. The ways R3
 * changes fail at main, and the ways it leaves pass at main and at the head.
 */
const WAYS_IN: readonly WayIn[] = [
  {
    way: "a paste of text at a caret",
    readsThrough: "the plugin's handlePaste, parsePlainText",
    changed: true,
    run: async () => {
      const doc = await pasted(ALIGNED_TABLE);
      expect(comparable(doc)).toEqual(comparable(await engineReading(ALIGNED_TABLE)));
    },
  },
  {
    way: "a paste of text at a caret in a table cell",
    readsThrough: "pasteIntoTable, parsePlainText",
    changed: true,
    run: () =>
      inEditor(TABLE, ({ view }) => {
        placeCaret(view, endOfCell(view, "c"));
        withHTMLElementGlobal(() => pasteClipboard(view, { text: LINK }));
        // Flattened into the cell's one line, as main flattens it.
        expect(cellPositions(view).map(({ text }) => text)).toEqual(["a", "b", "ca", "d"]);
        expect(linkTargets(view.state.doc)).toEqual(["dispatch://CORE-1/spec"]);
      }),
  },
  {
    way: "a paste of text onto selected cells",
    readsThrough: "pasteIntoTable's CellSelection branch",
    changed: false,
    run: () =>
      inEditor(TABLE, ({ view }) => {
        selectCells(view, cellAt(view, "c"), cellAt(view, "d"));
        withHTMLElementGlobal(() => pasteClipboard(view, { text: `${LINK}\tx` }));
        // The clipboard's tab-separated cells, one line a cell, each as the text it is.
        expect(cellPositions(view).map(({ text }) => text)).toEqual(["a", "b", LINK, "x"]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
  {
    way: "an accepted suggestion",
    readsThrough: "parserCtx",
    changed: true,
    run: async () => {
      expect(inlineHtml(await accepted("Replace me", "Hello<br>world"))).toEqual(["<br>"]);
    },
  },
  {
    way: "setMarkdown (a past version, a priority's description)",
    readsThrough: "remarkCtx",
    changed: true,
    run: () =>
      inEditor("", ({ handle, view }) => {
        handle.setMarkdown("Hello<br>world");
        expect(inlineHtml(view.state.doc)).toEqual(["<br>"]);
      }),
  },
  {
    way: "a paste of HTML",
    readsThrough: "the schema's DOM parser",
    changed: true,
    run: async () => {
      const doc = await pastedHtml(
        '<p><a href="" data-dispatch-href="dispatch://CORE-1/spec">a</a></p>',
        "a"
      );
      expect(linkTargets(doc)).toEqual(["dispatch://CORE-1/spec"]);
    },
  },
  {
    way: "a paste with Shift held while the clipboard holds HTML",
    readsThrough: "prosemirror-view's plain slice of the clipboard's text",
    changed: false,
    run: () =>
      inEditor("", ({ view }) => {
        withHTMLElementGlobal(() => pasteWithShift(view, `<p>${LINK}</p>`, LINK));
        expect(blocks(view.state.doc)).toEqual([["paragraph", LINK]]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
  {
    way: "a paste with Shift held and no HTML on the clipboard",
    readsThrough: "the patched handlePaste, parsePlainText",
    changed: true,
    run: () =>
      inEditor("", ({ view }) => {
        withHTMLElementGlobal(() => pasteWithShift(view, "", ALIGNED_TABLE));
        expect(columnAlignments(view.state.doc)).toEqual([["left", "center", "right", null]]);
      }),
  },
  {
    way: "a drop of text",
    readsThrough: "ProseMirror's own path",
    changed: false,
    run: () =>
      inEditor("", ({ view }) => {
        dropText(view, LINK);
        expect(blocks(view.state.doc)).toEqual([["paragraph", LINK]]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
  {
    way: "typing",
    readsThrough: "the input rules",
    changed: false,
    run: () =>
      inEditor("", ({ view }) => {
        typeText(view, LINK);
        expect(blocks(view.state.doc)).toEqual([["paragraph", LINK]]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
];

for (const { changed, readsThrough, run, way } of WAYS_IN) {
  test(
    `the ways in: ${way}, read through ${readsThrough}, ${changed ? "takes R3's reading" : "keeps main's"}`,
    run
  );
}
