import { expect, test } from "bun:test";
import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import type { EditorView, NodeView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { yDocToProsemirrorJSON, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { commentOnSelection } from "../src/dispatch-action-bar";
import type { DocumentJSON } from "../src/document-json";
import { type EditorTableFrame, type MarkAction, tableFrameNodeViews } from "../src/lib";
import { findRecordMark, removeRecordMark, retypeMark } from "../src/record-mark-retype";
import { asHostLoad } from "../src/table-frame-view";
import { withMarksEditor } from "./marks-editor";
import {
  cellPositions,
  pastePlainText,
  placeCaret,
  selectCells,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

const TWO_ROW_TABLE = "| Name | Count |\n| :--- | ---: |\n| b | 2 |\n| a | 1 |\n";

const SURROUNDED_TABLE =
  "Before\n\n| Name | Count |\n| :--- | ---: |\n| alpha | 1 |\n| beta | 2 |\n\nAfter\n";

interface ViewObserver {
  flush(): void;
  registerMutation(mutation: MutationRecord, added: Node[]): { from: number; to: number } | null;
}

interface CustomNodeViewDesc {
  spec: NodeView;
}

/** ProseMirror's internal DOMObserver on the view, typed for the boundary assertions. */
function domObserverOf(view: EditorView): ViewObserver {
  const observed = view as unknown as { domObserver: ViewObserver };
  return observed.domObserver;
}

/** ProseMirror's internal `pmViewDesc` on a node view's outer DOM element. */
function viewDescOf(element: Element): CustomNodeViewDesc {
  const described = element as unknown as { pmViewDesc?: CustomNodeViewDesc };
  if (described.pmViewDesc === undefined) {
    throw new Error("Expected a ProseMirror ViewDesc on the element");
  }
  return described.pmViewDesc;
}

type TestWindow = Window & {
  ClipboardEvent: typeof ClipboardEvent;
  DataTransfer: typeof DataTransfer;
  DragEvent: typeof DragEvent;
  Event: typeof Event;
  InputEvent: typeof InputEvent;
  KeyboardEvent: typeof KeyboardEvent;
  MouseEvent: typeof MouseEvent;
};

/** The happy-dom window installed by `withDomWindow` / `withMarksEditor`. */
function testWindow(): TestWindow {
  const scope = globalThis as unknown as { window: TestWindow };
  return scope.window;
}

/** Collects any uncaught error happy-dom reports from a DOM event listener. */
function captureWindowErrors(): () => unknown[] {
  const errors: unknown[] = [];
  const win = testWindow();
  const onError = (event: Event) => {
    const errEvent = event as ErrorEvent;
    errors.push(errEvent.error ?? errEvent.message);
  };
  win.addEventListener("error", onError);
  return () => {
    win.removeEventListener("error", onError);
    return errors;
  };
}

/** Sends a real keydown from `target` through ProseMirror's own DOM listener on `view.dom`,
 *  including `eventBelongsToView` (`stopEvent`), `handleDOMEvents` and `handleKeyDown`. */
function dispatchKeydown(
  target: EventTarget,
  init: { key: string; keyCode: number; ctrlKey?: boolean; shiftKey?: boolean }
): KeyboardEvent {
  const win = testWindow();
  const event = new win.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ...init,
  });
  withDomGlobals(["KeyboardEvent", "MouseEvent"], () => {
    target.dispatchEvent(event);
  });
  return event;
}

/** Sends a real pointer/mouse click sequence to a button in a host control slot. */
function pressControlButton(button: HTMLButtonElement): void {
  const win = testWindow();
  withDomGlobals(["KeyboardEvent", "MouseEvent"], () => {
    button.dispatchEvent(new win.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    button.dispatchEvent(new win.MouseEvent("mouseup", { bubbles: true, cancelable: true }));
    button.click();
  });
}

/** Counts body rows (`table_row`) of the first table in the document. */
function bodyRowCount(doc: ProseMirrorNode): number {
  let count = 0;
  doc.descendants((node) => {
    if (node.type.name === "table_row") {
      count += 1;
      return false;
    }
    return true;
  });
  return count;
}

/** Finds the document range `[from, to]` of the first occurrence of `needle`. */
function findText(doc: ProseMirrorNode, needle: string): { from: number; to: number } {
  let found: { from: number; to: number } | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined || !node.isText || node.text === undefined) return found === undefined;
    const at = node.text.indexOf(needle);
    if (at >= 0) found = { from: pos + at, to: pos + at + needle.length };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`Text ${JSON.stringify(needle)} not found in document`);
  return found;
}

/** Builds a projected `<tr>` element holding `cells` for the stand-in host. */
function projectedRow(doc: Document, cells: readonly string[]): HTMLTableRowElement {
  const tr = doc.createElement("tr");
  for (const text of cells) {
    const td = doc.createElement("td");
    const p = doc.createElement("p");
    p.textContent = text;
    td.append(p);
    tr.append(td);
  }
  return tr;
}

