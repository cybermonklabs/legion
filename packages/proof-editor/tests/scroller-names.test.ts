import { afterEach, expect, mock, test } from "bun:test";
import { undoDepth } from "@milkdown/kit/prose/history";
import { TextSelection } from "@milkdown/kit/prose/state";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import type { MermaidDrawer, MermaidDrawing } from "../src/mermaid-svg";
import {
  type AnchoredBlockHost,
  AnchoredNodeView,
  SchemaBlockView,
} from "../src/typed-block-views";
import { mathBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { formulasDrawn, withMarksEditor } from "./marks-editor";

afterEach(() => {
  mock.restore();
});

const LABELS = {
  code: "Code, scrolls sideways",
  diagram: "Diagram, scrolls sideways",
  formula: "Formula, scrolls sideways",
  table: "Table, scrolls sideways",
} as const;

const TABLE_MD = "| col1 | col2 |\n| --- | --- |\n| val1 | val2 |\n";
const MERMAID_MD = "```mermaid\ngraph LR\n  A --> B\n```\n";
const CODE_MD = "```text\nvery long line of code\n```\n";
const FORMULA_MD = "Words $x_1$ here.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n";

/** A display formula's preview, the box that scrolls sideways (`../src/math-katex.css`). */
const DISPLAY_PREVIEW = '[data-math="block"] > [data-math-preview]';

/** Stubs `scrollWidth` on elements matching `selector` inside the current happy-dom window. */
function setOverflowing(selector: string | null): () => void {
  const proto = window.Element.prototype as unknown as Element;
  const own = Object.getOwnPropertyDescriptor(proto, "scrollWidth");
  Object.defineProperty(proto, "scrollWidth", {
    configurable: true,
    get(this: Element) {
      return selector !== null && this.matches(selector) ? 100 : (own?.get?.call(this) ?? 0);
    },
  });
  return () => {
    if (own === undefined) Reflect.deleteProperty(proto, "scrollWidth");
    else Object.defineProperty(proto, "scrollWidth", own);
  };
}

/** Installs a controllable `ResizeObserver` on the current happy-dom window. */
function installWindowResizeObserver() {
  const observers = new Map<ResizeObserverCallback, Set<Element>>();
  class FakeResizeObserver {
    readonly #targets = new Set<Element>();
    constructor(callback: ResizeObserverCallback) {
      observers.set(callback, this.#targets);
    }
    observe(target: Element): void {
      this.#targets.add(target);
    }
    unobserve(target: Element): void {
      this.#targets.delete(target);
    }
    disconnect(): void {
      this.#targets.clear();
    }
  }
  const win = window as unknown as { ResizeObserver?: typeof ResizeObserver };
  const previous = win.ResizeObserver;
  win.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
  return {
    resize(target: Element): void {
      for (const [callback, targets] of observers) {
        if (targets.has(target)) callback([], {} as ResizeObserver);
      }
    },
    restore(): void {
      if (previous === undefined) delete win.ResizeObserver;
      else win.ResizeObserver = previous;
    },
  };
}

function addTableScrollRule(): () => void {
  const style = document.createElement("style");
  style.textContent = "table { overflow-x: auto; }";
  document.head.append(style);
  return () => style.remove();
}

function diagram(doc: Document): MermaidDrawing {
  const svg = doc.createElementNS("http://www.w3.org/2000/svg", "svg");
  const rect = doc.createElementNS("http://www.w3.org/2000/svg", "rect");
  svg.append(rect);
  return { svg };
}

function flushMicrotasks(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(() => queueMicrotask(resolve));
  return promise;
}

test("an overflowing table gets aria-label via Decoration.node without changing role, tabindex, or undo depth, and drops it when it fits", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(TABLE_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const removeCss = addTableScrollRule();
    let restoreOverflow = setOverflowing("table");
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    try {
      const depthBefore = undoDepth(view.state);
      await flushMicrotasks();
      const table = view.dom.querySelector("table");
      if (table === null) throw new Error("editor drew no table");
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);
      expect(table.getAttribute("role")).toBeNull();
      expect(table.getAttribute("tabindex")).toBeNull();
      expect(undoDepth(view.state), "the name took an undo step").toBe(depthBefore);
      const beforeText = view.state.doc.textContent;

      // Once the table fits again, a document update drops the decoration cleanly.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      view.dispatch(view.state.tr.insertText("x", 4));
      const depthAfterEdit = undoDepth(view.state);
      await flushMicrotasks();
      expect(view.state.doc.textContent).not.toBe(beforeText);
      expect(table.getAttribute("aria-label")).toBeNull();
      expect(undoDepth(view.state), "dropping the name took an undo step").toBe(depthAfterEdit);
    } finally {
      await handle.destroy();
      restoreOverflow();
      removeCss();
    }
  });
});

