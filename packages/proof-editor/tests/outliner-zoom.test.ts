import { expect, test } from "bun:test";
import { Fragment, type Node } from "@milkdown/kit/prose/model";
import { AllSelection, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { liftTarget, Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR, blockIdOf } from "../src/editor/schema/block-ids";
import { zoomHides } from "../src/fold-anchor";
import { type CreateProofEditorOptions, createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { toggleFold } from "../src/outliner-folds";
import { setZoomDocumentName, zoomActive, zoomOutOneLevel } from "../src/outliner-zoom";
import { PENDING_PICTURE_SETTLE_META } from "../src/picture-settle-meta";
import { rowKeys } from "../src/row-keys";
import { rowIndex, selectedRows, setRowSelection } from "../src/row-selection";
import { separateUndoStep } from "../src/shared-undo";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { press, pressKey, withMarksEditor } from "./marks-editor";
import { withTwoEditors } from "./two-editors";
import { installWindowResizeObserver } from "./window-resize-observer";

const SECTIONS =
  "# Atlas\n\nIntro\n\n## Map\n\nIsland\n\n- Cove\n\n### Reef\n\nCoral\n\n## Shore\n\nSand\n";
const NESTED = "- One\n  - Two\n    - Three\n      - Four\n    - Aside\n- Five\n";

const ZOOMED_ROOM = {
  blockSchema: serverBlockSchema,
  outlineRows: true,
  outlineZoom: {
    documentName: "Plan",
    href: (id: string | null) => (id === null ? "/plan" : `/plan#b-${id}`),
  },
};

interface Zooms {
  readonly acts: (string | null)[];
  readonly replaced: (string | null)[];
  readonly kept: [readonly string[], readonly string[]][];
  readonly options: Partial<CreateProofEditorOptions>;
}

function zooms(address?: string): Zooms {
  const acts: (string | null)[] = [];
  const replaced: (string | null)[] = [];
  const kept: [readonly string[], readonly string[]][] = [];
  return {
    acts,
    replaced,
    kept,
    options: {
      blockSchema: serverBlockSchema,
      outlineRows: true,
      outlineFoldStore: {
        read: () => new Set(),
        keep: (folded, opened) => kept.push([folded, opened]),
      },
      outlineZoom: {
        address,
        documentName: "Plan",
        href: (id) => (id === null ? "/plan" : `/plan#b-${id}`),
        onZoom: (id, how) => (how === "replace" ? replaced : acts).push(id),
      },
    },
  };
}

async function seeded(markdown: string): Promise<{ doc: Node; ydoc: Y.Doc }> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const doc = parseMarkdown(markdown);
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  return { doc, ydoc };
}

function idOf(doc: Node, type: string, text: string): string {
  let id: string | null = null;
  doc.descendants((node) => {
    if (id !== null) return false;
    const words = type === "list_item" ? node.firstChild?.textContent : node.textContent;
    if (node.type.name === type && words === text) id = blockIdOf(node);
    return true;
  });
  if (id === null) throw new Error(`Missing ${type} ${text}`);
  return id;
}

function shownTexts(view: EditorView): string[] {
  return [...view.dom.querySelectorAll("p, h1, h2, h3, h4, h5, h6")]
    .filter((element) => !zoomHides(element) && element.closest("[hidden]") === null)
    .map((element) => element.textContent ?? "");
}

function crumbLink(view: EditorView, words: string): HTMLAnchorElement {
  const line = view.dom.parentElement?.querySelector("[data-outline-crumbs]");
  const link = [...(line?.querySelectorAll<HTMLAnchorElement>("a:not([hidden])") ?? [])].find(
    (candidate) => candidate.textContent === words
  );
  if (!link) throw new Error(`Missing the crumb ${words}`);
  return link;
}

function pressCrumb(view: EditorView, words: string): void {
  const link = crumbLink(view, words);
  link.focus();
  link.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
}

function selectedWords(view: EditorView): string[] {
  return selectedRows(view.state).map(({ node }) =>
    node.isTextblock ? node.textContent : (node.firstChild?.textContent ?? "")
  );
}

function crumbs(view: EditorView): [string, string | null][] {
  const line = view.dom.parentElement?.querySelector("[data-outline-crumbs]");
  if (!line) return [];
  return [...line.querySelectorAll("a:not([hidden])")].map((link) => [
    link.textContent ?? "",
    link.getAttribute("href"),
  ]);
}

function positionOf(doc: Node, text: string): number {
  let at = -1;
  doc.descendants((node, pos) => {
    if (at >= 0) return false;
    if (node.isTextblock && node.textContent === text) at = pos;
    return true;
  });
  if (at < 0) throw new Error(`Missing ${text}`);
  return at;
}

test("a zoom into a heading shows its section at depth 0 under a path of the headings above it", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(shownTexts(view)).toEqual([
        "Atlas",
        "Intro",
        "Map",
        "Island",
        "Cove",
        "Reef",
        "Coral",
        "Shore",
        "Sand",
      ]);
      expect(crumbs(view)).toEqual([]);
      expect(handle.zoom(map)).toBe(map);
      expect(handle.zoomedBlock()).toBe(map);
      expect(shownTexts(view)).toEqual(["Map", "Island", "Cove", "Reef", "Coral"]);
      expect(view.dom.style.getPropertyValue("--outline-zoom-depth")).toBe("1");
      expect(view.dom.querySelector("[data-outline-zoom-row]")?.textContent).toBe("Map");
      expect(crumbs(view)).toEqual([
        ["Plan", "/plan"],
        ["Atlas", `/plan#b-${idOf(doc, "heading", "Atlas")}`],
      ]);
      expect(handle.zoom(null)).toBeNull();
      expect(handle.zoomedBlock()).toBeNull();
      expect(shownTexts(view)).toHaveLength(9);
      expect(crumbs(view)).toEqual([]);
    },
    options
  );
});

test("a zoom into a list item deep in a nested list shows that item and its child rows alone", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  const three = idOf(doc, "list_item", "Three");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoom(three)).toBe(three);
      expect(shownTexts(view)).toEqual(["Three", "Four"]);
      expect(crumbs(view).map(([words]) => words)).toEqual(["Plan", "One", "Two"]);
      expect(
        [...view.dom.querySelectorAll("[data-outline-zoom-path]")].map((element) => element.tagName)
      ).toEqual(["UL", "LI", "UL", "LI", "UL"]);
      expect(view.dom.querySelector("[data-outline-zoom-row] > p")?.textContent).toBe("Three");
    },
    options
  );
});

test("an id inside a list item or a table cell zooms to the nearest row that holds it", async () => {
  const { doc, ydoc } = await seeded(
    "Intro\n\n- Bay\n  - Inlet\n\n| Name | Kind |\n| --- | --- |\n| Harbor | Port |\n\nAfter\n"
  );
  const inlet = idOf(doc, "paragraph", "Inlet");
  const harbor = idOf(doc, "table_cell", "Harbor");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoom(inlet)).toBe(inlet);
      expect(handle.zoomedBlock()).toBe(idOf(doc, "list_item", "Inlet"));
      expect(shownTexts(view)).toEqual(["Inlet"]);
      expect(handle.zoom(harbor)).toBe(harbor);
      expect(handle.zoomedBlock()).toBe(blockIdOf(view.state.doc.child(2)));
      expect(shownTexts(view)).toEqual(["Name", "Kind", "Harbor", "Port"]);
      expect(crumbs(view).map(([words]) => words)).toEqual(["Plan"]);
    },
    options
  );
});

test("an id the document does not hold leaves the whole document shown", async () => {
  const { ydoc } = await seeded(SECTIONS);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoom("no-such-block")).toBeNull();
      expect(handle.zoomedBlock()).toBeNull();
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(shownTexts(view)).toHaveLength(9);
    },
    options
  );
});

test("the address opens the document zoomed from its first batch, with no block outside the zoom drawn", async () => {
  const before = Array.from({ length: 30 }, (_, index) => `Before ${index}`).join("\n\n");
  const { doc, ydoc } = await seeded(`${before}\n\n# Deep\n\nInside\n\n# After\n\nOutside\n`);
  const deep = idOf(doc, "heading", "Deep");
  const { options } = zooms(deep);
  const drawn: { holds: boolean; texts: string[] }[] = [];
  let view: EditorView | undefined;
  await withMarksEditor(
    ydoc,
    ({ handle }) => {
      const first = drawn.findIndex(({ holds }) => holds);
      expect(first).toBeGreaterThan(0);
      expect(drawn.slice(0, first).every(({ texts }) => texts.length === 0)).toBe(true);
      expect(drawn[first].texts[0]).toBe("Deep");
      expect(drawn.slice(first).every(({ texts }) => texts.join() === "Deep,Inside")).toBe(true);
      expect(shownTexts(handle.view)).toEqual(["Deep", "Inside"]);
      expect(handle.zoomedBlock()).toBe(deep);
    },
    {
      ...options,
      beforeBuild: (built) => {
        expect(zoomActive(built.state)).toBe(true);
        view = built;
      },
      onBatch: () => () => {
        if (!view) return;
        let holds = false;
        view.state.doc.descendants((node) => {
          holds ||= blockIdOf(node) === deep;
          return !holds;
        });
        drawn.push({ holds, texts: shownTexts(view) });
      },
    }
  );
});