test("the table frame DOM matches the shared contract", async () => {
  const markdown = "| Left | Center | Right |\n| :--- | :---: | ---: |\n| a | b | c |\n";
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    markdown,
    ({ view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      expect(table.frame.classList.contains("dispatch-table-frame")).toBe(true);
      expect(table.frame.hasAttribute("data-markdown-table-frame")).toBe(true);
      expect(table.frame.getAttribute("data-markdown-table-active")).toBe("false");

      expect(table.bar.classList.contains("dispatch-table-bar")).toBe(true);
      expect(table.bar.classList.contains("not-prose")).toBe(true);
      expect(table.bar.hasAttribute("data-markdown-table-bar")).toBe(true);
      expect(table.bar.getAttribute("contenteditable")).toBe("false");

      expect(table.scrollBox.classList.contains("dispatch-table-scroll")).toBe(true);
      expect(table.scrollBox.hasAttribute("data-markdown-table-scroll")).toBe(true);
      expect(table.scrollBox.firstElementChild).toBe(table.table);

      expect(table.table.localName).toBe("table");
      const blockId = table.table.getAttribute("data-block-id");
      expect(blockId).toBeTruthy();
      expect(table.blockId).toBe(blockId);

      expect(table.colgroup.localName).toBe("colgroup");
      expect(table.colgroup.hasAttribute("data-markdown-table-colgroup")).toBe(true);
      expect(table.colgroup.children).toHaveLength(0);

      const content = table.table.querySelector("tbody[data-markdown-table-content]");
      expect(content).not.toBeNull();
      expect(content?.children).toHaveLength(2);

      expect(table.projected.localName).toBe("tbody");
      expect(table.projected.hasAttribute("data-markdown-table-projected")).toBe(true);
      expect(table.projected.getAttribute("contenteditable")).toBe("false");
      expect(table.projected.hidden).toBe(true);
      expect(table.projected.children).toHaveLength(0);

      expect(table.headers).toHaveLength(3);
      expect(
        table.headers.map((header) => header.cell.getAttribute("data-proof-text-align"))
      ).toEqual(["left", "center", "right"]);
      for (const header of table.headers) {
        expect(header.cell.localName).toBe("th");
        expect(header.cell.hasAttribute("data-markdown-table-header")).toBe(true);
        const inner = header.cell.querySelector<HTMLElement>(".dispatch-table-header-inner");
        const text = inner?.querySelector("[data-markdown-table-header-text]");
        expect(text?.classList.contains("dispatch-table-header-text")).toBe(true);
        expect(text?.querySelector("p")).not.toBeNull();
        expect(header.controls.parentElement).toBe(inner);
        expect(header.controls.getAttribute("contenteditable")).toBe("false");
        expect(header.controls.hasAttribute("data-markdown-table-header-controls")).toBe(true);
        expect(header.resize.parentElement).toBe(header.cell);
        expect(header.resize.getAttribute("contenteditable")).toBe("false");
        expect(header.resize.hasAttribute("data-markdown-table-header-resize")).toBe(true);
      }

      // Body cells keep ProseMirror's default view (direct `<p>`, no frame header slots).
      const bodyCells = content?.querySelectorAll("td") ?? [];
      expect(bodyCells).toHaveLength(3);
      for (const cell of bodyCells) {
        expect(cell.firstElementChild?.localName).toBe("p");
        expect(cell.querySelector("[data-markdown-table-header-controls]")).toBeNull();
      }
      expect(view.dom.contains(table.frame)).toBe(true);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );

  // Without `tableFrame`, tables keep ProseMirror's default view and draw no frame.
  await withMarksEditor(markdown, ({ view }) => {
    expect(view.dom.querySelector("[data-markdown-table-frame]")).toBeNull();
    expect(view.dom.querySelector("table")).not.toBeNull();
  });
});

test("a host draws into each table's bar as its view is built and at each change of its node, and the editor reads none of it", async () => {
  let reported: readonly EditorTableFrame[] = [];
  const drawn: { readonly bar: HTMLElement; readonly rows: number }[] = [];
  /** Writes the table's row count into its bar, as a host's line at rest does. */
  const drawBar = (bar: HTMLElement, node: ProseMirrorNode) => {
    drawn.push({ bar, rows: node.childCount });
    const words = bar.ownerDocument.createElement("span");
    words.textContent = `${node.childCount} rows`;
    bar.replaceChildren(words);
  };

  await withMarksEditor(
    TWO_ROW_TABLE,
    ({ view }) => {
      const table = reported[0];
      if (table === undefined) throw new Error("no table reported");
      expect(drawn).toEqual([{ bar: table.bar, rows: 3 }]);
      expect(table.bar.textContent).toBe("3 rows");

      const { to } = findText(view.state.doc, "b");
      view.dispatch(view.state.tr.insertText("c", to));
      expect(drawn.map(({ bar, rows }) => ({ rows, same: bar === table.bar }))).toEqual([
        { rows: 3, same: true },
        { rows: 3, same: true },
      ]);
      domObserverOf(view).flush();
      expect(view.state.doc.textContent).not.toContain("rows");
      expect(findText(view.state.doc, "bc").from).toBeGreaterThan(0);
    },
    { tableFrame: { drawBar, onTablesChange: (tables) => (reported = tables) } }
  );
});

test("controls never write to the editor or shared document", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    TWO_ROW_TABLE,
    ({ handle, view, ydoc }) => {
      const stopErrors = captureWindowErrors();
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const initialDoc = view.state.doc;
      const initialMarkdown = handle.getMarkdown();

      let yUpdates = 0;
      ydoc.on("update", () => {
        yUpdates += 1;
      });

      const makeButton = (label: string, host: HTMLElement, onClick: () => void) => {
        const button = doc.createElement("button");
        button.type = "button";
        button.textContent = label;
        button.addEventListener("click", onClick);
        host.append(button);
        return button;
      };

      const sortButton = makeButton("Sort", table.headers[0].controls, () => {
        table.projected.replaceChildren(
          projectedRow(doc, ["a", "1"]),
          projectedRow(doc, ["b", "2"])
        );
        table.setActive(true);
      });
      const filterButton = makeButton("Filter", table.headers[0].controls, () => {
        table.projected.replaceChildren(projectedRow(doc, ["a", "1"]));
        table.setActive(true);
      });
      const resizeButton = makeButton("Resize", table.headers[0].resize, () => {
        const first = doc.createElement("col");
        first.style.width = "140px";
        const second = doc.createElement("col");
        second.style.width = "100px";
        table.colgroup.replaceChildren(first, second);
        table.table.setAttribute("data-markdown-table-resized", "true");
        table.table.style.width = "240px";
      });
      const columnsButton = makeButton("Columns", table.bar, () => {
        const menu = doc.createElement("div");
        menu.textContent = "Narrower / Wider / Default";
        table.bar.append(menu);
      });
      const clearButton = makeButton("Clear", table.bar, () => {
        table.projected.replaceChildren();
        table.setActive(false);
      });
      const closeButton = makeButton("Close", table.bar, () => {
        table.projected.replaceChildren();
        table.setActive(false);
        table.bar.replaceChildren();
      });

      const steps: readonly {
        name: string;
        button: HTMLButtonElement;
        active: boolean;
        projectedText: string;
      }[] = [
        { active: true, button: sortButton, name: "Sort", projectedText: "a1b2" },
        { active: true, button: filterButton, name: "Filter", projectedText: "a1" },
        { active: true, button: resizeButton, name: "Resize", projectedText: "a1" },
        { active: true, button: columnsButton, name: "Columns", projectedText: "a1" },
        { active: false, button: clearButton, name: "Clear", projectedText: "" },
        { active: false, button: closeButton, name: "Close", projectedText: "" },
      ];

      for (const step of steps) {
        pressControlButton(step.button);
        domObserverOf(view).flush();
        expect(table.projected.textContent, step.name).toBe(step.projectedText);
        expect(table.projected.hidden, step.name).toBe(!step.active);
        expect(table.frame.getAttribute("data-markdown-table-active"), step.name).toBe(
          String(step.active)
        );
        expect(view.state.doc.eq(initialDoc), step.name).toBe(true);
        expect(handle.getMarkdown(), step.name).toBe(initialMarkdown);
        expect(yUpdates, step.name).toBe(0);
      }

      expect(stopErrors()).toEqual([]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("search input keys do not delete the row", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view }) => {
      const stopErrors = captureWindowErrors();
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const input = view.dom.ownerDocument.createElement("input");
      input.type = "search";
      table.bar.append(input);

      const firstBodyCell = cellPositions(view).find((cell) => cell.text === "alpha");
      if (firstBodyCell === undefined) throw new Error("Missing first body cell");
      // Caret at the start of the first body cell's text: tableKeyboardPlugin selects the row on
      // the first Backspace and deletes it on the second.
      const caretPos = firstBodyCell.pos + 2;
      placeCaret(view, caretPos);
      table.setActive(true);
      const initialDoc = view.state.doc;

      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      expect(bodyRowCount(view.state.doc)).toBe(2);
      expect(view.state.doc.eq(initialDoc)).toBe(true);
      expect(view.state.selection.from).toBe(caretPos);
      expect(view.state.selection.to).toBe(caretPos);

      // Even after unfreezing, stopEvent still keeps the search input's Backspaces from reaching
      // tableKeyboardPlugin.
      table.setActive(false);
      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      expect(bodyRowCount(view.state.doc)).toBe(2);
      expect(view.state.doc.eq(initialDoc)).toBe(true);
      expect(view.state.selection.from).toBe(caretPos);
      expect(view.state.selection.to).toBe(caretPos);

      // Negative control: with stopEvent answering false, the same two Backspaces from the search
      // input enter tableKeyboardPlugin and delete the row.
      const desc = viewDescOf(table.frame);
      desc.spec.stopEvent = () => false;
      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      dispatchKeydown(input, { key: "Backspace", keyCode: 8 });
      expect(bodyRowCount(view.state.doc)).toBe(1);
      expect(view.state.doc.textContent).not.toContain("alpha");
      expect(stopErrors()).toEqual([]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("Enter in a body cell of a frozen table changes nothing, and exits the table once unfrozen", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view, ydoc }) => {
      const stopErrors = captureWindowErrors();
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const cell = findText(view.state.doc, "alpha");
      placeCaret(view, cell.to);
      // The keydown starts in the cell's words, inside the table's content, as a reader's does.
      const target = view.domAtPos(cell.to).node.parentElement ?? view.dom;
      table.setActive(true);
      const frozenDoc = view.state.doc;
      const frozenMarkdown = handle.getMarkdown();
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      // Milkdown's exit-table command, which Enter in a cell runs, puts an empty paragraph right
      // after the table: an insert at the frozen table's edge, which the filter refuses.
      dispatchKeydown(target, { key: "Enter", keyCode: 13 });
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(handle.getMarkdown()).toBe(frozenMarkdown);
      expect(updates).toBe(0);

      // Unfrozen, the same key exits the table: the empty paragraph after it.
      table.setActive(false);
      placeCaret(view, cell.to);
      dispatchKeydown(target, { key: "Enter", keyCode: 13 });
      expect(view.state.doc.childCount).toBe(frozenDoc.childCount + 1);
      const after = view.state.doc.child(2);
      expect(after.type.name).toBe("paragraph");
      expect(after.content.size).toBe(0);
      expect(updates).toBeGreaterThan(0);
      expect(stopErrors()).toEqual([]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("frame and cell mutations enter different observer paths", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    TWO_ROW_TABLE,
    ({ view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const observer = domObserverOf(view);

      const childListRecord = (target: Node, added: Node): MutationRecord =>
        ({
          addedNodes: [added],
          attributeName: null,
          attributeNamespace: null,
          nextSibling: null,
          oldValue: null,
          previousSibling: null,
          removedNodes: [],
          target,
          type: "childList",
        }) as unknown as MutationRecord;

      const attrRecord = (target: Node, attributeName: string): MutationRecord =>
        ({
          addedNodes: [],
          attributeName,
          attributeNamespace: null,
          nextSibling: null,
          oldValue: null,
          previousSibling: null,
          removedNodes: [],
          target,
          type: "attributes",
        }) as unknown as MutationRecord;

      const charRecord = (target: Text, oldValue: string): MutationRecord =>
        ({
          addedNodes: [],
          attributeName: null,
          attributeNamespace: null,
          nextSibling: null,
          oldValue,
          previousSibling: null,
          removedNodes: [],
          target,
          type: "characterData",
        }) as unknown as MutationRecord;

      // Host mutations in the bar, projected tbody, frame/table attributes and header slots are
      // all ignored by the DOM observer.
      const barChip = doc.createElement("span");
      table.bar.append(barChip);
      expect(observer.registerMutation(childListRecord(table.bar, barChip), [])).toBeNull();

      const row = projectedRow(doc, ["a", "1"]);
      table.projected.append(row);
      expect(observer.registerMutation(childListRecord(table.projected, row), [])).toBeNull();

      expect(
        observer.registerMutation(attrRecord(table.frame, "data-markdown-table-active"), [])
      ).toBeNull();
      expect(
        observer.registerMutation(attrRecord(table.table, "data-markdown-table-resized"), [])
      ).toBeNull();

      const sortIcon = doc.createElement("button");
      table.headers[0].controls.append(sortIcon);
      expect(
        observer.registerMutation(childListRecord(table.headers[0].controls, sortIcon), [])
      ).toBeNull();

      const grip = doc.createElement("span");
      table.headers[0].resize.append(grip);
      expect(
        observer.registerMutation(childListRecord(table.headers[0].resize, grip), [])
      ).toBeNull();

      // Text mutations inside a body cell and inside a header cell's text slot ARE read.
      const bodyText = table.table.querySelector("tbody[data-markdown-table-content] td p")
        ?.firstChild as Text | null;
      if (bodyText === null) throw new Error("Expected a text node in the first body cell");
      const bodyChange = observer.registerMutation(charRecord(bodyText, "old"), []);
      expect(bodyChange).not.toBeNull();

      const headerText = table.headers[0].cell.querySelector("[data-markdown-table-header-text] p")
        ?.firstChild as Text | null;
      if (headerText === null) throw new Error("Expected a text node in the first header cell");
      const headerChange = observer.registerMutation(charRecord(headerText, "old"), []);
      expect(headerChange).not.toBeNull();

      // Negative control: without ignoreMutation on the table view, the bar mutation enters
      // ProseMirror's DOM-change read path instead of returning null.
      const desc = viewDescOf(table.frame);
      desc.spec.ignoreMutation = () => false;
      const unguarded = doc.createElement("span");
      table.bar.append(unguarded);
      expect(observer.registerMutation(childListRecord(table.bar, unguarded), [])).not.toBeNull();
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("frozen table refuses local undo but accepts sync", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ depths, handle, press, view, ydoc }) => {
      const stopErrors = captureWindowErrors();
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const initialKey = table.key;

      // Make a real edit in a body cell while unfrozen so both prosemirror-history and Yjs
      // UndoManager record it, then undo the prosemirror-history entry after sealing Yjs's capture
      // window: prosemirror-history is now empty while Yjs holds a real undo item (the fallback
      // path).
      const alphaRange = findText(view.state.doc, "alpha");
      view.dispatch(view.state.tr.insertText("!", alphaRange.to, alphaRange.to));
      expect(view.state.doc.textContent).toContain("alpha!");
      expect(depths().history).toBe(1);
      expect(depths().yjs).toBe(1);

      const undoManager = yUndoPluginKey.getState(view.state)?.undoManager;
      if (undoManager === undefined) throw new Error("Expected yUndoPlugin's UndoManager");
      undoManager.stopCapturing();
      press("Mod-z");
      expect(view.state.doc.textContent).not.toContain("alpha!");
      expect(depths().history).toBe(0);
      expect(depths().yjs).toBeGreaterThanOrEqual(1);

      // Freeze the table and count every local Yjs update (ignoring our remote peer below).
      table.setActive(true);
      const frozenDoc = view.state.doc;
      const frozenMarkdown = handle.getMarkdown();
      const revisionBeforePeer = table.revision;

      let localYUpdates = 0;
      ydoc.on("update", (_update: Uint8Array, origin: unknown) => {
        if (origin !== "remote-peer") localYUpdates += 1;
      });

      // 1. Local insert inside a cell is refused.
      const cellRange = findText(view.state.doc, "alpha");
      view.dispatch(view.state.tr.insertText("X", cellRange.to, cellRange.to));
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // 2. Local attribute change on a header cell is refused.
      let headerPos: number | undefined;
      view.state.doc.descendants((node, pos) => {
        if (headerPos === undefined && node.type.name === "table_header") headerPos = pos;
        return headerPos === undefined;
      });
      if (headerPos === undefined) throw new Error("Expected a table_header node");
      const headerNode = view.state.doc.nodeAt(headerPos);
      view.dispatch(
        view.state.tr.setNodeMarkup(headerPos, undefined, {
          ...headerNode?.attrs,
          alignment: "right",
        })
      );
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // 3. Paste into a body cell is refused.
      placeCaret(view, cellRange.to);
      pastePlainText(view, "pasted");
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // 4. Deletion crossing the table's edges is refused.
      const beforeRange = findText(view.state.doc, "Before");
      const afterRange = findText(view.state.doc, "After");
      view.dispatch(
        view.state.tr
          .setSelection(TextSelection.create(view.state.doc, beforeRange.from, afterRange.to))
          .deleteSelection()
      );
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // 5. Mod-z, Mod-Shift-z, Mod-y with empty prosemirror-history and a real Yjs undo item
      //    must not fall through to y-prosemirror's UndoManager and must send no Yjs update.
      press("Mod-z");
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      press("Mod-Shift-z");
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      dispatchKeydown(view.dom, { ctrlKey: true, key: "y", keyCode: 89 });
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // 6. Native `beforeinput` historyUndo / historyRedo inside the editor are also consumed.
      const win = testWindow();
      const firstCellP = table.table.querySelector("tbody[data-markdown-table-content] td p");
      if (firstCellP === null) throw new Error("Expected first body cell paragraph");
      firstCellP.dispatchEvent(
        new win.InputEvent("beforeinput", {
          bubbles: true,
          cancelable: true,
          inputType: "historyUndo",
        })
      );
      firstCellP.dispatchEvent(
        new win.InputEvent("beforeinput", {
          bubbles: true,
          cancelable: true,
          inputType: "historyRedo",
        })
      );
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(handle.getMarkdown()).toBe(frozenMarkdown);
      expect(localYUpdates).toBe(0);
      // Text the browser would write with the caret in the frozen table is held: the caret stands
      // in a body row the sheet hides, and the browser would write it outside the table. With the
      // caret before the table, the browser writes it.
      const typed = () => {
        const input = new win.InputEvent("beforeinput", {
          bubbles: true,
          cancelable: true,
          data: "x",
          inputType: "insertText",
        });
        view.dom.dispatchEvent(input);
        return input.defaultPrevented;
      };
      placeCaret(view, cellRange.to);
      expect(typed()).toBe(true);
      placeCaret(view, findText(view.state.doc, "Before").to);
      expect(typed()).toBe(false);
      // Undo in a text field outside the editor (and in the bar's search input) is not intercepted.
      const outsideInput = view.dom.ownerDocument.createElement("input");
      view.dom.ownerDocument.body.append(outsideInput);
      const outsideUndoKey = dispatchKeydown(outsideInput, {
        ctrlKey: true,
        key: "z",
        keyCode: 90,
      });
      const outsideUndoInput = new win.InputEvent("beforeinput", {
        bubbles: true,
        cancelable: true,
        inputType: "historyUndo",
      });
      outsideInput.dispatchEvent(outsideUndoInput);
      expect(outsideUndoKey.defaultPrevented).toBe(false);
      expect(outsideUndoInput.defaultPrevented).toBe(false);
      const barInput = view.dom.ownerDocument.createElement("input");
      table.bar.append(barInput);
      const barUndoKey = dispatchKeydown(barInput, { ctrlKey: true, key: "z", keyCode: 90 });
      const barUndoInput = new win.InputEvent("beforeinput", {
        bubbles: true,
        cancelable: true,
        inputType: "historyUndo",
      });
      barInput.dispatchEvent(barUndoInput);
      expect(barUndoKey.defaultPrevented).toBe(false);
      expect(barUndoInput.defaultPrevented).toBe(false);

      // 7. An unrelated edit outside the frozen table still works and is undoable via
      //    prosemirror-history while the table remains frozen.
      const beforeNow = findText(view.state.doc, "Before");
      view.dispatch(view.state.tr.insertText("!", beforeNow.to, beforeNow.to));
      expect(view.state.doc.textContent).toContain("Before!");
      press("Mod-z");
      expect(view.state.doc.textContent).not.toContain("Before!");
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      // Reset counter after the allowed outside-table edit so the peer check below starts at 0.
      localYUpdates = 0;

      // 8. A second Y.Doc peer's edit of a cell in the frozen table arrives through sync, updates
      //    the table node, bumps `revision`, and keeps the same mounted frame key.
      const peer = new Y.Doc();
      Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
      let peerUpdate: Uint8Array | undefined;
      peer.on("update", (update: Uint8Array) => {
        peerUpdate = update;
      });
      const fragment = peer.getXmlFragment("prosemirror");
      const yTable = fragment
        .toArray()
        .find(
          (child): child is Y.XmlElement =>
            child instanceof Y.XmlElement && child.nodeName === "table"
        );
      if (yTable === undefined) throw new Error("Expected a table XmlElement in peer Y.Doc");
      const yBodyRow = yTable.get(1) as Y.XmlElement;
      const yCell = yBodyRow.get(0) as Y.XmlElement;
      const yParagraph = yCell.get(0) as Y.XmlElement;
      const yText = yParagraph.get(0) as Y.XmlText;
      peer.transact(() => {
        yText.insert(yText.length, "-peer");
      });
      if (peerUpdate === undefined) throw new Error("Expected an update from peer Y.Doc");
      Y.applyUpdate(ydoc, peerUpdate, "remote-peer");

      expect(view.state.doc.textContent).toContain("alpha-peer");
      expect(reported).toHaveLength(1);
      expect(reported[0].key).toBe(initialKey);
      expect(reported[0].node.textContent).toContain("alpha-peer");
      expect(reported[0].revision).toBeGreaterThan(revisionBeforePeer);
      expect(localYUpdates).toBe(0);

      // 9. After unfreezing, local edits and undo work again.
      table.setActive(false);
      const peerRange = findText(view.state.doc, "alpha-peer");
      view.dispatch(view.state.tr.insertText("+", peerRange.to, peerRange.to));
      expect(view.state.doc.textContent).toContain("alpha-peer+");
      expect(localYUpdates).toBeGreaterThan(0);

      press("Mod-z");
      expect(view.state.doc.textContent).not.toContain("alpha-peer+");
      expect(view.state.doc.textContent).toContain("alpha-peer");
      // And a prosemirror-history undo step that touches a frozen table is refused by the filter
      // when refrozen with a non-empty history stack.
      view.dispatch(view.state.tr.insertText("?", peerRange.to, peerRange.to));
      expect(view.state.doc.textContent).toContain("alpha-peer?");
      expect(depths().history).toBeGreaterThan(0);
      table.setActive(true);
      const refrozenDoc = view.state.doc;
      localYUpdates = 0;
      press("Mod-z");
      expect(view.state.doc.eq(refrozenDoc)).toBe(true);
      expect(localYUpdates).toBe(0);

      // Positive control for step 5: once unfrozen and prosemirror-history is empty again, Mod-z
      // DOES fall through to y-prosemirror's UndoManager and pops the earlier Yjs item.
      table.setActive(false);
      press("Mod-z");
      expect(depths().history).toBe(0);
      expect(depths().yjs).toBeGreaterThanOrEqual(1);
      const beforeFallback = view.state.doc;
      press("Mod-z");
      expect(view.state.doc.eq(beforeFallback)).toBe(false);
      expect(stopErrors()).toEqual([]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

for (const action of ["Mod-z", "Mod-Shift-z", "Mod-y", "historyUndo", "historyRedo"] as const) {
  test(`a frozen table consumes shared ${action} before it changes the editor or Yjs`, async () => {
    let reported: readonly EditorTableFrame[] = [];
    await withMarksEditor(
      SURROUNDED_TABLE,
      ({ depths, view, ydoc }) => {
        const before = view.state.doc;
        const alpha = findText(before, "alpha");
        view.dispatch(view.state.tr.insertText("!", alpha.to, alpha.to));
        const edited = view.state.doc;
        const redo = action === "Mod-Shift-z" || action === "Mod-y" || action === "historyRedo";
        if (redo) dispatchKeydown(view.dom, { ctrlKey: true, key: "z", keyCode: 90 });
        expect(depths().history).toBeGreaterThan(0);
        expect(reported).toHaveLength(1);
        reported[0].setActive(true);
        const frozen = view.state.doc;
        const shared = Y.encodeStateAsUpdate(ydoc);
        const manager = yUndoPluginKey.getState(view.state)?.undoManager;
        if (manager === undefined) throw new Error("Expected the shared UndoManager");
        const undoStack = [...manager.undoStack];
        const redoStack = [...manager.redoStack];
        const send = (): Event => {
          if (action === "historyUndo" || action === "historyRedo") {
            const event = new (testWindow().InputEvent)("beforeinput", {
              bubbles: true,
              cancelable: true,
              inputType: action,
            });
            view.dom.dispatchEvent(event);
            return event;
          }
          return dispatchKeydown(view.dom, {
            ctrlKey: true,
            key: action === "Mod-y" ? "y" : redo ? "Z" : "z",
            keyCode: action === "Mod-y" ? 89 : 90,
            shiftKey: action === "Mod-Shift-z",
          });
        };
        expect(send().defaultPrevented).toBe(true);
        expect(view.state.doc.eq(frozen)).toBe(true);
        expect(Y.encodeStateAsUpdate(ydoc)).toEqual(shared);
        expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(frozen)).toBe(true);
        expect(manager.undoStack).toEqual(undoStack);
        expect(manager.redoStack).toEqual(redoStack);

        reported[0].setActive(false);
        expect(send().defaultPrevented).toBe(true);
        const expected = redo ? edited : before;
        expect(view.state.doc.eq(expected)).toBe(true);
        expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(expected)).toBe(true);
      },
      {
        tableFrame: { onTablesChange: (tables) => (reported = tables) },
        undo: "shared",
      }
    );
  });
}

test("a frozen frame refuses an appended table repair without looping and repairs after unfreezing", async () => {
  let reported: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    SURROUNDED_TABLE,
    async ({ handle, view, ydoc }) => {
      const stopErrors = captureWindowErrors();
      // A read-only reader keeps an incomplete table, as a concurrent body-row deletion can
      // leave it. The relaxed content check and both frame node views must still draw it.
      handle.setAccess("read");
      const tree = view.state.doc.toJSON();
      tree.content[1].content = [tree.content[1].content[0]];
      handle.setDocumentJSON(tree);
      expect(reported).toHaveLength(1);
      const table = reported[0];
      expect(table.node.childCount).toBe(1);
      expect(table.headers).toHaveLength(2);
      table.setActive(true);
      handle.setAccess("edit");

      // A granular host load passes the freeze but does not replace the table. Both table
      // repair plugins may append, but their local repairs must be refused by the frame.
      const name = findText(view.state.doc, "Name");
      view.dispatch(asHostLoad(view.state.tr.insertText("!", name.to, name.to)));
      await Promise.resolve();
      expect(table.node.textContent).toContain("Name!");
      expect(table.node.childCount).toBe(1);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(view.state.doc)).toBe(
        true
      );
      expect(stopErrors()).toEqual([]);

      table.setActive(false);
      const editedName = findText(view.state.doc, "Name!");
      view.dispatch(view.state.tr.insertText("?", editedName.to, editedName.to));
      expect(table.node.childCount).toBe(2);
      expect(table.node.child(1).childCount).toBe(2);
      expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).eq(view.state.doc)).toBe(
        true
      );
    },
    {
      tableFrame: { onTablesChange: (tables) => (reported = tables) },
      undo: "shared",
    }
  );
});

// Chromium, on the release of a press inside the page's selection, collapses the selection to the
// press only where the press is editable: on a frozen frame's copied rows or its bar it drops the
// selection, and the next key puts a caret at the editor's start. happy-dom has no selection
// controller (a press never moves the selection), so this row reads what the frame does before
// the browser reads the press: it collapses the range into `projected` (selectable, not editable),
// never into `bar`, which carries `user-select: none` and where Chromium on `mouseup` would move a
// collapsed selection out to the start of the editable host.
test("a press on a frozen table's copied rows or bar collapses a range of the page into projected", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      const words = (text: string): Text => {
        const paragraph = [...view.dom.querySelectorAll("p")].find(
          (candidate) => candidate.textContent === text
        );
        const node = paragraph?.firstChild;
        if (node === null || node === undefined || node.nodeType !== 3) {
          throw new Error(`Expected the words ${JSON.stringify(text)}`);
        }
        return node as Text;
      };
      table.projected.replaceChildren(
        projectedRow(doc, ["beta", "2"]),
        projectedRow(doc, ["alpha", "1"])
      );
      const copiedCell = table.projected.querySelector("td p");
      const bodyCell = table.table.querySelector("tbody[data-markdown-table-content] td p");
      if (copiedCell === null || bodyCell === null) throw new Error("Expected the table's cells");
      const barText = doc.createElement("span");
      barText.textContent = "2 of 2 rows";
      table.bar.append(barText);

      /** Selects from the words before the table to the words after it, as a refused Delete of
       *  that selection leaves it, then presses `target`. Answers whether the range is kept. */
      const pressInRange = (target: Element, init: MouseEventInit = {}): boolean => {
        selection.setBaseAndExtent(words("Before"), 0, words("After"), 5);
        const win = testWindow();
        withDomGlobals(["KeyboardEvent", "MouseEvent"], () => {
          target.dispatchEvent(
            new win.MouseEvent("mousedown", { bubbles: true, cancelable: true, ...init })
          );
        });
        return !selection.isCollapsed;
      };

      // Not frozen: the bar's press is the browser's alone.
      expect(pressInRange(barText)).toBe(true);

      table.setActive(true);
      expect(pressInRange(copiedCell)).toBe(false);
      expect(selection.anchorNode).toBe(table.projected);
      expect(pressInRange(barText)).toBe(false);
      expect(selection.anchorNode).toBe(table.projected);
      // A press on the bar itself or on a portaled row container inside it (the bar's empty right
      // end) must anchor in `projected`, never inside `bar` (`user-select: none`).
      const barRow = doc.createElement("div");
      table.bar.append(barRow);
      expect(pressInRange(barRow)).toBe(false);
      expect(selection.anchorNode).toBe(table.projected);
      expect(table.bar.contains(selection.anchorNode)).toBe(false);
      expect(pressInRange(table.bar)).toBe(false);
      expect(selection.anchorNode).toBe(table.projected);
      // A press that extends the selection, a press of another button, and a press in the rows
      // that take edits keep it.
      expect(pressInRange(copiedCell, { shiftKey: true })).toBe(true);
      expect(pressInRange(copiedCell, { button: 2 })).toBe(true);
      expect(pressInRange(bodyCell)).toBe(true);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// The editor reads no selection in a frozen table's copied rows (the table view's
// `ignoreMutation`), so a press there leaves the editor's own selection where it was, outside the
// table. A key command (Enter, Backspace, Delete) prevents its keydown's default, so no
// `beforeinput` follows that the hold could refuse, and ProseMirror's keypress handler inserts a
// typed letter itself over a selection that spans blocks. So no key pressed from the copied rows
// reaches the editor's key handlers, which would act at that selection, outside the table.
test("keys pressed from a frozen table's copied rows reach none of the editor's key handlers", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    `First words\n\nSecond words\n\n${TWO_ROW_TABLE}`,
    ({ handle, view, ydoc }) => {
      const stopErrors = captureWindowErrors();
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      const win = testWindow();
      table.projected.replaceChildren(projectedRow(doc, ["a", "1"]), projectedRow(doc, ["b", "2"]));
      const copiedWords = table.projected.querySelector("td p")?.firstChild;
      if (copiedWords === null || copiedWords === undefined) throw new Error("No copied row");
      /** The page's caret put in the first copied row, as a press there puts it. */
      const caretInCopies = () => selection.collapse(copiedWords, 0);
      /** A typed letter as ProseMirror's keypress handler reads it: happy-dom's event has no
       *  `charCode`. */
      const keypress = (letter: string): KeyboardEvent => {
        const event = new win.KeyboardEvent("keypress", {
          bubbles: true,
          cancelable: true,
          key: letter,
        });
        Object.defineProperty(event, "charCode", { value: letter.charCodeAt(0) });
        withDomGlobals(["KeyboardEvent", "MouseEvent"], () => view.dom.dispatchEvent(event));
        return event;
      };
      const held = (inputType: string): boolean => {
        const input = new win.InputEvent("beforeinput", {
          bubbles: true,
          cancelable: true,
          inputType,
        });
        view.dom.dispatchEvent(input);
        return input.defaultPrevented;
      };

      // The editor's caret inside the words before the table, then the table frozen and the
      // page's caret in a copied row.
      const caret = findText(view.state.doc, "First").to;
      placeCaret(view, caret);
      table.setActive(true);
      caretInCopies();
      const frozenDoc = view.state.doc;
      const frozenMarkdown = handle.getMarkdown();
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      for (const key of [
        { key: "Enter", keyCode: 13 },
        { key: "Backspace", keyCode: 8 },
        { key: "Delete", keyCode: 46 },
      ]) {
        const pressed = dispatchKeydown(view.dom, key);
        expect(view.state.doc.eq(frozenDoc), key.key).toBe(true);
        expect(view.state.selection.from, key.key).toBe(caret);
        expect(updates, key.key).toBe(0);
        // The browser keeps the key's default, and the input it would write is held.
        expect(pressed.defaultPrevented, key.key).toBe(false);
      }
      expect(held("insertParagraph")).toBe(true);
      expect(held("deleteContentBackward")).toBe(true);

      // The editor's selection across the two paragraphs before the table, where ProseMirror's
      // keypress handler replaces it with a typed letter itself, and where Backspace deletes it.
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(
            view.state.doc,
            findText(view.state.doc, "First").from,
            findText(view.state.doc, "Second").to
          )
        )
      );
      caretInCopies();
      keypress("x");
      dispatchKeydown(view.dom, { key: "Backspace", keyCode: 8 });
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(updates).toBe(0);

      // An arrow and Tab move the page's caret or the focus, as the browser moves them.
      expect(dispatchKeydown(view.dom, { key: "ArrowDown", keyCode: 40 }).defaultPrevented).toBe(
        false
      );
      expect(dispatchKeydown(view.dom, { key: "Tab", keyCode: 9 }).defaultPrevented).toBe(false);
      expect(view.state.doc.eq(frozenDoc)).toBe(true);

      // Select-all goes on to the editor, and selects the whole document, the frozen table with
      // it, which writes nothing.
      caretInCopies();
      dispatchKeydown(view.dom, { ctrlKey: true, key: "a", keyCode: 65 });
      expect([view.state.selection.from, view.state.selection.to]).toEqual([
        0,
        view.state.doc.content.size,
      ]);
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(handle.getMarkdown()).toBe(frozenMarkdown);
      expect(updates).toBe(0);

      // The control: with the page's caret in the words, where the editor's is, Enter splits them.
      placeCaret(view, findText(view.state.doc, "First").to);
      selection.collapse(view.domAtPos(findText(view.state.doc, "First").to).node, 0);
      dispatchKeydown(view.dom, { key: "Enter", keyCode: 13 });
      expect(view.state.doc.child(0).textContent).toBe("First");
      expect(view.state.doc.child(1).textContent).toBe(" words");
      expect(updates).toBeGreaterThan(0);
      expect(stopErrors()).toEqual([]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// A press in a frozen table's copied rows puts the page's caret there and leaves the editor's own
// selection where it was, over words the reader no longer sees selected. A comment on the editor's
// selection, the path of the page's Comment chord (`commentOnSelection`), is refused while the
// page's caret stands there: no mark is written, and no action reaches the host, which would open
// its composer on those words.
test("a comment on the editor's selection is refused while the page's caret stands in a frozen table's copied rows", async () => {
  let reported: readonly EditorTableFrame[] = [];
  const actions: MarkAction[] = [];

  await withMarksEditor(
    `First words\n\n${TWO_ROW_TABLE}`,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      const comments = (): number => {
        let count = 0;
        view.state.doc.descendants((node) => {
          count += node.marks.filter((mark) => mark.type.name === "proofComment").length;
        });
        return count;
      };

      // The reader's words selected, then the table frozen and the page's caret in a copied row.
      const words = findText(view.state.doc, "First words");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["a", "1"]), projectedRow(doc, ["b", "2"]));
      const copiedWords = table.projected.querySelector("td p")?.firstChild;
      if (copiedWords === null || copiedWords === undefined) throw new Error("No copied row");
      selection.collapse(copiedWords, 0);

      expect(handle.selectionIsElsewhere()).toBe(true);
      expect(handle.commentOnSelection()).toBe(false);
      expect(actions).toEqual([]);
      expect(comments()).toBe(0);
      expect([view.state.selection.from, view.state.selection.to]).toEqual([words.from, words.to]);

      // The control: the page's selection back on the words, the comment is written there.
      const text = [...view.dom.querySelectorAll("p")].find(
        (paragraph) => paragraph.textContent === "First words"
      )?.firstChild;
      if (text === null || text === undefined) throw new Error("No words before the table");
      selection.setBaseAndExtent(text, 0, text, "First words".length);
      expect(handle.selectionIsElsewhere()).toBe(false);
      expect(handle.commentOnSelection()).toBe(true);
      expect(actions).toMatchObject([{ kind: "comment", quote: "First words" }]);
      expect(comments()).toBe(1);
    },
    {
      onMarkAction: (action) => {
        actions.push(action);
      },
      tableFrame: { onTablesChange: (tables) => (reported = tables) },
    }
  );
});

// A drag from the words before a frozen table into its copied rows leaves the page's selection
// with its anchor in the words and its focus in a copied row, and their common container is the
// editor's root, which no table view's `ignoreMutation` answers for. ProseMirror would map the
// focus into the table's hidden rows, take that as the editor's selection and draw it over the
// page's, and the reader's range would end in a row the sheet hides. The editor reads none of it:
// its own selection stays, the page keeps the range, and the page's selection stands elsewhere,
// as one that starts in the copied rows does.
test("a page selection from the words before a frozen table into its copied rows is not read, and stays on the page", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      table.projected.replaceChildren(
        projectedRow(doc, ["beta", "2"]),
        projectedRow(doc, ["alpha", "1"])
      );
      const copied = table.projected.lastElementChild?.querySelector("p")?.firstChild;
      if (copied === null || copied === undefined) throw new Error("No copied row");
      const words = findText(view.state.doc, "Before");
      view.focus();
      placeCaret(view, words.to);
      table.setActive(true);
      const before = view.domAtPos(words.from);

      selection.setBaseAndExtent(before.node, before.offset, copied, 1);
      domObserverOf(view).flush();
      expect([view.state.selection.from, view.state.selection.to]).toEqual([words.to, words.to]);
      // The page keeps the range the reader made.
      expect([
        selection.anchorNode === before.node,
        selection.focusNode === copied,
        selection.focusOffset,
      ]).toEqual([true, true, 1]);
      expect(handle.selectionIsElsewhere()).toBe(true);

      // The control: the same range ended in the header's words, which the editor reads.
      const name = findText(view.state.doc, "Name");
      const headerWords = view.domAtPos(name.to);
      selection.setBaseAndExtent(before.node, before.offset, headerWords.node, headerWords.offset);
      domObserverOf(view).flush();
      expect([view.state.selection.from, view.state.selection.to]).toEqual([words.from, name.to]);
      expect(handle.selectionIsElsewhere()).toBe(false);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("the selection bar refuses every action while the page's selection is in copied rows", async () => {
  let reported: readonly EditorTableFrame[] = [];
  const actions: MarkAction[] = [];
  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view, ydoc }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      const bar = view.dom.parentElement?.querySelector<HTMLElement>(".dispatch-action-bar");
      if (selection === null || bar == null) throw new Error("No selection or selection bar");
      const words = findText(view.state.doc, "Before");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["beta", "2"]));
      const copied = table.projected.querySelector("p")?.firstChild;
      if (copied == null) throw new Error("No copied row");
      selection.collapse(copied, 0);
      expect(handle.selectionIsElsewhere()).toBe(true);
      const before = view.state;
      let updates = 0;
      ydoc.on("update", () => updates++);

      // Call the bar's export, not the handle's separate guard, and each button's own act path.
      expect(commentOnSelection(view)).toBe(false);
      const buttons = [...bar.querySelectorAll<HTMLButtonElement>("button")];
      expect(buttons.map((button) => button.textContent)).toEqual(["Comment", "Suggest", "Ask"]);
      for (const button of buttons) button.click();
      expect(view.state).toBe(before);
      expect(actions).toEqual([]);
      expect(updates).toBe(0);

      // The same valid range is actionable when it is the page's selection again.
      const start = view.domAtPos(words.from);
      const end = view.domAtPos(words.to);
      selection.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
      expect(commentOnSelection(view)).toBe(true);
      expect(actions).toMatchObject([{ kind: "comment", quote: "Before" }]);
    },
    {
      onMarkAction: (action) => void actions.push(action),
      tableFrame: { onTablesChange: (tables) => (reported = tables) },
    }
  );
});

