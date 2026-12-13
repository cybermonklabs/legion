import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { inertCells } from "../src/clipboard-html";
import { roleAt } from "../src/html-atom-facts";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema as blockSchema, blocks } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { clipboardOfCells, typeText, withMarksEditor } from "./marks-editor";
import {
  cellAlignments,
  cellHolding,
  cellPositions,
  DOM_GLOBALS,
  delimiterAlignments,
  endOfText,
  pasteClipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  storedAlignments,
  tableRows,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

/**
 * What `clipboardPastePlugin` (src/clipboard-paste.ts) makes of a paste, in the editor Dispatch
 * runs: a paste keeps the caret's typed block whole, a soft line break is pasted as a hard break,
 * and tab-separated text pasted onto selected cells is a grid. Those were two `legion:` regions of
 * a patch of `@milkdown/plugin-clipboard`, so the first row holds that no such region comes back
 * with a patch of that package. The rows after the TSV row hold the alignment a grid paste gives
 * each cell it writes: a copied cell's own, the alignment of the cell it replaces for a cell with
 * none of its own, and "none" for a cell of a column the paste adds. The rows after those hold
 * each rule by which src/clipboard-html.ts rebuilds a copy of cells for the editor's parser, and
 * the last row holds the pastes the plugin leaves to Milkdown's own clipboard plugin, which stays
 * installed after it.
 *
 * Each paste goes through `view.someProp("handlePaste", ...)`, as a browser paste does
 * (tests/paste.ts).
 */

// Resolved from this file, never from `process.cwd()`: the suite runs from the package root, and
// CI may run it from anywhere else.
const packageDir = join(import.meta.dir, "..");
const repoRoot = join(packageDir, "..", "..");

/** The package whose patch held the paste behaviour this file reads. */
const CLIPBOARD_PACKAGE = "@milkdown/plugin-clipboard";

function clipboardPatchKeys(patched: Record<string, string> | undefined): string[] {
  return Object.keys(patched ?? {}).filter((key) => key.startsWith(`${CLIPBOARD_PACKAGE}@`));
}

test("clipboard patch holds no legion region or is retired cleanly", () => {
  const manifest = JSON.parse(readFileSync(join(repoRoot, "package.json"), "utf8")) as {
    patchedDependencies?: Record<string, string>;
  };
  const lock = Bun.JSONC.parse(readFileSync(join(repoRoot, "bun.lock"), "utf8")) as {
    packages: Record<string, unknown[]>;
    patchedDependencies?: Record<string, string>;
  };
  const keys = clipboardPatchKeys(manifest.patchedDependencies);
  if (keys.length === 0) {
    // Retired: nothing is left for Bun to apply, and no patch file is left behind.
    expect(clipboardPatchKeys(lock.patchedDependencies), "bun.lock's patchedDependencies").toEqual(
      []
    );
    // Bun names a patch file by its key with the `/` of a scoped name encoded and its `@`s kept
    // (`@milkdown%2Fpreset-gfm@7.22.1.patch`).
    expect(
      readdirSync(join(repoRoot, "patches")).filter((name) =>
        name.startsWith(`${CLIPBOARD_PACKAGE.replaceAll("/", "%2F")}@`)
      ),
      "patches/"
    ).toEqual([]);
    return;
  }
  // Kept for a hunk of upstream's own: it holds no legion region, it applies to a version the
  // lockfile resolves, and docs/upstream.md names it beside the rows that fail without it.
  const resolved = new Set(Object.values(lock.packages).map((entry) => entry[0]));
  const upstream = readFileSync(join(packageDir, "docs", "upstream.md"), "utf8").split("\n");
  for (const key of keys) {
    const patchPath = join(repoRoot, manifest.patchedDependencies?.[key] ?? "");
    expect(existsSync(patchPath), `${key}'s patch file`).toBe(true);
    expect(readFileSync(patchPath, "utf8").match(/legion:/g) ?? [], `${key}'s patch`).toEqual([]);
    expect(resolved.has(key), `bun.lock's packages resolve ${key}`).toBe(true);
    expect(
      upstream.some((line) => line.includes(key) && /tests\/[\w./-]+\.test\.ts/.test(line)),
      `docs/upstream.md names ${key} beside the test rows that fail without it`
    ).toBe(true);
  }
});

/** The document position right after the first occurrence of `quote`. */
function positionAfter(view: EditorView, quote: string): number {
  let found: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const index = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (index >= 0) found = pos + index + quote.length;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

test("pasting multi-paragraph text into an isolating typed block flattens it instead of splitting the block", async () => {
  // An ask holds its question's paragraphs and one options list after them, so a paragraph and a
  // list pasted into its question fit nowhere inside it. Pasted as they are, they would close the
  // ask at the caret and open a second one for the ask's own options under an empty question.
  await withMarksEditor(
    ':::ask{#q1 urgency="med" multiple="false"}\nWhich here?\n\n- X\n- Y\n:::\n',
    ({ handle, view }) => {
      placeCaret(view, positionAfter(view, "Which here?"));
      withHTMLElementGlobal(() => pastePlainText(view, "one\n\n- x\n- y\n"));

      expect(blocks(view.state.doc)).toEqual([["ask", "Which here?one x yXY"]]);
      const ask = view.state.doc.child(0);
      expect(ask.childCount).toBe(2);
      expect([ask.child(0).type.name, ask.child(0).textContent]).toEqual([
        "paragraph",
        "Which here?one x y",
      ]);
      expect([ask.child(1).type.name, ask.child(1).textContent]).toEqual(["bullet_list", "XY"]);
      expect(handle.getMarkdown()).toContain("Which here?one x y\n");
    },
    { blockSchema }
  );
});

/** The inline content of the paragraph that holds `quote`: each child's type, its text, and a
 *  hard break's `isInline`. */
function inlineOf(view: EditorView, quote: string): Array<Record<string, unknown>> {
  let paragraph: ProseMirrorNode | undefined;
  view.state.doc.descendants((node) => {
    if (paragraph !== undefined) return false;
    if (node.type.name === "paragraph" && node.textContent.includes(quote)) paragraph = node;
    return paragraph === undefined;
  });
  if (paragraph === undefined) throw new Error(`no paragraph holds ${JSON.stringify(quote)}`);
  const children: Array<Record<string, unknown>> = [];
  paragraph.forEach((child) => {
    children.push(
      child.isText
        ? { type: "text", text: child.text, marks: child.marks.length }
        : { type: child.type.name, isInline: child.attrs.isInline, marks: child.marks.length }
    );
  });
  return children;
}

test("pasting plain text with a soft line break preserves a visible hardbreak", async () => {
  await withMarksEditor("", ({ view }) => {
    pastePlainText(view, "alpha\nbeta");

    // `isInline: false` is the break the editor draws as a `<br>`; `true` draws as a space.
    expect(inlineOf(view, "alpha")).toEqual([
      { type: "text", text: "alpha", marks: 0 },
      { type: "hardbreak", isInline: false, marks: 0 },
      { type: "text", text: "beta", marks: 0 },
    ]);
  });
});

// Copied byte for byte from packages/dispatch/e2e/fixtures/html-flow-holder-correspondence.md,
// which this package's Bazel test target does not hold.
const ORDERED_HOLDERS =
  "1. first ordered holder\n\n   <!--\n   equal value\n   -->\n\nBetween ordered lists.\n\n1. second ordered holder\n\n   inline <!--\n   equal value\n   --> suffix\n";

const HOLDER_COMMENT = "<!--\nequal value\n-->";

function outline(node: ProseMirrorNode): unknown {
  if (node.isText) return { text: node.text, marks: node.marks.map((mark) => mark.type.name) };
  if (node.type.name === "html") return { html: node.attrs.value };
  return [node.type.name, ...node.children.map(outline)];
}

const PASTED_HOLDERS = [
  "doc",
  [
    "ordered_list",
    [
      "list_item",
      ["paragraph", { text: "first ordered holder", marks: [] }],
      ["paragraph", { html: HOLDER_COMMENT }],
    ],
  ],
  ["paragraph", { text: "Between ordered lists.", marks: [] }],
  [
    "ordered_list",
    [
      "list_item",
      ["paragraph", { text: "second ordered holder", marks: [] }],
      [
        "paragraph",
        { text: "inline ", marks: [] },
        { html: HOLDER_COMMENT },
        { text: " suffix", marks: [] },
      ],
    ],
  ],
];

function orderedItems(doc: ProseMirrorNode): unknown[][][] {
  const lists: unknown[][][] = [];
  doc.descendants((node) => {
    if (node.type.name === "ordered_list") {
      lists.push(node.children.map((item) => [item.attrs.label, item.attrs.listType]));
    }
  });
  return lists;
}

function htmlAtoms(doc: ProseMirrorNode): { node: ProseMirrorNode; pos: number }[] {
  const atoms: { node: ProseMirrorNode; pos: number }[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name === "html") atoms.push({ node, pos });
  });
  return atoms;
}

