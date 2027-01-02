import { createButton } from "@legion/design/dom";
import type { ResolvedPos } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { BLOCK_HIGHLIGHT_ATTR } from "./editor-highlights";
import { OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { canFold, outlineFoldsKey, toggleFold, visibleSiblings } from "./outliner-folds";
import { moveDirection } from "./outliner-keys";
import {
  OUTLINE_CARET_ATTR,
  OUTLINE_FOLDABLE_ATTR,
  OUTLINE_FOLDED_ATTR,
  OUTLINE_ROW_ATTR,
  outlineRowAt,
  UNINDENTED_PARAGRAPH_CLASS,
} from "./outliner-row-types";
import { hasOutlineRows } from "./outliner-rows";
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
import { selectedRows } from "./row-selection";
import { dispatchAsOwnUndoStep } from "./shared-undo";
import { handleDrop, withTransfer } from "./transfers";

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

function legacyRowAt($pos: ResolvedPos): OutlineNode | undefined {
  for (let depth = 1; depth < $pos.depth; depth++) {
    const node = $pos.node(depth);
    if (!isOutlineContainer(node) && node.type.name !== "list_item") return undefined;
  }
  const node = $pos.parent;
  if (node.type.name === "heading" || node.type.name === "list_item")
    return { node, pos: $pos.before() };
  if (node.type.name === "paragraph") return itemAt($pos) ?? { node, pos: $pos.before() };
  return undefined;
}

function caretNode(state: EditorState, outlined: boolean): OutlineNode | undefined {
  const { doc, selection } = state;
  if (outlined)
    return (
      selectedRows(state)[0] ?? outlineRowAt(selection.$from, selection instanceof NodeSelection)
    );
  if (
    selection instanceof NodeSelection &&
    ["paragraph", "heading", "list_item"].includes(selection.node.type.name)
  )
    return legacyRowAt(doc.resolve(selection.from + 1));
  return legacyRowAt(selection.$from);
}

function rowFromDOM(view: EditorView, element: Element): OutlineNode | undefined {
  const pos = view.posAtDOM(element, 0, -1);
  const $pos = view.state.doc.resolve(pos);
  for (let depth = $pos.depth + 1; depth > 0; depth--) {
    const start = depth > $pos.depth ? pos : $pos.before(depth);
    const node = view.state.doc.nodeAt(start);
    if (node !== null && view.nodeDOM(start) === element) return { node, pos: start };
  }
  return undefined;
}

function pointNode(
  view: EditorView,
  event: MouseEvent,
  outlined: boolean
): OutlineNode | undefined {
  const rect = view.dom.getBoundingClientRect();
  const left = Math.max(rect.left + 1, Math.min(rect.right - 1, event.clientX));
  const atPoint = view.root.elementFromPoint(left, event.clientY);
  if (outlined) {
    const selector = `[${OUTLINE_ROW_ATTR}]`;
    const target = event.target instanceof window.Element ? event.target.closest(selector) : null;
    const row = target ?? atPoint?.closest(selector);
    if (row && view.dom.contains(row)) return rowFromDOM(view, row);
  } else {
    const row = atPoint?.closest("p,h1,h2,h3,h4,h5,h6");
    if (row && view.dom.contains(row))
      return legacyRowAt(view.state.doc.resolve(view.posAtDOM(row, 0)));
  }
  const nearest = view.posAtCoords({ left, top: event.clientY });
  if (!nearest) return undefined;
  const { doc } = view.state;
  const at =
    nearest.inside >= 0 && doc.nodeAt(nearest.inside)?.isTextblock
      ? nearest.inside + 1
      : nearest.pos;
  return outlined ? outlineRowAt(doc.resolve(at)) : legacyRowAt(doc.resolve(at));
}

function markerBox(element: Element, pseudo: "::before" | "::after") {
  const win = element.ownerDocument.defaultView;
  const rect = element.getBoundingClientRect();
  if (
    pseudo === "::before" &&
    element.classList.contains(UNINDENTED_PARAGRAPH_CLASS) &&
    !element.hasAttribute(BLOCK_HIGHLIGHT_ATTR)
  ) {
    const style = win?.getComputedStyle(element);
    return {
      x: rect.x + element.clientLeft,
      y: rect.y + element.clientTop,
      width: Number.parseFloat(style?.paddingLeft ?? ""),
      height: Number.parseFloat(style?.lineHeight ?? ""),
    };
  }
  const { left, top, width, height } = win?.getComputedStyle(element, pseudo) ?? {};
  return {
    x: rect.x + element.clientLeft + Number.parseFloat(left ?? ""),
    y: rect.y + element.clientTop + Number.parseFloat(top ?? ""),
    width: Number.parseFloat(width ?? ""),
    height: Number.parseFloat(height ?? ""),
  };
}

function visibleRowDOM(view: EditorView, pos: number, outlined: boolean): HTMLElement | undefined {
  const dom = view.nodeDOM(pos);
  if (
    dom instanceof window.HTMLElement &&
    (!outlined || dom.hasAttribute(OUTLINE_ROW_ATTR)) &&
    !dom.closest(`[${OUTLINE_HIDDEN_ATTR}]`)
  )
    return dom;
  return undefined;
}

function firstFoldableRow(view: EditorView): OutlineNode | undefined {
  for (const row of view.dom.querySelectorAll(`[${OUTLINE_FOLDABLE_ATTR}]`)) {
    if (row.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) continue;
    const target = rowFromDOM(view, row);
    if (target && canFold(view.state.doc, target.pos, true)) return target;
  }
  return undefined;
}

function gutterRow(
  view: EditorView,
  event: PointerEvent,
  hit: Element | null
): Element | undefined {
  const row = hit?.closest(`[${OUTLINE_FOLDABLE_ATTR}]`);
  if (!row || !view.dom.contains(row) || row.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return undefined;
  const mark = markerBox(row, "::after");
  const x = event.clientX - mark.x;
  const y = event.clientY - mark.y;
  return x >= 0 && x < mark.width && y >= 0 && y < mark.height ? row : undefined;
}

function sameRow(before: OutlineNode, after: OutlineNode): boolean {
  const id = blockIdOf(before.node);
  return id === null ? after.node === before.node : blockIdOf(after.node) === id;
}

export function dropAfter(state: EditorState, target: OutlineNode): { pos: number; last: number } {
  const pos = landingAt(state.doc, target.pos + target.node.nodeSize, visibleSiblings(state));
  return { pos, last: pos - (state.doc.resolve(pos).nodeBefore?.nodeSize ?? 0) };
}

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
            let anchor = previous.pointed ?? caretNode(oldState, hasOutlineRows(oldState))?.pos;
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
              const before = oldState.doc.nodeAt(pointed);
              const after = tr.doc.nodeAt(mapped.pos);
              pointed =
                mapped.deleted ||
                !before ||
                !after ||
                before.type !== after.type ||
                blockIdOf(before) !== blockIdOf(after)
                  ? null
                  : mapped.pos;
            }
            if (drag && !drag.cancelled) {
              const from = tr.mapping.mapResult(drag.from, 1);
              const to = tr.mapping.mapResult(drag.to, -1);
              drag =
                from.deleted || to.deleted || from.pos >= to.pos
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
        decorations(state) {
          if (!hasOutlineRows(state)) return null;
          const marks: Decoration[] = [];
          const caret = caretNode(state, true);
          if (caret && canFold(state.doc, caret.pos, true))
            marks.push(
              Decoration.node(caret.pos, caret.pos + caret.node.nodeSize, {
                [OUTLINE_CARET_ATTR]: "",
              })
            );
          const pointed = controlsKey.getState(state)?.pointed;
          if (pointed != null && canFold(state.doc, pointed, true)) {
            const node = state.doc.nodeAt(pointed);
            if (node)
              marks.push(
                Decoration.node(pointed, pointed + node.nodeSize, { "data-outline-pointed": "" })
              );
          }
          for (const pos of outlineFoldsKey.getState(state)?.folds.keys() ?? []) {
            const node = state.doc.nodeAt(pos);
            if (node)
              marks.push(Decoration.node(pos, pos + node.nodeSize, { [OUTLINE_FOLDED_ATTR]: "" }));
          }
          return DecorationSet.create(state.doc, marks);
        },
      },
      view(view) {
        const outlined = hasOutlineRows(view.state);
        const wrapper = document.createElement("div");
        wrapper.className = "proof-outline-controls";
        wrapper.toggleAttribute("data-outline-rows", outlined);
        wrapper.contentEditable = "false";
        wrapper.hidden = true;
        const control = createButton(document, { look: "ghost", icon: "grip", name: "Move block" });
        if (outlined) control.replaceChildren();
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
        let pressedControl: OutlineNode | undefined;
        let gutterPress: { pointerId: number; row: Element; target: OutlineNode } | undefined;
        let taskMarker: HTMLInputElement | undefined;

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
          const dom = visibleRowDOM(view, active.pos, outlined);
          if (!dom) {
            if (!wrapper.hidden) wrapper.hidden = true;
            return;
          }
          let x: number;
          let y: number;
          if (outlined) {
            const bullet = markerBox(dom, "::before");
            x = bullet.x + bullet.width / 2;
            y = bullet.y + bullet.height / 2;
            if (!(bullet.width > 0 && bullet.height > 0 && Number.isFinite(x + y))) {
              wrapper.hidden = true;
              return;
            }
          } else {
            const rootPos = view.state.doc.resolve(active.pos + 1).before(1);
            const root = view.nodeDOM(rootPos);
            if (!(root instanceof window.HTMLElement)) {
              wrapper.hidden = true;
              return;
            }
            const firstLine = view.coordsAtPos(
              active.pos + (active.node.type.name === "list_item" ? 2 : 1)
            );
            x = root.getBoundingClientRect().left;
            y = (firstLine.top + firstLine.bottom) / 2;
          }
          const left = `${x}px`;
          const top = `${y}px`;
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
            if (node && visibleRowDOM(view, state.pointed, outlined))
              target = { node, pos: state.pointed };
          }
          const controlFocused = wrapper.contains(document.activeElement);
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
            target = caretNode(view.state, outlined);
          if (target && !visibleRowDOM(view, target.pos, outlined)) target = undefined;
          if (outlined && !view.editable && (!target || !canFold(view.state.doc, target.pos, true)))
            target = firstFoldableRow(view);
          if (!target) {
            active = undefined;
            if (!wrapper.hidden) wrapper.hidden = true;
            return;
          }
          const changed = !active || active.pos !== target.pos || !sameRow(active, target);
          if (changed) wrapper.hidden = true;
          const lineChanged =
            active?.node.type !== target.node.type ||
            active?.node.attrs.level !== target.node.attrs.level;
          if (active === undefined || blockIdOf(active.node) !== blockIdOf(target.node))
            wrapper.dataset.outlineBlockId = blockIdOf(target.node) ?? "";
          active = target;
          const accessChanged = control.draggable !== view.editable;
          if (accessChanged) {
            control.draggable = view.editable;
            if (view.editable) control.setAttribute("aria-description", "Drag to move block");
            else control.removeAttribute("aria-description");
          }
          const foldable = canFold(view.state.doc, target.pos, outlined);
          const foldabilityChanged = control.hasAttribute("aria-expanded") !== foldable;
          const text = target.node.type.name === "list_item" ? target.node.firstChild : target.node;
          const visible = outlined
            ? foldable || (view.editable && (!text?.isTextblock || text.content.size !== 0))
            : (view.editable || foldable) && text?.content.size !== 0;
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
          if (
            changed ||
            lineChanged ||
            accessChanged ||
            foldabilityChanged ||
            visibilityChanged ||
            foldedLayout ||
            changedAbove ||
            (outlined && !view.editable && previous?.doc !== view.state.doc)
          )
            schedulePosition();
          if (!wrapper.hidden && !visible) wrapper.hidden = true;
        };
        const pointer = (event: PointerEvent) => {
          if (pressing || controlsKey.getState(view.state)?.drag) return;
          const hovers = event.pointerType === "mouse" || event.pointerType === "pen";
          setPointed(hovers ? (pointNode(view, event, outlined)?.pos ?? null) : null);
        };
        const pressGutter = (event: PointerEvent) => {
          if (outlined && event.button === 0 && event.target instanceof window.Element) {
            const row = gutterRow(view, event, event.target);
            const target = row && rowFromDOM(view, row);
            if (row && target) {
              gutterPress = { pointerId: event.pointerId, row, target };
              event.preventDefault();
              return;
            }
          }
          pointer(event);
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
        const resized = () => {
          if (active) schedulePosition();
        };
        const release = (event: PointerEvent) => {
          if (destroyed || view.isDestroyed) return;
          if (taskMarker && !controlsKey.getState(view.state)?.drag) clearTaskMarker();
          if (gutterPress?.pointerId === event.pointerId) {
            const pending = gutterPress;
            gutterPress = undefined;
            if (event.type === "pointerup") {
              const hit = view.root.elementFromPoint(event.clientX, event.clientY);
              const row = gutterRow(view, event, hit);
              const target = row === pending.row ? rowFromDOM(view, row) : undefined;
              if (target && sameRow(pending.target, target))
                toggleFold(view, target.pos, { endOfRow: true });
            }
            return;
          }
          if (
            !pressing ||
            (event.type === "pointerup" &&
              event.target instanceof globalThis.Node &&
              control.contains(event.target))
          )
            return;
          pressing = false;
          pressedControl = undefined;
          if (!controlsKey.getState(view.state)?.drag) setPointed(null);
          update();
        };
        const blurWindow = () => {
          gutterPress = undefined;
          if (taskMarker && !controlsKey.getState(view.state)?.drag) clearTaskMarker();
          if (!pressing || destroyed || view.isDestroyed) return;
          pressing = false;
          pressedControl = undefined;
          if (!controlsKey.getState(view.state)?.drag) setPointed(null);
          update();
        };
        view.dom.addEventListener("pointermove", pointer);
        view.dom.addEventListener("pointerdown", pressGutter);
        view.dom.addEventListener("mouseleave", leave);
        view.dom.addEventListener("focus", focus);
        view.dom.addEventListener("blur", blur);
        view.dom.ownerDocument.addEventListener("selectionchange", selectionChange);
        view.dom.ownerDocument.addEventListener("pointerup", release, true);
        view.dom.ownerDocument.addEventListener("pointercancel", release, true);
        wrapper.addEventListener("mouseleave", leave);
        window.addEventListener("scroll", resized, true);
        window.addEventListener("resize", resized);
        window.addEventListener("blur", blurWindow);
        control.addEventListener("pointerdown", (event) => {
          if (destroyed || view.isDestroyed || event.button !== 0) return;
          pressing = true;
          pressedControl = active;
          dragged = false;
        });
        control.addEventListener("mousedown", (event) => {
          dragged = false;
          if (destroyed || view.isDestroyed || !view.editable) event.preventDefault();
        });
        control.addEventListener("click", (event) => {
          const pressed = pressedControl;
          pressedControl = undefined;
          pressing = false;
          if (
            destroyed ||
            view.isDestroyed ||
            dragged ||
            !active ||
            (outlined && wrapper.hidden) ||
            (event.detail > 0 && pressed && !sameRow(pressed, active)) ||
            !control.hasAttribute("aria-expanded")
          )
            return;
          toggleFold(view, active.pos, { endOfRow: outlined });
          if (view.editable) view.focus();
        });
        const startDrag = (event: DragEvent, source: OutlineNode | undefined) => {
          if (destroyed || view.isDestroyed || !view.editable || !source || !event.dataTransfer) {
            event.preventDefault();
            return;
          }
          dragged = true;
          let from = source.pos;
          let to = from + source.node.nodeSize;
          const selected =
            outlined && view.state.selection.empty ? [] : selectedOutlineNodes(view.state);
          const first = selected[0];
          const last = selected.at(-1);
          let sources = [source];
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
          const dom = view.nodeDOM(source.pos);
          if (dom instanceof HTMLElement) event.dataTransfer.setDragImage(dom, 0, 0);
          view.dragging = { slice, move: true };
          const tr = view.state.tr;
          if (tr.selection.from < from || tr.selection.to > to)
            tr.setSelection(NodeSelection.create(tr.doc, from));
          view.dispatch(
            tr.setMeta(controlsKey, { drag: { from, to } }).setMeta("addToHistory", false)
          );
        };
        control.addEventListener("dragstart", (event) => {
          const source =
            active &&
            !(outlined && wrapper.hidden) &&
            (!pressedControl || sameRow(pressedControl, active))
              ? active
              : undefined;
          startDrag(event, source);
        });
        const endDrag = () => {
          pressing = false;
          pressedControl = undefined;
          view.dragging = null;
          hideLine();
          if (!destroyed && !view.isDestroyed)
            view.dispatch(
              view.state.tr.setMeta(controlsKey, { drag: null }).setMeta("addToHistory", false)
            );
        };
        control.addEventListener("dragend", endDrag);
        const clearTaskMarker = () => {
          if (!taskMarker) return;
          taskMarker.removeAttribute("draggable");
          taskMarker.removeEventListener("dragend", endTaskDrag);
          taskMarker = undefined;
        };
        const endTaskDrag = (event: DragEvent) => {
          event.stopPropagation();
          clearTaskMarker();
          endDrag();
        };
        const pressTaskMarker = (event: MouseEvent) => {
          const marker = event.target;
          if (
            !view.editable ||
            event.button !== 0 ||
            !(marker instanceof window.HTMLInputElement) ||
            !marker.matches(`ul > li[${OUTLINE_ROW_ATTR}] > input[data-task-checkbox="true"]`)
          )
            return;
          if (taskMarker && taskMarker !== marker) clearTaskMarker();
          taskMarker = marker;
          marker.draggable = true;
          marker.addEventListener("dragend", endTaskDrag);
          event.stopPropagation();
        };
        const startTaskDrag = (event: DragEvent) => {
          if (!taskMarker || event.target !== taskMarker) return;
          const row = taskMarker.parentElement;
          event.stopPropagation();
          startDrag(event, row ? rowFromDOM(view, row) : undefined);
        };
        if (outlined) {
          view.dom.addEventListener("mousedown", pressTaskMarker, true);
          view.dom.addEventListener("dragstart", startTaskDrag, true);
        }
        control.addEventListener("keydown", (event) => {
          if (destroyed || view.isDestroyed) return;
          dragged = false;
          if (!view.editable || !active || (outlined && wrapper.hidden) || event.isComposing)
            return;
          const direction = moveDirection(event);
          if (direction === undefined) return;
          event.preventDefault();
          event.stopPropagation();
          const { doc } = view.state;
          const selected = EditorState.create({
            doc,
            selection: NodeSelection.create(doc, active.pos),
          });
          const tr = moveSelectedOutline(selected, direction, visibleSiblings(view.state));
          if (!tr) return;
          dispatchAsOwnUndoStep(view, tr);
          if (view.state.doc !== doc) view.focus();
        });
        const destination = (event: DragEvent): number | undefined => {
          const source = controlsKey.getState(view.state)?.drag;
          if (!view.editable || !source || source.cancelled) return undefined;
          let target = pointNode(view, event, outlined);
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
          const arrival = handleDrop(view);
          const at = destination(event);
          hideLine();
          clearTaskMarker();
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
            dispatchAsOwnUndoStep(view, withTransfer(tr.scrollIntoView(), arrival));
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
            clearTaskMarker();
            if (frame !== undefined) window.cancelAnimationFrame(frame);
            view.dragging = null;
            wrapper.remove();
            line.remove();
            view.dom.removeEventListener("pointermove", pointer);
            view.dom.removeEventListener("pointerdown", pressGutter);
            if (outlined) {
              view.dom.removeEventListener("mousedown", pressTaskMarker, true);
              view.dom.removeEventListener("dragstart", startTaskDrag, true);
            }
            view.dom.removeEventListener("mouseleave", leave);
            view.dom.removeEventListener("focus", focus);
            view.dom.removeEventListener("blur", blur);
            view.dom.ownerDocument.removeEventListener("selectionchange", selectionChange);
            view.dom.ownerDocument.removeEventListener("pointerup", release, true);
            view.dom.ownerDocument.removeEventListener("pointercancel", release, true);
            view.dom.removeEventListener("dragenter", over, true);
            view.dom.removeEventListener("dragover", over, true);
            view.dom.removeEventListener("drop", drop, true);
            view.dom.removeEventListener("dragleave", dragLeave);
            window.removeEventListener("scroll", resized, true);
            window.removeEventListener("resize", resized);
            window.removeEventListener("blur", blurWindow);
          },
        };
      },
    })
);