test("the selection bar hides on selectionchange into copied rows and returns with the same words", async () => {
  let reported: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      const bar = view.dom.parentElement?.querySelector<HTMLElement>(".dispatch-action-bar");
      if (selection === null || bar == null) throw new Error("No selection or selection bar");
      const words = findText(view.state.doc, "Before");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["beta", "2"]));
      const copied = table.projected.querySelector("p")?.firstChild;
      if (copied == null) throw new Error("No copied row");
      const start = view.domAtPos(words.from);
      const end = view.domAtPos(words.to);
      expect(bar.style.display).toBe("flex");

      for (const extent of ["caret", "range"] as const) {
        const before = view.state.selection;
        if (extent === "caret") selection.collapse(copied, 1);
        else selection.setBaseAndExtent(start.node, start.offset, copied, 1);
        expect(handle.selectionIsElsewhere(), extent).toBe(true);
        doc.dispatchEvent(new (testWindow().Event)("selectionchange"));
        expect(bar.style.display, extent).toBe("none");
        expect(view.state.selection.eq(before), extent).toBe(true);
        // A view update while the page's selection is elsewhere must not show the stale bar.
        view.dispatch(view.state.tr);
        expect(bar.style.display, `${extent}: view update`).toBe("none");

        selection.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
        doc.dispatchEvent(new (testWindow().Event)("selectionchange"));
        expect(handle.selectionIsElsewhere()).toBe(false);
        expect(view.state.selection.eq(before)).toBe(true);
        expect(bar.style.display, `${extent}: the same words selected again`).toBe("flex");
      }
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("a dragstart from words selected into copied rows is prevented and writes no drag data", async () => {
  let reported: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("No page selection");
      const words = findText(view.state.doc, "Before");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["beta", "2"]));
      const copied = table.projected.querySelector("p")?.firstChild;
      const paragraph = view.dom.querySelector("p");
      if (copied == null || paragraph === null) throw new Error("No words or copied row");
      const start = view.domAtPos(words.from);
      const end = view.domAtPos(words.to);
      selection.setBaseAndExtent(start.node, start.offset, copied, 1);
      expect(handle.selectionIsElsewhere()).toBe(true);
      view.posAtCoords = () => ({ inside: -1, pos: words.from + 1 });
      const win = testWindow();
      const drag = () => {
        const data = new win.DataTransfer();
        const event = new win.Event("dragstart", { bubbles: true, cancelable: true });
        Object.defineProperty(event, "dataTransfer", { value: data });
        withHTMLElementGlobal(() => paragraph.dispatchEvent(event));
        return { data, event };
      };

      const held = drag();
      expect(held.event.defaultPrevented).toBe(true);
      expect(held.data.types).toEqual([]);
      expect(view.dragging).toBeNull();
      // With the same words selected on the page, ProseMirror writes the drag data as usual.
      selection.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
      expect(handle.selectionIsElsewhere()).toBe(false);
      const allowed = drag();
      expect(allowed.event.defaultPrevented).toBe(false);
      expect(allowed.data.getData("text/plain")).toBe("Before");
      expect(view.dragging).not.toBeNull();
      view.dragging = null;
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("an external drop is not held outside the rows, but an internal move is", async () => {
  let reported: readonly EditorTableFrame[] = [];
  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("No page selection");
      const words = findText(view.state.doc, "Before");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["beta", "2"]));
      const copied = table.projected.querySelector("p")?.firstChild;
      if (copied == null) throw new Error("No copied row");
      selection.collapse(copied, 1);
      expect(handle.selectionIsElsewhere()).toBe(true);
      const win = testWindow();
      const offerDrop = () => {
        const event = new win.DragEvent("drop", { cancelable: true });
        const held = view.someProp("handleDOMEvents", (handlers) => handlers.drop?.(view, event));
        return { held: held === true, prevented: event.defaultPrevented };
      };
      expect(view.dragging).toBeNull();
      expect(offerDrop()).toEqual({ held: false, prevented: false });
      view.dragging = { move: true, slice: view.state.selection.content() };
      expect(offerDrop()).toEqual({ held: true, prevented: true });

      const start = view.domAtPos(words.from);
      const end = view.domAtPos(words.to);
      selection.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
      expect(handle.selectionIsElsewhere()).toBe(false);
      expect(offerDrop()).toEqual({ held: false, prevented: false });
      view.dragging = null;
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// prosemirror-tables makes a cell selection from a drag between a table's cells, and from Shift
// and an arrow at a cell's edge. In a frozen table the body cells are hidden, and the rows that
// show are copies, which no cell selection reaches: the filter refuses it as it refuses an edit,
// and the editor's selection stays where it was.
test("a frozen table takes no cell selection", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view, ydoc }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const cells = cellPositions(view);
      const headerCell = cells.find((cell) => cell.text === "Name");
      const bodyCell = cells.find((cell) => cell.text === "alpha");
      if (headerCell === undefined || bodyCell === undefined) throw new Error("Missing a cell");
      const name = findText(view.state.doc, "Name");
      placeCaret(view, name.to);
      table.setActive(true);
      const frozen = view.state;
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });
      // happy-dom lays nothing out, so the view answers as a browser does with the caret at the
      // end of the header's words: it stands at the end of its line.
      view.endOfTextblock = () => true;
      const target = view.domAtPos(name.to).node.parentElement ?? view.dom;

      // Shift+ArrowDown there selects the header cell and the body cell below it.
      dispatchKeydown(target, { key: "ArrowDown", keyCode: 40, shiftKey: true });
      expect(view.state.selection.eq(frozen.selection)).toBe(true);
      // The selection a drag from the header cell into the body rows makes.
      selectCells(view, headerCell.pos, bodyCell.pos);
      expect(view.state.selection.eq(frozen.selection)).toBe(true);
      expect(view.state.doc.eq(frozen.doc)).toBe(true);
      expect(updates).toBe(0);

      // The control: unfrozen, the same keys select the two cells.
      table.setActive(false);
      dispatchKeydown(target, { key: "ArrowDown", keyCode: 40, shiftKey: true });
      expect(view.state.selection).toBeInstanceOf(CellSelection);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// With the page's selection in a frozen table's copied rows, the editor's own selection is
