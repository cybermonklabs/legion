import {
  type Attrs,
  type DOMOutputSpec,
  DOMSerializer,
  type Mark,
  type Node as ProseMirrorNode,
  type Schema,
} from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "./document-json";
import { BLOCK_ID_DOM_ATTR, blockIdOfElement } from "./editor/schema/block-ids";
import { isTaskFormCommentParagraph } from "./task-form-comment";

export interface TextDecoration {
  blockIndex: number;
  range?: { from: number; to: number };
  className: string;
}

export interface BlockWidget {
  blockIndex: number;
  offset?: number;
  text: string;
  className: string;
}

export interface ChangeDecorations {
  text: readonly TextDecoration[];
  widgets: readonly BlockWidget[];
}

export interface BlockMark {
  readonly blockId: string;
  readonly className: string;
  readonly title?: string;
}

export type RenderSpecWithAttrs = (
  doc: Document,
  structure: DOMOutputSpec,
  xmlNS: string | null,
  blockArraysIn: Attrs
) => { dom: HTMLElement; contentDOM?: HTMLElement };

export interface DrawDisplayTreeOptions {
  schema: Schema;
  serializer?: DOMSerializer;
  document?: Document;
  blockIds?: readonly (string | null | undefined)[];
  blockMarks?: readonly BlockMark[];
  activeMarks?: ReadonlySet<string>;
  activeBlocks?: ReadonlySet<string>;
  changeDecorations?: ChangeDecorations;
}

interface TopLevelBlock {
  node: ProseMirrorNode;
  start: number;
}

function topLevelBlocks(doc: ProseMirrorNode): TopLevelBlock[] {
  const blocks: TopLevelBlock[] = [];
  doc.forEach((node, offset) => {
    blocks.push({ node, start: offset });
  });
  return blocks;
}

interface TextRun {
  offset: number;
  length: number;
  position: number;
}

function textRuns(block: TopLevelBlock): TextRun[] {
  const runs: TextRun[] = [];
  let offset = 0;
  block.node.descendants((node, pos) => {
    if (node.isText) {
      const length = node.text?.length ?? 0;
      runs.push({ offset, length, position: block.start + 1 + pos });
      offset += length;
      return false;
    }
    if (node.isLeaf) {
      offset += node.type.spec.leafText?.(node).length ?? 0;
      return false;
    }
    return true;
  });
  return runs;
}

function positionAt(
  runs: readonly TextRun[],
  offset: number,
  side: "from" | "to"
): number | undefined {
  for (const run of runs) {
    const end = run.offset + run.length;
    if (side === "to" ? offset <= end : offset < end)
      return run.position + Math.min(Math.max(offset - run.offset, 0), run.length);
  }
  const last = runs.at(-1);
  if (last !== undefined && offset === last.offset + last.length)
    return last.position + last.length;
  return undefined;
}

function widgetPlacement(
  doc: ProseMirrorNode,
  blocks: readonly TopLevelBlock[],
  widget: BlockWidget,
  runsOf: (blockIndex: number) => readonly TextRun[]
): ResolvedWidget | undefined {
  const block = blocks[widget.blockIndex];
  if (widget.offset !== undefined) {
    if (block === undefined) return undefined;
    const runs = runsOf(widget.blockIndex);
    if (runs.length === 0) return { widget, position: block.start, inline: false, atEnd: false };
    const position = positionAt(runs, widget.offset, "from");
    return position === undefined ? undefined : { widget, position, inline: true, runs };
  }
  if (widget.blockIndex === blocks.length) {
    return { widget, position: doc.content.size, inline: false, atEnd: true };
  }
  if (block === undefined) return undefined;
  return { widget, position: block.start, inline: false, atEnd: false };
}

interface ResolvedBlockClass {
  readonly blockIndex: number;
  readonly from: number;
  readonly to: number;
  readonly className: string;
}

interface ResolvedTextRange {
  readonly from: number;
  readonly to: number;
  readonly className: string;
  readonly runs: readonly TextRun[];
}

type ResolvedWidget =
  | {
      readonly widget: BlockWidget;
      readonly position: number;
      readonly inline: false;
      readonly atEnd: boolean;
    }
  | {
      readonly widget: BlockWidget;
      readonly position: number;
      readonly inline: true;
      readonly runs: readonly TextRun[];
    };

interface ResolvedChangeDecorations {
  readonly blockClasses: readonly ResolvedBlockClass[];
  readonly ranges: readonly ResolvedTextRange[];
  readonly widgets: readonly ResolvedWidget[];
}