// Milkdown's syncListOrderPlugin numbers ordered items only in a batch whose transactions carry no
// metadata and are kept in history; the editor's Markdown parse leaves them as bullets.
for (const undo of ["local", "shared"] as const) {
  test(`a Markdown paste of ordered holders numbers each item with it, and a caret move or a Markdown write after it stores nothing (${undo})`, async () => {
    await withMarksEditor(
      "",
      async ({ handle, view, ydoc }) => {
        withDomGlobals(DOM_GLOBALS, () => pastePlainText(view, ORDERED_HOLDERS));

        expect(outline(view.state.doc)).toEqual(PASTED_HOLDERS);
        expect(htmlAtoms(view.state.doc).map(({ pos }) => roleAt(view.state, pos))).toEqual([
          "flow",
          "inline",
        ]);
        expect(orderedItems(view.state.doc)).toEqual([[["1.", "ordered"]], [["1.", "ordered"]]]);
        const pasted = view.state.doc;
        expect(
          yXmlFragmentToProseMirrorRootNode(
            ydoc.getXmlFragment("prosemirror"),
            view.state.schema
          ).toJSON()
        ).toEqual(pasted.toJSON());

        let updates = 0;
        ydoc.on("update", () => {
          updates += 1;
        });
        placeCaret(view, endOfText(view.state.doc, "Between ordered lists."));
        expect(view.state.doc, "the caret move changed the document").toBe(pasted);
        expect(updates, "the caret move wrote to the shared document").toBe(0);
        handle.getMarkdown();
        expect(view.state.doc, "the Markdown write changed the document").toBe(pasted);
        expect(updates, "the Markdown write wrote to the shared document").toBe(0);
        await endOfTask();
        expect(view.state.doc, "a later task changed the document").toBe(pasted);
        expect(updates, "a later task wrote to the shared document").toBe(0);
      },
      { proofMarks: false, undo }
    );
  });

  test(`a Markdown paste of ordered holders is one Undo step, whose Redo keeps each holder's source role (${undo})`, async () => {
    await withMarksEditor(
      "",
      ({ depths, press, view }) => {
        const stack = undo === "local" ? "history" : "yjs";
        const before = view.state.doc.toJSON();
        withDomGlobals(DOM_GLOBALS, () => pastePlainText(view, ORDERED_HOLDERS));
        const pasted = view.state.doc.toJSON();
        expect(depths()[stack]).toBe(1);

        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
        expect(depths()[stack]).toBe(0);
        press("Mod-Shift-z");
        expect(view.state.doc.toJSON()).toEqual(pasted);
        expect(htmlAtoms(view.state.doc).map(({ pos }) => roleAt(view.state, pos))).toEqual([
          "flow",
          "inline",
        ]);

        const flow = htmlAtoms(view.state.doc)[0]!;
        const block = view.state.doc.resolve(flow.pos).parent;
        placeCaret(view, flow.pos);
        typeText(view, "Zed");
        const first = view.state.doc.child(0).child(0);
        expect(outline(first)).toEqual([
          "list_item",
          ["paragraph", { text: "first ordered holder", marks: [] }],
          ["paragraph", { text: "Zed", marks: [] }],
          ["paragraph", { html: HOLDER_COMMENT }],
        ]);
        expect(first.child(2).toJSON()).toEqual(block.toJSON());

        const inline = htmlAtoms(view.state.doc)[1]!;
        const $inline = view.state.doc.resolve(inline.pos);
        view.dispatch(
          view.state.tr
            .delete(inline.pos + inline.node.nodeSize, $inline.end())
            .delete($inline.start(), inline.pos)
        );
        placeCaret(view, htmlAtoms(view.state.doc)[1]!.pos);
        typeText(view, "Zed");
        expect(outline(view.state.doc.child(2).child(0))).toEqual([
          "list_item",
          ["paragraph", { text: "second ordered holder", marks: [] }],
          ["paragraph", { text: "Zed", marks: [] }, { html: HOLDER_COMMENT }],
        ]);
      },
      { proofMarks: false, undo }
    );
  });
}

