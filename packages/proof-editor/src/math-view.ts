import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type {
  EditorView,
  NodeView,
  NodeViewConstructor,
  ViewMutationRecord,
} from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { BLOCK_ID_DOM_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { emptyInlineFormula } from "./math";
import { drawFormula } from "./math-dom";
import { resizeObserverOf, type ScrollerLabels, syncScrollBoxName } from "./scroller-names";

class MathView implements NodeView {
  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement;
  private readonly preview: HTMLElement;
  private readonly status: HTMLElement;
  private cancel: (() => void) | undefined;
  private error: string | undefined;
  private ready = false;
  private source: string | undefined;
  /** The host's name for this formula's preview while it overflows: a display formula's alone,
   *  since only its preview scrolls sideways (`./math-katex.css`). */
  private readonly scrollerLabel: string | undefined;
  private readonly sizes: ResizeObserver | undefined;

  constructor(
    private node: ProseMirrorNode,
    private readonly view: EditorView,
    private readonly getPos: () => number | undefined,
    scrollerLabels: ScrollerLabels | undefined
  ) {
    const document = view.dom.ownerDocument;
    this.dom = document.createElement(node.isInline ? "span" : "div");
    this.dom.dataset.math = node.isInline ? "inline" : "block";
    this.contentDOM = document.createElement("span");
    this.contentDOM.dataset.mathSource = "";
    this.contentDOM.style.whiteSpace = "pre-wrap";
    this.preview = document.createElement("span");
    this.preview.dataset.mathPreview = "";
    this.preview.contentEditable = "false";
    this.status = document.createElement("span");
    this.status.dataset.mathError = "";
    this.status.contentEditable = "false";
    this.status.setAttribute("role", "status");
    this.dom.append(this.contentDOM, this.preview, this.status);
    this.preview.addEventListener("mousedown", this.enterSource);
    this.scrollerLabel = node.isInline ? undefined : scrollerLabels?.formula;
    if (this.scrollerLabel !== undefined && this.scrollerLabel !== "") {
      const ResizeObs = resizeObserverOf(view);
      if (ResizeObs !== undefined) {
        this.sizes = new ResizeObs(() => this.syncName());
        this.sizes.observe(this.dom);
        this.sizes.observe(this.preview);
      }
    }
    this.update(node);
  }

  private readonly enterSource = (event: MouseEvent): void => {
    if (!this.view.editable) return;
    const pos = this.getPos();
    if (pos === undefined) return;
    event.preventDefault();
    this.view.dispatch(
      this.view.state.tr.setSelection(TextSelection.create(this.view.state.doc, pos + 1))
    );
    this.view.focus();
  };

  private syncName(): void {
    syncScrollBoxName(this.preview, this.scrollerLabel, !this.preview.hidden);
  }

  syncSelection(): void {
    const pos = this.getPos();
    const selection = this.view.state.selection;
    const editing =
      this.view.editable &&
      pos !== undefined &&
      selection.from > pos &&
      selection.to < pos + this.node.nodeSize;
    this.contentDOM.hidden = this.ready && !editing && this.error === undefined;
    const hidden = !this.ready || editing || this.error !== undefined;
    if (this.preview.hidden === hidden) return;
    this.preview.hidden = hidden;
    // The preview carries its name only while it shows. A redraw hides it until the drawing
    // settles, so this also measures each new drawing.
    this.syncName();
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    if (node.type.name === "code_block" && node.attrs.language !== "math") return false;
    this.node = node;
    // The block's id, which `focusBlock` and a block link find a display formula by, follows
    // every update, one that changes nothing else among them; an inline formula has none.
    const blockId = blockIdOf(node);
    if (this.dom.getAttribute(BLOCK_ID_DOM_ATTR) !== blockId) {
      if (blockId === null) this.dom.removeAttribute(BLOCK_ID_DOM_ATTR);
      else this.dom.setAttribute(BLOCK_ID_DOM_ATTR, blockId);
    }
    if (node.textContent !== this.source) {
      this.source = node.textContent;
      this.cancel?.();
      this.ready = false;
      this.error = undefined;
      this.status.textContent = "";
      this.cancel = drawFormula(this.preview, this.source, !node.isInline, (error) => {
        this.ready = true;
        this.error = error;
        this.status.textContent = error ?? "";
        this.dom.dataset.mathState = error === undefined ? "ready" : "error";
        this.syncSelection();
      });
    }
    this.syncSelection();
    return true;
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (mutation.type === "selection") return false;
    if (mutation.type === "attributes" && mutation.target === this.contentDOM) return true;
    return !this.contentDOM.contains(mutation.target);
  }

  stopEvent(event: Event): boolean {
    return event.target instanceof Node && this.preview.contains(event.target);
  }

  destroy(): void {
    this.cancel?.();
    this.sizes?.disconnect();
    this.preview.removeEventListener("mousedown", this.enterSource);
  }
}

/**
 * Each editor's formula views, which that editor's `mathViewPlugin` shows or hides after each of
 * its updates. Keyed by the editor's view, so two editors on one page never sync each other's
 * formulas.
 */
const editorFormulas = new WeakMap<EditorView, Set<MathView>>();

/**
 * A formula's node view, held in its editor's formulas until ProseMirror destroys it: the view of
 * a math node, and of a stored `math` code fence where the editor may create math. A display
 * formula's preview carries `role="region"` and `scrollerLabels.formula` while it overflows.
 */
export function mathNodeView(
  node: ProseMirrorNode,
  view: EditorView,
  getPos: () => number | undefined,
  scrollerLabels: ScrollerLabels | undefined
): NodeView {
  let formulas = editorFormulas.get(view);
  if (formulas === undefined) {
    formulas = new Set();
    editorFormulas.set(view, formulas);
  }
  const math = new MathView(node, view, getPos, scrollerLabels);
  formulas.add(math);
  return {
    dom: math.dom,
    contentDOM: math.contentDOM,
    update: (node) => math.update(node),
    ignoreMutation: (mutation) => math.ignoreMutation(mutation),
    stopEvent: (event) => math.stopEvent(event),
    destroy: () => {
      formulas.delete(math);
      math.destroy();
    },
  };
}

/** Removes the inline formula the caret has just left with an empty canonical source. */
function removeLeftEmptyFormula(
  transactions: readonly Transaction[],
  oldState: EditorState,
  state: EditorState
): Transaction | null {
  const before = oldState.selection.$from;
  if (before.parent.type.name !== "math_inline") return null;
  let pos = before.before();
  for (const tr of transactions) pos = tr.mapping.map(pos);
  const node = state.doc.nodeAt(pos);
  if (node === null || !emptyInlineFormula(node)) return null;
  if (state.selection.from > pos && state.selection.to < pos + node.nodeSize) return null;
  return state.tr.delete(pos, pos + node.nodeSize);
}

/**
 * Moves an end of a range that lies in an inline formula's source, while the range reaches past
 * the formula, to one of the formula's edges, so that a mark the range takes covers the whole
 * formula and never part of its source. Chrome starts a range from a formula's left edge inside
 * the formula's own element, which reads as the source's start; a Shift key with an arrow that
 * passes over the drawing, and a pointer over the drawing, end the range in the hidden source.
 *
 * The anchor does not move under Shift and a key, so an anchor read in the source keeps the
 * formula's edge it stood at; any other anchor there goes to the edge away from the head, so the
 * range holds the whole formula. A head the pointer put in the source goes to the edge away from
 * the anchor, so the range holds the formula while the pointer is over its drawing. Any other
 * head there stops at the edge it came to, or, moving on from one edge, at the other: the
 * formula is one step for the head, as for the caret.
 */
function holdWholeFormulas(
  transactions: readonly Transaction[],
  oldState: EditorState,
  state: EditorState
): Transaction | null {
  const selection = state.selection;
  if (!(selection instanceof TextSelection) || selection.empty) return null;
  let oldAnchor = oldState.selection.anchor;
  let oldHead = oldState.selection.head;
  let pointer = false;
  for (const tr of transactions) {
    oldAnchor = tr.mapping.map(oldAnchor);
    oldHead = tr.mapping.map(oldHead);
    // ProseMirror marks a selection it read from the DOM after a pointer moved it.
    pointer ||= tr.getMeta("pointer") === true;
  }
  const { $anchor, $head } = selection;
  let anchor = $anchor.pos;
  if ($anchor.parent.type.name === "math_inline") {
    const start = $anchor.before();
    const end = $anchor.after();
    if (oldAnchor === start || oldAnchor === end) anchor = oldAnchor;
    else if ($head.pos <= start || $head.pos >= end) anchor = $head.pos > anchor ? start : end;
  }
  let head = $head.pos;
  if ($head.parent.type.name === "math_inline") {
    const start = $head.before();
    const end = $head.after();
    if (anchor <= start || anchor >= end) {
      if (pointer || (oldHead > start && oldHead < end)) head = anchor <= start ? end : start;
      else if (oldHead < start || oldHead === end) head = start;
      else head = end;
    }
  }
  if (anchor === $anchor.pos && head === $head.pos) return null;
  return state.tr.setSelection(TextSelection.create(state.doc, anchor, head));
}

/** The live editor's formula views and the keys and transactions that keep each formula whole;
 *  `scrollerLabels.formula` names a display formula's preview while it overflows. */
export function mathViewPlugin(scrollerLabels: ScrollerLabels | undefined) {
  const formulaView: NodeViewConstructor = (node, view, getPos) =>
    mathNodeView(node, view, getPos, scrollerLabels);
  return $prose(() => {
    return new Plugin({
      // ProseMirror runs this again after a transaction it returns, so each runs in turn.
      appendTransaction: (transactions, oldState, state) =>
        removeLeftEmptyFormula(transactions, oldState, state) ??
        holdWholeFormulas(transactions, oldState, state),
      props: {
        // Each edge of an inline formula is one caret stop. From beside the formula an arrow key
        // enters its source, as a click on its drawing does. From an end of the source, an arrow
        // key toward that end, Backspace at the start or Delete at the end leaves to that edge and
        // deletes nothing. The browser's own motion passes over the hidden source and skips the
        // place beside the formula, and its own deletion there reaches past the formula's edge.
        handleKeyDown(view, event) {
          const arrow = event.key === "ArrowLeft" || event.key === "ArrowRight";
          if (
            (!arrow && event.key !== "Backspace" && event.key !== "Delete") ||
            event.shiftKey ||
            event.altKey ||
            event.ctrlKey ||
            event.metaKey ||
            !view.editable
          )
            return false;
          const selection = view.state.selection;
          const $cursor = selection instanceof TextSelection ? selection.$cursor : null;
          if (!$cursor) return false;
          // Backspace and Delete go by the text's order; an arrow key goes by the screen's.
          const forward = arrow
            ? (event.key === "ArrowRight") !==
              (view.dom.ownerDocument.defaultView?.getComputedStyle(view.dom).direction === "rtl")
            : event.key === "Delete";
          let target: number | undefined;
          if ($cursor.parent.type.name === "math_inline") {
            if ($cursor.parentOffset === (forward ? $cursor.parent.content.size : 0))
              target = forward ? $cursor.after() : $cursor.before();
          } else if (
            arrow &&
            (forward ? $cursor.nodeAfter : $cursor.nodeBefore)?.type.name === "math_inline"
          ) {
            target = forward ? $cursor.pos + 1 : $cursor.pos - 1;
          }
          if (target === undefined) return false;
          view.dispatch(
            view.state.tr
              .setSelection(TextSelection.create(view.state.doc, target))
              // ProseMirror's own transaction flag shows the caret the reader just moved, not the page's place.
              .scrollIntoView()
          );
          return true;
        },
        // Chrome types a character at the start of a formula's source into the text before the
        // formula, a place that looks the same: put it where the caret is.
        handleTextInput(view, from, to, text) {
          const selection = view.state.selection;
          const $cursor = selection instanceof TextSelection ? selection.$cursor : null;
          if (
            view.composing ||
            $cursor?.parent.type.name !== "math_inline" ||
            $cursor.parentOffset !== 0 ||
            from !== $cursor.pos - 1 ||
            to !== from
          )
            return false;
          view.dispatch(
            // The same transaction flag, on the character the reader just typed.
            view.state.tr.insert($cursor.pos, view.state.schema.text(text)).scrollIntoView()
          );
          return true;
        },
        nodeViews: {
          math_inline: formulaView,
          math_block: formulaView,
        },
      },
      // The one pass that shows or hides this editor's formulas, its code-block view's among them.
      view: (editorView) => ({
        update: () => {
          for (const math of editorFormulas.get(editorView) ?? []) math.syncSelection();
        },
      }),
    });
  });
}