// elsewhere: here over the words before the table, which the reader selected before the table was
// frozen. ProseMirror's copy would write those words and its cut delete them, and its paste would
// write over them. An internal drop moves its dragged text to the drop point and deletes the
// selection. A copy and a cut are the page's - its copy handler for framed tables, else the
// browser's own - and a paste and an internal move write nothing.
test("a copy, a cut, a paste and an internal drop with the page's selection in copied rows act at none of the editor's selection", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    `First words\n\n${TWO_ROW_TABLE}`,
    ({ handle, view, ydoc }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      const win = testWindow();
      const words = findText(view.state.doc, "First words");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, words.from, words.to))
      );
      table.setActive(true);
      table.projected.replaceChildren(projectedRow(doc, ["a", "1"]), projectedRow(doc, ["b", "2"]));
      const copied = table.projected.querySelector("td p")?.firstChild;
      const header = table.headers[0].cell.querySelector("[data-markdown-table-header-text] p");
      if (copied === null || copied === undefined || header?.firstChild == null) {
        throw new Error("Expected a copied row and the header's words");
      }
      /** A clipboard event of `type` sent from `target`, as the browser sends one from the start of
       *  the page's selection; a paste carries words. */
      const clipboard = (type: "copy" | "cut" | "paste", target: Element) => {
        const data = new win.DataTransfer();
        if (type === "paste") data.setData("text/plain", "pasted");
        const event = new win.ClipboardEvent(type, {
          bubbles: true,
          cancelable: true,
          clipboardData: data,
        });
        withHTMLElementGlobal(() => target.dispatchEvent(event));
        return { data, event };
      };
      // From a copied row back up to the header's words, which start the range.
      selection.setBaseAndExtent(copied, 0, header.firstChild, 0);
      const frozenDoc = view.state.doc;
      const frozenMarkdown = handle.getMarkdown();
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      for (const type of ["copy", "cut"] as const) {
        const { data, event } = clipboard(type, header);
        expect(data.getData("text/plain"), type).toBe("");
        expect(event.defaultPrevented, type).toBe(false);
        expect(view.state.doc.eq(frozenDoc), type).toBe(true);
      }
      expect(clipboard("paste", header).event.defaultPrevented).toBe(true);
      expect(view.state.doc.eq(frozenDoc), "paste").toBe(true);
      // A drop at the end of the words, where ProseMirror reads its place.
      view.dragging = { move: true, slice: view.state.selection.content() };
      view.posAtCoords = () => ({ inside: -1, pos: words.to });
      const dropped = new win.DataTransfer();
      dropped.setData("text/plain", "dropped");
      const drop = new win.Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(drop, "dataTransfer", { value: dropped });
      withHTMLElementGlobal(() => header.dispatchEvent(drop));
      // The drop indicator (`@milkdown/plugin-cursor`) hides itself 30 ms after a drop, by when
      // this editor is torn down; a synthetic dragover cancels that delayed hide first.
      view.dom.dispatchEvent(new win.Event("dragover", { bubbles: true, cancelable: true }));
      expect(drop.defaultPrevented).toBe(true);
      expect(view.state.doc.eq(frozenDoc), "drop").toBe(true);
      view.dragging = null;

      // The document as it was, on the page and in Yjs, and the editor's selection where it was.
      expect(handle.getMarkdown()).toBe(frozenMarkdown);
      expect([view.state.selection.from, view.state.selection.to]).toEqual([words.from, words.to]);
      expect(updates).toBe(0);

      // The control: with the page's selection on the words the editor holds, its copy writes them.
      const start = view.domAtPos(words.from);
      const end = view.domAtPos(words.to);
      selection.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
      const paragraph = view.dom.querySelector("p");
      if (paragraph === null) throw new Error("Expected the words before the table");
      expect(clipboard("copy", paragraph).data.getData("text/plain")).toBe("First words");
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// Chromium stops the end of a drag begun in editable text at the edge of content inside the same
// editing host that is not editable, as a frozen table's copied rows are, and a copy of that range
// holds none of the rows the reader dragged over. From the drag's second move on, the frame puts
// the end where the pointer is in the copied rows, and keeps the browser from moving it; the first
// move is the browser's, which there settles that the press starts a selection and drags no
// selected text. The release reaches the pointer too, including after a drag with only one move.
// happy-dom lays nothing out and moves no selection itself: the place under the pointer is
// answered as a browser answers it, and the press puts the page's caret where a browser's does.
test("a drag begun in the words before a frozen table ends where the pointer is in its copied rows", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      const doc = view.dom.ownerDocument;
      const selection = doc.getSelection();
      if (selection === null) throw new Error("Expected the page's selection");
      const win = testWindow();
      table.projected.replaceChildren(
        projectedRow(doc, ["beta", "2"]),
        projectedRow(doc, ["alpha", "1"])
      );
      table.setActive(true);
      const copiedCell = table.projected.lastElementChild?.querySelector("td");
      const copied = copiedCell?.querySelector("p")?.firstChild;
      const paragraph = view.dom.querySelector("p");
      const words = paragraph?.firstChild;
      if (copiedCell == null || copied == null || paragraph === null || words == null) {
        throw new Error("Expected the words before the table and a copied row");
      }
      const mouse = (type: string, target: Element, init: MouseEventInit): MouseEvent => {
        const event = new win.MouseEvent(type, { bubbles: true, cancelable: true, ...init });
        withDomGlobals(["KeyboardEvent", "MouseEvent"], () => target.dispatchEvent(event));
        return event;
      };
      /** The end of the page's selection: whether it is the copied cell's words, and where. */
      const end = () => [selection.focusNode === copied, selection.focusOffset];

      selection.collapse(words, 0);
      mouse("mousedown", paragraph, { button: 0, buttons: 1 });
      Object.defineProperty(doc, "caretPositionFromPoint", {
        configurable: true,
        value: () => ({ offset: 1, offsetNode: copied }),
      });
      expect(mouse("mousemove", copiedCell, { buttons: 1 }).defaultPrevented).toBe(false);
      expect(end()).toEqual([false, 0]);
      expect(mouse("mousemove", copiedCell, { buttons: 1 }).defaultPrevented).toBe(true);
      expect(end()).toEqual([true, 1]);
      expect(selection.anchorNode).toBe(words);

      mouse("mouseup", copiedCell, { button: 0 });
      selection.collapse(words, 0);
      // A fast drag can have just one move: that move remains the browser's, then the release
      // carries the end into the copied cell before the press is forgotten.
      mouse("mousedown", paragraph, { button: 0, buttons: 1 });
      expect(mouse("mousemove", copiedCell, { buttons: 1 }).defaultPrevented).toBe(false);
      expect(end()).toEqual([false, 0]);
      expect(mouse("mouseup", copiedCell, { button: 0 }).defaultPrevented).toBe(true);
      expect(end()).toEqual([true, 1]);
      selection.collapse(words, 0);
      // Once the button is let go, a move carries nothing, and neither does a drag begun on the
      // bar, which is the host's.
      expect(mouse("mousemove", copiedCell, { buttons: 1 }).defaultPrevented).toBe(false);
      mouse("mousedown", table.bar, { button: 0, buttons: 1 });
      mouse("mousemove", copiedCell, { buttons: 1 });
      expect(mouse("mousemove", copiedCell, { buttons: 1 }).defaultPrevented).toBe(false);
      expect(end()).toEqual([false, 0]);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

// A comment's, a suggestion's or an ask's mark changes no text, and the header row of a frozen
// table still shows and takes a selection, where the selection bar offers Comment, Suggest and
// Ask: each writes its mark there, while an edit of the header's text is still refused.
test("a record mark on a frozen table's header is written, and an edit of its text is refused", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view, ydoc }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];
      table.setActive(true);
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });
      const header = findText(view.state.doc, "Name");

      const written = comment(view, "Name", "alice", "", header);
      expect(findRecordMark(view.state.doc, written.id)).toEqual({
        range: header,
        type: "proofComment",
      });
      expect(updates).toBeGreaterThan(0);
      const ask = retypeMark(view, written.id, "ask", "alice");
      if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
      expect(findRecordMark(view.state.doc, ask.markId)?.type).toBe("dispatchAsk");
      expect(findRecordMark(view.state.doc, written.id)).toBeNull();
      expect(removeRecordMark(view, ask.markId)).toBe(true);
      expect(findRecordMark(view.state.doc, ask.markId)).toBeNull();

      // Text typed into the header, a mark that is no record's, and a record mark written with a
      // change of the text are each refused.
      const frozenDoc = view.state.doc;
      updates = 0;
      view.dispatch(view.state.tr.insertText("X", header.to, header.to));
      view.dispatch(
        view.state.tr.addMark(header.from, header.to, view.state.schema.marks.strong.create())
      );
      view.dispatch(
        view.state.tr
          .addMark(
            header.from,
            header.to,
            view.state.schema.marks.proofComment.create({ by: "alice", id: "mixed" })
          )
          .insertText("Y", header.to, header.to)
      );
      expect(view.state.doc.eq(frozenDoc)).toBe(true);
      expect(updates).toBe(0);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});

