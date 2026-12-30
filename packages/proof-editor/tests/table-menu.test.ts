import { expect, test } from "bun:test";
import { TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { selectedRect } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { withDomWindow } from "./dom-window";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { control, emptyLine, HOST, items, key, LINE, labels, menu } from "./menu-dom";
import { documentTable, placeInCell, TABLE_ACTIONS, TABLE_DOCUMENT } from "./table-actions";
import { withTwoEditors } from "./two-editors";
import { installWindowResizeObserver } from "./window-resize-observer";

const BODY_ACTIONS = [
  "Add row above",
  "Add row below",
  "Add column left",
  "Add column right",
  "Delete row",
  "Delete column",
];

function tableButton(view: EditorView): HTMLButtonElement | null {
  return control(view, "Edit table");
}

function inBodyCell(run: (editor: MarksEditor) => void): Promise<void> {
  return withMarksEditor(
    TABLE_DOCUMENT,
    (editor) => {
      const { view, handle } = editor;
      placeInCell(view, 2, 1);
      view.focus();
      handle.setInsertHost(HOST);
      run(editor);
    },
    { undo: "shared" }
  );
}

test("B1: the Edit table button is outside the table and level with the caret's row", async () => {
  await inBodyCell(({ view }) => {
    const container = view.dom.parentElement;
    const row = view.dom.querySelectorAll("tr")[2];
    const table = view.dom.querySelector("table");
    if (!container || !table || !row) throw new Error("missing a table, row, or editor container");
    const box = (left: number, top: number) => new window.DOMRect(left, top, 200, 30);
    container.getBoundingClientRect = () => box(50, 20);
    table.getBoundingClientRect = () => box(50, 35);
    row.getBoundingClientRect = () => box(50, 87);
    view.dispatch(view.state.tr);
    const button = tableButton(view);
    if (!button) throw new Error("missing Edit table button");
    Object.defineProperty(button, "offsetWidth", { value: 28 });
    view.dispatch(view.state.tr);
    expect(button.closest("table, td, th, .ProseMirror")).toBeNull();
    expect(button.parentElement).toBe(container);
    expect(button.style.left).toBe("-32px");
    expect(button.style.top).toBe("82px");
  });
});

test("B1: without room, Edit table ends at the first cell's text", async () => {
  await inBodyCell(({ view }) => {
    const container = view.dom.parentElement;
    const clip = container?.parentElement;
    const table = view.dom.querySelector("table");
    const firstCell = table?.rows[2].cells[0];
    const button = tableButton(view);
    if (!container || !clip || !table || !firstCell || !button) {
      throw new Error("missing the table, first cell, button or its ancestors");
    }
    const width = 28;
    container.getBoundingClientRect = () => new window.DOMRect(50, 20, 200, 150);
    table.getBoundingClientRect = () => new window.DOMRect(50, 35, 200, 120);
    clip.getBoundingClientRect = () => new window.DOMRect(25, 0, 225, 170);
    clip.style.overflowX = "hidden";
    Object.defineProperty(clip, "clientLeft", { value: 4 });
    firstCell.getBoundingClientRect = () => new window.DOMRect(51, 87, 100, 30);
    Object.defineProperty(firstCell, "clientLeft", { value: 1 });
    firstCell.style.paddingLeft = "12px";
    Object.defineProperty(button, "offsetWidth", { value: width });
    view.coordsAtPos = () => ({ bottom: 110, left: 70, right: 70, top: 90 });
    view.dispatch(view.state.tr);
    const buttonLeft = 50 + Number.parseFloat(button.style.left);
    const buttonRight = buttonLeft + width;
    const textLeft = 51 + 1 + 12;
    expect(buttonRight).toBe(textLeft);
    const pressX = textLeft + 5;
    expect(pressX >= buttonLeft && pressX < buttonRight).toBe(false);
  });
});

for (const [caret, caretLeft, buttonRight] of [
  ["leaves the caret alone", 180, 63],
  ["gives way to a caret at the table's edge", 55, 55],
  ["stays beside the table with the caret scrolled past its edge", -20, 50],
] as const) {
  test(`B1: without room, Edit table of a table scrolled sideways ${caret}`, async () => {
    await inBodyCell(({ view }) => {
      const container = view.dom.parentElement;
      const table = view.dom.querySelector("table");
      const firstCell = table?.rows[2].cells[0];
      const button = tableButton(view);
      if (!container || !table || !firstCell || !button) {
        throw new Error("missing the table, first cell, button or container");
      }
      container.getBoundingClientRect = () => new window.DOMRect(50, 20, 200, 150);
      table.getBoundingClientRect = () => new window.DOMRect(50, 35, 200, 120);
      Object.defineProperty(table, "scrollLeft", { value: 300 });
      firstCell.getBoundingClientRect = () => new window.DOMRect(-250, 87, 100, 30);
      Object.defineProperty(firstCell, "clientLeft", { value: 1 });
      firstCell.style.paddingLeft = "12px";
      Object.defineProperty(button, "offsetWidth", { value: 48 });
      view.coordsAtPos = () => ({ bottom: 110, left: caretLeft, right: caretLeft, top: 90 });
      view.dispatch(view.state.tr);
      expect(50 + Number.parseFloat(button.style.left) + 48).toBe(buttonRight);
    });
  });
}

for (const [caret, caretLeft, buttonLeft] of [
  ["stands at the edge of what shows", 180, 20],
  ["gives way to a caret near that edge", 55, 55 - 48],
  ["gives way to a caret scrolled past that edge", -20, 20 - 48],
] as const) {
  test(`B1: Edit table of a table in a page scrolled sideways ${caret}, and its menu opens there`, async () => {
    await inBodyCell(({ view }) => {
      const container = view.dom.parentElement;
      const table = view.dom.querySelector("table");
      const firstCell = table?.rows[2].cells[0];
      const button = tableButton(view);
      const inner = container?.parentElement;
      const page = inner?.parentElement;
      if (!container || !table || !firstCell || !button || !inner || !page) {
        throw new Error("missing the table, first cell, button or the boxes around them");
      }
      page.style.overflowX = "auto";
      page.getBoundingClientRect = () => new window.DOMRect(18, 0, 400, 300);
      Object.defineProperty(page, "clientLeft", { value: 2 });
      inner.style.overflowX = "auto";
      inner.getBoundingClientRect = () => new window.DOMRect(-100, 0, 580, 300);
      container.getBoundingClientRect = () => new window.DOMRect(-76, 20, 532, 150);
      Object.defineProperty(container, "clientWidth", { value: 532 });
      table.getBoundingClientRect = () => new window.DOMRect(-76, 35, 532, 120);
      Object.defineProperty(table, "scrollLeft", { value: 700 });
      firstCell.getBoundingClientRect = () => new window.DOMRect(-776, 87, 130, 30);
      Object.defineProperty(firstCell, "clientLeft", { value: 1 });
      firstCell.style.paddingLeft = "12px";
      Object.defineProperty(button, "offsetWidth", { value: 48 });
      view.coordsAtPos = () => ({ bottom: 110, left: caretLeft, right: caretLeft, top: 90 });
      view.dispatch(view.state.tr);
      expect(Number.parseFloat(button.style.left) - 76).toBe(buttonLeft);
      button.click();
      expect(Number.parseFloat(menu(view)?.style.left ?? "") - 76).toBe(20);
    });
  });
}

for (const [name, markdown, putCaret] of [
  ["Edit table", TABLE_DOCUMENT, (view: EditorView) => placeInCell(view, 2, 1)],
  ["Insert", LINE, emptyLine],
] as const) {
  test(`${name} is placed again when its size changes, until the editor goes`, async () => {
    const { parseMarkdown } = await createHeadlessProof();
    const ydoc = new Y.Doc();
    prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
    await withDomWindow(async (win) => {
      const sizes = installWindowResizeObserver();
      const root = win.document.body.appendChild(win.document.createElement("div"));
      const handle = await createProofEditor(root as unknown as HTMLElement, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
      });
      putCaret(handle.view);
      handle.view.focus();
      handle.setInsertHost(HOST);
      const button = control(handle.view, name);
      if (!button) throw new Error(`missing the ${name} button`);
      button.style.top = "-1px";
      sizes.resize(button);
      expect(button.style.top).not.toBe("-1px");
      await handle.destroy();
      expect(sizes.watched(button)).toBe(false);
      sizes.restore();
    });
  });
}