test("table overflow re-measures on ResizeObserver without a document edit", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(TABLE_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const removeCss = addTableScrollRule();
    const resize = installWindowResizeObserver();
    let restoreOverflow = setOverflowing(null);
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      await flushMicrotasks();
      const table = handle.view.dom.querySelector("table");
      if (table === null) throw new Error("editor drew no table");
      expect(table.getAttribute("aria-label")).toBeNull();

      // Viewport narrows: table starts overflowing and ResizeObserver triggers naming.
      restoreOverflow();
      restoreOverflow = setOverflowing("table");
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);

      // Viewport widens: table fits again and ResizeObserver drops the name.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBeNull();
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
      removeCss();
    }
  });
});

// Dispatch's reading pane frames the block a thread is anchored to (`installTypedBlocks`): the
// frame is the root of the block's DOM, where a node decoration's attributes land, and the table
// is the box that scrolls.
test("a table a node view frames takes its name on the table itself, never on the frame or its slot, and drops it once it fits, with no edit and no redraw", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown(TABLE_MD);
  const tableId = String(doc.child(0).attrs.blockId);
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const removeCss = addTableScrollRule();
    const resize = installWindowResizeObserver();
    let restoreOverflow = setOverflowing("table");
    let published = 0;
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      beforeBuild: (view) => {
        view.setProps({
          nodeViews: {
            ...view.props.nodeViews,
            table: (node, editorView, _getPos, decorations) => {
              const document = editorView.dom.ownerDocument;
              return new AnchoredNodeView(
                node,
                new SchemaBlockView(node, document),
                document,
                tableId,
                new Map<number, AnchoredBlockHost>(),
                () => {
                  published += 1;
                },
                decorations
              );
            },
          },
        });
      },
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    try {
      await flushMicrotasks();
      const frame = view.dom.querySelector<HTMLElement>("[data-dispatch-thread-anchor]");
      const table = frame?.querySelector("table");
      const slot = frame?.querySelector("[data-dispatch-thread-slot]");
      if (!frame || !table || !slot) throw new Error("the editor drew no framed table");
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);
      expect(table.getAttribute("role")).toBeNull();
      expect(table.getAttribute("tabindex")).toBeNull();
      expect(frame.getAttribute("aria-label")).toBeNull();
      expect(slot.getAttribute("aria-label")).toBeNull();

      const docBefore = view.state.doc;
      const depthBefore = undoDepth(view.state);
      const publishedBefore = published;
      const updates: Uint8Array[] = [];
      const onUpdate = (update: Uint8Array): void => {
        updates.push(update);
      };
      ydoc.on("update", onUpdate);

      // The column widens: the table fits and loses its name.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBeNull();

      // The column narrows again: the table takes its name back, still on the table alone.
      restoreOverflow();
      restoreOverflow = setOverflowing("table");
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);
      expect(frame.getAttribute("aria-label")).toBeNull();
      expect(slot.getAttribute("aria-label")).toBeNull();

      // Neither change edited the document, its undo history or the shared document, and neither
      // drew the block again: no frame published a slot again, and the frame holds the same table.
      ydoc.off("update", onUpdate);
      expect(view.state.doc.eq(docBefore)).toBe(true);
      expect(undoDepth(view.state)).toBe(depthBefore);
      expect(updates).toEqual([]);
      expect(published).toBe(publishedBefore);
      expect(view.dom.querySelector("table")).toBe(table);
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
      removeCss();
    }
  });
});

test("without scrollerLabels an overflowing table stays unnamed", async () => {
  await withMarksEditor(TABLE_MD, async ({ view }) => {
    const removeCss = addTableScrollRule();
    const restoreOverflow = setOverflowing("table");
    try {
      await flushMicrotasks();
      const table = view.dom.querySelector("table");
      expect(table?.getAttribute("aria-label")).toBeNull();
    } finally {
      restoreOverflow();
      removeCss();
    }
  });
});

test("an overflowing Mermaid preview takes role region and diagram label while visible and overflowing, and drops both when hidden or fitting", async () => {
  let answer: ((drawing: MermaidDrawing) => void) | undefined;
  const drawMermaid: MermaidDrawer = (_source, draw) => {
    answer = draw;
    return () => {};
  };
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(MERMAID_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    // A drawing's preview is measured by the observer's first callback after it observes the
    // drawing's svg, which a browser makes and this window's own observer never does.
    const resize = installWindowResizeObserver();
    let restoreOverflow = setOverflowing(".proof-mermaid-preview");
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      drawMermaid,
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    /** The drawing's svg, as the observer's first callback after it observes it reports it. */
    const drawn = (preview: HTMLElement): void => {
      const svg = preview.shadowRoot?.querySelector("svg");
      if (svg == null) throw new Error("the preview drew no svg");
      resize.resize(svg);
    };
    try {
      const preview = view.dom.querySelector<HTMLElement>(".proof-mermaid-preview");
      if (preview === null) throw new Error("mermaid preview missing");
      // Hidden before drawing arrives: no role or label.
      expect(preview.hidden).toBe(true);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();

      // Drawing arrives while overflowing: gets region + diagram label, no tabindex.
      answer?.(diagram(view.dom.ownerDocument));
      expect(preview.hidden).toBe(false);
      drawn(preview);
      expect(preview.getAttribute("aria-label")).toBe(LABELS.diagram);
      expect(preview.getAttribute("role")).toBe("region");
      expect(preview.getAttribute("tabindex")).toBeNull();

      // Refusal hides preview: clears label and role.
      answer?.({ error: "syntax error" });
      expect(preview.hidden).toBe(true);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();

      // Drawing arrives while fitting: stays unnamed.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      answer?.(diagram(view.dom.ownerDocument));
      expect(preview.hidden).toBe(false);
      drawn(preview);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
    }
  });
});

