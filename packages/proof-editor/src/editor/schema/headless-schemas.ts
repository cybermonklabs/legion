/*
 * The node and mark schemas of @milkdown/preset-commonmark and @milkdown/preset-gfm 7.22.1, with
 * patches/@milkdown%2Fpreset-gfm@7.22.1.patch, and prosemirror-tables 1.8.5's tableNodes, are
 * under their MIT licenses:
 *
 * The MIT License (MIT)
 *
 * Copyright (c) 2020-present Mirone
 *
 * Copyright (C) 2015-2016 by Marijn Haverbeke <marijnh@gmail.com> and others
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import { expectDomTypeError } from "@milkdown/kit/exception";
import {
  type Attrs,
  type DOMOutputSpec,
  Fragment,
  type NodeSpec,
  type NodeType,
  type Node as ProseMirrorNode,
} from "@milkdown/kit/prose/model";
import type {
  MarkdownNode,
  MarkSchema,
  NodeSchema,
  SerializerState,
} from "@milkdown/kit/transformer";
import { dispatchHrefAttribute, pastedLinkTarget } from "../../dispatch-links";

function html<T>(read: (dom: HTMLElement) => T): (dom: HTMLElement | string) => T {
  return (dom) => {
    if (!(dom instanceof HTMLElement)) throw expectDomTypeError(dom);
    return read(dom);
  };
}

export type NamedNodeSchema = readonly [name: string, spec: NodeSchema];
export type NamedMarkSchema = readonly [name: string, spec: MarkSchema];

function serializeText(state: SerializerState, node: ProseMirrorNode): void {
  const lastIsHardBreak = node.childCount >= 1 && node.lastChild?.type.name === "hardbreak";
  if (!lastIsHardBreak) {
    state.next(node.content);
    return;
  }
  const contentArr: ProseMirrorNode[] = [];
  node.content.forEach((n, _, i) => {
    if (i === node.childCount - 1) return;
    contentArr.push(n);
  });
  state.next(Fragment.fromArray(contentArr));
}

const SAFE_PROTOCOLS = new Set(["http:", "https:", "mailto:", "tel:", "ftp:"]);

function isIgnoredChar(code: number): boolean {
  return (
    code <= 0x20 ||
    (code >= 0x7f && code <= 0xa0) ||
    (code >= 0x200b && code <= 0x200d) ||
    code === 0x2028 ||
    code === 0x2029 ||
    code === 0xfeff
  );
}

function stripIgnoredChars(input: string): string {
  let out = "";
  for (const char of input) {
    if (!isIgnoredChar(char.codePointAt(0) ?? 0)) out += char;
  }
  return out;
}

function sanitizeLinkHref(href: unknown): string {
  if (typeof href !== "string") return "";
  const trimmed = href.trim();
  if (!trimmed) return "";
  const normalized = stripIgnoredChars(trimmed);
  const scheme = /^([a-z][a-z0-9+.-]*):/i.exec(normalized)?.[1];
  if (!scheme) return trimmed;
  if (SAFE_PROTOCOLS.has(`${scheme.toLowerCase()}:`)) return trimmed;
  return "";
}

const docSpec: NodeSchema = {
  content: "block+",
  parseMarkdown: {
    match: ({ type }) => type === "root",
    runner: (state, node, type) => {
      state.injectRoot(node, type);
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "doc",
    runner: (state, node) => {
      state.openNode("root");
      state.next(node.content);
    },
  },
};

const paragraphSpec: NodeSchema = {
  content: "inline*",
  group: "block",
  parseDOM: [{ tag: "p" }],
  toDOM: () => ["p", {}, 0],
  parseMarkdown: {
    match: (node) => node.type === "paragraph",
    runner: (state, node, type) => {
      state.openNode(type);
      if (node.children) state.next(node.children);
      else state.addText((node.value || "") as string);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "paragraph",
    runner: (state, node) => {
      state.openNode("paragraph");
      serializeText(state, node);
      state.closeNode();
    },
  },
};

const headingIndex = Array(6)
  .fill(0)
  .map((_, i) => i + 1);

function headingId(node: ProseMirrorNode): string {
  return node.textContent.toLowerCase().trim().replace(/\s+/g, "-");
}

const headingSpec: NodeSchema = {
  content: "inline*",
  group: "block",
  defining: true,
  attrs: {
    id: { default: "", validate: "string" },
    level: { default: 1, validate: "number" },
  },
  parseDOM: headingIndex.map((x) => ({
    tag: `h${x}`,
    getAttrs: html((node) => ({ level: x, id: node.id })),
  })),
  toDOM: (node) => [`h${node.attrs.level}`, { id: node.attrs.id || headingId(node) }, 0],
  parseMarkdown: {
    match: ({ type }) => type === "heading",
    runner: (state, node, type) => {
      const depth = node.depth as number;
      state.openNode(type, { level: depth });
      state.next(node.children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "heading",
    runner: (state, node) => {
      state.openNode("heading", undefined, { depth: node.attrs.level });
      serializeText(state, node);
      state.closeNode();
    },
  },
};

function hardbreakAttr(node: ProseMirrorNode): Attrs {
  return { "data-type": "hardbreak", "data-is-inline": node.attrs.isInline };
}

const hardbreakSpec: NodeSchema = {
  inline: true,
  group: "inline",
  attrs: {
    isInline: { default: false, validate: "boolean" },
  },
  selectable: false,
  parseDOM: [
    { tag: "br" },
    { tag: 'span[data-type="hardbreak"]', getAttrs: () => ({ isInline: true }) },
  ],
  toDOM: (node) =>
    node.attrs.isInline ? ["span", hardbreakAttr(node), " "] : ["br", hardbreakAttr(node)],
  parseMarkdown: {
    match: ({ type }) => type === "break",
    runner: (state, node, type) => {
      state.addNode(type, {
        isInline: Boolean((node.data as undefined | { isInline: boolean })?.isInline),
      });
    },
  },
  leafText: () => "\n",
  toMarkdown: {
    match: (node) => node.type.name === "hardbreak",
    runner: (state, node) => {
      if (node.attrs.isInline) state.addNode("text", undefined, "\n");
      else state.addNode("break");
    },
  },
};

const blockquoteSpec: NodeSchema = {
  content: "block+",
  group: "block",
  defining: true,
  parseDOM: [{ tag: "blockquote" }],
  toDOM: () => ["blockquote", {}, 0],
  parseMarkdown: {
    match: ({ type }) => type === "blockquote",
    runner: (state, node, type) => {
      state.openNode(type).next(node.children).closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "blockquote",
    runner: (state, node) => {
      state.openNode("blockquote").next(node.content).closeNode();
    },
  },
};

const codeBlockSpec: NodeSchema = {
  content: "text*",
  group: "block",
  marks: "",
  defining: true,
  code: true,
  attrs: {
    language: { default: "", validate: "string" },
  },
  parseDOM: [
    {
      tag: "pre",
      preserveWhitespace: "full",
      getAttrs: html((dom) => ({ language: dom.dataset.language })),
    },
  ],
  toDOM: (node) => {
    const language = node.attrs.language;
    const languageAttrs =
      language && language.length > 0 ? { "data-language": language } : undefined;
    return ["pre", { ...languageAttrs }, ["code", {}, 0]];
  },
  parseMarkdown: {
    match: ({ type }) => type === "code",
    runner: (state, node, type) => {
      const language = node.lang ?? "";
      const value = node.value as string | null;
      state.openNode(type, { language });
      if (value) state.addText(value);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "code_block",
    runner: (state, node) => {
      state.addNode("code", undefined, node.content.firstChild?.text || "", {
        lang: node.attrs.language,
      });
    },
  },
};

const hrSpec: NodeSchema = {
  group: "block",
  parseDOM: [{ tag: "hr" }],
  toDOM: () => ["hr", {}],
  parseMarkdown: {
    match: ({ type }) => type === "thematicBreak",
    runner: (state, _, type) => {
      state.addNode(type);
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "hr",
    runner: (state) => {
      state.addNode("thematicBreak");
    },
  },
};

const imageSpec: NodeSchema = {
  inline: true,
  group: "inline",
  selectable: true,
  draggable: true,
  marks: "",
  atom: true,
  defining: true,
  isolating: true,
  attrs: {
    src: { default: "", validate: "string" },
    alt: { default: "", validate: "string" },
    title: { default: "", validate: "string" },
  },
  parseDOM: [
    {
      tag: "img[src]",
      getAttrs: html((dom) => ({
        src: dom.getAttribute("src") || "",
        alt: dom.getAttribute("alt") || "",
        title: dom.getAttribute("title") || dom.getAttribute("alt") || "",
      })),
    },
  ],
  toDOM: (node) => ["img", { ...node.attrs }],
  parseMarkdown: {
    match: ({ type }) => type === "image",
    runner: (state, node, type) => {
      const url = node.url as string;
      const alt = node.alt as string;
      const title = node.title as string;
      state.addNode(type, { src: url, alt, title });
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "image",
    runner: (state, node) => {
      state.addNode("image", undefined, undefined, {
        title: node.attrs.title,
        url: node.attrs.src,
        alt: node.attrs.alt,
      });
    },
  },
};

const bulletListSpec: NodeSchema = {
  content: "listItem+",
  group: "block",
  attrs: {
    spread: { default: false, validate: "boolean" },
  },
  parseDOM: [
    {
      tag: "ul",
      getAttrs: html((dom) => ({ spread: dom.dataset.spread === "true" })),
    },
  ],
  toDOM: (node) => ["ul", { "data-spread": node.attrs.spread }, 0],
  parseMarkdown: {
    match: ({ type, ordered }) => type === "list" && !ordered,
    runner: (state, node, type) => {
      const spread = node.spread ?? false;
      state.openNode(type, { spread }).next(node.children).closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "bullet_list",
    runner: (state, node) => {
      state
        .openNode("list", undefined, { ordered: false, spread: node.attrs.spread })
        .next(node.content)
        .closeNode();
    },
  },
};

const orderedListSpec: NodeSchema = {
  content: "listItem+",
  group: "block",
  attrs: {
    order: { default: 1, validate: "number" },
    spread: { default: false, validate: "boolean" },
  },
  parseDOM: [
    {
      tag: "ol",
      getAttrs: html((dom) => ({
        spread: dom.dataset.spread === "true",
        order: dom.hasAttribute("start") ? Number(dom.getAttribute("start")) : 1,
      })),
    },
  ],
  toDOM: (node) => [
    "ol",
    {
      ...(node.attrs.order === 1 ? {} : { start: node.attrs.order }),
      "data-spread": node.attrs.spread,
    },
    0,
  ],
  parseMarkdown: {
    match: ({ type, ordered }) => type === "list" && !!ordered,
    runner: (state, node, type) => {
      const spread = node.spread ?? true;
      state
        .openNode(type, { spread, order: node.start ?? 1 })
        .next(node.children)
        .closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "ordered_list",
    runner: (state, node) => {
      state.openNode("list", undefined, {
        ordered: true,
        start: node.attrs.order ?? 1,
        spread: node.attrs.spread,
      });
      state.next(node.content);
      state.closeNode();
    },
  },
};

const listItemSpec: NodeSchema = {
  group: "listItem",
  content: "paragraph block*",
  attrs: {
    label: { default: "•", validate: "string" },
    listType: { default: "bullet", validate: "string" },
    spread: { default: true, validate: "boolean" },
  },
  defining: true,
  parseDOM: [
    {
      tag: "li",
      getAttrs: html((dom) => ({
        label: dom.dataset.label,
        listType: dom.dataset.listType,
        spread: dom.dataset.spread === "true",
      })),
    },
  ],
  toDOM: (node) => [
    "li",
    {
      "data-label": node.attrs.label,
      "data-list-type": node.attrs.listType,
      "data-spread": node.attrs.spread,
    },
    0,
  ],
  parseMarkdown: {
    match: ({ type }) => type === "listItem",
    runner: (state, node, type) => {
      const label = node.label != null ? `${node.label}.` : "•";
      const listType = node.label != null ? "ordered" : "bullet";
      const spread = node.spread ?? true;
      state.openNode(type, { label, listType, spread });
      state.next(node.children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "list_item",
    runner: (state, node) => {
      state.openNode("listItem", undefined, { spread: node.attrs.spread });
      state.next(node.content);
      state.closeNode();
    },
  },
};

const textSpec: NodeSchema = {
  group: "inline",
  parseMarkdown: {
    match: ({ type }) => type === "text",
    runner: (state, node) => {
      state.addText(node.value as string);
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "text",
    runner: (state, node) => {
      state.addNode("text", undefined, node.text as string);
    },
  },
};

const htmlSpec: NodeSchema = {
  atom: true,
  group: "inline",
  inline: true,
  attrs: {
    value: { default: "", validate: "string" },
  },
  toDOM: (node) => {
    const span = document.createElement("span");
    const attr = { "data-value": node.attrs.value, "data-type": "html" };
    span.textContent = node.attrs.value;
    return ["span", attr, node.attrs.value];
  },
  parseDOM: [
    {
      tag: 'span[data-type="html"]',
      getAttrs: (dom: HTMLElement) => ({ value: dom.dataset.value ?? "" }),
    },
  ],
  parseMarkdown: {
    match: ({ type }) => Boolean(type === "html"),
    runner: (state, node, type) => {
      state.addNode(type, { value: node.value as string });
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "html",
    runner: (state, node) => {
      state.addNode("html", undefined, node.attrs.value);
    },
  },
};

const emphasisSpec: MarkSchema = {
  attrs: {
    marker: { default: "*", validate: "string" },
  },
  parseDOM: [
    { tag: "i" },
    { tag: "em" },
    { style: "font-style", getAttrs: (value) => (value === "italic") as false },
  ],
  toDOM: () => ["em", {}],
  parseMarkdown: {
    match: (node) => node.type === "emphasis",
    runner: (state, node, markType) => {
      state.openMark(markType, { marker: node.marker });
      state.next(node.children);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "emphasis",
    runner: (state, mark) => {
      state.withMark(mark, "emphasis", undefined, { marker: mark.attrs.marker });
    },
  },
};

const strongSpec: MarkSchema = {
  attrs: {
    marker: { default: "*", validate: "string" },
  },
  parseDOM: [
    { tag: "b", getAttrs: (node: HTMLElement) => node.style.fontWeight !== "normal" && null },
    { tag: "strong" },
    { style: "font-style", getAttrs: (value) => (value === "bold") as false },
    { style: "font-weight=400", clearMark: (m) => m.type.name === "strong" },
    {
      style: "font-weight",
      getAttrs: (value: string) => /^(bold(er)?|[5-9]\d{2,})$/.test(value) && null,
    },
  ],
  toDOM: () => ["strong", {}],
  parseMarkdown: {
    match: (node) => node.type === "strong",
    runner: (state, node, markType) => {
      state.openMark(markType, { marker: node.marker });
      state.next(node.children);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "strong",
    runner: (state, mark) => {
      state.withMark(mark, "strong", undefined, { marker: mark.attrs.marker });
    },
  },
};

const inlineCodeSpec: MarkSchema = {
  priority: 100,
  code: true,
  inclusive: false,
  parseDOM: [{ tag: "code" }],
  toDOM: () => ["code", {}],
  parseMarkdown: {
    match: (node) => node.type === "inlineCode",
    runner: (state, node, markType) => {
      state.openMark(markType);
      state.addText(node.value as string);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "inlineCode",
    runner: (state, mark, node) => {
      state.withMark(mark, "inlineCode", node.text || "");
      return true;
    },
  },
};

const linkSpec: MarkSchema = {
  attrs: {
    href: { validate: "string" },
    title: { default: null, validate: "string|null" },
  },
  parseDOM: [
    {
      tag: "a[href]",
      getAttrs: html((dom) => ({
        href: pastedLinkTarget(dom),
        title: dom.getAttribute("title"),
      })),
    },
  ],
  toDOM: (mark) => [
    "a",
    {
      ...dispatchHrefAttribute(mark.attrs.href),
      ...mark.attrs,
      href: sanitizeLinkHref(mark.attrs.href),
    },
  ],
  parseMarkdown: {
    match: (node) => node.type === "link",
    runner: (state, node, markType) => {
      const url = node.url as string;
      const title = node.title as string;
      state.openMark(markType, { href: url, title });
      state.next(node.children);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "link",
    runner: (state, mark) => {
      state.withMark(mark, "link", undefined, {
        title: mark.attrs.title,
        url: mark.attrs.href,
      });
    },
  },
};

const strikethroughSpec: MarkSchema = {
  parseDOM: [
    { tag: "del" },
    { style: "text-decoration", getAttrs: (value) => (value === "line-through") as false },
  ],
  toDOM: () => ["del", {}],
  parseMarkdown: {
    match: (node) => node.type === "delete",
    runner: (state, node, markType) => {
      state.openMark(markType);
      state.next(node.children);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "strike_through",
    runner: (state, mark) => {
      state.withMark(mark, "delete");
    },
  },
};

function cellAttrsFromDOM(dom: HTMLElement): Attrs {
  const widthAttr = dom.getAttribute("data-colwidth");
  const widths =
    widthAttr && /^\d+(,\d+)*$/.test(widthAttr) ? widthAttr.split(",").map((s) => Number(s)) : null;
  const colspan = Number(dom.getAttribute("colspan") || 1);
  const alignment = dom.dataset.proofTextAlign || dom.style.textAlign;
  return {
    colspan,
    rowspan: Number(dom.getAttribute("rowspan") || 1),
    colwidth: widths && widths.length === colspan ? widths : null,
    alignment:
      alignment === "left" || alignment === "center" || alignment === "right" ? alignment : "none",
  };
}

function cellDOMAttrs(node: ProseMirrorNode): Attrs {
  const attrs: Record<string, unknown> = {};
  if (node.attrs.colspan !== 1) attrs.colspan = node.attrs.colspan;
  if (node.attrs.rowspan !== 1) attrs.rowspan = node.attrs.rowspan;
  if (node.attrs.colwidth) attrs["data-colwidth"] = node.attrs.colwidth.join(",");
  if (node.attrs.alignment) attrs["data-proof-text-align"] = node.attrs.alignment;
  return attrs;
}

function validateColwidth(value: unknown): void {
  if (value === null) return;
  if (!Array.isArray(value)) throw new TypeError("colwidth must be null or an array");
  for (const item of value) {
    if (typeof item !== "number") {
      throw new TypeError("colwidth must be null or an array of numbers");
    }
  }
}

const cellAttrs: NonNullable<NodeSpec["attrs"]> = {
  colspan: { default: 1, validate: "number" },
  rowspan: { default: 1, validate: "number" },
  colwidth: { default: null, validate: validateColwidth },
  alignment: { default: "none" },
};

const tableSpec: NodeSchema = {
  content: "table_header_row table_row+",
  tableRole: "table",
  isolating: true,
  group: "block",
  parseDOM: [{ tag: "table" }],
  toDOM: () => ["table", ["tbody", 0]],
  disableDropCursor: true,
  parseMarkdown: {
    match: (node) => node.type === "table",
    runner: (state, node, type) => {
      const align = node.align as (string | null)[];
      const children = (node.children as MarkdownNode[]).map((x, i) => ({
        ...x,
        align,
        isHeader: i === 0,
      }));
      state.openNode(type);
      state.next(children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "table",
    runner: (state, node) => {
      const firstLine = node.content.firstChild?.content;
      if (!firstLine) return;
      const align: (string | null)[] = [];
      firstLine.forEach((cell) => {
        align.push(cell.attrs.alignment);
      });
      state.openNode("table", undefined, { align });
      state.next(node.content);
      state.closeNode();
    },
  },
};

const tableHeaderRowSpec: NodeSchema = {
  content: "(table_header)*",
  tableRole: "row",
  parseDOM: [
    { tag: "tr[data-is-header]" },
    {
      tag: "tr",
      getAttrs: (dom: HTMLElement) =>
        dom instanceof HTMLElement && dom.querySelector("th") ? {} : false,
    },
  ],
  toDOM: (): DOMOutputSpec => ["tr", { "data-is-header": true }, 0],
  disableDropCursor: true,
  parseMarkdown: {
    match: (node) => Boolean(node.type === "tableRow" && node.isHeader),
    runner: (state, node, type) => {
      const align = node.align as (string | null)[];
      const children = (node.children as MarkdownNode[]).map((x, i) => ({
        ...x,
        align: align[i],
        isHeader: node.isHeader,
      }));
      state.openNode(type);
      state.next(children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "table_header_row",
    runner: (state, node) => {
      if (node.content.size === 0) return;
      state.openNode("tableRow", undefined, { isHeader: true });
      state.next(node.content);
      state.closeNode();
    },
  },
};

const tableRowSpec: NodeSchema = {
  content: "(table_cell)*",
  tableRole: "row",
  parseDOM: [{ tag: "tr" }],
  toDOM: () => ["tr", 0],
  disableDropCursor: true,
  parseMarkdown: {
    match: (node) => node.type === "tableRow",
    runner: (state, node, type) => {
      const align = node.align as (string | null)[];
      const children = (node.children as MarkdownNode[]).map((x, i) => ({
        ...x,
        align: align[i],
      }));
      state.openNode(type);
      state.next(children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "table_row",
    runner: (state, node) => {
      if (node.content.size === 0) return;
      state.openNode("tableRow");
      state.next(node.content);
      state.closeNode();
    },
  },
};

const tableCellSpec: NodeSchema = {
  content: "paragraph",
  attrs: cellAttrs,
  tableRole: "cell",
  isolating: true,
  parseDOM: [{ tag: "td", getAttrs: (dom: HTMLElement) => cellAttrsFromDOM(dom) }],
  toDOM: (node) => ["td", cellDOMAttrs(node), 0],
  disableDropCursor: true,
  parseMarkdown: {
    match: (node) => node.type === "tableCell" && !node.isHeader,
    runner: (state, node, type) => {
      const align = node.align as string;
      state
        .openNode(type, { alignment: align })
        .openNode(state.schema.nodes.paragraph as NodeType)
        .next(node.children)
        .closeNode()
        .closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "table_cell",
    runner: (state, node) => {
      state.openNode("tableCell").next(node.content).closeNode();
    },
  },
};

const tableHeaderSpec: NodeSchema = {
  content: "paragraph",
  attrs: cellAttrs,
  tableRole: "header_cell",
  isolating: true,
  parseDOM: [{ tag: "th", getAttrs: (dom: HTMLElement) => cellAttrsFromDOM(dom) }],
  toDOM: (node) => ["th", cellDOMAttrs(node), 0],
  disableDropCursor: true,
  parseMarkdown: {
    match: (node) => node.type === "tableCell" && !!node.isHeader,
    runner: (state, node, type) => {
      const align = node.align as string;
      state.openNode(type, { alignment: align });
      state.openNode(state.schema.nodes.paragraph as NodeType);
      state.next(node.children);
      state.closeNode();
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "table_header",
    runner: (state, node) => {
      state.openNode("tableCell");
      state.next(node.content);
      state.closeNode();
    },
  },
};

const footnoteDefinitionSpec: NodeSchema = {
  group: "block",
  content: "block+",
  defining: true,
  attrs: {
    label: { default: "", validate: "string" },
  },
  parseDOM: [
    {
      tag: 'dl[data-type="footnote_definition"]',
      getAttrs: html((dom) => ({ label: dom.dataset.label })),
      contentElement: "dd",
    },
  ],
  toDOM: (node) => {
    const label = node.attrs.label;
    return [
      "dl",
      { "data-label": label, "data-type": "footnote_definition" },
      ["dt", label],
      ["dd", 0],
    ];
  },
  parseMarkdown: {
    match: ({ type }) => type === "footnoteDefinition",
    runner: (state, node, type) => {
      state.openNode(type, { label: node.label }).next(node.children).closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "footnote_definition",
    runner: (state, node) => {
      state
        .openNode("footnoteDefinition", undefined, {
          label: node.attrs.label,
          identifier: node.attrs.label,
        })
        .next(node.content)
        .closeNode();
    },
  },
};

const footnoteReferenceSpec: NodeSchema = {
  group: "inline",
  inline: true,
  atom: true,
  attrs: {
    label: { default: "", validate: "string" },
  },
  parseDOM: [
    {
      tag: 'sup[data-type="footnote_reference"]',
      getAttrs: html((dom) => ({ label: dom.dataset.label })),
    },
  ],
  toDOM: (node) => {
    const label = node.attrs.label;
    return ["sup", { "data-label": label, "data-type": "footnote_reference" }, label];
  },
  parseMarkdown: {
    match: ({ type }) => type === "footnoteReference",
    runner: (state, node, type) => {
      state.addNode(type, { label: node.label });
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "footnote_reference",
    runner: (state, node) => {
      state.addNode("footnoteReference", undefined, undefined, {
        label: node.attrs.label,
        identifier: node.attrs.label,
      });
    },
  },
};

export const taskListItemSpec: NodeSchema = {
  ...listItemSpec,
  attrs: {
    ...listItemSpec.attrs,
    checked: { default: null, validate: "boolean|null" },
  },
  parseDOM: [
    {
      tag: 'li[data-item-type="task"]',
      getAttrs: html((dom) => ({
        label: dom.dataset.label,
        listType: dom.dataset.listType,
        spread: dom.dataset.spread === "true",
        checked: dom.dataset.checked ? dom.dataset.checked === "true" : null,
      })),
    },
    ...(listItemSpec.parseDOM ?? []),
  ],
  toDOM: (node) => {
    if (listItemSpec.toDOM && node.attrs.checked == null) return listItemSpec.toDOM(node);
    return [
      "li",
      {
        "data-item-type": "task",
        "data-label": node.attrs.label,
        "data-list-type": node.attrs.listType,
        "data-spread": node.attrs.spread,
        "data-checked": node.attrs.checked,
      },
      0,
    ];
  },
  parseMarkdown: {
    match: ({ type }) => type === "listItem",
    runner: (state, node, type) => {
      if (node.checked == null) {
        listItemSpec.parseMarkdown.runner(state, node, type);
        return;
      }
      const label = node.label != null ? `${node.label}.` : "•";
      const checked = node.checked != null ? Boolean(node.checked) : null;
      const listType = node.label != null ? "ordered" : "bullet";
      const spread = node.spread ?? true;
      state.openNode(type, { label, listType, spread, checked });
      state.next(node.children);
      state.closeNode();
    },
  },
  toMarkdown: {
    match: (node) => node.type.name === "list_item",
    runner: (state, node) => {
      if (node.attrs.checked == null) {
        listItemSpec.toMarkdown.runner(state, node);
        return;
      }
      const label = node.attrs.label;
      const listType = node.attrs.listType;
      const spread = node.attrs.spread;
      const checked = node.attrs.checked;
      state.openNode("listItem", undefined, { label, listType, spread, checked });
      state.next(node.content);
      state.closeNode();
    },
  },
};

export const commonmarkNodes: readonly NamedNodeSchema[] = [
  ["doc", docSpec],
  ["paragraph", paragraphSpec],
  ["heading", headingSpec],
  ["hardbreak", hardbreakSpec],
  ["blockquote", blockquoteSpec],
  ["code_block", codeBlockSpec],
  ["hr", hrSpec],
  ["image", imageSpec],
  ["bullet_list", bulletListSpec],
  ["ordered_list", orderedListSpec],
  ["list_item", listItemSpec],
  ["html", htmlSpec],
  ["text", textSpec],
];

export const commonmarkMarks: readonly NamedMarkSchema[] = [
  ["emphasis", emphasisSpec],
  ["strong", strongSpec],
  ["inlineCode", inlineCodeSpec],
  ["link", linkSpec],
];

export const gfmNodes: readonly NamedNodeSchema[] = [
  ["list_item", taskListItemSpec],
  ["table", tableSpec],
  ["table_header_row", tableHeaderRowSpec],
  ["table_row", tableRowSpec],
  ["table_header", tableHeaderSpec],
  ["table_cell", tableCellSpec],
  ["footnote_definition", footnoteDefinitionSpec],
  ["footnote_reference", footnoteReferenceSpec],
];

export const gfmMarks: readonly NamedMarkSchema[] = [["strike_through", strikethroughSpec]];