test("the address of a cell past a table's first 50 rows draws its table with that row shown from the first batch that draws it", async () => {
  const rows = Array.from(
    { length: 60 },
    (_, index) => `| Keeper ${index + 1} | Berth ${index + 1} |`
  );
  const { doc, ydoc } = await seeded(
    `Words before the table\n\n| Keeper | Berth |\n| --- | --- |\n${rows.join("\n")}\n\nWords after the table\n`
  );
  const cell = idOf(doc, "table_cell", "Keeper 57");
  const { options } = zooms(cell);
  let all = false;
  const drawn: { keeper: boolean; paged: boolean }[] = [];
  let view: EditorView | undefined;
  await withMarksEditor(
    ydoc,
    ({ handle }) => {
      expect(handle.zoomActive()).toBe(true);
      expect(drawn.some(({ keeper }) => keeper)).toBe(true);
      expect(drawn.filter(({ keeper }) => keeper)).toEqual(
        drawn.filter(({ keeper }) => keeper).map(() => ({ keeper: true, paged: false }))
      );
      expect(all).toBe(true);
    },
    {
      ...options,
      tableFrames: {
        allRows: () => all,
        onChange: () => {},
        onPress: (_, press) => {
          if (press.kind === "all-rows") all = true;
        },
      },
      beforeBuild: (built) => {
        view = built;
      },
      onBatch: () => () => {
        const frame = view?.dom.querySelector("[data-markdown-table-frame]");
        if (frame == null) return;
        drawn.push({
          keeper: (frame.textContent ?? "").includes("Keeper 57"),
          paged: frame.hasAttribute("data-markdown-table-first-page"),
        });
      },
    }
  );
});

test("the address of a list under a heading keeps the heading in the path, and the zoom-out key goes to it", async () => {
  const { doc, ydoc } = await seeded("# Atlas\n\n- One\n- Two\n\n# Beyond\n\nFar\n");
  let list: string | null = null;
  doc.descendants((node) => {
    if (list === null && node.type.name === "bullet_list") list = blockIdOf(node);
    return list === null;
  });
  if (list === null) throw new Error("The list has no block id");
  const atlas = idOf(doc, "heading", "Atlas");
  const { acts, options } = zooms(list);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoomedBlock()).toBe(list);
      expect(crumbs(view).map(([words]) => words)).toEqual(["Plan", "Atlas"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(handle.zoomedBlock()).toBe(atlas);
      expect(acts).toEqual([atlas]);
    },
    options
  );
});

test("an address the document does not hold opens the whole document once it is built", async () => {
  const { ydoc } = await seeded(SECTIONS);
  const { options } = zooms("no-such-block");
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoomedBlock()).toBeNull();
      expect(shownTexts(view)).toHaveLength(9);
    },
    options
  );
});

test("a short prefix of a block id in the address opens zoomed to that block", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms(map.slice(0, 12));
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoomedBlock()).toBe(map);
      expect(shownTexts(view)).toEqual(["Map", "Island", "Cove", "Reef", "Coral"]);
    },
    options
  );
});

test("typing and a new row inside the zoom stay shown, and this reader's edit outside it is refused", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(map);
      const island = positionOf(view.state.doc, "Island");
      view.dispatch(view.state.tr.insertText("s", island + 1));
      expect(shownTexts(view)).toEqual(["Map", "sIsland", "Cove", "Reef", "Coral"]);
      const coral = positionOf(view.state.doc, "Coral");
      view.dispatch(view.state.tr.split(coral + 3));
      expect(shownTexts(view)).toEqual(["Map", "sIsland", "Cove", "Reef", "Co", "ral"]);
      const { schema } = view.state;
      const before = view.state.doc;
      view.dispatch(
        view.state.tr.insert(
          view.state.doc.content.size,
          schema.nodes.paragraph.create(null, schema.text("Dune"))
        )
      );
      expect(view.state.doc).toBe(before);
      expect(shownTexts(view)).toEqual(["Map", "sIsland", "Cove", "Reef", "Co", "ral"]);
      expect(handle.zoomedBlock()).toBe(map);
    },
    options
  );
});

test("a peer's row inside the zoom shows, a peer's row outside it stays hidden, and the peer sees no zoom", async () => {
  await withTwoEditors(
    SECTIONS,
    ({ aliceHandle, alice, bob, sync }) => {
      const map = blockIdOf(alice.state.doc.child(2));
      if (!map) throw new Error("Missing Map heading id");
      expect(aliceHandle.zoom(map)).toBe(map);
      const { schema } = bob.state;
      const inside = positionOf(bob.state.doc, "Island");
      bob.dispatch(
        bob.state.tr.insert(inside, schema.nodes.paragraph.create(null, schema.text("Lagoon")))
      );
      const outside = positionOf(bob.state.doc, "Sand");
      bob.dispatch(
        bob.state.tr.insert(outside, schema.nodes.paragraph.create(null, schema.text("Dune")))
      );
      sync();
      expect(shownTexts(alice)).toEqual(["Map", "Lagoon", "Island", "Cove", "Reef", "Coral"]);
      expect(shownTexts(bob)).toEqual([
        "Atlas",
        "Intro",
        "Map",
        "Lagoon",
        "Island",
        "Cove",
        "Reef",
        "Coral",
        "Shore",
        "Dune",
        "Sand",
      ]);
      expect(bob.dom.hasAttribute("data-outline-zoomed")).toBe(false);
    },
    ZOOMED_ROOM
  );
});

test("a zoom changes nothing in the document and leaves no step to undo", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ depths, handle }) => {
      const before = Y.encodeStateAsUpdate(ydoc);
      const undo = depths();
      handle.zoom(map);
      handle.zoom(null);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
      expect(depths()).toEqual(undo);
    },
    options
  );
});

test("the caret stays inside the zoom", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(map);
      const intro = positionOf(view.state.doc, "Intro");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, intro + 1)));
      expect(view.state.selection.$from.parent.textContent).toBe("Map");
      const sand = positionOf(view.state.doc, "Sand");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, sand + 1)));
      expect(view.state.selection.$from.parent.textContent).toBe("Coral");
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      expect(view.state.selection.$from.parent.textContent).toBe("Map");
      expect(view.state.selection.$to.parent.textContent).toBe("Coral");
    },
    options
  );
});

test("a zoom out goes one level up each time, and the host hears each of the reader's zooms", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const three = idOf(doc, "list_item", "Three");
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(three);
      expect(acts).toEqual([]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(shownTexts(view)).toEqual(["One", "Two", "Three", "Four", "Aside"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(shownTexts(view)).toEqual(["Atlas", "One", "Two", "Three", "Four", "Aside", "Five"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(zoomOutOneLevel(view)).toBe(false);
      expect(acts).toEqual([
        idOf(doc, "list_item", "Two"),
        idOf(doc, "list_item", "One"),
        idOf(doc, "heading", "Atlas"),
        null,
      ]);
    },
    options
  );
});

test("a press on a crumb zooms to its row, and the document's name zooms out", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "list_item", "Three"));
      const line = view.dom.parentElement?.querySelector("[data-outline-crumbs]");
      const one = [...(line?.querySelectorAll("a") ?? [])].find(
        (link) => link.textContent === "One"
      );
      if (!one) throw new Error("Missing the crumb of One");
      one.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      expect(handle.zoomedBlock()).toBe(idOf(doc, "list_item", "One"));
      const name = view.dom.parentElement?.querySelector("[data-outline-crumbs] a");
      name?.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      expect(handle.zoomedBlock()).toBeNull();
      expect(acts).toEqual([idOf(doc, "list_item", "One"), null]);
    },
    options
  );
});

test("a crumb of a row with no id zooms to that row, not out to the whole document", async () => {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const parsed = parseMarkdown(NESTED);
  const item = positionOf(parsed, "Two") - 1;
  const doc = new Transform(parsed)
    .setNodeAttribute(item, BLOCK_ID_ATTR, null)
    .setNodeAttribute(item + 1, BLOCK_ID_ATTR, null).doc;
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "list_item", "Three"));
      const line = view.dom.parentElement?.querySelector("[data-outline-crumbs]");
      const two = [...(line?.querySelectorAll("a") ?? [])].find(
        (link) => link.textContent === "Two"
      );
      if (!two) throw new Error("Missing the crumb of Two");
      two.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(true);
      expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
    },
    options
  );
});

test("the words of a comment inside the zoom keep their place and those outside it have none", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const map = idOf(doc, "heading", "Map");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const { schema } = view.state;
      const comment = (id: string) => schema.marks.proofComment.create({ by: "human:alice", id });
      const island = positionOf(view.state.doc, "Island");
      const sand = positionOf(view.state.doc, "Sand");
      view.dispatch(
        view.state.tr
          .addMark(island + 1, island + 7, comment("inside"))
          .addMark(sand + 1, sand + 5, comment("outside"))
      );
      expect([...handle.markOffsets().keys()].sort()).toEqual(["inside", "outside"]);
      handle.zoom(map);
      expect([...handle.markOffsets().keys()]).toEqual(["inside"]);
    },
    options
  );
});

function selectRow(view: EditorView, id: string): void {
  const row = rowIndex(view.state.doc).byId.get(id);
  if (!row) throw new Error(`Missing the row of ${id}`);
  view.dispatch(setRowSelection(view.state.tr, [row]));
}

test("on a selected row the zoom-in key zooms into it and the zoom-out key goes one level up", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      const two = idOf(doc, "list_item", "Two");
      const before = view.state.doc;
      selectRow(view, two);
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(true);
      expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(true);
      expect(shownTexts(view)).toEqual(["One", "Two", "Three", "Four", "Aside"]);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(true);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(true);
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(false);
      expect(acts).toEqual([
        two,
        idOf(doc, "list_item", "One"),
        idOf(doc, "heading", "Atlas"),
        null,
      ]);
      expect(view.state.doc.eq(before)).toBe(true);
    },
    options
  );
});

