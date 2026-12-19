import {
  DOMParser,
  type Fragment,
  type Schema,
  type TagParseRule,
} from "@milkdown/kit/prose/model";
import { tableNodeTypes } from "@milkdown/kit/prose/tables";
import {
  type DefaultTreeAdapterTypes,
  defaultTreeAdapter,
  html as parse5Html,
  parseFragment,
  serialize,
} from "parse5";
import { BLOCK_ID_ATTR, BLOCK_ID_DOM_ATTR } from "./editor/schema/block-ids";
import type { CellAlignment } from "./table-cell-alignment";

/**
 * Clipboard HTML read without running or loading anything the clipboard holds, which is whatever
 * the page it was copied from wrote. parse5 parses the HTML in JavaScript, building no DOM,
 * running nothing and loading nothing.
 *
 * The block ids of a paste are decided on its HTML (`decideClipboardBlockIds`), for the block-id
 * plugin's rule (./editor/schema/block-ids-plugin.ts), and whether a paste or a drop is a cut's
 * move is read off the copy token its HTML carries (`carriesCopyToken`, ./transfers.ts).
 *
 * The cells of clipboard HTML that is only a copy of cells are rebuilt as DOM for the editor's
 * parser, element by element, in a document of their own, which has no window, so nothing in it
 * runs or loads either. A cell is rebuilt without the elements that would run, frame or embed
 * something, without event handlers, and without a link's or a form's script or `data:` URL. A
 * cell itself keeps only the attributes the table schema reads its alignment and its block id
 * from. ./clipboard-paste.ts pastes what the parser reads as a grid, each cell with that
 * alignment and that id.
 */

type HtmlElement = DefaultTreeAdapterTypes.Element;
type HtmlParent = DefaultTreeAdapterTypes.ParentNode;
type HtmlAttribute = HtmlElement["attrs"][number];

/** The element clipboard HTML is parsed into the content of: a `<template>`, as a browser parses
 *  markup set on one, so rows and cells stand wherever they are written and a page's `<html>`,
 *  `<head>` and `<body>` tags leave their content in place. parse5 only reads it. It parses with
 *  scripting disabled, as Chromium parses a template's markup: a `<noscript>` holds elements, not
 *  text. */
const TEMPLATE_CONTEXT = defaultTreeAdapter.createElement("template", parse5Html.NS.HTML, []);

// Sets, not records: a tag or attribute name is whatever the clipboard spells, `constructor` too.
const CELL_TAGS: ReadonlySet<string> = new Set(["td", "th"]);

/** What a copy of cells holds beside them: their tables, and the style, script and head elements
 *  a spreadsheet or a page puts there. Any of these inside a cell is that cell's own content. */
const BESIDE_CELLS: ReadonlySet<string> = new Set([
  "table",
  "style",
  "script",
  "meta",
  "link",
  "title",
]);

/** Elements of a copied cell that would run, frame or embed something; a cell is rebuilt without
 *  them. The editor's parser reads nothing of `script`, `style` and `object` (prosemirror-model's
 *  ignored tags) and `embed` holds nothing, so only an `<iframe>`'s fallback text, which a browser
 *  never shows, is left out of what the cell reads. */
const UNREAD_ELEMENTS: ReadonlySet<string> = new Set([
  "script",
  "style",
  "iframe",
  "object",
  "embed",
]);

/** Attributes whose value is a URL a person follows to load a page: a link's `href`, a form's
 *  `action` and a button's `formaction`. The HTML parser names an SVG link's `xlink:href` `href`
 *  too, in the XLink namespace. An image's `src` is not one: an image source runs no script, so a
 *  copied cell's image keeps it, `data:` too, as any other paste keeps it. */
const NAVIGATION_URL_ATTRIBUTES: ReadonlySet<string> = new Set(["href", "action", "formaction"]);

/** The attributes of a copied cell that the table cell schema reads: its alignment, from the
 *  editor's own `data-proof-text-align` or the `style` whose `text-align` another page writes,
 *  and its block id. A cell is rebuilt with these alone. */
const CELL_ATTRIBUTES: ReadonlySet<string> = new Set([
  "data-proof-text-align",
  "style",
  BLOCK_ID_DOM_ATTR,
]);

function childElements(node: HtmlParent): HtmlElement[] {
  return node.childNodes.filter(defaultTreeAdapter.isElementNode);
}

function isCell(element: HtmlElement): boolean {
  return CELL_TAGS.has(element.tagName);
}

/** The attribute the editor's own copy writes on each top-level element of its clipboard HTML: a
 *  fresh token for each copy, by which a paste names the cut it comes from (./transfers.ts). */
export const COPY_TOKEN_ATTR = "data-dispatch-copy";

/** The attribute prosemirror-view writes on its clipboard HTML: the slice's open depths and the
 *  context of the nodes it unwrapped, each type with its attributes. */
