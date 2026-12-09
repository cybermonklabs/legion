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
} from "parse5";

/**
 * The cells of clipboard HTML that is only a copy of cells, read without running or loading
 * anything the clipboard holds, which is whatever the page it was copied from wrote. parse5 parses
 * the HTML in JavaScript, building no DOM, running nothing and loading nothing. Only the copied
 * cells are rebuilt as DOM for the editor's parser, element by element, in a document of their
 * own, which has no window, so nothing in it runs or loads either. A cell is rebuilt without the
 * elements that would run, frame or embed something, without event handlers, and without a link's
 * or a form's script or `data:` URL. A cell itself keeps only the attributes the table schema
 * reads its alignment from. ./clipboard-paste.ts pastes what the parser reads as a grid, each cell
 * with that alignment.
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

/** The attributes of a copied cell that the table cell schema reads its alignment from: the
 *  editor's own `data-proof-text-align`, and the `style` whose `text-align` another page writes.
 *  A cell is rebuilt with these alone. */
const CELL_ALIGNMENT_ATTRIBUTES: ReadonlySet<string> = new Set(["data-proof-text-align", "style"]);

function childElements(node: HtmlParent): HtmlElement[] {
  return node.childNodes.filter(defaultTreeAdapter.isElementNode);
}

function isCell(element: HtmlElement): boolean {
  return CELL_TAGS.has(element.tagName);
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
 *  element of a document that has no window, with the attributes its alignment is read from; null
 *  for any other HTML. */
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
          td.attrs.filter(({ name }) => CELL_ALIGNMENT_ATTRIBUTES.has(name))
        );
        appendInert(cell, td);
        return cell;
      })
  );
}

/** The alignments the table cell schema reads off a cell: "none" for a cell that aligns nowhere. */
type CellAlignment = "left" | "center" | "right" | "none";

/** A cell of clipboard HTML that is only a copy of cells: what the editor's parser reads in it,
 *  and the alignment the schema reads off it. */
export interface CopiedCell {
  alignment: CellAlignment;
  content: Fragment;
}

/** The parse rules of the schema's header cell and cell types, which a copied cell's alignment is
 *  read with, so that the table schema's own `getFromDOM` is the one reader. */
function cellParseRules(schema: Schema): readonly TagParseRule[] {
  const { cell, header_cell } = tableNodeTypes(schema);
  return [header_cell, cell].flatMap((type) => type.spec.parseDOM ?? []);
}

/** The `alignment` that the first of `rules` to take `cell` reads off it, a rule whose tag `cell`
 *  matches and whose `getAttrs` does not refuse it; "none" where no rule reads one. */
function cellAlignment(cell: HTMLElement, rules: readonly TagParseRule[]): CellAlignment {
  for (const rule of rules) {
    if (rule.tag === undefined || !cell.matches(rule.tag)) continue;
    const attrs = rule.getAttrs ? rule.getAttrs(cell) : rule.attrs;
    if (attrs === false) continue;
    return attrs?.alignment ?? "none";
  }
  return "none";
}

/** What the editor's parser reads in each cell of clipboard HTML that is only a copy of cells,
 *  with the cell's alignment, row by row; null for any other HTML. */
export function htmlTableCells(html: string, schema: Schema): CopiedCell[][] | null {
  const rows = inertCells(html);
  if (rows === null) return null;
  const parser = DOMParser.fromSchema(schema);
  const rules = cellParseRules(schema);
  return rows.map((cells) =>
    cells.map((cell) => ({
      alignment: cellAlignment(cell, rules),
      content: parser.parseSlice(cell).content,
    }))
  );
}