test("in a document the reader cannot edit the zoom-in key zooms into the selected row and the zoom-out key goes one level up", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      const two = idOf(doc, "list_item", "Two");
      expect(view.editable).toBe(false);
      selectRow(view, two);
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(true);
      expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(true);
      expect(shownTexts(view)).toEqual(["One", "Two", "Three", "Four", "Aside"]);
      expect(acts).toEqual([two, idOf(doc, "list_item", "One")]);
    },
    { ...options, access: "read" }
  );
});

test("the zoom keys do nothing while the reader edits text, or with a modifier held", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      const three = positionOf(view.state.doc, "Three");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, three + 1)));
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(false);
      expect(press(view, rowKeys.zoomOut.key, {})).toBe(false);
      selectRow(view, idOf(doc, "list_item", "Three"));
      expect(press(view, rowKeys.zoomIn.key, { ctrlKey: true })).toBe(false);
      expect(press(view, rowKeys.zoomIn.key, { metaKey: true })).toBe(false);
      expect(press(view, rowKeys.zoomIn.key, { altKey: true })).toBe(false);
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(acts).toEqual([]);
    },
    options
  );
});

test("the zoom keys do nothing while the reader composes text", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      const three = idOf(doc, "list_item", "Three");
      selectRow(view, three);
      view.dom.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
      expect(view.composing).toBe(true);
      expect(press(view, rowKeys.zoomIn.key, { isComposing: false })).toBe(false);
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      view.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
      expect(view.composing).toBe(false);
      selectRow(view, three);
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(true);
      expect(acts).toEqual([three]);
    },
    options
  );
});

const EDGES = "Before\n\nTarget\n\nAfter\n";

test("Backspace at the start and Delete at the end of a zoomed row change nothing outside it", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  const target = idOf(doc, "paragraph", "Target");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(target);
      const before = view.state.doc;
      const at = positionOf(view.state.doc, "Target");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at + 1)));
      pressKey(view, "Backspace");
      expect(view.state.doc.eq(before)).toBe(true);
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at + 7)));
      press(view, "Delete", {});
      expect(view.state.doc.eq(before)).toBe(true);
      expect(shownTexts(view)).toEqual(["Target"]);
      expect(handle.zoomedBlock()).toBe(target);
    },
    options
  );
});

test("Enter inside a zoomed row keeps both halves shown with the caret in the second", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  const target = idOf(doc, "paragraph", "Target");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(target);
      const at = positionOf(view.state.doc, "Target");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at + 4)));
      pressKey(view, "Enter");
      expect(shownTexts(view)).toEqual(["Tar", "get"]);
      expect(view.state.selection.$from.parent.textContent).toBe("get");
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, positionOf(view.state.doc, "get") + 4)
        )
      );
      pressKey(view, "Enter");
      expect(shownTexts(view)).toEqual(["Tar", "get", ""]);
      expect(view.state.selection.$from.parent.textContent).toBe("");
    },
    options
  );
});

test("with a rule zoomed the caret never lands in a hidden row", async () => {
  const { ydoc } = await seeded("Before\n\n---\n\nAfter\n");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const rule = blockIdOf(view.state.doc.child(1));
      if (!rule) throw new Error("Missing the rule's id");
      expect(handle.zoom(rule)).toBe(rule);
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      const { from, to } = view.state.selection;
      expect(from).toBe(view.state.doc.child(0).nodeSize);
      expect(to).toBe(from + view.state.doc.child(1).nodeSize);
    },
    options
  );
});

test("a peer's row after a hidden sibling of a zoomed nested item stays hidden", async () => {
  await withTwoEditors(
    NESTED,
    ({ aliceHandle, alice, bob, sync }) => {
      const three = idOf(alice.state.doc, "list_item", "Three");
      expect(aliceHandle.zoom(three)).toBe(three);
      const { schema } = bob.state;
      const $aside = bob.state.doc.resolve(positionOf(bob.state.doc, "Aside"));
      bob.dispatch(
        bob.state.tr.insert(
          $aside.after(),
          schema.nodes.list_item.create(
            null,
            schema.nodes.paragraph.create(null, schema.text("Six"))
          )
        )
      );
      sync();
      expect(shownTexts(bob)).toEqual(["One", "Two", "Three", "Four", "Aside", "Six", "Five"]);
      expect(shownTexts(alice)).toEqual(["Three", "Four"]);
    },
    ZOOMED_ROOM
  );
});

test("a heading inside a list item zooms to its section, under crumbs of the rows and headings above", async () => {
  const { doc, ydoc } = await seeded(
    "# Atlas\n\n- Bay\n\n  ## Harbor\n\n  Pier\n\n  ### Dock\n\n  Crane\n\n  ## Quay\n\n  Bollard\n\n# Shore\n"
  );
  const dock = idOf(doc, "heading", "Dock");
  const { acts, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoom(dock)).toBe(dock);
      expect(shownTexts(view)).toEqual(["Dock", "Crane"]);
      expect(crumbs(view).map(([words]) => words)).toEqual(["Plan", "Atlas", "Bay", "Harbor"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(shownTexts(view)).toEqual(["Harbor", "Pier", "Dock", "Crane"]);
      expect(zoomOutOneLevel(view)).toBe(true);
      expect(acts).toEqual([idOf(doc, "heading", "Harbor"), idOf(doc, "list_item", "Bay")]);
    },
    options
  );
});

test("an address of a callout's second paragraph zooms to the callout", async () => {
  const { doc, ydoc } = await seeded(
    "Headland\n\n:::callout\nA compass\n\nAn extra needle\n:::\n\nShore\n"
  );
  const needle = idOf(doc, "paragraph", "An extra needle");
  const { options } = zooms(needle);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoomedBlock()).toBe(blockIdOf(view.state.doc.child(1)));
      expect(shownTexts(view)).toEqual(["A compass", "An extra needle"]);
    },
    options
  );
});

test("a short id that begins two block ids is refused, as before", async () => {
  const { doc } = await seeded("Alpha\n\nBeta\n\nGamma\n");
  const short = "aaaaaaaa";
  const whole = "aaaaaaaa-0000-4000-8000-000000000000";
  const named = [short, whole, blockIdOf(doc.child(2))];
  const edited = doc.copy(
    Fragment.from(
      named.map((blockId, index) =>
        doc
          .child(index)
          .type.create({ ...doc.child(index).attrs, blockId }, doc.child(index).content)
      )
    )
  );
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(edited, ydoc.getXmlFragment("prosemirror"));
  const { options } = zooms(short);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect([blockIdOf(view.state.doc.child(0)), blockIdOf(view.state.doc.child(1))]).toEqual([
        short,
        whole,
      ]);
      expect(handle.zoomedBlock()).toBeNull();
      expect(shownTexts(view)).toEqual(["Alpha", "Beta", "Gamma"]);
      expect(handle.zoom(short)).toBeNull();
      expect(handle.zoom("AAAAAAAA-0000")).toBe(whole);
    },
    options
  );
});

test("a zoom into a folded row shows its children and leaves the fold as the reader kept it", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  const two = idOf(doc, "list_item", "Two");
  const { kept, options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const at = rowIndex(view.state.doc).byId.get(two)?.pos;
      if (at === undefined) throw new Error("Missing the row of Two");
      expect(toggleFold(view, at)).toBe(true);
      expect(shownTexts(view)).toEqual(["One", "Two", "Five"]);
      const stored = kept.length;
      expect(handle.zoom(two)).toBe(two);
      expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
      const three = positionOf(view.state.doc, "Three");
      view.dispatch(view.state.tr.insertText("x", three + 1));
      expect(shownTexts(view)).toEqual(["Two", "xThree", "Four", "Aside"]);
      expect(handle.zoom(null)).toBeNull();
      expect(shownTexts(view)).toEqual(["One", "Two", "Five"]);
      expect(kept.length).toBe(stored);
    },
    options
  );
});

test("a reader whose zoomed row is deleted goes to its nearest remaining row, and the address follows", async () => {
  await withTwoEditors(
    NESTED,
    ({ aliceHandle, alice, bob, sync }) => {
      const three = idOf(alice.state.doc, "list_item", "Three");
      expect(aliceHandle.zoom(three)).toBe(three);
      const at = positionOf(bob.state.doc, "Three");
      const $at = bob.state.doc.resolve(at);
      const item = $at.before();
      bob.dispatch(bob.state.tr.delete(item, item + $at.parent.nodeSize));
      sync();
      expect(aliceHandle.zoomedBlock()).toBe(idOf(alice.state.doc, "list_item", "Two"));
      expect(shownTexts(alice)).toEqual(["Two", "Aside"]);
    },
    ZOOMED_ROOM
  );
});