const SLICE_ATTR = "data-pm-slice";

/** Every element under `node`, in document order. */
function elementsUnder(node: HtmlParent, found: HtmlElement[]): HtmlElement[] {
  for (const child of childElements(node)) {
    found.push(child);
    elementsUnder(child, found);
  }
  return found;
}

/** The value of `data-pm-slice` with no block id among the context's attributes: a wrapper the
 *  context names stands for a block the copy took part of, which the copy left standing. */
function contextWithoutIds(value: string): string {
  const match = /^(\d+ \d+(?: -\d+)?) (.*)$/s.exec(value);
  if (match === null) return value;
  let context: unknown;
  try {
    context = JSON.parse(match[2]);
  } catch {
    return value;
  }
  if (!Array.isArray(context)) return value;
  let changed = false;
  const next = context.map((entry: unknown) => {
    if (typeof entry !== "object" || entry === null || !(BLOCK_ID_ATTR in entry)) return entry;
    changed = true;
    const { [BLOCK_ID_ATTR]: _, ...attrs } = entry as Record<string, unknown>;
    return attrs;
  });
  return changed ? `${match[1]} ${JSON.stringify(next)}` : value;
}

/** Whether some element of `html` carries the copy token `token`: the clipboard is that copy's. */
export function carriesCopyToken(html: string, token: string): boolean {
  if (!html.includes(token)) return false;
  const fragment = parseFragment(TEMPLATE_CONTEXT, html, { scriptingEnabled: false });
  return elementsUnder(fragment, []).some((element) =>
    element.attrs.some(({ name, value }) => name === COPY_TOKEN_ATTR && value === token)
  );
}

/**
 * `html` with the block ids its paste keeps, decided once on the clipboard HTML so that every
 * reader of the paste reads one decision: an element whose `data-block-id` `keeps` takes, given
 * the id and the element's place among the elements carrying that id in document order, keeps it;
 * every other element loses it, as does each wrapper `data-pm-slice` names, and its block takes a
 * new id. HTML that names no block id is answered as it is.
 */
export function decideClipboardBlockIds(
  html: string,
  keeps: ((id: string, place: number) => boolean) | null
): string {
  if (!html.includes(BLOCK_ID_DOM_ATTR) && !html.includes(SLICE_ATTR)) return html;
  const fragment = parseFragment(TEMPLATE_CONTEXT, html, { scriptingEnabled: false });
  const places = new Map<string, number>();
  let changed = false;
  for (const element of elementsUnder(fragment, [])) {
    const slice = element.attrs.find(({ name }) => name === SLICE_ATTR);
    if (slice !== undefined) {
      const value = contextWithoutIds(slice.value);
      changed ||= value !== slice.value;
      slice.value = value;
    }
    const index = element.attrs.findIndex(({ name }) => name === BLOCK_ID_DOM_ATTR);
    if (index < 0) continue;
    const id = element.attrs[index].value;
    const place = places.get(id) ?? 0;
    places.set(id, place + 1);
    if (keeps?.(id, place) === true) continue;
    element.attrs.splice(index, 1);
    changed = true;
  }
  return changed ? serialize(fragment) : html;
}

// Each row that holds a cell, in document order. A table nested in a copied cell is that cell's
// content, not rows of the grid, so no cell is searched.
function cellRows(node: HtmlParent, rows: HtmlElement[]): HtmlElement[] {
  for (const child of childElements(node)) {
    if (isCell(child)) continue;
    if (child.tagName === "tr" && childElements(child).some(isCell)) rows.push(child);
    cellRows(child, rows);
  }
  return rows;
}

// Whether the HTML holds text or an image outside its cells and what stands beside them.
// `inCell` is whether `node` is a cell or inside one.
function holdsMoreThanCells(node: HtmlParent, inCell: boolean): boolean {
  return node.childNodes.some((child) => {
    if (defaultTreeAdapter.isTextNode(child)) return /\S/.test(child.value);
    if (!defaultTreeAdapter.isElementNode(child)) return false;
    if (!inCell && BESIDE_CELLS.has(child.tagName)) return false;
    return child.tagName === "img" || holdsMoreThanCells(child, inCell || isCell(child));
  });
}

/** Whether the page `value` leads to runs script or is the URL's own content: a `javascript:`,
 *  `vbscript:` or `data:` URL. `URL` parses it as a browser parses a link, dropping the same
 *  control characters and spaces; a relative URL, which it refuses, is neither. */
function isUnsafeNavigationUrl(value: string): boolean {
  try {
    const { protocol } = new URL(value);
    return protocol === "javascript:" || protocol === "vbscript:" || protocol === "data:";
  } catch {
    return false;
  }
}

/** Sets each of `attrs` on `element`, but for event handlers and the unsafe URLs of links and
 *  forms. */
