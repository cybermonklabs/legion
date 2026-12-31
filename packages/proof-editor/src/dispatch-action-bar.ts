import { createButton } from "@legion/design/dom";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createCellsApartNotice } from "./cells-apart-notice";
import { pressOnDefinedWords, selectionToDefine } from "./define-press";
import type { MarkAction, SelectionBarActionKind } from "./dispatch-marks";
import { createFrameRead } from "./frame-read";
import { coordsOutsideFolds } from "./outliner-folds";
import { createRecordMark, placementOfRanges, removeRecordMark } from "./record-mark-retype";
import { oneRun, quoteOf, selectedText, severalCells, type TextRanges } from "./selected-text";

const actionBarKey = new PluginKey("dispatch-action-bar");
const MARGIN = 12;
const TOUCH_SELECTION_SETTLE_DELAY = 400;

export interface ActionBarOptions {
  by: string;
  onMarkAction?: (action: MarkAction) => void | Promise<void>;
  onDefine?: () => void;
}

type BarActionKind = SelectionBarActionKind | "define";

export type ProofEditorAccess = "edit" | "comment" | "read";

function getSelectionRange(view: EditorView): MarkRange | null {
  const { from, to } = view.state.selection;
  if (from === to) return null;
  return { from, to };
}

function isRangeValid(view: EditorView, ranges: TextRanges | null): ranges is TextRanges {
  if (!ranges) return false;
  const { size } = view.state.doc.content;
  return ranges.every(({ from, to }) => from >= 0 && to > from && to <= size);
}

function getAnchorBox(view: EditorView, ranges: TextRanges) {
  const ends = ranges.flatMap(({ from, to }) => [from, to]);
  const boxes = ends.map((end) => coordsOutsideFolds(view, end));
  return {
    top: Math.min(...boxes.map((box) => box.top)),
    bottom: Math.max(...boxes.map((box) => box.bottom)),
    left: Math.min(...boxes.map((box) => box.left)),
    right: Math.max(...boxes.map((box) => box.right)),
  };
}

export function positionBar(bar: HTMLElement, view: EditorView, range: TextRanges): void {
  try {
    const anchorBox = getAnchorBox(view, range);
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
    bar.style.top = `${top}px`;
  } catch {}
}

const controllers = new WeakMap<EditorView, ActionBarController>();
const accesses = new WeakMap<EditorView, ProofEditorAccess>();

function accessOf(view: EditorView): ProofEditorAccess {
  if (view.editable) return "edit";
  return accesses.get(view) === "comment" ? "comment" : "read";
}

function holdsText(view: EditorView, ranges: TextRanges): boolean {
  const { doc } = view.state;
  return ranges.some(({ from, to }) => doc.textBetween(from, to, "", "").trim() !== "");
}