test.each([
  { removed: "Four", ancestor: "Three", texts: ["Three"] },
  { removed: "Three", ancestor: "Two", texts: ["Two", "Aside"] },
  { removed: "One", ancestor: null, texts: ["Five"] },
])(
  "deleting $removed replaces the address with $ancestor",
  async ({ removed, ancestor, texts }) => {
    const { doc, ydoc } = await seeded(NESTED);
    const four = idOf(doc, "list_item", "Four");
    const removedId = idOf(doc, "list_item", removed);
    const nextId = ancestor === null ? null : idOf(doc, "list_item", ancestor);
    const { acts, replaced, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, view }) => {
        expect(handle.zoom(four)).toBe(four);
        const other = new Y.Doc();
        try {
          Y.applyUpdate(other, Y.encodeStateAsUpdate(ydoc));
          const before = Y.encodeStateVector(other);
          const walk = (node: Y.XmlElement | Y.XmlFragment): Y.XmlElement | undefined => {
            for (const child of node.toArray()) {
              if (!(child instanceof Y.XmlElement)) continue;
              if (child.getAttribute(BLOCK_ID_ATTR) === removedId) return child;
              const found = walk(child);
              if (found) return found;
            }
            return undefined;
          };
          const item = walk(other.getXmlFragment("prosemirror"));
          const parent = item?.parent;
          if (!item || !(parent instanceof Y.XmlElement)) throw new Error(`Missing ${removed}`);
          parent.delete(parent.toArray().indexOf(item), 1);
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(other, before));
        } finally {
          other.destroy();
        }
        expect(handle.zoomedBlock()).toBe(nextId);
        expect(shownTexts(view)).toEqual([...texts]);
        expect(replaced).toEqual([nextId]);
        expect(acts).toEqual([]);
      },
      options
    );
  }
);

test("a new document name shows in the first crumb", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "list_item", "Three"));
      setZoomDocumentName(view, "Chart");
      expect(crumbs(view)[0]).toEqual(["Chart", "/plan"]);
    },
    options
  );
});

test("a row under a fold the zoom opens stays selected", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  const two = idOf(doc, "list_item", "Two");
  const three = idOf(doc, "list_item", "Three");
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const at = rowIndex(view.state.doc).byId.get(two)?.pos;
      if (at === undefined) throw new Error("Missing the row of Two");
      expect(toggleFold(view, at)).toBe(true);
      handle.zoom(two);
      selectRow(view, three);
      expect(selectedRows(view.state).map(({ node }) => blockIdOf(node))).toEqual([three]);
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(true);
      expect(handle.zoomedBlock()).toBe(three);
    },
    options
  );
});

test("the editor reports whether a zoom is active", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle }) => {
      expect(handle.zoomActive()).toBe(false);
      handle.zoom(idOf(doc, "paragraph", "Target"));
      expect(handle.zoomActive()).toBe(true);
      handle.zoom(null);
      expect(handle.zoomActive()).toBe(false);
    },
    options
  );
});

test("formatting and attribute changes cannot reach a row outside the zoom", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const { schema } = view.state;
      const strong = schema.marks.strong.create();
      view.dispatch(view.state.tr.addMark(1, 3, strong));
      handle.zoom(idOf(doc, "paragraph", "Target"));
      const before = view.state.doc;
      const target = positionOf(before, "Target");
      const after = positionOf(before, "After");
      for (const tr of [
        view.state.tr.addMark(after + 1, after + 3, strong),
        view.state.tr.removeMark(1, 3, strong),
        view.state.tr.setNodeAttribute(after, "blockId", "12345678-1234-4123-8123-123456789abc"),
        view.state.tr.insertText("x", target + 1).addMark(after + 2, after + 4, strong),
        view.state.tr.insertText("x", after + 1).setMeta("addToHistory", false),
      ]) {
        view.dispatch(tr);
        expect(view.state.doc === before).toBe(true);
      }
      view.dispatch(view.state.tr.addMark(target + 1, target + 3, strong));
      expect(view.state.doc.nodeAt(target)?.firstChild?.marks).toContainEqual(strong);
    },
    zooms().options
  );
});

test.each(["local", "shared"] as const)(
  "%s undo and redo outside the zoom show the whole document",
  async (undo) => {
    const { doc, ydoc } = await seeded(EDGES);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Target");
        const after = positionOf(view.state.doc, "After");
        view.dispatch(view.state.tr.insertText("x", after + 1));
        handle.zoom(target);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Before", "Target", "After"]);
        expect(acts).toEqual([null]);
        handle.zoom(target);
        press("Mod-Shift-z");
        expect(shownTexts(view)).toEqual(["Before", "Target", "xAfter"]);
        expect(acts).toEqual([null, null]);
      },
      { ...options, undo }
    );
  }
);

