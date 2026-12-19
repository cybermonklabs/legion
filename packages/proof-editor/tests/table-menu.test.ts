import { expect, test } from "bun:test";
import { TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { selectedRect } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yDocToProsemirrorJSON } from "y-prosemirror";
import type { EditorTableFrame } from "../src/lib";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { control, HOST, items, key, labels, menu } from "./menu-dom";
import { documentTable, placeInCell, TABLE_ACTIONS, TABLE_DOCUMENT } from "./table-actions";
import { withTwoEditors } from "./two-editors";

const BODY_ACTIONS = [
  "Add row above",
  "Add row below",
  "Add column left",
  "Add column right",
  "Delete row",
  "Delete column",
];

/** What each item says while its table is sorted or filtered, and so takes no edit. */
const FROZEN_REASON = "This table is sorted or filtered. Clear gives the edits back.";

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
    view.dispatch(view.state.tr);
    const buttonLeft = 50 + Number.parseFloat(button.style.left);
    const buttonRight = buttonLeft + width;
    const textLeft = 51 + 1 + 12;
    expect(buttonRight).toBe(textLeft);
    const pressX = textLeft + 5;
    expect(pressX >= buttonLeft && pressX < buttonRight).toBe(false);
  });
});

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
    const pick = () => menu(view)?.querySelector('[role="menuitem"][data-active]')?.textContent;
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
    // A touch browser may move focus even though the editor's selection survives the tap.
    view.dom.blur();
    expect(view.hasFocus()).toBe(false);
    tap(action);
    expect(view.hasFocus()).toBe(true);
    expect(selectedRect(view.state)).toMatchObject({ top: 2, left: 2 });
    const row = documentTable(view.state.doc).child(2);
    expect(row.children.map((cell) => cell.textContent)).toEqual(["B1", "B2", "", "B3"]);
  });
});

test("B12: the menu anchors to a framed table and its commands cannot edit it while frozen", async () => {
  let frames: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    TABLE_DOCUMENT,
    ({ handle, view, ydoc }) => {
      expect(frames).toHaveLength(1);
      const frame = frames[0];
      placeInCell(view, 2, 1);
      handle.setInsertHost(HOST);
      const box = view.dom.parentElement;
      const row = frame.table.rows[2];
      const button = tableButton(view);
      if (!box || !row || !button) throw new Error("missing the framed table menu");
      box.getBoundingClientRect = () => new window.DOMRect(50, 20, 200, 150);
      frame.frame.getBoundingClientRect = () => new window.DOMRect(25, 10, 225, 170);
      frame.table.getBoundingClientRect = () => new window.DOMRect(50, 35, 200, 120);
      row.getBoundingClientRect = () => new window.DOMRect(50, 87, 200, 30);
      Object.defineProperty(button, "offsetWidth", { value: 28 });
      view.dispatch(view.state.tr);
      expect(button.style.left).toBe("-32px");
      expect(button.style.top).toBe("82px");
      expect(button.closest("[data-markdown-table-frame], .ProseMirror")).toBeNull();

      const before = view.state.doc;
      frame.setActive(true);
      button.click();
      expect(labels(view)).toEqual(BODY_ACTIONS);
      items(view)
        .find((item) => item.textContent === "Add row below")
        ?.click();
      expect(view.state.doc.eq(before)).toBe(true);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(before)).toBe(true);

      frame.setActive(false);
      button.click();
      items(view)
        .find((item) => item.textContent === "Add row below")
        ?.click();
      expect(documentTable(view.state.doc).childCount).toBe(documentTable(before).childCount + 1);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(view.state.doc)).toBe(
        true
      );
    },
    {
      tableFrame: { onTablesChange: (tables) => (frames = tables) },
      undo: "shared",
    }
  );
});