function setInertAttributes(element: Element, attrs: readonly HtmlAttribute[]): void {
  for (const { name, namespace, prefix, value } of attrs) {
    if (/^on/i.test(name)) continue;
    if (NAVIGATION_URL_ATTRIBUTES.has(name) && isUnsafeNavigationUrl(value)) continue;
    try {
      if (namespace) element.setAttributeNS(namespace, prefix ? `${prefix}:${name}` : name, value);
      else element.setAttribute(name, value);
    } catch {
      // An attribute name the DOM refuses names nothing the editor's parser reads.
    }
  }
}

/** `source` as an element of `inert`, without its event handlers and the unsafe URLs of its links
 *  and forms; null when the DOM refuses its name, which the HTML parser takes as it is written. */
function inertElement(inert: Document, source: HtmlElement): Element | null {
  let element: Element;
  try {
    element =
      source.namespaceURI === parse5Html.NS.HTML
        ? inert.createElement(source.tagName)
        : inert.createElementNS(source.namespaceURI, source.tagName);
  } catch {
    return null;
  }
  setInertAttributes(element, source.attrs);
  return element;
}

/** Rebuilds the children of `source` under `target`, in `target`'s document. An element the DOM
 *  refuses to create leaves its children in its place, as the editor's parser reads an element it
 *  has no rule for. A `<template>`'s content is no child of it, so it stays behind. */
function appendInert(target: Element, source: HtmlParent): void {
  const inert = target.ownerDocument;
  for (const child of source.childNodes) {
    if (defaultTreeAdapter.isTextNode(child)) {
      target.append(inert.createTextNode(child.value));
    } else if (defaultTreeAdapter.isElementNode(child) && !UNREAD_ELEMENTS.has(child.tagName)) {
      const element = inertElement(inert, child);
      appendInert(element ?? target, child);
      if (element) target.append(element);
    }
  }
}

/** The cells of clipboard HTML that is only a copy of cells, row by row, each rebuilt as an
 *  element of a document that has no window, with the attributes its alignment and its block id
 *  are read from; null for any other HTML. */
export function inertCells(html: string): HTMLElement[][] | null {
  if (html.length === 0) return null;
  const fragment = parseFragment(TEMPLATE_CONTEXT, html, { scriptingEnabled: false });
  const rows = cellRows(fragment, []);
  if (rows.length === 0 || holdsMoreThanCells(fragment, false)) return null;
  const inert = document.implementation.createHTMLDocument("");
  return rows.map((tr) =>
    childElements(tr)
      .filter(isCell)
      .map((td) => {
        const cell = inert.createElement(td.tagName);
        setInertAttributes(
          cell,
          td.attrs.filter(({ name }) => CELL_ATTRIBUTES.has(name))
        );
        appendInert(cell, td);
        return cell;
      })
  );
}

/** A cell of clipboard HTML that is only a copy of cells: what the editor's parser reads in it,
 *  and the alignment and the block id the schema reads off it. */
export interface CopiedCell {
  alignment: CellAlignment;
  blockId: string | null;
  content: Fragment;
}

/** The parse rules of the schema's header cell and cell types, which a copied cell's attributes
 *  are read with, so that the table schema's own `getFromDOM` is the one reader. */
function cellParseRules(schema: Schema): readonly TagParseRule[] {
  const { cell, header_cell } = tableNodeTypes(schema);
  return [header_cell, cell].flatMap((type) => type.spec.parseDOM ?? []);
}

/** The `alignment` and the block id that the first of `rules` to take `cell` reads off it, a rule
 *  whose tag `cell` matches and whose `getAttrs` does not refuse it; "none" and no id where no
 *  rule reads them. */
function cellAttributes(
  cell: HTMLElement,
  rules: readonly TagParseRule[]
): Pick<CopiedCell, "alignment" | "blockId"> {
  for (const rule of rules) {
    if (rule.tag === undefined || !cell.matches(rule.tag)) continue;
    const attrs = rule.getAttrs ? rule.getAttrs(cell) : rule.attrs;
    if (attrs === false) continue;
    const blockId = attrs?.[BLOCK_ID_ATTR];
    return {
      alignment: attrs?.alignment ?? "none",
      blockId: typeof blockId === "string" && blockId !== "" ? blockId : null,
    };
  }
  return { alignment: "none", blockId: null };
}

/** What the editor's parser reads in each cell of clipboard HTML that is only a copy of cells,
 *  with the cell's alignment and block id, row by row; null for any other HTML. */
export function htmlTableCells(html: string, schema: Schema): CopiedCell[][] | null {
  const rows = inertCells(html);
  if (rows === null) return null;
  const parser = DOMParser.fromSchema(schema);
  const rules = cellParseRules(schema);
  return rows.map((cells) =>
    cells.map((cell) => ({
      ...cellAttributes(cell, rules),
      content: parser.parseSlice(cell).content,
    }))
  );
}