test("pasting TSV onto selected table cells writes each cell into the grid", async () => {
  await withMarksEditor(
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
    ({ view }) => {
      const cells = cellPositions(view);
      const first = cells.at(0);
      const last = cells.at(-1);
      if (first === undefined || last === undefined) throw new Error("the table holds no cells");
      selectCells(view, first.pos, last.pos);
      withHTMLElementGlobal(() => pasteClipboard(view, { html: "", text: "a\tb\nc\td\n" }));

      // Each value lands in the cell under it, the header row's as header cells.
      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:a", "table_header:b"],
        ["table_cell:c", "table_cell:d"],
      ]);
    }
  );
});

/** A table whose columns align left, centre, right and nowhere, each header cell named for its
 *  column. */
const ALIGNED_TABLE =
  "| Left | Centre | Right | None |\n| :--- | :---: | ---: | --- |\n| l | c | r | n |\n";

/** The alignment each column of `ALIGNED_TABLE` holds, in each of its cells. */
const ALIGNMENTS = ["left", "center", "right", "none"];

// A header cell copied as a cell selection carries its column's alignment in its clipboard HTML
// (`data-proof-text-align`), and a paste of it onto itself keeps that alignment and the column's
// delimiter. The header of a column aligned nowhere holds "none", which it copies and pastes as it
// is, and which the markdown spells `---`.
for (const [index, header] of ["Left", "Centre", "Right", "None"].entries()) {
  test(`the header cell ${header}, copied and pasted onto itself, holds ${JSON.stringify(ALIGNMENTS[index])} and its column keeps its delimiter`, async () => {
    const clipboard = await clipboardOfCells(ALIGNED_TABLE, header, header);
    await withMarksEditor(ALIGNED_TABLE, ({ handle, view }) => {
      const markdown = handle.getMarkdown();
      const rows = tableRows(view.state.doc);
      const cell = cellHolding(view.state.doc, header);
      selectCells(view, cell, cell);
      withHTMLElementGlobal(() => pasteClipboard(view, clipboard));

      expect(tableRows(view.state.doc)).toEqual(rows);
      // Milkdown's keepTableAlignPlugin gives each body cell its header cell's alignment.
      expect(cellAlignments(view.state.doc)[0]).toEqual([ALIGNMENTS, ALIGNMENTS]);
      expect(delimiterAlignments(handle.getMarkdown())).toEqual([
        ["left", "center", "right", null],
      ]);
      expect(handle.getMarkdown()).toBe(markdown);
    });
  });
}