test.each([
  ["local", "After"],
  ["local", "Before"],
  ["shared", "After"],
  ["shared", "Before"],
] as const)(
  "%s undo that brings back the deleted row %s the zoomed row shows the whole document",
  async (undo, gone) => {
    const { doc, ydoc } = await seeded(EDGES);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Target");
        const at = positionOf(view.state.doc, gone);
        view.dispatch(view.state.tr.delete(at, at + (view.state.doc.nodeAt(at)?.nodeSize ?? 0)));
        handle.zoom(target);
        expect(shownTexts(view)).toEqual(["Target"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Before", "Target", "After"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that brings back the last row of a zoomed heading's section keeps the zoom and shows the row",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Dock\n\nOne\n\nTwo\n\n# Yard\n\nThree\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Dock");
        const at = positionOf(view.state.doc, "Two");
        view.dispatch(view.state.tr.delete(at, at + (view.state.doc.nodeAt(at)?.nodeSize ?? 0)));
        handle.zoom(section);
        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(section);
        expect(shownTexts(view)).toEqual(["Dock", "One", "Two"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of typing inside a zoomed heading's section keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Dock\n\nOne\n\n# Yard\n\nThree\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Dock");
        handle.zoom(section);
        view.dispatch(view.state.tr.insertText("x", positionOf(view.state.doc, "One") + 1));
        expect(shownTexts(view)).toEqual(["Dock", "xOne"]);
        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(section);
        expect(shownTexts(view)).toEqual(["Dock", "One"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of a change that joined the zoomed row with the row after it shows the whole document",
  async (undo) => {
    const { doc, ydoc } = await seeded(EDGES);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Target");
        const from = positionOf(view.state.doc, "Target") + 4;
        const to = positionOf(view.state.doc, "After") + 6;
        view.dispatch(view.state.tr.insertText("x", from, to));
        handle.zoom(target);
        expect(shownTexts(view)).toEqual(["Tarx"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Before", "Target", "After"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that brings back a heading right after a zoomed heading's section shows the whole document",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Dock\n\nWater\n\n# Berth\n\n# Yard\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Dock");
        const at = positionOf(view.state.doc, "Berth");
        view.dispatch(view.state.tr.delete(at, at + (view.state.doc.nodeAt(at)?.nodeSize ?? 0)));
        handle.zoom(section);
        expect(shownTexts(view)).toEqual(["Dock", "Water"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Dock", "Water", "Berth", "Yard"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of a row the reader added at the end of the zoom, or of a deleted row inside it, keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(`${EDGES}\n${NESTED}`);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Target");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Target") + 8;
        const { paragraph } = view.state.schema.nodes;
        view.dispatch(
          view.state.tr.insert(end, paragraph.create(null, view.state.schema.text("Added")))
        );
        expect(shownTexts(view)).toEqual(["Target", "Added"]);
        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Target"]);
        const two = idOf(doc, "list_item", "Two");
        handle.zoom(two);
        const aside = positionOf(view.state.doc, "Aside") - 1;
        view.dispatch(
          view.state.tr.delete(aside, aside + (view.state.doc.nodeAt(aside)?.nodeSize ?? 0))
        );
        expect(shownTexts(view)).toEqual(["Two", "Three", "Four"]);
        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(two);
        expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

const UNDO_ROWS = "Zempa\n\nNuvrel\n\nOskel\n";
const UNDO_SECTION = "Zempa\n\n# Nuvrel\n\nDovalo\n\n# Oskel\n";

function paragraphWithText(view: EditorView, text: string): Node {
  const { schema } = view.state;
  return schema.nodes.paragraph.create(null, schema.text(text));
}

test.each(["local", "shared"] as const)(
  "%s undo that restores a row before a zoomed heading and restores its text ends the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_SECTION);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Nuvrel");
        const before = positionOf(view.state.doc, "Zempa");
        const heading = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(view.state.tr.insertText("q", heading + 2).delete(before, heading));
        handle.zoom(section);
        expect(shownTexts(view)).toEqual(["Nquvrel", "Dovalo"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Dovalo", "Oskel"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores a row before a zoomed heading and restores its level ends the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(
      "Zempa\n\n# Nuvrel\n\nDovalo\n\n## Kervu\n\nFexin\n\n# Oskel\n"
    );
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Nuvrel");
        const before = positionOf(view.state.doc, "Zempa");
        const heading = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(view.state.tr.setNodeAttribute(heading, "level", 3).delete(before, heading));
        handle.zoom(section);
        expect(view.dom.querySelector("h3")?.textContent).toBe("Nuvrel");
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Dovalo", "Kervu", "Fexin", "Oskel"]);
        expect(view.dom.querySelector("h1")?.textContent).toBe("Nuvrel");
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores a row before a zoomed heading and removes a row in its section ends the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_SECTION);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Nuvrel");
        const before = positionOf(view.state.doc, "Zempa");
        const heading = positionOf(view.state.doc, "Nuvrel");
        const after = positionOf(view.state.doc, "Oskel");
        view.dispatch(
          view.state.tr.insert(after, paragraphWithText(view, "Fexin")).delete(before, heading)
        );
        handle.zoom(section);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo", "Fexin"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Dovalo", "Oskel"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores a deleted row between two rows in the zoom keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Oskel");
        view.dispatch(
          view.state.tr.insert(end, [
            paragraphWithText(view, "Fexin"),
            paragraphWithText(view, "Kervu"),
          ])
        );
        expect(shownTexts(view)).toEqual(["Nuvrel", "Fexin", "Kervu"]);
        separateUndoStep(view);
        const middle = positionOf(view.state.doc, "Fexin");
        const tail = positionOf(view.state.doc, "Kervu");
        view.dispatch(view.state.tr.delete(middle, tail));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Fexin", "Kervu"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores the last row deleted from a multi-row zoom keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.insert(end, paragraphWithText(view, "Kervu")));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);
        separateUndoStep(view);
        const tail = positionOf(view.state.doc, "Kervu");
        const after = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.delete(tail, after));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s redo of a row added at the end of the zoom keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.insert(end, paragraphWithText(view, "Fexin")));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Fexin"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-Shift-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Fexin"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s redo of a row added immediately before the zoomed row keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const start = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(view.state.tr.insert(start, paragraphWithText(view, "Fexin")));
        expect(shownTexts(view)).toEqual(["Fexin", "Nuvrel"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-Shift-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Fexin", "Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s redo of an Enter split inside the zoomed row keeps both halves in the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const at = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at + 4)));
        pressKey(view, "Enter");
        expect(shownTexts(view)).toEqual(["Nuv", "rel"]);
        press("Mod-z");
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-Shift-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuv", "rel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of a join inside the zoom restores both rows in the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.insert(end, paragraphWithText(view, "Kervu")));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);
        separateUndoStep(view);
        const gap = positionOf(view.state.doc, "Kervu");
        view.dispatch(view.state.tr.join(gap));
        expect(shownTexts(view)).toEqual(["NuvrelKervu"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of typing after a zoomed heading becomes a paragraph shows only that paragraph",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_SECTION);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "heading", "Nuvrel");
        handle.zoom(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo"]);
        const at = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(
          view.state.tr.setNodeMarkup(at, view.state.schema.nodes.paragraph, {
            [BLOCK_ID_ATTR]: target,
          })
        );
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        separateUndoStep(view);
        view.dispatch(view.state.tr.insertText("q", at + 1));
        expect(shownTexts(view)).toEqual(["qNuvrel"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of typing after a zoomed heading above a list becomes a paragraph keeps the list hidden",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Nuvrel\n\n- Dovalo\n\n# Oskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "heading", "Nuvrel");
        handle.zoom(target);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo"]);
        const at = positionOf(view.state.doc, "Nuvrel");
        view.dispatch(
          view.state.tr.setNodeMarkup(at, view.state.schema.nodes.paragraph, {
            [BLOCK_ID_ATTR]: target,
          })
        );
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        separateUndoStep(view);
        view.dispatch(view.state.tr.insertText("q", at + 1));
        expect(shownTexts(view)).toEqual(["qNuvrel"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(target);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores a row deleted in an earlier zoom ends a new zoom on its neighbour",
  async (undo) => {
    const { doc, ydoc } = await seeded(UNDO_ROWS);
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const target = idOf(doc, "paragraph", "Nuvrel");
        const before = idOf(doc, "paragraph", "Zempa");
        handle.zoom(target);
        const end = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.insert(end, paragraphWithText(view, "Kervu")));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);
        separateUndoStep(view);
        const tail = positionOf(view.state.doc, "Kervu");
        const after = positionOf(view.state.doc, "Oskel");
        view.dispatch(view.state.tr.delete(tail, after));
        handle.zoom(before);
        expect(shownTexts(view)).toEqual(["Zempa"]);
        handle.zoom(target);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Kervu", "Oskel"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores a same-level heading inside a zoomed section ends the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Nuvrel\n\nDovalo\n\n# Kervu\n\nFexin\n\n# Oskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Nuvrel");
        const at = positionOf(view.state.doc, "Kervu");
        view.dispatch(view.state.tr.setNodeAttribute(at, "level", 2));
        handle.zoom(section);
        expect(view.dom.querySelector("h2")?.textContent).toBe("Kervu");
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo", "Kervu", "Fexin"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo", "Kervu", "Fexin", "Oskel"]);
        expect(view.dom.querySelectorAll("h1")[1]?.textContent).toBe("Kervu");
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that restores the first row of a zoomed heading section keeps the zoom",
  async (undo) => {
    const { doc, ydoc } = await seeded("# Nuvrel\n\nDovalo\n\nKervu\n\n# Oskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const section = idOf(doc, "heading", "Nuvrel");
        const first = positionOf(view.state.doc, "Dovalo");
        const next = positionOf(view.state.doc, "Kervu");
        view.dispatch(view.state.tr.delete(first, next));
        handle.zoom(section);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Kervu"]);

        press("Mod-z");
        expect(handle.zoomedBlock()).toBe(section);
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo", "Kervu"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo of typing keeps a row restored by a peer outside the zoom hidden",
  async (undo) => {
    const {
      acts,
      options: { blockSchema, outlineRows, outlineZoom },
    } = zooms();
    await withTwoEditors(
      UNDO_ROWS,
      ({ aliceHandle, alice, bob, sync }) => {
        const target = idOf(alice.state.doc, "paragraph", "Nuvrel");
        aliceHandle.zoom(target);
        const end = positionOf(alice.state.doc, "Oskel");
        alice.dispatch(alice.state.tr.insert(end, paragraphWithText(alice, "Kervu")));
        sync();
        const tailId = idOf(alice.state.doc, "paragraph", "Kervu");
        expect(shownTexts(alice)).toEqual(["Nuvrel", "Kervu"]);
        separateUndoStep(alice);
        const tail = positionOf(alice.state.doc, "Kervu");
        const after = positionOf(alice.state.doc, "Oskel");
        alice.dispatch(alice.state.tr.delete(tail, after));
        sync();
        expect(shownTexts(bob)).toEqual(["Zempa", "Nuvrel", "Oskel"]);

        const { schema } = bob.state;
        const restored = schema.nodes.paragraph.create(
          { [BLOCK_ID_ATTR]: tailId },
          schema.text("Kervu")
        );
        bob.dispatch(bob.state.tr.insert(positionOf(bob.state.doc, "Oskel"), restored));
        sync();
        expect(idOf(alice.state.doc, "paragraph", "Kervu")).toBe(tailId);
        expect(shownTexts(alice)).toEqual(["Nuvrel"]);
        separateUndoStep(alice);
        const at = positionOf(alice.state.doc, "Nuvrel");
        alice.dispatch(alice.state.tr.insertText("q", at + 1));
        expect(shownTexts(alice)).toEqual(["qNuvrel"]);

        pressKey(alice, "Mod-z");
        expect(aliceHandle.zoomedBlock()).toBe(target);
        expect(shownTexts(alice)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { blockSchema, outlineRows, outlineZoom, undo }
    );
  }
);

function liftRows(view: EditorView, texts: readonly string[]): void {
  const { tr } = view.state;
  for (const text of texts) {
    const range = tr.doc.resolve(positionOf(tr.doc, text) + 1).blockRange();
    const target = range === null ? null : liftTarget(range);
    if (range === null || target === null) throw new Error(`Cannot lift ${text}`);
    tr.lift(range, target);
  }
  view.dispatch(tr);
}

function topTypes(view: EditorView): string[] {
  return view.state.doc.content.content.map((node) => node.type.name);
}

test.each(["local", "shared"] as const)(
  "%s undo that puts the zoomed paragraph back in its list keeps the zoom, and redo keeps it",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Nuvrel\n\nOskel\n");
    const { acts, options, replaced } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        liftRows(view, ["Nuvrel"]);
        expect(topTypes(view)).toEqual(["paragraph", "paragraph", "paragraph"]);
        handle.zoom(idOf(view.state.doc, "paragraph", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        const item = idOf(view.state.doc, "list_item", "Nuvrel");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        expect(handle.zoomedBlock()).toBe(item);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-Shift-z");
        const paragraph = idOf(view.state.doc, "paragraph", "Nuvrel");
        expect(topTypes(view)).toEqual(["paragraph", "paragraph", "paragraph"]);
        expect(handle.zoomedBlock()).toBe(paragraph);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
        expect(replaced).toEqual([item, paragraph]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s redo that takes a zoomed list item's paragraph out of its list moves the address to the paragraph",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Nuvrel\n\nOskel\n");
    const { acts, options, replaced } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        liftRows(view, ["Nuvrel"]);
        press("Mod-z");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        handle.zoom(idOf(view.state.doc, "list_item", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-Shift-z");
        const paragraph = idOf(view.state.doc, "paragraph", "Nuvrel");
        expect(topTypes(view)).toEqual(["paragraph", "paragraph", "paragraph"]);
        expect(handle.zoomedBlock()).toBe(paragraph);
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
        expect(replaced).toEqual([paragraph]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that puts the zoomed paragraph back in the middle of its list keeps the zoom",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Fexin\n- Nuvrel\n- Kervu\n\nOskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        liftRows(view, ["Nuvrel"]);
        expect(topTypes(view)).toEqual([
          "paragraph",
          "bullet_list",
          "paragraph",
          "bullet_list",
          "paragraph",
        ]);
        handle.zoom(idOf(view.state.doc, "paragraph", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        expect(handle.zoomedBlock()).toBe(idOf(view.state.doc, "list_item", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that changes the kind of the callout holding a zoomed heading ends the zoom",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n:::callout\n# Nuvrel\n\nDovalo\n:::\n\nOskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const callout = view.state.doc.child(0).nodeSize;
        expect(view.state.doc.nodeAt(callout)?.attrs.kind).toBe("note");
        view.dispatch(view.state.tr.setNodeAttribute(callout, "kind", "warning"));
        handle.zoom(idOf(view.state.doc, "heading", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel", "Dovalo"]);

        press("Mod-z");
        expect(view.state.doc.nodeAt(callout)?.attrs.kind).toBe("note");
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Dovalo", "Oskel"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that puts the zoomed paragraph back at the end of a list keeps the zoom",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Fexin\n- Nuvrel\n\nOskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        liftRows(view, ["Nuvrel"]);
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph", "paragraph"]);
        handle.zoom(idOf(view.state.doc, "paragraph", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        expect(handle.zoomedBlock()).toBe(idOf(view.state.doc, "list_item", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);
        expect(acts).toEqual([]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that puts the zoomed paragraph and a row beside it back in one list ends the zoom",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Nuvrel\n- Oskel\n\nKervu\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        liftRows(view, ["Nuvrel", "Oskel"]);
        expect(topTypes(view)).toEqual(["paragraph", "paragraph", "paragraph", "paragraph"]);
        handle.zoom(idOf(view.state.doc, "paragraph", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Nuvrel", "Oskel", "Kervu"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test.each(["local", "shared"] as const)(
  "%s undo that puts the zoomed paragraph back in a list and changes another row of that list ends the zoom",
  async (undo) => {
    const { ydoc } = await seeded("Zempa\n\n- Fexin\n- Nuvrel\n\nOskel\n");
    const { acts, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, press, view }) => {
        const { tr } = view.state;
        const nuvrel = tr.doc.resolve(positionOf(tr.doc, "Nuvrel") + 1).blockRange();
        const target = nuvrel === null ? null : liftTarget(nuvrel);
        if (nuvrel === null || target === null) throw new Error("Cannot lift Nuvrel");
        view.dispatch(tr.lift(nuvrel, target).insertText("q", positionOf(tr.doc, "Fexin") + 1));
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph", "paragraph"]);
        handle.zoom(idOf(view.state.doc, "paragraph", "Nuvrel"));
        expect(shownTexts(view)).toEqual(["Nuvrel"]);

        press("Mod-z");
        expect(topTypes(view)).toEqual(["paragraph", "bullet_list", "paragraph"]);
        expect(handle.zoomedBlock()).toBeNull();
        expect(shownTexts(view)).toEqual(["Zempa", "Fexin", "Nuvrel", "Oskel"]);
        expect(acts).toEqual([null]);
      },
      { ...options, undo }
    );
  }
);

test("a row key and the address of a list item's second paragraph open the same row", async () => {
  const { doc, ydoc } = await seeded("- First\n\n  Second\n- Outside\n");
  const { acts, options } = zooms();
  const second = idOf(doc, "paragraph", "Second");
  const first = idOf(doc, "list_item", "First");
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      selectRow(view, second);
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(true);
      expect(shownTexts(view)).toEqual(["First", "Second"]);
      expect(acts).toEqual([first]);
      handle.zoom(null);
      expect(handle.zoom(second)).toBe(second);
      expect(shownTexts(view)).toEqual(["First", "Second"]);
    },
    options
  );
});

test("an address under a nested heading opens its section", async () => {
  const { doc, ydoc } = await seeded("- First\n\n  ## Map\n\n  Inside\n\n  ## Land\n\n  Outside\n");
  const inside = idOf(doc, "paragraph", "Inside");
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(handle.zoomedBlock()).toBe(idOf(doc, "heading", "Map"));
      expect(shownTexts(view)).toEqual(["Map", "Inside"]);
    },
    zooms(inside).options
  );
});

test.each(["mark", "block"] as const)(
  "focusing a hidden %s while zoomed keeps the fold",
  async (kind) => {
    const { doc, ydoc } = await seeded(SECTIONS);
    const { kept, options } = zooms();
    await withMarksEditor(
      ydoc,
      ({ handle, view }) => {
        const coral = positionOf(view.state.doc, "Coral");
        view.dispatch(
          view.state.tr.addMark(
            coral + 1,
            coral + 6,
            view.state.schema.marks.proofComment.create({ by: "human:alice", id: "coral" })
          )
        );
        toggleFold(view, positionOf(view.state.doc, "Reef"));
        handle.zoom(idOf(doc, "heading", "Map"));
        expect(shownTexts(view)).not.toContain("Coral");
        const focused =
          kind === "mark"
            ? handle.focusMark("coral")
            : handle.focusBlock(idOf(doc, "paragraph", "Coral"));
        expect(focused).toBe(true);
        expect(shownTexts(view)).not.toContain("Coral");
        expect(kept).toHaveLength(1);
      },
      options
    );
  }
);

test("a zoomed heading the reader turns into a paragraph leaves only that paragraph shown", async () => {
  const { doc, ydoc } = await seeded("# Dock\n\nOne\n\nTwo\n\n# Yard\n\nThree\n");
  const dock = idOf(doc, "heading", "Dock");
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(dock);
      expect(shownTexts(view)).toEqual(["Dock", "One", "Two"]);
      const at = positionOf(view.state.doc, "Dock");
      view.dispatch(
        view.state.tr.setNodeMarkup(at, view.state.schema.nodes.paragraph, {
          [BLOCK_ID_ATTR]: dock,
        })
      );
      expect(handle.zoomedBlock()).toBe(dock);
      expect(shownTexts(view)).toEqual(["Dock"]);
    },
    ZOOMED_ROOM
  );
});

test("a zoomed heading a peer turns into a paragraph leaves only that paragraph shown", async () => {
  await withTwoEditors(
    "# Dock\n\nOne\n\nTwo\n\n# Yard\n\nThree\n",
    ({ aliceHandle, alice, bob, sync }) => {
      const dock = idOf(alice.state.doc, "heading", "Dock");
      aliceHandle.zoom(dock);
      expect(shownTexts(alice)).toEqual(["Dock", "One", "Two"]);
      const at = positionOf(bob.state.doc, "Dock");
      bob.dispatch(
        bob.state.tr.setNodeMarkup(at, bob.state.schema.nodes.paragraph, { [BLOCK_ID_ATTR]: dock })
      );
      sync();
      expect(aliceHandle.zoomedBlock()).toBe(dock);
      expect(shownTexts(alice)).toEqual(["Dock"]);
    },
    ZOOMED_ROOM
  );
});

test("a peer promoting a heading shrinks the zoom to the new section boundary", async () => {
  await withTwoEditors(
    SECTIONS,
    ({ aliceHandle, alice, bob, sync }) => {
      aliceHandle.zoom(idOf(alice.state.doc, "heading", "Map"));
      bob.dispatch(bob.state.tr.setNodeAttribute(positionOf(bob.state.doc, "Reef"), "level", 2));
      sync();
      expect(shownTexts(alice)).toEqual(["Map", "Island", "Cove"]);
    },
    ZOOMED_ROOM
  );
});

test("a folded heading inside a zoomed folded section still hides its rows", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      toggleFold(view, positionOf(view.state.doc, "Reef"));
      toggleFold(view, positionOf(view.state.doc, "Map"));
      handle.zoom(idOf(doc, "heading", "Map"));
      expect(shownTexts(view)).toEqual(["Map", "Island", "Cove", "Reef"]);
      const coral = idOf(doc, "paragraph", "Coral");
      selectRow(view, coral);
      expect(selectedRows(view.state)).toEqual([]);
    },
    zooms().options
  );
});

test("a comment is shown when a later occurrence of its mark is inside the zoom", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const before = idOf(doc, "paragraph", "Before");
      const target = positionOf(view.state.doc, "Target");
      const mark = view.state.schema.marks.proofComment.create({ by: "human:alice", id: "shared" });
      view.dispatch(view.state.tr.addMark(5, target + 3, mark));
      handle.zoom(idOf(doc, "paragraph", "Target"));
      expect(handle.markOffsets().has("shared")).toBe(true);
      expect(handle.zoomShows(before, "shared")).toBe(true);
      expect(handle.focusMark("shared")).toBe(true);
      expect(shownTexts(view)).toEqual(["Target"]);
    },
    zooms().options
  );
});

test("zooming out returns a hidden caret to the folded row", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const two = view.state.doc.resolve(positionOf(view.state.doc, "Two")).before();
      toggleFold(view, two);
      handle.zoom(idOf(doc, "list_item", "Three"));
      const three = positionOf(view.state.doc, "Three");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, three + 2)));
      handle.zoom(null);
      expect(shownTexts(view)).toEqual(["One", "Two", "Five"]);
      expect(view.state.selection.$head.parent.textContent).toBe("Two");
    },
    zooms().options
  );
});

test("a backward selection stays backward when both ends are clamped to the zoom", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "heading", "Map"));
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(
            view.state.doc,
            positionOf(view.state.doc, "Sand") + 1,
            positionOf(view.state.doc, "Intro") + 1
          )
        )
      );
      expect(view.state.selection.$anchor.parent.textContent).toBe("Coral");
      expect(view.state.selection.$head.parent.textContent).toBe("Map");
    },
    zooms().options
  );
});

test("truncated crumb labels expose their full text", async () => {
  const name =
    "A long heading with words the reader should still be able to read from the full label";
  const { doc, ydoc } = await seeded(`# ${name}\n\n## Map\n\nInside\n`);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "heading", "Map"));
      const links = view.dom.parentElement?.querySelectorAll(
        "[data-outline-crumbs] a:not([hidden])"
      );
      expect(links?.[0]?.getAttribute("title")).toBe("Plan");
      expect(links?.[1]?.getAttribute("title")).toBe(name);
    },
    zooms().options
  );
});