test("the table views survive a host's own nodeViews map", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ view }) => {
      // Installed in `beforeBuild` (as Dispatch's `installTypedBlocks` does before the document
      // builds): both the host's custom paragraph view and the table frame views are active.
      expect(view.dom.querySelectorAll('p[data-custom-paragraph="true"]').length).toBeGreaterThan(
        0
      );
      expect(view.dom.querySelector("[data-markdown-table-frame]")).not.toBeNull();
      expect(view.dom.querySelector("[data-markdown-table-bar]")).not.toBeNull();
      expect(view.dom.querySelectorAll("[data-markdown-table-header-controls]")).toHaveLength(2);
      expect(view.dom.querySelectorAll("[data-markdown-table-header-resize]")).toHaveLength(2);
      expect(reported).toHaveLength(1);
      expect(reported[0].headers).toHaveLength(2);

      // Direct `setProps` after mount with the exported constructors keeps the frame and slots too.
      const customParagraph = (node: ProseMirrorNode): NodeView => {
        const p = view.dom.ownerDocument.createElement("p");
        p.dataset.customParagraph = "after";
        if (typeof node.attrs.blockId === "string") p.dataset.blockId = node.attrs.blockId;
        return { contentDOM: p, dom: p };
      };
      const constructors = tableFrameNodeViews(view);
      view.setProps({
        nodeViews: {
          paragraph: customParagraph,
          table: constructors.table,
          table_header: constructors.table_header,
        },
      });
      expect(view.dom.querySelectorAll('p[data-custom-paragraph="after"]').length).toBeGreaterThan(
        0
      );
      expect(view.dom.querySelector("[data-markdown-table-frame]")).not.toBeNull();
      expect(view.dom.querySelectorAll("[data-markdown-table-header-controls]")).toHaveLength(2);

      // Without `tableFrameNodeViews` in a direct map that binds `table` (as Dispatch's
      // `installTypedBlocks` binds every plain block type to `AnchoredBlockView`), the direct
      // `table` entry outranks the plugin's and draws ProseMirror's own bare table instead.
      const plainSpecTable = (node: ProseMirrorNode): NodeView => {
        const toDOM = node.type.spec.toDOM;
        if (toDOM === undefined) throw new Error("Expected table toDOM");
        const rendered = DOMSerializer.renderSpec(view.dom.ownerDocument, toDOM(node));
        return { contentDOM: rendered.contentDOM, dom: rendered.dom as HTMLElement };
      };
      view.setProps({
        nodeViews: {
          paragraph: customParagraph,
          table: plainSpecTable,
        },
      });
      expect(view.dom.querySelector("[data-markdown-table-frame]")).toBeNull();
      expect(view.dom.querySelector("table")).not.toBeNull();
    },
    {
      beforeBuild: (view) => {
        const constructors = tableFrameNodeViews(view);
        view.setProps({
          nodeViews: {
            paragraph: (node: ProseMirrorNode): NodeView => {
              const p = view.dom.ownerDocument.createElement("p");
              p.dataset.customParagraph = "true";
              if (typeof node.attrs.blockId === "string") p.dataset.blockId = node.attrs.blockId;
              return { contentDOM: p, dom: p };
            },
            table: constructors.table,
            table_header: constructors.table_header,
          },
        });
      },
      tableFrame: { onTablesChange: (tables) => (reported = tables) },
    }
  );

  // Calling `tableFrameNodeViews` on an editor created without `tableFrame` throws.
  await withMarksEditor(TWO_ROW_TABLE, ({ view }) => {
    expect(() => tableFrameNodeViews(view)).toThrow(/tableFrame/);
  });
});