export function resolveChangeDecorations(
  doc: ProseMirrorNode,
  decorations: ChangeDecorations
): ResolvedChangeDecorations {
  if (decorations.text.length === 0 && decorations.widgets.length === 0) {
    return { blockClasses: [], ranges: [], widgets: [] };
  }
  const blocks = topLevelBlocks(doc);
  const walked = new Map<number, readonly TextRun[]>();
  const runsOf = (blockIndex: number): readonly TextRun[] => {
    const cached = walked.get(blockIndex);
    if (cached !== undefined) return cached;
    const runs = textRuns(blocks[blockIndex]);
    walked.set(blockIndex, runs);
    return runs;
  };

  const blockClasses: ResolvedBlockClass[] = [];
  const ranges: ResolvedTextRange[] = [];
  for (const entry of decorations.text) {
    const block = blocks[entry.blockIndex];
    if (block === undefined) continue;
    if (entry.range === undefined) {
      blockClasses.push({
        blockIndex: entry.blockIndex,
        from: block.start,
        to: block.start + block.node.nodeSize,
        className: entry.className,
      });
      continue;
    }
    const runs = runsOf(entry.blockIndex);
    const from = positionAt(runs, entry.range.from, "from");
    const to = positionAt(runs, entry.range.to, "to");
    if (from === undefined || to === undefined || from >= to) continue;
    ranges.push({ from, to, className: entry.className, runs });
  }

  const widgets: ResolvedWidget[] = [];
  for (const widget of decorations.widgets) {
    const resolved = widgetPlacement(doc, blocks, widget, runsOf);
    if (resolved !== undefined) widgets.push(resolved);
  }

  return { blockClasses, ranges, widgets };
}

export const ACTIVE_MARK_CLASS = "dispatch-mark-active";
export const ACTIVE_BLOCK_CLASS = "dispatch-block-active";

export function blockMarkDrawings(
  marks: readonly BlockMark[]
): Map<string, { classes: string[]; titles: string[] }> {
  const drawings = new Map<string, { classes: string[]; titles: string[] }>();
  for (const { blockId, className, title } of marks) {
    let drawing = drawings.get(blockId);
    if (drawing === undefined) {
      drawing = { classes: [], titles: [] };
      drawings.set(blockId, drawing);
    }
    if (!drawing.classes.includes(className)) drawing.classes.push(className);
    if (title !== undefined && !drawing.titles.includes(title)) drawing.titles.push(title);
  }
  return drawings;
}

const renderSpecWithAttrs = DOMSerializer.renderSpec as RenderSpecWithAttrs;

function isDocumentJSON(value: ProseMirrorNode | DocumentJSON): value is DocumentJSON {
  return typeof value.type === "string";
}

function addClasses(element: Element, className: string): void {
  for (const token of className.trim().split(/\s+/)) {
    if (token !== "") element.classList.add(token);
  }
}

function drawFragment(
  parent: ProseMirrorNode,
  basePos: number,
  serializer: DOMSerializer,
  doc: Document,
  target: Node,
  textNodes: Map<number, Text> | undefined,
  topLevelHosts?: Node[]
): void {
  let top: Node = target;
  const active: [Mark, Node][] = [];
  parent.content.forEach((node, offset, index) => {
    const nodePos = basePos + offset;
    if (active.length > 0 || node.marks.length > 0) {
      let keep = 0;
      let rendered = 0;
      while (keep < active.length && rendered < node.marks.length) {
        const next = node.marks[rendered];
        if (!serializer.marks[next.type.name]) {
          rendered += 1;
          continue;
        }
        if (!next.eq(active[keep][0]) || next.type.spec.spanning === false) break;
        keep += 1;
        rendered += 1;
      }
      while (keep < active.length) {
        const popped = active.pop();
        if (popped !== undefined) top = popped[1];
      }
      while (rendered < node.marks.length) {
        const add = node.marks[rendered++];
        const toDOM = serializer.marks[add.type.name];
        if (toDOM) {
          const markDOM = renderSpecWithAttrs(doc, toDOM(add, node.isInline), null, add.attrs);
          active.push([add, top]);
          top.appendChild(markDOM.dom);
          top = markDOM.contentDOM ?? markDOM.dom;
        }
      }
    }
    let drawnNode: Node;
    if (node.isText) {
      const text = doc.createTextNode(node.text ?? "");
      textNodes?.set(nodePos, text);
      drawnNode = text;
    } else {
      const toDOM = serializer.nodes[node.type.name];
      if (!toDOM) throw new RangeError(`serializer has no node renderer for "${node.type.name}"`);
      const { dom, contentDOM } = renderSpecWithAttrs(doc, toDOM(node), null, node.attrs);
      if (contentDOM) {
        if (node.isLeaf) throw new RangeError("Content hole not allowed in a leaf node spec");
        if (!isTaskFormCommentParagraph(node, parent, index)) {
          drawFragment(node, nodePos + 1, serializer, doc, contentDOM, textNodes);
        }
      }
      drawnNode = dom;
    }
    top.appendChild(drawnNode);
    if (topLevelHosts !== undefined) topLevelHosts.push(drawnNode);
  });
}