test.each([
  { split: false, visible: ["Target"] },
  { split: true, visible: ["Tar", "get"] },
])(
  "one peer update keeps both new edge rows hidden (local split: $split)",
  async ({ split, visible }) => {
    await withTwoEditors(
      EDGES,
      ({ aliceHandle, alice, bob, sync }) => {
        aliceHandle.zoom(idOf(alice.state.doc, "paragraph", "Target"));
        if (split) {
          alice.dispatch(alice.state.tr.split(positionOf(alice.state.doc, "Target") + 4));
          sync();
        }
        const { schema } = bob.state;
        const before = positionOf(bob.state.doc, visible[0]);
        const after = positionOf(bob.state.doc, "After");
        bob.dispatch(
          bob.state.tr
            .insert(after, schema.nodes.paragraph.create(null, schema.text("Later")))
            .insert(before, schema.nodes.paragraph.create(null, schema.text("Earlier")))
        );
        sync();
        expect(shownTexts(bob)).toEqual(["Before", "Earlier", ...visible, "Later", "After"]);
        expect(shownTexts(alice)).toEqual([...visible]);
      },
      ZOOMED_ROOM
    );
  }
);

test.each([
  { start: 1, ordinal: 3 },
  { start: 5, ordinal: 7 },
])(
  "zooming into an ordered list that starts at $start keeps item $ordinal",
  async ({ start, ordinal }) => {
    const { doc, ydoc } = await seeded(`${start}. One\n${start + 1}. Two\n${ordinal}. Three\n`);
    await withMarksEditor(
      ydoc,
      ({ handle, view }) => {
        handle.zoom(idOf(doc, "list_item", "Three"));
        const item = view.dom.querySelector<HTMLElement>("li[data-outline-zoom-row]");
        expect(item?.getAttribute("style") ?? "").toContain(`counter-set: list-item ${ordinal}`);
      },
      zooms().options
    );
  }
);