test("B13: while frozen every item is disabled with its reason, and a thaw enables the open menu", async () => {
  let frames: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    TABLE_DOCUMENT,
    ({ handle, view, ydoc }) => {
      expect(frames).toHaveLength(1);
      const frame = frames[0];
      placeInCell(view, 2, 1);
      handle.setInsertHost(HOST);
      const before = view.state.doc;
      /** The text of the note in the menu that `item`'s `aria-describedby` names. */
      const description = (item: HTMLButtonElement) => {
        const id = item.getAttribute("aria-describedby");
        return id === null
          ? null
          : (menu(view)?.querySelector(`[id="${id}"]`)?.textContent ?? null);
      };
      const press = (label: string) => {
        const item = items(view).find((item) => item.textContent === label);
        if (!item) throw new Error(`the menu offers no ${label}`);
        item.click();
      };

      frame.setActive(true);
      expect(key(view, "/", true)).toBe(true);
      expect(labels(view)).toEqual(BODY_ACTIONS);
      for (const item of items(view)) {
        expect(item.getAttribute("aria-disabled"), `${item.textContent}`).toBe("true");
        expect(description(item), `${item.textContent}`).toBe(FROZEN_REASON);
        expect(item.getAttribute("title"), `${item.textContent}`).toBe(FROZEN_REASON);
      }
      press("Add row below");
      expect(labels(view), "a click on a disabled item leaves the menu open").toEqual(BODY_ACTIONS);
      expect(view.state.doc.eq(before)).toBe(true);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(before)).toBe(true);
      expect(key(view, "ArrowDown")).toBe(true);
      expect(items(view).find((item) => item.hasAttribute("data-active"))?.textContent).toBe(
        "Add row below"
      );
      expect(key(view, "Enter")).toBe(true);
      expect(labels(view), "Enter on a disabled item leaves the menu open").toEqual(BODY_ACTIONS);
      expect(view.state.doc.eq(before)).toBe(true);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(before)).toBe(true);

      frame.setActive(false);
      expect(labels(view), "the thaw keeps the menu open").toEqual(BODY_ACTIONS);
      for (const item of items(view)) {
        expect(item.hasAttribute("aria-disabled"), `${item.textContent}`).toBe(false);
        expect(item.hasAttribute("aria-describedby"), `${item.textContent}`).toBe(false);
        expect(item.hasAttribute("title"), `${item.textContent}`).toBe(false);
      }
      // Re-freezing without a transaction also refreshes these same choices and buttons.
      frame.setActive(true);
      for (const item of items(view)) {
        expect(item.getAttribute("aria-disabled"), `${item.textContent}`).toBe("true");
        expect(description(item), `${item.textContent}`).toBe(FROZEN_REASON);
        expect(item.getAttribute("title"), `${item.textContent}`).toBe(FROZEN_REASON);
      }
      frame.setActive(false);
      press("Add row below");
      expect(menu(view)).toBeNull();
      expect(documentTable(view.state.doc).childCount).toBe(documentTable(before).childCount + 1);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(view.state.doc)).toBe(
        true
      );
    },
    {
      tableFrame: { onTablesChange: (tables) => (frames = tables) },
      undo: "shared",
    }
  );
});

