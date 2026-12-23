import type {
  Attrs,
  MarkType,
  Mark as ProseMirrorMark,
  Node as ProseMirrorNode,
} from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { ParserState } from "@milkdown/kit/transformer";
import { $markAttr, $markSchema } from "@milkdown/kit/utils";
import type { Info, State } from "mdast-util-to-markdown";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";

import { generateMarkId } from "proof-sdk-upstream/src/formats/marks";
import { proofMarkHandler } from "proof-sdk-upstream/src/formats/remark-proof-marks";
import { spanMarkPeek, writeSpanMark } from "./proof-mark-writer";

export type SelectionBarActionKind = "comment" | "ask" | "suggest";
export type PopoverActionKind = "reply" | "resolve" | "unresolve" | "accept" | "reject" | "delete";

export interface RecordMarkPlacement {
  readonly blockId: string | null;
  readonly prefix: string;
  readonly readings: number;
  readonly suffix: string;
}

export type MarkAction =
  | {
      kind: SelectionBarActionKind;
      markId: string;
      quote: string;
      from: number;
      to: number;
      placement: RecordMarkPlacement | null;
    }
  | { kind: "quote-comment"; from: number; to: number }
  | { kind: "reply"; markId: string; text: string }
  | { kind: Exclude<PopoverActionKind, "reply">; markId: string };

function parseCommonAttrs(dom: HTMLElement): { id: string | null; by: string } {
  return {
    id: dom.getAttribute("data-id"),
    by: dom.getAttribute("data-by") || "unknown",
  };
}

type DispatchMarkNode = {
  type?: string;
  dispatch?: string;
  attrs?: Record<string, string | null | undefined>;
  children?: unknown[];
};

export const dispatchAskAttr = $markAttr("dispatchAsk", () => ({}));

interface OpenAsks {
  readonly distinct: Attrs[];
  readonly counts: Map<string, number>;
  intact: boolean;
  owed: boolean;
}

const openAskSpans = new WeakMap<ParserState, OpenAsks>();

function openAsksOf(state: ParserState, markType: MarkType): OpenAsks {
  const known = openAskSpans.get(state);
  if (known !== undefined) return known;
  const asks: OpenAsks = { distinct: [], counts: new Map(), intact: true, owed: false };
  const { addNode, addText, closeNode, openMark } = state;
  const pay = () => {
    asks.owed = false;
    for (const ask of asks.distinct) openMark(markType, ask);
  };
  state.closeNode = () => {
    asks.intact = false;
    asks.owed = false;
    return closeNode();
  };
  state.addText = (text) => {
    if (asks.owed) pay();
    return addText(text);
  };
  state.addNode = (nodeType, attrs, content) => {
    if (asks.owed && !(nodeType.isInline && nodeType.isLeaf)) pay();
    return addNode(nodeType, attrs, content);
  };
  openAskSpans.set(state, asks);
  return asks;
}

