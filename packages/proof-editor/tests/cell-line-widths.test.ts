import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { drawCellLineWidths, editorCellLineBox } from "../src/cell-line-widths";
import { cellLineWidthsPlugin } from "../src/cell-line-widths-plugin";
import { frameHeaderCell, tableParts } from "../src/table-frame-dom";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";
import { documentTable, placeInCell, TABLE_ACTIONS, TABLE_DOCUMENT } from "./table-actions";

/**
 * The editor's cell boxes (`src/cell-line-widths-plugin.ts`) after an edit, against what a full
 * rebuild draws: one box for each table cell, at the end of that cell's content, and none
 * elsewhere. The plugin maps its boxes through each transaction and draws anew only the cells the
 * transaction's steps reached, so a box such a step should have added or dropped and did not
 * would leave its column with no narrowest width, or with two, and nothing on the page would say
 * so. Each row runs one kind of edit on the whole editor stack and reads the plugin's own state
 * and the boxes drawn in each cell. The last row reads which tables a body's watch
 * (`src/cell-line-widths.ts`) keeps observed as tables leave its root.
 */

/** The class of a cell's box (`src/cell-line-widths.ts`). */
const BOX = "proof-cell-line";

/** Where a full rebuild puts the boxes of `doc`: the end of each cell's content. */
function cellEnds(doc: ProseMirrorNode): number[] {
  const ends: number[] = [];
  doc.descendants((node, position) => {
    const role = node.type.spec.tableRole;
    if (role !== "cell" && role !== "header_cell") return !node.inlineContent;
    ends.push(position + node.nodeSize - 1);
    return false;
  });
  return ends;
}

/** The positions of the plugin's boxes, read from its state. */
function boxes(view: EditorView): number[] {
  const drawn = cellLineWidthsPlugin.plugin().getState(view.state);
  if (!(drawn instanceof DecorationSet)) throw new Error("the cell boxes plugin holds no boxes");
  return drawn
    .find()
    .map((box) => box.from)
    .sort((one, other) => one - other);
}

/** One box for each cell, at its content's end, in the plugin's state and in each drawn cell. */
function expectOneBoxPerCell(view: EditorView, edit: string): void {
  expect(boxes(view), `${edit}: the boxes, one at each cell's content end`).toEqual(
    cellEnds(view.state.doc)
  );
  const cells = Array.from(view.dom.querySelectorAll("td, th"));
  expect(view.dom.querySelectorAll(`.${BOX}`), `${edit}: boxes drawn`).toHaveLength(cells.length);
  for (const cell of cells) {
    const own = Array.from(cell.children).filter((child) => child.classList.contains(BOX));
    expect(own, `${edit}: the boxes drawn in a cell`).toHaveLength(1);
    expect(cell.lastElementChild, `${edit}: a cell's box is its last child`).toBe(own[0] ?? null);
  }
}

test("a cell keeps its one box while the reader types in it", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    expectOneBoxPerCell(view, "the document as loaded");
    placeInCell(view, 2, 1);
    typeText(view, "more words");
    expect(documentTable(view.state.doc).child(2).child(1).textContent).toBe("more wordsB2");
    expectOneBoxPerCell(view, "typing in a cell");
  });
});

test("a cell keeps its one box when its words are deleted", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    placeInCell(view, 3, 0);
    const { $head } = view.state.selection;
    view.dispatch(view.state.tr.delete($head.start(), $head.end()));
    expect(documentTable(view.state.doc).child(3).child(0).textContent).toBe("");
    expectOneBoxPerCell(view, "deleting a cell's words");
  });
});

for (const action of TABLE_ACTIONS) {
  test(`each cell has one box after the table command ${action.name}`, async () => {
    await withMarksEditor(action.markdown, ({ view }) => {
      action.prepare?.(view);
      action.place(view);
      const before = cellEnds(view.state.doc).length;
      expect(action.run(view), `${action.name} ran`).toBe(true);
      expect(cellEnds(view.state.doc).length, `${action.name} changed the cells`).not.toBe(before);
      expectOneBoxPerCell(view, action.name);
    });
  });
}

test("each cell of a table inserted whole has one box", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    const { doc } = view.state;
    view.dispatch(view.state.tr.insert(doc.content.size, documentTable(doc)));
    expect(cellEnds(view.state.doc)).toHaveLength(2 * cellEnds(doc).length);
    expectOneBoxPerCell(view, "inserting a whole table");
  });
});

