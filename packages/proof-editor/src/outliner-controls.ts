import { blockServiceInstance } from "@milkdown/kit/plugin/block";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { AddMarkStep, RemoveMarkStep, ReplaceStep } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { foldRange, outlineFoldsKey, toggleFold } from "./outliner-folds";
import {
  isOutlineContainer,
  itemAt,
  moveOutlineRange,
  type OutlineNode,
  outlineNodes,
} from "./outliner-structure";
import { dispatchAsOwnUndoStep } from "./shared-undo";

interface DragRange {
  from: number;
  to: number;
  cancelled?: boolean;
}
interface ControlsState {
  decorations: DecorationSet;
  drag: DragRange | null;
}
const controlsKey = new PluginKey<ControlsState>("outline-controls");

/** Ordinary text edits only map existing widgets. They do not scan or redraw the document. */
function inlineEdit(tr: Transaction): boolean {
  return tr.steps.every((step, index) => {
    if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) return true;
    if (!(step instanceof ReplaceStep)) return false;
    const $from = tr.docs[index].resolve(step.from);
    const $to = tr.docs[index].resolve(step.to);
    return (
      $from.sameParent($to) &&
      $from.parent.isTextblock &&
      step.slice.content.content.every((node) => node.isInline)
    );
  });
}

function pointNode(view: EditorView, event: DragEvent, listItem: boolean): OutlineNode | undefined {
  const rect = view.dom.getBoundingClientRect();
  const left = Math.max(rect.left + 1, Math.min(rect.right - 1, event.clientX));
  // Native drag events can still target the block the pointer just left.
  // Hit-test the current coordinates instead of that target or the text selection.
  const target = view.root.elementFromPoint(left, event.clientY)?.closest("p,h1,h2,h3,h4,h5,h6");
  let pos: number | undefined;
  if (target && view.dom.contains(target)) pos = view.posAtDOM(target, 0);
  else {
    const hit = view.posAtCoords({ left, top: event.clientY });
    if (hit) {
      const inside = hit.inside >= 0 ? view.state.doc.nodeAt(hit.inside) : null;
      pos = inside?.isTextblock ? hit.inside + 1 : hit.pos;
    }
  }
  if (pos === undefined) return undefined;
  const $pos = view.state.doc.resolve(pos);
  if (listItem) {
    const item = itemAt($pos);
    if (item) return item;
  }
  for (let depth = 1; depth < $pos.depth; depth++) {
    if (!isOutlineContainer($pos.node(depth)) && $pos.node(depth).type.name !== "list_item") {
      return undefined;
    }
  }
  if ($pos.parent.type.name === "paragraph" || $pos.parent.type.name === "heading") {
    return { node: $pos.parent, pos: $pos.before() };
  }
  return undefined;
}

/** Milkdown supplies root drag serialization. Its private active node cannot select nested
 * items through the public API, so those handles supply their own NodeSelection and slice.
 * Both paths use the same structural drop command and never use the browser's text drop. */
