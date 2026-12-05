import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { drawFormula } from "./math-dom";

export class MathView implements NodeView {
  static create(
    views: Set<MathView>,
    node: ProseMirrorNode,
    view: EditorView,
    getPos: () => number | undefined
  ): NodeView {
    const math = new MathView(node, view, getPos);
    views.add(math);
    return {
      dom: math.dom,
      contentDOM: math.contentDOM,
      update: (node) => math.update(node),
      ignoreMutation: (mutation) => math.ignoreMutation(mutation),
      stopEvent: (event) => math.stopEvent(event),
      destroy: () => {
        views.delete(math);
        math.destroy();
      },
    };
  }

  readonly dom: HTMLElement;
  readonly contentDOM: HTMLElement;
  private readonly preview: HTMLElement;
  private readonly status: HTMLElement;
  private cancel: (() => void) | undefined;
  private error: string | undefined;
  private ready = false;
  private source: string | undefined;

  constructor(
    private node: ProseMirrorNode,
    private readonly view: EditorView,
    private readonly getPos: () => number | undefined
  ) {
    const document = view.dom.ownerDocument;
    this.dom = document.createElement(node.isInline ? "span" : "div");
    this.dom.dataset.math = node.isInline ? "inline" : "block";
    if (node.attrs.blockId) this.dom.dataset.blockId = node.attrs.blockId;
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

  syncSelection(): void {
    const pos = this.getPos();
    const selection = this.view.state.selection;
    const editing =
      this.view.editable &&
      pos !== undefined &&
      selection.from > pos &&
      selection.to < pos + this.node.nodeSize;
    this.contentDOM.hidden = this.ready && !editing && this.error === undefined;
    this.preview.hidden = !this.ready || editing || this.error !== undefined;
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    if (node.type.name === "code_block" && node.attrs.language !== "math") return false;
    this.node = node;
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
    this.preview.removeEventListener("mousedown", this.enterSource);
  }
}

export const mathViewPlugin = $prose(() => {
  const views = new Set<MathView>();
  const create = (
    node: ProseMirrorNode,
    view: EditorView,
    getPos: () => number | undefined
  ): NodeView => MathView.create(views, node, view, getPos);
  return new Plugin({
    appendTransaction(transactions, oldState, state) {
      const before = oldState.selection.$from;
      if (before.parent.type.name !== "math_inline") return null;
      let pos = before.before();
      for (const tr of transactions) pos = tr.mapping.map(pos);
      const node = state.doc.nodeAt(pos);
      if (node?.type.name !== "math_inline" || node.content.size !== 0) return null;
      if (state.selection.from > pos && state.selection.to < pos + node.nodeSize) return null;
      return state.tr.delete(pos, pos + node.nodeSize);
    },
    props: { nodeViews: { math_inline: create, math_block: create } },
    view: () => ({
      update: () => {
        for (const math of views) math.syncSelection();
      },
    }),
  });
});
