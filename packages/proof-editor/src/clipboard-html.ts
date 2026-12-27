import {
  type Attrs,
  DOMParser,
  Fragment,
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
import { BLOCK_ID_ATTR, BLOCK_ID_DOM_ATTR } from "./editor/schema/block-ids";

type HtmlElement = DefaultTreeAdapterTypes.Element;
type HtmlParent = DefaultTreeAdapterTypes.ParentNode;
type HtmlAttribute = HtmlElement["attrs"][number];

const TEMPLATE_CONTEXT = defaultTreeAdapter.createElement("template", parse5Html.NS.HTML, []);

const CELL_TAGS: ReadonlySet<string> = new Set(["td", "th"]);

const BESIDE_CELLS: ReadonlySet<string> = new Set([
  "table",
  "style",
  "script",
  "meta",
  "link",
  "title",
]);

const UNREAD_ELEMENTS: ReadonlySet<string> = new Set([
  "script",
  "style",
  "iframe",
  "object",
  "embed",
]);

const NAVIGATION_URL_ATTRIBUTES: ReadonlySet<string> = new Set(["href", "action", "formaction"]);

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

export const COPY_TOKEN_ATTR = "data-dispatch-copy";

function elementsUnder(node: HtmlParent, found: HtmlElement[]): HtmlElement[] {
  for (const child of childElements(node)) {
    found.push(child);
    elementsUnder(child, found);
  }
  return found;
}

export function carriesCopyToken(html: string, token: string): boolean {
  if (!html.includes(token)) return false;
  const fragment = parseFragment(TEMPLATE_CONTEXT, html, { scriptingEnabled: false });
  return elementsUnder(fragment, []).some((element) =>
    element.attrs.some(({ name, value }) => name === COPY_TOKEN_ATTR && value === token)
  );
}

function cellRows(node: HtmlParent, rows: HtmlElement[]): HtmlElement[] {
  for (const child of childElements(node)) {
    if (isCell(child)) continue;
    if (child.tagName === "tr" && childElements(child).some(isCell)) rows.push(child);
    cellRows(child, rows);
  }
  return rows;
}

function holdsMoreThanCells(node: HtmlParent, inCell: boolean): boolean {
  return node.childNodes.some((child) => {
    if (defaultTreeAdapter.isTextNode(child)) return /\S/.test(child.value);
    if (!defaultTreeAdapter.isElementNode(child)) return false;
    if (!inCell && BESIDE_CELLS.has(child.tagName)) return false;
    return child.tagName === "img" || holdsMoreThanCells(child, inCell || isCell(child));
  });
}

function isUnsafeNavigationUrl(value: string): boolean {
  try {
    const { protocol } = new URL(value);
    return protocol === "javascript:" || protocol === "vbscript:" || protocol === "data:";
  } catch {
    return false;
  }
}

function setInertAttributes(element: Element, attrs: readonly HtmlAttribute[]): void {
  for (const { name, namespace, prefix, value } of attrs) {
    if (/^on/i.test(name)) continue;
    if (NAVIGATION_URL_ATTRIBUTES.has(name) && isUnsafeNavigationUrl(value)) continue;
    try {
      if (namespace) element.setAttributeNS(namespace, prefix ? `${prefix}:${name}` : name, value);
      else element.setAttribute(name, value);
    } catch {}
  }
}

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

/**
 * The cells of `html`, clipboard HTML that holds table cells and nothing beside them, rebuilt in
 * an inert document from one parse of `html`, row by row, or null for any other HTML. Each cell,
 * and each element in it, keeps the block id `html` gives it: the paste of the cells decides them
 * on the nodes they parse to (./clipboard-paste.ts).
 */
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

function cellParseRules(schema: Schema): readonly TagParseRule[] {
  const { cell, header_cell } = tableNodeTypes(schema);
  return [header_cell, cell].flatMap((type) => type.spec.parseDOM ?? []);
}

function cellAttributes(cell: HTMLElement, rules: readonly TagParseRule[]): Attrs {
  for (const rule of rules) {
    if (rule.tag === undefined || !cell.matches(rule.tag)) continue;
    const attrs = rule.getAttrs ? rule.getAttrs(cell) : rule.attrs;
    if (attrs === false) continue;
    const blockId = attrs?.[BLOCK_ID_ATTR];
    return {
      alignment: attrs?.alignment ?? "none",
      [BLOCK_ID_ATTR]: typeof blockId === "string" && blockId !== "" ? blockId : null,
    };
  }
  return { alignment: "none", [BLOCK_ID_ATTR]: null };
}

/** The cells `inertCells` rebuilds from `html`, read through `schema`: a row node of each row's
 *  cells, each a cell node with its alignment and block id, by the schema's cell rules, holding
 *  the content it parses to, and every block id `html` names. */
export function htmlTableCells(html: string, schema: Schema): Fragment | null {
  const rows = inertCells(html);
  if (rows === null) return null;
  const parser = DOMParser.fromSchema(schema);
  const rules = cellParseRules(schema);
  const { row, cell } = tableNodeTypes(schema);
  return Fragment.from(
    rows.map((cells) =>
      row.create(
        null,
        cells.map((dom) => cell.create(cellAttributes(dom, rules), parser.parseSlice(dom).content))
      )
    )
  );
}