test("a header cell copied from another page keeps the alignment its style sets", async () => {
  await withMarksEditor("| head |\n| --- |\n| body |\n", ({ handle, view }) => {
    const cell = cellHolding(view.state.doc, "head");
    selectCells(view, cell, cell);
    withHTMLElementGlobal(() =>
      pasteClipboard(view, {
        html: '<table><tr><th style="text-align: center">A</th></tr></table>',
      })
    );

    expect(tableRows(view.state.doc)).toEqual([["table_header:A"], ["table_cell:body"]]);
    expect(cellAlignments(view.state.doc)[0]).toEqual([["center"], ["center"]]);
    expect(delimiterAlignments(handle.getMarkdown())).toEqual([["center"]]);
  });
});

test('a grid paste that adds a column writes "none" in each cell of it and leaves the other columns aligned as they were', async () => {
  await withMarksEditor(
    "| a | b |\n| :--- | ---: |\n| c | d |\n| e | f |\n",
    ({ handle, view, ydoc }) => {
      placeCaret(view, positionAfter(view, "d"));
      // Two cells from the caret's column on: the second lands in a column the table lacks.
      withHTMLElementGlobal(() =>
        pasteClipboard(view, { html: "<table><tr><td>x</td><td>y</td></tr></table>" })
      );

      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:a", "table_header:b", "table_header:"],
        ["table_cell:c", "table_cell:x", "table_cell:y"],
        ["table_cell:e", "table_cell:f", "table_cell:"],
      ]);
      const aligned = [
        ["left", "right", "none"],
        ["left", "right", "none"],
        ["left", "right", "none"],
      ];
      expect(cellAlignments(view.state.doc)[0]).toEqual(aligned);
      expect(storedAlignments(ydoc)[0]).toEqual(aligned);
      expect(delimiterAlignments(handle.getMarkdown())).toEqual([["left", "right", null]]);
    }
  );
});