test("B14: the closed control and open menu follow freeze and thaw, and sideways scrolling keeps the control visible", async () => {
  let frames: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    TABLE_DOCUMENT,
    ({ handle, view }) => {
      expect(frames).toHaveLength(1);
      const frame = frames[0];
      placeInCell(view, 2, 1);
      handle.setInsertHost(HOST);
      const box = view.dom.parentElement;
      const row = frame.table.rows[2];
      const header = frame.table.rows[0];
      const firstCell = row.cells[0];
      const button = tableButton(view);
      if (!box || !button) throw new Error("missing the framed table menu");
      let frozen = false;
      let tableLeft = 50;
      let visibleLeft = 50;
      const headerRect = new window.DOMRect(50, 35, 200, 40);
      const rowRect = () => new window.DOMRect(tableLeft, 87, 200, 30);
      box.getBoundingClientRect = () => new window.DOMRect(visibleLeft, 20, 200, 150);
      frame.scrollBox.getBoundingClientRect = () => new window.DOMRect(visibleLeft, 35, 200, 120);
      frame.table.getBoundingClientRect = () => new window.DOMRect(tableLeft, 35, 700, 120);
      header.getBoundingClientRect = () => headerRect;
      header.getClientRects = () => [headerRect] as unknown as DOMRectList;
      row.getBoundingClientRect = () => (frozen ? new window.DOMRect() : rowRect());
      row.getClientRects = () => (frozen ? [] : [rowRect()]) as unknown as DOMRectList;
      firstCell.getBoundingClientRect = () => new window.DOMRect(tableLeft + 0.5, 87, 100, 30);
      firstCell.style.paddingLeft = "12px";
      Object.defineProperty(firstCell, "clientLeft", { value: 1 });
      Object.defineProperty(button, "offsetWidth", { configurable: true, value: 28 });
      view.dispatch(view.state.tr);
      const closedState = view.state;
      expect(button.style.top, "the closed control starts beside the caret's body row").toBe(
        "82px"
      );
      frozen = true;
      frame.setActive(true);
      expect(view.state, "freezing dispatches no selection or document transaction").toBe(
        closedState
      );
      expect(button.style.top, "the closed control moves to the shown header").toBe("35px");
      frozen = false;
      frame.setActive(false);
      expect(view.state, "thawing dispatches no selection or document transaction").toBe(
        closedState
      );
      expect(button.style.top, "the closed control returns to the caret's row").toBe("82px");
      expect(key(view, "/", true)).toBe(true);
      expect(button.style.top).toBe("82px");
      expect(menu(view)?.style.top).toBe("101px");

      frozen = true;
      frame.setActive(true);
      expect(row.getClientRects()).toHaveLength(0);
      expect(header.getClientRects()).toHaveLength(1);
      expect(button.style.top, "the frozen control uses the header's middle").toBe("35px");
      expect(menu(view)?.style.top, "the frozen menu uses the header's bottom").toBe("59px");

      frozen = false;
      frame.setActive(false);
      expect(button.style.top).toBe("82px");
      expect(menu(view)?.style.top).toBe("101px");
      tableLeft = -450;
      view.dispatch(view.state.tr);
      expect(button.style.left, "sideways: the control uses the scroll box's visible left").toBe(
        "-32px"
      );

      visibleLeft = 24;
      Object.defineProperty(button, "offsetWidth", { configurable: true, value: 44 });
      view.dispatch(view.state.tr);
      expect(button.style.left, "without room on the left, the whole control stays on screen").toBe(
        "-24px"
      );
    },
    {
      tableFrame: { onTablesChange: (tables) => (frames = tables) },
      undo: "shared",
    }
  );
});

