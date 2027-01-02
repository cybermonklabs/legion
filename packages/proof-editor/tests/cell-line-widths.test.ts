import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { drawCellLineWidths } from "../src/cell-line-widths";
import { cellLineWidthsPlugin } from "../src/cell-line-widths-plugin";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";
import { documentTable, placeInCell, TABLE_ACTIONS, TABLE_DOCUMENT } from "./table-actions";

const BOX = "proof-cell-line";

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

function boxes(view: EditorView): number[] {
  const drawn = cellLineWidthsPlugin.plugin().getState(view.state);
  if (!(drawn instanceof DecorationSet)) throw new Error("the cell boxes plugin holds no boxes");
  return drawn
    .find()
    .map((box) => box.from)
    .sort((one, other) => one - other);
}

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

test("a body's watch lets go of a table taken out while it has no size, and keeps one moved", async () => {
  await withDomWindow(async (window) => {
    const observed = new Set<unknown>();
    const unobserved: unknown[] = [];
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

interface BodyRig {
  readonly body: HTMLElement;
  readonly observed: ReadonlySet<Element>;
  readonly columnWidth: (width: string) => void;
  readonly drawFrame: () => void;
  readonly putOnPage: () => void;
  readonly reportSizes: () => void;
  readonly takeOffPage: () => void;
  readonly drawnWidth: () => string;
}

async function withBody(run: (rig: BodyRig) => void | Promise<void>): Promise<void> {
  await withDomWindow(async (window) => {
    const observed = new Set<Element>();
    let resized: ((entries: readonly { readonly target: Element }[]) => void) | undefined;
    class SizeObserver {
      constructor(changed: (entries: readonly { readonly target: Element }[]) => void) {
        resized = changed;
      }
      observe(target: Element): void {
        observed.add(target);
      }
      unobserve(target: Element): void {
        observed.delete(target);
      }
      disconnect(): void {
        observed.clear();
      }
    }
    const frames: (() => void)[] = [];
    let width = "101px";
    const globals = {
      Element: window.Element,
      HTMLElement: window.HTMLElement,
      HTMLTableElement: window.HTMLTableElement,
      MutationObserver: window.MutationObserver,
      ResizeObserver: SizeObserver,
      cancelAnimationFrame: () => {},
      getComputedStyle: () => ({ width }),
      requestAnimationFrame: (callback: () => void) => frames.push(callback),
    };
    await withGlobals(globals, async () => {
      const body = window.document.createElement("div") as unknown as HTMLElement;
      body.innerHTML = "<table><tr><td><p>Heading</p></td></tr></table>";
      const cell = body.querySelector("td");
      if (cell === null) throw new Error("expected a cell");
      cell.getBoundingClientRect = () => ({ width: cell.isConnected ? 41 : 0 }) as DOMRect;
      const reportSizes = (): void => {
        resized?.(Array.from(observed, (target) => ({ target })));
      };
      await run({
        body,
        columnWidth: (next) => {
          width = next;
        },
        drawFrame: () => {
          for (const callback of frames.splice(0)) callback();
        },
        drawnWidth: () => cell.style.getPropertyValue("--proof-cell-line"),
        observed,
        putOnPage: () => {
          (window.document.body as unknown as HTMLElement).append(body);
          reportSizes();
        },
        reportSizes,
        takeOffPage: () => {
          body.remove();
          reportSizes();
        },
      });
    });
  });
}

for (const order of ["before", "after"] as const) {
  test(`a body put on the page ${order} its first frame draws the width of its cells`, async () => {
    await withBody((rig) => {
      const stop = drawCellLineWidths(rig.body);
      try {
        if (order === "before") rig.putOnPage();
        rig.drawFrame();
        rig.reportSizes();
        if (order === "after") rig.putOnPage();
        rig.drawFrame();
        expect(rig.drawnWidth()).toBe("101px");
      } finally {
        stop();
      }
    });
  });
}

test("a body taken off the page and put back draws the width its cells have then", async () => {
  await withBody((rig) => {
    const stop = drawCellLineWidths(rig.body);
    try {
      rig.putOnPage();
      rig.drawFrame();
      expect(rig.drawnWidth()).toBe("101px");
      rig.takeOffPage();
      rig.columnWidth("120px");
      rig.putOnPage();
      rig.drawFrame();
      expect(rig.drawnWidth()).toBe("120px");
    } finally {
      stop();
    }
  });
});

test("resizing a table column does not measure the cell text again", async () => {
  await withBody(async (rig) => {
    const table = rig.body.querySelector("table");
    const paragraph = table?.querySelector("p");
    if (!table || !paragraph) throw new Error("expected a table with text");
    const doc = table.ownerDocument;
    const columns = doc.createElement("colgroup");
    columns.setAttribute("data-markdown-table-colgroup", "");
    table.prepend(columns);
    const stop = drawCellLineWidths(rig.body);
    const change = (edit: () => void): Promise<void> => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const observer = new MutationObserver(() => {
        observer.disconnect();
        resolve();
      });
      observer.observe(table, { childList: true, subtree: true });
      edit();
      return promise;
    };
    try {
      rig.putOnPage();
      rig.drawFrame();
      expect(rig.drawnWidth()).toBe("101px");
      rig.columnWidth("120px");
      await change(() => columns.append(doc.createElement("col")));
      rig.drawFrame();
      expect(rig.drawnWidth(), "a layout-only change keeps the measured text").toBe("101px");
      await change(() => {
        paragraph.textContent = "Longer heading";
      });
      rig.drawFrame();
      expect(rig.drawnWidth(), "editing cell text measures its new width").toBe("120px");
    } finally {
      stop();
    }
  });
});

test("the end of a body's watch lets go of its table that never came onto the page", async () => {
  await withBody((rig) => {
    const table = rig.body.querySelector("table");
    if (table === null) throw new Error("expected a table");
    const other = rig.body.cloneNode(true) as HTMLElement;
    const stopOther = drawCellLineWidths(other);
    try {
      const stop = drawCellLineWidths(rig.body);
      rig.drawFrame();
      expect(rig.observed.has(table), "the table that waits for the page is observed").toBe(true);
      stop();
      expect(rig.observed.has(table), "the table is observed after the end of its watch").toBe(
        false
      );
      expect(rig.observed.size, "the other body's table is still observed").toBe(1);
      rig.putOnPage();
      rig.drawFrame();
      expect(rig.drawnWidth()).toBe("");
    } finally {
      stopOther();
    }
  });
});