for (const mode of ["no host", "comment", "read"] as const) {
  test(`B2: ${mode} draws no control and does not take Mod+/`, async () => {
    await inBodyCell(({ handle, view }) => {
      expect(tableButton(view)).not.toBeNull();
      if (mode === "no host") handle.setInsertHost(null);
      else handle.setAccess(mode);
      const doc = view.state.doc;
      expect(key(view, "/", true)).toBe(false);
      expect(view.state.doc).toBe(doc);
      expect(tableButton(view)).toBeNull();
      expect(menu(view)).toBeNull();
    });
  });
}

test("B3: the table button opens all six actions in a body cell", async () => {
  await inBodyCell(({ view }) => {
    tableButton(view)?.click();
    expect(labels(view)).toEqual(BODY_ACTIONS);
    expect(menu(view)?.closest("table, td, th, .ProseMirror")).toBeNull();
  });
});

test("B4: Mod+/ opens the menu without typing a slash", async () => {
  await inBodyCell(({ view }) => {
    const before = view.state.doc;
    expect(key(view, "/", true)).toBe(true);
    expect(labels(view)).toEqual(BODY_ACTIONS);
    expect(view.state.doc).toBe(before);
  });
});

test("B5: ArrowDown moves only the active item and Enter adds one row below the original cell", async () => {
  await inBodyCell(({ depths, view }) => {
    view.endOfTextblock = (dir) => dir === "down";
    expect(key(view, "/", true)).toBe(true);
    const { selection } = view.state;
    const pick = () =>
      menu(view)?.querySelector('[role="menuitem"][data-highlighted]')?.textContent;
    expect(pick()).toBe("Add row above");
    expect(key(view, "ArrowDown")).toBe(true);
    expect(pick()).toBe("Add row below");
    expect(view.state.selection.eq(selection)).toBe(true);
    const dispatch = view.dispatch.bind(view);
    const changes: Transaction[] = [];
    view.dispatch = (tr) => {
      if (tr.docChanged) changes.push(tr);
      dispatch(tr);
    };
    const before = depths().yjs;
    expect(key(view, "Enter")).toBe(true);
    expect(changes).toHaveLength(1);
    expect(depths().yjs).toBe(before + 1);
    const table = documentTable(view.state.doc);
    expect(table.childCount).toBe(5);
    expect(table.child(2).child(1).textContent).toBe("B2");
    expect(table.child(3).textContent).toBe("");
    expect(table.child(4).child(1).textContent).toBe("C2");
    expect(selectedRect(view.state)).toMatchObject({ top: 3, left: 1 });
    expect(menu(view)).toBeNull();
  });
});

