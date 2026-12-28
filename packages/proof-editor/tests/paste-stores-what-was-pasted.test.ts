import { afterEach, beforeEach, expect, test } from "bun:test";
import type { Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { serverBlockSchema as blockSchema, blocks } from "./block-schema-fixture";
import { type MarksEditor, typeKeys, withMarksEditor } from "./marks-editor";
import {
  cellAt,
  cellPositions,
  parseFromClipboard,
  pasteClipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";

const engine = createHeadlessProof({ blockSchema });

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

type SetAside = Readonly<Record<string, readonly string[]>>;

const SET_ASIDE: SetAside = {
  heading: ["id"],
  list_item: ["label", "listType"],
};

const SERVER_ATTRIBUTES: SetAside = Object.fromEntries(
  blockSchema.types.map((type) => [
    type.name,
    Object.entries(type.attributes)
      .filter(([, attribute]) => attribute.server === true)
      .map(([name]) => name),
  ])
);

type NodeJson = { type: string; attrs?: Record<string, unknown>; content?: NodeJson[] };

function comparable(doc: ProseMirrorNode, also: SetAside = {}): NodeJson {
  const strip = (node: NodeJson): NodeJson => {
    const attrs = { ...node.attrs };
    delete attrs[BLOCK_ID_ATTR];
    for (const name of [...(SET_ASIDE[node.type] ?? []), ...(also[node.type] ?? [])]) {
      delete attrs[name];
    }
    return { ...node, attrs, content: node.content?.map(strip) };
  };
  return strip(withNullAlignmentsAsNone(doc).toJSON() as NodeJson);
}

function inEditor(markdown: string, run: (editor: MarksEditor) => void): Promise<void> {
  return withMarksEditor(markdown, run, { blockSchema });
}

async function pasted(text: string): Promise<ProseMirrorNode> {
  let doc: ProseMirrorNode | undefined;
  await inEditor("", ({ view }) => {
    withHTMLElementGlobal(() => pastePlainText(view, text));
    doc = view.state.doc;
  });
  if (doc === undefined) throw new Error("the editor read no paste");
  return doc;
}

function marksNamed(doc: ProseMirrorNode, name: string): Mark[] {
  const found: Mark[] = [];
  doc.descendants((node) => {
    found.push(...node.marks.filter((mark) => mark.type.name === name));
    return true;
  });
  return found;
}

function linkTargets(doc: ProseMirrorNode): string[] {
  return marksNamed(doc, "link").map((mark) => String(mark.attrs.href));
}

function inlineHtml(doc: ProseMirrorNode): string[] {
  const values: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "html") values.push(String(node.attrs.value));
    return true;
  });
  return values;
}

function columnAlignments(doc: ProseMirrorNode): unknown[][] {
  const tables: unknown[][] = [];
  doc.descendants((node) => {
    if (node.type.name !== "table_header_row") return true;
    tables.push(node.children.map((cell) => cell.attrs.alignment));
    return false;
  });
  return tables;
}

function openLineAtEnd({ press, view }: MarksEditor): void {
  placeCaret(view, view.state.doc.content.size - 1);
  press("Enter");
}

const LINK = "[a](dispatch://CORE-1/spec)";
const ALIGNED_TABLE = "| l | c | r | n |\n| :-- | :-: | --: | --- |\n| 1 | 2 | 3 | 4 |";

const ENGINE_READINGS = ["> - Hello world", ALIGNED_TABLE, "Hello<br>world", LINK];

for (const text of ENGINE_READINGS) {
  test(`a paste of ${JSON.stringify(text)} is the engine's reading of it`, async () => {
    expect(comparable(await pasted(text))).toEqual(comparable(await engineReading(text)));
  });
}

test("a pasted table keeps each column's alignment, the column aligned nowhere included", async () => {
  expect(columnAlignments(await pasted(ALIGNED_TABLE))).toEqual([
    ["left", "center", "right", "none"],
  ]);
});

test("a pasted Dispatch link keeps its target", async () => {
  expect(linkTargets(await pasted(LINK))).toEqual(["dispatch://CORE-1/spec"]);
});

