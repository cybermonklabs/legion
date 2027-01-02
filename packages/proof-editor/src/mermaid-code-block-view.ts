import { createButton } from "@legion/design/dom";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { BLOCK_ID_DOM_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { type MermaidDrawer, type MermaidDrawing, showMermaidSvg } from "./mermaid-svg";
import { overflows, resizeObserverOf, type ScrollerLabels } from "./scroller-names";

export const EDIT_REDRAW_DELAY_MS = 300;

const EDITOR_SHEET =
  "svg{display:block;flex:none;margin:auto;height:auto;width:clamp(calc(var(--proof-mermaid-width,100%) * 0.8),100%,var(--proof-mermaid-width,100%))}";

const PIXELS = /^\s*(\d+(?:\.\d+)?)(?:px)?\s*$/;

type FrameState = "drawing" | "drawn" | "refused" | "unavailable";

const OPEN_LABEL = "Show whole diagram";

const CLOSE_LABEL = "Show less";

function naturalWidth(svg: SVGSVGElement): number | null {
  const width = PIXELS.exec(svg.getAttribute("width") ?? "")?.[1];
  const fromBox = (svg.getAttribute("viewBox") ?? "").trim().split(/[\s,]+/)[2];
  const natural = Number(width ?? fromBox);
  return Number.isFinite(natural) && natural > 0 ? natural : null;
}

const MERMAID_LANGUAGE = "mermaid";

const mermaidCodeBlockKey = new PluginKey("mermaid-code-block");

const FRAME_CLASS = "proof-mermaid-frame";

const DRAWING_EVENTS: ReadonlySet<string> = new Set([
  "beforeinput",
  "copy",
  "cut",
  "dragstart",
  "keydown",
  "keypress",
  "mousedown",
  "paste",
]);

function drawingOf(node: Node | null): Element | null {
  let scan = node;
  while (scan !== null) {
    const element = scan.nodeType === 1 ? (scan as Element) : scan.parentElement;
    const frame = element?.closest(`.${FRAME_CLASS}`);
    if (frame) return frame;
    const root = scan.getRootNode();
    scan = "host" in root ? (root as ShadowRoot).host : null;
  }
  return null;
}

function selectionInDrawing(view: EditorView): boolean {
  const root = view.root as Partial<Pick<Document, "getSelection">>;
  const selection = root.getSelection?.() ?? view.dom.ownerDocument.getSelection();
  if (!selection) return false;
  return [selection.anchorNode, selection.focusNode].some((node) => {
    const frame = drawingOf(node);
    return frame !== null && view.dom.contains(frame);
  });
}

function holdKeyInDrawing(view: EditorView): boolean {
  return selectionInDrawing(view);
}

function holdEditInDrawing(view: EditorView, event: Event): boolean {
  if (!selectionInDrawing(view)) return false;
  event.preventDefault();
  return true;
}

const READER_INPUT_MS = 500;

const READER_INPUTS = ["keydown", "pointercancel", "pointerdown", "pointerup"] as const;

const SELECTING_KEYS: ReadonlySet<string> = new Set([
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
  "ArrowUp",
  "End",
  "Home",
  "PageDown",
  "PageUp",
]);

function selectingInput(event: Event): boolean {
  if (event.type !== "keydown") return true;
  const { ctrlKey, key, metaKey } = event as KeyboardEvent;
  return SELECTING_KEYS.has(key) || ((ctrlKey || metaKey) && key.toLowerCase() === "a");
}

interface Box {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

type PositionalComposedRanges = (this: Selection, ...shadowRoots: ShadowRoot[]) => StaticRange[];

function composedRange(selection: Selection, shadow: ShadowRoot): StaticRange | undefined {
  if (typeof selection.getComposedRanges !== "function") return undefined;
  try {
    return selection.getComposedRanges({ shadowRoots: [shadow] })[0];
  } catch {
    try {
      return (selection.getComposedRanges as PositionalComposedRanges).call(selection, shadow)[0];
    } catch {
      return undefined;
    }
  }
}

function movingEndBox(
  document: Document,
  selected: StaticRange,
  backward: boolean
): Box | undefined {
  const node = backward ? selected.startContainer : selected.endContainer;
  if (node.nodeType !== 3) return undefined;
  const range = document.createRange();
  try {
    if (backward) {
      range.setStart(node, selected.startOffset);
      range.setEnd(
        node,
        selected.endContainer === node ? selected.endOffset : (node.textContent?.length ?? 0)
      );
    } else {
      range.setStart(node, selected.startContainer === node ? selected.startOffset : 0);
      range.setEnd(node, selected.endOffset);
    }
  } catch {
    return undefined;
  }
  const rects = range.getClientRects();
  const rect = backward ? rects[0] : rects[rects.length - 1];
  return rect !== undefined && rect.width > 0 && rect.height > 0 ? rect : undefined;
}

function clientBox(element: HTMLElement): Box {
  const box = element.getBoundingClientRect();
  const left = box.left + element.clientLeft;
  const top = box.top + element.clientTop;
  return { bottom: top + element.clientHeight, left, right: left + element.clientWidth, top };
}

function outside(found: Box, room: Box): boolean {
  return (
    found.bottom <= room.top ||
    found.top >= room.bottom ||
    found.right <= room.left ||
    found.left >= room.right
  );
}

function scrollInto(start: number, end: number, roomStart: number, roomEnd: number): number {
  if (start < roomStart || end - start > roomEnd - roomStart) return start - roomStart;
  return end > roomEnd ? end - roomEnd : 0;
}

function syncDiagramTabStop(preview: HTMLElement, canTab: boolean): void {
  if (canTab) {
    if (preview.tabIndex !== 0) preview.tabIndex = 0;
  } else {
    preview.removeAttribute("tabindex");
  }
}

class MermaidCodeBlockView implements NodeView {
  readonly dom: HTMLDivElement;
  readonly contentDOM: HTMLElement;

  private readonly frame: HTMLDivElement;
  private readonly preview: HTMLDivElement;
  private readonly status: HTMLDivElement;
  private readonly opener: HTMLButtonElement;
  private readonly sourceDetails: HTMLDetailsElement;
  private readonly sourceSummary: HTMLElement;
  private readonly pre: HTMLPreElement;
  private currentLanguage = "";
  private currentSource = "";
  private cancelRequest: (() => void) | undefined;
  private redrawTimer: number | undefined;
  private readonly sizes: ResizeObserver | undefined;
  private observedSvg: Element | null = null;
  private destroyed = false;
  private opened = false;
  private readonly document: Document;
  private readonly pointersDown = new Set<number>();
  private readerInputAt = Number.NEGATIVE_INFINITY;
  private readonly noteReaderInput = (event: Event) => {
    if (!selectingInput(event)) return;
    this.readerInputAt = performance.now();
    if (event.type === "keydown") return;
    const { pointerId } = event as PointerEvent;
    if (event.type === "pointerdown") this.pointersDown.add(pointerId);
    else this.pointersDown.delete(pointerId);
  };
  private readonly revealFound = (event: Event) => {
    if (
      event.target === this.document &&
      this.pointersDown.size === 0 &&
      performance.now() - this.readerInputAt >= READER_INPUT_MS
    ) {
      this.revealSelectedDrawing();
    }
  };

  constructor(
    node: ProseMirrorNode,
    private readonly view: EditorView,
    private readonly drawMermaid: MermaidDrawer | undefined,
    private readonly scrollerLabels: ScrollerLabels | undefined
  ) {
    const document = view.dom.ownerDocument;
    this.document = document;
    this.dom = document.createElement("div");
    this.dom.className = "proof-code-block";

    this.frame = document.createElement("div");
    this.frame.className = FRAME_CLASS;
    this.frame.hidden = drawMermaid === undefined;
    this.frame.setAttribute("contenteditable", "false");

    this.preview = document.createElement("div");
    this.preview.className = "proof-mermaid-preview";
    this.preview.hidden = true;
    this.preview.setAttribute("contenteditable", "false");

    this.status = document.createElement("div");
    this.status.className = "proof-mermaid-status";
    this.status.hidden = true;
    this.status.setAttribute("contenteditable", "false");

    this.opener = createButton(document, { label: OPEN_LABEL, look: "secondary" });
    this.opener.classList.add("proof-mermaid-open");
    this.opener.hidden = true;
    this.opener.setAttribute("aria-expanded", "false");
    this.opener.addEventListener("click", () => this.setOpened(!this.opened));
    this.frame.append(this.opener, this.preview, this.status);

    this.sourceDetails = document.createElement("details");
    this.sourceDetails.className = "proof-mermaid-source";
    this.sourceDetails.open = true;

    this.sourceSummary = document.createElement("summary");
    this.sourceSummary.className = "proof-mermaid-source-summary";
    this.sourceSummary.textContent = "Mermaid source";
    this.sourceSummary.setAttribute("contenteditable", "false");

    this.pre = document.createElement("pre");
    this.pre.className = "proof-code-block-pre";

    this.contentDOM = document.createElement("code");

    this.pre.appendChild(this.contentDOM);
    this.sourceDetails.append(this.sourceSummary);
    this.dom.append(this.pre);

    const ResizeObs = resizeObserverOf(view);
    if (ResizeObs !== undefined) {
      this.sizes = new ResizeObs(() => this.syncSizes());
      this.sizes.observe(this.dom);
      this.sizes.observe(this.preview);
      this.sizes.observe(this.pre);
      this.sizes.observe(this.contentDOM);
    }

    this.update(node);
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type.name !== "code_block") return false;

    const blockId = blockIdOf(node);
    if (this.dom.getAttribute(BLOCK_ID_DOM_ATTR) !== blockId) {
      if (blockId === null) this.dom.removeAttribute(BLOCK_ID_DOM_ATTR);
      else this.dom.setAttribute(BLOCK_ID_DOM_ATTR, blockId);
    }

    const language: unknown = node.attrs.language;
    const nextLanguage = typeof language === "string" ? language.trim().toLowerCase() : "";
    const nextSource = node.textContent;
    if (nextLanguage === this.currentLanguage && nextSource === this.currentSource) return true;

    const wasMermaid = this.currentLanguage === MERMAID_LANGUAGE;
    this.currentLanguage = nextLanguage;
    this.currentSource = nextSource;
    this.pre.dataset.language = nextLanguage;

    if (nextLanguage !== MERMAID_LANGUAGE) {
      if (wasMermaid) this.showPlainLayout();
    } else if (!wasMermaid) {
      this.showMermaidLayout();
      this.requestDrawing();
    } else {
      window.clearTimeout(this.redrawTimer);
      this.redrawTimer = window.setTimeout(() => {
        this.redrawTimer = undefined;
        this.requestDrawing();
      }, EDIT_REDRAW_DELAY_MS);
    }
    queueMicrotask(() => {
      if (!this.destroyed) this.syncSizes();
    });
    return true;
  }

  stopEvent(event: Event): boolean {
    const target = event.target as Node | null;
    if (typeof target?.nodeType !== "number") return false;
    if (this.sourceSummary.contains(target) || this.opener.contains(target)) return true;
    return this.frame.contains(target) && DRAWING_EVENTS.has(event.type);
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (mutation.type === "selection") return drawingOf(mutation.target) === this.frame;
    return !this.contentDOM.contains(mutation.target);
  }

  destroy(): void {
    this.destroyed = true;
    this.stopDrawing();
    this.sizes?.disconnect();
    this.observedSvg = null;
    this.listenForFinds(false);
  }

  private listenForFinds(on: boolean): void {
    const change = on ? "addEventListener" : "removeEventListener";
    this.document[change]("selectionchange", this.revealFound, true);
    for (const type of READER_INPUTS) this.document[change](type, this.noteReaderInput, true);
    if (!on) this.pointersDown.clear();
  }

  private revealSelectedDrawing(): void {
    const shadow = this.preview.shadowRoot;
    if (this.destroyed || this.preview.hidden || !this.preview.isConnected || !shadow) return;
    const selection = this.document.getSelection();
    const focusNode = selection?.focusNode;
    if (
      !selection ||
      !focusNode ||
      !(this.frame.contains(focusNode) || shadow.contains(focusNode))
    ) {
      return;
    }
    const range = composedRange(selection, shadow);
    if (range === undefined || range.collapsed) return;
    const backward = selection.direction === "backward";
    const node = backward ? range.startContainer : range.endContainer;
    const element = node.nodeType === 1 ? (node as Element) : node.parentElement;
    if (!element || !shadow.contains(element)) return;
    const measure = () =>
      movingEndBox(this.document, range, backward) ?? element.getBoundingClientRect();
    const found = measure();
    const room = clientBox(this.preview);
    if (
      room.right <= room.left ||
      room.bottom <= room.top ||
      found.right <= found.left ||
      found.bottom <= found.top ||
      !outside(found, room)
    ) {
      return;
    }
    element.scrollIntoView({ block: "nearest", inline: "nearest" });
    const shown = measure();
    const inside = clientBox(this.preview);
    this.preview.scrollLeft += scrollInto(shown.left, shown.right, inside.left, inside.right);
    this.preview.scrollTop += scrollInto(shown.top, shown.bottom, inside.top, inside.bottom);
  }

  private showMermaidLayout(): void {
    this.dom.classList.add("proof-mermaid-block");
    this.frame.dataset.state = "drawing" satisfies FrameState;
    this.setOpened(false);
    this.sourceDetails.append(this.pre);
    this.dom.replaceChildren(this.frame, this.sourceDetails);
  }

  private showPlainLayout(): void {
    this.stopDrawing();
    this.dom.classList.remove("proof-mermaid-block");
    this.unobserveSvg();
    this.clearPreview();
    this.setOpened(false);
    this.dom.replaceChildren(this.pre);
  }

  private clearPreview(): void {
    if (this.opened && !this.frame.style.height) {
      this.frame.style.height = `${this.frame.offsetHeight}px`;
    }
    this.listenForFinds(false);
    this.preview.shadowRoot?.replaceChildren();
    this.preview.hidden = true;
    this.status.hidden = true;
    this.status.textContent = "";
  }

  private setOpened(opened: boolean): void {
    this.opened = opened;
    if (!opened) this.frame.style.removeProperty("height");
    this.frame.toggleAttribute("data-open", opened);
    this.opener.setAttribute("aria-expanded", String(opened));
    this.opener.textContent = opened ? CLOSE_LABEL : OPEN_LABEL;
    this.syncOpener();
  }

  private requestDrawing(): void {
    this.cancelPendingRequest();
    if (this.drawMermaid === undefined) return;
    const source = this.currentSource;
    this.cancelRequest = this.drawMermaid(source, (drawing) => {
      if (
        !this.destroyed &&
        this.currentLanguage === MERMAID_LANGUAGE &&
        this.currentSource === source
      ) {
        this.show(drawing);
      }
    });
  }

  private cancelPendingRequest(): void {
    const cancel = this.cancelRequest;
    this.cancelRequest = undefined;
    cancel?.();
  }

  private stopDrawing(): void {
    window.clearTimeout(this.redrawTimer);
    this.redrawTimer = undefined;
    this.cancelPendingRequest();
  }

  private show(drawing: MermaidDrawing): void {
    this.unobserveSvg();
    let state: FrameState;
    if ("svg" in drawing) {
      showMermaidSvg(this.preview, drawing.svg, EDITOR_SHEET);
      this.frame.style.removeProperty("height");
      this.listenForFinds(true);
      this.preview.hidden = false;
      this.status.hidden = true;
      this.status.textContent = "";
      state = "drawn";
      const svg = this.preview.shadowRoot?.querySelector("svg");
      if (svg) {
        const natural = naturalWidth(svg);
        if (natural !== null) svg.style.setProperty("--proof-mermaid-width", `${natural}px`);
        if (this.sizes !== undefined) {
          this.sizes.observe(svg);
          this.observedSvg = svg;
        }
      }
    } else if ("error" in drawing) {
      this.clearPreview();
      this.status.textContent = drawing.error;
      this.status.hidden = false;
      state = "refused";
    } else {
      this.clearPreview();
      state = "unavailable";
    }
    this.frame.dataset.state = state;
    if (this.observedSvg === null) this.syncSizes();
    else this.syncOpener();
  }

  private unobserveSvg(): void {
    if (this.observedSvg !== null) {
      this.sizes?.unobserve(this.observedSvg);
      this.observedSvg = null;
    }
  }

  private syncSizes(): void {
    const diagramScrolls = !this.preview.hidden && overflows(this.preview);
    this.syncScrollBoxName(this.preview, this.scrollerLabels?.diagram, diagramScrolls);
    syncDiagramTabStop(this.preview, diagramScrolls && !this.view.editable);
    const codeLabel = this.scrollerLabels?.code;
    this.syncScrollBoxName(this.pre, codeLabel, Boolean(codeLabel) && overflows(this.pre));
    this.syncOpener();
  }

  private syncOpener(): void {
    const tall =
      this.opened ||
      (!this.preview.hidden && this.preview.scrollHeight > this.frame.clientHeight + 1);
    if (this.opener.hidden === tall) this.opener.hidden = !tall;
  }

  private syncScrollBoxName(
    element: HTMLElement,
    label: string | undefined,
    scrolls: boolean
  ): void {
    if (label && scrolls) {
      if (element.getAttribute("aria-label") !== label) element.setAttribute("aria-label", label);
      if (element.getAttribute("role") !== "region") element.setAttribute("role", "region");
    } else {
      element.removeAttribute("aria-label");
      element.removeAttribute("role");
    }
  }
}

export function mermaidCodeBlockPlugin(
  drawMermaid: MermaidDrawer | undefined,
  scrollerLabels?: ScrollerLabels
) {
  return $prose(
    () =>
      new Plugin({
        key: mermaidCodeBlockKey,
        props: {
          handleDOMEvents: {
            beforeinput: holdEditInDrawing,
            cut: holdEditInDrawing,
            keydown: holdKeyInDrawing,
            keypress: holdKeyInDrawing,
            paste: holdEditInDrawing,
          },
          nodeViews: {
            code_block: (node, view) =>
              new MermaidCodeBlockView(node, view, drawMermaid, scrollerLabels),
          },
        },
        view(editor) {
          let editable = editor.editable;
          return {
            update(view) {
              if (editable === view.editable) return;
              editable = view.editable;
              for (const preview of view.dom.querySelectorAll<HTMLElement>(
                ".proof-mermaid-preview"
              )) {
                if (preview.closest(".ProseMirror") === view.dom) {
                  syncDiagramTabStop(preview, !editable && !preview.hidden && overflows(preview));
                }
              }
            },
          };
        },
      })
  );
}
