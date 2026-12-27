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

const SLICE_ATTR = "data-pm-slice";

function elementsUnder(node: HtmlParent, found: HtmlElement[]): HtmlElement[] {
  for (const child of childElements(node)) {
    found.push(child);
    elementsUnder(child, found);
  }
  return found;
}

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

export function carriesCopyToken(html: string, token: string): boolean {
  if (!html.includes(token)) return false;
  const fragment = parseFragment(TEMPLATE_CONTEXT, html, { scriptingEnabled: false });
  return elementsUnder(fragment, []).some((element) =>
    element.attrs.some(({ name, value }) => name === COPY_TOKEN_ATTR && value === token)
  );
}

export function decideClipboardBlockIds(
  html: string,
  keeps: ((id: string, place: number) => boolean) | null
): string {
  const names = html.toLowerCase();
  if (!names.includes(BLOCK_ID_DOM_ATTR) && !names.includes(SLICE_ATTR)) return html;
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
  return changed ? serialize(fragment, { scriptingEnabled: false }) : html;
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

export interface CopiedCell {
  alignment: CellAlignment;
  blockId: string | null;
  content: Fragment;
}

function cellParseRules(schema: Schema): readonly TagParseRule[] {
  const { cell, header_cell } = tableNodeTypes(schema);
  return [header_cell, cell].flatMap((type) => type.spec.parseDOM ?? []);
}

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