test("a selection of rows is trimmed at the zoom boundary", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const target = idOf(doc, "paragraph", "Target");
      const after = idOf(doc, "paragraph", "After");
      const rows = rowIndex(view.state.doc).byId;
      const targetRow = rows.get(target);
      const afterRow = rows.get(after);
      if (targetRow === undefined || afterRow === undefined) throw new Error("Missing rows");
      view.dispatch(setRowSelection(view.state.tr, [targetRow, afterRow]));
      handle.zoom(target);
      expect(selectedRows(view.state).map(({ node }) => blockIdOf(node))).toEqual([target]);
    },
    zooms().options
  );
});

test("zooming out moves a selected hidden row to the fold without opening it", async () => {
  const { doc, ydoc } = await seeded(NESTED);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const two = view.state.doc.resolve(positionOf(view.state.doc, "Two")).before();
      toggleFold(view, two);
      const three = idOf(doc, "list_item", "Three");
      handle.zoom(three);
      selectRow(view, three);
      handle.zoom(null);
      expect(shownTexts(view)).toEqual(["One", "Two", "Five"]);
      expect(view.state.selection.$head.parent.textContent).toBe("Two");
    },
    zooms().options
  );
});

test("a block focus shifts the zoom to an empty paragraph", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const { schema, doc: before } = view.state;
      view.dispatch(view.state.tr.insert(before.content.size, schema.nodes.paragraph.create()));
      const blank = idOf(view.state.doc, "paragraph", "");
      handle.zoom(idOf(doc, "paragraph", "Target"));
      expect(handle.focusBlock(blank, { scroll: false })).toBe(true);
      expect(handle.zoomedBlock()).toBe(blank);
      expect(shownTexts(view)).toEqual([""]);
    },
    zooms().options
  );
});

test("deleting a comment removes its anchor from the entire document while zoomed", async () => {
  const { doc, ydoc } = await seeded(EDGES);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const target = positionOf(view.state.doc, "Target");
      const mark = view.state.schema.marks.proofComment.create({ by: "human:alice", id: "shared" });
      view.dispatch(view.state.tr.addMark(5, target + 3, mark));
      handle.zoom(idOf(doc, "paragraph", "Target"));
      expect(handle.markOffsets().has("shared")).toBe(true);
      handle.removeMark("shared");
      expect(handle.markOffsets().has("shared")).toBe(false);
      handle.zoom(null);
      expect(view.dom.querySelector('[data-id="shared"]')).toBeNull();
    },
    zooms().options
  );
});

test("an editor with outline rows and no zoom settings leaves the zoom keys alone", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      selectRow(view, idOf(doc, "list_item", "Two"));
      expect(press(view, rowKeys.zoomIn.key, {})).toBe(false);
      expect(handle.zoom(idOf(doc, "list_item", "Two"))).toBeNull();
      expect(handle.zoomActive()).toBe(false);
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(view.dom.parentElement?.querySelector("[data-outline-crumbs]")).toBeNull();
    },
    { ...options, outlineZoom: undefined }
  );
});

test("a crumb pressed from the keyboard hands the focus to the row it zooms to", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const rowAt = (id: string) => {
        const pos = rowIndex(view.state.doc).rows.find(({ node }) => blockIdOf(node) === id)?.pos;
        if (pos === undefined) throw new Error(`Missing the row ${id}`);
        return pos;
      };
      const two = idOf(doc, "list_item", "Two");
      handle.zoom(idOf(doc, "list_item", "Four"));
      pressCrumb(view, "Two");
      expect(view.hasFocus()).toBe(true);
      expect(selectedRows(view.state).map(({ pos }) => pos)).toEqual([rowAt(two)]);
      pressCrumb(view, "Plan");
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(view.hasFocus()).toBe(true);
      expect(selectedRows(view.state).map(({ pos }) => pos)).toEqual([rowAt(two)]);
    },
    options
  );
});

test("keyboard exit from a list container selects its first row", async () => {
  const { doc, ydoc } = await seeded("Before\n\n- First\n- Second\n\nAfter\n");
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const listId = idOf(doc, "bullet_list", "FirstSecond");
      expect(handle.zoom(listId)).toBe(listId);
      expect(shownTexts(view)).toEqual(["First", "Second"]);
      const listPos = view.state.doc.firstChild?.nodeSize;
      if (listPos === undefined) throw new Error("Missing the row before the list");
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, listPos)));

      pressCrumb(view, "Plan");
      expect(handle.zoomActive()).toBe(false);
      expect(view.hasFocus()).toBe(true);
      expect(selectedWords(view)).toEqual(["First"]);
    },
    ZOOMED_ROOM
  );
});

test("a peer rename keeps focus on the crumb's row and it still activates", async () => {
  await withTwoEditors(
    SECTIONS,
    ({ aliceHandle, alice, bob, sync }) => {
      const parent = idOf(alice.state.doc, "heading", "Map");
      aliceHandle.zoom(idOf(alice.state.doc, "heading", "Reef"));
      crumbLink(alice, "Map").focus();
      const from = positionOf(bob.state.doc, "Map") + 1;
      bob.dispatch(bob.state.tr.insertText("Chart", from, from + 3));
      sync();
      const renamed = crumbLink(alice, "Chart");
      expect(alice.root.activeElement === renamed).toBe(true);
      renamed.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      expect(aliceHandle.zoomedBlock()).toBe(parent);
      expect(selectedWords(alice)).toEqual(["Chart"]);
    },
    ZOOMED_ROOM
  );
});

test("a peer removing a focused crumb returns focus to the zoomed editor", async () => {
  await withTwoEditors(
    SECTIONS,
    ({ aliceHandle, alice, bob, sync }) => {
      const target = idOf(alice.state.doc, "heading", "Reef");
      aliceHandle.zoom(target);
      const removed = crumbLink(alice, "Map");
      removed.focus();
      const from = positionOf(bob.state.doc, "Map");
      const size = bob.state.doc.nodeAt(from)?.nodeSize;
      if (size === undefined) throw new Error("Missing the heading to delete");
      bob.dispatch(bob.state.tr.delete(from, from + size));
      sync();
      expect(removed.isConnected).toBe(false);
      expect(alice.root.activeElement === alice.dom).toBe(true);
      removed.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
      expect(aliceHandle.zoomedBlock()).toBe(target);
    },
    ZOOMED_ROOM
  );
});

test.each([
  { remove: false, selected: "Map" },
  { remove: true, selected: "Atlas" },
])(
  "the document crumb selects $selected when a peer edit lands during activation",
  async ({ remove, selected }) => {
    let whileLeaving = () => {};
    await withTwoEditors(
      SECTIONS,
      ({ aliceHandle, alice, bob, sync }) => {
        aliceHandle.zoom(idOf(alice.state.doc, "heading", "Map"));
        const { doc, schema } = bob.state;
        if (remove) {
          const from = positionOf(doc, "Map");
          const size = doc.nodeAt(from)?.nodeSize;
          if (size === undefined) throw new Error("Missing the heading to delete");
          bob.dispatch(bob.state.tr.delete(from, from + size));
        } else {
          const inserted = schema.nodes.paragraph.create(null, schema.text("A new introduction"));
          bob.dispatch(bob.state.tr.insert(0, inserted));
        }
        whileLeaving = sync;
        pressCrumb(alice, "Plan");
        expect(aliceHandle.zoomActive()).toBe(false);
        expect(selectedWords(alice)).toEqual([selected]);
      },
      {
        ...ZOOMED_ROOM,
        outlineZoom: { ...ZOOMED_ROOM.outlineZoom, onZoom: (id) => id === null && whileLeaving() },
      }
    );
  }
);