test("no box is left when a whole table is deleted", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    const { doc } = view.state;
    const at = doc.child(0).nodeSize;
    view.dispatch(view.state.tr.delete(at, at + documentTable(doc).nodeSize));
    expect(cellEnds(view.state.doc)).toEqual([]);
    expectOneBoxPerCell(view, "deleting a whole table");
  });
});

test("each cell has one box after the whole document is replaced", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ handle, view }) => {
    handle.setMarkdown(
      "Intro\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 3 |\n\nBetween\n\n| D |\n| --- |\n| 4 |\n| 5 |\n"
    );
    expect(view.state.doc.child(0).textContent).toBe("Intro");
    expect(cellEnds(view.state.doc)).toHaveLength(9);
    expectOneBoxPerCell(view, "replacing the whole document");
  });
});

/** Runs `run` with each of `values` as a global, then puts back exactly what was there: a name
 *  Bun never defined is deleted, as `withDomWindow` deletes one. */
async function withGlobals(
  values: Readonly<Record<string, unknown>>,
  run: () => Promise<void>
): Promise<void> {
  const previous = Object.keys(values).map(
    (name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)] as const
  );
  Object.assign(globalThis, values);
  try {
    await run();
  } finally {
    for (const [name, descriptor] of previous) {
      if (descriptor === undefined) Reflect.deleteProperty(globalThis, name);
      else Object.defineProperty(globalThis, name, descriptor);
    }
  }
}

for (const host of ["body", "editor"] as const) {
  test(`${host} framed headers measure authored text, never controls`, async () => {
    await withDomWindow(async (window) => {
      let read: FrameRequestCallback | undefined;
      await withGlobals(
        {
          Element: window.Element,
          HTMLElement: window.HTMLElement,
          HTMLTableElement: window.HTMLTableElement,
          MutationObserver: window.MutationObserver,
          cancelAnimationFrame: () => {
            read = undefined;
          },
          getComputedStyle: window.getComputedStyle.bind(window),
          requestAnimationFrame: (callback: FrameRequestCallback) => {
            read = callback;
            return 1;
          },
        },
        async () => {
          const document = window.document as unknown as Document;
          const root = document.createElement("div");
          document.body.append(root);
          root.innerHTML =
            '<table><tr><th><p style="width: 123.125px">Heading</p></th></tr><tr><td><p style="width: 67.5px">Body</p></td></tr></table>';
          const header = root.querySelector("th");
          const body = root.querySelector("td");
          if (header === null || body === null) throw new Error("expected a header and body cell");
          const { controls, resize, text } = frameHeaderCell(header);
          controls.innerHTML = '<button style="width: 999px">Sort and filter</button>';
          resize.textContent = "Resize";
          const inner = controls.parentElement;
          if (inner === null) throw new Error("expected the header's inner box");
          inner.style.width = "999px";
          resize.style.width = "999px";
          if (host === "editor") {
            text.append(editorCellLineBox(document));
            body.append(editorCellLineBox(document));
          }
          for (const cell of [header, body]) {
            cell.getBoundingClientRect = () => new window.DOMRect(0, 0, 100, 20);
          }
          const table = header.closest("table");
          if (table === null) throw new Error("expected the cells' table");
          const { projected } = tableParts(document);
          projected.hidden = false;
          table.append(projected);
          const project = (width: number): HTMLTableCellElement => {
            const row = document.createElement("tr");
            const cell = document.createElement("td");
            cell.innerHTML = `<p style="width: ${width}px">Projected words</p>`;
            cell.getBoundingClientRect = () => new window.DOMRect(0, 0, 100, 20);
            row.append(cell);
            projected.replaceChildren(row);
            return cell;
          };
          const first = project(567.5);
          const stop = drawCellLineWidths(root, host);
          const readWidths = (): void => {
            const next = read;
            read = undefined;
            if (next === undefined) throw new Error("expected the cells' width read");
            next(0);
          };
          try {
            readWidths();
            const widths = [header, body].map((cell) =>
              host === "body"
                ? cell.style.getPropertyValue("--proof-cell-line")
                : cell.querySelector(`.${BOX} > svg`)?.getAttribute("width")
            );
            expect(widths, "the authored header and unframed body widths").toEqual([
              "123.125px",
              "67.5px",
            ]);
            expect(controls.textContent).toBe("Sort and filter");
            expect(resize.textContent).toBe("Resize");
            expect(text.textContent).toBe("Heading");
            expect(body.textContent).toBe("Body");
            expect(first.style.getPropertyValue("--proof-cell-line")).toBe("567.5px");
            expect(first.querySelector(`.${BOX}, svg`)).toBeNull();
            for (const width of [725.25, 13.125]) {
              read = undefined;
              const cell = project(width);
              await until(
                "the replacement projected row queued its width read",
                () => read !== undefined
              );
              readWidths();
              expect(cell.style.getPropertyValue("--proof-cell-line")).toBe(`${width}px`);
              expect(cell.querySelector(`.${BOX}, svg`)).toBeNull();
              expect(cell.textContent).toBe("Projected words");
            }
            if (host === "editor") {
              expect(header.hasAttribute("style")).toBe(false);
              expect(body.hasAttribute("style")).toBe(false);
              expect(text.querySelectorAll(`.${BOX} > svg`)).toHaveLength(1);
              expect(body.querySelectorAll(`.${BOX} > svg`)).toHaveLength(1);
              expect(text.querySelector("svg")?.getAttribute("width")).toBe("123.125px");
              expect(body.querySelector("svg")?.getAttribute("width")).toBe("67.5px");
            }
            expect(root.querySelector(".proof-cell-line-copy")).toBeNull();
            read = undefined;
            projected.replaceChildren();
            await until(
              "clearing the projection queued the remaining cells",
              () => read !== undefined
            );
            stop();
            expect(read).toBeUndefined();
            let delivered = false;
            const delivery = new MutationObserver(() => {
              delivered = true;
            });
            try {
              delivery.observe(projected, { childList: true });
              project(900);
              await until("the stopped watch's root changed", () => delivered);
              expect(read).toBeUndefined();
            } finally {
              delivery.disconnect();
            }
          } finally {
            stop();
            root.remove();
          }
        }
      );
    });
  });
}

