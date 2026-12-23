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

// A body attached a batch at a time fills its table's rows over several frames. Each cell's
// one-line width is its own words', so a batch of rows needs its own cells read, not the table's.
test("a body's table filled in two batches reads each cell once, to the widths the table read whole gets", async () => {
  await withDomWindow(async (window) => {
    /** How many times each cell's words were read, by the copy read in it. */
    const reads = new Map<unknown, number>();
    const frames: FrameRequestCallback[] = [];
    // A copy reads 8 px a character on one line, and each cell has a box, as on a page.
    // happy-dom shares its element classes across windows, and every file of the package runs in
    // one process, so the box is put back for the rows after this one.
    const cellPrototype = window.HTMLTableCellElement.prototype;
    const ownBox = Object.getOwnPropertyDescriptor(cellPrototype, "getBoundingClientRect");
    Object.defineProperty(cellPrototype, "getBoundingClientRect", {
      configurable: true,
      value: () => ({ height: 20, width: 100 }),
    });
    const globals = {
      Element: window.Element,
      HTMLElement: window.HTMLElement,
      HTMLTableElement: window.HTMLTableElement,
      MutationObserver: window.MutationObserver,
      ResizeObserver: class {
        observe(): void {}
        unobserve(): void {}
        disconnect(): void {}
      },
      cancelAnimationFrame: () => {},
      getComputedStyle: (element: Element) => {
        if (!element.classList.contains("proof-cell-line-copy")) {
          return window.getComputedStyle(element as never);
        }
        const cell = element.closest("td, th");
        reads.set(cell, (reads.get(cell) ?? 0) + 1);
        return { width: `${(element.textContent?.length ?? 0) * 8}px` };
      },
      requestAnimationFrame: (callback: FrameRequestCallback) => frames.push(callback),
    };
    /** Runs the frame the watch asked for, which reads every cell waiting. */
    const frame = (): void => {
      for (const callback of frames.splice(0)) callback(0);
    };
    type Box = InstanceType<typeof window.Element>;
    /** Makes `change` under `root` and waits until the root's observers are told of it. */
    const changed = async (root: Box, change: () => void): Promise<void> => {
      // Made after the watch's own, so it is told of a change after the watch is.
      let delivered = false;
      const delivery = new window.MutationObserver(() => {
        delivered = true;
      });
      delivery.observe(root, { childList: true, subtree: true });
      change();
      await until("the change reached the body's observers", () => delivered);
      delivery.disconnect();
    };
    const rows = (from: number, to: number): string =>
      Array.from(
        { length: to - from },
        (_, at) =>
          `<tr><td><p>${from + at}</p></td><td><p>${"x".repeat(1 + from + at)}</p></td></tr>`
      ).join("");
    const widths = (root: Box): string[] =>
      Array.from(root.querySelectorAll("td"), (cell) =>
        (cell as unknown as HTMLElement).style.getPropertyValue("--proof-cell-line")
      );
    try {
      await withGlobals(globals, async () => {
        const sliced = window.document.createElement("div");
        const whole = window.document.createElement("div");
        window.document.body.append(sliced, whole);
        const stops = [
          drawCellLineWidths(sliced as unknown as HTMLElement),
          drawCellLineWidths(whole as unknown as HTMLElement),
        ];
        try {
          await changed(sliced, () => {
            sliced.innerHTML = `<table><tbody>${rows(0, 3)}</tbody></table>`;
          });
          frame();
          const first = Array.from(sliced.querySelectorAll("td"));
          expect(first.map((cell) => reads.get(cell))).toEqual([1, 1, 1, 1, 1, 1]);
          const body = sliced.querySelector("tbody");
          if (body === null) throw new Error("expected the table's body");
          // Rows are parsed in a table of their own: outside one, the parser drops their tags.
          const batch = window.document.createElement("table");
          batch.innerHTML = `<tbody>${rows(3, 6)}</tbody>`;
          await changed(sliced, () => body.append(...batch.querySelectorAll("tr")));
          frame();
          const cells = Array.from(sliced.querySelectorAll("td"));
          expect(cells).toHaveLength(12);
          expect(
            cells.map((cell) => reads.get(cell)),
            "each cell read once, the first batch's not again with the second"
          ).toEqual(Array(12).fill(1));
          await changed(whole, () => {
            whole.innerHTML = `<table><tbody>${rows(0, 6)}</tbody></table>`;
          });
          frame();
          expect(widths(whole)).not.toContain("");
          expect(widths(sliced), "the widths the table read whole gets").toEqual(widths(whole));
        } finally {
          for (const stop of stops) stop();
        }
      });
    } finally {
      if (ownBox === undefined) Reflect.deleteProperty(cellPrototype, "getBoundingClientRect");
      else Object.defineProperty(cellPrototype, "getBoundingClientRect", ownBox);
    }
  });
});
