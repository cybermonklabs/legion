import { createButton } from "@legion/design/dom";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { comment, deleteMark, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { pressOnDefinedWords, selectionToDefine } from "./define-press";
import type { MarkAction, SelectionBarActionKind } from "./dispatch-marks";
import { createAskMark, removeAskMark } from "./dispatch-marks";
import { createFrameRead } from "./frame-read";
import { coordsOutsideFolds } from "./outliner-folds";
import { documentQuoteRange } from "./quote-selection";
import { placementOf } from "./record-mark-retype";

const actionBarKey = new PluginKey("dispatch-action-bar");
const MARGIN = 12;
const TOUCH_SELECTION_SETTLE_DELAY = 400;

export interface ActionBarOptions {
  by: string;
  onMarkAction?: (action: MarkAction) => void | Promise<void>;
  onDefine?: () => void;
  onQuoteReply?: (view: EditorView, selection: Range) => void;
}

type BarActionKind = SelectionBarActionKind | "define";

export type ProofEditorAccess = "edit" | "comment" | "read";

function getSelectionRange(view: EditorView): MarkRange | null {
  const { from, to } = view.state.selection;
  if (from === to) return null;
  return { from, to };
}

function isRangeValid(view: EditorView, range: MarkRange | null): range is MarkRange {
  if (!range) return false;
  return range.from >= 0 && range.to > range.from && range.to <= view.state.doc.content.size;
}

function getAnchorBox(view: EditorView, range: MarkRange) {
  const from = coordsOutsideFolds(view, range.from);
  const to = coordsOutsideFolds(view, range.to);
  return {
    top: Math.min(from.top, to.top),
    bottom: Math.max(from.bottom, to.bottom),
    left: Math.min(from.left, to.left),
    right: Math.max(from.right, to.right),
  };
}

export function positionBar(bar: HTMLElement, view: EditorView, range: MarkRange | Range): void {
  try {
    const quoted = !("from" in range);
    const anchorBox = quoted ? range.getBoundingClientRect() : getAnchorBox(view, range);
    if (typeof bar.getBoundingClientRect !== "function") return;
    if (typeof view.dom.getBoundingClientRect !== "function") return;
    const barRect = bar.getBoundingClientRect();
    const editorRect = view.dom.getBoundingClientRect();
    const viewportW = window.innerWidth;
    const viewportH = window.innerHeight;
    const minTop = Math.max(MARGIN, editorRect.top);
    const maxTop = Math.max(minTop, viewportH - barRect.height - MARGIN);

    const aboveTop = anchorBox.top - barRect.height - MARGIN;
    const belowTop = anchorBox.bottom + MARGIN;
    const hasRoomAbove = aboveTop >= minTop;
    const hasRoomBelow = belowTop + barRect.height <= viewportH - MARGIN;
    const top = hasRoomAbove
      ? aboveTop
      : hasRoomBelow
        ? belowTop
        : Math.max(minTop, Math.min(anchorBox.top, maxTop));
    const center = (anchorBox.left + anchorBox.right) / 2;
    const minLeft = Math.max(MARGIN, editorRect.left);
    const maxLeft = Math.min(viewportW - MARGIN, editorRect.right) - barRect.width;
    const left =
      minLeft <= maxLeft
        ? Math.max(minLeft, Math.min(center - barRect.width / 2, maxLeft))
        : Math.max(
            MARGIN,
            Math.min(center - barRect.width / 2, viewportW - barRect.width - MARGIN)
          );
    bar.style.left = `${left}px`;
    const clearTop = quoted
      ? clearOfFlagStrip(
          view.dom.ownerDocument,
          { top, left, bottom: top + barRect.height, right: left + barRect.width },
          minTop,
          maxTop
        )
      : top;
    bar.style.top = `${clearTop}px`;
  } catch {}
}

function clearOfFlagStrip(
  document: Document,
  bounds: Pick<DOMRect, "top" | "bottom" | "left" | "right">,
  minTop: number,
  maxTop: number
): number {
  const height = bounds.bottom - bounds.top;
  let top = bounds.top;
  for (const strip of document.querySelectorAll(".mark-mobile-strip-selection")) {
    const other = strip.getBoundingClientRect();
    if (
      other.height <= 0 ||
      other.right <= bounds.left ||
      other.left >= bounds.right ||
      other.bottom <= top ||
      other.top >= top + height
    ) {
      continue;
    }
    const above = other.top - height - MARGIN;
    const below = other.bottom + MARGIN;
    if (above >= minTop) top = above;
    else if (below <= maxTop) top = below;
  }
  return top;
}

function placeTouchBar(bar: HTMLElement): void {
  bar.style.bottom = "";
  const bounds = bar.getBoundingClientRect();
  const top = clearOfFlagStrip(bar.ownerDocument, bounds, MARGIN, bounds.top);
  if (top !== bounds.top) bar.style.bottom = `${window.innerHeight - top - bounds.height}px`;
}

const controllers = new WeakMap<EditorView, ActionBarController>();
const accesses = new WeakMap<EditorView, ProofEditorAccess>();

function accessOf(view: EditorView): ProofEditorAccess {
  if (view.editable) return "edit";
  return accesses.get(view) === "comment" ? "comment" : "read";
}

function holdsText(view: EditorView, range: MarkRange): boolean {
  return view.state.doc.textBetween(range.from, range.to, "", "").trim() !== "";
}

function offersActions(view: EditorView, range: MarkRange, defines: boolean): boolean {
  const access = accessOf(view);
  if (access === "edit") return true;
  return (access === "comment" || defines) && holdsText(view, range);
}

function sameRange(left: MarkRange | null, right: MarkRange | null): boolean {
  return left?.from === right?.from && left?.to === right?.to;
}

class ActionBarController {
  private view: EditorView;
  private readonly bar: HTMLDivElement;
  private lastRange: MarkRange | null = null;
  private readonly options: ActionBarOptions;
  private readonly defines: boolean;
  private lastPointerType: string | null = null;
  private pointerDown = false;
  private editorLostFocus = false;
  private destroyed = false;
  private selectionChangedAt: number | null = null;
  private selectionSettleTimer: ReturnType<typeof setTimeout> | null = null;
  private readonly editButtons: HTMLButtonElement[] = [];
  private commentButton: HTMLButtonElement | undefined;
  private quoteButton: HTMLButtonElement | undefined;
  private quoteShortcut: HTMLElement | undefined;
  private lastQuote: Range | undefined;
  private definedRange: MarkRange | null = null;
  private readonly positionRead = createFrameRead(() => {
    if (this.destroyed || this.bar.style.display === "none") return;
    if (this.isTouchSelection()) {
      if (this.lastQuote !== undefined) placeTouchBar(this.bar);
      return;
    }
    const anchor = this.lastQuote ?? this.lastRange;
    if (anchor !== null) positionBar(this.bar, this.view, anchor);
  });

  private readonly handleSelectionChange = () => {
    if (this.quoteButton !== undefined) {
      if (this.isTouchSelection()) {
        this.selectionChangedAt = Date.now();
        this.hideBar();
      }
      this.update(this.view);
      return;
    }
    const range = getSelectionRange(this.view);
    if (!this.isTouchSelection()) {
      if (range) this.lastRange = range;
      return;
    }

    if (!range) {
      this.lastRange = null;
      this.hideBar();
      return;
    }

    this.lastRange = range;
    this.selectionChangedAt = Date.now();
    this.hideBar();
    this.scheduleTouchBar();
  };

  private readonly handlePointerDown = (event: PointerEvent) => {
    this.lastPointerType = event.pointerType;
    this.pointerDown = true;
    if (this.isTouchSelection()) this.hideBar();
  };

  private readonly handleMouseDown = (event: MouseEvent) => {
    if (this.definedRange && this.lastPointerType !== "touch")
      pressOnDefinedWords(this.view, this.definedRange, event);
  };

  private readonly handleTouchStart = () => {
    this.lastPointerType = "touch";
    this.pointerDown = true;
    this.hideBar();
  };

  private readonly handlePointerUp = () => {
    if (!this.pointerDown) return;
    this.pointerDown = false;
    if (this.isTouchSelection()) this.scheduleTouchBar();
  };

  private readonly handleEditorFocusIn = () => {
    if (this.isTouchSelection()) this.editorLostFocus = false;
  };

  private readonly handleEditorFocusOut = (event: FocusEvent) => {
    if (!this.isTouchSelection()) return;
    const nextTarget = event.relatedTarget;
    if (nextTarget && this.bar.contains(nextTarget as Node)) return;
    this.editorLostFocus = true;
    this.hideBar();
  };

  private readonly handleScroll = () => this.positionRead.schedule();

  constructor(view: EditorView, options: ActionBarOptions) {
    this.view = view;
    this.options = options;
    this.defines = options.onDefine !== undefined;
    this.bar = document.createElement("div");
    this.bar.className = "dispatch-action-bar";
    this.bar.style.display = "none";
    this.bar.addEventListener("pointerdown", (event) => {
      event.preventDefault();
      event.stopPropagation();
    });

    const container = view.dom.parentElement ?? document.body;
    container.appendChild(this.bar);
    controllers.set(view, this);
    this.buildButtons();

    document.addEventListener("selectionchange", this.handleSelectionChange);
    document.addEventListener("pointerup", this.handlePointerUp);
    document.addEventListener("touchend", this.handlePointerUp);
    document.addEventListener("touchcancel", this.handlePointerUp);
    view.dom.addEventListener("pointerdown", this.handlePointerDown);
    view.dom.addEventListener("mousedown", this.handleMouseDown);
    view.dom.addEventListener("touchstart", this.handleTouchStart);
    view.dom.addEventListener("focusin", this.handleEditorFocusIn);
    view.dom.addEventListener("focusout", this.handleEditorFocusOut);
    window.addEventListener("scroll", this.handleScroll, true);
    window.addEventListener("resize", this.handleScroll);
  }

  destroy(): void {
    this.positionRead.cancel();
    this.destroyed = true;
    if (controllers.get(this.view) === this) controllers.delete(this.view);
    document.removeEventListener("selectionchange", this.handleSelectionChange);
    document.removeEventListener("pointerup", this.handlePointerUp);
    document.removeEventListener("touchend", this.handlePointerUp);
    document.removeEventListener("touchcancel", this.handlePointerUp);
    this.view.dom.removeEventListener("pointerdown", this.handlePointerDown);
    this.view.dom.removeEventListener("mousedown", this.handleMouseDown);
    this.view.dom.removeEventListener("touchstart", this.handleTouchStart);
    this.view.dom.removeEventListener("focusin", this.handleEditorFocusIn);
    this.view.dom.removeEventListener("focusout", this.handleEditorFocusOut);
    window.removeEventListener("scroll", this.handleScroll, true);
    window.removeEventListener("resize", this.handleScroll);
    this.clearSelectionSettleTimer();
    this.bar.remove();
  }

  update(view: EditorView): void {
    this.view = view;
    const access = accessOf(view);
    const range = getSelectionRange(view);
    const quote = this.quoteButton === undefined ? undefined : documentQuoteRange(view.dom);
    const offersMarks = range !== null && offersActions(view, range, this.defines);
    for (const button of this.editButtons) button.hidden = !offersMarks || access !== "edit";
    if (this.commentButton) this.commentButton.hidden = !offersMarks || access === "read";
    if (this.quoteButton && this.quoteShortcut) {
      this.quoteButton.hidden = quote === undefined;
      this.quoteShortcut.hidden = view.editable;
      if (view.editable) this.quoteButton.removeAttribute("aria-keyshortcuts");
      else this.quoteButton.setAttribute("aria-keyshortcuts", "q");
    }
    if (!sameRange(range, this.definedRange)) this.definedRange = null;
    this.lastRange = range;
    this.lastQuote = quote;
    if (this.definedRange || this.lostFocus() || (!offersMarks && quote === undefined)) {
      this.hideBar();
      return;
    }
    if (this.isTouchSelection()) {
      this.bar.dataset.touch = "true";
      if (this.selectionChangedAt === null) this.selectionChangedAt = Date.now();
      this.scheduleTouchBar();
      return;
    }

    this.clearSelectionSettleTimer();
    this.bar.style.bottom = "";
    delete this.bar.dataset.touch;
    this.bar.style.display = "flex";
    this.positionRead.schedule();
  }

  private isTouchSelection(): boolean {
    if (this.lastPointerType === "touch") return true;
    if (this.lastPointerType === "mouse" || this.lastPointerType === "pen") return false;
    try {
      return typeof window !== "undefined" && window.matchMedia("(pointer: coarse)").matches;
    } catch {
      return false;
    }
  }

  private lostFocus(): boolean {
    return this.editorLostFocus && this.view.editable;
  }

  private scheduleTouchBar(): void {
    this.clearSelectionSettleTimer();
    if (this.pointerDown || (!this.lastRange && !this.lastQuote) || this.lostFocus()) return;

    const elapsed = this.selectionChangedAt === null ? 0 : Date.now() - this.selectionChangedAt;
    this.selectionSettleTimer = setTimeout(
      () => {
        if (this.destroyed) return;
        this.selectionSettleTimer = null;
        if (
          this.pointerDown ||
          this.lostFocus() ||
          this.definedRange ||
          !this.isTouchSelection() ||
          (this.lastQuote === undefined &&
            (!isRangeValid(this.view, this.lastRange) ||
              !offersActions(this.view, this.lastRange, this.defines)))
        ) {
          return;
        }
        this.bar.dataset.touch = "true";
        this.bar.style.left = "";
        this.bar.style.top = "";
        this.bar.style.display = "flex";
        if (this.lastQuote !== undefined) this.positionRead.schedule();
      },
      Math.max(0, TOUCH_SELECTION_SETTLE_DELAY - elapsed)
    );
  }

  private clearSelectionSettleTimer(): void {
    if (this.selectionSettleTimer === null) return;
    clearTimeout(this.selectionSettleTimer);
    this.selectionSettleTimer = null;
  }

  private hideBar(): void {
    this.positionRead.cancel();
    this.clearSelectionSettleTimer();
    this.bar.style.display = "none";
  }

  act(kind: BarActionKind, range: MarkRange | null): boolean {
    if (!isRangeValid(this.view, range)) return false;
    if (kind === "define") {
      const onDefine = this.options.onDefine;
      if (!onDefine || !holdsText(this.view, range)) return false;
      this.definedRange = range;
      this.hideBar();
      onDefine();
      return true;
    }
    if (this.view.editable) {
      void this.runAction(kind, range);
      return true;
    }
    if (kind !== "comment" || accessOf(this.view) !== "comment" || !holdsText(this.view, range)) {
      return false;
    }
    void this.reportQuoteComment(range);
    return true;
  }

  private async reportQuoteComment(range: MarkRange): Promise<void> {
    try {
      await this.options.onMarkAction?.({ kind: "quote-comment", from: range.from, to: range.to });
    } catch (error) {
      console.warn("[@sjawhar/proof-editor] onMarkAction(quote-comment) rejected", error);
    }
  }

  private async runAction(kind: SelectionBarActionKind, range: MarkRange): Promise<void> {
    const quote = this.view.state.doc.textBetween(range.from, range.to, "\n", "\n");
    let markId: string;

    if (kind === "comment") {
      markId = comment(this.view, quote, this.options.by, "", range).id;
    } else if (kind === "suggest") {
      const mark = suggestReplace(this.view, quote, this.options.by, "", range);
      if (!mark) return;
      markId = mark.id;
    } else {
      const created = createAskMark(this.view, range, this.options.by);
      if (!created) return;
      markId = created.id;
    }

    const onMarkAction = this.options.onMarkAction;
    if (!onMarkAction) return;

    const action: MarkAction = {
      kind,
      markId,
      quote,
      from: range.from,
      to: range.to,
      placement: placementOf(this.view.state.doc, range, quote),
    };
    try {
      await onMarkAction(action);
    } catch (error) {
      if (kind === "ask") removeAskMark(this.view, markId);
      else deleteMark(this.view, markId);
      console.warn(
        `[@sjawhar/proof-editor] onMarkAction(${kind}) rejected; removed the local mark`,
        error
      );
    }
  }

  private buildButtons(): void {
    this.bar.innerHTML = "";

    const makeButton = (label: string, action: BarActionKind | (() => void)) => {
      const button = createButton(document, { label, look: "selection-bar" });
      button.addEventListener("pointerdown", (event) => {
        event.preventDefault();
        event.stopPropagation();
      });
      button.addEventListener(
        "click",
        typeof action === "function"
          ? action
          : () => {
              this.act(
                action,
                isRangeValid(this.view, this.lastRange)
                  ? this.lastRange
                  : getSelectionRange(this.view)
              );
            }
      );
      return button;
    };

    this.commentButton = makeButton("Comment", "comment");
    this.bar.appendChild(this.commentButton);
    this.editButtons.push(makeButton("Suggest", "suggest"), makeButton("Ask", "ask"));
    for (const button of this.editButtons) this.bar.appendChild(button);
    if (this.defines) this.bar.appendChild(makeButton("Define", "define"));
    const quote = this.options.onQuoteReply;
    if (quote !== undefined) {
      const quoteSelection = () => {
        const range = documentQuoteRange(this.view.dom);
        if (range === undefined) return;
        this.hideBar();
        quote(this.view, range);
      };
      const button = makeButton("Quote reply", quoteSelection);
      button.addEventListener(
        "touchend",
        (event) => {
          if (!event.cancelable || event.touches.length !== 0 || event.changedTouches.length !== 1) {
            return;
          }
          const touch = event.changedTouches.item(0);
          if (touch === null) return;
          const hit = button.ownerDocument.elementFromPoint(touch.clientX, touch.clientY);
          if (!button.contains(hit)) return;
          event.preventDefault();
          quoteSelection();
        },
        { passive: false }
      );
      this.quoteButton = button;
      const shortcut = document.createElement("kbd");
      shortcut.textContent = "q";
      shortcut.setAttribute("aria-hidden", "true");
      this.quoteShortcut = shortcut;
      this.quoteButton.append(" ", shortcut);
      this.bar.appendChild(this.quoteButton);
    }
  }
}

export function commentOnSelection(view: EditorView): boolean {
  return controllers.get(view)?.act("comment", getSelectionRange(view)) ?? false;
}

export function defineSelection(view: EditorView): boolean {
  return controllers.get(view)?.act("define", selectionToDefine(view)) ?? false;
}

export function setAccess(view: EditorView, access: ProofEditorAccess): void {
  accesses.set(view, access);
}

export const dispatchActionBarPlugin = (options: ActionBarOptions) =>
  $prose(() => {
    return new Plugin({
      key: actionBarKey,
      view(view) {
        return new ActionBarController(view, options);
      },
    });
  });