export const dispatchAskSchema = $markSchema("dispatchAsk", (ctx) => ({
  attrs: {
    id: { default: null },
    by: { default: "unknown" },
  },
  inclusive: false,
  excludes: "",
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-dispatch="ask"]',
      getAttrs: (dom: HTMLElement): Attrs => parseCommonAttrs(dom),
    },
  ],
  toDOM: (mark) => {
    const extra = ctx.get(dispatchAskAttr.key)(mark);
    const domAttrs: Record<string, string> = {
      "data-dispatch": "ask",
      ...extra,
    };
    if (mark.attrs.id) domAttrs["data-id"] = String(mark.attrs.id);
    if (mark.attrs.by) domAttrs["data-by"] = String(mark.attrs.by);
    return ["span", domAttrs, 0];
  },
  parseMarkdown: {
    match: (node) =>
      (node as DispatchMarkNode).type === "dispatchMark" &&
      (node as DispatchMarkNode).dispatch === "ask",
    runner: (state, node, markType) => {
      const n = node as DispatchMarkNode;
      const attrs = n.attrs || {};
      const askAttrs = { id: attrs.id ?? null, by: attrs.by ?? "unknown" };
      const asks = openAsksOf(state, markType);
      if (asks.distinct.length === 0) {
        asks.intact = true;
        asks.owed = false;
      }
      const key = JSON.stringify([askAttrs.id, askAttrs.by]);
      const around = asks.counts.get(key) ?? 0;
      if (!asks.owed) state.openMark(markType, askAttrs);
      if (around === 0) asks.distinct.push(askAttrs);
      asks.counts.set(key, around + 1);
      try {
        state.next((n.children as never[]) || []);
      } finally {
        if (around === 0) {
          asks.distinct.pop();
          asks.counts.delete(key);
        } else {
          asks.counts.set(key, around);
        }
        if (!asks.intact) {
          state.closeMark(markType);
          asks.owed = true;
          asks.intact = true;
        } else if (around === 0 && !asks.owed) {
          state.closeMark(markType.create(askAttrs) as unknown as typeof markType);
        }
      }
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "dispatchAsk",
    runner: (state, mark) => {
      state.withMark(mark, "dispatchMark", undefined, {
        dispatch: "ask",
        attrs: { id: mark.attrs.id ?? null, by: mark.attrs.by ?? null },
      });
    },
  },
}));

export const dispatchMarkPlugins = [dispatchAskAttr, dispatchAskSchema];

type MdastNode = {
  type: string;
  value?: string;
  children?: MdastNode[];
  [key: string]: unknown;
};
type MdastParent = { children: MdastNode[] };

function isDispatchHtml(value: string): boolean {
  return value.includes("<span") && value.includes("data-dispatch");
}

function parseAttributes(input: string): Record<string, string> | null {
  const attrs: Record<string, string> = {};
  let i = 0;

  while (i < input.length) {
    while (i < input.length && /\s/.test(input[i])) i++;
    if (i >= input.length) break;

    let name = "";
    while (i < input.length && /[^\s=]/.test(input[i])) {
      name += input[i];
      i++;
    }
    if (!name) return null;

    while (i < input.length && /\s/.test(input[i])) i++;

    let value = "";
    if (input[i] === "=") {
      i++;
      while (i < input.length && /\s/.test(input[i])) i++;
      const quote = input[i];
      if (quote === '"' || quote === "'") {
        i++;
        while (i < input.length && input[i] !== quote) {
          value += input[i];
          i++;
        }
        if (input[i] !== quote) return null;
        i++;
      } else {
        while (i < input.length && /[^\s]/.test(input[i])) {
          value += input[i];
          i++;
        }
      }
    }

    attrs[name] = value;
  }

  return attrs;
}

function parseDispatchHtml(value: string): MdastNode[] | null {
  const root: MdastNode[] = [];
  const stack: (MdastNode & DispatchMarkNode)[] = [];

  const pushNode = (node: MdastNode) => {
    const parent = stack[stack.length - 1];
    if (parent) {
      parent.children = parent.children ?? [];
      parent.children.push(node);
    } else {
      root.push(node);
    }
  };

  let i = 0;
  while (i < value.length) {
    const nextLt = value.indexOf("<", i);
    if (nextLt === -1) {
      const text = value.slice(i);
      if (text) pushNode({ type: "text", value: text });
      break;
    }

    if (nextLt > i) {
      const text = value.slice(i, nextLt);
      if (text) pushNode({ type: "text", value: text });
      i = nextLt;
    }

    if (value.startsWith("</span", i)) {
      const end = value.indexOf(">", i);
      if (end === -1) return null;
      if (stack.length === 0) return null;
      stack.pop();
      i = end + 1;
      continue;
    }

    if (value.startsWith("<span", i)) {
      const end = value.indexOf(">", i);
      if (end === -1) return null;
      const attrSource = value.slice(i + 5, end).trim();
      const attrs = parseAttributes(attrSource);
      if (!attrs) return null;
      const dispatch = attrs["data-dispatch"];
      if (!dispatch) return null;

      const node: MdastNode & DispatchMarkNode = {
        type: "dispatchMark",
        dispatch,
        attrs: { id: attrs["data-id"], by: attrs["data-by"] },
        children: [],
      };

      pushNode(node);
      stack.push(node);
      i = end + 1;
      continue;
    }

    return null;
  }

  if (stack.length > 0) return null;
  return root;
}