test("host loads, remote marks, appended transactions and markOffsets while frozen", async () => {
  let reported: readonly EditorTableFrame[] = [];

  await withMarksEditor(
    SURROUNDED_TABLE,
    ({ handle, view }) => {
      expect(reported).toHaveLength(1);
      const table = reported[0];

      // Anchor a comment mark inside the first body cell ("alpha").
      const alphaRange = findText(view.state.doc, "alpha");
      const mark = comment(view, "alpha", "alice", "", alphaRange);
      const span = view.dom.querySelector<HTMLElement>(`[data-id="${mark.id}"]`);
      if (span === null) throw new Error("Expected comment mark span in the body cell");

      // Stub geometry: root at 100, frame at 220, body cell span at 340 when visible and 0 rects
      // (with a collapsed 0 rect) when hidden inside a frozen table.
      const root = view.dom.parentElement?.parentElement;
      if (root === null || root === undefined) throw new Error("Expected editor root");
      const rectAt = (top: number): DOMRect =>
        ({
          bottom: top + 20,
          height: 20,
          left: 0,
          right: 100,
          toJSON: () => ({}),
          top,
          width: 100,
          x: 0,
          y: top,
        }) as DOMRect;
      root.getBoundingClientRect = () => rectAt(100);
      table.frame.getBoundingClientRect = () => rectAt(220);
      let spanHidden = false;
      span.getBoundingClientRect = () => rectAt(spanHidden ? 0 : 340);
      span.getClientRects = () => (spanHidden ? [] : [rectAt(340)]) as unknown as DOMRectList;

      // Unfrozen: markOffsets returns the span's own top relative to root (340 - 100 = 240).
      expect(handle.markOffsets().get(mark.id)).toBe(240);

      // Frozen with hidden body row (no client rects): markOffsets falls back to frame top (120).
      table.setActive(true);
      spanHidden = true;
      expect(handle.markOffsets().get(mark.id)).toBe(120);

      // Unfrozen again: markOffsets returns to the span's own top (240).
      table.setActive(false);
      spanHidden = false;
      expect(handle.markOffsets().get(mark.id)).toBe(240);

      // An appended transaction that tries to mutate a frozen table is refused like any other.
      table.setActive(true);
      const appender = new Plugin({
        appendTransaction(transactions, _oldState, newState) {
          if (!transactions.some((tr) => tr.getMeta("triggerAppend") === true)) return null;
          const range = findText(newState.doc, "alpha");
          return newState.tr.insertText("!", range.to, range.to);
        },
      });
      view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, appender] }));
      const beforeNow = findText(view.state.doc, "Before");
      view.dispatch(
        view.state.tr.insertText("~", beforeNow.to, beforeNow.to).setMeta("triggerAppend", true)
      );
      expect(view.state.doc.textContent).toContain("Before~");
      expect(view.state.doc.textContent).not.toContain("alpha!");

      // Host server mark projections (`applyRemoteMarks`, including anchor hydration that adds a
      // mark inside the frozen table) pass while frozen.
      handle.applyRemoteMarks(
        {
          "remote-frozen-comment": {
            by: "bob",
            content: "note",
            createdAt: "2026-01-01T00:00:00.000Z",
            kind: "comment",
            quote: "beta",
            resolved: false,
          },
        },
        { hydrateAnchors: true }
      );
      expect(view.dom.querySelector('[data-id="remote-frozen-comment"]')).not.toBeNull();

      // Host whole loads (`setDocumentJSON` and `setMarkdown`) pass while frozen, and removing
      // the table reports an empty table list on destroy.
      const replacement = JSON.parse(
        JSON.stringify(view.state.doc.toJSON()).replace("alpha", "gamma")
      ) as DocumentJSON;
      handle.setDocumentJSON(replacement);
      expect(view.state.doc.textContent).toContain("gamma");
      expect(reported).toHaveLength(1);

      reported[0].setActive(true);
      handle.setMarkdown("Only prose now\n");
      expect(view.state.doc.textContent).toBe("Only prose now");
      expect(reported).toHaveLength(0);
    },
    { tableFrame: { onTablesChange: (tables) => (reported = tables) } }
  );
});