test("a pointer click on another crumb does not select its row while a crumb has focus", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "heading", "Reef"));
      crumbLink(view, "Plan").focus();
      crumbLink(view, "Map").dispatchEvent(
        new window.MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 })
      );
      expect(handle.zoomedBlock()).toBe(idOf(doc, "heading", "Map"));
      expect(selectedWords(view)).toEqual([]);
    },
    ZOOMED_ROOM
  );
});

test("a crumb pressed from the keyboard leaves the reader's fold folded and selects the folded row", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      toggleFold(view, view.state.doc.resolve(positionOf(view.state.doc, "Two")).before());
      handle.zoom(idOf(doc, "list_item", "Three"));
      const scrolled: string[] = [];
      const proto = window.HTMLElement.prototype;
      const scrollIntoView = Object.getOwnPropertyDescriptor(proto, "scrollIntoView");
      Object.defineProperty(proto, "scrollIntoView", {
        configurable: true,
        value(this: HTMLElement) {
          scrolled.push(this.getAttribute("data-block-id") ?? "");
        },
      });
      try {
        pressCrumb(view, "Plan");
      } finally {
        if (scrollIntoView === undefined) Reflect.deleteProperty(proto, "scrollIntoView");
        else Object.defineProperty(proto, "scrollIntoView", scrollIntoView);
      }
      expect(view.dom.hasAttribute("data-outline-zoomed")).toBe(false);
      expect(shownTexts(view)).toEqual(["Atlas", "One", "Two", "Five"]);
      expect(view.hasFocus()).toBe(true);
      expect(selectedWords(view)).toEqual(["Two"]);
      expect(scrolled.at(-1)).toBe(idOf(doc, "list_item", "Two"));
    },
    options
  );
});

test("a crumb pressed from the keyboard in a document the reader cannot edit hands the focus to the document", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "list_item", "Four"));
      pressCrumb(view, "Two");
      expect(view.editable).toBe(false);
      expect(view.root.activeElement === view.dom).toBe(true);
      expect(selectedWords(view)).toEqual(["Two"]);
    },
    { ...options, access: "read" }
  );
});

test("a path longer than its line folds its middle into one crumb that zooms to the deepest row it folds", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const proto = window.HTMLElement.prototype;
      const kept = ["scrollWidth", "clientWidth"].map(
        (name) => [name, Object.getOwnPropertyDescriptor(proto, name)] as const
      );
      const isLine = (element: HTMLElement) => element.matches("[data-outline-crumbs]");
      Object.defineProperty(proto, "scrollWidth", {
        configurable: true,
        get(this: HTMLElement) {
          if (!isLine(this)) return 0;
          return [...this.children]
            .filter((child) => !child.hasAttribute("hidden"))
            .reduce((width, child) => width + (child.tagName === "A" ? 60 : 10), 0);
        },
      });
      Object.defineProperty(proto, "clientWidth", {
        configurable: true,
        get(this: HTMLElement) {
          return isLine(this) ? 220 : 0;
        },
      });
      try {
        const two = idOf(doc, "list_item", "Two");
        const three = idOf(doc, "list_item", "Three");
        handle.zoom(idOf(doc, "list_item", "Four"));
        expect(crumbs(view)).toEqual([
          ["Plan", "/plan"],
          ["…", `/plan#b-${two}`],
          ["Three", `/plan#b-${three}`],
        ]);
        const folded = crumbLink(view, "…");
        expect(folded.title).toBe("Atlas › One › Two");
        expect(folded.getAttribute("aria-label")).toBe("Atlas › One › Two");
        folded.dispatchEvent(new window.MouseEvent("click", { bubbles: true, cancelable: true }));
        expect(shownTexts(view)).toEqual(["Two", "Three", "Four", "Aside"]);
        expect(crumbs(view).map(([words]) => words)).toEqual(["Plan", "Atlas", "One"]);
      } finally {
        for (const [name, descriptor] of kept) {
          if (descriptor === undefined) Reflect.deleteProperty(proto, name);
          else Object.defineProperty(proto, name, descriptor);
        }
      }
    },
    options
  );
});

test("resizing the path keeps focus on the row represented by the focused crumb", async () => {
  const { doc, ydoc } = await seeded(`# Atlas\n\n${NESTED}`);
  await withDomWindow(async (win) => {
    const resize = installWindowResizeObserver();
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      ...ZOOMED_ROOM,
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      const { view } = handle;
      handle.zoom(idOf(doc, "list_item", "Three"));
      const line = view.dom.previousElementSibling;
      if (line === null || !line.matches("[data-outline-crumbs]")) {
        throw new Error("Missing the crumb line");
      }
      let width = 220;
      let measurements = 0;
      let onMeasure = () => {};
      Object.defineProperties(line, {
        clientWidth: { get: () => width },
        scrollWidth: {
          get: () => {
            const size = [...line.children]
              .filter((child) => !child.hasAttribute("hidden"))
              .reduce((sum, child) => {
                if (child.tagName !== "A") return sum + 10;
                return sum + (child.textContent === "Renamed plan" ? 10 : 60);
              }, 0);
            measurements++;
            onMeasure();
            return size;
          },
        },
      });
      handle.zoom(idOf(doc, "list_item", "Four"));
      const afterDraw = measurements;
      expect(afterDraw).toBeGreaterThan(0);
      resize.resize(line);
      expect(measurements).toBe(afterDraw);
      const more = crumbLink(view, "…");
      more.focus();
      expect(view.root.activeElement === more).toBe(true);
      width = 500;
      resize.resize(line);
      const two = crumbLink(view, "Two");
      expect(view.root.activeElement === two).toBe(true);

      width = 220;
      resize.resize(line);
      expect(view.root.activeElement === crumbLink(view, "…")).toBe(true);
      const stale = new window.MouseEvent("click", { bubbles: true, cancelable: true });
      two.dispatchEvent(stale);
      expect(stale.defaultPrevented).toBe(true);
      expect(handle.zoomedBlock()).toBe(idOf(doc, "list_item", "Four"));

      width = 500;
      resize.resize(line);
      const atlas = crumbLink(view, "Atlas");
      atlas.focus();
      width = 220;
      resize.resize(line);
      const covering = crumbLink(view, "…");
      expect(view.root.activeElement === covering).toBe(true);
      expect(covering.getAttribute("href")).toBe(two.getAttribute("href"));
      width = 500;
      resize.resize(line);
      expect(view.root.activeElement === atlas).toBe(true);

      width = 220;
      resize.resize(line);
      crumbLink(view, "Plan").focus();
      covering.focus();
      width = 500;
      resize.resize(line);
      expect(view.root.activeElement === two).toBe(true);

      const duringFit = measurements + 4;
      onMeasure = () => {
        if (measurements === duringFit) handle.setDocumentName("Renamed plan");
      };
      width = 220;
      resize.resize(line);
      expect(crumbLink(view, "Renamed plan").getAttribute("href")).toBe("/plan");
      expect(crumbLink(view, "…").title).toBe("Atlas › One");
      expect(crumbLink(view, "…").getAttribute("href")).toBe(
        `/plan#b-${idOf(doc, "list_item", "One")}`
      );
    } finally {
      await handle.destroy();
      resize.restore();
    }
  });
});

test("a row a peer adds right before the next heading joins the zoomed heading's section", async () => {
  await withTwoEditors(
    SECTIONS,
    ({ aliceHandle, alice, bob, sync }) => {
      aliceHandle.zoom(idOf(alice.state.doc, "heading", "Map"));
      const { schema } = bob.state;
      bob.dispatch(
        bob.state.tr.insert(
          positionOf(bob.state.doc, "Shore"),
          schema.nodes.paragraph.create(null, schema.text("Tide"))
        )
      );
      sync();
      expect(shownTexts(alice)).toEqual(["Map", "Island", "Cove", "Reef", "Coral", "Tide"]);
    },
    ZOOMED_ROOM
  );
});

test("a row the reader adds right before the next heading joins the zoomed heading's section", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      const section = idOf(doc, "heading", "Map");
      handle.zoom(section);
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          positionOf(view.state.doc, "Shore"),
          schema.nodes.paragraph.create(null, schema.text("Tide"))
        )
      );
      expect(handle.zoomedBlock()).toBe(section);
      expect(shownTexts(view)).toEqual(["Map", "Island", "Cove", "Reef", "Coral", "Tide"]);
    },
    ZOOMED_ROOM
  );
});

test("a picture that settles and a plugin's fix-up may change rows outside the zoom, and the reader's own edit may not", async () => {
  const { doc, ydoc } = await seeded(SECTIONS);
  const { options } = zooms();
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      handle.zoom(idOf(doc, "heading", "Map"));
      const outside = (words = "Sand") => {
        const sand = positionOf(view.state.doc, words);
        return view.state.tr.insertText("x", sand + 1);
      };
      view.dispatch(outside());
      expect(view.state.doc.textContent).toContain("Sand");
      expect(view.state.doc.textContent).not.toContain("xSand");
      view.dispatch(outside().setMeta(PENDING_PICTURE_SETTLE_META, "upload-1"));
      expect(view.state.doc.textContent).toContain("xSand");
      view.dispatch(outside("xSand").setMeta("appendedTransaction", view.state.tr));
      expect(view.state.doc.textContent).toContain("xxSand");
    },
    options
  );
});