/** What a table cell holds: each text with the `href` of its link mark, null without one, and
 *  each image with its `src` and `alt`. */
function cellContent(cell: ProseMirrorNode): Array<Record<string, unknown>> {
  const content: Array<Record<string, unknown>> = [];
  cell.descendants((node) => {
    if (node.isText) {
      const link = node.marks.find((mark) => mark.type.name === "link");
      content.push({ text: node.text, href: link?.attrs.href ?? null });
    } else if (node.type.name === "image") {
      content.push({ image: node.attrs.src, alt: node.attrs.alt });
    }
  });
  return content;
}

/** What the body cell of a one-column table holds once a copy of one cell holding `cellHtml` is
 *  pasted with the caret in it. A grid paste replaces the cell, so the cell's own "body" is gone
 *  only when the paste took the copy as cells, not as text pasted at the caret. */
async function pastedCell(cellHtml: string): Promise<Array<Record<string, unknown>>> {
  let content: Array<Record<string, unknown>> = [];
  await withMarksEditor("| head |\n| --- |\n| body |\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "body"));
    withHTMLElementGlobal(() =>
      pasteClipboard(view, { html: `<table><tr><td>${cellHtml}</td></tr></table>` })
    );
    const body = cellPositions(view).at(1);
    const cell = body === undefined ? null : view.state.doc.nodeAt(body.pos);
    if (!cell) throw new Error("the table holds no body cell");
    content = cellContent(cell);
  });
  return content;
}

// A link in a pasted cell keeps no target that runs script or is a page of its own: a
// `javascript:` or `vbscript:` URL runs script and a `data:` URL holds its page, in any case and
// with the tabs a browser's URL parser drops. Any other scheme, Dispatch's own too, stays.
for (const [href, kept] of [
  ["javascript:alert(1)", false],
  ["JaVa\tScRiPt:alert(1)", false],
  ["vbscript:msgbox(1)", false],
  ["data:text/html,<script>alert(1)</script>", false],
  ["https://example.com/a", true],
  ["dispatch://INFRA-1", true],
] as const) {
  test(`a pasted table cell's link to ${JSON.stringify(href)} ${kept ? "keeps" : "loses"} its target`, async () => {
    expect(await pastedCell(`<a href="${href}">link</a>`)).toEqual([
      { text: "link", href: kept ? href : null },
    ]);
  });
}

test("a data: image in a pasted table cell keeps its src", async () => {
  const src = "data:image/png;base64,iVBORw0KGgo=";
  expect(await pastedCell(`<img src="${src}" alt="dot">`)).toEqual([{ image: src, alt: "dot" }]);
});

test("a pasted table cell reads no iframe's fallback and no template's content", async () => {
  expect(await pastedCell("before<iframe>fallback</iframe>after")).toEqual([
    { text: "beforeafter", href: null },
  ]);
  expect(await pastedCell("before<template>secret</template>after")).toEqual([
    { text: "beforeafter", href: null },
  ]);
});

/** The one cell of a copied one-cell table holding `cellHtml`, as src/clipboard-html.ts rebuilds
 *  it for the editor's parser. */
function inertCell(cellHtml: string): Element {
  const cell = inertCells(`<table><tr><td>${cellHtml}</td></tr></table>`)?.[0]?.[0];
  if (cell === undefined) throw new Error("the HTML is no copy of cells");
  return cell;
}

/** Each element under `root`, in document order: its name, then each attribute as `name=value`. */
function elementsUnder(root: Element): string[][] {
  return Array.from(root.querySelectorAll("*"), (element) => [
    element.localName,
    ...Array.from(element.attributes, (attribute) => `${attribute.name}=${attribute.value}`),
  ]);
}

test("a pasted table cell is rebuilt without its event handlers", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      '<span onclick="alert(1)" ONMOUSEOVER="x" title="kept">hi</span><a href="https://example.com" onfocus="x">ok</a>'
    );

    expect(elementsUnder(cell)).toEqual([
      ["span", "title=kept"],
      ["a", "href=https://example.com"],
    ]);
    expect(cell.textContent).toBe("hiok");
  });
});

