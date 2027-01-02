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

function naturalWidth(svg: SVGSVGElement): number | null {
  const width = PIXELS.exec(svg.getAttribute("width") ?? "")?.[1];
  const fromBox = (svg.getAttribute("viewBox") ?? "").trim().split(/[\s,]+/)[2];
  const natural = Number(width ?? fromBox);
  return Number.isFinite(natural) && natural > 0 ? natural : null;
}

const MERMAID_LANGUAGE = "mermaid";

const mermaidCodeBlockKey = new PluginKey("mermaid-code-block");

class MermaidCodeBlockView implements NodeView {
  readonly dom: HTMLDivElement;
  readonly contentDOM: HTMLElement;

  private readonly frame: HTMLDivElement;
  private readonly preview: HTMLDivElement;
  private readonly status: HTMLDivElement;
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

  constructor(
    node: ProseMirrorNode,
    view: EditorView,
    private readonly drawMermaid: MermaidDrawer | undefined,
    private readonly scrollerLabels: ScrollerLabels | undefined
  ) {
    const document = view.dom.ownerDocument;
    this.dom = document.createElement("div");
    this.dom.className = "proof-code-block";

    this.frame = document.createElement("div");
    this.frame.className = "proof-mermaid-frame";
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
    this.frame.append(this.preview, this.status);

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

    if (
      (this.scrollerLabels?.diagram !== undefined && this.scrollerLabels.diagram !== "") ||
      (this.scrollerLabels?.code !== undefined && this.scrollerLabels.code !== "")
    ) {
      const ResizeObs = resizeObserverOf(view);
      if (ResizeObs !== undefined) {
        this.sizes = new ResizeObs(() => this.syncScrollerNames());
        this.sizes.observe(this.dom);
        this.sizes.observe(this.preview);
        this.sizes.observe(this.pre);
        this.sizes.observe(this.contentDOM);
      }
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
      if (!this.destroyed) this.syncScrollerNames();
    });
    return true;
  }

  stopEvent(event: Event): boolean {
    return event.target instanceof Node && this.sourceSummary.contains(event.target);
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (mutation.type === "selection") return false;
    return !this.contentDOM.contains(mutation.target);
  }

  destroy(): void {
    this.destroyed = true;
    this.stopDrawing();
    this.sizes?.disconnect();
    this.observedSvg = null;
  }

  private showMermaidLayout(): void {
    this.dom.classList.add("proof-mermaid-block");
    this.frame.dataset.state = "drawing" satisfies FrameState;
    this.sourceDetails.append(this.pre);
    this.dom.replaceChildren(this.frame, this.sourceDetails);
  }

  private showPlainLayout(): void {
    this.stopDrawing();
    this.dom.classList.remove("proof-mermaid-block");
    this.unobserveSvg();
    this.clearPreview();
    this.dom.replaceChildren(this.pre);
  }

  private clearPreview(): void {
    this.preview.shadowRoot?.replaceChildren();
    this.preview.hidden = true;
    this.status.hidden = true;
    this.status.textContent = "";
  }

  private requestDrawing(): void {
    this.cancelPendingRequest();
    if (this.drawMermaid === undefined) return;
    this.cancelRequest = this.drawMermaid(this.currentSource, (drawing) => this.show(drawing));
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
      this.preview.hidden = false;
      this.status.hidden = true;
      this.status.textContent = "";
      state = "drawn";
      const svg = this.preview.shadowRoot?.querySelector("svg") ?? null;
      const natural = svg === null ? null : naturalWidth(svg);
      if (natural !== null) svg?.style.setProperty("--proof-mermaid-width", `${natural}px`);
      if (svg !== null && this.sizes !== undefined) {
        this.sizes.observe(svg);
        this.observedSvg = svg;
      }
    } else if ("error" in drawing) {
      this.preview.shadowRoot?.replaceChildren();
      this.preview.hidden = true;
      this.status.textContent = drawing.error;
      this.status.hidden = false;
      state = "refused";
    } else {
      this.clearPreview();
      state = "unavailable";
    }
    this.frame.dataset.state = state;
    if (this.observedSvg === null) this.syncScrollerNames();
  }

  private unobserveSvg(): void {
    if (this.observedSvg !== null) {
      this.sizes?.unobserve(this.observedSvg);
      this.observedSvg = null;
    }
  }

  private syncScrollerNames(): void {
    this.syncScrollBoxName(this.preview, this.scrollerLabels?.diagram, !this.preview.hidden);
    this.syncScrollBoxName(this.pre, this.scrollerLabels?.code, true);
  }

  private syncScrollBoxName(
    element: HTMLElement,
    label: string | undefined,
    active: boolean
  ): void {
    if (label !== undefined && label !== "" && active && overflows(element)) {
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
          nodeViews: {
            code_block: (node, view) =>
              new MermaidCodeBlockView(node, view, drawMermaid, scrollerLabels),
          },
        },
      })
  );
}