test("an editor code block pre stays unnamed while fitting and takes region + code label if it overflows", async () => {
  await withMarksEditor(
    CODE_MD,
    async ({ view }) => {
      const pre = view.dom.querySelector<HTMLElement>("pre.proof-code-block-pre");
      if (pre === null) throw new Error("code block pre missing");
      expect(pre.getAttribute("aria-label")).toBeNull();
      expect(pre.getAttribute("role")).toBeNull();

      const restoreOverflow = setOverflowing("pre.proof-code-block-pre");
      try {
        view.dispatch(view.state.tr.insertText(" more", view.state.doc.content.size - 1));
        // The view measures the block once ProseMirror has written the longer line into it.
        await flushMicrotasks();
        expect(pre.getAttribute("aria-label")).toBe(LABELS.code);
        expect(pre.getAttribute("role")).toBe("region");
        expect(pre.getAttribute("tabindex")).toBeNull();
      } finally {
        restoreOverflow();
      }
    },
    { scrollerLabels: LABELS }
  );
});

test("a wide display formula's preview takes role region and the formula label only while it shows and overflows, and drops both once it fits", async () => {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: mathBlockSchema });
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(FORMULA_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const resize = installWindowResizeObserver();
    // Every formula's preview runs past its box, an inline one's too.
    let restoreOverflow = setOverflowing("[data-math-preview]");
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      blockSchema: mathBlockSchema,
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    const caretAt = (pos: number): void => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
    };
    try {
      // A stored `math` fence, which the code-block view hands to the formula view.
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          view.state.doc.content.size,
          schema.nodes.code_block.create({ language: "math" }, schema.text("\\int_0^1 x^2\\,dx"))
        )
      );
      caretAt(1);
      await formulasDrawn();
      const previews = [...view.dom.querySelectorAll<HTMLElement>(DISPLAY_PREVIEW)];
      expect(previews).toHaveLength(2);
      const names = () =>
        previews.map((preview) => ({
          label: preview.getAttribute("aria-label"),
          role: preview.getAttribute("role"),
          tabIndex: preview.getAttribute("tabindex"),
        }));
      const named = { label: LABELS.formula, role: "region", tabIndex: null };
      const unnamed = { label: null, role: null, tabIndex: null };
      expect(previews.map((preview) => preview.hidden)).toEqual([false, false]);
      expect(names()).toEqual([named, named]);

      // An inline formula's preview clips its pieces and never scrolls: it stays unnamed.
      const inline = view.dom.querySelector<HTMLElement>(
        '[data-math="inline"] > [data-math-preview]'
      );
      if (inline === null) throw new Error("the editor drew no inline formula");
      expect(inline.hidden).toBe(false);
      expect(inline.getAttribute("aria-label")).toBeNull();
      expect(inline.getAttribute("role")).toBeNull();

      // The caret in the display formula's source shows the source in place of the preview,
      // which carries no name while hidden, and takes it again once the caret leaves.
      let display = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "math_block") display = pos;
      });
      caretAt(display + 1);
      expect(previews[0]?.hidden).toBe(true);
      expect(names()).toEqual([unnamed, named]);
      caretAt(1);
      expect(previews[0]?.hidden).toBe(false);
      expect(names()).toEqual([named, named]);

      // The column widens and both formulas fit: the resize drops both names.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      for (const preview of previews) resize.resize(preview);
      expect(names()).toEqual([unnamed, unnamed]);

      // An edit makes the display formula wider than its box with no resize: its redraw is
      // measured once it settles.
      restoreOverflow();
      restoreOverflow = setOverflowing(DISPLAY_PREVIEW);
      view.dispatch(view.state.tr.insertText("+b_i", display + 1));
      await formulasDrawn();
      expect(previews[0]?.hidden).toBe(false);
      expect(names()[0]).toEqual(named);
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
    }
  });
});

test("without a formula label an overflowing display formula's preview stays unnamed", async () => {
  await withMarksEditor(
    FORMULA_MD,
    async ({ view }) => {
      const restoreOverflow = setOverflowing(DISPLAY_PREVIEW);
      try {
        await formulasDrawn();
        const preview = view.dom.querySelector<HTMLElement>(DISPLAY_PREVIEW);
        if (preview === null) throw new Error("the editor drew no display formula");
        expect(preview.hidden).toBe(false);
        expect(preview.getAttribute("aria-label")).toBeNull();
        expect(preview.getAttribute("role")).toBeNull();
      } finally {
        restoreOverflow();
      }
    },
    {
      blockSchema: mathBlockSchema,
      scrollerLabels: { code: LABELS.code, diagram: LABELS.diagram, table: LABELS.table },
    }
  );
});