type DispatchSpanToken =
  | { type: "open"; dispatch: string; attrs: Record<string, string | null | undefined> }
  | { type: "close" };

function parseDispatchSpanToken(value: string): DispatchSpanToken | null {
  const trimmed = value.trim();
  if (/^<\/span\s*>$/i.test(trimmed)) {
    return { type: "close" };
  }

  const openMatch = trimmed.match(/^<span\b([^>]*)>$/i);
  if (!openMatch) return null;

  const attrs = parseAttributes(openMatch[1].trim());
  if (!attrs) return null;
  const dispatch = attrs["data-dispatch"];
  if (!dispatch) return null;

  return {
    type: "open",
    dispatch,
    attrs: { id: attrs["data-id"], by: attrs["data-by"] },
  };
}

function writeBack(children: MdastNode[], kept: readonly MdastNode[]): void {
  for (let i = 0; i < kept.length; i++) children[i] = kept[i];
  children.length = kept.length;
}

function normalizeSplitDispatchSpans(parent: MdastParent): void {
  const { children } = parent;
  const kept: MdastNode[] = [];
  const stack: (MdastNode & DispatchMarkNode)[] = [];

  for (const child of children) {
    const current = stack[stack.length - 1];
    if (child.type === "html" && typeof child.value === "string") {
      const token = parseDispatchSpanToken(child.value);
      if (token?.type === "open") {
        const node: MdastNode & DispatchMarkNode = {
          type: "dispatchMark",
          dispatch: token.dispatch,
          attrs: token.attrs,
          children: [],
        };
        if (current) {
          current.children = current.children ?? [];
          current.children.push(node);
        } else {
          kept.push(node);
        }
        stack.push(node);
        continue;
      }

      if (token?.type === "close" && current) {
        stack.pop();
        continue;
      }
    }

    if (current) {
      current.children = current.children ?? [];
      current.children.push(child);
      continue;
    }
    kept.push(child);
  }
  writeBack(children, kept);
}

function visit(node: MdastNode): void {
  if (!node.children) return;
  normalizeSplitDispatchSpans(node as MdastParent);
  const children = node.children;
  let rebuilt: MdastNode[] | undefined;

  for (let i = 0; i < children.length; i++) {
    const child = children[i];
    if (child.type === "html" && typeof child.value === "string" && isDispatchHtml(child.value)) {
      const parsed = parseDispatchHtml(child.value);
      if (parsed) {
        rebuilt ??= children.slice(0, i);
        for (const read of parsed) rebuilt.push(read);
        continue;
      }
    }

    if (child.children) {
      visit(child);
    }
    rebuilt?.push(child);
  }
  if (rebuilt) writeBack(children, rebuilt);
}

export function remarkDispatchMarks() {
  return (tree: MdastNode) => {
    visit(tree);
  };
}