interface InlineSegment {
  from: number;
  to: number;
  className: string;
}

interface InlineWidgetEntry {
  offset: number;
  widget: BlockWidget;
}

export function widgetElement(doc: Document, widget: BlockWidget, inline: boolean): HTMLElement {
  const element = doc.createElement(inline ? "span" : "div");
  element.className = widget.className;
  element.textContent = widget.text;
  return element;
}

function findRunForPosition(
  runs: readonly TextRun[],
  position: number
): { run: TextRun; localOffset: number } | undefined {
  for (const run of runs) {
    if (position >= run.position && position < run.position + run.length) {
      return { run, localOffset: position - run.position };
    }
  }
  for (const run of runs) {
    if (position === run.position + run.length) {
      return { run, localOffset: run.length };
    }
  }
  return undefined;
}

function applyTextNodeDecorations(
  textNode: Text,
  doc: Document,
  segments: readonly InlineSegment[],
  widgets: readonly InlineWidgetEntry[]
): void {
  const parent = textNode.parentNode;
  if (parent === null) return;
  const text = textNode.data;
  const pointSet = new Set<number>([0, text.length]);
  for (const seg of segments) {
    pointSet.add(seg.from);
    pointSet.add(seg.to);
  }
  for (const entry of widgets) pointSet.add(entry.offset);
  const points = [...pointSet].sort((a, b) => a - b);

  const widgetsAt = new Map<number, BlockWidget[]>();
  for (const entry of widgets) {
    const list = widgetsAt.get(entry.offset) ?? [];
    list.push(entry.widget);
    widgetsAt.set(entry.offset, list);
  }

  const classed = segments.map(({ from, to, className }) => ({
    from,
    to,
    tokens: className
      .trim()
      .split(/\s+/)
      .filter((token) => token !== ""),
  }));

  const replacement = doc.createDocumentFragment();
  for (let i = 0; i < points.length; i += 1) {
    const point = points[i];
    const hereWidgets = widgetsAt.get(point);
    if (hereWidgets !== undefined) {
      for (const widget of hereWidgets) {
        replacement.appendChild(widgetElement(doc, widget, true));
      }
    }
    if (i + 1 >= points.length) break;
    const nextPoint = points[i + 1];
    if (nextPoint <= point) continue;
    const slice = text.slice(point, nextPoint);
    const classes: string[] = [];
    for (const seg of classed) {
      if (seg.from <= point && seg.to >= nextPoint) {
        for (const token of seg.tokens) {
          if (!classes.includes(token)) classes.push(token);
        }
      }
    }
    if (classes.length > 0) {
      const span = doc.createElement("span");
      span.className = classes.join(" ");
      span.textContent = slice;
      replacement.appendChild(span);
    } else {
      replacement.appendChild(doc.createTextNode(slice));
    }
  }

  parent.insertBefore(replacement, textNode);
  parent.removeChild(textNode);
}

function applyChangeDecorations(
  pmDoc: ProseMirrorNode,
  domDoc: Document,
  fragment: DocumentFragment,
  topLevelHosts: readonly Node[],
  textNodes: ReadonlyMap<number, Text>,
  decorations: ChangeDecorations
): void {
  const resolved = resolveChangeDecorations(pmDoc, decorations);

  const segmentsByPos = new Map<number, InlineSegment[]>();
  const widgetsByPos = new Map<number, InlineWidgetEntry[]>();
  const blockWidgetsBefore = new Map<number, BlockWidget[]>();
  const blockWidgetsAtEnd: BlockWidget[] = [];

  for (const entry of resolved.blockClasses) {
    const host = topLevelHosts[entry.blockIndex];
    if (host !== undefined && host.nodeType === 1) {
      addClasses(host as Element, entry.className);
    }
  }

  for (const entry of resolved.ranges) {
    for (const run of entry.runs) {
      const runEnd = run.position + run.length;
      const segFrom = Math.max(entry.from, run.position) - run.position;
      const segTo = Math.min(entry.to, runEnd) - run.position;
      if (segFrom >= segTo) continue;
      const list = segmentsByPos.get(run.position) ?? [];
      list.push({ from: segFrom, to: segTo, className: entry.className });
      segmentsByPos.set(run.position, list);
    }
  }

  for (const entry of resolved.widgets) {
    if (!entry.inline) {
      if (entry.atEnd) {
        blockWidgetsAtEnd.push(entry.widget);
      } else {
        const list = blockWidgetsBefore.get(entry.widget.blockIndex) ?? [];
        list.push(entry.widget);
        blockWidgetsBefore.set(entry.widget.blockIndex, list);
      }
      continue;
    }
    const located = findRunForPosition(entry.runs, entry.position);
    if (located === undefined) continue;
    const list = widgetsByPos.get(located.run.position) ?? [];
    list.push({ offset: located.localOffset, widget: entry.widget });
    widgetsByPos.set(located.run.position, list);
  }

  const touchedPositions = new Set<number>([...segmentsByPos.keys(), ...widgetsByPos.keys()]);
  for (const pos of touchedPositions) {
    const textNode = textNodes.get(pos);
    if (textNode === undefined) continue;
    applyTextNodeDecorations(
      textNode,
      domDoc,
      segmentsByPos.get(pos) ?? [],
      widgetsByPos.get(pos) ?? []
    );
  }

  for (const [blockIndex, widgets] of blockWidgetsBefore) {
    const host = topLevelHosts[blockIndex];
    if (host === undefined || host.parentNode === null) continue;
    for (const widget of widgets) {
      host.parentNode.insertBefore(widgetElement(domDoc, widget, false), host);
    }
  }
  for (const widget of blockWidgetsAtEnd) {
    fragment.appendChild(widgetElement(domDoc, widget, false));
  }
}