// A table a body's watch observes for its size, taken out of the body while it has no size, as
// in a document kept drawn while hidden, gets no notice of its size: the watch must see it go by
// the change of the body itself, and keep a table that only moved inside the body.
test("a body's watch lets go of a table taken out while it has no size, and keeps one moved", async () => {
  await withDomWindow(async (window) => {
    const observed = new Set<unknown>();
    const unobserved: unknown[] = [];
    /** A size observer that never reports a size, as for a table drawn with none. */
    class SizelessObserver {
      observe(target: unknown): void {
        observed.add(target);
      }
      unobserve(target: unknown): void {
        observed.delete(target);
        unobserved.push(target);
      }
      disconnect(): void {
        observed.clear();
      }
    }
    let frames = 0;
    const globals = {
      Element: window.Element,
      HTMLElement: window.HTMLElement,
      HTMLTableElement: window.HTMLTableElement,
      MutationObserver: window.MutationObserver,
      ResizeObserver: SizelessObserver,
      cancelAnimationFrame: () => {},
      // The read the watch asks a frame for is not this row's: no frame runs.
      requestAnimationFrame: () => ++frames,
    };
    await withGlobals(globals, async () => {
      const root = window.document.createElement("div");
      window.document.body.appendChild(root);
      root.innerHTML =
        "<table><tr><td><p>Taken out</p></td></tr></table><p>Between</p><table><tr><td><p>Moved</p></td></tr></table>";
      const [removed, moved] = Array.from(root.querySelectorAll("table"));
      if (removed === undefined || moved === undefined) throw new Error("expected two tables");
      const stop = drawCellLineWidths(root as unknown as HTMLElement);
      try {
        expect(observed.has(removed), "the first table is observed").toBe(true);
        expect(observed.has(moved), "the second table is observed").toBe(true);
        // Made after the watch's own, so it is told of a change after the watch is (DOM's
        // "notify mutation observers" goes through them in the order they were made).
        let delivered = false;
        const delivery = new window.MutationObserver(() => {
          delivered = true;
        });
        delivery.observe(root, { childList: true, subtree: true });
        root.append(moved);
        removed.remove();
        await until("the body's change reached its observers", () => delivered);
        delivery.disconnect();
        expect(unobserved, "the tables no longer observed").toHaveLength(1);
        expect(unobserved[0], "the table taken out is no longer observed").toBe(removed);
        expect(observed.has(moved), "the table moved inside the body is still observed").toBe(true);
      } finally {
        stop();
      }
    });
  });
});