function escapeAttr(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/"/g, "&quot;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

function renderInlineNodes(nodes?: MdastNode[]): string {
  if (!nodes || nodes.length === 0) return "";
  return nodes.map(renderInlineNode).join("");
}

function renderInlineNode(node: MdastNode): string {
  switch (node.type) {
    case "text":
      return node.value ?? "";
    case "strong":
      return `**${renderInlineNodes(node.children)}**`;
    case "emphasis":
      return `*${renderInlineNodes(node.children)}*`;
    case "delete":
      return `~~${renderInlineNodes(node.children)}~~`;
    case "inlineCode": {
      const val = node.value ?? "";
      if (val.includes("`")) return `\`\` ${val} \`\``;
      return `\`${val}\``;
    }
    case "link": {
      const href = String((node as MdastNode & { url?: string }).url ?? "");
      const text = renderInlineNodes(node.children);
      return `[${text}](${href})`;
    }
    case "image": {
      const src = String((node as MdastNode & { url?: string }).url ?? "");
      const alt = String((node as MdastNode & { alt?: string }).alt ?? "");
      return `![${alt}](${src})`;
    }
    case "break":
      return `\\\n`;
    case "html":
      return typeof node.value === "string" ? node.value : "";
    case "dispatchMark":
      return renderDispatchMarkNode(node as MdastNode & DispatchMarkNode);
    case "proofMark":
      return proofMarkHandler.call({}, node as never);
    default:
      if (node.children && node.children.length > 0) {
        return renderInlineNodes(node.children);
      }
      return node.value ?? "";
  }
}

function renderDispatchMarkNode(node: MdastNode & DispatchMarkNode): string {
  const dispatch = node.dispatch || "ask";
  const attrs = node.attrs ?? {};
  const parts: string[] = [`data-dispatch="${escapeAttr(dispatch)}"`];

  if (attrs.id) parts.push(`data-id="${escapeAttr(String(attrs.id))}"`);
  if (attrs.by) parts.push(`data-by="${escapeAttr(String(attrs.by))}"`);

  const content = renderInlineNodes(node.children as MdastNode[] | undefined);
  return `<span ${parts.join(" ")}>${content}</span>`;
}

export function dispatchMarkHandler(
  this: unknown,
  node: MdastNode & DispatchMarkNode,
  _parent?: unknown,
  state?: State,
  info?: Info
): string {
  if (!state || !info) return renderDispatchMarkNode(node);
  return writeSpanMark(renderDispatchMarkNode({ ...node, children: [] }), node, state, info);
}
dispatchMarkHandler.peek = spanMarkPeek;

export interface AskMarkResult {
  id: string;
  from: number;
  to: number;
}

export function createAskMark(
  view: EditorView,
  range: MarkRange,
  by: string
): AskMarkResult | null {
  const { state } = view;
  const markType = state.schema.marks.dispatchAsk;
  if (!markType) return null;
  if (range.from >= range.to || range.to > state.doc.content.size) return null;

  const id = generateMarkId();
  const tr = state.tr.addMark(range.from, range.to, markType.create({ id, by }));
  view.dispatch(tr);
  return { id, from: range.from, to: range.to };
}

interface AskMarkSpan extends MarkRange {
  mark: ProseMirrorMark;
}

function collectAskMarkRanges(doc: ProseMirrorNode, markId: string): AskMarkSpan[] {
  const ranges: AskMarkSpan[] = [];
  doc.descendants((node, pos) => {
    if (!node.isText) return true;
    for (const mark of node.marks as ProseMirrorMark[]) {
      if (mark.type.name === "dispatchAsk" && mark.attrs.id === markId) {
        ranges.push({ from: pos, to: pos + node.nodeSize, mark });
      }
    }
    return true;
  });
  return ranges;
}

export function findAskMarkRange(doc: ProseMirrorNode, markId: string): MarkRange | null {
  const ranges = collectAskMarkRanges(doc, markId);
  if (ranges.length === 0) return null;
  return { from: ranges[0].from, to: ranges[ranges.length - 1].to };
}

export function removeAskMark(view: EditorView, markId: string): boolean {
  const { state } = view;
  const ranges = collectAskMarkRanges(state.doc, markId);
  if (ranges.length === 0) return false;
  let tr = state.tr;
  for (const { from, to, mark } of ranges) {
    tr = tr.removeMark(from, to, mark);
  }
  view.dispatch(tr);
  return true;
}