test("B6: Escape closes the menu and keeps the caret in the same cell", async () => {
  await inBodyCell(({ view }) => {
    expect(key(view, "/", true)).toBe(true);
    const before = view.state.selection;
    expect(key(view, "Escape")).toBe(true);
    expect(menu(view)).toBeNull();
    expect(view.state.selection.eq(before)).toBe(true);
  });
});

test("B7: the menu closes when the caret leaves the table", async () => {
  await inBodyCell(({ view }) => {
    expect(key(view, "/", true)).toBe(true);
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
    expect(menu(view)).toBeNull();
    expect(tableButton(view)).toBeNull();
  });
});

for (const action of ["add-row-below", "delete-column"] as const) {
  test(`B7: the menu closes when a peer runs ${action}`, async () => {
    await withTwoEditors(TABLE_DOCUMENT, ({ alice, aliceHandle, bob, sync }) => {
      placeInCell(alice, 1, 0);
      placeInCell(bob, 2, 1);
      aliceHandle.setInsertHost(HOST);
      expect(key(alice, "/", true)).toBe(true);
      expect(labels(alice)).toEqual(BODY_ACTIONS);
      const entry = TABLE_ACTIONS.find((entry) => entry.name === action);
      expect(entry?.run(bob)).toBe(true);
      sync();
      expect(alice.state.selection.$head.node(-1).type.name).toBe("table_cell");
      expect(tableButton(alice)).not.toBeNull();
      expect(menu(alice)).toBeNull();
    });
  });
}

test("B8: the header menu has no Add row above", async () => {
  await inBodyCell(({ view }) => {
    placeInCell(view, 0, 0);
    expect(key(view, "/", true)).toBe(true);
    expect(labels(view)).toEqual(BODY_ACTIONS.slice(1));
  });
});

test("B9: neither the header nor the last body row offers Delete row", async () => {
  await withMarksEditor("Peer\n\n| H1 | H2 |\n| --- | --- |\n| B1 | B2 |", ({ handle, view }) => {
    handle.setInsertHost(HOST);
    for (const row of [0, 1]) {
      placeInCell(view, row, 0);
      expect(key(view, "/", true)).toBe(true);
      expect(labels(view)).toContain("Add row below");
      expect(labels(view)).not.toContain("Delete row");
      expect(key(view, "Escape")).toBe(true);
    }
  });
});

test("B10: a one-column table offers no Delete column", async () => {
  await withMarksEditor("Peer\n\n| H |\n| --- |\n| A |\n| B |", ({ handle, view }) => {
    handle.setInsertHost(HOST);
    placeInCell(view, 1, 0);
    expect(key(view, "/", true)).toBe(true);
    expect(labels(view)).toEqual(BODY_ACTIONS.slice(0, -1));
  });
});

test("B11: taps open the menu and run an action on the cell, restoring editor focus", async () => {
  await inBodyCell(({ view }) => {
    const tap = (button: HTMLButtonElement | null | undefined) => {
      if (!button) throw new Error("missing table control to tap");
      const down = new window.PointerEvent("pointerdown", {
        pointerType: "touch",
        bubbles: true,
        cancelable: true,
      });
      button?.dispatchEvent(down);
      expect(down.defaultPrevented).toBe(true);
      button?.dispatchEvent(
        new window.PointerEvent("pointerup", { pointerType: "touch", bubbles: true })
      );
      button?.click();
    };
    tap(tableButton(view));
    const action = items(view).find((item) => item.textContent === "Add column right");
    view.dom.blur();
    expect(view.hasFocus()).toBe(false);
    tap(action);
    expect(view.hasFocus()).toBe(true);
    expect(selectedRect(view.state)).toMatchObject({ top: 2, left: 2 });
    const row = documentTable(view.state.doc).child(2);
    expect(row.children.map((cell) => cell.textContent)).toEqual(["B1", "B2", "", "B3"]);
  });
});