export function drawDisplayTree(
  docOrTree: ProseMirrorNode | DocumentJSON,
  options: DrawDisplayTreeOptions
): DocumentFragment {
  const pmDoc = isDocumentJSON(docOrTree) ? documentFromJSON(options.schema, docOrTree) : docOrTree;
  const domDoc = options.document ?? globalThis.document;
  const serializer = options.serializer ?? DOMSerializer.fromSchema(options.schema);
  const fragment = domDoc.createDocumentFragment();
  const textNodes = options.changeDecorations === undefined ? undefined : new Map<number, Text>();
  const topLevelHosts: Node[] = [];

  drawFragment(pmDoc, 0, serializer, domDoc, fragment, textNodes, topLevelHosts);

  if (options.blockIds !== undefined) {
    for (let i = 0; i < topLevelHosts.length && i < options.blockIds.length; i += 1) {
      const id = options.blockIds[i];
      const host = topLevelHosts[i];
      if (
        typeof id === "string" &&
        id !== "" &&
        host.nodeType === 1 &&
        !(host as Element).hasAttribute(BLOCK_ID_DOM_ATTR)
      ) {
        (host as Element).setAttribute(BLOCK_ID_DOM_ATTR, id);
      }
    }
  }

  if (options.activeMarks !== undefined && options.activeMarks.size > 0) {
    const markElements = fragment.querySelectorAll("[data-id], [data-proof-id]");
    for (let i = 0; i < markElements.length; i += 1) {
      const element = markElements[i];
      const id = element.getAttribute("data-id");
      const proofId = element.getAttribute("data-proof-id");
      if (
        (id !== null && options.activeMarks.has(id)) ||
        (proofId !== null && options.activeMarks.has(proofId))
      ) {
        element.classList.add(ACTIVE_MARK_CLASS);
      }
    }
  }

  const hasBlockMarks = options.blockMarks !== undefined && options.blockMarks.length > 0;
  const hasActiveBlocks = options.activeBlocks !== undefined && options.activeBlocks.size > 0;
  if (hasBlockMarks || hasActiveBlocks) {
    const markDrawings = blockMarkDrawings(options.blockMarks ?? []);
    const blockElements = fragment.querySelectorAll(`[${BLOCK_ID_DOM_ATTR}]`);
    for (let i = 0; i < blockElements.length; i += 1) {
      const element = blockElements[i];
      const blockId = blockIdOfElement(element, options.schema);
      if (blockId === null) continue;
      if (options.activeBlocks?.has(blockId)) {
        element.classList.add(ACTIVE_BLOCK_CLASS);
      }
      const drawing = markDrawings.get(blockId);
      if (drawing !== undefined) {
        for (const className of drawing.classes) addClasses(element, className);
        if (drawing.titles.length > 0) element.setAttribute("title", drawing.titles.join("\n"));
      }
    }
  }

  if (options.changeDecorations !== undefined && textNodes !== undefined) {
    applyChangeDecorations(
      pmDoc,
      domDoc,
      fragment,
      topLevelHosts,
      textNodes,
      options.changeDecorations
    );
  }

  return fragment;
}

/** The element under `root` that draws the block `blockId` of `schema` (`blockIdOfElement`). */
export function findBlockHost(
  root: ParentNode,
  blockId: string,
  schema: Schema
): HTMLElement | null {
  const candidates = root.querySelectorAll(`[${BLOCK_ID_DOM_ATTR}]`);
  for (let i = 0; i < candidates.length; i += 1) {
    const element = candidates[i];
    if (blockIdOfElement(element, schema) === blockId) {
      return element as HTMLElement;
    }
  }
  return null;
}