test("B15: a framed table keeps the control's room where the page's gutter is too narrow, and its box's width where the page leaves room at its right, wherever the caret is and while frozen, and writes no text", async () => {
  let frames: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    TABLE_DOCUMENT,
    async ({ handle, view, ydoc }) => {
      expect(frames).toHaveLength(1);
      const frame = frames[0];
      const control = view.dom.parentElement?.querySelector<HTMLButtonElement>(
        'button[aria-label="Edit table"]'
      );
      if (!control) throw new Error("missing the Edit table control");
      // A phone's sheet: the 28 px control held to the 44 px floor, its border inside its width.
      control.style.boxSizing = "border-box";
      control.style.width = "28px";
      control.style.minWidth = "44px";
      // The page lays the frame's box out from `pageLeft` to `pageRight` in a 390 px window, and
      // the frame's own margins move its edges on.
      let pageLeft = 24;
      let pageRight = 366;
      Object.defineProperty(view.dom.ownerDocument.documentElement, "clientWidth", {
        configurable: true,
        value: 390,
      });
      frame.scrollBox.getBoundingClientRect = () => {
        const left = pageLeft + (Number.parseFloat(frame.frame.style.marginLeft) || 0);
        const right = pageRight - (Number.parseFloat(frame.frame.style.marginRight) || 0);
        return new window.DOMRect(left, 35, right - left, 120);
      };
      const margins = () => [frame.frame.style.marginLeft, frame.frame.style.marginRight];
      let writes = 0;
      const writer = new window.MutationObserver((records) => {
        writes += records.length;
      });
      writer.observe(frame.frame, { attributeFilter: ["style"] });
      const nextFrame = async () => {
        const { promise, resolve } = Promise.withResolvers<void>();
        window.requestAnimationFrame(() => resolve());
        await promise;
      };
      const resize = async () => {
        // Records of earlier writes reach the observer first.
        await nextFrame();
        writes = 0;
        window.dispatchEvent(new window.Event("resize"));
        await nextFrame();
      };
      const before = view.state.doc;

      expect(margins(), "with no host the editor draws no control, and keeps no room").toEqual([
        "",
        "",
      ]);
      handle.setInsertHost(HOST);
      expect(
        margins(),
        "the 44 px control and its 4 px gap need 24 px past the page's 24, and the box takes 24 px of the window's right"
      ).toEqual(["24px", "-24px"]);
      placeInCell(view, 2, 1);
      expect(tableButton(view)).not.toBeNull();
      expect(margins(), "the caret in the table").toEqual(["24px", "-24px"]);
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      expect(tableButton(view)).toBeNull();
      expect(margins(), "the caret out of the table").toEqual(["24px", "-24px"]);
      frame.setActive(true);
      placeInCell(view, 2, 1);
      expect(margins(), "frozen, the caret in the table").toEqual(["24px", "-24px"]);
      frame.setActive(false);
      expect(margins(), "thawed").toEqual(["24px", "-24px"]);

      pageLeft = 30;
      await resize();
      expect(margins(), "a resize reads the room again").toEqual(["18px", "-18px"]);
      await resize();
      expect(margins()).toEqual(["18px", "-18px"]);
      expect(writes, "a resize that changes nothing writes nothing").toBe(0);
      const row = frame.table.rows[2];
      let rowTop = 100;
      row.getBoundingClientRect = () => new window.DOMRect(0, rowTop, 200, 30);
      view.dispatch(view.state.tr);
      const beforeReflow = view.state;
      const controlTop = Number.parseFloat(control.style.top);
      rowTop += 52;
      await resize();
      expect(margins(), "vertical reflow changes no gutter").toEqual(["18px", "-18px"]);
      expect(
        Number.parseFloat(control.style.top),
        "a resize follows the row even when the gutter stays the same"
      ).toBe(controlTop + 52);
      expect(view.state, "repositioning dispatches no transaction").toBe(beforeReflow);
      expect(writes, "repositioning writes no frame margin").toBe(0);
      pageRight = 380;
      // A clipping ancestor can extend past the viewport; the viewport still limits the room.
      const box = control.parentElement;
      if (!box) throw new Error("missing the editor box");
      const clip = view.dom.ownerDocument.createElement("div");
      clip.style.overflowX = "hidden";
      clip.getBoundingClientRect = () => new window.DOMRect(0, 0, 500, 800);
      Object.defineProperty(clip, "clientWidth", { value: 500 });
      box.parentNode?.insertBefore(clip, box);
      clip.append(box);
      await resize();
      expect(margins(), "the box takes no more than the window leaves at its right").toEqual([
        "18px",
        "-10px",
      ]);

      control.style.minWidth = "0px";
      pageLeft = 344;
      await resize();
      expect(margins(), "a 28 px control beside a 344 px gutter needs no room").toEqual(["", ""]);

      control.style.minWidth = "44px";
      pageLeft = 24;
      pageRight = 366;
      await resize();
      expect(margins()).toEqual(["24px", "-24px"]);
      handle.setInsertHost(null);
      expect(margins(), "the room goes with the control").toEqual(["", ""]);

      writer.disconnect();
      expect(view.state.doc.eq(before)).toBe(true);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(before)).toBe(true);
    },
    {
      tableFrame: { onTablesChange: (tables) => (frames = tables) },
      undo: "shared",
    }
  );
});