export const outlinerControlsPlugin = $prose((ctx) => {
  const service = ctx.get(blockServiceInstance.key);
  let active: { node: Node; pos: number } | undefined;
  const widgetCleanups = new WeakMap<globalThis.Node, () => void>();

  function controls(doc: Node, folded: ReadonlySet<number>): DecorationSet {
    const result: Decoration[] = [];
    for (const { node, pos } of outlineNodes(doc)) {
      const item = node.type.name === "list_item";
      const at = item ? pos + 2 : pos + 1;
      const canFold = (item || node.type.name === "heading") && foldRange(doc, pos) !== undefined;
      const closed = folded.has(pos);
      result.push(
        Decoration.widget(
          at,
          (view, getPos) => {
            const wrapper = document.createElement("span");
            wrapper.className = "proof-outline-controls";
            wrapper.contentEditable = "false";
            const drag = document.createElement("button");
            drag.type = "button";
            drag.className = "proof-outline-drag";
            drag.setAttribute("aria-label", "Move block");
            drag.setAttribute("data-outline-drag", "");
            drag.draggable = true;
            drag.addEventListener("pointermove", (event) => service.mousemoveCallback(view, event));
            // The widget's mapped position is current even after a collaborator edits above it.
            const position = () => {
              const current = getPos();
              return current === undefined ? undefined : current - (item ? 2 : 1);
            };
            let native = false;
            drag.addEventListener("mousedown", (event) => {
              const current = position();
              if (view.isDestroyed || !view.editable || current === undefined) {
                event.preventDefault();
                event.stopImmediatePropagation();
                return;
              }
              native = active?.pos === current && active.node === view.state.doc.nodeAt(current);
              if (!native) {
                event.stopImmediatePropagation();
                view.dispatch(
                  view.state.tr
                    .setSelection(NodeSelection.create(view.state.doc, current))
                    .setMeta("addToHistory", false)
                );
                view.focus();
              }
            });
            drag.addEventListener("dragstart", (event) => {
              const current = position();
              const currentNode = current === undefined ? null : view.state.doc.nodeAt(current);
              if (
                view.isDestroyed ||
                !view.editable ||
                current === undefined ||
                !currentNode ||
                !event.dataTransfer
              ) {
                event.preventDefault();
                event.stopImmediatePropagation();
                return;
              }
              view.dispatch(
                view.state.tr
                  .setMeta(controlsKey, {
                    from: current,
                    to: current + currentNode.nodeSize,
                  })
                  .setMeta("addToHistory", false)
              );
              if (native) return;
              event.stopImmediatePropagation();
              const selection = NodeSelection.create(view.state.doc, current);
              const slice = selection.content();
              const serialized = view.serializeForClipboard(slice);
              event.dataTransfer.setData("text/html", serialized.dom.innerHTML);
              event.dataTransfer.setData("text/plain", serialized.text);
              event.dataTransfer.effectAllowed = "move";
              const dom = view.nodeDOM(current);
              if (dom instanceof HTMLElement) event.dataTransfer.setDragImage(dom, 0, 0);
              view.dragging = { slice, move: true };
            });
            drag.addEventListener("dragend", () => {
              view.dragging = null;
              if (!view.isDestroyed)
                view.dispatch(
                  view.state.tr.setMeta(controlsKey, null).setMeta("addToHistory", false)
                );
            });
            service.addEvent(drag);
            widgetCleanups.set(wrapper, () => service.removeEvent(drag));
            // A keyboard user uses the platform move shortcut while this handle has focus.
            drag.addEventListener("keydown", (event) => {
              const current = position();
              if (view.isDestroyed || !view.editable || current === undefined) return;
              const mac = navigator.userAgent.includes("Mac");
              const modifier = mac
                ? event.metaKey && !event.altKey
                : event.altKey && !event.metaKey;
              if (
                !event.shiftKey ||
                !modifier ||
                event.ctrlKey ||
                event.isComposing ||
                (event.key !== "ArrowUp" && event.key !== "ArrowDown")
              )
                return;
              event.preventDefault();
              const $current = view.state.doc.resolve(current);
              const currentNode = view.state.doc.nodeAt(current);
              if (!currentNode) return;
              const end = current + currentNode.nodeSize;
              const before = event.key === "ArrowUp";
              const neighbour = before
                ? $current.nodeBefore
                : view.state.doc.resolve(end).nodeAfter;
              if (!neighbour) return;
              const destination = before ? current - neighbour.nodeSize : end + neighbour.nodeSize;
              const tr = view.state.tr;
              if (moveOutlineRange(tr, current, end, destination)) {
                dispatchAsOwnUndoStep(view, tr);
                view.focus();
              }
            });
            wrapper.append(drag);
            if (canFold) {
              const fold = document.createElement("button");
              fold.type = "button";
              fold.className = "proof-outline-fold";
              fold.setAttribute("aria-label", closed ? "Unfold block" : "Fold block");
              fold.setAttribute("aria-expanded", String(!closed));
              fold.addEventListener("mousedown", (event) => event.preventDefault());
              fold.addEventListener("click", () => {
                const current = position();
                if (current !== undefined) toggleFold(view, current);
              });
              wrapper.append(fold);
            }
            return wrapper;
          },
          {
            side: -1,
            key: `outline-${node.attrs.blockId ?? pos}-${canFold}-${closed}`,
            stopEvent: () => true,
            destroy(dom) {
              widgetCleanups.get(dom)?.();
            },
          }
        )
      );
    }
    return DecorationSet.create(doc, result);
  }

  let line: HTMLElement | undefined;
  function hideLine(): void {
    if (line) line.hidden = true;
  }
  function destination(view: EditorView, event: DragEvent): number | undefined {
    const source = controlsKey.getState(view.state)?.drag;
    if (!view.editable || !source || source.cancelled) return undefined;
    const listItem = view.state.doc.nodeAt(source.from)?.type.name === "list_item";
    const target = pointNode(view, event, listItem);
    if (!target) return undefined;
    const dom = view.nodeDOM(target.pos);
    if (!(dom instanceof HTMLElement)) return undefined;
    const rect = dom.getBoundingClientRect();
    const first = target.node.type.name === "list_item" ? dom.querySelector("p") : dom;
    const head = first?.getBoundingClientRect() ?? rect;
    const after = event.clientY >= head.top + head.height / 2;
    const pos = after ? target.pos + target.node.nodeSize : target.pos;
    // Validation and the displayed line use precisely the transaction the drop will use.
    if (!moveOutlineRange(view.state.tr, source.from, source.to, pos)) return undefined;
    if (line) {
      line.hidden = false;
      line.style.top = `${after ? rect.bottom : rect.top}px`;
      line.style.left = `${rect.left}px`;
      line.style.width = `${rect.width}px`;
    }
    return pos;
  }

  function dragOver(view: EditorView, event: DragEvent): boolean {
    if (!controlsKey.getState(view.state)?.drag) return false;
    event.preventDefault();
    if (destination(view, event) === undefined) hideLine();
    else if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
    return true;
  }

  return new Plugin<ControlsState>({
    key: controlsKey,
    state: {
      init: (_, state) => ({ decorations: controls(state.doc, new Set()), drag: null }),
      apply(tr, previous, oldState, state) {
        const change = tr.getMeta(controlsKey) as DragRange | null | undefined;
        let drag = change === undefined ? previous.drag : change;
        if (drag && !drag.cancelled && tr.docChanged) {
          const from = tr.mapping.mapResult(drag.from, 1);
          const to = tr.mapping.mapResult(drag.to, -1);
          drag =
            from.deletedAcross || to.deletedAcross
              ? { ...drag, cancelled: true }
              : { from: from.pos, to: to.pos };
        }
        const revealed =
          (outlineFoldsKey.getState(oldState)?.folded.size ?? 0) >
          (outlineFoldsKey.getState(state)?.folded.size ?? 0);
        const rebuild =
          revealed ||
          tr.getMeta(outlineFoldsKey) !== undefined ||
          (tr.docChanged && !inlineEdit(tr));
        if (!tr.docChanged && change === undefined && !rebuild) return previous;
        return {
          drag,
          decorations: rebuild
            ? controls(state.doc, outlineFoldsKey.getState(state)?.folded ?? new Set())
            : previous.decorations.map(tr.mapping, tr.doc),
        };
      },
    },
    props: {
      attributes: (state) => ({
        "data-outline-dragging": controlsKey.getState(state)?.drag ? "true" : "false",
      }),
      decorations: (state) => controlsKey.getState(state)?.decorations,
      handleDOMEvents: {
        dragenter: dragOver,
        dragover: dragOver,
        drop(view, event) {
          const source = controlsKey.getState(view.state)?.drag;
          if (!source) return false;
          event.preventDefault();
          const at = destination(view, event);
          hideLine();
          view.dragging = null;
          const tr = view.state.tr.setMeta(controlsKey, null);
          if (
            view.editable &&
            at !== undefined &&
            moveOutlineRange(tr, source.from, source.to, at)
          ) {
            dispatchAsOwnUndoStep(view, tr.scrollIntoView());
            view.focus();
          } else view.dispatch(tr.setMeta("addToHistory", false));
          return true;
        },
        dragleave(view, event) {
          // relatedTarget can be null when a native drag crosses blocks in this editor.
          const target =
            event.relatedTarget instanceof globalThis.Node
              ? event.relatedTarget
              : view.root.elementFromPoint(event.clientX, event.clientY);
          if (!view.dom.contains(target)) hideLine();
          return false;
        },
      },
    },
    view(view) {
      active = undefined;
      service.bind(ctx, (message) => {
        active =
          message.type === "show"
            ? { node: message.active.node, pos: message.active.$pos.pos }
            : undefined;
      });
      // Milkdown reconfigures plugin views when collaboration adopts a progressive build.
      // The editor DOM and its existing widgets stay in place through that reconfiguration.
      for (const handle of view.dom.querySelectorAll<HTMLElement>("[data-outline-drag]")) {
        service.addEvent(handle);
      }
      line = document.createElement("div");
      line.className = "proof-outline-drop-line";
      line.setAttribute("aria-hidden", "true");
      line.hidden = true;
      document.body.append(line);
      return {
        update(view) {
          const drag = controlsKey.getState(view.state)?.drag;
          if (!drag || drag.cancelled) hideLine();
        },
        destroy() {
          line?.remove();
          for (const handle of view.dom.querySelectorAll<HTMLElement>("[data-outline-drag]")) {
            service.removeEvent(handle);
          }
          service.unBind();
        },
      };
    },
  });
});