test("a pasted table cell's SVG link, form and button lose a URL that runs script or is data", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      '<svg><a xlink:href="javascript:alert(1)"><text>s</text></a><a xlink:href="https://example.com"><text>t</text></a></svg>' +
        '<form action="javascript:alert(1)"><button formaction="data:text/html,x">go</button></form>' +
        '<form action="https://example.com/f"><button formaction="/relative">ok</button></form>'
    );

    expect(elementsUnder(cell)).toEqual([
      ["svg"],
      ["a"],
      ["text"],
      ["a", "xlink:href=https://example.com"],
      ["text"],
      ["form"],
      ["button"],
      ["form", "action=https://example.com/f"],
      ["button", "formaction=/relative"],
    ]);
  });
});

test("a pasted table cell is rebuilt without the elements that run, frame or embed something", async () => {
  await withDomWindow(() => {
    const cell = inertCell(
      'a<script>alert(1)</script><style>b{}</style><iframe src="https://example.com">fallback</iframe><object data="x.swf">object</object><embed src="x.swf">b'
    );

    expect(elementsUnder(cell)).toEqual([]);
    expect(cell.textContent).toBe("ab");
  });
});

/** Makes each document `document.implementation` creates refuse an element name holding `<`, as
 *  a browser that holds an element's name to XML's `Name` production does, where happy-dom
 *  creates an element of any name; happy-dom refuses such an attribute name itself. It lasts as
 *  long as the window, and each `withDomWindow` makes a window of its own. */
function refuseElementNamesHoldingLessThan(): void {
  const { implementation } = document;
  const createHTMLDocument = implementation.createHTMLDocument.bind(implementation);
  implementation.createHTMLDocument = (title) => {
    const created = createHTMLDocument(title);
    const createElement = created.createElement.bind(created);
    Object.defineProperty(created, "createElement", {
      value: (name: string) => {
        if (name.includes("<")) {
          throw new DOMException(`"${name}" is not a valid element name`, "InvalidCharacterError");
        }
        return createElement(name);
      },
    });
    return created;
  };
}

test("a name the DOM refuses in a pasted table cell drops that attribute, or that element but not its content", async () => {
  expect(await pastedCell('<a href="https://example.com" bad<attr="1" =eq="2">ok</a>')).toEqual([
    { text: "ok", href: "https://example.com" },
  ]);

  await withDomWindow(() => {
    refuseElementNamesHoldingLessThan();
    const cell = inertCell(
      '<a href="https://example.com" bad<attr="1" =eq="2">ok</a><x<y title="t">kept</x<y>'
    );

    expect(elementsUnder(cell)).toEqual([["a", "href=https://example.com"]]);
    expect(cell.textContent).toBe("okkept");
  });
});

test("a pasted table cell is rebuilt in an inert document with no window", async () => {
  await withDomWindow(() => {
    const cell = inertCell("<strong>hello</strong> world");

    expect(cell.ownerDocument).not.toBe(document);
    expect(cell.ownerDocument.defaultView).toBeNull();
    expect(elementsUnder(cell)).toEqual([["strong"]]);
    expect(cell.textContent).toBe("hello world");
  });
});

/** A clipboard event carrying VS Code's own type beside its plain text. */
function vscodeCopy(mode: string, text: string): ClipboardEvent {
  const data: Record<string, string> = {
    "text/plain": text,
    "vscode-editor-data": JSON.stringify({ mode }),
  };
  return {
    clipboardData: { getData: (type: string) => data[type] ?? "" },
  } as unknown as ClipboardEvent;
}

test("pasting into a code block and pasting vscode-editor-data still delegate past the paste plugin", async () => {
  await withMarksEditor("```\nold\n```\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "old"));
    // No handler takes a paste into a code block, so ProseMirror inserts its text as it is.
    withHTMLElementGlobal(() => pasteHtml(view, "", "\n**not bold**\n- x"));

    expect(blocks(view.state.doc)).toEqual([["code_block", "old\n**not bold**\n- x"]]);
  });

  await withMarksEditor("", ({ view }) => {
    const code = "const a = 1;\nconst b = 2;";
    view.someProp("handlePaste", (handlePaste) =>
      handlePaste(view, vscodeCopy("typescript", code), Slice.empty)
    );

    const nodes: Array<[string, unknown, string]> = [];
    view.state.doc.forEach((node) => {
      nodes.push([node.type.name, node.attrs.language, node.textContent]);
    });
    expect(nodes).toContainEqual(["code_block", "typescript", code]);
  });
});