test("a pasted soft line break is a hard break", async () => {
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

const ANSWERED_ASK =
  ':::ask{#a1 urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-01T00:00:00Z" selected="[&#x22;Option A&#x22;]"}\nWhich one?\n\n- Option A\n- Option B\n:::\n';

test("a pasted answered ask holds its server attributes at their defaults, as an upload stores it", async () => {
  const doc = await pasted(ANSWERED_ASK);
  const ask = doc.child(0);
  expect(ask.type.name).toBe("ask");
  expect(ask.attrs.urgency).toBe("med");
  expect(ask.attrs.multiple).toBe(false);
  const askType = doc.type.schema.nodes.ask;
  if (askType === undefined) throw new Error("the schema has no ask");
  expect(SERVER_ATTRIBUTES.ask?.length ?? 0).toBeGreaterThan(0);
  for (const name of SERVER_ATTRIBUTES.ask ?? []) {
    expect(ask.attrs[name], name).toEqual(askType.spec.attrs?.[name]?.default);
  }
  expect(comparable(doc, SERVER_ATTRIBUTES)).toEqual(
    comparable(await engineReading(ANSWERED_ASK), SERVER_ATTRIBUTES)
  );
});

const FRONT_MATTER = "---\ntitle: a\n---\nbody";

test("a text opening with front matter, pasted after a paragraph, reads as a fragment that does not open a document", async () => {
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

test("a pasted <br> on a line of its own is the tag, as the engine reads it", async () => {
  const text = "Text\n\n<br>\n\nmore";
  const doc = await pasted(text);
  expect(blocks(doc)).toEqual([
    ["paragraph", "Text"],
    ["paragraph", ""],
    ["paragraph", "more"],
  ]);
  expect(inlineHtml(doc)).toEqual(["<br>"]);
  expect(comparable(doc)).toEqual(comparable(await engineReading(text)));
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
  const doc = await pastedHtml(
    '<a href="/issues/CORE-1/spec" data-dispatch-ref="dispatch://CORE-1/spec">CORE-1 spec</a>',
    "CORE-1 spec"
  );
  expect(doc.textContent).toBe("CORE-1 spec");
  expect(linkTargets(doc)).toEqual(["dispatch://CORE-1/spec"]);
});

test("a paste the creation gate refuses is refused, and a paste after a refused one pastes", async () => {
  await withMarksEditor("", ({ view }) => {
    expect(() =>
      withHTMLElementGlobal(() => pastePlainText(view, ":::plan_role{#r1}\nDo it.\n:::"))
    ).toThrow('this editor cannot create typed block "plan_role" yet');
    expect(() => pastePlainText(view, 'see <span data-dispatch="bogus">this</span> now')).toThrow();
    expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);

    withHTMLElementGlobal(() => pastePlainText(view, "and another"));
    expect(blocks(view.state.doc)).toEqual([["paragraph", "and another"]]);
  }, { blockSchema: { ...blockSchema, version: 18 } });
});

function dropText(view: EditorView, text: string): void {
  const slice = parseFromClipboard(view, text, null, false, view.state.selection.$from);
  if (slice) view.dispatch(view.state.tr.replaceSelection(slice));
}

const TABLE = "| a | b |\n| --- | --- |\n| c | d |";

function endOfCell(view: EditorView, text: string): number {
  return cellAt(view, text) + 2 + text.length;
}

interface WayIn {
  readonly way: string;
  readonly readsThrough: string;
  readonly run: () => Promise<void>;
}

const WAYS_IN: readonly WayIn[] = [
  {
    way: "a paste of text at a caret",
    readsThrough: "the plugin's handlePaste, parsePlainText",
    run: async () => {
      const doc = await pasted(ALIGNED_TABLE);
      expect(comparable(doc)).toEqual(comparable(await engineReading(ALIGNED_TABLE)));
    },
  },
  {
    way: "a paste of text at a caret in a table cell",
    readsThrough: "pasteIntoTable, parsePlainText",
    run: () =>
      inEditor(TABLE, ({ view }) => {
        placeCaret(view, endOfCell(view, "c"));
        withHTMLElementGlobal(() => pasteClipboard(view, { text: LINK }));
        expect(cellPositions(view).map(({ text }) => text)).toEqual(["a", "b", "ca", "d"]);
        expect(linkTargets(view.state.doc)).toEqual(["dispatch://CORE-1/spec"]);
      }),
  },
  {
    way: "a paste of text onto selected cells",
    readsThrough: "pasteIntoTable's CellSelection branch",
    run: () =>
      inEditor(TABLE, ({ view }) => {
        selectCells(view, cellAt(view, "c"), cellAt(view, "d"));
        withHTMLElementGlobal(() => pasteClipboard(view, { text: `${LINK}\tx` }));
        expect(cellPositions(view).map(({ text }) => text)).toEqual(["a", "b", LINK, "x"]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
  {
    way: "an accepted suggestion",
    readsThrough: "parserCtx",
    run: async () => {
      expect(inlineHtml(await accepted("Replace me", "Hello<br>world"))).toEqual(["<br>"]);
    },
  },
  {
    way: "setMarkdown (a past version, a priority's description)",
    readsThrough: "remarkCtx",
    run: () =>
      inEditor("", ({ handle, view }) => {
        handle.setMarkdown("Hello<br>world");
        expect(inlineHtml(view.state.doc)).toEqual(["<br>"]);
      }),
  },
  {
    way: "a paste of HTML",
    readsThrough: "the schema's DOM parser",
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
    run: () =>
      inEditor("", ({ view }) => {
        withHTMLElementGlobal(() => pasteHtml(view, `<p>${LINK}</p>`, LINK, true));
        expect(blocks(view.state.doc)).toEqual([["paragraph", LINK]]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
  {
    way: "a paste with Shift held and no HTML on the clipboard",
    readsThrough: "the patched handlePaste, parsePlainText",
    run: () =>
      inEditor("", ({ view }) => {
        withHTMLElementGlobal(() => pasteHtml(view, "", ALIGNED_TABLE, true));
        expect(columnAlignments(view.state.doc)).toEqual([["left", "center", "right", "none"]]);
      }),
  },
  {
    way: "a drop of text",
    readsThrough: "ProseMirror's own path",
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
    run: () =>
      inEditor("", ({ view }) => {
        typeKeys(view, LINK);
        expect(blocks(view.state.doc)).toEqual([["paragraph", LINK]]);
        expect(linkTargets(view.state.doc)).toEqual([]);
      }),
  },
];

for (const { readsThrough, run, way } of WAYS_IN) {
  test(`the ways in: ${way}, read through ${readsThrough}`, run);
}