function offersActions(view: EditorView, range: TextRanges, defines: boolean): boolean {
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
  private lastRange: TextRanges | null = null;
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
  private suggestButton: HTMLButtonElement | undefined;
  private readonly cellsApart: ReturnType<typeof createCellsApartNotice>;
  private definedRange: MarkRange | null = null;
  private readonly positionRead = createFrameRead(() => {
    if (
      this.destroyed ||
      this.bar.style.display === "none" ||
      this.isTouchSelection() ||
      !isRangeValid(this.view, this.lastRange)
    ) {
      return;
    }
    positionBar(this.bar, this.view, this.lastRange);
  });

  private readonly handleSelectionChange = () => {
    const range = selectedText(this.view.state);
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

  private readonly handleScroll = () => {
    if (this.lastRange && !this.isTouchSelection())
      positionBar(this.bar, this.view, this.lastRange);
  };

  constructor(view: EditorView, options: ActionBarOptions) {
    this.view = view;
    this.options = options;
    this.defines = options.onDefine !== undefined;
    this.bar = document.createElement("div");
    this.bar.className = "dispatch-action-bar";
    this.bar.style.display = "none";
    this.cellsApart = createCellsApartNotice(this.bar);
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
    for (const button of this.editButtons) button.hidden = access !== "edit";
    if (this.commentButton) this.commentButton.hidden = access === "read";
    if (this.suggestButton) this.suggestButton.hidden ||= severalCells(view.state);
    this.cellsApart.keepOnlyFor(access === "comment" ? view.state.selection : null);
    const range = selectedText(view.state);
    if (!sameRange(getSelectionRange(view), this.definedRange)) this.definedRange = null;
    if (
      !range ||
      this.definedRange ||
      this.lostFocus() ||
      !offersActions(view, range, this.defines)
    ) {
      this.lastRange = range;
      this.hideBar();
      return;
    }

    this.lastRange = range;
    if (this.isTouchSelection()) {
      this.bar.dataset.touch = "true";
      if (this.selectionChangedAt === null) this.selectionChangedAt = Date.now();
      this.scheduleTouchBar();
      return;
    }

    this.clearSelectionSettleTimer();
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
    if (this.pointerDown || !this.lastRange || this.lostFocus()) return;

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
          !isRangeValid(this.view, this.lastRange) ||
          !offersActions(this.view, this.lastRange, this.defines)
        ) {
          return;
        }
        this.bar.dataset.touch = "true";
        this.bar.style.left = "";
        this.bar.style.top = "";
        this.bar.style.display = "flex";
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

  act(kind: BarActionKind, range: TextRanges | null): boolean {
    if (!isRangeValid(this.view, range)) return false;
    if (kind === "suggest" && severalCells(this.view.state)) return false;
    if (kind === "define") {
      const onDefine = this.options.onDefine;
      const defined = getSelectionRange(this.view);
      if (!onDefine || !defined || !holdsText(this.view, [defined])) return false;
      this.definedRange = defined;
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
    const run = oneRun(this.view.state.doc, range);
    if (run) {
      void this.reportQuoteComment(run);
    } else {
      this.cellsApart.show(this.view.state.selection);
      this.positionRead.schedule();
    }
    return true;
  }

  private async reportQuoteComment(range: MarkRange): Promise<void> {
    try {
      await this.options.onMarkAction?.({ kind: "quote-comment", from: range.from, to: range.to });
    } catch (error) {
      console.warn("[@sjawhar/proof-editor] onMarkAction(quote-comment) rejected", error);
    }
  }

  private async runAction(kind: SelectionBarActionKind, range: TextRanges): Promise<void> {
    const quote = quoteOf(this.view.state.doc, range);
    const markId = createRecordMark(this.view, kind, range, quote, this.options.by);
    if (markId === null) return;

    const onMarkAction = this.options.onMarkAction;
    if (!onMarkAction) return;

    const action: MarkAction = {
      kind,
      markId,
      quote,
      from: range[0].from,
      to: range[range.length - 1].to,
      placement: placementOfRanges(this.view.state.doc, range, quote),
    };
    try {
      await onMarkAction(action);
    } catch (error) {
      removeRecordMark(this.view, markId);
      console.warn(
        `[@sjawhar/proof-editor] onMarkAction(${kind}) rejected; removed the local mark`,
        error
      );
    }
  }

  private buildButtons(): void {
    this.bar.innerHTML = "";

    const makeButton = (label: string, kind: BarActionKind) => {
      const button = createButton(document, { label, look: "selection-bar" });
      button.addEventListener("pointerdown", (event) => {
        event.preventDefault();
        event.stopPropagation();
      });
      button.addEventListener("click", () => {
        this.act(
          kind,
          isRangeValid(this.view, this.lastRange) ? this.lastRange : selectedText(this.view.state)
        );
      });
      return button;
    };

    this.commentButton = makeButton("Comment", "comment");
    this.bar.appendChild(this.commentButton);
    this.suggestButton = makeButton("Suggest", "suggest");
    this.editButtons.push(this.suggestButton, makeButton("Ask", "ask"));
    for (const button of this.editButtons) this.bar.appendChild(button);
    if (this.defines) this.bar.appendChild(makeButton("Define", "define"));
  }
}

export function commentOnSelection(view: EditorView): boolean {
  return controllers.get(view)?.act("comment", selectedText(view.state)) ?? false;
}

export function defineSelection(view: EditorView): boolean {
  const range = selectionToDefine(view);
  return controllers.get(view)?.act("define", range && [range]) ?? false;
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
