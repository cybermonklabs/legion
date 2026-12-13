import type { ResolvedPos } from "@milkdown/kit/prose/model";
import { type EditorState, NodeSelection, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { canFold, outlineFoldsKey, toggleFold, visibleSiblings } from "./outliner-folds";
import { moveDirection } from "./outliner-keys";
import {
  isOutlineContainer,
  itemAt,
  landingAt,
  moveOutlineRange,
  moveSelectedOutline,
  type OutlineNode,
  sectionEnd,
  selectedOutlineNodes,
} from "./outliner-structure";
import { dispatchAsOwnUndoStep } from "./shared-undo";

interface DragRange {
  from: number;
  to: number;
  cancelled?: boolean;
}
interface ControlsState {
  pointed: number | null;
  drag: DragRange | null;
  layout: number;
}
interface ControlChange {
  pointed?: number | null;
  drag?: DragRange | null;
}
const controlsKey = new PluginKey<ControlsState>("outline-controls");

/** Resolve only the pointed-at or caret block. Tables and typed blocks remain opaque. */
function outlineAt($pos: ResolvedPos): OutlineNode | undefined {
  for (let depth = 1; depth < $pos.depth; depth++) {
    const node = $pos.node(depth);
    if (!isOutlineContainer(node) && node.type.name !== "list_item") return undefined;
  }
  if ($pos.parent.type.name === "heading" || $pos.parent.type.name === "list_item")
    return { node: $pos.parent, pos: $pos.before() };
  if ($pos.parent.type.name !== "paragraph") return undefined;
  return itemAt($pos) ?? { node: $pos.parent, pos: $pos.before() };
}

function caretNode(view: EditorView): OutlineNode | undefined {
  const { selection, doc } = view.state;
  if (selection instanceof NodeSelection) {
    const node = selection.node;
    if (
      node.type.name === "paragraph" ||
      node.type.name === "heading" ||
      node.type.name === "list_item"
    )
      return outlineAt(doc.resolve(selection.from + 1));
  }
  return outlineAt(doc.resolve(selection.from));
}

function pointNode(view: EditorView, event: MouseEvent): OutlineNode | undefined {
  const rect = view.dom.getBoundingClientRect();
  const left = Math.max(rect.left + 1, Math.min(rect.right - 1, event.clientX));
  // A native drag can still target the block it just left. Hit-test its current coordinates.
  const target = view.root.elementFromPoint(left, event.clientY)?.closest("p,h1,h2,h3,h4,h5,h6");
  if (target && view.dom.contains(target))
    return outlineAt(view.state.doc.resolve(view.posAtDOM(target, 0)));
  const hit = view.posAtCoords({ left, top: event.clientY });
  if (!hit) return undefined;
  const inside = hit.inside >= 0 ? view.state.doc.nodeAt(hit.inside) : null;
  return outlineAt(view.state.doc.resolve(inside?.isTextblock ? hit.inside + 1 : hit.pos));
}

/** Where a drop after `target` lands: directly below it, or, where it is folded, after the hidden
 *  blocks directly below it, which are drawn as nothing (`landingAt`). `last` is the last block
 *  the drop lands after, where its line is drawn. */
export function dropAfter(state: EditorState, target: OutlineNode): { pos: number; last: number } {
  const pos = landingAt(state.doc, target.pos + target.node.nodeSize, visibleSiblings(state));
  return { pos, last: pos - (state.doc.resolve(pos).nodeBefore?.nodeSize ?? 0) };
}

/** Like Milkdown's BlockProvider, one handle lives outside the editable, never in a block.
 * Its public clipboard serializer also supports nested items and whole heading sections. */
export const outlinerControlsPlugin = $prose(
  () =>
    new Plugin<ControlsState>({
      key: controlsKey,
      state: {
        init: () => ({ pointed: null, drag: null, layout: 0 }),
        apply(tr, previous, oldState) {
          const change = tr.getMeta(controlsKey) as ControlChange | undefined;
          let pointed = change?.pointed === undefined ? previous.pointed : change.pointed;
          let drag = change?.drag === undefined ? previous.drag : change.drag;
          let layout = previous.layout;
          if (tr.docChanged) {
            let anchor =
              previous.pointed ??
              (oldState.selection instanceof NodeSelection
                ? oldState.selection.from
                : outlineAt(oldState.selection.$from)?.pos);
            let changedAbove = false;
            for (const map of tr.mapping.maps) {
              if (anchor === undefined) break;
              const before = anchor;
              map.forEach((from) => {
                if (from < before) changedAbove = true;
              });
              anchor = map.map(anchor, 1);
            }
            if (changedAbove) layout++;
            if (pointed !== null) {
              const mapped = tr.mapping.mapResult(pointed, 1);
              pointed = mapped.deletedAcross ? null : mapped.pos;
            }
            if (drag && !drag.cancelled) {
              const from = tr.mapping.mapResult(drag.from, 1);
              const to = tr.mapping.mapResult(drag.to, -1);
              drag =
                from.deletedAcross || to.deletedAcross
                  ? { ...drag, cancelled: true }
                  : { from: from.pos, to: to.pos };
            }
          }
          return pointed === previous.pointed &&
            drag === previous.drag &&
            layout === previous.layout
            ? previous
            : { pointed, drag, layout };
        },
      },
      props: {
        attributes: (state) => ({
          "data-outline-dragging": controlsKey.getState(state)?.drag ? "true" : "false",
        }),
      },
      view(view) {
        const wrapper = document.createElement("div");
        wrapper.className = "proof-outline-controls";
        wrapper.contentEditable = "false";
        wrapper.hidden = true;
        const control = document.createElement("button");
        control.type = "button";
        wrapper.append(control);
        (view.dom.parentElement ?? document.body).append(wrapper);
        const line = document.createElement("div");
        line.className = "proof-outline-drop-line";
        line.setAttribute("aria-hidden", "true");
        line.hidden = true;
        document.body.append(line);
        let active: OutlineNode | undefined;
        let frame: number | undefined;
        let closedBefore: boolean | undefined;
        let destroyed = false;
        let dragged = false;
        let pressing = false;
        // From the editor's blur to the control's focus the page has no focused element, and the
        // editor's own blur handlers dispatch in that span (`reference-decorations.ts`,
        // `reference-picker.ts`). Their update would hide the control a Tab is moving the focus
        // to, and the focus would land on no element.
        let focusComing = false;

        const hideLine = () => {
          if (!line.hidden) line.hidden = true;
        };
        const setPointed = (pos: number | null) => {
          if (view.isDestroyed || controlsKey.getState(view.state)?.pointed === pos) return;
          view.dispatch(
            view.state.tr.setMeta(controlsKey, { pointed: pos }).setMeta("addToHistory", false)
          );
        };
        const position = () => {
          frame = undefined;
          if (destroyed || view.isDestroyed || !active || control.hidden) return;
          const dom = view.nodeDOM(active.pos);
          if (!(dom instanceof HTMLElement) || dom.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) {
            if (!wrapper.hidden) wrapper.hidden = true;
            return;
          }
          const rootPos = view.state.doc.resolve(active.pos + 1).before(1);
          const root = view.nodeDOM(rootPos);
          if (!(root instanceof HTMLElement)) {
            if (!wrapper.hidden) wrapper.hidden = true;
            return;
          }
          // Read both anchors before style writes can invalidate layout.
          // Nested items share the page margin, not the bullet or checkbox's own slot.
          const left = `${root.getBoundingClientRect().left}px`;
          // A block can wrap across many lines. Anchor to its first inline position, not the
          // block's height; CSS centers either target height on that rendered line.
          const firstLine = view.coordsAtPos(
            active.pos + (active.node.type.name === "list_item" ? 2 : 1)
          );
          const top = `${(firstLine.top + firstLine.bottom) / 2}px`;
          if (wrapper.style.left !== left) wrapper.style.left = left;
          if (wrapper.style.top !== top) wrapper.style.top = top;
          if (wrapper.hidden) wrapper.hidden = false;
        };
        const schedulePosition = () => {
          if (frame === undefined) frame = window.requestAnimationFrame(position);
        };
        const update = (previous?: EditorView["state"]) => {
          const state = controlsKey.getState(view.state);
          if (!state?.drag || state.drag.cancelled) hideLine();
          let target: OutlineNode | undefined;
          if (state?.pointed !== null && state?.pointed !== undefined) {
            const node = view.state.doc.nodeAt(state.pointed);
            if (node) target = { node, pos: state.pointed };
          }
          const controlFocused = focusComing || wrapper.contains(document.activeElement);
          const readingSelection =
            !view.editable &&
            view.dom.contains(view.dom.ownerDocument.getSelection()?.anchorNode ?? null);
          if (
            !target &&
            (pressing ||
              (state?.drag && !state.drag.cancelled) ||
              view.hasFocus() ||
              controlFocused ||
              readingSelection)
          )
            target = caretNode(view);
          if (!target) {
            active = undefined;
            if (!wrapper.hidden) wrapper.hidden = true;
            return;
          }
          const changed = active?.pos !== target.pos;
          const lineChanged =
            active?.node.type !== target.node.type ||
            active?.node.attrs.level !== target.node.attrs.level;
          if (active?.node.attrs.blockId !== target.node.attrs.blockId)
            wrapper.dataset.outlineBlockId = target.node.attrs.blockId ?? "";
          active = target;
          const accessChanged = control.draggable !== view.editable;
          if (accessChanged) {
            control.draggable = view.editable;
            if (view.editable) control.setAttribute("aria-description", "Drag to move block");
            else control.removeAttribute("aria-description");
          }
          const foldable = canFold(view.state.doc, target.pos);
          const foldabilityChanged = control.hasAttribute("aria-expanded") !== foldable;
          const text = target.node.type.name === "list_item" ? target.node.firstChild : target.node;
          const visible = (view.editable || foldable) && text?.content.size !== 0;
          const visibilityChanged = control.hidden === visible;
          if (visibilityChanged) control.hidden = !visible;
          const closed = outlineFoldsKey.getState(view.state)?.folds.has(target.pos) ?? false;
          if (foldabilityChanged || closedBefore !== closed) {
            control.setAttribute(
              "aria-label",
              foldable ? (closed ? "Unfold block" : "Fold block") : "Move block"
            );
            if (foldable) control.setAttribute("aria-expanded", String(!closed));
            else control.removeAttribute("aria-expanded");
            closedBefore = closed;
          }
          const oldFolds = previous && outlineFoldsKey.getState(previous)?.folds;
          const folds = outlineFoldsKey.getState(view.state)?.folds;
          let foldedLayout =
            previous !== undefined && oldFolds !== folds && oldFolds?.size !== folds?.size;
          if (!foldedLayout && previous !== undefined && oldFolds !== folds && folds) {
            for (const pos of folds.keys()) {
              if (!oldFolds?.has(pos)) {
                foldedLayout = true;
                break;
              }
            }
          }
          const changedAbove =
            previous !== undefined && controlsKey.getState(previous)?.layout !== state?.layout;
          // Typing in the nonempty block the control serves leaves its first-line position and
          // handle intact. Where the typing moves no fold's position, this update then reads no
          // layout, asks for no animation frame and walks neither the document nor a section:
          // `canFold` reads one sibling or the child count.
          if (
            changed ||
            lineChanged ||
            accessChanged ||
            foldabilityChanged ||
            visibilityChanged ||
            foldedLayout ||
            changedAbove
          )
            schedulePosition();
          if (!wrapper.hidden && !visible) wrapper.hidden = true;
        };
        const pointer = (event: PointerEvent) => {
          if (pressing || controlsKey.getState(view.state)?.drag) return;
          // A mouse or pen serves the block under it, on a touch screen too. Touch serves the
          // caret's block alone; the mouse events a browser sends after a tap are no pointer
          // events, so a tap never reads as a hover.
          const hovers = event.pointerType === "mouse" || event.pointerType === "pen";
          setPointed(hovers ? (pointNode(view, event)?.pos ?? null) : null);
        };
        const leave = (event: MouseEvent) => {
          if (
            event.relatedTarget instanceof globalThis.Node &&
            wrapper.contains(event.relatedTarget)
          )
            return;
          if (!pressing && !controlsKey.getState(view.state)?.drag) setPointed(null);
        };
        const focus = () => update();
        const selectionChange = () => {
          // Focused editable caret changes reach the plugin view update, including appended
          // caret repairs. Native selections without editor focus need not dispatch state.
          if (!view.editable || !view.hasFocus()) update();
        };
        const blur = (event: FocusEvent) => {
          if (
            event.relatedTarget instanceof globalThis.Node &&
            wrapper.contains(event.relatedTarget)
          )
            return;
          update();
        };
        // A capture listener on the document runs before every blur handler on the editor.
        const leaving = (event: FocusEvent) => {
          if (event.target === view.dom)
            focusComing =
              event.relatedTarget instanceof globalThis.Node &&
              wrapper.contains(event.relatedTarget);
        };
        // The next focus ends the move `focusComing` marks. Where it lands outside the control, a
        // blur handler sent it there, and the control, kept drawn for the move, is updated.
        const arrived = (event: FocusEvent) => {
          if (!focusComing) return;
          focusComing = false;
          if (!(event.target instanceof globalThis.Node && wrapper.contains(event.target)))
            update();
        };
        const resized = () => {
          if (active) schedulePosition();
        };
        const release = (event: Event) => {
          if (
            destroyed ||
            view.isDestroyed ||
            !pressing ||
            (event.type === "pointerup" &&
              event.target instanceof globalThis.Node &&
              control.contains(event.target))
          )
            return;
          pressing = false;
          if (!controlsKey.getState(view.state)?.drag) setPointed(null);
          update();
        };
        view.dom.addEventListener("pointermove", pointer);
        view.dom.addEventListener("pointerdown", pointer);
        view.dom.addEventListener("mouseleave", leave);
        view.dom.addEventListener("focus", focus);
        view.dom.addEventListener("blur", blur);
        view.dom.ownerDocument.addEventListener("blur", leaving, true);
        view.dom.ownerDocument.addEventListener("focusin", arrived, true);
        view.dom.ownerDocument.addEventListener("selectionchange", selectionChange);
        view.dom.ownerDocument.addEventListener("pointerup", release, true);
        view.dom.ownerDocument.addEventListener("pointercancel", release, true);
        wrapper.addEventListener("mouseleave", leave);
        window.addEventListener("scroll", resized, true);
        window.addEventListener("resize", resized);
        window.addEventListener("blur", release);
        control.addEventListener("blur", (event) => {
          if (
            destroyed ||
            view.isDestroyed ||
            (event.relatedTarget instanceof globalThis.Node &&
              view.dom.contains(event.relatedTarget))
          )
            return;
          update();
        });
        control.addEventListener("pointerdown", (event) => {
          if (destroyed || view.isDestroyed || event.button !== 0) return;
          // Native focus and selection changes can precede click. Keep the target until
          // click or cancellation without cancelling the mouse event that starts a drag.
          pressing = true;
          dragged = false;
        });
        control.addEventListener("mousedown", (event) => {
          dragged = false;
          // Editable buttons must retain the browser's native drag gesture. Read-only folds
          // keep the text selection instead of moving focus out of the document.
          if (destroyed || view.isDestroyed || !view.editable) event.preventDefault();
        });
        control.addEventListener("click", () => {
          pressing = false;
          if (
            destroyed ||
            view.isDestroyed ||
            dragged ||
            !active ||
            !control.hasAttribute("aria-expanded")
          )
            return;
          toggleFold(view, active.pos);
          // Keep editor shortcuts on the text selection after a pointer click takes focus.
          if (view.editable) view.focus();
        });
        control.addEventListener("dragstart", (event) => {
          if (destroyed || !view.editable || !active || !event.dataTransfer) {
            event.preventDefault();
            return;
          }
          dragged = true;
          let from = active.pos;
          let to = from + active.node.nodeSize;
          const selected = selectedOutlineNodes(view.state);
          const first = selected[0];
          const last = selected.at(-1);
          let sources = [active];
          if (
            first &&
            last &&
            from >= first.pos &&
            from < last.pos + last.node.nodeSize &&
            view.state.doc.resolve(first.pos).sameParent(view.state.doc.resolve(last.pos))
          ) {
            from = first.pos;
            to = last.pos + last.node.nodeSize;
            sources = selected;
          }
          for (const { pos } of sources) to = Math.max(to, sectionEnd(view.state.doc, pos));
          const slice = view.state.doc.slice(from, to);
          const serialized = view.serializeForClipboard(slice);
          event.dataTransfer.setData("text/html", serialized.dom.innerHTML);
          event.dataTransfer.setData("text/plain", serialized.text);
          event.dataTransfer.effectAllowed = "move";
          const dom = view.nodeDOM(active.pos);
          if (dom instanceof HTMLElement) event.dataTransfer.setDragImage(dom, 0, 0);
          view.dragging = { slice, move: true };
          const tr = view.state.tr;
          if (tr.selection.from < from || tr.selection.to > to)
            tr.setSelection(NodeSelection.create(tr.doc, from));
          view.dispatch(
            tr.setMeta(controlsKey, { drag: { from, to } }).setMeta("addToHistory", false)
          );
        });
        const endDrag = () => {
          pressing = false;
          view.dragging = null;
          hideLine();
          if (!destroyed && !view.isDestroyed)
            view.dispatch(
              view.state.tr.setMeta(controlsKey, { drag: null }).setMeta("addToHistory", false)
            );
        };
        control.addEventListener("dragend", endDrag);
        control.addEventListener("keydown", (event) => {
          if (destroyed || view.isDestroyed) return;
          dragged = false;
          if (!view.editable || !active || event.isComposing) return;
          const direction = moveDirection(event);
          if (direction === undefined) return;
          event.preventDefault();
          event.stopPropagation();
          view.dispatch(
            view.state.tr
              .setSelection(NodeSelection.create(view.state.doc, active.pos))
              .setMeta("addToHistory", false)
          );
          const tr = moveSelectedOutline(view.state, direction, visibleSiblings(view.state));
          if (tr) dispatchAsOwnUndoStep(view, tr);
          view.focus();
        });
        const destination = (event: DragEvent): number | undefined => {
          const source = controlsKey.getState(view.state)?.drag;
          if (!view.editable || !source || source.cancelled) return undefined;
          let target = pointNode(view, event);
          if (!target) return undefined;
          if (view.state.doc.nodeAt(source.from)?.type.name === "list_item")
            target = itemAt(view.state.doc.resolve(target.pos + 1)) ?? target;
          const dom = view.nodeDOM(target.pos);
          if (!(dom instanceof HTMLElement)) return undefined;
          const rect = dom.getBoundingClientRect();
          const first = target.node.type.name === "list_item" ? dom.querySelector("p") : dom;
          const head = first?.getBoundingClientRect() ?? rect;
          const after = event.clientY >= head.top + head.height / 2;
          const landing = after ? dropAfter(view.state, target) : undefined;
          const pos = landing?.pos ?? target.pos;
          if (!moveOutlineRange(view.state.tr, source.from, source.to, pos)) return undefined;
          let edge = after ? rect.bottom : rect.top;
          if (landing && landing.last !== target.pos) {
            // `until-found` still lays a hidden block out, with size containment: the line is
            // drawn below the last block the drop lands after, where the dropped block lands.
            const last = view.nodeDOM(landing.last);
            if (last instanceof HTMLElement) edge = last.getBoundingClientRect().bottom;
          }
          line.style.top = `${edge}px`;
          line.style.left = `${rect.left}px`;
          line.style.width = `${rect.width}px`;
          line.hidden = false;
          return pos;
        };
        const over = (event: DragEvent) => {
          if (!controlsKey.getState(view.state)?.drag) return;
          event.preventDefault();
          if (destination(event) === undefined) hideLine();
          else if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
        };
        const drop = (event: DragEvent) => {
          const source = controlsKey.getState(view.state)?.drag;
          if (!source) return;
          event.preventDefault();
          event.stopPropagation();
          const at = destination(event);
          hideLine();
          view.dragging = null;
          view.dispatch(
            view.state.tr
              .setMeta(controlsKey, { drag: null, pointed: null })
              .setMeta("addToHistory", false)
          );
          const tr = view.state.tr;
          if (
            view.editable &&
            at !== undefined &&
            moveOutlineRange(tr, source.from, source.to, at)
          ) {
            // ProseMirror scrolls the moved selection; this is not the page's saved reading place.
            dispatchAsOwnUndoStep(view, tr.scrollIntoView());
            view.focus();
          }
        };
        const dragLeave = (event: DragEvent) => {
          const target =
            event.relatedTarget instanceof globalThis.Node
              ? event.relatedTarget
              : view.root.elementFromPoint(event.clientX, event.clientY);
          if (!view.dom.contains(target)) hideLine();
        };
        // Capture before ProseMirror's native text-drop path; all handles share this command.
        view.dom.addEventListener("dragenter", over, true);
        view.dom.addEventListener("dragover", over, true);
        view.dom.addEventListener("drop", drop, true);
        view.dom.addEventListener("dragleave", dragLeave);
        update();
        return {
          update(_updated, previous) {
            update(previous);
          },
          destroy() {
            destroyed = true;
            pressing = false;
            if (frame !== undefined) window.cancelAnimationFrame(frame);
            view.dragging = null;
            wrapper.remove();
            line.remove();
            view.dom.removeEventListener("pointermove", pointer);
            view.dom.removeEventListener("pointerdown", pointer);
            view.dom.removeEventListener("mouseleave", leave);
            view.dom.removeEventListener("focus", focus);
            view.dom.removeEventListener("blur", blur);
            view.dom.ownerDocument.removeEventListener("blur", leaving, true);
            view.dom.ownerDocument.removeEventListener("focusin", arrived, true);
            view.dom.ownerDocument.removeEventListener("selectionchange", selectionChange);
            view.dom.ownerDocument.removeEventListener("pointerup", release, true);
            view.dom.ownerDocument.removeEventListener("pointercancel", release, true);
            view.dom.removeEventListener("dragenter", over, true);
            view.dom.removeEventListener("dragover", over, true);
            view.dom.removeEventListener("drop", drop, true);
            view.dom.removeEventListener("dragleave", dragLeave);
            window.removeEventListener("scroll", resized, true);
            window.removeEventListener("resize", resized);
            window.removeEventListener("blur", release);
          },
        };
      },
    })
);
