// R2's and R7's keys that change nothing (spec v71, with plan v77, v78 and v82's independent plain move).
// A held key must leave the box's text and caret as they were, whatever the editor does.
// No-item keys follow the editor's reading, except for difference (2)'s own-marker items.
// A read-back refusal follows the plain move alone: no outside line is repaired.
import { type CaseSpec, type ItemPlaces, offsetOf, type Place, r7Offset } from "./cases.ts";
import {
  definitionsOf,
  type GfmItem,
  inlineOffset,
  inlineSize,
  type Leaf,
  HARD_BREAK,
  markdownLeaves,
  type MarkRun,
  markRuns,
  type MdNode,
  proseWords,
  sameItems,
  serializeLeaves,
  type SourceLeaf,
  tableWords,
} from "./items.ts";
import { boxMarkerLines } from "./named.ts";

/** Stable ids for the PR's no-change counts: Tab with no item to sink, Shift+Tab with no item
 *  to lift, and a plain move that the box's read-back refuses. */
export type NoOpKind = "first-item" | "first-level" | "read-back-refusal";
export const NO_OP_KINDS: readonly NoOpKind[] = ["first-item", "first-level", "read-back-refusal"];

/** A list item of the text's GFM tree, in document order (the order of `itemPlaces`): its node,
 *  the list that holds it and its index there, its parent item's index (-1 at a list's first
 *  level, where a footnote definition holds the list too: the editor lifts no item out of a
 *  definition, and ruling 9 has the box act inside it), how many items hold it with itself counted,
 *  its lines (from 0), its marker's offset in the text and in its line, its marker's column after
 *  the line's quotes, its marker and the width the marker and its padding take. Where only blanks
 *  follow the marker on its line, the width ends one column past the marker: trailing padding is
 *  no content (plan v78 item 21). Every content column of the plain move is the marker's column
 *  plus this width. A footnote definition's later lines hold its content 4 columns past its label,
 *  whatever the label's width, so a marker that follows labels on its line (`labels`, `[^1]: ` of
 *  `- [^1]: - a`) takes its column as those lines count it: `labelShift` columns left of where it
 *  stands. */
interface ListItem {
  readonly node: MdNode;
  readonly list: MdNode;
  readonly index: number;
  readonly parent: number;
  /** The item that holds it, through a footnote definition too (-1 for none): a move of that item
   *  moves it along. */
  readonly holder: number;
  readonly depth: number;
  readonly startLine: number;
  readonly endLine: number;
  readonly markerAt: number;
  readonly markerIndex: number;
  readonly markerCol: number;
  readonly token: string;
  readonly width: number;
  /** Whether a footnote definition holds the item's list. */
  readonly definition: boolean;
  /** Each footnote label before the marker on its line: its offset in the line and the offset where
   *  its definition's content starts there. */
  readonly labels: readonly { readonly index: number; readonly content: number }[];
  readonly labelShift: number;
}

/** A line's quotes, which a line's indent is counted after. */
const LEAD = /^(?:[ \t]*>[ \t]?)*/;

/** A list number by which micromark lets no paragraph be interrupted: any but a lone `1`. */
const NO_INTERRUPTING_NUMBER = /^(?!1[.)]$)\d/;

/** The width of `blanks`, a tab to the next multiple of four. */
export function widthOf(blanks: string): number {
  let width = 0;
  for (const character of blanks) width = character === "\t" ? width + 4 - (width % 4) : width + 1;
  return width;
}

/** A line's quotes, its indent after them, and the rest of the line. */
function indentOf(line: string): { readonly lead: string; readonly indent: number; readonly rest: string } {
  const lead = LEAD.exec(line)?.[0] ?? "";
  const blanks = /^[ \t]*/.exec(line.slice(lead.length))?.[0] ?? "";
  return { indent: widthOf(blanks), lead, rest: line.slice(lead.length + blanks.length) };
}

/** Whether `line` is a blank line of a list with `quotes` quotes around it: blanks and at most
 *  those quotes. An empty line of a quote that an item of that list holds is that quote's own. */
function blankIn(line: string, quotes: number): boolean {
  const { lead, rest } = indentOf(line);
  return rest === "" && (lead.match(/>/g) ?? []).length <= quotes;
}

/** Shift a moved line by `by` after `lead`, the quotes around the moved block (plan v83 item 22).
 *  On a literal line of code or HTML, `boundary` is the absolute column where that block's own
 *  content starts on that line (`literalLinesOf`, plan v85). Write the columns up to it as spaces
 *  at their old width plus `by`; a tab the boundary cuts becomes only its remaining columns as
 *  spaces, and every byte after the boundary stays. Leading blanks stop that walk at the first
 *  other byte, such as a marker. On any other line (`boundary` undefined) the leading blanks are
 *  only columns: its whole indent becomes
 *  spaces at exactly its old column plus `by`. A line of only blanks moves only inside code or
 *  HTML; one with nothing after its quotes stays. Tabs count from the line's start. */
function shiftLine(line: string, by: number, lead: string, boundary: number | undefined): string {
  if (by === 0) return line;
  const tail = line.slice(lead.length);
  if (/^[ \t]*$/.test(tail) && (boundary === undefined || tail === "")) return line;
  const base = widthOf(lead);
  if (boundary === undefined) {
    const blanks = /^[ \t]*/.exec(tail)?.[0] ?? "";
    const column = widthOf(line.slice(0, lead.length + blanks.length)) - base;
    return `${lead}${" ".repeat(Math.max(0, column + by))}${tail.slice(blanks.length)}`;
  }
  let column = base;
  let at = lead.length;
  let remainder = "";
  while (column < boundary && (line[at] === " " || line[at] === "\t")) {
    const next = column + (line[at++] === "\t" ? 4 - (column % 4) : 1);
    if (next > boundary) remainder = " ".repeat(next - boundary);
    column = Math.min(next, boundary);
  }
  return `${lead}${" ".repeat(Math.max(0, column - base + by))}${remainder}${line.slice(at)}`;
}

function lineStarts(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts;
}

function lineOf(starts: readonly number[], offset: number): number {
  let line = 0;
  while (line + 1 < starts.length && starts[line + 1] <= offset) line++;
  return line;
}

/** The list items of `tree`, parsed from `text`, in document order (`ListItem`). Each ends at its
 *  last own line. micromark ends an item at the next item's marker, past that line's start, where
 *  its last block took the line ending before it, as an unclosed fence does; such an item ends
 *  on the line before the first later item that is not its own descendant. */
function listItemsOf(text: string, tree: MdNode): ListItem[] {
  const starts = lineStarts(text);
  const lines = text.split("\n");
  const out: ListItem[] = [];
  const visit = (node: MdNode, parent: number, holder: number, depth: number, definitions: readonly MdNode[]) => {
    for (const child of node.children ?? []) {
      if (child.type === "footnoteDefinition") {
        visit(child, -1, holder, depth, [...definitions, child]);
        continue;
      }
      if (child.type !== "list") {
        visit(child, parent, holder, depth, definitions);
        continue;
      }
      for (const [index, item] of (child.children ?? []).entries()) {
        const markerAt = item.position?.start.offset ?? 0;
        const end = item.position?.end?.offset ?? markerAt;
        const startLine = lineOf(starts, markerAt);
        const line = lines[startLine];
        // A label's definition holds its content on the label's line where its first block starts.
        const labels = definitions.flatMap((definition) => {
          const at = definition.position?.start.offset ?? 0;
          const content = definition.children?.[0]?.position?.start.offset ?? markerAt;
          return lineOf(starts, at) === startLine && at < markerAt ? [{ content: content - starts[startLine], index: at - starts[startLine] }] : [];
        });
        // The content column of the last quote that opens the line before the marker, past an outer
        // item's marker or a label too (`- > - b`). A quote's content starts one column after `>`,
        // even where that column is part of a tab.
        let quoteContent = 0;
        const outers = out.filter((each) => each.startLine === startLine);
        for (let at = 0; at < markerAt - starts[startLine]; ) {
          const outer = outers.find((each) => each.markerIndex === at);
          const label = labels.find((each) => each.index === at);
          if (line[at] === " " || line[at] === "\t") at++;
          else if (outer !== undefined) at += outer.token.length;
          else if (label !== undefined) at = label.content;
          else if (line[at] === ">") {
            at++;
            quoteContent = widthOf(line.slice(0, at)) + Number(line[at] === " " || line[at] === "\t");
          } else break;
        }
        const token = /^(?:[-+*]|\d{1,9}[.)])/.exec(text.slice(markerAt))?.[0] ?? "-";
        const after = text.slice(markerAt + token.length, starts[startLine] + line.length);
        const padding = /^[ \t]*/.exec(after)?.[0] ?? "";
        const beforePadding = line.slice(0, markerAt - starts[startLine] + token.length);
        const paddingWidth = widthOf(beforePadding + padding) - widthOf(beforePadding);
        const width = after.trim() === "" || paddingWidth >= 5 ? token.length + 1 : token.length + paddingWidth;
        const labelShift = labels.reduce((shift, label) => shift + widthOf(line.slice(0, label.content)) - widthOf(line.slice(0, label.index)) - 4, 0);
        out.push({
          definition: node.type === "footnoteDefinition",
          depth: depth + 1,
          endLine: lineOf(starts, Math.max(markerAt, end - 1)),
          holder,
          index,
          labels,
          labelShift,
          list: child,
          markerAt,
          markerCol: widthOf(line.slice(0, markerAt - starts[startLine])) - quoteContent - labelShift,
          markerIndex: markerAt - starts[startLine],
          node: item,
          parent,
          startLine,
          token,
          width,
        });
        visit(item, out.length - 1, out.length - 1, depth + 1, definitions);
      }
    }
  };
  visit(tree, -1, -1, 0, []);
  return out.map((item, index) => {
    let next = index + 1;
    while (next < out.length && out[next].depth > item.depth) next++;
    return next === out.length || out[next].startLine > item.endLine
      ? item
      : { ...item, endLine: Math.max(item.startLine, out[next].startLine - 1) };
  });
}

/** Actual container tokens on one source line: list markers come from parsed items, quote
 *  markers are counted only to the parsed quote depth and within three columns of the current
 *  container. An indented `>` on a lazy paragraph line is a word, not a quote marker. */
function containerMarkers(line: string, items: readonly ListItem[], quotes: number, content = 0): { from: number; end: number }[] {
  const found: { from: number; end: number }[] = [];
  let at = 0;
  let seenQuotes = 0;
  while (at < line.length) {
    while (line[at] === " " || line[at] === "\t") at++;
    const item = items.find((item) => item.markerIndex === at);
    if (item !== undefined) {
      found.push({ from: at, end: at + item.token.length });
      at += item.token.length;
      content = widthOf(line.slice(0, item.markerIndex)) + item.width;
    } else if (line[at] === ">" && seenQuotes < quotes && widthOf(line.slice(0, at)) - content <= 3) {
      found.push({ from: at, end: at + 1 });
      at++;
      seenQuotes++;
      content = widthOf(line.slice(0, at)) + Number(line[at] === " " || line[at] === "\t");
    } else break;
  }
  return found;
}

function parentContentColumn(items: readonly ListItem[], lines: readonly string[], line: number): number {
  const parent = items.findLast((item) => item.startLine < line && item.endLine >= line);
  return parent === undefined ? 0 : widthOf(lines[parent.startLine].slice(0, parent.markerIndex)) - parent.labelShift + parent.width;
}

/** Each literal source line of a code or HTML AST node, with the visual column, tabs expanded
 *  from the line's start, where that block's own content starts on that line inside the innermost
 *  item or quote that holds it (plan v85 item 22); a move keeps the bytes past it (`shiftLine`).
 *  Every line of indented code is literal, its boundary that container's content column plus 4.
 *  A fenced block's lines after its opening fence line are literal, up to but not including its
 *  closing fence line, each at the container's content column plus the fence's indent; an
 *  unclosed fence's last line stays literal. An HTML block's lines after its first are literal,
 *  at the container's content column. Opening and closing fence lines and an HTML block's first
 *  line are structure, so they take the whole-indent rule: micromark starts an HTML node at the
 *  container's content column, but that line's indent is not content Markdown keeps. Columns, not
 *  node offsets, since a container's content column can fall inside a tab. A type 6 or 7 HTML
 *  block ends before a blank line, so that blank line is none of its lines. */
function literalLinesOf(text: string, tree: MdNode, items: readonly ListItem[]): Map<number, number> {
  const starts = lineStarts(text);
  const lines = text.split("\n");
  const boundaries = new Map<number, number>();
  const itemOf = new Map(items.map((item) => [item.node, item]));
  const columnAt = (offset: number) => widthOf(text.slice(starts[lineOf(starts, offset)], offset));
  // The content column of the innermost item or quote that holds a block, on `line`.
  const containerColumn = (containers: readonly MdNode[], line: number) => {
    const inner = containers[containers.length - 1];
    const item = inner === undefined ? undefined : itemOf.get(inner);
    if (item !== undefined) return widthOf(lines[item.startLine].slice(0, item.markerIndex)) - item.labelShift + item.width;
    const quotes = containers.filter((node) => node.type === "blockquote").length;
    const markers = containerMarkers(lines[line], items.filter((item) => item.startLine === line), quotes, parentContentColumn(items, lines, line));
    const quote = markers.findLast(({ from }) => lines[line][from] === ">");
    if (quote === undefined) return 0;
    const after = lines[line][quote.end];
    return widthOf(lines[line].slice(0, quote.end)) + Number(after === " " || after === "\t");
  };
  const visit = (node: MdNode, containers: readonly MdNode[]) => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if ((node.type === "code" || node.type === "html") && start !== undefined && end !== undefined) {
      const fenced = node.type === "code" && (text[start] === "`" || text[start] === "~");
      const first = lineOf(starts, start);
      const last = lineOf(starts, Math.max(start, end - 1));
      // A fence's indent past the container's content column, on its opening line.
      const fenceIndent = fenced ? columnAt(start) - containerColumn(containers, first) : 0;
      const past = fenced ? fenceIndent : node.type === "code" ? 4 : 0;
      for (let line = node.type === "code" && !fenced ? first : first + 1; line <= last; line++)
        boundaries.set(line, containerColumn(containers, line) + past);
      if (fenced && last > first) {
        // A closing fence: the span's last line, under 4 columns past the container's content
        // column, then the opening fence's character at least as many times, then only blanks.
        const opening = /^(`{3,}|~{3,})/.exec(text.slice(start))?.[0] ?? "```";
        const lead = LEAD.exec(lines[last])?.[0] ?? "";
        const blanks = /^[ \t]*/.exec(lines[last].slice(lead.length))?.[0] ?? "";
        const indent = widthOf(lines[last].slice(0, lead.length + blanks.length)) - containerColumn(containers, last);
        const closing = new RegExp(`^${opening[0]}{${opening.length},}[ \\t]*$`);
        if (indent < 4 && closing.test(lines[last].slice(lead.length + blanks.length))) boundaries.delete(last);
      }
    }
    const inner = node.type === "listItem" || node.type === "blockquote" ? [...containers, node] : containers;
    for (const child of node.children ?? []) visit(child, inner);
  };
  visit(tree, []);
  return boundaries;
}

/** A unit's source anchor distinguishes nested items on one line (`- - Bravo`) as well as
 *  equal-word items on different lines. The innermost item on a line keeps its anchor when a
 *  lift removes an outer marker. Lists are not units; container children are not their words. */
interface Unit {
  readonly id: string;
  readonly node: MdNode;
  readonly line: number;
  readonly container: string | null;
  readonly kind: string;
  readonly words: string;
  readonly depth: number;
  readonly quotes: number;
  readonly checked: boolean | null;
}

/** Plan v86: only an HTML block's opening indent is read by columns, with tabs starting at the
 *  node's real source column. Its tag and all later bytes stay exact. Independent of the
 *  comparison's block reader and of the production helper. */
function htmlWords(text: string, node: MdNode): string {
  const value = node.value ?? "";
  const at = node.position?.start.offset ?? 0;
  const start = text.lastIndexOf("\n", at - 1) + 1;
  const column = widthOf(text.slice(start, at));
  const blanks = /^[ \t]*/.exec(value)?.[0] ?? "";
  const width = widthOf(`${" ".repeat(column)}${blanks}`) - column;
  return `${" ".repeat(width)}${value.slice(blanks.length)}`;
}

/** An item's task state as GFM reads its own box, the one that opens the item's content, on its
 *  marker line or, where that line holds nothing past the marker, on the next; null for a node
 *  that is no task. micromark also takes a box that opens a later paragraph of the item, right
 *  after an empty sub-item, as the item's own (`* [ ] a` / `  * b` / blank / `  *` / `  [x] c`
 *  reads `a`'s item as checked), where the box's reader and the editor read that box as words. */
function taskStateOf(text: string, node: MdNode): boolean | null {
  if (typeof node.checked !== "boolean") return null;
  const box = /^(?:[-+*]|\d{1,9}[.)])(?:[ \t]*\r?\n(?:[ \t]*>)*)?[ \t]*\[([ xX\t])\](?=[ \t\r\n]|$)/.exec(text.slice(node.position?.start.offset ?? 0));
  return box === null ? null : box[1] !== " " && box[1] !== "\t";
}

/** The family a unit's id counts it in on its line: each kind of container its own, so a leaf that
 *  a key puts on a line or takes off it moves no container's id, and every leaf one. */
function unitFamily(kind: string): string {
  return kind === "item" || kind === "blockquote" || kind === "footnoteDefinition" ? kind : "leaf";
}

function unitsOf(text: string, tree: MdNode, sourceLines: readonly (number | undefined)[]): Unit[] {
  const starts = lineStarts(text);
  const definitions = definitionsOf(tree);
  const words = (node: MdNode) => proseWords(serializeLeaves(codeAsRead(markdownLeaves(text, node.children ?? [], definitions))));
  const raw: { node: MdNode; line: number; at: number; container: MdNode | null; kind: string; words: string; depth: number; quotes: number; checked: boolean | null }[] = [];
  const add = (node: MdNode, container: MdNode | null, kind: string, own: string, depth: number, quotes: number) => {
    const at = node.position?.start.offset ?? 0;
    const line = sourceLines[lineOf(starts, at)];
    if (line !== undefined)
      raw.push({ at, checked: taskStateOf(text, node), container, depth, kind, line, node, quotes, words: own });
  };
  const visit = (node: MdNode, container: MdNode | null, depth: number, quotes: number) => {
    for (const child of node.children ?? []) {
      if (child.type === "list") visit(child, container, depth, quotes);
      else if (child.type === "listItem") {
        const first = child.children?.[0];
        add(child, container, "item", first?.type === "paragraph" ? words(first) : "", depth + 1, quotes);
        visit(child, child, depth + 1, quotes);
      } else if (child.type === "blockquote") {
        add(child, container, "blockquote", "", depth, quotes);
        visit(child, child, depth, quotes + 1);
      } else if (child.type === "footnoteDefinition") {
        add(child, container, "footnoteDefinition", child.label ?? "", depth, quotes);
        visit(child, child, depth, quotes);
      } else if (child.type === "paragraph") add(child, container, "paragraph", words(child), depth, quotes);
      else if (child.type === "heading") add(child, container, `heading-${child.depth ?? 0}`, words(child), depth, quotes);
      else if (child.type === "table") {
        const rows = (child.children ?? []).map((row) => (row.children ?? []).map((cell) => markdownLeaves(text, cell.children ?? [], definitions)));
        add(child, container, "table", proseWords(tableWords(rows)), depth, quotes);
      } else if (child.type !== "definition") add(child, container, child.type, child.type === "html" ? htmlWords(text, child) : child.value ?? "", depth, quotes);
    }
  };
  visit(tree, null, 0, 0);
  const ids = new Map<MdNode, string>();
  const groups = new Map<string, typeof raw>();
  for (const unit of raw) {
    const family = unitFamily(unit.kind);
    const key = `${unit.line}:${family}`;
    const group = groups.get(key) ?? [];
    group.push(unit);
    groups.set(key, group);
  }
  for (const [key, group] of groups) {
    group.sort((a, b) => b.at - a.at);
    for (const [index, unit] of group.entries()) ids.set(unit.node, `${key}:${index}`);
  }
  return raw.map((unit) => ({
    checked: unit.checked,
    container: unit.container === null ? null : (ids.get(unit.container) ?? null),
    depth: unit.depth,
    id: ids.get(unit.node) ?? "",
    kind: unit.kind,
    line: unit.line,
    node: unit.node,
    quotes: unit.quotes,
    words: unit.words,
  }));
}

/** A Shift+Tab lift takes the parent's later blocks into its last lifted item at that item's
 *  content column. Another selected run can lift those lines itself instead. */
interface TakenBlocks {
  readonly from: number;
  readonly to: number;
  readonly parent: MdNode;
  readonly into: MdNode;
  readonly elsewhere: ReadonlySet<number>;
}

/** A read-back reason of the newline key: where a line it moves keeps the bytes of a task's `[\t]`
 *  box, and the move would make that box words, the key changes nothing. It runs through the
 *  later-block refusal's code path, every form rejected, under a name of its own. */
export const KEPT_TAB_BOX = "R2 kept bytes (moved [\\t] box)";

/** The reasons of a `read-back-refusal`. */
export const READ_BACK_REASONS = ["outside-block-changed", "moved-item-not-preserved", "typed-word-changes-later-block", "empty-item-read-as-words", KEPT_TAB_BOX] as const;

/** Evidence for a `read-back-refusal`: the first outside unit the plain move changes, or the
 *  first adopted parent block that no longer reads inside the lifted item; for the newline key,
 *  also the first later block a typed word would change (`typedWordRefusal`), or the item it
 *  leaves empty after indented code, which its reader reads as words (`emptyItemRefusal`).
 *  `expected` is the reading the read-back needed (for an adopted block, with the lifted item as
 *  its container) and `actual` what it read; each is JSON `[kind, words, container, depth,
 *  quotes, checked]`, null where the unit is absent. */
export interface ReadBackRefusal {
  readonly reason: (typeof READ_BACK_REASONS)[number];
  readonly unit: string;
  readonly expected: string | null;
  readonly actual: string | null;
}

function readingOf(unit: Unit, container: string | null, depth = unit.depth): string {
  return JSON.stringify([unit.kind, unit.words, container, depth, unit.quotes, unit.checked]);
}

/** A key's plain move on the box's reading lines: the lines after it, the lines it moved and
 *  removed, R7's separators beside an emptied line, Shift+Tab's adopted parent blocks, and for Tab
 *  and Shift+Tab the moved lines whose items must still be read after it (`preserved`: no join
 *  folded them). A line Shift+Tab splits holds its two lines, joined by a line break, and so does
 *  a kept box's line with the new item the newline key puts above it (`above`). `newItemEnd` is
 *  where the newline key that writes an empty new item leaves its caret on that item's line: past
 *  its marker and box. */
interface PlainMove {
  readonly lines: readonly string[];
  readonly moved: ReadonlySet<number>;
  readonly removed: ReadonlySet<number>;
  readonly separators: ReadonlySet<number>;
  readonly taken: readonly TakenBlocks[];
  readonly preserved: ReadonlySet<number>;
  /** The newline key's new line after each line, with a blank line before it where raw GFM reads
   *  the new item only after one (plan v165). */
  readonly inserted: ReadonlyMap<number, string>;
  readonly newItemEnd?: number;
  readonly above?: boolean;
  readonly splitEmpty?: boolean;
  /** The newline key joined a sublist's first marker onto its new marker line. */
  readonly joined?: boolean;
  readonly closingFence?: { readonly line: number; readonly text: string };
}

/** The plain move's lines as the read-back reads them, each with its original source line:
 *  removed lines and difference (2)'s inserted blanks dropped, R7's separators added. */
function plainLinesOf(reading: BoxReading, { lines, removed, separators, inserted, closingFence }: PlainMove): { readonly text: string; readonly source: number | undefined }[] {
  const result: { readonly text: string; readonly source: number | undefined }[] = [];
  for (const [index, line] of lines.entries()) {
    const source = reading.sourceLines[index];
    if (closingFence !== undefined && index === closingFence.line) result.push({ source: undefined, text: closingFence.text });
    if (source !== undefined && !removed.has(index)) for (const text of line.split("\n")) result.push({ source, text });
    const next = inserted.get(index);
    if (next !== undefined) for (const text of next.split("\n")) result.push({ source: undefined, text });
  }
  // R7 separates the emptied line from neighbouring list lines; repeated blanks read the same. The
  // separator before the line keeps its source: a quote the line opened now opens there.
  for (const line of separators) {
    const source = reading.sourceLines[line];
    const at = result.findIndex((each) => each.source === source);
    const text = indentOf(lines[line]).lead.trimEnd();
    if (at + 1 < result.length && indentOf(result[at + 1].text).rest !== "") result.splice(at + 1, 0, { source: undefined, text });
    if (at > 0 && indentOf(result[at - 1].text).rest !== "") result.splice(at, 0, { source, text });
  }
  return result;
}

/** Read both sides with difference (2), mapping every unit back to its original source line.
 *  Compare all outside units, including ones before the move. A container's reading omits its
 *  children, so moved items entering/leaving it do not count as a change. For a newline key that
 *  leaves its new item's marker line without words (`captureOnly`, plan v133), every unit of the
 *  split item's later lines must read inside that new item, and a later outside unit the new item
 *  captures refuses. For Tab and Shift+Tab (`heldBlocks`), the blocks that difference (2)'s empty
 *  items hold must also keep their kind as Dispatch reads them, and every outside block Dispatch
 *  read as the box did must read the same (`heldBlockRefusal`). */
function readBack(reading: BoxReading, parse: (text: string) => MdNode, move: PlainMove, captureOnly: boolean, formed?: readonly { readonly text: string; readonly source: number | undefined }[], heldBlocks = false): ReadBackRefusal | undefined {
  const { moved, taken } = move;
  const result = formed ?? plainLinesOf(reading, move);
  const before = reading.units;
  const afterText = boxTextOf(result.map((each) => each.text).join("\n"), parse);
  const afterTree = parse(afterText.text);
  const after = unitsOf(
    afterText.text,
    afterTree,
    afterText.sourceLines.map((line) => (line === undefined ? undefined : result[line].source))
  );
  const movedSources = new Set<number>();
  for (const line of moved) {
    const source = reading.sourceLines[line];
    if (source !== undefined) movedSources.add(source);
  }
  if (captureOnly) {
    const insertedAt = result.findLastIndex((line) => line.source === undefined);
    const made = listItemsOf(afterText.text, afterTree).find((item) => afterText.sourceLines[item.startLine] === insertedAt);
    if (made === undefined) return undefined;
    const afterStarts = lineStarts(afterText.text);
    const left = after.find((each) => {
      const line = lineOf(afterStarts, each.node.position?.start.offset ?? 0);
      return movedSources.has(each.line) && (line <= made.startLine || line > made.endLine);
    });
    if (left !== undefined) {
      const unit = before.find((each) => each.id === left.id);
      return {
        actual: readingOf(left, left.container),
        expected: unit === undefined ? null : readingOf(unit, unit.container),
        reason: "moved-item-not-preserved",
        unit: left.id,
      };
    }
    const captured = new Set<number>();
    for (let line = made.startLine + 1; line <= made.endLine; line++) {
      const at = afterText.sourceLines[line];
      const source = at === undefined ? undefined : result[at].source;
      if (source !== undefined && !movedSources.has(source)) captured.add(source);
    }
    const unit = before.find((each) => captured.has(each.line));
    if (unit === undefined) return undefined;
    const actual = after.find((each) => each.id === unit.id);
    return {
      actual: actual === undefined ? null : readingOf(actual, actual.container),
      expected: readingOf(unit, unit.container),
      reason: "outside-block-changed",
      unit: unit.id,
    };
  }
  const outside = new Map(after.filter((unit) => !movedSources.has(unit.line)).map((unit) => [unit.id, unit]));
  for (const unit of before) {
    if (movedSources.has(unit.line)) continue;
    const other = outside.get(unit.id);
    outside.delete(unit.id);
    const wanted = readingOf(unit, unit.container);
    const got = other === undefined ? null : readingOf(other, other.container);
    if (got !== wanted) return { actual: got, expected: wanted, reason: "outside-block-changed", unit: unit.id };
  }
  const extra = [...outside.values()][0];
  if (extra !== undefined)
    return { actual: readingOf(extra, extra.container), expected: null, reason: "outside-block-changed", unit: extra.id };
  const afterById = new Map(after.map((unit) => [unit.id, unit]));
  const beforeByNode = new Map(before.map((unit) => [unit.node, unit]));
  for (const blocks of taken) {
    const parent = beforeByNode.get(blocks.parent)?.id;
    const lifted = beforeByNode.get(blocks.into);
    if (lifted === undefined || !afterById.has(lifted.id))
      return {
        actual: null,
        expected: lifted === undefined ? null : readingOf(lifted, lifted.container),
        reason: "moved-item-not-preserved",
        unit: lifted?.id ?? "lifted item",
      };
    const sourcesTaken = new Set<number>();
    for (let line = blocks.from; line <= blocks.to; line++) {
      const source = reading.sourceLines[line];
      if (!blocks.elsewhere.has(line) && source !== undefined) sourcesTaken.add(source);
    }
    for (const unit of before) {
      if (!sourcesTaken.has(unit.line)) continue;
      const other = afterById.get(unit.id);
      // An empty item's new first paragraph is still the same paragraph, inside that item.
      const wanted = readingOf(unit, unit.container === parent ? lifted.id : unit.container);
      const got = other === undefined ? null : readingOf(other, other.container);
      if (got !== wanted) return { actual: got, expected: wanted, reason: "moved-item-not-preserved", unit: unit.id };
    }
  }
  // R2 (plans v125 and v127): Tab and Shift+Tab move their items whole. Each item read on a moved
  // line before the move that no join folded into its marker line must still read as an item after
  // it, in the box's reading, difference (2)'s empty items included.
  const preserved = new Set([...move.preserved].flatMap((line) => reading.sourceLines[line] ?? []));
  const lost = before.find((unit) => unit.kind === "item" && preserved.has(unit.line) && !afterById.has(unit.id));
  if (lost !== undefined) return { actual: null, expected: readingOf(lost, lost.container), reason: "moved-item-not-preserved", unit: lost.id };
  // An item with words on a moved line keeps them as an item's words: a number other than 1 that
  // read as words where its line interrupted a paragraph reads as a list where nothing above it
  // does (`- Alpha` / `  - 2. Bravo`, Shift+Tab on Bravo), as Dispatch reads it too, so the key
  // changes nothing. A join adds an item to an empty item's line, whose words are none.
  const itemsOn = (units: readonly Unit[]) => {
    const lines = new Map<number, Unit[]>();
    for (const unit of units) if (unit.kind === "item" && preserved.has(unit.line)) lines.set(unit.line, [...(lines.get(unit.line) ?? []), unit]);
    return lines;
  };
  const [was, now] = [itemsOn(before), itemsOn(after)];
  for (const [line, items] of was) {
    const read = now.get(line) ?? [];
    const opened = items.find((unit) => unit.words !== "" && !read.some((other) => other.words === unit.words));
    if (opened !== undefined && read.length > items.length) {
      const other = afterById.get(opened.id);
      return { actual: other === undefined ? null : readingOf(other, other.container), expected: readingOf(opened, opened.container), reason: "moved-item-not-preserved", unit: opened.id };
    }
  }
  // GFM reads `[\t]` as a task's box only where its tab takes one column, so an item on a moved line
  // whose `[\t]` box opens its content, on its marker line or on the line under a bare marker, can
  // read as a task on one side and as words on the other. The plain move escapes words that would
  // read as a task (`movedTabWordsKept`); a task the move would make words keeps its bytes, so the
  // key changes nothing (the newline key's such refusal has a name of its own, `KEPT_TAB_BOX`).
  for (const unit of [...was.values()].flat()) {
    const other = afterById.get(unit.id);
    const from = unit.node.position?.start.offset ?? 0;
    const content = unit.node.children?.[0]?.position?.start.offset ?? from;
    if (other === undefined || !/^(?:[-+*]|\d{1,9}[.)])[ \t]*(?:\n[ \t>]*)?\[\t\]/.test(reading.text.slice(from, content + 3))) continue;
    if ((typeof unit.node.checked === "boolean") !== (typeof other.node.checked === "boolean"))
      return { actual: readingOf(other, other.container), expected: readingOf(unit, unit.container), reason: "moved-item-not-preserved", unit: unit.id };
  }
  if (!heldBlocks) return undefined;
  // A run goes on through the lines of list markers alone right under its topmost line, as the
  // `    1. 1.` under each `  - - ` of `seeds/tester/v37-line37-v1`: each is a line of the run.
  const markersAlone = /^(?:[ \t]*>[ \t]?)*[ \t]*(?:[-+*]|\d{1,9}[.)])(?:[ \t]+(?:[-+*]|\d{1,9}[.)]))*[ \t]*$/;
  const runLines = [...afterText.ownLines.keys()].flatMap((top) => {
    const lines = [top];
    for (let line = top + 1; line < result.length && markersAlone.test(result[line].text); line++) lines.push(line);
    return lines;
  });
  const chainLines = new Set(runLines.flatMap((line) => result[line].source ?? []));
  // Without a line of difference (2)'s empty items before or after the key, Dispatch reads both
  // texts as the box does, and the outside units above already held.
  return heldBlockRefusal(reading, parse, result, movedSources, chainLines, reading.ownLines.size > 0 || afterText.ownLines.size > 0);
}

/** R2's read-back for Tab and Shift+Tab as Dispatch reads the result. Where either text holds a
 *  line of difference (2)'s empty items (`outside`), every block outside the moved lines that
 *  Dispatch read as the box did before the key reads the same after it, or the key changes
 *  nothing (`outside-block-changed`); a block Dispatch read otherwise
 *  before stays out of this check, and so do the losses that difference (2) names on a line the
 *  box reads as its empty items (`chainLines`): the words right above reading that line's markers
 *  as more words, or as a heading over it, and an item on that line.
 *  `seeds/tester/v203-closing-fence`, Tab on the empty `*` under `Alpha`: Dispatch then reads `[y]`
 *  and `x` as more of `Alpha`'s words too, and the fence below in `Alpha`, where it read both in
 *  `Zero` before, as the box does before and after.
 *
 *  Where the result also holds a line that the box reads as difference (2)'s empty items under an
 *  item's words (`chainLines`, by source line), that difference keeps the box's own reading where
 *  Dispatch's readers read list markers as words: the items on that line, and the items they hold
 *  or that follow them, read as words of an item above.
 *  It names no other change, so Dispatch's reading of the result keeps each moved block's kind,
 *  and no moved item that it read as an item before the key goes into code or HTML there; else the
 *  key changes nothing. `1. z` / `2.` / `       code`: Tab writes `   1.` under `z`, and Dispatch
 *  reads `code` as words of `z`, where a fence, HTML, a heading, a table or a break interrupts
 *  `z`'s words and stays itself. `seeds/tester/v203-closing-fence`, Tab over all its items: the
 *  box reads `    ` and three backticks as a fence of `Zero` that the next line closes, where
 *  Dispatch reads a fence of `Alpha` there and the next line as a new fence of `Zero` that runs to
 *  the end and takes in the sunk `ZedBravo`. */
function heldBlockRefusal(
  reading: BoxReading,
  parse: (text: string) => MdNode,
  result: readonly { readonly text: string; readonly source: number | undefined }[],
  moved: ReadonlySet<number>,
  chainLines: ReadonlySet<number>,
  outside: boolean
): ReadBackRefusal | undefined {
  if (!outside && chainLines.size === 0) return undefined;
  const text = result.map((each) => each.text).join("\n");
  const starts = lineStarts(text);
  const sources = result.map((each) => each.source);
  const units = unitsOf(text, parse(text), sources);
  const after = new Map(units.map((unit) => [unit.id, unit]));
  const itemsBefore = new Set(reading.raw.units.flatMap((unit) => (unit.kind === "item" ? [unit.id] : [])));
  const linesOf = (node: MdNode) =>
    sources.slice(lineOf(starts, node.position?.start.offset ?? 0), lineOf(starts, Math.max(0, (node.position?.end?.offset ?? 0) - 1)) + 1);
  const literal = (line: number) => units.some((unit) => (unit.kind === "code" || unit.kind === "html") && linesOf(unit.node).includes(line));
  // Difference (2) names the words right above a chain line reading its markers as more words, or
  // as a heading over it, and an item on that line holding its inner marker as a word.
  const named = (node: MdNode | undefined) =>
    (node?.type === "paragraph" || node?.type === "heading") && linesOf(node).some((line) => line !== undefined && chainLines.has(line));
  for (const unit of chainLines.size === 0 ? [] : reading.units) {
    if (!moved.has(unit.line) || chainLines.has(unit.line) || unit.kind === "paragraph" || unit.kind === "blockquote" || unit.kind === "footnoteDefinition") continue;
    const other = after.get(unit.id);
    if (other?.kind === unit.kind || (unit.kind === "item" && (!itemsBefore.has(unit.id) || !literal(unit.line)))) continue;
    return { actual: other === undefined ? null : readingOf(other, other.container), expected: readingOf(unit, unit.container), reason: "moved-item-not-preserved", unit: unit.id };
  }
  const dispatchBefore = new Map(reading.raw.units.map((unit) => [unit.id, unit]));
  for (const unit of outside ? reading.units : []) {
    if (moved.has(unit.line) || chainLines.has(unit.line)) continue;
    const raw = dispatchBefore.get(unit.id);
    const wanted = raw === undefined ? undefined : readingOf(raw, raw.container);
    if (wanted === undefined || wanted !== readingOf(unit, unit.container)) continue;
    const other = after.get(unit.id);
    if (other !== undefined && named(other.kind === "item" ? other.node.children?.[0] : other.node)) continue;
    // A chain item that reads its inner marker as words starts a paragraph that takes the lazy
    // lines after it, as micromark does; a paragraph so taken in, its words ending that paragraph's
    // words, is the same named loss. No other kind of block is.
    if (other === undefined && unit.kind === "paragraph" && units.some((taker) => taker.kind === "paragraph" && chainLines.has(taker.line) &&
      (taker.words === unit.words || taker.words.endsWith(` ${unit.words}`)))) continue;
    const got = other === undefined ? null : readingOf(other, other.container);
    if (got !== wanted) return { actual: got, expected: wanted, reason: "outside-block-changed", unit: unit.id };
  }
  return undefined;
}

/** Move one item's lines by `by` (`shiftLine`), each code or HTML line at its own block's
 *  boundary, and the lines after its marker line by `gain` more, the columns its content gains
 *  where a move writes it a wider or narrower marker (`markerGain`): one shift, so a tab past a
 *  code boundary stays a tab. Where the item's marker follows an outer marker on its line, a lift
 *  (`split`) leaves that outer marker alone on its line, and the item's marker line goes on the
 *  next; any other move puts the item's marker where the outer one stood. Only the quotes around
 *  the item's list stay fixed: a quote inside the item moves with its blocks, so its code lines and
 *  its other lines stay one quote. */
function shift(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  item: ListItem,
  by: number,
  moved: Set<number>,
  split = false,
  gain = 0
): void {
  const quotes = (LEAD.exec(lines[item.startLine])?.[0].match(/>/g) ?? []).length;
  const listQuotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}`);
  for (let line = item.startLine; line <= item.endLine; line++) {
    const lead = listQuotes.exec(lines[line])?.[0] ?? "";
    const first = line === item.startLine;
    const before = first ? lines[line].slice(lead.length, item.markerIndex) : "";
    if (first && before.trim() !== "") {
      const marker = `${lead}${" ".repeat(Math.max(0, item.markerCol + by))}${lines[line].slice(item.markerIndex)}`;
      lines[line] = split ? `${lines[line].slice(0, item.markerIndex).trimEnd()}\n${marker}` : marker;
    } else lines[line] = shiftLine(lines[line], first ? by : by + gain, lead, literalLines.get(line));
    moved.add(line);
  }
}

/** R2's only deletion: blank lines that would end an empty item before blocks put into it. */
function joinEmpty(lines: readonly string[], item: ListItem, before: number, removed: Set<number>): void {
  if ((item.node.children?.length ?? 0) !== 0) return;
  for (let line = item.endLine + 1; line < before; line++)
    if (indentOf(lines[line]).rest === "") removed.add(line);
}

/** R2 counts a moved first item of a new numbered sublist from 1, with its own delimiter. */
function countedFromOne(token: string): string {
  return /^\d/.test(token) ? `1${token.slice(-1)}` : token;
}

/** Tab's change on `movers`, consecutive items of one list, under `target`, the item before the
 *  first of them: each line of theirs moves to the column of the sublist that ends the target, or
 *  to its content column where no sublist ends it, where they start a new sublist, its first item
 *  numbered 1 where it is numbered (`sinkListItem` appends to a sublist that is the item's last
 *  block, and else makes one). Movers that join that sublist take their markers as the editor
 *  joins a list of their kind (`sunkToken`), each counted after the one before it; the first
 *  counts on only where Dispatch reads one of the sublist's items (`dispatchReads`). In a new
 *  numbered sublist, an empty mover right under the target's paragraph (`paragraphEndLine`), or
 *  under such a mover, is more of that paragraph to CommonMark, so the next mover counts from 1
 *  again. A respelled marker keeps the padding after it, and the item's later lines move with its
 *  content column (`markerGain`). Their own sublists keep their numbers. */
function sink(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  items: readonly ListItem[],
  target: number,
  movers: readonly number[],
  moved: Set<number>,
  removed: Set<number>,
  dispatchReads: (item: ListItem) => boolean,
  paragraphEndLine: (item: ListItem) => number | undefined
) {
  const host = items[target];
  const lastBlock = host.node.children?.[(host.node.children?.length ?? 0) - 1];
  const sublist = lastBlock?.type === "list" ? lastBlock : undefined;
  const sublistItems = sublist === undefined ? [] : items.filter((item) => item.list === sublist);
  const column = sublistItems[0]?.markerCol ?? host.markerCol + host.width;
  const first = items[movers[0]];
  const tokens = new Map<number, string>();
  if (sublist === undefined && /^\d/.test(first.token)) {
    let last: string | undefined;
    let follows = paragraphEndLine(host) === first.startLine - 1;
    for (const [at, index] of movers.entries()) {
      const item = items[index];
      const token = last === undefined ? countedFromOne(item.token) : sunkToken(item.token, last, true);
      tokens.set(index, token);
      const continues = follows && lines[item.startLine].slice(item.markerIndex + item.token.length).trim() === "";
      if (!continues) last = token;
      follows = continues && items[movers[at + 1]]?.startLine === item.endLine + 1;
    }
  } else if (sublist !== undefined) {
    let last = sublistItems[sublistItems.length - 1].token;
    let held = sublistItems.some(dispatchReads);
    for (const index of movers) {
      const token = sunkToken(items[index].token, last, held);
      tokens.set(index, token);
      last = token;
      held = true;
    }
  }
  for (const index of movers) {
    const item = items[index];
    const token = tokens.get(index) ?? item.token;
    shift(lines, literalLines, item, column - first.markerCol, moved, false, markerGain(item.token, token));
    rewriteMarker(lines, item, item.token, token);
  }
  joinEmpty(lines, host, first.startLine, removed);
}

/** Ruling 6, narrowed: the marker an item marked `token` takes where Tab puts it right after an
 *  item marked `last` in a sublist. After an item of its own kind it joins that list: it keeps
 *  `token` where that is the same bullet or a number with the same delimiter, else it takes the
 *  marker after `last`'s; a numbered item takes 1 with `last`'s delimiter where Dispatch's reading
 *  holds none of that list's items (`held`), since only 1 interrupts the words it reads them as.
 *  After an item of the other kind a numbered item opens a list at 1 and a bullet keeps its bullet. */
function sunkToken(token: string, last: string, held: boolean): string {
  const numbered = /^\d/.test(token);
  if (/^\d/.test(last) !== numbered) return numbered ? `1${token.slice(-1)}` : token;
  if (numbered && !held) return `1${last.slice(-1)}`;
  if (last.slice(-1) === token.slice(-1)) return token;
  return numbered ? `${Number(last.slice(0, -1)) + 1}${last.slice(-1)}` : last;
}

/** Ruling 6, narrowed: the marker an item takes where a lift puts it into the list right after
 *  `before`: that list's bullet, or its delimiter and the number `step` past `before`'s, or `step`
 *  itself where Dispatch's reading holds no earlier item of that list at that place
 *  (`fromOne`: `before` stands on a line of only markers that difference (2) names). */
function joinedToken(before: ListItem, step: number, fromOne: boolean): string {
  const number = /^\d+/.exec(before.token)?.[0];
  if (number === undefined) return before.token;
  return `${fromOne ? step : Number(number) + step}${before.token.slice(number.length)}`;
}

/** The columns an item's content gains where a move writes its marker `token` in place of `from`:
 *  the padding after a marker stays as written, so the width the marker gains (`rewriteMarker`). */
function markerGain(from: string, token: string): number {
  return token === from ? 0 : token.length - from.length;
}

/** `item`, whose marker line `lines` holds at its place after a move (after the outer markers a
 *  split leaves above it), with its marker `token` in place of `from`: the padding after it stays
 *  as written, as the box and the editor keep it (`- 1.` lifted out of `1. 1.`), and an empty
 *  marker takes one space, unless the item is a task whose box opens the next line, which a blank
 *  after the marker would make words. Its later lines move by `markerGain` in the same `shift`
 *  that moves the item. */
function rewriteMarker(lines: string[], item: ListItem, from: string, token: string): void {
  if (token === from) return;
  const text = lines[item.startLine];
  const cut = text.lastIndexOf("\n") + 1;
  const line = text.slice(cut);
  const at = line.indexOf(from, indentOf(line).lead.length);
  const after = line.slice(at + from.length);
  const bare = typeof item.node.checked === "boolean" ? "" : " ";
  lines[item.startLine] = `${text.slice(0, cut)}${line.slice(0, at)}${token}${after.trim() === "" ? bare : after}`;
}

/** Lift the run and put its later siblings under its last item, a new numbered sublist counted
 *  from 1. Each lifted item joins the parent's list with that list's marker (ruling 6, narrowed:
 *  `joinedToken`), `fromOne` where the parent's line is left as a line of only markers that
 *  difference (2) names; an adopted item right after an empty one that so stands under the last
 *  lifted item's words takes 1 too. Shift+Tab (`elsewhere` set) also moves the parent's later
 *  blocks, up to the next line another selected run lifts, into the last lifted item, by the
 *  difference of its and the parent's content columns; the newline key leaves them outside.
 *  `elsewhere` holds lines another selected run lifts itself. */
function lift(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  items: readonly ListItem[],
  run: readonly number[],
  moved: Set<number>,
  removed: Set<number>,
  fromOne: (parent: ListItem) => boolean,
  elsewhere?: ReadonlySet<number>
): TakenBlocks | undefined {
  const first = items[run[0]];
  const last = items[run[run.length - 1]];
  const parent = items[first.parent];
  const alone = first.startLine === parent.startLine || lines[parent.startLine].slice(parent.markerIndex + parent.token.length).trim() === "";
  const restart = alone && fromOne(parent);
  // Shift+Tab splits a line of two markers and leaves the outer one there (plan v127); the newline
  // key's lift on the last empty item of a sublist does the same, as R7 moves it as Shift-Tab does.
  let gained = 0;
  for (const [at, index] of run.entries()) {
    const token = joinedToken(parent, at + 1, restart);
    gained = markerGain(items[index].token, token);
    shift(lines, literalLines, items[index], parent.markerCol - first.markerCol, moved, true, gained);
    rewriteMarker(lines, items[index], items[index].token, token);
  }
  const content = parent.markerCol + last.width + gained;
  const siblings = items.filter((item) => item.list === first.list);
  const listEnd = Math.max(...siblings.map((item) => item.endLine));
  const later = siblings.filter((item) => item.index > last.index);
  // The adopted siblings open a new sublist counted from 1, and so does an item right after an
  // empty first one under the last lifted item's words.
  const counted = new Set<ListItem>();
  if (later.length > 0 && last.node.children?.[(last.node.children?.length ?? 0) - 1]?.type !== "list") {
    counted.add(later[0]);
    const words = last.node.children?.[0]?.type === "paragraph";
    if (later.length > 1 && words && later[0].startLine === last.endLine + 1 && (later[0].node.children?.length ?? 0) === 0)
      counted.add(later[1]);
  }
  for (const sibling of later) {
    const token = counted.has(sibling) ? countedFromOne(sibling.token) : sibling.token;
    shift(lines, literalLines, sibling, content - sibling.markerCol, moved, false, markerGain(sibling.token, token));
    rewriteMarker(lines, sibling, sibling.token, token);
  }
  if (later.length > 0) joinEmpty(lines, last, later[0].startLine, removed);
  if (elsewhere === undefined) return undefined;
  // Adopted parent blocks keep the quotes around the parent's list. A code or HTML line keeps its
  // bytes past its block's boundary; any other line moves its whole indent by `adoptedBy`.
  const quotes = (LEAD.exec(lines[parent.startLine])?.[0].match(/>/g) ?? []).length;
  const listQuotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}`);
  const adoptedBy = content - (parent.markerCol + parent.width);
  let to = parent.endLine;
  for (let line = listEnd + 1; line <= parent.endLine; line++) {
    if (elsewhere.has(line)) {
      to = line - 1;
      break;
    }
    const prefix = listQuotes.exec(lines[line])?.[0] ?? "";
    lines[line] = shiftLine(lines[line], adoptedBy, prefix, literalLines.get(line));
    moved.add(line);
  }
  let next = last.endLine + 1;
  while (next <= to && indentOf(lines[next]).rest === "") next++;
  if (later.length === 0 && next <= to) joinEmpty(lines, last, next, removed);
  respellFollowing(lines, items, parent, first, last, later, to);
  return { elsewhere, from: listEnd + 1, into: last.node, parent: parent.node, to };
}

/** Where a Shift+Tab puts the parent's later blocks, up to line `to`, into the lifted item `last`
 *  and the first of them is a list of the kind and mark of the list `last` then ends with (the one
 *  the adopted siblings `later` join or open, each keeping its mark, or else its own last
 *  sublist), the editor keeps two lists, which its writer writes with two marks. Only side-by-side
 *  lists must differ, so the move writes that following list's items with another mark, each
 *  number kept: one the list right after it does not use, where one is left (`- a` / `  - b` /
 *  `    * c` / `  * d` / `  - e` gives `- a` / `- b` / `  * c` / `  + d` / `  - e`). Where none is
 *  left, a numbered list's two delimiters, the other delimiter is the next list's own, so that
 *  list takes its other delimiter in turn, and so on, until a list's new mark is not the next
 *  one's or no list follows (`1) c` / `5) d` / `7. e` gives `1) c` / `5. d` / `7) e`). A
 *  following list that another selected run lifts itself stays out of `last`. */
function respellFollowing(lines: string[], items: readonly ListItem[], parent: ListItem, first: ListItem, last: ListItem, later: readonly ListItem[], to: number): void {
  const blocks = parent.node.children ?? [];
  const own = last.node.children?.at(-1);
  const ends = later[0] ?? (own?.type === "list" ? items.find((item) => item.list === own) : undefined);
  if (ends === undefined) return;
  const numbered = (item: ListItem) => /^\d/.test(item.token);
  const mark = (item: ListItem) => item.token.slice(-1);
  // The first item of `block` where it is a list the move takes into `last`.
  const headOf = (block: MdNode | undefined) => {
    const head = block?.type === "list" ? items.find((item) => item.list === block) : undefined;
    return head !== undefined && head.startLine <= to ? head : undefined;
  };
  let before = { numbered: numbered(ends), mark: mark(ends) };
  for (let at = blocks.indexOf(first.list) + 1; ; at++) {
    const head = headOf(blocks[at]);
    if (head === undefined || numbered(head) !== before.numbered || mark(head) !== before.mark) return;
    const next = headOf(blocks[at + 1]);
    const others = (numbered(head) ? [".", ")"] : ["-", "*", "+"]).filter((each) => each !== mark(head));
    const other = others.find((each) => next === undefined || numbered(next) !== numbered(head) || each !== mark(next)) ?? others[0];
    for (const item of items) if (item.list === blocks[at]) rewriteMarker(lines, item, item.token, `${item.token.slice(0, -1)}${other}`);
    before = { numbered: numbered(head), mark: other };
  }
}

/** The runs of consecutive items of one list among `roots`, in document order. */
function runsOf(items: readonly ListItem[], roots: readonly number[]): number[][] {
  const runs: number[][] = [];
  for (const index of roots) {
    const run = runs[runs.length - 1];
    const previous = run === undefined ? undefined : items[run[run.length - 1]];
    if (previous !== undefined && previous.list === items[index].list && previous.index + 1 === items[index].index) run.push(index);
    else runs.push([index]);
  }
  return runs;
}

/** Difference (2)'s reading text and the source line behind each of its lines: a blank line
 *  goes before each line that the box reads as empty items under an item's words
 *  (`boxMarkerLines`), which CommonMark then reads as those items. Inserted blank lines have no
 *  source. The plain move never writes them, and read-back inserts them afresh on its result, so
 *  both sides use the box's reading. `ownLines` maps each such source line to how many items the
 *  box's reading started on it before its blank line. */
interface BoxText {
  readonly text: string;
  readonly sourceLines: readonly (number | undefined)[];
  readonly lineIn: readonly number[];
  readonly ownLines: ReadonlyMap<number, number>;
}

interface BoxReading extends BoxText {
  readonly tree: MdNode;
  readonly units: readonly Unit[];
  /** Its list items (`listItemsOf`). */
  readonly items: readonly ListItem[];
  /** The original text's own reading, with no line that the box puts in: the text, its list items
   *  and its units, each unit by its line in that text. */
  readonly raw: { readonly text: string; readonly items: readonly ListItem[]; readonly units: readonly Unit[] };
  /** Each line inside a code or HTML AST span, with its block's content boundary (`literalLinesOf`). */
  readonly literalLines: ReadonlyMap<number, number>;
  readonly containerPadding: ReadonlyMap<number, readonly { readonly from: number; readonly boundary: number }[]>;
  /** For each item of the original text's GFM reading, in document order, its index in `items`:
   *  the box's item at the same marker, since the box only puts blank lines in; where those blank
   *  lines make the box read that marker as words, as `2. d` once a chain above it is items and
   *  `c` before it a paragraph, the innermost item that holds its line, and -1 where no item holds
   *  it, as `   1)` that the box reads into a paragraph after indented code (`audit/264`): a key
   *  there acts on no list item. */
  readonly kept: readonly number[];
  /** For each line of the original text where an item of `ownItems` starts, the innermost item
   *  that starts there, the item a caret there acts on. */
  readonly added: ReadonlyMap<number, number>;
  /** Every item the box reads that CommonMark does not: difference (2)'s empty items, and an item
   *  that only they let start, as `2. C` right under an empty `1.` that stands under words. */
  readonly ownItems: ReadonlySet<number>;
  /** The line of an offset of the original text. */
  readonly lineAt: (offset: number) => number;
  /** The offset in `text` of an offset of the original text. */
  readonly offsetIn: (offset: number) => number;
  /** Its link and picture definitions (`definitionsOf`), for the leaves of its paragraphs. */
  readonly definitions: ReadonlyMap<string, string>;
}

function boxTextOf(text: string, parse: (text: string) => MdNode): BoxText {
  const ownLines = boxMarkerLines(text, parse);
  const out: string[] = [];
  const lineIn: number[] = [];
  const sourceLines: (number | undefined)[] = [];
  for (const [index, line] of text.split("\n").entries()) {
    if (ownLines.has(index)) {
      out.push(indentOf(line).lead.trimEnd());
      sourceLines.push(undefined);
    }
    lineIn.push(out.length);
    out.push(line);
    sourceLines.push(index);
  }
  return { lineIn, ownLines, sourceLines, text: out.join("\n") };
}

/** The text as the box reads it (`BoxText`), for the fixtures' own reading of the box. */
export function boxReadingText(text: string, parse: (text: string) => MdNode): string {
  return boxTextOf(text, parse).text;
}

function boxReadingOf(text: string, parse: (text: string) => MdNode): BoxReading {
  const starts = lineStarts(text);
  const box = boxTextOf(text, parse);
  const { lineIn, ownLines } = box;
  const boxText = box.text;
  const boxStarts = lineStarts(boxText);
  const tree = parse(boxText);
  const items = listItemsOf(boxText, tree);
  const rawTree = boxText === text ? undefined : parse(text);
  const rawItems = rawTree === undefined ? items : listItemsOf(text, rawTree);
  const kept = rawItems.map((raw) => {
    const line = lineIn[raw.startLine];
    const at = items.findIndex((item) => item.startLine === line && item.markerIndex === raw.markerIndex);
    return at !== -1 ? at : items.findLastIndex((item) => item.startLine <= line && line <= item.endLine);
  });
  for (const [line, started] of ownLines)
    if (items.filter((item) => item.startLine === lineIn[line]).length <= started) throw new Error(`no empty item on line ${line} of ${JSON.stringify(boxText)}`);
  const ownItems = new Set(items.flatMap((_, index) => (kept.includes(index) ? [] : [index])));
  const added = new Map<number, number>();
  for (const index of ownItems) {
    const { startLine } = items[index];
    const source = box.sourceLines[startLine];
    if (source !== undefined) added.set(source, items.findLastIndex((item) => item.startLine === startLine));
  }
  const literalLines = literalLinesOf(boxText, tree, items);
  const containerPadding = new Map<number, { from: number; boundary: number }[]>();
  if (boxText.includes("\t")) {
    const quoteDepth = new Map<number, number>();
    const visit = (node: MdNode, depth: number) => {
      const next = depth + Number(node.type === "blockquote");
      if (node.type === "blockquote") {
        const start = node.position?.start.offset ?? 0;
        const end = node.position?.end?.offset ?? start;
        for (let line = lineOf(boxStarts, start); line <= lineOf(boxStarts, Math.max(start, end - 1)); line++)
          quoteDepth.set(line, Math.max(quoteDepth.get(line) ?? 0, next));
      }
      for (const child of node.children ?? []) visit(child, next);
    };
    visit(tree, 0);
    const boxLines = boxText.split("\n");
    for (const [index, line] of boxLines.entries()) {
      const markers = containerMarkers(line, items.filter((item) => item.startLine === index), quoteDepth.get(index) ?? 0, parentContentColumn(items, boxLines, index));
      const padding = markers.flatMap((marker, at) => {
        const blanks = /^[ \t]*/.exec(line.slice(marker.end))?.[0] ?? "";
        if (line.slice(marker.end + blanks.length).trim() === "" && !literalLines.has(index)) return [];
        const next = markers[at + 1];
        const boundary = next === undefined
          ? literalLines.get(index) ?? widthOf(line.slice(0, marker.end + blanks.length))
          : widthOf(line.slice(0, next.from));
        return [{ from: marker.end, boundary }];
      });
      if (padding.length > 0) containerPadding.set(index, padding);
    }
  }
  const units = unitsOf(boxText, tree, box.sourceLines);
  return {
    ...box,
    added,
    definitions: definitionsOf(tree),
    literalLines,
    containerPadding,
    items,
    kept,
    lineAt: (offset) => lineOf(starts, offset),
    offsetIn: (offset) => {
      const line = lineOf(starts, offset);
      return boxStarts[lineIn[line]] + offset - starts[line];
    },
    ownItems,
    raw: rawTree === undefined
      ? { items, text, units }
      : { items: rawItems, text, units: unitsOf(text, rawTree, text.split("\n").map((_, line) => line)) },
    tree,
    units,
  };
}

/** Each text's box reading and each plain move's refusal, read once. */
const readings = new Map<string, BoxReading>();
const cache = new Map<string, ReadBackRefusal | null>();

/** The text as the box reads it, the items touched at R7's places, and the touched items that
 *  move with no moving ancestor. As the editor's `moveSelectedItems` does, an ancestor that cannot
 *  move (Tab's first item, Shift+Tab's first level) leaves its touched branches to be visited.
 *  `wordless`: for Enter, the line of `reading.text` that R7's caret ends, where the key leaves
 *  its new item's marker line without words (spec v85): no words of the touched item's first
 *  paragraph stand between the caret and the end of its line, nor a backslash hard break outside
 *  a link (`breakAfter`), at the end of the item's words or at the end of a line inside them;
 *  undefined otherwise, and for a box-only line. */
interface KeyModel {
  readonly reading: BoxReading;
  readonly touched: readonly number[];
  readonly roots: readonly number[];
  readonly onContinuation: boolean;
  readonly wordless: number | undefined;
  /** The newline key's caret in the box reading's text, inside an item's first paragraph; -1
   *  for another key or place. */
  readonly caret: number;
  readonly paragraph: MdNode | undefined;
  readonly offset: number;
}

/** The items the case `spec` of `text`, whose items stand at `places` (`itemPlaces`), touches.
 *  The text is read as the box reads it (`BoxReading`): a place on a line the box reads as an
 *  empty item under an item's words is a place of that item, at its marker. The key acts on the
 *  item the caret stands in: where markers share a line, a place up to the inner marker's start is
 *  the outer item's, and a place in or after the inner marker the inner item's (plan v222). A
 *  selection touches the items whose words it overlaps as the editor reads them
 *  (`list-tab.ts`, `touchesParagraph`): each end where R7 reads it (`r7Offset`), held to its own
 *  item's words, which an item without words on its marker line has empty at its marker; an empty
 *  item's words are touched where an end reaches them, any other item's where the selection takes
 *  in one of their characters, or where both ends, so held, meet in them, as a caret would. */
function keyModel(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): KeyModel {
  const reading = readings.get(text) ?? boxReadingOf(text, parse);
  readings.set(text, reading);
  const { items, kept } = reading;
  if (kept.length !== places.length) throw new Error(`items and places differ in count in ${JSON.stringify(text)}`);
  // Plan v222: on a line where the box starts items, a caret stands in the innermost item whose
  // marker starts before it, else in the outermost: at the line start, in the indent, in the outer
  // marker or between two markers it is the outer item's, and in or after an inner marker the inner
  // item's, for every key, words on the line or not.
  const boxStarts = lineStarts(reading.text);
  const onMarkers = (offset: number) => {
    const at = reading.offsetIn(offset);
    const line = lineOf(boxStarts, at);
    const lineItems = items.flatMap((item, index) => (item.startLine === line ? [index] : []));
    // A quote between markers ends a line's two markers: the item after it holds every caret before it.
    const starting = lineItems.filter((index) => !reading.text.slice(items[index].markerAt, items[lineItems.at(-1)!].markerAt).includes(">"));
    return starting.length === 0 ? undefined : (starting.findLast((index) => items[index].markerAt < at) ?? starting[0]);
  };
  // The innermost item of the box's reading with a paragraph, a later one included, on the line
  // of `at`, an offset of the box's text.
  const paragraphHolder = (at: number) => {
    const line = lineOf(boxStarts, at);
    const found = items.findLastIndex((item) => (item.node.children ?? []).some((block) => {
      const start = block.position?.start.offset;
      const end = block.position?.end?.offset;
      return block.type === "paragraph" && start !== undefined && end !== undefined &&
        lineOf(boxStarts, start) <= line && line <= lineOf(boxStarts, end);
    }));
    return found === -1 ? undefined : found;
  };
  // The item the box alone reads where a place stands on a line that continues an item's words, a
  // continuation place or an exact caret (`at-<offset>`): on a line where the box starts items, the
  // one the caret stands in (`onMarkers`); else the one whose first paragraph, which opens under
  // its marker line, holds the place (`C` of `- A` / `  - ` / `    C`).
  const ownItem = (place: Place) => {
    if (!place.name.startsWith("cont-") && !place.name.startsWith("at-")) return undefined;
    const offset = offsetOf(places, place);
    if (reading.added.has(reading.lineAt(offset))) return onMarkers(offset);
    const at = reading.offsetIn(offset);
    if (spec.key !== "Enter") return [...reading.ownItems].findLast((index) => {
      const first = items[index].node.children?.[0];
      const start = first?.position?.start.offset;
      const end = first?.position?.end?.offset;
      return first?.type === "paragraph" && start !== undefined && end !== undefined && start <= at && at <= end;
    });
    return paragraphHolder(at);
  };
  // Difference (2): a key on a line that Dispatch takes into a chain item's words, as `b` of
  // `- a` / `  - - ` / `  b`, acts on the box's reading, where that line is a paragraph of `a`.
  const continued = (place: Place) => place.name.startsWith("cont-") || place.name.startsWith("at-")
    ? paragraphHolder(reading.offsetIn(offsetOf(places, place)))
    : undefined;
  const acting = (place: Place) => onMarkers(offsetOf(places, place)) ?? ownItem(place) ?? continued(place) ?? kept[place.item];
  let touched: number[];
  if (spec.scope === "selection" && spec.to !== undefined) {
    // An empty task's box alone, `[ ]` or `[x]`, is no words: its one place is after the box, which
    // a selection that ends at its line's start reaches, as the box's and the editor's do.
    const words = items.map((item, index) => {
      const first = item.node.children?.[0];
      if (first?.type === "paragraph" && places[kept.indexOf(index)]?.box !== undefined) {
        const after = first.position?.end?.offset ?? item.markerAt;
        return [after, after] as const;
      }
      if (first?.type === "paragraph") {
        const start = first.children?.[0]?.position?.start.offset ?? first.position?.start.offset ?? item.markerAt;
        return [start, first.position?.end?.offset ?? start] as const;
      }
      return [item.markerAt, item.markerAt] as const;
    });
    // An item's later paragraphs are its own words too: a selection that takes in part of one
    // touches the item, as `Para` of `- Echo` / blank / `    - ` / blank / `  Para` does.
    const laterWords = items.map((item) => (item.node.children ?? []).slice(1).flatMap((block) => {
      const start = block.position?.start.offset;
      const stop = block.position?.end?.offset;
      return block.type === "paragraph" && start !== undefined && stop !== undefined ? [[start, stop] as const] : [];
    }));
    const end = (place: Place) => {
      const offset = reading.offsetIn(r7Offset(text, places, place, spec.key, "selection"));
      // On a line where the box starts items an end stands in the item the box reads there, as a
      // caret does: inside the inner `1.` of `    1. 1.`, which Dispatch reads as a word, it is
      // that inner item's. On a continuation line that the box reads in another item than
      // Dispatch does, as a `b` that Dispatch takes into the `1.` above it, the end stays where it
      // is, in the box's later paragraph, outside every item's own words.
      const boxItem = continued(place);
      const index = onMarkers(offsetOf(places, place)) ?? ownItem(place) ??
        (boxItem !== undefined && boxItem !== kept[place.item] ? -1 : kept[place.item]);
      if (index === -1) return offset;
      const [start, stop] = words[index];
      return Math.min(Math.max(offset, start), stop);
    };
    const from = end(spec.from);
    const to = end(spec.to);
    // Where both ends meet, as a selection from an item's marker line to the very start of its
    // words, which takes none of their characters, the editor collapses the selection and acts as
    // for a caret there, on the item whose words hold it.
    const collapsed = from === to;
    touched = items.flatMap((_, index) => {
      const [start, stop] = words[index];
      const hit = start === stop || collapsed ? from <= stop && start <= to : from < stop && start < to;
      return hit || laterWords[index].some(([first, last]) => from < last && first < to) ? [index] : [];
    });
  } else touched = [acting(spec.from)].filter((index) => index !== -1);
  const movable = new Set(touched.filter((index) => (spec.key === "Tab" ? items[index].index > 0 : items[index].parent !== -1)));
  const roots = [...movable].filter((index) => {
    for (let holder = items[index].holder; holder !== -1; holder = items[holder].holder)
      if (movable.has(holder)) return false;
    return true;
  });
  const item = items[touched[0]];
  const at = spec.key === "Enter" ? editorCaret(reading, reading.offsetIn(r7Offset(text, places, spec.from, spec.key, spec.scope))) : -1;
  const line = at === -1 ? -1 : lineOf(boxStarts, at);
  const first = item?.node.children?.[0];
  const words = (item?.node.children ?? []).find((block) => {
    if (block.type !== "paragraph") return false;
    const start = block.position?.start.offset ?? -1;
    const end = block.position?.end?.offset ?? -1;
    return start >= 0 && end >= 0 && lineOf(boxStarts, start) <= line && line <= lineOf(boxStarts, end);
  }) ?? (first?.type === "paragraph" && item !== undefined &&
    // On the marker line, or on the line of a task's box alone under its bare marker, which goes
    // with the paragraph the box opens.
    (line === item.startLine || (item.startLine < line && line < lineOf(boxStarts, first.position?.start.offset ?? 0))) ? first : undefined);
  const caret = words === undefined ? -1 : at;
  const wordless = caret !== -1 && words !== undefined && places[kept.indexOf(touched[0])]?.box === undefined &&
    caret >= (words.children?.[0]?.position?.start.offset ?? words.position?.start.offset ?? caret) &&
    !wordsAfter(reading.text, words, reading.definitions, caret) && !breakAfter(reading.text, words, reading.definitions, caret);
  return {
    caret,
    paragraph: words,
    offset: at,
    onContinuation: spec.from.name.startsWith("cont-") && ownItem(spec.from) === undefined,
    reading,
    roots,
    touched,
    wordless: wordless ? lineOf(boxStarts, caret) : undefined,
  };
}

/** Where the newline key's caret at `at` of the box reading's text stands in the editor (R7): one
 *  in the quotes and indent of a line that goes on with a paragraph stands at that line's first
 *  word, or, where the line goes on inside a code span, at the paragraph's content column, past
 *  which the line holds code (G-C3); one at the end of a line that ends in a hard break takes the
 *  break's edge after the line end, the later edge on a tie, so that the split item keeps the break
 *  as typed (v32 O2); one in a mark's closing delimiters, a link's address or title among them,
 *  stands after them, at the end of the marked words, where the editor's caret can stand. */
function editorCaret(reading: BoxReading, at: number): number {
  const unit = reading.units.find((each) => each.kind === "paragraph" &&
    (each.node.position?.start.offset ?? Infinity) <= at && at <= (each.node.position?.end?.offset ?? -1));
  if (unit === undefined) return at;
  const prefix = (from: number) => from + (new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${unit.quotes}}[ \\t]*`).exec(reading.text.slice(from))?.[0].length ?? 0);
  const lineStart = reading.text.lastIndexOf("\n", at - 1) + 1;
  const lineEnd = reading.text.indexOf("\n", at);
  const hardBreak = (node: MdNode): MdNode | undefined => {
    const start = node.position?.start.offset ?? Infinity;
    if (node.type === "break" && start < at && at === lineEnd && reading.text.indexOf("\n", start) === lineEnd) return node;
    for (const child of node.children ?? []) {
      const found = hardBreak(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  const found = hardBreak(unit.node)?.position?.end?.offset;
  const codeAt = (node: MdNode): boolean => (node.type === "inlineCode" && (node.position?.start.offset ?? Infinity) < lineStart &&
    lineStart < (node.position?.end?.offset ?? -1)) || (node.children ?? []).some(codeAt);
  const edge = (() => {
    if (found !== undefined || lineStart <= (unit.node.position?.start.offset ?? 0)) return at;
    const item = reading.items.findLast((each) => each.node.children?.includes(unit.node));
    if (item === undefined || !codeAt(unit.node)) return prefix(lineStart);
    const content = widthOf(reading.text.slice(lineStarts(reading.text)[item.startLine], item.markerAt)) + item.width;
    let offset = lineStart;
    for (let column = 0; column < content && /[ \t>]/.test(reading.text[offset] ?? ""); offset++)
      column = reading.text[offset] === "\t" ? column + 4 - (column % 4) : column + 1;
    return offset;
  })();
  let caret = found !== undefined ? prefix(found) : Math.max(at, edge);
  const runs = markRuns(reading.text, unit.node);
  for (let index = runs.length - 1; index > 0; index -= 2) if (runs[index].from <= caret && caret < runs[index].to) caret = runs[index].to;
  return caret;
}

/** Whether words of `paragraph` stand between `offset` of `text` and the end of its line, as GFM
 *  reads its leaves: text, code, a picture or HTML. Line breaks, hard breaks and link syntax are
 *  no words, so a caret at the end of a link's words whose closing `](…)` stands on the next line
 *  has none after it. CommonMark strips only spaces and tabs from a line's end, so any other
 *  blank there, as a no-break space, is a word character. */
function wordsAfter(text: string, paragraph: MdNode, definitions: ReadonlyMap<string, string>, offset: number): boolean {
  const lineEnd = text.indexOf("\n", offset);
  const until = lineEnd === -1 ? text.length : lineEnd;
  return markdownLeaves(text, paragraph.children ?? [], definitions).some((leaf) =>
    leaf.end > offset && leaf.start < until &&
    (leaf.kind === "text" ? /[^ \t\r\n]/.test(leaf.source.slice(Math.max(0, offset - leaf.start), until - leaf.start)) : leaf.value !== HARD_BREAK && /\S/.test(leaf.value)));
}

/** Whether a hard break outside every link stands after `offset` of `text` on its line, in
 *  `paragraph`: a backslash break that starts at `offset` or after it, or the blanks of a two-space
 *  break that end the line, the caret before the line's end. The editor's Enter there carries the
 *  break into the new item, so the key's new marker line holds it (table v45 O2: `- Zed‸\` /
 *  `  More` gives `- Zed` / `- \` / `  More`); a new marker line under the caret's line would leave
 *  a backslash ending the split item's words, where it reads as a literal one, or drop a two-space
 *  break. A break inside a link stays inside it, and the link closes after it. */
function breakAfter(text: string, paragraph: MdNode, definitions: ReadonlyMap<string, string>, offset: number): boolean {
  const lineEnd = text.indexOf("\n", offset);
  const until = lineEnd === -1 ? text.length : lineEnd;
  return markdownLeaves(text, paragraph.children ?? [], definitions).some((leaf) =>
    leaf.kind === "atom" && leaf.value === HARD_BREAK && leaf.start < until && !leaf.marks.some((mark) => mark.startsWith("link:")) &&
    (text[leaf.start] === "\\" ? leaf.start >= offset : leaf.end > offset && offset < until));
}

/** The editor's own list items (`editorItems`) right before its key and right after it, and
 *  whether the editor took the key. */
export interface EditorItemsAtKey {
  readonly before: readonly GfmItem[];
  readonly after: readonly GfmItem[];
  readonly taken: boolean;
}

/** The three no-change kinds, decided without the box's result (`noOpDecision`). */
export function noOpOf(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  editor: EditorItemsAtKey
): NoOpKind | undefined {
  return noOpDecision(text, parse, places, spec, editor)?.kind;
}

/** The three no-change kinds, decided without the box's result, and whether the box's reading of
 *  the input decided `first-item` or `first-level` (`byBox`). The editor identifies keys with no
 *  item to move, except where a touched item's list contains one of difference (2)'s items: an
 *  empty item only the box reads, or any item the box starts on a line of markers that it reads as
 *  such empty items, as the outer item of `- -`, which CommonMark reads with the inner marker as
 *  its word, so that the editor's selection can miss it where the box's touches it. R2's first
 *  item/first level then use the box's input reading (spec v72, plan item 14, triage P4a); the
 *  editor's no-op never excuses the box's result on a later item. The box's reading decides too
 *  where the editor's own key moved only items whose own paragraphs the key does not touch, as
 *  the editor's range Tab sinks the parent above a selection that starts on an empty sub-item:
 *  R2 moves only touched items, so that move is no evidence. Other keys are held only where the
 *  plain move fails its read-back. */
export function noOpDecision(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  editor: EditorItemsAtKey
): { readonly kind: NoOpKind; readonly byBox: boolean } | undefined {
  const model = keyModel(text, parse, places, spec);
  if (spec.key !== "Enter") {
    const { items, kept, lineIn, ownItems, ownLines } = model.reading;
    const kind = spec.key === "Tab" ? "first-item" : "first-level";
    const boxLines = new Set([...ownLines.keys()].map((line) => lineIn[line]));
    // A caret on a continuation line that the box reads in another item than Dispatch does, as a
    // `b` that Dispatch takes into a chain item's words, is the box's reading to decide too.
    const continued = spec.scope !== "selection" && /^(?:cont|at)-/.test(spec.from.name) &&
      model.touched.some((index) => index !== kept[spec.from.item]);
    const boxList = continued || model.touched.some((index) => items.some((item, at) =>
      item.list === items[index].list && (ownItems.has(at) || boxLines.has(item.startLine))));
    const boxNoItem = model.touched.length > 0 &&
      (spec.key === "Tab"
        ? model.touched.every((index) => items[index].index === 0)
        : model.touched.every((index) => items[index].parent === -1));
    if (boxList ? boxNoItem : editor.taken && sameItems(editor.before, editor.after)) return { byBox: boxList, kind };
    // The editor's items are GFM's, which are the box's where the box reads no item of its own.
    const { after, before } = editor;
    const moved = before.flatMap(([, , depth], index) => (after[index]?.[2] === depth ? [] : [index]));
    const roots = moved.filter((index) =>
      !moved.includes(before.findLastIndex(([, , depth], at) => at < index && depth === before[index][2] - 1)));
    if (!boxList && boxNoItem && ownItems.size === 0 && before.length === after.length && before.length === kept.length &&
      roots.length > 0 && roots.every((index) => !model.touched.includes(kept[index])))
      return { byBox: true, kind };
  }
  return readBackRefusalFor(text, parse, places, spec, model) === undefined ? undefined : { byBox: false, kind: "read-back-refusal" };
}

/** The plain move's read-back evidence, independent of either box's result. Tab sinks touched
 *  runs; Shift+Tab lifts them and moves the parent's later blocks to the lifted content column.
 *  Enter lifts empty items, leaving those later blocks outside; at the end of words it inserts
 *  an empty item, moving only the split item's own later blocks to its column (plan v130). */
export function readBackRefusalAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): ReadBackRefusal | undefined {
  return readBackRefusalFor(text, parse, places, spec, keyModel(text, parse, places, spec));
}

/** Structural diagnostic: key-only paragraph separators are omitted, but repairs needed to
 *  read the intended items remain. Refusals are judged on the constructed key result. */
export function plainMoveAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): string {
  const model = keyModel(text, parse, places, spec);
  const move = plainMoveFor(places, spec, model, parse);
  if (spec.key !== "Enter") return plainLinesOf(model.reading, move).map((each) => each.text).join("\n");
  const decision = newlineChoice(model, move, parse);
  if (decision === undefined) return text;
  const form = decision.form === undefined ? decision.structural
    : newlineFormAt(decision.structural, decision.form, formRunLines(model, decision.operation, decision.structural, parse), parse)!;
  return form.text;
}

/** The constructed key result and caret, including paragraph separators.
 *  `readBackRefusalAt` decides whether the key may write it. */
export function plainNewlineAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly text: string; readonly caret: number } | undefined {
  if (spec.key !== "Enter") return undefined;
  const model = keyModel(text, parse, places, spec);
  const result = newlineChoice(model, plainMoveFor(places, spec, model, parse), parse)?.result;
  return result === undefined ? undefined : { caret: result.caret, text: result.text };
}

/** Whether `spec` is the newline key that leaves its new item's marker line without words
 *  (`KeyModel.wordless`, spec v85), whose plain move inserts that item (plan v133). */
export function wordlessNewLine(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): boolean {
  return spec.key === "Enter" && keyModel(text, parse, places, spec).wordless !== undefined;
}

/** Plan item 37 and plan v133: for every newline key that leaves its new item's marker line
 *  without words (`wordlessNewLine`), at the end of the marker line or of a line that continues
 *  the item's words, the textarea's new item's line up to its caret in `after`, quotes and indent
 *  taken off, where nothing follows the caret there; undefined elsewhere. That line must be the
 *  token and one space (a task's with an empty box). */
export function newItemLineAt(
  before: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  after: string,
  caret: number | undefined
): string | undefined {
  if (caret === undefined || !wordlessNewLine(before, parse, places, spec)) return undefined;
  const lineEnd = after.indexOf("\n", caret);
  if (after.slice(caret, lineEnd === -1 ? undefined : lineEnd) !== "") return undefined;
  return after.slice(after.lastIndexOf("\n", caret - 1) + 1, caret).replace(/^(?:[ \t]*>[ \t]?)*[ \t]*/, "");
}

/** Plan v128 with plan v140: the new item that the newline key splits off an item's words keeps
 *  the split item's content column in the marker and padding the key wrote, up to the caret: that
 *  padding holds only spaces, a number that gains a digit takes one space fewer, and where that
 *  leaves no room it takes one. The rest of the line after the caret, its opening blanks
 *  included, is the new item's words, never its padding, so a blank kept before the caret's words
 *  (R7's difference (5), and a split right before an unmarked blank) counts nothing. `offset` is
 *  the key's place in `before`, inside the words of the deepest item whose first paragraph holds
 *  it, with words after it (`wordsAfter`), and `caret` the caret after the key on the new item's
 *  marker line in `after`. True where the caret's line is the split item's own marker line with
 *  its bytes kept, as at the start of its words, where the key writes a new empty item above it
 *  (table v35, plan v140), so no padding was written there, a tab after its marker included; a
 *  numbered split item's line is kept where only its number differs, counted on by one as O3's
 *  split item counts on (`1.<TAB>b` to `2.<TAB>b`, `9.<TAB>b` to `10.<TAB>b`).
 *  Undefined where that line holds no words after the caret (an empty new item, item 34's one
 *  space), at the end of the item's words, where the new item holds no words of the split item,
 *  or where no item holds either place. */
export function splitColumnKept(
  before: string,
  offset: number,
  after: string,
  caret: number,
  parse: (text: string) => MdNode
): boolean | undefined {
  const lineEnd = after.indexOf("\n", caret);
  if (after.slice(caret, lineEnd === -1 ? undefined : lineEnd).trim() === "") return undefined;
  const lineStart = after.lastIndexOf("\n", caret - 1) + 1;
  const made = listItemsOf(after, parse(after)).filter((item) => item.markerAt >= lineStart && item.markerAt <= caret).at(-1);
  const beforeTree = parse(before);
  const definitions = definitionsOf(beforeTree);
  // A place before the item's words, at its marker or past it, is the start of its first paragraph.
  const split = listItemsOf(before, beforeTree).filter((item) =>
    (item.node.children ?? []).some((words, index) => words.type === "paragraph" &&
      Math.min(words.position?.start.offset ?? Infinity, index === 0 ? item.markerAt : Infinity) <= offset &&
      offset <= (words.position?.end?.offset ?? -1) && wordsAfter(before, words, definitions, offset))
  ).at(-1);
  if (made === undefined || split === undefined || caret < made.markerAt + made.token.length) return undefined;
  const lineOf = (text: string, at: number) => text.slice(text.lastIndexOf("\n", at - 1) + 1, (text.indexOf("\n", at) + 1 || text.length + 1) - 1);
  const kept = lineOf(before, split.markerAt);
  const number = /^\d+/.exec(split.token)?.[0];
  const countedOn = number === undefined ? kept : `${kept.slice(0, split.markerIndex)}${Number(number) + 1}${kept.slice(split.markerIndex + number.length)}`;
  const line = lineOf(after, made.markerAt);
  if (line === kept || line === countedOn) return true;
  // The padding is the blank run that opens the line after the marker, up to the caret: the box
  // may leave its caret past it, inside the words (after a link's `[`), whose bytes are no padding.
  const padding = /^[ \t]*/.exec(after.slice(made.markerAt + made.token.length, caret))?.[0] ?? "";
  return /^ *$/.test(padding) && made.token.length + padding.length === Math.max(split.width, made.token.length + 1);
}

/** Item 34's quote-padding byte rule, from the same independent move as the read-back. Only
 *  parsed quote markers before the item's content count; a `>` in code or HTML is not a quote. */
export function movedQuoteLinesAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly line: number; readonly quotes: number }[] {
  if (spec.key === "Enter" || !text.includes(">\t")) return [];
  const model = keyModel(text, parse, places, spec);
  const move = plainMoveFor(places, spec, model, parse);
  const result = plainLinesOf(model.reading, move);
  const original = model.reading.text.split("\n");
  return [...move.moved].flatMap((at) => {
    const lead = LEAD.exec(original[at])?.[0] ?? "";
    const quotes = (model.reading.containerPadding.get(at) ?? []).filter(({ from }) =>
      from <= lead.length && original[at][from - 1] === ">").length;
    const source = model.reading.sourceLines[at];
    const line = source === undefined ? -1 : result.findIndex((each) => each.source === source);
    return quotes === 0 || line === -1 ? [] : [{ line, quotes }];
  });
}

/** Spec v86 R2's byte rule for an empty item's marker on a line the key moves to a new place,
 *  from the same independent move as the read-back (`plainMoveFor`): that marker gets one space
 *  after it, a tab replaced too, while a line the key leaves where it was keeps every byte. For
 *  each such marker, on a line of one marker or of more: its line in the plain move's text, the
 *  model's bytes there, and how many lines that text has. Where the move splits a line of two
 *  markers (`shift`), the empty item's marker is on the last line the split gives, after the outer
 *  marker left alone. */
export function movedEmptyMarkersAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly line: number; readonly text: string; readonly lines: number }[] {
  const model = keyModel(text, parse, places, spec);
  const move = plainMoveFor(places, spec, model, parse);
  const result = plainLinesOf(model.reading, move);
  const original = model.reading.text.split("\n");
  const empty = new Set(model.reading.items.flatMap((item) =>
    original[item.startLine].slice(item.markerIndex + item.token.length).trim() === "" ? [item.startLine] : []));
  return [...move.moved].flatMap((at) => {
    const source = model.reading.sourceLines[at];
    if (!empty.has(at) || move.removed.has(at) || source === undefined) return [];
    const line = result.findLastIndex((each) => each.source === source);
    const written = line === -1 ? undefined : result[line].text;
    return written === undefined || written === original[at] || !/(?:[-+*]|\d{1,9}[.)]) $/.test(written) ? [] : [{ line, lines: result.length, text: written }];
  });
}

/** Spec v86 R2's structural blanks on every line the key moves to a new place, from the same
 *  independent move as the read-back: the model's bytes of each such line of the plain move's text
 *  but a line of code or HTML content, and how many lines that text has. The box's line must hold
 *  no tab in its quotes, markers and padding where the model's holds none: R2 writes each
 *  structural whitespace piece of a moved line as spaces of its width. A line that GFM reads as
 *  part of a link reference definition in the text before the key is marked `definition`: the
 *  comparison reads no definition as a block, so the box's line must keep the model's bytes after
 *  its quotes, markers and padding there (plan v251: R2 moves an item with its definition). */
export function movedLinesAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly lines: number; readonly at: readonly { readonly line: number; readonly text: string; readonly definition?: boolean }[] } | undefined {
  const model = keyModel(text, parse, places, spec);
  const move = plainMoveFor(places, spec, model, parse);
  const result = plainLinesOf(model.reading, move);
  const sources = new Set([...move.moved].flatMap((line) => {
    const source = model.reading.sourceLines[line];
    return move.removed.has(line) || model.reading.literalLines.has(line) || source === undefined ? [] : [source];
  }));
  const starts = lineStarts(text);
  const definitions = new Set<number>();
  const visit = (node: MdNode) => {
    const start = node.position?.start.offset ?? 0;
    if (node.type === "definition")
      for (let line = lineOf(starts, start); line <= lineOf(starts, Math.max(start, (node.position?.end?.offset ?? start) - 1)); line++) definitions.add(line);
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(text));
  const at = result.flatMap((each, line) => each.source === undefined || !sources.has(each.source)
    ? []
    : [definitions.has(each.source) ? { definition: true, line, text: each.text } : { line, text: each.text }]);
  return at.length === 0 ? undefined : { at, lines: result.length };
}

/** R2's byte rule for Tab into an empty item only the box reads (difference (2), plan v78 item 21):
 *  the model's plain move puts each item it sinks under such an item at that item's content
 *  column, one past its marker however many blanks follow (`listItemsOf`). For each moved item of
 *  a run whose target is such an item: the line of the plain move's text that holds its marker,
 *  and the column of that marker. GFM equality alone misses a wrong column there: under `  -\t `
 *  Charlie at column 5 still reads as the empty item's child. Undefined where Tab sinks nothing
 *  under such an item. */
export function boxEmptySinkColumns(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly lines: number; readonly at: readonly { readonly line: number; readonly column: number }[] } | undefined {
  if (spec.key !== "Tab") return undefined;
  const model = keyModel(text, parse, places, spec);
  const { items, ownItems, sourceLines } = model.reading;
  const sunk = runsOf(items, model.roots).flatMap((run) => {
    const head = items[run[0]];
    const target = items.findIndex((item) => item.list === head.list && item.index === head.index - 1);
    return ownItems.has(target) ? run : [];
  });
  if (sunk.length === 0) return undefined;
  const result = plainLinesOf(model.reading, plainMoveFor(places, spec, model, parse));
  const at = sunk.map((index) => {
    const line = result.findIndex((each) => each.source === sourceLines[items[index].startLine]);
    if (line === -1) throw new Error(`no plain line for item ${index} of ${JSON.stringify(text)}`);
    const moved = result[line].text;
    return { column: widthOf(moved.slice(0, moved.length - indentOf(moved).rest.length)), line };
  });
  return { at, lines: result.length };
}

function readBackRefusalFor(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  model: KeyModel
): ReadBackRefusal | undefined {
  const { onContinuation, reading, touched, wordless } = model;
  const key = `${text}\u0000${spec.key}\u0000${spec.scope === "mid-line" ? "caret" : spec.scope}\u0000${touched.join(",")}\u0000${onContinuation}\u0000${wordless}\u0000${model.caret}`;
  const known = cache.get(key);
  if (known !== undefined) return known ?? undefined;
  const move = plainMoveFor(places, spec, model, parse);
  const refusal = spec.key === "Enter"
    ? newlineChoice(model, move, parse)?.refusal
    : move.moved.size === 0 ? undefined : readBack(reading, parse, move, false, undefined, true);
  cache.set(key, refusal ?? null);
  return refusal;
}

/** A container that opens a line before an item's marker: a quote's `>` (no `item`, no `label`), the
 *  marker of an item that starts on that line, or a footnote definition's label with the blanks
 *  after it (`label`, its bytes), with its column and the column where its content starts, as
 *  CommonMark gives it: past a marker, its item's width; past a `>`, one column, and one more where
 *  a blank follows it, a tab's first column included; past a label, its blanks. */
interface LineContainer {
  readonly item?: ListItem;
  readonly label?: string;
  readonly column: number;
  readonly content: number;
}

function isQuote(container: LineContainer): boolean {
  return container.item === undefined && container.label === undefined;
}

/** The containers that open `line` before offset `end` (`LineContainer`), `markers` the items that
 *  start on that line. Before an item's marker its line holds only these and blanks. */
function containersOn(line: string, markers: readonly ListItem[], end: number): LineContainer[] {
  const found: LineContainer[] = [];
  for (let at = 0; at < end; ) {
    if (line[at] === " " || line[at] === "\t") {
      at++;
      continue;
    }
    const column = widthOf(line.slice(0, at));
    const item = markers.find((each) => each.markerIndex === at);
    const label = markers.flatMap((each) => each.labels).find((each) => each.index === at);
    if (item !== undefined) {
      found.push({ column, content: column + item.width, item });
      at += item.token.length;
    } else if (label !== undefined) {
      found.push({ column, content: widthOf(line.slice(0, label.content)), label: line.slice(at, label.content) });
      at = label.content;
    } else if (line[at] === ">") {
      found.push({ column, content: column + 1 + Number(line[at + 1] === " " || line[at + 1] === "\t") });
      at++;
    } else throw new Error(`no container at ${at} of ${JSON.stringify(line)}`);
  }
  return found;
}

/** The new item the newline key makes in `item`'s list, on a line of its own: the containers of
 *  `item`'s marker line up to the last `>` before its marker (`containersOn`), written so that the
 *  box's reader reads the same ones there (`lead`): each outer list marker as spaces of its width,
 *  each `>` with one space after it, which that reader takes as part of the quote, each footnote
 *  label as the 4 columns a definition's later line holds its content past, and the columns
 *  between as spaces counted from each container's content column, so that a quote written with
 *  no space or with a tab after it keeps every later column past its content (`>- > - b` gives
 *  `>   > `, `- > - b` gives `  > `); its marker's column past that last quote's content, as a
 *  later line counts it past each label after that quote (`- [^1]: - a` gives 6); and its token,
 *  a number one more. */
function newItemStart(
  lines: readonly string[],
  items: readonly ListItem[],
  item: ListItem
): { readonly lead: string; readonly column: number; readonly token: string } {
  const token = /^\d/.test(item.token) ? `${Number.parseInt(item.token, 10) + 1}${item.token.slice(-1)}` : item.token;
  const line = lines[item.startLine];
  const containers = containersOn(line, items.filter((each) => each.startLine === item.startLine), item.markerIndex);
  const quoted = containers.findLastIndex(isQuote) + 1;
  let lead = "";
  let content = 0;
  for (const { column, content: next, item: outer, label } of containers.slice(0, quoted)) {
    lead += `${" ".repeat(column - content)}${label !== undefined ? "    " : outer === undefined ? "> " : " ".repeat(outer.width)}`;
    content = next;
  }
  const labelShift = containers.slice(quoted).reduce((shift, each) => (each.label === undefined ? shift : shift + each.content - each.column - 4), 0);
  return { column: widthOf(line.slice(0, item.markerIndex)) - labelShift - content, lead, token };
}

/** O3's task kept under the new empty task above it: its marker line `line`, whose marker `from`
 *  stands at `marker`, its number counted on to `to` (the new item takes `from`), and how many
 *  columns its box, and so its content, moves. A number that gains a digit takes as many padding
 *  spaces fewer, one kept, as `splitCandidate` narrows a kept line's padding; where its padding
 *  cannot take the digit, the item's later lines move with its content (`9. [ ]` / `   more`
 *  gives `9. [ ] ` / `10. [ ]` / `    more`). */
function countedOnBoxLine(line: string, marker: number, from: string, to: string): { readonly line: string; readonly shift: number } {
  const padding = /^ */.exec(line.slice(marker + from.length))?.[0].length ?? 0;
  const narrowed = padding < 5 ? Math.min(to.length - from.length, Math.max(0, padding - 1)) : 0;
  const counted = `${line.slice(0, marker)}${to}${line.slice(marker + from.length + narrowed)}`;
  const boxAt = (text: string) => widthOf(text.slice(0, text.indexOf("[", marker)));
  return { line: counted, shift: boxAt(counted) - boxAt(line) };
}

/** R7: the line that stays where the newline key removes the marker of `item`, an empty item of a
 *  sublist with an item after it, at the text of the container that holds the item's list, so
 *  that words typed there are a paragraph of that container: the line's containers before the
 *  marker, each `>` with one space after it and each marker of an item and each footnote label
 *  that starts on the line as itself, spaced as `newItemStart` spaces them, then blanks up to the
 *  parent item's content column; where a quote inside the parent holds the list, that quote's `>`
 *  alone, as at a list's first level. */
function removedMarkerLine(lines: readonly string[], items: readonly ListItem[], item: ListItem): string {
  const parent = items[item.parent];
  const quotes = (containers: readonly LineContainer[]) => containers.filter(isQuote).length;
  const own = containersOn(lines[item.startLine], items.filter((each) => each.startLine === item.startLine), item.markerIndex);
  let written = "";
  let content = 0;
  for (const { column, content: next, item: marker, label } of own) {
    written += `${" ".repeat(column - content)}${marker !== undefined ? marker.token.padEnd(marker.width) : label ?? "> "}`;
    content = next;
  }
  if (parent.startLine === item.startLine)
    return quotes(own.slice(own.findIndex((each) => each.item === parent) + 1)) > 0 ? written.trimEnd() : written;
  const above = containersOn(lines[parent.startLine], items.filter((each) => each.startLine === parent.startLine), parent.markerIndex);
  // A quote the parent's line does not open ends the emptied line with its `>` and one space, as
  // at the top level.
  if (quotes(own) > quotes(above)) return written;
  const quoteContent = above.findLast(isQuote)?.content ?? 0;
  return `${written}${" ".repeat(widthOf(lines[parent.startLine].slice(0, parent.markerIndex)) - parent.labelShift + parent.width - quoteContent)}`;
}

function fenceBeforeRemoval(reading: BoxReading, item: ListItem): PlainMove["closingFence"] {
  const owner = reading.items.find((each) => each.list === item.list && each.index === item.index - 1);
  const block = owner?.node.children?.at(-1);
  const from = block?.position?.start.offset;
  const end = block?.position?.end?.offset;
  if (owner === undefined || block?.type !== "code" || from === undefined || end === undefined || end > item.markerAt) return undefined;
  const fence = /^(`{3,}|~{3,})/.exec(reading.text.slice(from))?.[0];
  if (fence === undefined) return undefined;
  const starts = lineStarts(reading.text);
  const first = lineOf(starts, from);
  const last = lineOf(starts, Math.max(from, end - 1));
  if (last > first && !reading.literalLines.has(last)) return undefined;
  const { lead, column } = newItemStart(reading.text.split("\n"), reading.items, owner);
  return { line: item.startLine, text: `${lead}${" ".repeat(column + owner.width)}${fence}` };
}

/** Move an item's later lines from `oldColumn` to `newColumn` (`shiftLine`). A lazy line, left of
 *  `oldColumn` or with fewer quotes than `lead`, is no line at a column: it keeps its bytes, as
 *  every block that a moved block holds does, but for the line that opens the new item's content
 *  right under a new marker line with no words (W-lazy-moves), which goes to `newColumn` inside
 *  `lead`'s quotes, its block syntax escaped so that it stays words: an empty item ends a paragraph
 *  that a line outside its quotes could have continued. After a split that leaves words on that
 *  marker line, no line opens it. Where `lazyMoves`, the lines are an item that moves with its
 *  marker, and its lazy lines move as far as their own blanks allow (`shiftLazyLine`). */
function moveLaterLines(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  from: number,
  to: number,
  lead: string,
  oldColumn: number,
  newColumn: number,
  moved: Set<number>,
  firstLineHasWords = false,
  lazyMoves = false
): void {
  const leadQuotes = (lead.match(/>/g) ?? []).length;
  const listQuotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${leadQuotes}}`);
  let opened = firstLineHasWords;
  for (let line = from; line <= to; line++) {
    const quotes = listQuotes.exec(lines[line])?.[0] ?? "";
    const blanks = /^[ \t]*/.exec(lines[line].slice(quotes.length))?.[0] ?? "";
    const column = widthOf(lines[line].slice(0, quotes.length + blanks.length)) - widthOf(quotes);
    const rest = lines[line].slice(quotes.length + blanks.length);
    const quoteLazy = (quotes.match(/>/g) ?? []).length < leadQuotes;
    if (literalLines.has(line) || rest === "" || (column >= oldColumn && !quoteLazy)) lines[line] = shiftLine(lines[line], newColumn - oldColumn, quotes, literalLines.get(line));
    else if (lazyMoves) lines[line] = shiftLazyLine(lines[line], quotes, newColumn - oldColumn);
    else if (!opened)
      lines[line] = `${quoteLazy ? lead : quotes}${" ".repeat(newColumn)}${rest.replace(/^(?:([-+*])|(\d{1,9})([.)]))(?=[ \t]|$)/, (_, bullet, digits, delimiter) => (bullet === undefined ? `${digits}\\${delimiter}` : `\\${bullet}`))}`;
    if (rest !== "") opened = true;
    moved.add(line);
  }
}

/** A lazy line of an item that moves with its marker, moved by `shift` columns (table v40 line
 *  54): its quotes and each quote's space stay, and only its own blanks after them change. A move
 *  left gives up as many of those columns as it can, a tab it cuts keeping its remaining columns
 *  as spaces; a move right adds the shift as spaces right before its content. */
function shiftLazyLine(line: string, quotes: string, shift: number): string {
  const blanks = /^[ \t]*/.exec(line.slice(quotes.length))?.[0] ?? "";
  const rest = line.slice(quotes.length + blanks.length);
  if (shift >= 0) return `${quotes}${blanks}${" ".repeat(shift)}${rest}`;
  const target = Math.max(widthOf(quotes), widthOf(quotes + blanks) + shift);
  let kept = "";
  for (const character of blanks) {
    if (widthOf(quotes + kept + character) > target) {
      kept += " ".repeat(target - widthOf(quotes + kept));
      break;
    }
    kept += character;
  }
  return `${quotes}${kept}${rest}`;
}

/** A mark that a split cuts: its opening and closing delimiters as written, whether it is a code
 *  span or a link (inline, reference or autolink), and its offset. */
interface CutMark {
  readonly open: string;
  readonly close: string;
  readonly code: boolean;
  readonly link: boolean;
  readonly from: number;
}

/** The marks of the paragraph `words` of `text` that a split at `offset` cuts, outermost first,
 *  each with its opening and closing delimiters as written (`markRuns`: strong, emphasis,
 *  strikethrough, a link and a code span), and the split's own offset: one in a mark's opening
 *  delimiters or right after them stands before the mark, which goes whole to the new item, and
 *  one right before its closing delimiters or in them after it, which stays whole in the split
 *  item. A code span's line break next to its delimiters is written as the space it reads as. */
function splitMarks(
  text: string,
  words: MdNode | undefined,
  offset: number,
  quotes: number
): { readonly at: number; readonly cut: readonly CutMark[] } {
  const runs = words === undefined ? [] : markRuns(text, words);
  const marks = runs.flatMap((open, index) => (index % 2 === 0 ? [{ close: runs[index + 1], open }] : []));
  const structural = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*`);
  let at = offset;
  for (const { close, open } of [...marks].reverse()) {
    if (open.from < at && at <= open.to) at = open.from;
    else if (close.from <= at && at < close.to) at = close.to;
  }
  const written = (run: MarkRun) => {
    if (run.type === "inlineCode") return text.slice(run.from, run.to).replace(/\n[ \t>]*/g, " ");
    // A closer after a soft break starts on the next line, whose quotes and indent are structure.
    const from = text[run.from - 1] === "\n" ? run.from + (structural.exec(text.slice(run.from, run.to))?.[0].length ?? 0) : run.from;
    return text.slice(from, run.to);
  };
  return {
    at,
    cut: marks
      .filter(({ close, open }) => open.from < at && at < close.to)
      .map(({ close, open }) => ({
        close: written(close),
        code: open.type === "inlineCode",
        from: open.from,
        link: open.type === "link" || open.type === "linkReference",
        open: written(open),
      })),
  };
}

/** `head`, the words before a split, with the marks `cut` (outermost first) closed after it, and
 *  `rest`, the words after it, with them opened again: a blank at the split goes outside a
 *  strong, emphasis or strikethrough mark, as GFM opens and closes none beside one (R7's
 *  difference (5)), and stays inside a link's brackets (v32 O2), so the marks inside the innermost
 *  cut link close before it and those around that link after it. A code span moves no blank. */
function marksAtSplit(head: string, rest: string, cut: readonly CutMark[]): { readonly head: string; readonly rest: string } {
  const code = cut.at(-1)?.code === true;
  const link = cut.findLastIndex((mark) => mark.link);
  const inside = cut.slice(link + 1);
  const around = cut.slice(0, link + 1);
  const trailing = code ? "" : (/\s*$/.exec(head)?.[0] ?? "");
  const leading = code ? "" : (/^\s*/.exec(rest)?.[0] ?? "");
  const closers = (marks: readonly CutMark[]) => marks.map((mark) => mark.close).reverse().join("");
  const openers = (marks: readonly CutMark[]) => marks.map((mark) => mark.open).join("");
  return {
    head: `${head.slice(0, head.length - trailing.length)}${closers(inside)}${trailing}${closers(around)}`,
    rest: `${openers(around)}${leading}${openers(inside)}${rest.slice(leading.length)}`,
  };
}

/** Where the box's reader reads a newline key's new item with another block than a paragraph
 *  first: the line and column of the character that opens that block, and whether it is indented
 *  code or HTML (`blockOpenedAt`). */
interface BlockOpened {
  readonly line: number;
  readonly column: number;
  readonly code: boolean;
  readonly html: boolean;
}

/** The block the box's reader reads where the item whose marker stands at `marker` on line
 *  `line` of `lines` must hold words first: undefined where its first block is a paragraph. Else
 *  the character that opens the block is the first of the words on `words.line` (at
 *  `words.column`, else past that line's quotes and indent), or, where those words head a table
 *  or a setext heading, the first of the delimiter row or the underline under them; `code` where
 *  the block is indented code, which a line of words opens four or more columns past the item's
 *  content column. */
function blockOpenedAt(
  lines: readonly string[],
  line: number,
  marker: number,
  words: { readonly line: number; readonly column?: number },
  parse: (text: string) => MdNode,
  allowTask = true
): BlockOpened | undefined {
  const box = boxTextOf(lines.join("\n"), parse);
  const starts = lineStarts(box.text);
  const found = listItemsOf(box.text, parse(box.text))
    .find((each) => each.startLine === box.lineIn[line] && each.markerIndex === marker);
  const first = found?.node.children?.[0];
  if (first?.type === "paragraph") {
    const col = words.column ?? lines[words.line].length - indentOf(lines[words.line]).rest.length;
    if (!allowTask && ((found !== undefined && taskStateOf(box.text, found.node) !== null) || /^\[[ xX]\][ \t]*$/.test(lines[words.line].slice(col)))) {
      return { code: false, column: col, html: false, line: words.line };
    }
    return undefined;
  }
  const from = first?.position?.start.offset ?? 0;
  const top = lineOf(starts, from);
  const bottom = lineOf(starts, Math.max(from, (first?.position?.end?.offset ?? from) - 1));
  const opens = first !== undefined && top === box.lineIn[words.line];
  const under = opens && first?.type === "table"
    ? box.sourceLines[top + 1]
    : opens && first?.type === "heading" && bottom > top ? box.sourceLines[bottom] : undefined;
  const at = under ?? words.line;
  // A quote opens at its own `>`, which the line's quote prefix would otherwise take in.
  const quoteAt = under === undefined && opens && first?.type === "blockquote" ? from - starts[top] : undefined;
  return {
    code: under === undefined && opens && first?.type === "code" && !/^[`~]/.test(box.text.slice(from)),
    column: under === undefined && words.column !== undefined ? words.column : quoteAt ?? lines[at].length - indentOf(lines[at]).rest.length,
    html: under === undefined && opens && first?.type === "html",
    line: at,
  };
}

/** An inline code node of `node` starting at `at`, or holding `at` inside its source when `inside`
 *  is true. */
function codeSpanAt(node: MdNode | undefined, at: number, inside = false): MdNode | undefined {
  if (node === undefined) return undefined;
  if (node.type === "inlineCode") {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (start !== undefined && end !== undefined && (inside ? start < at && at < end : start === at)) return node;
  }
  for (const child of node.children ?? []) {
    const found = codeSpanAt(child, at, inside);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** Keep a multiline inline code span whose opening fence of three or more backticks lands at the
 *  start of the new item's words from opening fenced code: shorten both fences to one or two
 *  backticks when the code holds no run of that length (and does not touch a backtick at its
 *  edges), else join the span onto one line so the closing fence stands on the opening line. */
function preserveCodeSpan(
  texts: readonly string[],
  at: number,
  openCol: number,
  span: MdNode | undefined,
  reading: BoxReading,
  starts: readonly number[],
  caretLine: number,
  result: readonly { readonly source?: number; readonly text: string }[],
  whole: boolean
): readonly string[] {
  if (span?.position?.start.offset === undefined || span.position.end?.offset === undefined) return texts;
  const spanStart = span.position.start.offset;
  const spanEnd = span.position.end.offset;
  const run = /^`*/.exec(reading.text.slice(spanStart, spanEnd))?.[0].length ?? 0;
  const closeSourceLine = lineOf(starts, spanEnd - run);
  if (run < 3 || closeSourceLine <= caretLine) return texts;
  const closeLine = result.findIndex((line) => line.source === reading.sourceLines[closeSourceLine]);
  if (closeLine <= at) return texts;
  const origClose = reading.text.split("\n")[closeSourceLine];
  const tailLen = origClose.length - (spanEnd - starts[closeSourceLine]);
  const fence = "`".repeat(run);
  const closeStart = texts[closeLine].length - tailLen - run;
  if (texts[at].slice(openCol, openCol + run) !== fence || texts[closeLine].slice(closeStart, closeStart + run) !== fence) {
    return texts;
  }
  const innerFirst = texts[at].slice(openCol + run);
  const innerMid = texts.slice(at + 1, closeLine);
  const innerLast = texts[closeLine].slice(0, closeStart);
  const runs = new Set([innerFirst, ...innerMid, innerLast].join("\n").match(/`+/g)?.map((each) => each.length));
  const short = ["`", "``"].find((candidate) => !runs.has(candidate.length));
  if (short !== undefined && !innerFirst.startsWith("`") && !innerLast.endsWith("`")) {
    return texts.map((line, index) => {
      if (index === at) return `${line.slice(0, openCol)}${short}${innerFirst}`;
      if (index === closeLine) return `${innerLast}${short}${line.slice(closeStart + run)}`;
      return line;
    });
  }
  const code = whole && span.value !== undefined
    ? span.value.replace(/\r\n?|\n/g, " ")
    : [innerFirst, ...innerMid.map((line) => indentOf(line).rest), indentOf(innerLast).rest].join(" ");
  const pad = ((code.startsWith("`") || code.endsWith("`")) || (code.startsWith(" ") && code.endsWith(" ") && /\S/.test(code))) ? " " : "";
  const collapsed = `${texts[at].slice(0, openCol)}${fence}${pad}${code}${pad}${fence}${texts[closeLine].slice(closeStart + run)}`;
  return [...texts.slice(0, at), collapsed, ...texts.slice(closeLine + 1)];
}

/** Plan v252 (table v43, O2): where the new item's marker keeps a blank before its words as
 *  padding, a word typed at the caret takes that blank's width off the item's content column, and
 *  a code span that goes on to a later line would then hold one more column of code there. Each
 *  code span of `words`, the split paragraph of the box reading, that ends past `offset`, the split,
 *  and goes on past its line in the new item, which starts on line `at` of `lines`, goes on its
 *  first line instead, its fences kept: each line ending and the next line's quotes and indent up
 *  to the item's content column (`column` past `lead`'s quotes) are written as one space, so that
 *  the span's code reads as it did before the key. The spans are found in the text before the key:
 *  in the new item, the opening fence of one that starts its words can read as fenced code. */
function joinedCodeSpans(
  lines: readonly { readonly text: string; readonly source: number | undefined }[],
  at: number,
  reading: BoxReading,
  words: MdNode | undefined,
  offset: number,
  lead: string,
  column: number
): { readonly text: string; readonly source: number | undefined }[] {
  const starts = lineStarts(reading.text);
  const caretLine = lineOf(starts, offset);
  const spans: { readonly first: number; readonly last: number }[] = [];
  const collect = (node: MdNode) => {
    const start = node.position?.start.offset ?? 0;
    const end = node.position?.end?.offset ?? 0;
    if (node.type !== "inlineCode") for (const child of node.children ?? []) collect(child);
    else if (end > offset) {
      const first = start < offset || lineOf(starts, start) === caretLine ? at : lines.findIndex((line) => line.source === reading.sourceLines[lineOf(starts, start)]);
      const last = lines.findIndex((line) => line.source === reading.sourceLines[lineOf(starts, Math.max(start, end - 1))]);
      if (first !== -1 && last > first) spans.push({ first, last });
    }
  };
  if (words !== undefined) collect(words);
  const quotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${(lead.match(/>/g) ?? []).length}}`);
  const unindented = (line: string) => {
    const prefix = quotes.exec(line)?.[0] ?? "";
    let width = widthOf(prefix);
    const limit = width + column;
    for (let index = prefix.length; index < line.length; index++) {
      if (line[index] !== " " && line[index] !== "\t") return line.slice(index);
      const next = line[index] === "\t" ? width + 4 - (width % 4) : width + 1;
      if (next > limit) return `${" ".repeat(next - limit)}${line.slice(index + 1)}`;
      width = next;
    }
    return "";
  };
  let out = [...lines];
  for (const { first, last } of spans.reverse()) {
    const joined = [out[first].text, ...out.slice(first + 1, last + 1).map((line) => unindented(line.text))].join(" ");
    out = [...out.slice(0, first), { source: out[first].source, text: joined }, ...out.slice(last + 1)];
  }
  return out;
}

/** `line` with a backslash before the character at `column`, or before the `.` or `)` of a number
 *  there, where that character is one CommonMark escapes, as each character that opens a block
 *  is; undefined where it is none. A tag that would open an HTML block takes an empty link `[]()`
 *  before it instead, which keeps the tag inline HTML, where a backslash would turn it into words
 *  (decision dcc345f9). */
function escapedAt(line: string, { column, html }: Pick<BlockOpened, "column" | "html">): string | undefined {
  if (html && line[column] === "<") return `${line.slice(0, column)}[]()${line.slice(column)}`;
  const at = column + (/^\d{1,9}(?=[.)])/.exec(line.slice(column))?.[0].length ?? 0);
  return /^[!-/:-@[-`{-~]/.test(line.slice(at)) ? `${line.slice(0, at)}\\${line.slice(at)}` : undefined;
}

/** `line`, a line of the list whose quotes `lead` holds, with its words at `column` past those
 *  quotes. */
function atColumn(line: string, lead: string, column: number): string {
  const quotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${(lead.match(/>/g) ?? []).length}}`).exec(line)?.[0] ?? "";
  return `${quotes}${" ".repeat(column)}${line.slice(quotes.length).replace(/^[ \t]*/, "")}`;
}

/** Where the first word of `paragraph` stands in the box reading's text. GFM starts a task's
 *  paragraph whose words open on the line under its box at that line's start, before its quotes
 *  and indent, which hold no word. */
function firstWordOf(reading: BoxReading, paragraph: MdNode): number {
  const start = paragraph.children?.[0]?.position?.start.offset ?? paragraph.position?.start.offset ?? 0;
  const quotes = reading.units.find((unit) => unit.node === paragraph)?.quotes ?? 0;
  return start + (new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*`).exec(reading.text.slice(start))?.[0].length ?? 0);
}

/** `lines` of a newline key's result with each block repaired (`repair`) that the box's reader
 *  reads where the key's new item holds words (`blockOpenedAt`), as long as each repair changes
 *  what it reads there; one that does not is undone. */
function readAsWords(
  lines: readonly string[],
  line: number,
  marker: number,
  words: { readonly line: number; readonly column?: number },
  parse: (text: string) => MdNode,
  repair: (lines: readonly string[], opened: BlockOpened) => readonly string[] | undefined,
  allowTask = true
): readonly string[] {
  let current = lines;
  let previous = lines;
  const tried = new Set<string>();
  for (let opened = blockOpenedAt(current, line, marker, words, parse, allowTask); opened !== undefined; opened = blockOpenedAt(current, line, marker, words, parse, allowTask)) {
    const key = `${opened.line}:${opened.code}`;
    if (tried.has(key)) return previous;
    tried.add(key);
    const next = repair(current, opened);
    if (next === undefined) return current;
    previous = current;
    current = next;
  }
  return current;
}


function thematicMarkerLine(line: string): boolean {
  return [...line.matchAll(/(?<=^|[ \t>])[^ \t>]/g)].some(({ index }) =>
    /^([-*])(?:[ \t]*\1){2,}[ \t]*$/.test(line.slice(index)));
}

function adjacentListUses(reading: BoxReading, item: ListItem, token: string): boolean {
  const visit = (node: MdNode): boolean | undefined => {
    const children = node.children ?? [];
    const at = children.indexOf(item.list);
    if (at !== -1) return [children[at - 1], children[at + 1]].some((list) =>
      list?.type === "list" && reading.text.slice(list.children?.[0]?.position?.start.offset ?? 0).startsWith(token));
    for (const child of children) {
      const found = visit(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  return visit(reading.tree) ?? false;
}

interface NewlineSplit {
  readonly text: string;
  readonly caret: number;
  readonly emptied: boolean;
  /** The split item's line kept its bytes under the new empty item (`splitCandidate`). */
  readonly kept: boolean;
  readonly sources: readonly (number | undefined)[];
  readonly made?: { readonly line: number; readonly marker: number };
}

/** An edit of the person's bytes at the cut (`Spelling`): from `from` to `to` of the box reading's
 *  text, written `insert`. */
interface DelimiterEdit {
  readonly from: number;
  readonly to: number;
  readonly insert: string;
}

/** How a split writes the marks it cuts and the delimiters beside its cut (`chosenSpelling`): each cut
 *  mark's closer on the left and opener on the right, in `splitMarks`' order, empty where the mark is
 *  dropped on that side, and the person's delimiters it respells, drops or escapes, in text order. */
interface Spelling {
  readonly closers: readonly string[];
  readonly openers: readonly string[];
  readonly edits: readonly DelimiterEdit[];
}

/** `text`, which ends with the bytes of the box reading's line from `start` to `end`, with each of
 *  `edits` (in text order) that stands in that line: R2 rewrites only a line's quotes, indent and
 *  markers, so each edit keeps its distance from the line's end. */
function editedLine(text: string, start: number, end: number, edits: readonly DelimiterEdit[]): string {
  let out = text;
  for (const edit of edits) {
    if (edit.from < start || edit.to > end) continue;
    const at = out.length - (end - edit.from);
    out = `${out.slice(0, at)}${edit.insert}${out.slice(at + edit.to - edit.from)}`;
  }
  return out;
}

/** Where the run of hard breaks starts that a split at `offset` stands right after (`inline`, the
 *  words' leaves), or -1. A break inside a link ends no run the caret completes past the link's
 *  closing delimiter: the split item keeps that link as written. A caret still inside the link
 *  (`cut`) completes the run. */
function completedBreakRun(inline: readonly SourceLeaf[], offset: number, cut: readonly CutMark[]): number {
  let first = inline.findLastIndex((leaf) => leaf.start < offset);
  const preceding = inline[first];
  if (preceding?.kind !== "atom" || preceding.value !== HARD_BREAK || preceding.end > offset ||
    (preceding.marks.some((mark) => mark.startsWith("link:")) && !cut.some((mark) => mark.link))) return -1;
  while (first > 0 && inline[first - 1].kind === "atom" && inline[first - 1].value === HARD_BREAK) first--;
  return inline[first].start;
}

function splitCandidate(
  reading: BoxReading,
  item: ListItem,
  caret: number,
  parse: (text: string) => MdNode,
  words: MdNode | undefined,
  spelling?: Spelling
): NewlineSplit {
  const starts = lineStarts(reading.text);
  const quotes = reading.units.find((unit) => unit.node === (words ?? item.node))?.quotes ?? 0;
  const { at: offset, cut: asWritten } = splitMarks(reading.text, words, caret, quotes);
  const caretLine = lineOf(starts, offset);
  const inline = words === undefined ? [] : markdownLeaves(reading.text, words.children ?? [], reading.definitions);
  const runStart = completedBreakRun(inline, offset, asWritten);
  const completedRun = runStart !== -1;
  const edits = spelling?.edits ?? [];
  const cut = spelling === undefined
    ? asWritten
    : asWritten.map((mark, index) => ({ ...mark, close: spelling.closers[index], open: spelling.openers[index] }));
  const sourceLines = reading.text.split("\n");
  const lineBytes = (line: number) => [starts[line], starts[line] + sourceLines[line].length] as const;
  const originalLines = sourceLines.map((text, line) => editedLine(text, ...lineBytes(line), edits));
  const lines = [...originalLines];
  // The column of `at`, an offset of the box reading's text, in the edited `line`.
  const columnOf = (line: number, at: number) => at - starts[line] + edits.reduce((delta, edit) =>
    edit.from >= starts[line] && edit.to <= at ? delta + edit.insert.length - (edit.to - edit.from) : delta, 0);
  const cutColumn = columnOf(caretLine, offset);
  let head = lines[caretLine].slice(0, cutColumn);
  let rest = lines[caretLine].slice(cutColumn);
  // A `>` past the list's own quotes that opens a lazy line of the words is a word.
  const blankHead = (text: string) => new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*$`).test(text);
  const { column, lead, token: next } = newItemStart(lines, reading.items, item);
  // A two-space break that ends the caret's line with only blanks before it goes into the new item,
  // as the editor's Enter carries it, written as a backslash: blanks after the new marker would
  // read as no break.
  const lineEnd = lineBytes(caretLine)[1];
  if (/^[ \t]+$/.test(rest) && inline.some((leaf) => leaf.kind === "atom" && leaf.value === HARD_BREAK && reading.text[leaf.start] !== "\\" &&
    leaf.start < lineEnd && leaf.end > offset && !leaf.marks.some((mark) => mark.startsWith("link:")))) {
    head = head.replace(/[ \t]+$/, "");
    rest = "\\";
  }
  const paragraphEnd = words?.position?.end?.offset;
  const lastParagraphLine = paragraphEnd === undefined ? caretLine : lineOf(starts, Math.max(0, paragraphEnd - 1));
  let opensLater = "";
  if (completedRun) {
    // A mark that opens after the run's start opens only in the new item.
    for (const [index, mark] of [...cut.entries()].reverse()) {
      if (mark.from < runStart) continue;
      const line = lineOf(starts, mark.from);
      const column = columnOf(line, mark.from);
      lines[line] = `${lines[line].slice(0, column)}${lines[line].slice(column + asWritten[index].open.length)}`;
    }
    const spanning = cut.filter((mark) => mark.from < runStart);
    const link = spanning.findLastIndex((mark) => mark.link);
    const closers = (marks: readonly CutMark[]) => marks.map((mark) => mark.close).reverse().join("");
    const runLine = lineOf(starts, runStart);
    const runColumn = columnOf(runLine, runStart);
    // Native breaks have no mark extent; closing after a backslash would escape the closer. A
    // break inside a link stays inside it, and the link and the marks around it close after the
    // break, on the caret's line; the marks inside that link close before the run (v32 O2).
    lines[runLine] = `${lines[runLine].slice(0, runColumn)}${closers(spanning.slice(link + 1))}${lines[runLine].slice(runColumn)}`;
    // A final break outside any link keeps an empty link after it, which emits no leaf but keeps
    // the completed break run inside its paragraph.
    head = `${blankHead(head) ? `${lead}${" ".repeat(column + item.width)}` : head}${link === -1 ? "[]()" : closers(spanning.slice(0, link + 1))}`;
    rest = marksAtSplit("", rest, cut).rest;
  } else if (cut.length > 0) {
    const code = cut[cut.length - 1].code;
    const close = cut.map((mark) => mark.close).reverse().join("");
    const boundary = widthOf(originalLines[item.startLine].slice(0, item.markerIndex)) - item.labelShift + item.width;
    if (code && caretLine > item.startLine && blankHead(head)) {
      const before = widthOf(head);
      if (before < boundary) rest = shiftLine(`${" ".repeat(before)}${rest}`, -boundary, "", boundary);
    }
    // A line that goes on with the words and holds none of them before the caret closes the marks
    // at the end of the line above instead, before the blanks that end it, as GFM closes no mark
    // after a blank (a no-break space included), a code span after a space for the line break its
    // code reads there and the code's own columns past the item's content column: first on the
    // caret's line, three backticks or more would open fenced code. A shorter code span closes on
    // the caret's line, which keeps the line ending in its code.
    if (blankHead(head) && caretLine > 0 && !(code && !/^[ \t]*`{3}/.test(close))) {
      let kept = "";
      for (let at = 0, column = 0; code && at < head.length; at++) {
        const next = head[at] === "\t" ? column + 4 - (column % 4) : column + 1;
        if (next > boundary) kept += column >= boundary ? head[at] : " ".repeat(next - boundary);
        column = next;
      }
      lines[caretLine - 1] = code ? `${lines[caretLine - 1]} ${kept}${close}` : marksAtSplit(lines[caretLine - 1], "", cut).head;
      rest = marksAtSplit("", rest, cut).rest;
    } else if (!code && /^\s*$/.test(rest) && lastParagraphLine > caretLine) {
      // A line that holds no words after the caret, a no-break space at most, leaves its blanks on
      // the new item's marker line, inside a cut link's brackets (v32 O2), and the marks inside
      // that link open again where the words go on, on the next line: GFM opens no mark before a
      // blank or a line's end.
      const link = cut.findLastIndex((mark) => mark.link);
      head = marksAtSplit(head, "", cut).head;
      rest = `${cut.slice(0, link + 1).map((mark) => mark.open).join("")}${rest}`;
      opensLater = cut.slice(link + 1).map((mark) => mark.open).join("");
    } else ({ head, rest } = marksAtSplit(head, rest, cut));
  }
  const originalFirst = words === undefined ? caret : firstWordOf(reading, words);
  const taskLead = taskStateOf(reading.text, item.node) !== null
    ? /^(?:[-+*]|\d{1,9}[.)])[ \t]+\[[ xX]\][ \t]*/.exec(reading.text.slice(item.markerAt))?.[0]
    : undefined;
  const first = Math.max(originalFirst, taskLead === undefined ? originalFirst : item.markerAt + taskLead.length);
  const emptied = (words === undefined || words === item.node.children?.[0]) && offset <= first;
  const broken = emptied && thematicMarkerLine(head);
  const other = next === "-" ? "*" : "-";
  const prefix = broken && adjacentListUses(reading, item, other);
  const token = broken && !prefix ? other : next;
  if (prefix) {
    let outerPrefix = head.slice(0, item.markerIndex);
    const separated: string[] = [];
    const outers = reading.items.filter((outer) => outer.startLine === caretLine && outer.markerIndex < item.markerIndex).reverse();
    for (const outer of outers) {
      if (!thematicMarkerLine(outerPrefix)) break;
      const { lead, column } = newItemStart(originalLines, reading.items, outer);
      separated.unshift(`${lead}${" ".repeat(column)}${outerPrefix.slice(outer.markerIndex)}`);
      outerPrefix = outerPrefix.slice(0, outer.markerIndex);
    }
    head = [outerPrefix, ...separated].join("\n");
  } else if (broken) {
    head = `${head.slice(0, item.markerIndex)}${token}${head.slice(item.markerIndex + token.length)}`;
    for (const sibling of reading.items) {
      if (sibling.list !== item.list || sibling === item) continue;
      const line = lines[sibling.startLine];
      lines[sibling.startLine] = `${line.slice(0, sibling.markerIndex)}${token}${line.slice(sibling.markerIndex + sibling.token.length)}`;
    }
  }
  const isTask = taskStateOf(reading.text, item.node) !== null;
  const markerEnd = item.markerIndex + item.token.length;
  // Before the words of an item whose line holds no outer item's marker, the key writes the new
  // empty item above that line and the split item's own line keeps its bytes, only its number
  // counting on (v33 Words). Elsewhere the line keeps the outer markers and the new empty item
  // follows them. Either way that item is written: spaces, its marker, one space, a task's `[ ] `.
  const kept = emptied && !broken && caretLine === item.startLine && blankHead(originalLines[caretLine].slice(0, item.markerIndex));
  if (emptied && isTask) rest = lines[caretLine].slice(markerEnd).replace(/^[ \t]*/, "");
  if (kept) head = `${lead}${" ".repeat(column)}${item.token} ${isTask ? "[ ] " : ""}`;
  else if (emptied && isTask) head = `${head.slice(0, markerEnd)} [ ] `;
  else if (emptied && !prefix && caretLine === item.startLine && /^[ \t]+$/.test(head.slice(markerEnd))) head = `${head.slice(0, markerEnd)} `;
  const padding = Math.max(1, item.width - token.length);
  const box = !emptied && isTask ? "[ ] " : "";
  const restColumn = widthOf(lead) + column + token.length + padding;
  const blankWidth = (blanks: string) => widthOf(`${" ".repeat(restColumn)}${blanks}`) - restColumn;
  const opening = /^[ \t]*/.exec(rest)?.[0] ?? "";
  // Blanks after the caret that would make five columns of padding or more read as one column and
  // indented code, so they go. Before words, one space of them stays as the padding, the caret
  // before it, so a word typed there stays apart from those words; past a marker padded to four
  // columns even that space would open code, so the caret stands after the padding's first space
  // instead, the rest of the padding keeping a typed word apart.
  const opensCode = !kept && box === "" && padding + blankWidth(opening) >= 5;
  const wordsAfter = opensCode && rest.length > opening.length;
  const apart = wordsAfter && padding + 1 < 5 ? " " : "";
  const dropped = opensCode ? opening.length - apart.length : 0;
  if (opensCode) rest = `${apart}${rest.slice(opening.length)}`;
  const inPadding = wordsAfter && apart === "" ? padding - 1 : 0;
  // A directive start that opens the new item's words is escaped, as the server's writer
  // (`pmdoc/escape.go`) escapes one at a line's start, so Dispatch's parsers take the words (v32).
  if (!emptied) rest = rest.replace(/^([ \t]*)(?=:{2,}[A-Za-z])/, "$1\\");
  const caretOriginal = originalLines[caretLine];
  // A number that gains a digit takes as many padding spaces fewer, one kept, so that its content
  // column and every later line keep their bytes (fixture v43 P-digit, plan v128).
  const keptPadding = caretOriginal.slice(markerEnd, caretOriginal.length - rest.length);
  const paddingSpaces = /^ */.exec(keptPadding)?.[0].length ?? 0;
  const narrowed = paddingSpaces < 5 ? keptPadding.slice(Math.min(next.length - item.token.length, Math.max(0, paddingSpaces - 1))) : keptPadding;
  const start = kept
    ? `${caretOriginal.slice(0, item.markerIndex)}${next}${narrowed}`
    : `${lead}${" ".repeat(column)}${token}${" ".repeat(padding)}${box}`;
  const newMarkerEnd = widthOf(`${caretOriginal.slice(0, item.markerIndex)}${next}`);
  const keptContent = widthOf(`${start}${/^[ \t]*/.exec(rest)?.[0] ?? ""}`);
  const blanks = box === "" ? padding + blankWidth(/^[ \t]*/.exec(rest)?.[0] ?? "") : padding;
  const newColumn = kept
    ? (rest.trim() === "" || keptContent - newMarkerEnd >= 5 ? newMarkerEnd + 1 : keptContent) - widthOf(caretOriginal.slice(0, item.markerIndex)) + column
    : column + token.length + (rest.trim() === "" || blanks >= 5 ? 1 : blanks);
  const markerAt = kept ? item.markerIndex : lead.length + column;
  const moved = new Set<number>();
  // A later line of the words that the split leaves holding a lone list marker would read as an
  // empty item under the words above (difference (2)): its marker is escaped, so it stays words.
  const lone = new RegExp(`^((?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*)(?:[-+*]|\\d{1,9}[.)])[ \\t]*$`).exec(head);
  if (words !== undefined && !emptied && lone !== null && caretLine > lineOf(starts, firstWordOf(reading, words)))
    head = escapedAt(head, { column: lone[1].length, html: false }) ?? head;
  lines[caretLine] = head;
  // Lines that keep their column keep their bytes; a moved line is written by R2.
  if (!kept || newColumn !== column + item.width) {
    const padded = paddedLines(reading).lines;
    for (let line = caretLine + 1; line <= item.endLine; line++) lines[line] = editedLine(padded[line], ...lineBytes(line), edits);
    const placed = [...lines];
    moveLaterLines(lines, reading.literalLines, caretLine + 1, item.endLine, lead, column + item.width, newColumn, moved, true);
    for (const line of moved) lines[line] = movedLine(reading, originalLines, placed, lines[line], line);
  }
  if (opensLater !== "") {
    const content = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*`).exec(lines[caretLine + 1])?.[0].length ?? 0;
    lines[caretLine + 1] = `${lines[caretLine + 1].slice(0, content)}${opensLater}${lines[caretLine + 1].slice(content)}`;
  }
  const result = plainLinesOf(reading, {
    inserted: new Map([[caretLine, `${prefix ? `${lead}${" ".repeat(column)}${item.token} \n` : ""}${start}${rest}`]]),
    lines,
    moved,
    preserved: new Set(),
    removed: new Set(caretLine > item.startLine && blankHead(head) ? [caretLine] : []),
    separators: new Set(),
    taken: [],
  });
  const at = result.findIndex((line) => line.source === undefined) + Number(prefix);
  const leadRest = /^[ \t]*/.exec(rest)?.[0].length ?? 0;
  // After a task's new box a backtick run opens no fenced code, so the span keeps its delimiters.
  const span = box !== "" ? undefined : cut.length === 0
    ? codeSpanAt(words, offset + dropped + leadRest)
    : cut.length === 1 && cut[0].code ? codeSpanAt(words, offset, true) : undefined;
  const escapeRepair = (texts: readonly string[], opened: BlockOpened) => {
    const text = escapedAt(texts[opened.line], opened);
    return text === undefined ? undefined : texts.map((each, index) => (index === opened.line ? text : each));
  };
  // A blank after a new task's box is a word of its paragraph, no padding of its marker.
  const blankPadding = !emptied && box === "" && /^[ \t]+\S/.test(rest);
  const plain = blankPadding ? joinedCodeSpans(result, at, reading, words, offset, lead, newColumn) : result;
  let written = blankPadding ? plain.map((line) => line.text) : preserveCodeSpan(
    result.map((line) => line.text),
    at,
    start.length + leadRest,
    span,
    reading,
    starts,
    caretLine,
    result,
    cut.length === 0
  );
  const sources = plain.map((line) => line.source);
  if (written.length < plain.length) sources.splice(at + 1, plain.length - written.length);
  sources[at] = reading.sourceLines[caretLine];
  for (let line = at + 1; line < written.length; line++) {
    const source = sources[line];
    const originalLine = source === undefined ? -1 : reading.lineIn[source];
    if (originalLine <= caretLine || originalLine > lastParagraphLine || reading.literalLines.has(originalLine)) continue;
    const original = originalLines[originalLine];
    const quotes = LEAD.exec(original)?.[0] ?? "";
    const blanks = /^[ \t]*/.exec(original.slice(quotes.length))?.[0] ?? "";
    if (widthOf(original.slice(0, quotes.length + blanks.length)) - widthOf(quotes) >= column + item.width) continue;
    const rebased = atColumn(written[line], lead, newColumn);
    const trial = written.map((text, index) => index === line ? rebased : text);
    const opened = blockOpenedAt(trial, at, markerAt, { column: start.length + leadRest, line: at }, parse, isTask);
    if (opened?.line === line)
      written = readAsWords(trial, at, markerAt, { column: start.length + leadRest, line: at }, parse, escapeRepair, isTask);
  }
  if (words !== undefined)
    written = readAsWords(written, at, markerAt, { column: start.length + leadRest, line: at }, parse, escapeRepair, isTask);
  if (!emptied && words?.type === "paragraph") {
    const leftMarker = result.findIndex((line) => line.source === reading.sourceLines[item.startLine]);
    const leftFirstSource = lineOf(starts, first);
    const leftWords = result.findIndex((line) => line.source === reading.sourceLines[leftFirstSource]);
    if (leftMarker !== -1 && leftWords !== -1) {
      const leftCol = leftFirstSource === item.startLine ? first - starts[item.startLine] : undefined;
      written = readAsWords(written, leftMarker, item.markerIndex, { column: leftCol, line: leftWords }, parse, escapeRepair, isTask);
    }
  }
  // Table v45 (plan v254): where a task's words open on its box's line, GFM and the editor start
  // them right after the one blank that ends the box, so blanks after that one stay in the words
  // and the caret stands before them (T-task-start-spaces).
  const boxEnd = /^(?:[-+*]|\d{1,9}[.)])[ \t]+\[[ xX]\][ \t]/.exec(reading.text.slice(item.markerAt))?.[0].length;
  const wordsStart = boxEnd === undefined || lineOf(starts, first) !== item.startLine ? first : Math.min(first, item.markerAt + boxEnd);
  const keptBox = emptied && isTask
    ? wordsStart - (item.markerAt + item.token.length + (/^[ \t]*/.exec(reading.text.slice(item.markerAt + item.token.length))?.[0].length ?? 0))
    : 0;
  const text = written.join("\n");
  return {
    caret: pastOpeners(text, parse(text), written.slice(0, at).reduce((sum, line) => sum + line.length + 1, 0) + start.length - inPadding + keptBox),
    emptied,
    kept,
    ...(prefix || kept ? { made: { line: at - 1, marker: lead.length + column } } : {}),
    sources,
    text,
  };
}

/** A strong, emphasis or strikethrough mark of a paragraph: its kind, its opening and closing
 *  delimiters, and whether a split may drop it on a side with no spelling, where another mark over
 *  its characters still gives them its kind: a strong or emphasis inside one of its own kind at any
 *  depth (A″), a strikethrough right inside a strikethrough (A). */
interface WordMark {
  readonly type: string;
  readonly open: MarkRun;
  readonly close: MarkRun;
  readonly droppable: boolean;
}

function wordMarks(paragraph: MdNode): WordMark[] {
  const marks: WordMark[] = [];
  const visit = (node: MdNode, outer: readonly string[]) => {
    const children = node.children ?? [];
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (["strong", "emphasis", "delete"].includes(node.type) && children.length > 0 && start !== undefined && end !== undefined) {
      const first = children[0].position?.start.offset ?? start;
      const last = children[children.length - 1].position?.end?.offset ?? end;
      const droppable = node.type === "delete" ? outer.at(-1) === "delete" : outer.includes(node.type);
      marks.push({ close: { from: last, to: end, type: node.type }, droppable, open: { from: start, to: first, type: node.type }, type: node.type });
    }
    for (const child of children) visit(child, [...outer, node.type]);
  };
  visit(paragraph, []);
  return marks;
}

/** A mark whose delimiters a split chooses on one side (`chosenSpelling`): its index among the cut
 *  marks of `splitMarks`, or -1 for one that closes (left) or opens (right) in the delimiters that
 *  touch the cut, both of whose person's delimiters stand on that side. */
interface SpellingUnknown {
  readonly index: number;
  readonly mark: WordMark;
}

/** One side's delimiters (`chosenSpelling`): the split's own at the cut, closers on the left and
 *  openers on the right in `splitMarks`' order, and the person's that it changes on that side. */
interface SideSpelling {
  readonly blocks: readonly string[];
  readonly edits: readonly DelimiterEdit[];
}

/** Each character of `leaves` but a blank, and each atom but a hard break, with its leaf and the
 *  kinds of the marks over it, a mark nested in one of its own kind counted again: what R7 keeps of
 *  the words' marks across a split, the place of a blank at the cut aside. */
function characterMarks<T extends Leaf>(leaves: readonly T[]): { readonly each: string; readonly leaf: T; readonly marks: readonly string[] }[] {
  return leaves.flatMap((leaf) => {
    if (leaf.kind === "atom") return leaf.value === HARD_BREAK ? [] : [{ each: leaf.value, leaf, marks: leaf.marks }];
    return [...leaf.value].filter((character) => /\S/.test(character)).map((each) => ({ each, leaf, marks: leaf.marks }));
  });
}

/** `characterMarks` as one string, each character's kinds in a fixed order. */
function markedCharacters(leaves: readonly Leaf[]): string {
  return characterMarks(leaves).map(({ each, marks }) => `${each}\t${[...marks].sort().join(" ")}`).join("\n");
}

function* combinations<T>(list: readonly T[], size: number, from = 0): Generator<T[]> {
  if (size === 0) {
    yield [];
    return;
  }
  for (let at = from; at <= list.length - size; at++) for (const rest of combinations(list, size - 1, at + 1)) yield [list[at], ...rest];
}

/** Each text's and caret's spelling of its split (`markSpelling`), null where the split writes the
 *  marks as the person did. */
const spellings = new Map<string, ChosenSpelling | null>();

/** How the newline key's split at `caret` writes the strong, emphasis and strikethrough marks at
 *  its cut and which it drops (`chosenSpelling`), read once per text and caret: undefined where it
 *  writes them as the person did. */
function markSpelling(model: KeyModel, caret: number, parse: (text: string) => MdNode, build: (spelling: Spelling | undefined) => SplitText | undefined): ChosenSpelling | undefined {
  const key = `${model.reading.text}\u0000${caret}`;
  const known = spellings.get(key);
  if (known !== undefined) return known ?? undefined;
  const chosen = chosenSpelling(model, caret, parse, build);
  spellings.set(key, chosen ?? null);
  return chosen;
}

/** A newline key's result text and its caret, before the new item's words; undefined where the key
 *  writes none. */
interface SplitText {
  readonly text: string;
  readonly caret: number;
}

/** A split's spelling of the marks at its cut, and the marks it drops on each side, left and right. */
interface ChosenSpelling {
  readonly spelling: Spelling;
  readonly drops: readonly [readonly WordMark[], readonly WordMark[]];
}

/** The paragraphs on each side of a newline key's result's cut, `split` read as `tree`: the split
 *  item's last paragraph, the last that ends before the caret's line, and the new item's first,
 *  the first that starts on it or after. */
function sideParagraphs(split: SplitText, tree: MdNode): readonly [MdNode | undefined, MdNode | undefined] {
  const newLine = split.text.lastIndexOf("\n", split.caret - 1) + 1;
  const paragraphs: MdNode[] = [];
  const collect = (node: MdNode) => {
    if (node.type === "paragraph") paragraphs.push(node);
    for (const child of node.children ?? []) collect(child);
  };
  collect(tree);
  return [
    paragraphs.findLast((each) => (each.position?.end?.offset ?? Infinity) <= newLine),
    paragraphs.find((each) => (each.position?.start.offset ?? -1) >= newLine),
  ];
}

/** The leaves of the paragraphs on each side of a newline key's result's cut (`sideParagraphs`). */
function splitSides(split: SplitText, parse: (text: string) => MdNode): readonly [SourceLeaf[] | undefined, SourceLeaf[] | undefined] {
  const tree = parse(split.text);
  const definitions = definitionsOf(tree);
  const [left, right] = sideParagraphs(split, tree).map((node) => (node === undefined ? undefined : markdownLeaves(split.text, node.children ?? [], definitions)));
  return [left, right];
}

/** The spelling with which the split at `caret`, written by `build` (the split inside a line,
 *  `splitCandidate`, or at a line's end, `plainMoveWith`), keeps on each side every character's
 *  marks as GFM reads the person's text (`markedCharacters`, counted against `paragraphParts`), as
 *  R7 asks of the editor's Enter. On each side the choices are: the character, `*` or `_`, of each
 *  cut strong or emphasis and of each that closes (left) or opens (right) in the delimiters that
 *  touch the cut, its person's delimiters on that side included; backslashes before each run of
 *  literal `*`, `_` or `~` there, before a literal backtick string that opens the new item's words,
 *  and before the earlier literal string that one that ends the split item's words would close;
 *  and, only where no such spelling keeps every mark, the drop of strongs and emphases whose kind a
 *  mark over the same characters still gives them and of a strikethrough right inside a
 *  strikethrough (`WordMark.droppable`), each dropped mark then left off the characters it covers
 *  (rulings A and A″), so no character loses a kind of mark. Each choice is read back from the split's
 *  own text, the other side written as the person did, and the first with the fewest drops, then
 *  respellings, then escapes is taken, the innermost mark first among equals. A side with no such
 *  choice keeps the person's spelling. Undefined where both sides keep it; else the spelling with
 *  each side's dropped marks. */
function chosenSpelling(model: KeyModel, caret: number, parse: (text: string) => MdNode, build: (spelling: Spelling | undefined) => SplitText | undefined): ChosenSpelling | undefined {
  const { paragraph: words, reading } = model;
  if (words === undefined) return undefined;
  const { text } = reading;
  const quotes = reading.units.find((unit) => unit.node === words)?.quotes ?? 0;
  const { at, cut } = splitMarks(text, words, caret, quotes);
  const inline = markdownLeaves(text, words.children ?? [], reading.definitions);
  const { held, parts } = paragraphParts(model);
  if (!held[0] || !held[1]) return undefined;
  const runStart = completedBreakRun(inline, at, cut);
  const marks = wordMarks(words);
  const byStart = new Map(marks.map((mark) => [mark.open.from, mark]));
  const cutMarks = cut.map((mark) => (mark.code || mark.link ? undefined : byStart.get(mark.from)));
  const isCut = (mark: WordMark) => cutMarks.includes(mark);
  const texts: (readonly [number, number])[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "text" && node.position?.end?.offset !== undefined) texts.push([node.position.start.offset ?? 0, node.position.end.offset]);
    for (const child of node.children ?? []) visit(child);
  };
  visit(words);
  const literal = (offset: number) => {
    let slashes = 0;
    while (text[offset - 1 - slashes] === "\\") slashes++;
    return slashes % 2 === 0 && texts.some(([from, to]) => from <= offset && offset < to);
  };
  // The delimiters that touch the cut: on the left those before the closers the split writes, past
  // the blanks before the caret, or the line ending and the caret's line's quotes and indent where
  // no words stand before it there, or before the run of breaks the caret completes; on the right
  // those after the openers, past the blanks after the caret and past the line ending to the next
  // line's words where none stand after it.
  const paragraphStart = firstWordOf(reading, words);
  const paragraphEnd = words.position?.end?.offset ?? text.length;
  const prefix = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*`);
  const lineStart = text.lastIndexOf("\n", at - 1) + 1;
  let block = runStart !== -1 ? runStart
    : lineStart > paragraphStart && prefix.exec(text.slice(lineStart, at))?.[0].length === at - lineStart ? lineStart - 1 : at;
  while (block > paragraphStart && /\s/.test(text[block - 1])) block--;
  let resume = at;
  while (resume < paragraphEnd && /\s/.test(text[resume]))
    resume = text[resume] === "\n" ? resume + 1 + (prefix.exec(text.slice(resume + 1))?.[0].length ?? 0) : resume + 1;
  // A code span or a link innermost at the cut writes its own delimiters there, which join no run.
  const inner = cut.at(-1);
  const touching = inner === undefined || (!inner.code && !inner.link);
  const before = (chars: string) => {
    let from = block;
    while (touching && from > paragraphStart && chars.includes(text[from - 1])) from--;
    return from;
  };
  const after = (chars: string) => {
    let to = resume;
    while (touching && to < paragraphEnd && chars.includes(text[to])) to++;
    return to;
  };
  const literalRuns = (from: number, to: number) => {
    const runs: DelimiterEdit[] = [];
    for (let offset = from; offset < to; ) {
      let end = offset + 1;
      if (literal(offset)) {
        while (end < to && text[end] === text[offset] && literal(end)) end++;
        runs.push({ from: offset, insert: `\\${text[offset]}`.repeat(end - offset), to: end });
      }
      offset = end;
    }
    return runs;
  };
  // A backtick string that ends the split item's words can only close a code span, which a
  // backslash before it does not stop: the earlier literal string of its length opens it.
  const tickFrom = before("`");
  const closingTicks = tickFrom < block && literal(tickFrom)
    ? literalRuns(paragraphStart, tickFrom).filter((run) => text[run.from] === "`" && run.to - run.from === block - tickFrom && text[run.to] !== "`").slice(-1)
    : [];
  const leftFrom = before("*_~");
  const rightTo = after("*_~");
  const cutUnknowns: SpellingUnknown[] = cutMarks.flatMap((mark, index) => (mark === undefined ? [] : [{ index, mark }])).reverse();
  const sides: readonly { readonly escapes: readonly DelimiterEdit[]; readonly unknowns: readonly SpellingUnknown[] }[] = [
    {
      escapes: [...literalRuns(leftFrom, block), ...closingTicks],
      unknowns: [
        ...marks.filter((mark) => !isCut(mark) && leftFrom <= mark.close.from && mark.close.to <= block).reverse().map((mark) => ({ index: -1, mark })),
        ...cutUnknowns.filter(({ mark }) => runStart === -1 || mark.open.from < runStart),
      ],
    },
    {
      escapes: [...literalRuns(resume, rightTo), ...literalRuns(resume, after("`"))],
      unknowns: [
        ...marks.filter((mark) => !isCut(mark) && resume <= mark.open.from && mark.open.to <= rightTo).map((mark) => ({ index: -1, mark })),
        ...cutUnknowns,
      ],
    },
  ];
  if (sides.every(({ escapes, unknowns }) => escapes.length === 0 && unknowns.length === 0)) return undefined;
  const sideSpelling = (side: 0 | 1, drops: readonly SpellingUnknown[], respells: readonly SpellingUnknown[], escapes: readonly DelimiterEdit[]): SideSpelling => {
    const blocks = cut.map((mark) => (side === 0 ? mark.close : mark.open));
    const edits = [...escapes];
    for (const { index, mark } of [...drops, ...respells]) {
      const width = mark.open.to - mark.open.from;
      const written = drops.some((each) => each.mark === mark) ? "" : (text[mark.open.from] === "*" ? "_" : "*").repeat(width);
      if (index !== -1) blocks[index] = written;
      const own = index !== -1 ? [side === 0 ? mark.open : mark.close] : [mark.open, mark.close];
      for (const run of own) edits.push({ from: run.from, insert: written, to: run.to });
    }
    return { blocks, edits };
  };
  const spellingOf = (left: SideSpelling, right: SideSpelling): Spelling => ({
    closers: left.blocks,
    edits: [...left.edits, ...right.edits].sort((a, b) => a.from - b.from),
    openers: right.blocks,
  });
  const wanted = (side: 0 | 1, drops: readonly SpellingUnknown[]) => markedCharacters(parts[side].map((leaf) => {
    const kinds = [...leaf.marks];
    for (const { mark } of drops) {
      const at = kinds.lastIndexOf(mark.type);
      if (at !== -1 && mark.open.to <= leaf.start && leaf.end <= mark.close.from) kinds.splice(at, 1);
    }
    return { ...leaf, marks: kinds };
  }));
  // The marked characters of the split item's last paragraph and of the new item's first.
  const read = (split: SplitText | undefined) =>
    (split === undefined ? [undefined, undefined] : splitSides(split, parse)).map((leaves) => (leaves === undefined ? undefined : markedCharacters(leaves)));
  const asWritten = [sideSpelling(0, [], [], []), sideSpelling(1, [], [], [])] as const;
  const plainRead = read(build(undefined));
  const search = (side: 0 | 1) => {
    if (plainRead[side] === wanted(side, [])) return undefined;
    const { escapes, unknowns } = sides[side];
    const droppable = unknowns.filter(({ mark }) => mark.droppable);
    for (let dropCount = 0; dropCount <= droppable.length; dropCount++) {
      for (const drops of combinations(droppable, dropCount)) {
        const free = unknowns.filter((unknown) => unknown.mark.type !== "delete" && !drops.includes(unknown));
        for (let respellCount = 0; respellCount <= free.length; respellCount++) {
          for (const respells of combinations(free, respellCount)) {
            for (let escapeCount = 0; escapeCount <= escapes.length; escapeCount++) {
              for (const escaped of combinations(escapes, escapeCount)) {
                if (dropCount + respellCount + escapeCount === 0) continue;
                const choice = sideSpelling(side, drops, respells, escaped);
                if (read(build(side === 0 ? spellingOf(choice, asWritten[1]) : spellingOf(asWritten[0], choice)))[side] === wanted(side, drops)) return { choice, drops };
              }
            }
          }
        }
      }
    }
    return undefined;
  };
  const left = search(0);
  const right = search(1);
  if (left === undefined && right === undefined) return undefined;
  return {
    drops: [left?.drops.map(({ mark }) => mark) ?? [], right?.drops.map(({ mark }) => mark) ?? []],
    spelling: spellingOf(left?.choice ?? asWritten[0], right?.choice ?? asWritten[1]),
  };
}

/** R7: a caret at the start of an item's words that stands before a mark's opening delimiters
 *  stands after them, through every mark that opens there: strong, emphasis, strikethrough, a link
 *  written `[words](address)` and a full reference link. A code span, an autolink and a collapsed
 *  or shortcut reference are units, whose edge the caret keeps, and a blank before a mark is no
 *  delimiter. */
function pastOpeners(text: string, tree: MdNode, at: number): number {
  const opening = (node: MdNode): number | undefined => {
    const start = node.position?.start.offset;
    const inner = node.children?.[0]?.position?.start.offset;
    const mark = ["strong", "emphasis", "delete"].includes(node.type) || (node.type === "link" && text[start ?? -1] === "[") ||
      (node.type === "linkReference" && node.referenceType === "full");
    if (mark && start === at && inner !== undefined && inner > at) return inner;
    for (const child of node.children ?? []) {
      const found = opening(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  for (let next = opening(tree); next !== undefined; next = opening(tree)) at = next;
  return at;
}

/** The word typed at the newline key's caret in spec v87's read-back. */
const STAND_IN = "Qx";

/** Spec v90 R7 (plan v142 onward): the newline key also changes nothing where words typed at the
 *  caret it leaves would change a later block of its own result. `candidate` is that result as the
 *  model writes it and `caret` its caret; a stand-in word is typed there and both texts are read as
 *  the box reads them, judged from the blocks before the word is typed. Typed at the start of the
 *  outer item of a line of two markers, right before its inner marker, the word goes in as R7's
 *  typing rule writes it: in that outer item, with the inner marker on a line of its own at its
 *  column (`newItemStart`), a line that stands for the caret's source line, after a blank line
 *  inside the line's quotes where that inner item cannot interrupt the typed words' paragraph.
 *  The one block that may change is a paragraph already in the caret's item in `candidate`, on
 *  the caret's line or the item's first paragraph on the next line, that the typed words begin
 *  and join as one paragraph of the same item; the typed text's paragraph that holds the word is
 *  left out with it. Every other block but the items keeps its unit, kind, value and holding item
 *  exactly, by its source lines, so a paragraph outside that item swallowed into the typed one,
 *  or any block turned into a heading or code's words, refuses. */
function independentTyping(candidate: string, caret: number, word: string, parse: (text: string) => MdNode) {
  const caretLine = lineOf(lineStarts(candidate), caret);
  const lineEnd = candidate.indexOf("\n", caret);
  const markerNext = /^[ \t]*(?:[-+*]|\d{1,9}[.)])(?=[ \t]|$)/.test(candidate.slice(caret, lineEnd === -1 ? undefined : lineEnd));
  const items = markerNext ? listItemsOf(candidate, parse(candidate)) : [];
  const inner = items.find((each) => {
    const outer = items[each.parent];
    return outer !== undefined && outer.startLine === caretLine && each.startLine === caretLine &&
      outer.markerAt + outer.token.length <= caret && caret <= each.markerAt && candidate.slice(caret, each.markerAt).trim() === "";
  });
  const own = inner === undefined ? undefined : newItemStart(candidate.split("\n"), items, inner);
  // R7's typing rule puts that blank line in where micromark starts no item right under the typed
  // words' line: where nothing follows the inner marker on its line, or it is a number but a lone 1.
  const gap = inner !== undefined &&
    (/^[ \t]*$/.test(candidate.slice(inner.markerAt + inner.token.length, lineEnd === -1 ? undefined : lineEnd)) || NO_INTERRUPTING_NUMBER.test(inner.token));
  const text = inner === undefined || own === undefined
    ? `${candidate.slice(0, caret)}${word}${candidate.slice(caret)}`
    : `${candidate.slice(0, caret)}${word}\n${gap ? `${own.lead.trimEnd()}\n` : ""}${own.lead}${" ".repeat(own.column)}${candidate.slice(inner.markerAt)}`;
  return {
    text,
    sourceOf: (line: number) => own === undefined || line <= caretLine ? line : gap && line === caretLine + 1 ? undefined : line - 1 - Number(gap),
  };
}

export function independentTypingAt(candidate: string, caret: number, word: string, parse: (text: string) => MdNode): string {
  return independentTyping(candidate, caret, word, parse).text;
}

function typedWordRefusal(candidate: string, caret: number, parse: (text: string) => MdNode): ReadBackRefusal | undefined {
  const caretLine = lineOf(lineStarts(candidate), caret);
  const typed = independentTyping(candidate, caret, STAND_IN, parse);
  const read = (text: string, sourceOf: (line: number) => number | undefined) => {
    const box = boxTextOf(text, parse);
    const starts = lineStarts(box.text);
    const sources = box.sourceLines.map((line) => (line === undefined ? undefined : sourceOf(line)));
    const units = unitsOf(box.text, parse(box.text), sources);
    const linesOf = (unit: Unit) => [unit.node.position?.start.offset ?? 0, Math.max(0, (unit.node.position?.end?.offset ?? 0) - 1)]
      .map((offset) => sources[lineOf(starts, offset)]);
    return { linesOf, text: box.text, units };
  };
  const holding = ({ linesOf, units }: { readonly linesOf: (unit: Unit) => readonly (number | undefined)[]; readonly units: readonly Unit[] }) => units.find((unit) => {
    const [from, to] = linesOf(unit);
    return unit.kind === "paragraph" && from !== undefined && to !== undefined && from <= caretLine && caretLine <= to;
  });
  const kept = read(candidate, (line) => line);
  // The blank line the typing rule puts in has no source line.
  const after = read(typed.text, typed.sourceOf);
  const typedTasks = taskUnits(after.text, after.units);
  for (const task of taskUnits(kept.text, kept.units)) {
    if (task.kind !== "item" || task.checked === null) continue;
    const found = typedTasks.find((unit) => unit.id === task.id && unit.kind === "item");
    if (found === undefined || found.checked !== task.checked)
      return { actual: found === undefined ? null : readingOf(found, found.container), expected: readingOf(task, task.container), reason: "typed-word-changes-later-block", unit: task.id };
  }
  const caretItem = kept.units.filter((unit) => unit.kind === "item" && unit.line === caretLine).at(-1);
  const onLine = holding(kept);
  // On a line where no item starts, the caret stands in the paragraph that goes on over it.
  const standsIn = onLine !== undefined && (caretItem === undefined || onLine.container === caretItem.id)
    ? onLine
    : kept.units.find((unit) => unit.kind === "paragraph" && unit.node === caretItem?.node.children?.[0]);
  const holder = holding(after);
  const [holderFrom, holderTo] = holder === undefined ? [undefined, undefined] : after.linesOf(holder);
  const joined = standsIn !== undefined && holder !== undefined && holderFrom !== undefined && holderTo !== undefined &&
    holderFrom <= standsIn.line && standsIn.line <= holderTo && standsIn.container === holder.container;
  const blocks = (units: readonly Unit[], left: Unit | undefined) =>
    new Map(units.filter((unit) => unit.kind !== "item" && unit !== left).map((unit) => [unit.id, readingOf(unit, unit.container)]));
  const before = blocks(kept.units, joined ? standsIn : undefined);
  const now = blocks(after.units, holder);
  for (const [unit, expected] of before) {
    const actual = now.get(unit) ?? null;
    if (actual !== expected) return { actual, expected, reason: "typed-word-changes-later-block", unit };
  }
  for (const [unit, actual] of now) if (!before.has(unit)) return { actual, expected: null, reason: "typed-word-changes-later-block", unit };
  return undefined;
}

/** The newline key's split as the box's reader must read it (`splitCandidate`): a key with words
 *  after its caret on its line, whose plain move writes nothing. R7: every place before the item's
 *  words, a line start or inside its marker, is the start of its first paragraph, so the key
 *  splits there and the whole line goes to the new item. An item whose first block is a sublist
 *  that opens on its own marker line splits right before that sublist's marker where the caret
 *  stands in it (O3; plan v222), words on the line or not, and so does one whose first block is a
 *  footnote definition whose label line opens with such a sublist, right before that label.
 *  Undefined for any other key or place. */
function splitOf(
  model: KeyModel,
  move: PlainMove,
  parse: (text: string) => MdNode
): NewlineSplit | undefined {
  const { caret, reading, touched, wordless } = model;
  const item = reading.items[touched[0]];
  if (item === undefined || wordless !== undefined || move.moved.size > 0 || move.inserted.size > 0) return undefined;
  if (caret !== -1) {
    const { at, chosen } = wordsSpelling(model, item, parse);
    return splitCandidate(reading, item, at, parse, model.paragraph, chosen?.spelling);
  }
  const first = item.node.children?.[0];
  const sublist = first?.type === "footnoteDefinition" ? first.children?.[0] : first;
  const inner = first?.position?.start.offset;
  const starts = lineStarts(reading.text);
  if (sublist?.type !== "list" || inner === undefined || lineOf(starts, sublist.position?.start.offset ?? -1) !== item.startLine ||
    model.offset > inner || lineOf(starts, model.offset) !== item.startLine) return undefined;
  return splitCandidate(reading, item, inner, parse, undefined);
}

/** Where the newline key splits `item` inside its words at the caret (`splitOf`), and how that split
 *  writes the marks at its cut (`markSpelling`). */
function wordsSpelling(model: KeyModel, item: ListItem, parse: (text: string) => MdNode): { readonly at: number; readonly chosen: ChosenSpelling | undefined } {
  const at = Math.max(model.caret, model.paragraph?.position?.start.offset ?? model.caret);
  return { at, chosen: markSpelling(model, at, parse, (each) => splitCandidate(model.reading, item, at, parse, model.paragraph, each)) };
}

/** Where the newline key leaves the item it acts on empty (`newlineResult`): its line in the key's
 *  result, the offset of its marker in that line, and whether the key lifted it. */
interface LeftItem {
  readonly line: number;
  readonly marker: number;
  readonly lifted: boolean;
}

/** The newline key's own result, for every newline key that changes the text: the split as the
 *  box's reader must read it (`splitOf`), its caret before the new item's words; else the plain
 *  move, its caret past the inserted empty item's marker and box (`newItemEnd`), before a list item
 *  the key put on that line, or, on an empty item or a box-only line, at the end of that item's own
 *  line after its lift, its marker's removal or the new item put above its kept box. `left` is the
 *  item the key leaves empty: the split item, where the split takes all of its words off its
 *  marker line, or the lifted item; undefined after a split inside the words, the removal of a
 *  marker or a kept box. The empty item the key writes at the end of an item's words is none: it
 *  stands right under those words. */
function newlineResult(
  model: KeyModel,
  move: PlainMove,
  parse: (text: string) => MdNode,
  split = splitOf(model, move, parse)
): { readonly text: string; readonly caret: number; readonly left: LeftItem | undefined } | undefined {
  const { reading, touched, wordless } = model;
  const item = reading.items[touched[0]];
  if (split !== undefined) {
    const left = split.emptied ? {
      lifted: false, line: split.made?.line ?? lineOf(lineStarts(split.text), split.caret) - 1,
      marker: split.made?.marker ?? item.markerIndex,
    } : undefined;
    return { caret: split.caret, left, text: split.text };
  }
  if (item === undefined || (move.moved.size === 0 && move.inserted.size === 0)) return undefined;
  const result = plainLinesOf(reading, move);
  const source = reading.sourceLines[item.startLine];
  const at = wordless !== undefined ? result.findLastIndex((line) => line.source === undefined) : result.findLastIndex((line) => line.source === source);
  if (at === -1) return undefined;
  const lifted = wordless === undefined && move.separators.size === 0 && move.above !== true && move.splitEmpty !== true;
  const lineStart = result.slice(0, at).reduce((sum, line) => sum + line.text.length + 1, 0);
  const marker = result[at].text.length - indentOf(result[at].text).rest.length;
  return {
    caret: lineStart + (move.newItemEnd ?? result[at].text.length),
    left: lifted ? { lifted, line: at, marker } : undefined,
    text: result.map((line) => line.text).join("\n"),
  };
}

/** Whether `line` of the box reading follows indented code with nothing but lines blank in that
 *  code's quotes between, where Dispatch's readers can still hold that code open (spec v92, X4). */
function followsIndentedCode(reading: BoxReading, line: number): boolean {
  const starts = lineStarts(reading.text);
  const lines = reading.text.split("\n");
  return reading.units.some((unit) => {
    const start = unit.node.position?.start.offset ?? 0;
    if (unit.kind !== "code" || reading.text[start] === "`" || reading.text[start] === "~") return false;
    const last = lineOf(starts, Math.max(start, (unit.node.position?.end?.offset ?? start) - 1));
    return last < line &&
      lines.slice(last + 1, line).every((each) => indentOf(each).rest === "" && (LEAD.exec(each)?.[0].match(/>/g) ?? []).length === unit.quotes);
  });
}

/** Spec v92 R7: Dispatch's readers can hold indented code open past its last line, blank lines
 *  included, and then read an empty item that starts there as words, so the stored text would show
 *  its marker as a word. Only where the item that the newline key leaves empty follows indented
 *  code in the text before the key (`followsIndentedCode`) does the box's reader read the key's
 *  result back; the key changes nothing where no item starts at that item's marker there. After
 *  fenced code, any other block, or a quote or an item opened on a line between, the key acts
 *  without that read-back. */
function emptyItemRefusal(model: KeyModel, result: string, left: LeftItem, parse: (text: string) => MdNode): ReadBackRefusal | undefined {
  const { reading, touched } = model;
  const item = reading.items[touched[0]];
  if (!followsIndentedCode(reading, item.startLine)) return undefined;
  const box = boxTextOf(result, parse);
  const tree = parse(box.text);
  const line = box.lineIn[left.line];
  if (listItemsOf(box.text, tree).some((each) => each.startLine === line && each.markerIndex === left.marker)) return undefined;
  const at = lineStarts(box.text)[line] + left.marker;
  const holder = unitsOf(box.text, tree, box.sourceLines)
    .filter((unit) => (unit.node.position?.start.offset ?? 0) <= at && at < (unit.node.position?.end?.offset ?? 0))
    .at(-1);
  const unit = reading.units.find((each) => each.node === item.node);
  const container = left.lifted ? (reading.units.find((each) => each.node === reading.items[item.parent]?.node)?.container ?? null) : (unit?.container ?? null);
  return {
    actual: holder === undefined ? null : readingOf(holder, holder.container),
    expected: unit === undefined ? null : JSON.stringify(["item", left.lifted ? unit.words : "", container, unit.depth - Number(left.lifted), unit.quotes, unit.checked]),
    reason: "empty-item-read-as-words",
    unit: unit?.id ?? "",
  };
}

/** The box reading's lines with each marker's and quote's structural blanks written as R2 writes
 *  them on a moved line: they end at the next container token or the parsed block's content
 *  boundary, and only a padding tab, or the rest of a tab such a boundary cuts, becomes spaces of
 *  its width; whole content bytes and empty-item padding stay. Its items' markers are at their
 *  offsets in those lines. A line the move leaves where it was takes back its own bytes
 *  (`movedLine`). */
function paddedLines(reading: BoxReading): { readonly lines: string[]; readonly items: readonly ListItem[] } {
  const originalLines = reading.text.split("\n");
  const lines = [...originalLines];
  if (reading.containerPadding.size === 0) return { items: reading.items, lines };
  const edits = new Map<number, { readonly from: number; readonly delta: number }[]>();
  for (const [line, markers] of reading.containerPadding) {
    const original = originalLines[line];
    for (const { from, boundary } of [...markers].reverse()) {
      const blanks = /^[ \t]*/.exec(original.slice(from))?.[0] ?? "";
      const start = widthOf(original.slice(0, from));
      let end = 0;
      let column = start;
      while (end < blanks.length) {
        const next = column + (blanks[end] === "\t" ? 4 - column % 4 : 1);
        if (next > boundary) break;
        column = next;
        end++;
      }
      const padding = blanks.slice(0, end);
      const cut = end < blanks.length && column < boundary;
      if (!padding.includes("\t") && !cut) continue;
      const remaining = cut ? column + 4 - column % 4 - boundary : 0;
      const replaced = end + Number(cut);
      const spaces = boundary - start + remaining;
      lines[line] = `${lines[line].slice(0, from)}${" ".repeat(spaces)}${lines[line].slice(from + replaced)}`;
      const onLine = edits.get(line) ?? [];
      onLine.push({ delta: spaces - replaced, from });
      edits.set(line, onLine);
    }
  }
  const moveBy = (line: number, at: number) => at + (edits.get(line) ?? []).reduce((delta, edit) => delta + (edit.from < at ? edit.delta : 0), 0);
  const items = reading.items.map((item) => ({
    ...item,
    labels: item.labels.map(({ content, index }) => ({ content: moveBy(item.startLine, content), index: moveBy(item.startLine, index) })),
    markerIndex: moveBy(item.startLine, item.markerIndex),
  }));
  return { items, lines };
}

/** `moved` with its first line, where that is the line of list markers alone that a lift's split
 *  of a line of two markers leaves (`shift`, an unchanged start of `placed` that ends in a list
 *  marker), written with the bytes of `original` that stand at the same columns. */
function keptOuterMarkers(original: string, placed: string, moved: string): string {
  const cut = moved.indexOf("\n");
  const left = moved.slice(0, cut);
  if (cut <= 0 || !placed.startsWith(left) || !/(?:[-+*]|\d{1,9}[.)])$/.test(left)) return moved;
  const width = widthOf(left);
  let end = 0;
  while (end < original.length && widthOf(original.slice(0, end)) < width) end++;
  const kept = original.slice(0, end);
  return widthOf(kept) === width && kept.replace(/[ \t]/g, "") === left.replace(/[ \t]/g, "") ? `${kept}${moved.slice(cut)}` : moved;
}

/** Spec v84 and v86 R2, plan v136: the bytes of line `index`, which a key moved to `line` from
 *  `placed` (`paddedLines`). A line whose column, marker and words the key leaves as they were is
 *  not a moved line and keeps every byte, empty or not (an empty later sibling Shift+Tab puts
 *  under the lifted item at its own columns), and so does the line of list markers alone that a
 *  lift leaves where it splits a line of two markers (`shift`), up to its outer marker, a tab after
 *  a quote's `>` included (table v42 line 37, plan v245). On a line the key moves to a new place, a
 *  list marker that nothing follows, as an empty item's, gets one space after it, a tab replaced
 *  too, and so does a bare `[ ]` or `[x]` box that nothing follows, an empty task's, which the box
 *  reads as part of its marker; on an empty quote line outside the literal content of a code or
 *  HTML block, the whitespace after the last `>` is written as spaces of its width before the
 *  key. A line of code or HTML content keeps its bytes past its block's boundary. */
function movedLine(reading: BoxReading, originalLines: readonly string[], placed: readonly string[], moved: string, index: number): string {
  if (moved === placed[index]) return originalLines[index];
  if (reading.literalLines.has(index)) return moved;
  const line = keptOuterMarkers(originalLines[index], placed[index], moved);
  const empty = reading.items.find((item) => item.startLine === index && /^(?:[ \t]*|[ \t]+\[[ x]\])$/.test(originalLines[index].slice(item.markerIndex + item.token.length)));
  if (empty !== undefined) {
    // An empty marker that ends the line at its own column with its own bytes did not move, as
    // the inner marker of a line of empty items that O3 splits under a new item.
    const tail = originalLines[index].slice(empty.markerIndex);
    const last = line.slice(line.lastIndexOf("\n") + 1);
    if (last.endsWith(tail) && widthOf(last.slice(0, last.length - tail.length)) === widthOf(originalLines[index].slice(0, empty.markerIndex))) return line;
    const { token } = empty;
    const trimmed = line.trimEnd();
    // A new numbered sublist's first item is counted from 1, so its number may differ from the
    // token read before the key; R7's removal of an empty item's marker leaves no marker to follow.
    // A task whose box opens the next line keeps its marker bare: a blank after it makes the box
    // words.
    const endsInMarker = /^\d/.test(token) ? new RegExp(`\\d{1,9}\\${token.slice(-1)}$`).test(trimmed) : trimmed.endsWith(token);
    if (endsInMarker && typeof empty.node.checked === "boolean") return trimmed;
    return endsInMarker || /[ \t]\[[ x]\]$/.test(trimmed) ? `${trimmed} ` : line;
  }
  const original = originalLines[index];
  const { lead, rest } = indentOf(original);
  if (rest !== "" || !lead.includes(">") || !line.includes(">")) return line;
  const quote = original.lastIndexOf(">") + 1;
  return `${line.slice(0, line.lastIndexOf(">") + 1)}${" ".repeat(widthOf(original) - widthOf(original.slice(0, quote)))}`;
}

/** The line move of `plainMoveFor`, with or without the join of a sublist's first marker onto the
 *  newline key's new marker line (`join`), and for a split at a line's end with the marks at its
 *  cut written as `spelling` says (`markSpelling`). */
function plainMoveWith(
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  { onContinuation, reading, roots, touched, wordless, paragraph, offset }: KeyModel,
  parse: (text: string) => MdNode,
  join: boolean,
  spelling?: Spelling
): PlainMove {
  let joined = false;
  const { literalLines, kept } = reading;
  const edits = spelling?.edits ?? [];
  const sourceStarts = lineStarts(reading.text);
  const respelled = (text: string, line: number) => editedLine(text, sourceStarts[line], (sourceStarts[line + 1] ?? reading.text.length + 1) - 1, edits);
  const originalLines = reading.text.split("\n").map(respelled);
  const padded = paddedLines(reading);
  const { items } = padded;
  const lines = padded.lines.map(respelled);
  const placed = [...lines];
  // Ruling 6, narrowed: Dispatch's reading holds no earlier item of the list a key joins where it
  // starts no item at the marker of the item before, that item's line left with its markers alone
  // (a line that difference (2) names, which Dispatch reads as words).
  const fromOne = (before: ListItem) => {
    const source = reading.sourceLines[before.startLine];
    const own = reading.items.find((each) => each.node === before.node);
    if (source === undefined || own === undefined) return false;
    const raw = reading.raw.text.split("\n");
    raw[source] = raw[source].slice(0, own.markerIndex + own.token.length);
    const probe = raw.slice(0, source + 1).join("\n");
    return !listItemsOf(probe, parse(probe)).some((each) => each.startLine === source && each.markerIndex === own.markerIndex);
  };
  const moved = new Set<number>();
  const removed = new Set<number>();
  const separators = new Set<number>();
  const inserted = new Map<number, string>();
  const taken: TakenBlocks[] = [];
  let newItemEnd: number | undefined;
  let splitEmpty = false;
  let above = false;
  let closingFence: PlainMove["closingFence"];
  const adopted: number[] = [];
  let continued: { readonly column: number; readonly lead: string; readonly marker: number } | undefined;
  let closed: { readonly line: number; readonly text: string } | undefined;
  if (spec.key === "Tab") {
    const starts = lineStarts(placed.join("\n"));
    const paragraphEndLine = (item: ListItem) => {
      const last = item.node.children?.[(item.node.children?.length ?? 0) - 1];
      const start = last?.type === "paragraph" ? last.position?.start.offset : undefined;
      const end = last?.position?.end?.offset;
      return start === undefined || end === undefined || start >= end ? undefined : lineOf(starts, end);
    };
    for (const run of runsOf(items, roots)) {
      const head = items[run[0]];
      const target = items.findIndex((item) => item.list === head.list && item.index === head.index - 1);
      sink(lines, literalLines, items, target, run, moved, removed, (item) => !reading.ownItems.has(items.indexOf(item)), paragraphEndLine);
    }
  } else if (spec.key === "Shift-Tab") {
    const runs = runsOf(items, roots);
    const spans = runs.map((run) => ({
      from: items[run[0]].startLine,
      to: Math.max(...items.filter((item) => item.list === items[run[0]].list).map((item) => item.endLine)),
    }));
    for (const [index, run] of runs.entries()) {
      const elsewhere = new Set<number>();
      for (const [other, span] of spans.entries())
        if (other !== index) for (let line = span.from; line <= span.to; line++) elsewhere.add(line);
      const blocks = lift(lines, literalLines, items, run, moved, removed, fromOne, elsewhere);
      if (blocks !== undefined) taken.push(blocks);
      const last = items[run[run.length - 1]];
      for (const [at, item] of items.entries()) if (item.list === last.list && item.index > last.index) adopted.push(at);
    }
  } else if (touched.length > 0) {
    const index = touched[0];
    const item = items[index];
    const content = item.node.children ?? [];
    const original = kept.indexOf(index);
    const box = original === -1 ? undefined : places[original].box;
    const empty = content.length === 0 || (box !== undefined && content.length === 1);
    const last = item.index === (item.list.children ?? []).length - 1;
    const markerOnly = originalLines[item.startLine].slice(reading.items[index].markerIndex + item.token.length).trim() === "";
    const onMarkerLine = lineOf(lineStarts(reading.text), Math.max(0, offset)) === item.startLine;
    // An item whose words open on the line under its marker line has words (O3's first clause,
    // plan v218): `splitOf` splits it before them. Any other block, a sublist under a
    // difference-(2) item included, keeps the wordless split (plan v251).
    const holdsBlocks = markerOnly && content.length > 0 && content[0]?.type !== "paragraph" && onMarkerLine;
    if (holdsBlocks) {
      const { column, lead, token } = newItemStart(lines, items, item);
      const keptLine = `${lead}${" ".repeat(column)}${token} `;
      lines[item.startLine] = `${originalLines[item.startLine]}\n${keptLine}`;
      moved.add(item.startLine);
      newItemEnd = keptLine.length;
      splitEmpty = true;
      moveLaterLines(lines, literalLines, item.startLine + 1, item.endLine, lead, column + item.width, column + token.length + 1, moved);
    } else if (taskStateOf(reading.text, item.node) !== null && /^(?:[ \t]+\[[ xX\t]\][ \t]*)?$/.test(originalLines[item.startLine].slice(reading.items[index].markerIndex + item.token.length)) &&
      paragraph !== undefined && paragraph === content[0] && offset <= firstWordOf(reading, paragraph) &&
      (lineOf(lineStarts(reading.text), firstWordOf(reading, paragraph)) === item.startLine + 1 ||
        (lineOf(lineStarts(reading.text), firstWordOf(reading, paragraph)) === item.startLine + 2 &&
          originalLines[item.startLine].length === reading.items[index].markerIndex + item.token.length))) {
      // A task whose box ends its marker line and whose words open on the next line, or whose box
      // opens the line under its bare marker, its words on that line or alone on the one after,
      // with the caret before them: O3 writes a new unchecked empty task above it, as above a box
      // alone on its line, counts the kept item on and puts the caret before its first word. A
      // footnote label or an outer item that opens the marker line stays on the new task's line,
      // and the kept item goes at the new item's column, as for a box alone below. A bare kept
      // marker stays bare, its box line moving by the digit its number gains.
      const { column, lead, token } = newItemStart(lines, items, item);
      const marker = reading.items[index].markerIndex;
      const markerLine = originalLines[item.startLine];
      const kept = markerLine.length === marker + item.token.length
        ? { line: `${markerLine.slice(0, marker)}${token}`, shift: token.length - item.token.length }
        : countedOnBoxLine(markerLine, marker, item.token, token);
      const prefixed = item.labels.length > 0 || items.some((each) => each.startLine === item.startLine && each.markerIndex < item.markerIndex);
      const keptLine = prefixed ? `${lead}${" ".repeat(column)}${kept.line.slice(marker)}` : kept.line;
      lines[item.startLine] = prefixed
        ? `${originalLines[item.startLine].slice(0, marker)}${item.token} [ ] \n${keptLine}`
        : `${lead}${" ".repeat(column)}${item.token} [ ] \n${keptLine}`;
      moved.add(item.startLine);
      above = true;
      const next = item.startLine + 1;
      if (kept.shift !== 0) moveLaterLines(lines, literalLines, next, item.endLine, lead, column + item.width, column + item.width + kept.shift, moved);
      const wordLine = lineOf(lineStarts(reading.text), firstWordOf(reading, paragraph));
      let shifted = 0;
      for (let line = next; line <= wordLine; line++) if (moved.has(line)) shifted += lines[line].length - originalLines[line].length;
      newItemEnd = keptLine.length + 1 + firstWordOf(reading, paragraph) - lineStarts(reading.text)[next] + shifted;
    } else if (wordless !== undefined && !empty) {
      const { column, lead, token } = newItemStart(lines, items, item);
      const task = taskStateOf(reading.text, item.node) !== null;
      const opening = `${lead}${" ".repeat(column)}${token} ${task ? "[ ] " : ""}`;
      inserted.set(wordless, opening);
      newItemEnd = opening.length;
      moveLaterLines(lines, literalLines, wordless + 1, item.endLine, lead, column + item.width, column + token.length + 1, moved);
      // An empty task's literal box already keeps its item open; its gap protects later code.
      if (!task) {
        const quotes = (indentOf(originalLines[item.startLine]).lead.match(/>/g) ?? []).length;
        for (let line = wordless + 1; line <= item.endLine && !literalLines.has(line) && blankIn(lines[line], quotes); line++)
          if (lines.slice(line + 1, item.endLine + 1).some((each) => !blankIn(each, quotes))) removed.add(line);
      }
      // A first list item the new item takes that could not interrupt a paragraph (an empty one,
      // or a number other than a lone 1, as micromark reads one), after a blank line of the text,
      // goes, where `join` asks for it, on the new item's marker line (`- 2. `), and the caret
      // stays before it, in the new item; otherwise the new marker stands on a line of its own above
      // the moved sublist (`plainMoveFor`). In the join, each item of that sublist puts its marker
      // at the new item's content column and its own lines move with it, its lazy lines as far as
      // their blanks allow (table v40 line 54). A blank line that only the box's reading puts
      // before a marker line under words is none of the text's.
      let first = wordless + 1;
      while (first <= item.endLine && removed.has(first)) first++;
      const blankStood = Array.from({ length: first - wordless - 1 }, (_, at) => reading.sourceLines[wordless + 1 + at]).some((source) => source !== undefined);
      const nested = !join || !blankStood || literalLines.has(first) ? undefined : items.find((each) => each.startLine === first && each.parent === index);
      const markerOf = (line: string) => /^((?:[ \t]*>[ \t]?)*)([ \t]*)((?:[-+*]|\d{1,9}[.)]))([ \t]*)(.*)$/.exec(line);
      const marker = nested === undefined ? null : markerOf(placed[first]);
      const leadQuotes = (lead.match(/>/g) ?? []).length;
      if (nested !== undefined && marker !== null && (marker[1].match(/>/g) ?? []).length === leadQuotes &&
        (marker[5] === "" || NO_INTERRUPTING_NUMBER.test(marker[3]))) {
        for (const each of items.filter((other) => other.list === nested.list)) {
          const own = markerOf(placed[each.startLine]);
          if (own === null) continue;
          for (let line = each.startLine; line <= each.endLine; line++) lines[line] = placed[line];
          moveLaterLines(lines, literalLines, each.startLine, each.endLine, lead, widthOf(own[1] + own[2]) - widthOf(own[1]), column + token.length + 1, moved, true, true);
        }
        const [, , , nestedToken, padding, words] = markerOf(lines[first]) ?? marker;
        inserted.set(wordless, `${inserted.get(wordless) ?? ""}${nestedToken}${words === "" ? " " : `${padding}${words}`}`);
        removed.add(first);
        joined = true;
      }
      const words = paragraph;
      if (words?.type === "paragraph" && lineOf(lineStarts(reading.text), Math.max(0, (words.position?.end?.offset ?? 0) - 1)) > wordless) {
        continued = { column: column + token.length + 1, lead, marker: lead.length + column };
        // Each mark the caret stands in closes at the end of the caret's line and opens again at
        // the start of the line that goes on with the words (O2, R7's differences (5) and (6)).
        // Where that line holds none of them, only the marks' closing syntax, the line break is
        // the new item's words, a space inside a link's brackets on the new marker line (v32 O2).
        const { cut: asWritten } = splitMarks(reading.text, words, offset, reading.units.find((unit) => unit.node === words)?.quotes ?? 0);
        const cut = spelling === undefined ? asWritten : asWritten.map((mark, index) => ({ ...mark, close: spelling.closers[index], open: spelling.openers[index] }));
        const next = wordless + 1;
        if (cut.length > 0 && !cut.some((mark) => mark.code) && next <= item.endLine && !removed.has(next)) {
          const prefix = lines[next].length - indentOf(lines[next]).rest.length;
          const held = markdownLeaves(reading.text, words.children ?? [], reading.definitions).some((leaf) => leaf.end > offset &&
            (leaf.kind === "text" ? /[^ \t\r\n]/.test(leaf.source.slice(Math.max(0, offset - leaf.start))) : leaf.value !== HARD_BREAK));
          const split = marksAtSplit(lines[wordless], `${held ? "" : " "}${lines[next].slice(prefix)}`, cut);
          // The caret's line keeps its place and items: only its marks close.
          closed = { line: wordless, text: split.head };
          if (held) {
            lines[next] = `${lines[next].slice(0, prefix)}${split.rest}`;
            moved.add(next);
          } else {
            inserted.set(wordless, `${opening}${split.rest}`);
            removed.add(next);
            newItemEnd = opening.length + cut.slice(0, cut.findLastIndex((mark) => mark.link) + 1).map((mark) => mark.open).join("").length;
            continued = undefined;
          }
        }
      }
    } else if (box !== undefined && content.length > 1 && !onContinuation) {
      // R7's difference (3): a task's box alone on its marker line before later content of its
      // item, which GFM reads as words. The new item, an unchecked empty task at the same indent,
      // goes above it, as the editor's Enter in an empty task puts it, and the line keeps the box
      // the person wrote, a space after it where none stood so that typed words make the task, its
      // number counted on (`countedOnBoxLine`).
      // An outer item that starts on that line starts on the new item's line instead, so it holds
      // both.
      const { column, lead, token } = newItemStart(lines, items, item);
      const boxLine = originalLines[item.startLine];
      const marker = reading.items[index].markerIndex;
      const kept = countedOnBoxLine(boxLine.endsWith("]") ? `${boxLine} ` : boxLine, marker, item.token, token);
      lines[item.startLine] = items.some((each) => each.startLine === item.startLine && each.markerIndex < item.markerIndex)
        ? `${boxLine.slice(0, marker)}${item.token} [ ] \n${lead}${" ".repeat(column)}${kept.line.slice(marker)}`
        : `${lead}${" ".repeat(column)}${item.token} [ ] \n${kept.line}`;
      moved.add(item.startLine);
      above = true;
      if (kept.shift !== 0) moveLaterLines(lines, literalLines, item.startLine + 1, item.endLine, lead, column + item.width, column + item.width + kept.shift, moved);
    } else {
      if (onContinuation || !empty) return { inserted, lines: originalLines, moved, preserved: new Set(), removed, separators, taken };
      if (item.parent !== -1 && last) {
        lift(lines, literalLines, items, [index], moved, removed, fromOne);
        // An empty task stays unchecked, keeping the blanks after its box or taking one space where
        // none stood, so that typed words make the task (O5).
        if (box !== undefined) lines[item.startLine] = lines[item.startLine].replace(/\[[ x]\]([ \t]*)$/, (_, blanks: string) => `[ ]${blanks === "" ? " " : blanks}`);
      } else {
        // A first-level line keeps the quote around it, the blank after its last `>` written as
        // spaces of its width (R2), so typed words stand in the quote's content; in a footnote
        // definition it keeps the definition's columns too, or its label where that opens the line.
        const { lead } = indentOf(lines[item.startLine]);
        const prefix = lines[item.startLine].slice(0, item.markerIndex);
        lines[item.startLine] = item.parent !== -1 ? removedMarkerLine(lines, items, item)
          : item.labels.length > 0 ? prefix
          : `${lead.trimEnd()}${" ".repeat(widthOf(item.definition ? prefix : lead) - widthOf(lead.trimEnd()))}`;
        // Blank separators would otherwise become content of the preceding item's open fence.
        if (item.parent === -1) closingFence = fenceBeforeRemoval(reading, item);
        moved.add(item.startLine);
        separators.add(item.startLine);
      }
    }
  }
  // Plan v122 item 37: an item whose marker line holds no words, put directly under an item's
  // words, writes its first paragraph, or its first list item where that item could open a list
  // after a paragraph line (a bullet, or a number 1), on its marker line, as the editor writes it:
  // no marker can open an empty item right after a paragraph line. Any other first block gets no
  // join and no blank line: the lone marker stays under the words, and read-back decides.
  if (spec.key !== "Enter") {
    const starts = lineStarts(reading.text);
    const wordsEndAt = new Set(items.flatMap(({ node }) => {
      const words = node.children?.[0];
      return words?.type === "paragraph" ? [lineOf(starts, Math.max(0, (words.position?.end?.offset ?? 0) - 1))] : [];
    }));
    for (const root of [...roots, ...adopted]) {
      const item = items[root];
      const first = item.node.children?.[0];
      const at = first?.position?.start.offset ?? item.markerAt;
      const opensList = first?.type === "list" && /^(?:[-+*]|1[.)])/.test(reading.text.slice(at));
      if (first?.type !== "paragraph" && !opensList) continue;
      const blockLine = lineOf(starts, at);
      if (blockLine !== item.startLine + 1 || removed.has(blockLine) || !moved.has(blockLine) || !wordsEndAt.has(item.startLine - 1)) continue;
      const marker = /^((?:[ \t]*>[ \t]?)*[ \t]*(?:[-+*]|\d{1,9}[.)]))[ \t]*$/.exec(lines[item.startLine]);
      if (marker === null) continue;
      lines[item.startLine] = `${marker[1]} ${lines[blockLine].slice(indentOf(lines[blockLine]).lead.length).replace(/^[ \t]*/, "")}`;
      removed.add(blockLine);
    }
  }
  const preserved = new Set(spec.key === "Enter" ? [] : [...moved].filter((line) => !removed.has(line)));
  const final = lines.map((line, index) => (moved.has(index) ? movedLine(reading, originalLines, placed, line, index) : originalLines[index]));
  if (closed !== undefined) final[closed.line] = closed.text;
  // The paragraph's next line now opens the new item's words, where the reader can read a block
  // it opened in no paragraph: a list numbered from 2, a tag alone, or indented code four or more
  // columns past the new content column. That line goes at that column, and a backslash goes
  // before the character that opens the block (`blockOpenedAt`), so the new item holds the words.
  if (continued !== undefined) {
    const { column, lead, marker } = continued;
    const result = plainLinesOf(reading, { inserted, lines: final, moved, preserved, removed, separators, taken });
    const at = result.findIndex((line) => line.source === undefined);
    const read = readAsWords(result.map((line) => line.text), at, marker, { line: at + 1 }, parse, (texts, opened) => {
      const text = opened.code ? atColumn(texts[opened.line], lead, column) : escapedAt(texts[opened.line], opened);
      return text === undefined ? undefined : texts.map((each, index) => (index === opened.line ? text : each));
    });
    for (const [index, text] of read.entries()) {
      const source = result[index].source;
      if (source !== undefined && text !== result[index].text) final[reading.sourceLines.indexOf(source)] = text;
    }
  }
  const move: PlainMove = {
    above,
    closingFence,
    inserted,
    joined,
    lines: final,
    moved,
    newItemEnd,
    preserved,
    removed,
    separators,
    splitEmpty,
    taken,
  };
  return spec.key === "Enter" ? move : movedTabWordsKept(reading, move, parse);
}

/** The independent line move shared by refusal checking and the diagnostic plain-text seam. At
 *  the end of an item's words, where it can join a sublist's first marker onto the new marker
 *  line, the newline key writes the join where its form passes checks 1 to 4, and otherwise the
 *  own-line form, whose sublist lines the move gives the new item's content column less the split
 *  item's, or that form's refusal (table v38 line 54, plan v238). */
function plainMoveFor(
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  model: KeyModel,
  parse: (text: string) => MdNode
): PlainMove {
  const spelling = lineEndSpelling(places, spec, model, parse)?.spelling;
  const move = plainMoveWith(places, spec, model, parse, true, spelling);
  if (move.joined !== true) return move;
  try {
    if (newlineChoice(model, move, parse)?.form !== undefined) return move;
  } catch (error) {
    if (!String(error).startsWith("Error: unlisted newline intent")) throw error;
  }
  return plainMoveWith(places, spec, model, parse, false, spelling);
}

/** How the newline key's split at the end of a line of the item's words (`KeyModel.wordless`)
 *  writes the marks at its cut (`markSpelling`), each choice built as `plainMoveFor` builds the
 *  joined move; undefined for another key or place. */
function lineEndSpelling(
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  model: KeyModel,
  parse: (text: string) => MdNode
): ChosenSpelling | undefined {
  if (spec.key !== "Enter" || model.wordless === undefined) return undefined;
  return markSpelling(model, model.caret, parse, (each) => newlineResult(model, plainMoveWith(places, spec, model, parse, true, each), parse));
}

interface NewlineForm {
  readonly text: string;
  readonly caret: number;
  readonly sources: readonly (number | undefined)[];
  readonly oldLine: number;
  readonly madeLine: number | undefined;
  readonly markerLine: number | undefined;
  readonly oldMarker: number;
  readonly madeMarker: number;
  readonly left: LeftItem | undefined;
}

interface NewlineDecision {
  readonly operation: "O1" | "O2" | "O3" | "O5" | "O6" | "O7";
  readonly form: 1 | 2 | 3 | 4 | undefined;
  readonly result: NewlineForm;
  readonly structural: NewlineForm;
  readonly refusal?: ReadBackRefusal;
}

interface IntentView {
  readonly text: string;
  readonly units: readonly Unit[];
  readonly locations: ReadonlyMap<MdNode, string>;
  readonly lists: ReadonlyMap<MdNode, MdNode>;
  readonly definitions: ReadonlyMap<string, string>;
}

function taskUnits(text: string, units: readonly Unit[]): Unit[] {
  const omitted = new Set<MdNode>();
  const tasks = new Map<MdNode, boolean>();
  for (const unit of units) {
    if (unit.kind !== "item") continue;
    const at = unit.node.position?.start.offset ?? 0;
    const end = text.indexOf("\n", at);
    const line = text.slice(at, end === -1 ? undefined : end);
    const box = /^(?:[-+*]|\d{1,9}[.)])[ \t]+\[([ x])\][ \t]*$/.exec(line);
    if (box === null) continue;
    const first = unit.node.children?.[0];
    // Words that go on from the line under the box make the box GFM's own task box.
    if (first?.type === "paragraph" && (first.position?.end?.offset ?? Infinity) > at + line.length) continue;
    tasks.set(unit.node, box[1] === "x");
    if (first?.type === "paragraph") omitted.add(first);
  }
  return units.filter((unit) => !omitted.has(unit.node)).map((unit) =>
    tasks.has(unit.node) ? { ...unit, checked: tasks.get(unit.node)!, words: "" } : unit);
}

function intentView(form: NewlineForm, parse: (text: string) => MdNode, boxed: boolean): IntentView {
  const box = boxed ? boxTextOf(form.text, parse) : undefined;
  const text = box?.text ?? form.text;
  const lines = text.split("\n");
  const sources = lines.map((_, line) => {
    const at = box === undefined ? line : box.sourceLines[line];
    return at === undefined ? undefined : form.sources[at];
  });
  const starts = lineStarts(text);
  const tree = parse(text);
  const units = taskUnits(text, unitsOf(text, tree, sources));
  const lists = new Map<MdNode, MdNode>();
  const visit = (node: MdNode) => {
    for (const child of node.children ?? []) {
      if (node.type === "list") lists.set(child, node);
      visit(child);
    }
  };
  visit(tree);
  const locations = new Map(units.map((unit) => {
    const at = unit.node.position?.start.offset ?? 0;
    const line = lineOf(starts, at);
    const source = box === undefined ? line : box.sourceLines[line];
    return [unit.node, `${source}:${at - starts[line]}:${unitFamily(unit.kind)}`] as const;
  }));
  return { definitions: definitionsOf(tree), lists, locations, text, units };
}

/** The topmost line of the difference-(2) run that holds `item`, or that it stands right after:
 *  the first line of difference-(2) items that the walk up through its empty holders meets. That
 *  line stands directly under words, which end any run above it, so `"    - "` under `"    1. X"`
 *  in `"- A\n  - \n    1. X\n    - "` tops its own run and is not part of the run at `"  - "`. An
 *  item whose marker line holds more than markers and whose first block is no paragraph, as the
 *  outer item of `"  - 1."`, stands right after the run of the item just before it in its holder,
 *  so the walk goes on from that item, or from its holder where none is before it: the run that
 *  stands just before an affected item in its holder (table v42 line 37). */
function runBefore(reading: BoxReading, item: Pick<ListItem, "node">): number | undefined {
  const byNode = new Map(reading.units.map((unit) => [unit.node, unit]));
  const byId = new Map(reading.units.map((unit) => [unit.id, unit]));
  const markerOnly = (unit: Unit) => {
    const held = reading.items.find((each) => each.node === unit.node);
    return held !== undefined && (reading.ownLines.has(unit.line) ||
      reading.text.split("\n")[held.startLine].slice(held.markerIndex + held.token.length).trim() === "");
  };
  let unit = byNode.get(item.node);
  while (unit !== undefined) {
    if (unit.kind === "item") {
      if (!markerOnly(unit)) {
        const held = unit;
        if (reading.units.find((each) => each.container === held.id)?.kind === "paragraph") return undefined;
        const prior = unitBefore(reading, held);
        unit = prior?.kind === "item" ? prior : held.container === null ? undefined : byId.get(held.container);
        continue;
      }
      if (reading.ownLines.has(unit.line)) return unit.line;
    }
    unit = unit.container === null ? undefined : byId.get(unit.container);
  }
  return undefined;
}

/** The units the intent affects, in the box's reading before the key: the acted item, and for a
 *  split at the end of the words or inside them each block it holds after the split paragraph,
 *  each such block itself, which moves into the new item. */
function affectedUnits(model: KeyModel, operation: NewlineDecision["operation"]): Unit[] {
  const { reading } = model;
  const old = reading.units.find((unit) => unit.node === reading.items[model.touched[0]].node);
  if (old === undefined) return [];
  if (operation !== "O1" && operation !== "O2") return [old];
  const end = model.paragraph?.position?.end?.offset ?? Infinity;
  return [old, ...reading.units.filter((unit) => unit.container === old.id && (unit.node.position?.start.offset ?? 0) > end)];
}

/** The block just before `unit` in its holder, in the box's reading before the key. */
function unitBefore(reading: BoxReading, unit: Unit): Unit | undefined {
  const at = unit.node.position?.start.offset ?? 0;
  return reading.units.filter((each) => each.container === unit.container && (each.node.position?.start.offset ?? 0) < at).at(-1);
}

/** The source lines that check 2's prior-absorption clause protects from a form's blank line: an
 *  untouched difference-(2) line that Dispatch's reading before the key absorbed into the words of
 *  an affected unit or of the block just before one: an affected paragraph, or an item's own words,
 *  never a later paragraph of an item that stays where it is (the chain under `b` above the split
 *  at 45 of `seeds/tester/v37-line37-chains-numbered`). Check 2 keeps a line absorbed only with the
 *  same contiguous lines after it, from that block's first difference-(2) line to its end, so a
 *  block whose lines there `form` rewrites, moves apart or drops protects none; nor does one whose
 *  item Dispatch reads with another task state than the box, as a task's words over a lone `-`
 *  that it reads as their heading with no task (G-model-throws F3). */
function absorbedLines(model: KeyModel, operation: NewlineDecision["operation"], form: NewlineForm): Set<number> {
  const { reading } = model;
  const affected = affectedUnits(model, operation);
  const touching = new Set(affected.map((unit) => unit.id));
  for (const unit of affected) {
    const previous = unitBefore(reading, unit);
    if (previous !== undefined) touching.add(previous.id);
  }
  const { raw } = reading;
  const starts = lineStarts(raw.text);
  const original = raw.text.split("\n");
  const written = form.text.split("\n");
  const unchanged = (first: number, to: number) => {
    const at = form.sources.indexOf(first);
    for (let line = first; line <= to; line++)
      if (at < 0 || form.sources[at + line - first] !== line || written[at + line - first] !== original[line]) return false;
    return true;
  };
  const lines = new Set<number>();
  for (const block of raw.units) {
    if (block.kind !== "paragraph" && !block.kind.startsWith("heading-")) continue;
    const from = lineOf(starts, block.node.position?.start.offset ?? 0);
    const to = lineOf(starts, Math.max(0, (block.node.position?.end?.offset ?? 0) - 1));
    const rawOwner = raw.units.find((unit) => unit.id === block.container);
    const ownerIndex = raw.items.findIndex((each) => each.node === rawOwner?.node);
    const owner = ownerIndex === -1 ? undefined : reading.units.find((unit) => unit.node === reading.items[reading.kept[ownerIndex]]?.node);
    const own = reading.units.find((unit) => unit.kind === block.kind && unit.line === from);
    const ownerWords = owner !== undefined && touching.has(owner.id) && rawOwner?.node.children?.[0] === block.node;
    if (!ownerWords && (own === undefined || !touching.has(own.id))) continue;
    if (owner !== undefined && owner.checked !== rawOwner?.checked) continue;
    let first = from + 1;
    while (first <= to && !reading.ownLines.has(first)) first++;
    if (first > to || !unchanged(first, to)) continue;
    for (let line = first; line <= to; line++)
      if (reading.ownLines.has(line) && !affected.some((unit) => unit.kind === "item" && unit.line === line)) lines.add(line);
  }
  return lines;
}

/** The last source line of the difference-(2) run that `top` tops (line 13 of the intent table):
 *  each next line holds an empty item, on a line of its own, that an item of the line above holds,
 *  down to the first item with words; a later sibling is not part of it. `lines` are the box
 *  reading's lines. */
function runEnd(reading: BoxReading, lines: readonly string[], top: number): number {
  const on = (line: number) => reading.items.flatMap((item, index) => (item.startLine === line ? [index] : []));
  let line = reading.lineIn[top];
  let holders = on(line);
  for (let next = on(line + 1); next.length > 0; next = on(line + 1)) {
    const inner = reading.items[next[next.length - 1]];
    if (!holders.includes(reading.items[next[0]].parent) || lines[line + 1].slice(inner.markerIndex + inner.token.length).trim() !== "") break;
    line++;
    holders = next;
  }
  return reading.sourceLines[line] ?? top;
}

/** The topmost source lines, in source order, of the difference-(2) runs that are affected, that
 *  stand just before an affected item in its holder, or that hold a place: by the box's run
 *  (`runBefore`), or where Dispatch's paragraph or heading before the key (`spanOf`) takes in the
 *  run's topmost line and the place's line, above or below it (plan v214). That reading goes on
 *  through items with words that cannot interrupt it, as `2. C` under an empty `1.`, where the
 *  box's run stops. The places are the empty marker's line or O6 and O7's emptied line, each
 *  affected unit, the block just before each in its holder, and each one's holder as it stands
 *  before the key, so a lift's place is the holder its item leaves, not the one it enters (table
 *  v40 line 37, plan v243). A lift's destination, the holder of the item its lifted item goes
 *  beside, is no place, but the box's run that holds it holds the empty marker's new place. */
function relevantRuns(
  model: KeyModel,
  operation: NewlineDecision["operation"],
  spanOf: (line: number) => readonly [number, number] | undefined
): number[] {
  const { reading, touched } = model;
  const item = reading.items[touched[0]];
  const affected = affectedUnits(model, operation);
  const runs: (number | undefined)[] = [];
  // A split at the end of the words or inside them puts the new marker at the caret; every other
  // operation empties or removes the acted item's own marker line.
  const places: (number | undefined)[] = [operation === "O1" || operation === "O2"
    ? reading.sourceLines[lineOf(lineStarts(reading.text), model.offset)]
    : reading.sourceLines[item.startLine]];
  for (const unit of affected)
    places.push(unit.line, unitBefore(reading, unit)?.line, reading.units.find((each) => each.id === unit.container)?.line);
  for (const place of places) {
    const span = place === undefined ? undefined : spanOf(place);
    if (span !== undefined) runs.push(...[...reading.ownLines.keys()].filter((top) => span[0] <= top && top <= span[1]));
  }
  runs.push(runBefore(reading, item));
  const holder = reading.items[item.parent];
  if (holder !== undefined) runs.push(runBefore(reading, holder));
  if (operation === "O5") {
    const destination = reading.units.find((unit) => unit.id === reading.units.find((each) => each.node === holder?.node)?.container);
    if (destination !== undefined) runs.push(runBefore(reading, destination));
  }
  const container = reading.units.find((unit) => unit.node === item.node)?.container;
  const previous = reading.items.findLast((each) => each.endLine < item.startLine &&
    reading.units.find((unit) => unit.node === each.node)?.container === container);
  if (previous !== undefined) runs.push(runBefore(reading, previous));
  for (const moved of affected.slice(1)) if (moved.kind === "item") runs.push(runBefore(reading, moved));
  // A split at the first word of a later paragraph of the item moves that whole paragraph into the
  // new item, so the run just before it in the item stands just before an affected block, as the
  // chain above `b` at 45 of `seeds/tester/v37-line37-chains-numbered` does.
  const split = operation === "O1" || operation === "O2" ? model.paragraph : undefined;
  if (split !== undefined && split !== item.node.children?.[0] && model.offset <= firstWordOf(reading, split)) {
    const paragraph = reading.units.find((unit) => unit.node === split);
    const before = paragraph === undefined ? undefined : unitBefore(reading, paragraph);
    if (before?.kind === "item") runs.push(runBefore(reading, before));
  }
  return [...new Set(runs.filter((run): run is number => run !== undefined))].sort((a, b) => a - b);
}

/** Form 3's lines in `form`, in order: the mapped topmost line of each relevant run, and of each
 *  run whose top stands directly under a line that Dispatch's reading before the key took into the
 *  words of a run given a blank line here or of an affected unit, where the box reads that line as
 *  a block of its own and check 2 does not keep it absorbed, again for each run so added (plans
 *  v214 and v215). No run gets one whose top is the empty marker's line, whose blank line is form
 *  2's; or stands directly under that line as the first block of the marker's item, or under the
 *  marker line of any other empty item as its first block in the box's reading of the form, which
 *  a blank line would end before its blocks (table v41 line 37); or is a line that check 2 keeps
 *  absorbed. */
function formRunLines(
  model: KeyModel,
  operation: NewlineDecision["operation"],
  form: NewlineForm,
  parse: (text: string) => MdNode
): number[] {
  const { reading } = model;
  const item = reading.items[model.touched[0]];
  const emptied = operation === "O6" || operation === "O7" ? reading.sourceLines[item.startLine] : undefined;
  const old = reading.units.find((unit) => unit.node === item.node);
  const end = operation === "O1" || operation === "O2" ? model.paragraph?.position?.end?.offset ?? Infinity : -1;
  const firstBlock = ((operation === "O1" || operation === "O2") && model.wordless !== undefined) || operation === "O5"
    ? reading.units.find((unit) => unit.container === old?.id && (unit.node.position?.start.offset ?? 0) > end)
    : undefined;
  const absorbed = absorbedLines(model, operation, form);
  const starts = lineStarts(reading.raw.text);
  const spans = reading.raw.units.flatMap((unit) => unit.kind === "paragraph" || unit.kind.startsWith("heading-")
    ? [[lineOf(starts, unit.node.position?.start.offset ?? 0), lineOf(starts, Math.max(0, (unit.node.position?.end?.offset ?? 0) - 1))] as const]
    : []);
  const spanOf = (line: number) => spans.find(([from, to]) => from <= line && line <= to);
  const blanked = new Map<number, number>();
  const added: number[] = [];
  // A task's box holds the new item open past a blank line; only an empty marker line ends there.
  const boxed = form.markerLine !== undefined && /\[[ xX]\][ \t]*$/.test(form.text.split("\n")[form.markerLine]);
  // The form's lines that stand directly under the marker line of an item whose marker line holds
  // nothing past its marker, as the first block of that item, in the box's reading of the form.
  const formReading = boxReadingOf(form.text, parse);
  const formBoxLines = formReading.text.split("\n");
  const formBoxStarts = lineStarts(formReading.text);
  const underEmpty = new Set(formReading.items.flatMap((each) => {
    const first = each.node.children?.[0]?.position?.start.offset;
    const marker = formReading.sourceLines[each.startLine];
    const below = first === undefined ? undefined : formReading.sourceLines[lineOf(formBoxStarts, first)];
    const bare = formBoxLines[each.startLine].slice(each.markerIndex + each.token.length).trim() === "";
    return marker !== undefined && below === marker + 1 && bare ? [below] : [];
  }));
  const add = (run: number) => {
    if (blanked.has(run) || absorbed.has(run)) return;
    const line = form.sources.indexOf(run);
    const heldFirst = form.markerLine !== undefined && !boxed && line === form.markerLine + 1 && firstBlock?.kind === "item" && firstBlock.line === run;
    if (line < 0 || line === form.markerLine || run === emptied || heldFirst || underEmpty.has(line)) return;
    blanked.set(run, line);
    added.push(run);
  };
  // Line 37's chained rule: the line right above a run is one that the box reads in a block of its
  // own, starting after the run Dispatch took it into, also where that block starts on a line above
  // (plan v242: chain 3 under the paragraph at 54-67 that Dispatch took into item 48's heading).
  const boxStarts = lineStarts(reading.text);
  const ownBlockAt = (line: number, after: number) => reading.units.some((unit) => unit.line === line || (unit.kind !== "item" && unit.line > after &&
    unit.line < line && (reading.sourceLines[lineOf(boxStarts, Math.max(0, (unit.node.position?.end?.offset ?? 0) - 1))] ?? -1) >= line));
  const under = (line: number, after: number) => {
    const span = spanOf(line);
    for (let taken = after + 1; span !== undefined && taken <= span[1]; taken++)
      if (reading.ownLines.has(taken + 1) && !absorbed.has(taken) && ownBlockAt(taken, after)) add(taken + 1);
  };
  for (const run of relevantRuns(model, operation, spanOf)) add(run);
  // Table v42 line 37 (plans v233 and v245): for a lift, a line of list markers alone that the lift
  // leaves is a run too, wherever it stands, as rows F4 are for a run that stood before the key.
  if (operation === "O5") {
    const source = reading.sourceLines[item.startLine];
    const left = source === undefined ? -1 : form.sources.indexOf(source);
    const leftText = form.text.split("\n")[left] ?? "";
    if (left > 0 && left !== form.markerLine && /^(?:[ \t]*>[ \t]?)*[ \t]*(?:[-+*]|\d{1,9}[.)])(?:[ \t]+(?:[-+*]|\d{1,9}[.)]))*[ \t]*$/.test(leftText))
      add(source!);
  }
  for (const unit of affectedUnits(model, operation)) under(unit.line, unit.line);
  const boxLines = reading.text.split("\n");
  for (let next = 0; next < added.length; next++) {
    const last = runEnd(reading, boxLines, added[next]);
    for (let line = added[next]; line <= last; line++) under(line, last);
  }
  return [...blanked.values()].sort((a, b) => a - b);
}

function spacedForm(form: NewlineForm, blanks: readonly number[], parse: (text: string) => MdNode): NewlineForm {
  const before = form.text.split("\n");
  const at = new Set(blanks);
  const lines: string[] = [];
  const sources: (number | undefined)[] = [];
  const mapped: number[] = [];
  const starts = lineStarts(form.text);
  const caretLine = lineOf(starts, form.caret);
  let caret = form.caret;
  let tree: MdNode | undefined;
  // A lazy line goes on with a paragraph inside a quote without its `>`: the quote is open there.
  const quotesOpenOn = (line: number) => {
    tree ??= parse(form.text);
    let depth = 0;
    const visit = (node: MdNode) => {
      const from = node.position?.start.offset ?? 0;
      if (lineOf(starts, from) > line || lineOf(starts, Math.max(from, (node.position?.end?.offset ?? 0) - 1)) < line) return;
      depth += Number(node.type === "blockquote");
      for (const child of node.children ?? []) visit(child);
    };
    visit(tree);
    return depth;
  };
  for (const [line, text] of before.entries()) {
    if (at.has(line)) {
      // A quote opened after a list marker on the line above (`  - > - `) is open above too.
      const open = (above: string) => (/^(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])(?=[ \t]|$))[ \t]?)*/.exec(above)?.[0].match(/>/g) ?? []).length;
      const current = (LEAD.exec(text)?.[0].match(/>/g) ?? []).length;
      const written = line === 0 ? 0 : open(before[line - 1]);
      const previous = written < current && line > 0 ? Math.max(written, quotesOpenOn(line - 1)) : written;
      const quotes = Math.min(current, previous);
      const blank = quotes === 0 ? "" : `${indentOf(text).lead.split(">").slice(0, quotes).join(">")}>`;
      lines.push(blank);
      sources.push(undefined);
      if (line <= caretLine) caret += blank.length + 1;
    }
    mapped.push(lines.length);
    lines.push(text);
    sources.push(form.sources[line]);
  }
  return {
    ...form,
    caret,
    left: form.left === undefined ? undefined : { ...form.left, line: mapped[form.left.line] },
    madeLine: form.madeLine === undefined ? undefined : mapped[form.madeLine],
    markerLine: form.markerLine === undefined ? undefined : mapped[form.markerLine],
    oldLine: mapped[form.oldLine],
    sources,
    text: lines.join("\n"),
  };
}

function cutLeaves<T extends Leaf>(leaves: readonly T[], offset: number): [T[], T[]] {
  const left: T[] = [];
  const right: T[] = [];
  let size = 0;
  for (const leaf of leaves) {
    const length = leaf.kind === "atom" ? 1 : leaf.value.length;
    const count = Math.max(0, Math.min(length, offset - size));
    if (count > 0) left.push({ ...leaf, value: leaf.kind === "atom" ? leaf.value : leaf.value.slice(0, count) });
    if (count < length) right.push({ ...leaf, value: leaf.kind === "atom" ? leaf.value : leaf.value.slice(count) });
    size += length;
  }
  return [left, right];
}

/** Each code span's line endings read as spaces, as CommonMark reads its code (v33's check 1,
 *  plan v224). */
function codeAsRead<T extends Leaf>(leaves: readonly T[]): T[] {
  return leaves.map((leaf) => (leaf.marks.includes("code") ? { ...leaf, value: leaf.value.replace(/[\r\n]/g, " ") } : leaf));
}

/** The words of the split paragraph's two parts as the key's form must read them, their leaves,
 *  and whether each part holds a paragraph at all: a character other than the spaces and tabs
 *  CommonMark strips, or an atom. A split inside a code span keeps in its left part every character
 *  of the code before the caret as Dispatch reads it, the columns past the paragraph's content
 *  column on a line it goes on over included. A blank at the split goes outside a cut strong,
 *  emphasis or strikethrough mark and stays inside a link's brackets, outside the marks inside the
 *  innermost link, and a hard break before the caret keeps the links around it and no other mark
 *  (`marksAtSplit`). */
function paragraphParts(model: KeyModel): {
  readonly words: readonly [string, string];
  readonly parts: readonly [readonly SourceLeaf[], readonly SourceLeaf[]];
  readonly held: readonly [boolean, boolean];
} {
  const { paragraph, reading } = model;
  if (paragraph === undefined) return { held: [false, false], parts: [[], []], words: ["", ""] };
  const first = firstWordOf(reading, paragraph);
  // A task's paragraph that opens on the line under its box starts its first text at that line's
  // start, whose quotes and indent its words do not hold.
  const raw = markdownLeaves(reading.text, paragraph.children ?? [], reading.definitions).map((leaf, index) =>
    index === 0 && leaf.kind === "text" && leaf.start < first && first < leaf.end
      ? { ...leaf, source: leaf.source.slice(first - leaf.start), start: first }
      : leaf);
  const leaves = codeAsRead(raw);
  const quotes = reading.units.find((unit) => unit.node === paragraph)?.quotes ?? 0;
  const split = splitMarks(reading.text, paragraph, Math.max(first, model.caret), quotes);
  // `inlineOffset` reads every `>` that opens a line as a quote, but one past the paragraph's own
  // quotes that opens a lazy line is a word, which the leaf's value holds.
  const lazy = new RegExp(`(\\n(?:[ \\t]*>[ \\t]?){${quotes}}[ \\t]*)>`, "g");
  let offset = inlineOffset(leaves.map((leaf) => (leaf.kind === "text" && leaf.valueStart === 0 ? { ...leaf, source: leaf.source.replace(lazy, "$1\u0000") } : leaf)), split.at);
  const code = raw.findIndex((leaf) => leaf.valueStart > 0 && leaf.start + leaf.valueStart < split.at && split.at < leaf.end);
  if (code !== -1) {
    // A line the span goes on over loses only the containers' columns up to the paragraph's
    // content column; Dispatch keeps every column past it in the code.
    const item = reading.items[model.touched[0]];
    const content = widthOf(reading.text.slice(lineStarts(reading.text)[item.startLine], item.markerAt)) + item.width;
    const before = raw[code].source.slice(raw[code].valueStart, split.at - raw[code].start).split("\n");
    const line = before.length - 1;
    let stripped = 0;
    for (let column = 0; line > 0 && stripped < before[line].length && column < content && /[ \t>]/.test(before[line][stripped]); stripped++)
      column = before[line][stripped] === "\t" ? column + 4 - (column % 4) : column + 1;
    offset = inlineSize(raw.slice(0, code)) + raw[code].value.split("\n").slice(0, line).reduce((sum, each) => sum + each.length + 1, 0) +
      before[line].length - stripped;
  }
  const [left, right] = cutLeaves(leaves, offset);
  const words = (part: readonly Leaf[]) => part.some((leaf) => (leaf.kind === "atom" ? leaf.value !== HARD_BREAK : /[^ \t\r\n]/.test(leaf.value)));
  // A split at a line end before lines that go on with words takes the line break: those words
  // open the new item's content on the line under its marker line. A split at the start of a line
  // that goes on with the words takes the line break before it, which so stays in no link.
  if (reading.text[split.at] === "\n" && words(right) && right[0]?.kind === "text") right[0] = { ...right[0], value: right[0].value.replace(/^\n/, "") };
  const last = left.at(-1);
  const lineStart = reading.text.lastIndexOf("\n", split.at - 1) + 1;
  if (last?.kind === "text" && last.value.endsWith("\n") && new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}[ \\t]*$`).test(reading.text.slice(lineStart, split.at)))
    left[left.length - 1] = { ...last, value: last.value.slice(0, -1) };
  if (split.cut.length > 0) {
    for (let index = left.length - 1; index >= 0 && left[index].kind === "atom" && left[index].value === HARD_BREAK; index--) {
      const marks = left[index].marks;
      left[index] = { ...left[index], marks: marks.slice(0, marks.findLastIndex((mark) => mark.startsWith("link:")) + 1) };
    }
    for (const [part, edge] of [[left, "end"], [right, "start"]] as const) {
      const index = edge === "end" ? part.length - 1 : 0;
      const leaf = part[index];
      if (leaf === undefined || leaf.kind !== "text" || leaf.marks.includes("code")) continue;
      const kept = leaf.marks.slice(0, leaf.marks.findLastIndex((mark) => mark.startsWith("link:")) + 1);
      if (kept.length === leaf.marks.length) continue;
      const blank = (edge === "end" ? /\s+$/ : /^\s+/).exec(leaf.value)?.[0] ?? "";
      const marked = { ...leaf, value: edge === "end" ? leaf.value.slice(0, leaf.value.length - blank.length) : leaf.value.slice(blank.length) };
      const outside = { ...leaf, marks: kept, value: blank };
      part.splice(index, 1, ...(kept.length === 0 || blank === "" ? [marked] : edge === "end" ? [marked, outside] : [outside, marked]));
    }
  }
  // A link holds even a blank as words (v32 O2: the blank stays inside its brackets), and a part
  // holds a hard break as an atom: a final break keeps an empty link `[]()` after it, so it still
  // breaks a paragraph (`splitCandidate`).
  const holds = (part: readonly Leaf[]) => words(part) || part.some((leaf) => leaf.kind === "atom" || (leaf.value !== "" && leaf.marks.some((mark) => mark.startsWith("link:"))));
  return { held: [holds(left), holds(right)], parts: [left, right], words: [proseWords(serializeLeaves(left)), proseWords(serializeLeaves(right))] };
}

function alignIntent(model: KeyModel, form: NewlineForm, operation: NewlineDecision["operation"], parse: (text: string) => MdNode) {
  const { reading } = model;
  const before = taskUnits(reading.text, reading.units);
  const item = reading.items[model.touched[0]];
  const old = before.find((unit) => unit.node === item.node)!;
  const view = intentView(form, parse, true);
  const byLocation = new Map(view.units.map((unit) => [view.locations.get(unit.node), unit]));
  const oldAt = byLocation.get(`${form.oldLine}:${form.oldMarker}:item`);
  const madeAt = form.madeLine === undefined ? undefined : byLocation.get(`${form.madeLine}:${form.madeMarker}:item`);
  const consumed = operation === "O6" || operation === "O7";
  const ids = new Map<MdNode, string>();
  if (!consumed && oldAt !== undefined) ids.set(oldAt.node, old.id);
  if (madeAt !== undefined) ids.set(madeAt.node, "@new");
  const expected = new Map(before.filter((unit) => !consumed || unit !== old).map((unit) => [unit.id, unit]));
  const { held, words: parts } = paragraphParts(model);
  const paragraph = before.find((unit) => unit.node === model.paragraph);
  const splitting = operation === "O1" || operation === "O2";
  const extra: Unit[] = [];
  if (splitting && paragraph !== undefined) {
    const left = oldAt?.node.children?.filter((node) => node.type === "paragraph").findLast((node) => {
      const unit = view.units.find((unit) => unit.node === node);
      return unit?.line === paragraph.line;
    });
    const right = madeAt?.node.children?.[0];
    if (!held[0]) expected.delete(paragraph.id);
    else {
      expected.set(paragraph.id, { ...paragraph, words: parts[0] });
      if (left !== undefined) ids.set(left, paragraph.id);
    }
    if (held[1]) {
      const id = held[0] ? "@rest" : paragraph.id;
      extra.push({ ...paragraph, container: "@new", id, words: parts[1] });
      if (right?.type === "paragraph") ids.set(right, id);
    }
    if (item.node.children?.[0] === model.paragraph) expected.set(old.id, { ...old, words: parts[0] });
    const end = model.paragraph?.position?.end?.offset ?? Infinity;
    for (const unit of before) {
      if (unit.container === old.id && (unit.node.position?.start.offset ?? 0) > end)
        expected.set(unit.id, { ...unit, container: "@new" });
    }
  }
  if (operation === "O5") {
    const parent = before.find((unit) => unit.node === reading.items[item.parent]?.node);
    expected.set(old.id, { ...old, checked: old.checked === null ? null : false, container: parent?.container ?? null });
  }
  if (operation === "O1" || operation === "O2" || operation === "O3") {
    const firstMoved = before.find((unit) => expected.get(unit.id)?.container === "@new");
    const task = old.checked !== null;
    extra.unshift({
      ...old,
      checked: task ? false : null,
      id: "@new",
      words: splitting ? held[1] ? parts[1] : task && model.wordless !== undefined ? "" : (firstMoved?.kind === "paragraph" ? firstMoved.words : "") : "",
    });
  }
  const unmatched = before.filter((unit) => (!consumed || unit !== old) && ![...ids.values()].includes(unit.id));
  const groups = new Map<string, Unit[]>();
  for (const unit of unmatched) {
    const family = unitFamily(unit.kind);
    const key = `${unit.line}:${family}`;
    const group = groups.get(key) ?? [];
    group.push(unit);
    groups.set(key, group);
  }
  const actualGroups = new Map<string, Unit[]>();
  const joined = form.madeLine === undefined ? undefined : view.units.find((unit) =>
    unit.kind === "item" && unit !== madeAt && unit !== oldAt &&
    view.locations.get(unit.node)?.startsWith(`${form.madeLine}:`));
  const joinedBefore = joined === undefined ? undefined : reading.items.find((each) =>
    each.parent === model.touched[0] && !form.sources.includes(reading.sourceLines[each.startLine]));
  for (const unit of view.units) {
    if (ids.has(unit.node)) continue;
    const family = unitFamily(unit.kind);
    const onJoinedLine = joined !== undefined && joinedBefore !== undefined &&
      (unit === joined || (unit.node === joined.node.children?.[0] && view.locations.get(unit.node)?.startsWith(`${form.madeLine}:`)));
    const source = onJoinedLine ? reading.sourceLines[joinedBefore.startLine] : unit.line;
    const key = `${source}:${family}`;
    const group = actualGroups.get(key) ?? [];
    group.push(unit);
    actualGroups.set(key, group);
  }
  for (const [key, units] of actualGroups) {
    const originals = groups.get(key) ?? [];
    units.sort((a, b) => (b.node.position?.start.offset ?? 0) - (a.node.position?.start.offset ?? 0));
    originals.sort((a, b) => (b.node.position?.start.offset ?? 0) - (a.node.position?.start.offset ?? 0));
    for (const [index, unit] of units.entries()) ids.set(unit.node, originals[index]?.id ?? `@extra:${key}:${index}`);
  }
  const actual = view.units.map((unit) => {
    const holder = view.units.find((each) => each.id === unit.container);
    return { ...unit, container: holder === undefined ? null : ids.get(holder.node) ?? null, id: ids.get(unit.node)! };
  });
  const ordered: Unit[] = [];
  for (const unit of before) {
    if (operation === "O3" && unit === old) ordered.push(...extra);
    const kept = expected.get(unit.id);
    if (kept !== undefined) ordered.push(kept);
    if (splitting && unit === paragraph) ordered.push(...extra);
  }
  return { actual, before, expected: ordered, ids, old, view };
}

function holderAt(unit: Unit, current: IntentView): string | null | undefined {
  const holder = current.units.find((each) => each.id === unit.container);
  return holder === undefined ? null : current.locations.get(holder.node);
}

// Candidate-only normalization would also excuse newly swallowed lines; check 2 needs the original raw block.
function priorAbsorption(model: KeyModel, form: NewlineForm, view: IntentView, raw: IntentView, unit: Unit, other: Unit): Unit | undefined {
  const owner = unit.kind === "item" ? unit : view.units.find((each) => each.kind === "item" && each.id === unit.container);
  if (owner === undefined) return undefined;
  const rawOwner = raw.units.find((each) => each.kind === "item" && raw.locations.get(each.node) === view.locations.get(owner.node));
  if (rawOwner === undefined || owner.checked !== rawOwner.checked || owner.quotes !== rawOwner.quotes ||
    holderAt(owner, view) !== holderAt(rawOwner, raw)) return undefined;
  const block = other.kind === "item" ? other.node.children?.[0] : other.node;
  const kind = block?.type === "paragraph" ? "paragraph"
    : block?.type === "heading" && (unit === owner || owner.node.children?.[0] === unit.node) ? `heading-${block.depth ?? 0}` : undefined;
  if (block === undefined || kind === undefined) return undefined;
  const span = (node: MdNode, starts: readonly number[]) =>
    [lineOf(starts, node.position?.start.offset ?? 0), lineOf(starts, Math.max(0, (node.position?.end?.offset ?? 0) - 1))] as const;
  const starts = lineStarts(raw.text);
  const [from, to] = span(block, starts);
  // A task's words that open under its box line hold no own words before that line.
  let at = from > lineOf(starts, rawOwner.node.position?.start.offset ?? 0) ? from : from + 1;
  while (at <= to && !model.reading.ownLines.has(form.sources[at] ?? -1)) at++;
  const first = form.sources[at];
  if (at > to || first === undefined) return undefined;
  const before = model.reading.raw;
  const beforeStarts = lineStarts(before.text);
  const prior = before.units.find((each) => {
    if (each.kind !== kind) return false;
    const [start, end] = span(each.node, beforeStarts);
    return start < first && first <= end;
  });
  if (prior === undefined) return undefined;
  const [priorFrom, priorTo] = span(prior.node, beforeStarts);
  if (to - at !== priorTo - first) return undefined;
  for (let line = priorFrom + 1; line < first; line++) if (model.reading.ownLines.has(line)) return undefined;
  const lines = raw.text.split("\n");
  const original = before.text.split("\n");
  for (let line = at; line <= to; line++)
    if (form.sources[line] !== first + line - at || lines[line] !== original[first + line - at]) return undefined;
  const nextSource = priorTo + 1 < original.length ? priorTo + 1 : undefined;
  if ((to + 1 < lines.length) !== (priorTo + 1 < original.length) || form.sources[to + 1] !== nextSource) return undefined;
  const held = view.units.find((each) => each.kind === "item" && each.container === owner.id && view.locations.get(each.node)?.startsWith(`${at}:`));
  if (held === undefined) return undefined;
  const marker = Number(view.locations.get(held.node)!.split(":")[1]);
  const beforeIndex = model.reading.items.findIndex((each) => each.startLine === model.reading.lineIn[first] && each.markerIndex === marker);
  if (!model.reading.ownItems.has(beforeIndex)) return undefined;
  const beforeItem = model.reading.items[beforeIndex];
  const beforeHeld = model.reading.units.find((each) => each.node === beforeItem?.node);
  const beforeOwner = model.reading.units.find((each) => each.id === beforeHeld?.container);
  const beforeOwnerIndex = model.reading.items.findIndex((each) => each.node === beforeOwner?.node);
  const rawOwnerIndex = model.reading.kept.indexOf(beforeOwnerIndex);
  if (rawOwnerIndex === -1 || before.units.find((each) => each.id === prior.container)?.node !== before.items[rawOwnerIndex]?.node) return undefined;
  const leaves = codeAsRead(markdownLeaves(raw.text, block.children ?? [], raw.definitions));
  const [own] = cutLeaves(leaves, inlineOffset(leaves, starts[at]));
  return proseWords(serializeLeaves(own)) === unit.words ? held : undefined;
}

function formFailure(model: KeyModel, form: NewlineForm, operation: NewlineDecision["operation"], parse: (text: string) => MdNode) {
  const aligned = alignIntent(model, form, operation, parse);
  const { actual, before, expected, ids, old, view } = aligned;
  const fact = (unit: Unit, wanted: boolean) => {
    let token = unit.kind === "item"
      ? /^(?:[-+*]|\d{1,9}[.)])/.exec((wanted ? model.reading.text : view.text).slice(unit.node.position?.start.offset ?? 0))?.[0]
      : undefined;
    if (wanted && token !== undefined && /^\d/.test(token) &&
      ((unit.id === old.id && operation === "O3") || (unit.id === "@new" && operation !== "O3")))
      token = `${Number.parseInt(token, 10) + 1}${token.slice(-1)}`;
    // A lift joins the parent's list with that list's marker, as the plain form wrote it (ruling 6).
    if (wanted && unit.id === old.id && operation === "O5" && form.left !== undefined)
      token = /^(?:[-+*]|\d{1,9}[.)])/.exec(form.text.split("\n")[form.left.line]?.slice(form.left.marker) ?? "")?.[0];
    if (token !== undefined && !/^\d/.test(token)) token = "bullet";
    return JSON.stringify([unit.id, unit.kind, unit.words, unit.container, unit.quotes, unit.checked, token]);
  };
  const mismatch = expected.find((unit, index) => actual[index] === undefined || fact(unit, true) !== fact(actual[index], false));
  if (mismatch !== undefined || actual.length !== expected.length) {
    const unit = mismatch ?? actual[expected.length];
    const other = actual.find((each) => each.id === unit.id);
    return {
      failure: {
        actual: other === undefined ? null : readingOf(other, other.container),
        expected: mismatch === undefined ? null : readingOf(unit, unit.container),
        reason: "moved-item-not-preserved" as const,
        unit: unit.id,
      },
      frame: false,
    };
  }
  if (operation === "O6" || operation === "O7") {
    // Removing the only item of a list can join the lists before and after it into one, which
    // takes the later list out of the place CommonMark gave it (X1).
    const listOf = new Map(model.reading.items.map((item) => [item.node, item.list]));
    const was = new Map(before.flatMap((unit) => {
      const list = listOf.get(unit.node);
      return list === undefined ? [] : [[unit.id, list] as const];
    }));
    const items = actual.filter((unit) => unit.kind === "item");
    for (const [index, unit] of items.entries()) {
      const joined = items.slice(0, index).some((other) => view.lists.get(other.node) === view.lists.get(unit.node) && was.get(other.id) !== was.get(unit.id));
      if (joined) return {
        failure: { actual: readingOf(unit, unit.container), expected: null, reason: "outside-block-changed" as const, unit: unit.id },
        frame: true,
      };
    }
  }
  if (operation === "O1" || operation === "O2" || operation === "O3") {
    const originalLists = new Map(model.reading.items.map((item) => [item.node, item.list]));
    const splitList = originalLists.get(old.node)!;
    const expectedList = new Map<string, MdNode>();
    const wanted = new Map<MdNode, string[]>();
    const found = new Map<MdNode, string[]>();
    for (const unit of expected) {
      if (unit.kind !== "item") continue;
      const list = unit.id === "@new" ? splitList : originalLists.get(unit.node)!;
      expectedList.set(unit.id, list);
      const members = wanted.get(list) ?? [];
      members.push(unit.id);
      wanted.set(list, members);
    }
    for (const unit of actual) {
      if (unit.kind !== "item") continue;
      const list = view.lists.get(unit.node)!;
      const members = found.get(list) ?? [];
      members.push(unit.id);
      found.set(list, members);
    }
    for (const unit of actual) {
      if (unit.kind !== "item") continue;
      const list = expectedList.get(unit.id)!;
      const expectedMembers = JSON.stringify(["list", ...wanted.get(list)!]);
      const actualMembers = JSON.stringify(["list", ...found.get(view.lists.get(unit.node)!)!]);
      if (actualMembers !== expectedMembers) return {
        failure: { actual: actualMembers, expected: expectedMembers, reason: "moved-item-not-preserved" as const, unit: unit.id },
        frame: false,
      };
    }
  }
  const raw = intentView(form, parse, false);
  const rawAt = new Map(raw.units.map((unit) => [raw.locations.get(unit.node), unit]));
  const affected = new Set<string>([old.id, "@new"]);
  for (const unit of actual) {
    const original = before.find((each) => each.id === unit.id);
    if (original === undefined || original.container !== unit.container || original.words !== unit.words) affected.add(unit.id);
  }
  const required = new Set(view.units.filter((unit) => affected.has(ids.get(unit.node)!)));
  const blocksBefore = new Set<Unit>();
  for (const item of [...required].filter((unit) => unit.kind === "item")) {
    const siblings = view.units.filter((unit) => unit.container === item.container && unit !== item &&
      (unit.node.position?.start.offset ?? 0) < (item.node.position?.start.offset ?? 0));
    const previous = siblings.at(-1);
    if (previous !== undefined && !required.has(previous)) blocksBefore.add(previous);
    if (previous !== undefined) required.add(previous);
  }
  if (operation === "O6" || operation === "O7") {
    // Check 2 also names the block just before the removed item, which has no unit in the form.
    const at = old.node.position?.start.offset ?? 0;
    const previous = before.filter((unit) => unit.container === old.container && (unit.node.position?.start.offset ?? 0) < at).at(-1);
    const kept = previous === undefined ? undefined : view.units.find((unit) => ids.get(unit.node) === previous.id);
    if (kept !== undefined) required.add(kept);
  }
  const absorbing = new Set<Unit>();
  const supplied = new Set<Unit>();
  // An unrelated ancestor's absorption cannot license a required item.
  for (const unit of required) {
    const other = rawAt.get(view.locations.get(unit.node));
    if (other !== undefined && (unit.kind === other.kind || (unit.kind === "paragraph" && other.kind.startsWith("heading-"))) &&
      unit.words !== other.words && unit.checked === other.checked &&
      unit.quotes === other.quotes && holderAt(unit, view) === holderAt(other, raw)) {
      const held = priorAbsorption(model, form, view, raw, unit, other);
      if (held !== undefined) {
        absorbing.add(unit);
        supplied.add(held);
      }
    }
  }
  // v33's check 2 (plan v224): a moved difference-(2) line that Dispatch reads as the heading
  // underline under the new empty task's box may stay so, the task's state uncompared, where
  // before the key Dispatch read the split item's words with that same underline as a heading
  // with no task.
  const made = view.units.find((unit) => ids.get(unit.node) === "@new");
  const heading = made === undefined ? undefined : rawAt.get(view.locations.get(made.node))?.node.children?.[0];
  if (operation === "O1" && made?.checked === false && heading?.type === "heading") {
    const underline = form.sources[lineOf(lineStarts(raw.text), Math.max(0, (heading.position?.end?.offset ?? 0) - 1))];
    const prior = model.reading.raw;
    const priorStarts = lineStarts(prior.text);
    const underlined = prior.units.some((unit) => unit.kind.startsWith("heading-") &&
      lineOf(priorStarts, Math.max(0, (unit.node.position?.end?.offset ?? 0) - 1)) === underline &&
      prior.units.some((each) => each.id === unit.container && each.kind === "item" && each.line === old.line && each.checked === null));
    if (underlined) for (const unit of required) if (unit.kind === "item" && unit.line === underline) supplied.add(unit);
  }
  const originalLines = model.reading.raw.text.split("\n");
  const original: NewlineForm = {
    ...form,
    sources: originalLines.map((_, line) => line),
    text: model.reading.raw.text,
  };
  const beforeRaw = intentView(original, parse, false);
  const beforeBox = intentView(original, parse, true);
  const beforeBoxAt = new Map(beforeBox.units.map((unit) => [beforeBox.locations.get(unit.node), unit]));
  const beforeRawAt = new Map(beforeRaw.units.map((unit) => [beforeRaw.locations.get(unit.node), unit]));
  // Table v36 line 27 (plan v233): check 2 skips a block just before an affected item that
  // Dispatch read otherwise than the box before the key, because its reader held indented code
  // open at the block's place (X4's cause), where Dispatch reads that block's line after the key
  // exactly as before; every affected item is still compared.
  const readingOn = (current: IntentView, line: number | undefined) => line === undefined ? [] : current.units.flatMap((each) => {
    const [at, ...place] = current.locations.get(each.node)?.split(":") ?? [];
    return Number(at) === line ? [JSON.stringify([place, each.kind, each.words, each.quotes, each.checked])] : [];
  });
  const heldOpenBefore = (unit: Unit) => {
    const [at, ...place] = view.locations.get(unit.node)?.split(":") ?? [];
    const source = form.sources[Number(at)];
    const prior = before.find((each) => each.id === ids.get(unit.node));
    if (source === undefined || prior === undefined) return false;
    const boxBefore = beforeBoxAt.get([source, ...place].join(":"));
    const dispatchBefore = beforeRawAt.get([source, ...place].join(":"));
    return boxBefore !== undefined && (dispatchBefore?.kind !== boxBefore.kind || dispatchBefore.words !== boxBefore.words) &&
      followsIndentedCode(model.reading, lineOf(lineStarts(model.reading.text), prior.node.position?.start.offset ?? 0)) &&
      JSON.stringify(readingOn(raw, Number(at))) === JSON.stringify(readingOn(beforeRaw, source));
  };
  // Check 3's bound holds for a unit that check 2 names: one that Dispatch read before the key
  // otherwise than the box, as words that difference (2) took into another block, is outside it.
  // A block just before an affected item is skipped only for held-open code (table v39 line 27).
  const readAlike = new Set<string>();
  for (const unit of beforeRaw.units) {
    const own = beforeBoxAt.get(beforeRaw.locations.get(unit.node));
    if (own !== undefined && own.kind === unit.kind && own.words === unit.words) readAlike.add(own.id);
  }
  for (const unit of required) {
    const other = rawAt.get(view.locations.get(unit.node));
    if (absorbing.has(unit)) continue;
    const id = ids.get(unit.node)!;
    if (blocksBefore.has(unit) && heldOpenBefore(unit)) continue;
    if (unit.kind !== "item" && !blocksBefore.has(unit) && before.some((each) => each.id === id) && !readAlike.has(id)) continue;
    if (other === undefined && supplied.has(unit) && unit.kind === "item" && ids.get(unit.node) !== old.id &&
      ids.get(unit.node) !== "@new") {
      const original = before.find((each) => each.id === ids.get(unit.node));
      const intended = actual.find((each) => each.node === unit.node);
      if (original !== undefined && intended !== undefined && original.container !== intended.container) continue;
    }
    if (other === undefined || unit.kind !== other.kind || unit.words !== other.words ||
      unit.checked !== other.checked || unit.quotes !== other.quotes || holderAt(unit, view) !== holderAt(other, raw)) {
      return {
        failure: {
          actual: other === undefined ? null : readingOf(other, holderAt(other, raw) ?? null),
          expected: readingOf(unit, holderAt(unit, view) ?? null),
          reason: "moved-item-not-preserved" as const,
          unit: ids.get(unit.node)!,
        },
        frame: false,
      };
    }
  }
  for (const unit of beforeRaw.units) {
    const own = beforeBoxAt.get(beforeRaw.locations.get(unit.node));
    if (own === undefined) continue;
    const prior = before.find((each) => each.id === own.id);
    if (prior === undefined || affected.has(prior.id)) continue;
    // Check 3: a difference-(2) item that is not affected, and what it holds, needs no equality,
    // but no item that Dispatch read may be lost there either.
    let ancestor = prior;
    let unrelated = prior.kind === "item" && model.reading.ownLines.has(prior.line);
    while (ancestor.container !== null) {
      const holder = before.find((each) => each.id === ancestor.container);
      if (holder === undefined) break;
      if (model.reading.ownLines.has(holder.line) && !affected.has(holder.id)) unrelated = true;
      ancestor = holder;
    }
    if (unrelated && unit.kind !== "item") continue;
    const after = actual.find((each) => each.id === prior.id);
    const target = after === undefined ? undefined : view.units.find((each) => ids.get(each.node) === after.id);
    const rawAfter = target === undefined ? undefined : rawAt.get(view.locations.get(target.node));
    const agreed = !unrelated && unit.kind === own.kind && unit.words === own.words && unit.checked === own.checked;
    if ((unit.kind === "item" && rawAfter === undefined) || (agreed && (rawAfter === undefined || rawAfter.kind !== unit.kind || rawAfter.words !== unit.words))) {
      return {
        failure: {
          actual: rawAfter === undefined ? null : readingOf(rawAfter, rawAfter.container),
          expected: readingOf(unit, unit.container),
          reason: "outside-block-changed" as const,
          unit: unit.id,
        },
        frame: true,
      };
    }
  }
  return undefined;
}

function newlineKeyForm(model: KeyModel, structural: NewlineForm): NewlineForm {
  const { reading, wordless } = model;
  if (wordless === undefined || structural.madeLine === undefined) return structural;
  const item = reading.items[model.touched[0]];
  const original = reading.text.split("\n");
  const quotes = (indentOf(original[item.startLine]).lead.match(/>/g) ?? []).length;
  const gap: { text: string; source: number | undefined }[] = [];
  let line = wordless + 1;
  for (; line <= item.endLine && !reading.literalLines.has(line) && blankIn(original[line], quotes); line++) {
    const source = reading.sourceLines[line];
    if (source !== undefined) gap.push({ source: structural.sources.includes(source) ? undefined : source, text: original[line] });
  }
  if (gap.length === 0 || line > item.endLine) return structural;
  const at = structural.madeLine;
  const lines = structural.text.split("\n");
  const count = gap.length;
  const length = gap.reduce((length, line) => length + line.text.length + 1, 0);
  return {
    ...structural,
    caret: structural.caret + length,
    left: structural.left === undefined ? undefined : { ...structural.left, line: structural.left.line + Number(structural.left.line >= at) * count },
    madeLine: at + count,
    markerLine: structural.markerLine === undefined ? undefined : structural.markerLine + Number(structural.markerLine >= at) * count,
    oldLine: structural.oldLine + Number(structural.oldLine >= at) * count,
    sources: [...structural.sources.slice(0, at), ...gap.map((line) => line.source), ...structural.sources.slice(at)],
    text: [...lines.slice(0, at), ...gap.map((line) => line.text), ...lines.slice(at)].join("\n"),
  };
}

function newlineFormAt(base: NewlineForm, number: 1 | 2 | 3 | 4, runLines: readonly number[], parse: (text: string) => MdNode): NewlineForm | undefined {
  if (number === 1) return base;
  const marker = number === 2 || number === 4;
  const chain = number === 3 || number === 4;
  if (marker && base.markerLine === undefined) return undefined;
  if (chain && runLines.length === 0) return undefined;
  return spacedForm(base, [...(marker ? [base.markerLine!] : []), ...(chain ? runLines : [])], parse);
}

/** `form` with the first character of each item's words escaped where the newline key leaves them
 *  at a line start that CommonMark reads as block syntax, by the server's writer's rules
 *  (`escapedAt`): an item that held words on its marker line before the key, whose line `form`
 *  keeps with those words, and whose box reading there opens another block than a paragraph, as
 *  `2. Bravo` reads once the line above it holds no words. The new item's own line is written by
 *  the split (`splitCandidate`). */
function movedWordsKept(model: KeyModel, form: NewlineForm, parse: (text: string) => MdNode): NewlineForm {
  const { reading } = model;
  const starts = lineStarts(reading.text);
  const original = reading.text.split("\n");
  const lines = form.text.split("\n");
  const wanted = reading.items.flatMap((item) => {
    const first = item.node.children?.[0];
    const from = first?.type === "paragraph" ? first.position?.start.offset : undefined;
    if (from === undefined || lineOf(starts, from) !== item.startLine) return [];
    const line = form.sources.indexOf(reading.sourceLines[item.startLine]);
    const words = original[item.startLine].slice(from - starts[item.startLine]);
    if (line === -1 || line === form.madeLine || !lines[line].endsWith(words)) return [];
    const ordinal = reading.items.filter((each) => each.startLine === item.startLine && each.markerIndex < item.markerIndex).length;
    return [{ column: lines[line].length - words.length, line, ordinal }];
  });
  if (wanted.length === 0) return form;
  const box = boxTextOf(form.text, parse);
  const after = listItemsOf(box.text, parse(box.text));
  const repair = (texts: readonly string[], opened: BlockOpened) => {
    const text = escapedAt(texts[opened.line], opened);
    return text === undefined ? undefined : texts.map((each, index) => (index === opened.line ? text : each));
  };
  let written: readonly string[] = lines;
  for (const { column, line, ordinal } of wanted) {
    const item = after.filter((each) => each.startLine === box.lineIn[line]).sort((a, b) => a.markerIndex - b.markerIndex)[ordinal];
    if (item === undefined || item.node.children?.[0]?.type === "paragraph") continue;
    written = readAsWords(written, line, item.markerIndex, { column, line }, parse, repair);
  }
  if (written === lines) return form;
  const caretLine = lineOf(lineStarts(form.text), form.caret);
  const caretColumn = form.caret - lineStarts(form.text)[caretLine];
  let caret = form.caret;
  for (const [line, text] of written.entries()) {
    if (line > caretLine || text === lines[line]) continue;
    let at = 0;
    while (at < text.length && text[at] === lines[line][at]) at++;
    if (line < caretLine || at < caretColumn) caret += text.length - lines[line].length;
  }
  return { ...form, caret, text: written.join("\n") };
}

/** CommonMark's HTML blocks of kinds 1 to 5, each by its start and its end condition: a `script`,
 *  `pre`, `style` or `textarea` element, a comment, a processing instruction, a declaration and a
 *  CDATA section. No blank line ends them; only their end condition or their holder's end does. */
const OPEN_HTML_KINDS: readonly (readonly [RegExp, RegExp])[] = [
  [/^ {0,3}<(?:script|pre|style|textarea)(?=[\s>]|$)/i, /<\/(?:script|pre|style|textarea)>/i],
  [/^ {0,3}<!--/, /-->/],
  [/^ {0,3}<\?/, /\?>/],
  [/^ {0,3}<![A-Za-z]/, />/],
  [/^ {0,3}<!\[CDATA\[/, /\]\]>/],
];

/** The HTML block of a kind of `OPEN_HTML_KINDS` that stays open right before `at`, an offset of
 *  `reading.text` where a list marker starts: the last block that ends before it, past blank lines
 *  and, on the marker's own line, the quotes and outer markers before it alone, whose value holds
 *  no end condition of its kind, so it ends only where its holder does. */
function openHtmlBefore(reading: BoxReading, at: number): Unit | undefined {
  const end = (unit: Unit) => unit.node.position?.end?.offset ?? 0;
  const last = reading.units
    .filter((unit) => unitFamily(unit.kind) === "leaf" && end(unit) <= at)
    .reduce<Unit | undefined>((found, unit) => (found === undefined || end(unit) > end(found) ? unit : found), undefined);
  const between = /^(?:[ \t>]*\n)*(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])(?=[ \t])))*[ \t]*$/;
  if (last?.node.type !== "html" || !between.test(reading.text.slice(end(last), at))) return undefined;
  const value = last.node.value ?? "";
  const kind = OPEN_HTML_KINDS.find(([start]) => start.test(value));
  return kind !== undefined && !kind[1].test(value) ? last : undefined;
}

/** GFM reads `[\t]` as a task's box only where its tab takes one column, so a line's move can make
 *  such a box words, or words such a box. The offsets in `text` of each list item's `[\t]` box that
 *  GFM reads as a task's in `tree`, its box between the item's marker and its first paragraph. */
function tabBoxTasks(text: string, tree: MdNode): Set<number> {
  const found = new Set<number>();
  const visit = (node: MdNode) => {
    if (node.type === "listItem" && typeof node.checked === "boolean") {
      const from = node.position?.start.offset ?? 0;
      const to = node.children?.[0]?.position?.start.offset ?? from;
      const at = text.slice(from, to).lastIndexOf("[\t]");
      if (at !== -1) found.add(from + at);
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return found;
}

/** Whether GFM reads the box at `at` of `text` as a list item's own task box, or would where words
 *  followed it on its line: a box alone reads as words, and the editor escapes one that a move
 *  puts where a box with words would be a task. */
function opensTask(text: string, at: number, parse: (text: string) => MdNode): boolean {
  const end = text.indexOf("\n", at);
  const lineEnd = end === -1 ? text.length : end;
  const probe = /^[ \t]*$/.test(text.slice(at + 3, lineEnd)) ? `${text.slice(0, at + 3)} x${text.slice(lineEnd)}` : text;
  let found = false;
  const visit = (node: MdNode) => {
    if (node.type === "listItem" && typeof node.checked === "boolean") {
      const from = node.position?.start.offset ?? 0;
      const to = node.children?.[0]?.position?.start.offset ?? from;
      const boxes = [...probe.slice(from, to).matchAll(/\[[ xX\t]\]/g)];
      if (from + (boxes.at(-1)?.index ?? -Infinity) === at) found = true;
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(probe));
  return found;
}

/** For Tab and Shift+Tab: `move` with a backslash before each box, `[ ]`, `[x]`, `[X]` or `[\t]`,
 *  that opened an item's words as words before the key, and would not have opened a task there
 *  with words after it, on a line the move puts at a column or a place where GFM reads the box as
 *  a task's (`opensTask`): a `[\t]` whose tab the move makes one column wide, or box-shaped words
 *  that a join puts onto the marker line. The box keeps its bytes and stays words, as the editor
 *  escapes it and as the newline key's forms do (`movedTabBoxesKept`). */
function movedTabWordsKept(reading: BoxReading, move: PlainMove, parse: (text: string) => MdNode): PlainMove {
  const result = plainLinesOf(reading, move);
  const text = result.map((each) => each.text).join("\n");
  const starts = lineStarts(reading.text);
  const rows = lineStarts(text);
  const lines = [...move.lines];
  for (const item of reading.items) {
    const first = item.node.children?.[0];
    const at = first?.type === "paragraph" ? first.position?.start.offset : undefined;
    if (typeof item.node.checked === "boolean" || at === undefined || !/^\[[ xX\t]\]/.test(reading.text.slice(at, at + 3)) || opensTask(reading.text, at, parse)) continue;
    const boxLine = lineOf(starts, at);
    const line = move.removed.has(boxLine) ? item.startLine : boxLine;
    const end = reading.text.indexOf("\n", at);
    const rest = reading.text.slice(at, end === -1 ? undefined : end);
    const row = result.findIndex((each) => each.source !== undefined && each.source === reading.sourceLines[line]);
    const column = lines[line].length - rest.length;
    if (!move.moved.has(line) || row === -1 || !lines[line].endsWith(rest) || !opensTask(text, rows[row] + column, parse)) continue;
    lines[line] = `${lines[line].slice(0, column)}\\${lines[line].slice(column)}`;
  }
  return { ...move, lines };
}

/** The offset in `form`'s text of the box at `at`, an offset of the box reading's text, where
 *  `form` keeps that box's line with every byte from the box on: a line whose source is the box's
 *  and that ends with those bytes, `form`'s new item's line aside, as where a split above a kept
 *  box writes the new item on a line of the same source. */
function boxInForm(reading: BoxReading, form: NewlineForm, at: number): number | undefined {
  const starts = lineStarts(reading.text);
  const line = lineOf(starts, at);
  const rest = reading.text.split("\n")[line].slice(at - starts[line]);
  const lines = form.text.split("\n");
  const formLine = lines.findIndex((written, index) => form.sources[index] === reading.sourceLines[line] && index !== form.madeLine && written.endsWith(rest));
  return formLine === -1 ? undefined : lineStarts(form.text)[formLine] + lines[formLine].length - rest.length;
}

/** `form` with a backslash before each `[\t]` box that opened an item's words as words before the
 *  key, and would not have opened a task there with words after it, on a line `form` moves to a
 *  column where GFM reads the box as a task's, words after it or not (`opensTask`): the box keeps
 *  its bytes and stays words, as the editor escapes it. */
function movedTabBoxesKept(model: KeyModel, form: NewlineForm, parse: (text: string) => MdNode): NewlineForm {
  const { reading } = model;
  const escaped = reading.items
    .flatMap((item) => {
      const first = item.node.children?.[0];
      const at = first?.type === "paragraph" ? first.position?.start.offset : undefined;
      if (typeof item.node.checked === "boolean" || at === undefined || !reading.text.startsWith("[\t]", at) || opensTask(reading.text, at, parse)) return [];
      const moved = boxInForm(reading, form, at);
      return moved !== undefined && opensTask(form.text, moved, parse) ? [moved] : [];
    })
    .sort((a, b) => b - a);
  if (escaped.length === 0) return form;
  let text = form.text;
  for (const at of escaped) text = `${text.slice(0, at)}\\${text.slice(at)}`;
  return { ...form, caret: form.caret + escaped.filter((at) => at < form.caret).length, text };
}

/** Whether `failure`, a form's read-back failure, is that form's move of a task's `[\t]` box that
 *  keeps the box's bytes on a line where GFM reads it as words (`KEPT_TAB_BOX`). */
function lostTabBox(reading: BoxReading, form: NewlineForm, failure: ReadBackRefusal, parse: (text: string) => MdNode): boolean {
  const unit = reading.units.find((each) => each.id === failure.unit);
  if (unit?.kind !== "item") return false;
  const from = unit.node.position?.start.offset ?? 0;
  const box = [...tabBoxTasks(reading.text, reading.tree)].find((at) => at >= from && at < (unit.node.children?.[0]?.position?.start.offset ?? from));
  const moved = box === undefined ? undefined : boxInForm(reading, form, box);
  return moved !== undefined && !tabBoxTasks(form.text, parse(form.text)).has(moved);
}

function newlineChoice(model: KeyModel, move: PlainMove, parse: (text: string) => MdNode): NewlineDecision | undefined {
  const { reading } = model;
  if (model.touched.length === 0) return undefined;
  const item = reading.items[model.touched[0]];
  const split = splitOf(model, move, parse);
  const result = newlineResult(model, move, parse, split);
  if (result === undefined) return undefined;
  const source = reading.sourceLines[item.startLine];
  const lines = plainLinesOf(reading, move);
  const caretLine = lineOf(lineStarts(result.text), result.caret);
  const created = split !== undefined || model.wordless !== undefined || move.above === true || move.splitEmpty === true;
  const start = split?.emptied === true || move.above === true || move.splitEmpty === true;
  const operation: NewlineDecision["operation"] = move.separators.size > 0 ? item.parent === -1 ? "O7" : "O6"
    : move.above === true || move.splitEmpty === true || split?.emptied === true ? "O3"
    : result.left?.lifted ? "O5"
    : model.wordless !== undefined
      ? (model.paragraph?.position?.end?.offset ?? 0) <= model.caret ? "O1" : "O2"
      : "O2";
  const { lead, column } = newItemStart(reading.text.split("\n"), reading.items, item);
  const sources = split?.sources ?? lines.map((line) => line.source);
  const oldLine = move.above === true ? sources.findLastIndex((each) => each === source)
    : start ? caretLine : result.left?.lifted ? result.left.line : sources.findIndex((each) => each === source);
  const madeLine = !created ? undefined : split?.made?.line ?? (start ? sources.findIndex((each) => each === source) : caretLine);
  const markerLine = start ? madeLine : created ? madeLine : result.left?.line;
  const structural: NewlineForm = {
    ...result,
    madeLine,
    madeMarker: split?.made?.marker ?? (start ? item.markerIndex : lead.length + column),
    markerLine,
    oldLine,
    oldMarker: result.left?.lifted ? result.left.marker : start && split?.kept !== true ? lead.length + column : item.markerIndex,
    sources: sources.map((each, line) => each ?? (line === madeLine ? reading.sourceLines[model.wordless ?? item.startLine] : undefined)),
  };
  const base = newlineKeyForm(model, structural);
  // A change on an empty item right after an HTML block of kinds 1 to 5 that stays open there
  // changes nothing, under the later-block refusal, whatever its forms read, since no blank line
  // ends that block and the line the change leaves can go on with it. A new item without words
  // stands right after its own words, never after such a block. Where the plain move changes no
  // block, as a lift out of the block's holder does not, the open block itself is the witness: the
  // read-back needed none right before the item, and it read one.
  const open = ["O5", "O6", "O7"].includes(operation) ? openHtmlBefore(reading, item.node.position?.start.offset ?? 0) : undefined;
  if (open !== undefined) {
    const refusal = readBack(reading, parse, move, false) ?? {
      actual: readingOf(open, open.container), expected: null, reason: "outside-block-changed" as const, unit: open.id,
    };
    return { form: undefined, operation, refusal, result: base, structural };
  }
  if (operation === "O5") {
    const listEnd = Math.max(...reading.items.filter((each) => each.list === item.list).map((each) => each.endLine));
    const parent = reading.items[item.parent];
    const later = reading.units.find((unit) => unit.line > (reading.sourceLines[listEnd] ?? Infinity) &&
      (unit.node.position?.end?.offset ?? 0) <= (parent.node.position?.end?.offset ?? 0));
    if (later !== undefined) {
      const refusal = readBack(reading, parse, move, false) ?? {
        actual: readingOf(later, later.container), expected: null, reason: "outside-block-changed" as const, unit: later.id,
      };
      return { form: undefined, operation, refusal, result: base, structural };
    }
  }
  const runLines = formRunLines(model, operation, base, parse);
  const candidates = operation === "O6" || operation === "O7" ? [1, 3] as const : [1, 2, 3, 4] as const;
  const rejected: { form: number; failure: ReadBackRefusal; frame: boolean; tabBox?: boolean }[] = [];
  let typed: ReadBackRefusal | undefined;
  let tried = 0;
  for (const number of candidates) {
    const formed = newlineFormAt(base, number, runLines, parse);
    if (formed === undefined) continue;
    const form = movedTabBoxesKept(model, movedWordsKept(model, formed, parse), parse);
    tried++;
    const frame = move.moved.size === 0 && move.inserted.size === 0 ? undefined : readBack(reading, parse, move, model.wordless !== undefined,
      form.text.split("\n").map((text, line) => ({ source: model.wordless !== undefined && line === form.madeLine ? undefined : form.sources[line], text })));
    if (frame !== undefined) {
      rejected.push({ failure: frame, form: number, frame: frame.reason === "outside-block-changed", tabBox: lostTabBox(reading, form, frame, parse) });
      continue;
    }
    const failure = formFailure(model, form, operation, parse);
    if (failure !== undefined) {
      rejected.push({ ...failure, form: number, tabBox: lostTabBox(reading, form, failure.failure, parse) });
      continue;
    }
    const refusal = typedWordRefusal(form.text, form.caret, parse);
    if (refusal === undefined) return { form: number, operation, result: form, structural };
    typed ??= refusal;
  }
  const empty = base.left === undefined ? undefined : emptyItemRefusal(model, base.text, base.left, parse);
  if (empty !== undefined) return { form: undefined, operation, refusal: empty, result: base, structural };
  if (typed !== undefined) return { form: undefined, operation, refusal: typed, result: base, structural };
  if (tried > 0 && rejected.length === tried && rejected.every(({ tabBox }) => tabBox === true))
    return { form: undefined, operation, refusal: { ...rejected[0].failure, reason: KEPT_TAB_BOX }, result: base, structural };
  const x1 = model.wordless !== undefined || ["O5", "O6", "O7"].includes(operation);
  const laterOutside = rejected.every(({ failure, frame }) => {
    const unit = reading.units.find((unit) => unit.id === failure.unit);
    return frame && unit !== undefined && unit.line > (reading.sourceLines[model.wordless ?? item.startLine] ?? Infinity);
  });
  if (x1 && rejected.length === tried && laterOutside)
    return { form: undefined, operation, refusal: rejected[0].failure, result: base, structural };
  // Plan v253: O3's split of an empty item that holds a sublist, where its holder holds a block
  // after the list the item stands in, changes nothing where every form changes a block after the
  // split item or fails check 1 or 2, and at least one form changes such a block.
  const changesLater = ({ failure, frame }: (typeof rejected)[number]) => {
    const unit = reading.units.find((unit) => unit.id === failure.unit);
    return frame && unit !== undefined && unit.line > (reading.sourceLines[item.endLine] ?? Infinity);
  };
  const blocks = reading.items[item.parent]?.node.children ?? [];
  const listAt = blocks.indexOf(item.list);
  const heldSublist = operation === "O3" && item.node.children?.[0]?.type === "list" && listAt !== -1 && listAt < blocks.length - 1;
  const later = rejected.find(changesLater);
  if (heldSublist && later !== undefined && rejected.length === tried && rejected.every((each) => !each.frame || changesLater(each)))
    return { form: undefined, operation, refusal: later.failure, result: base, structural };
  throw new Error(`unlisted newline intent: ${JSON.stringify({ text: reading.raw.text, caret: model.offset, operation, rejected })}`);
}

export function newlineIntentAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): { readonly operation: NewlineDecision["operation"]; readonly form: number | undefined } | undefined {
  if (spec.key !== "Enter") return undefined;
  const model = keyModel(text, parse, places, spec);
  const decision = newlineChoice(model, plainMoveFor(places, spec, model, parse), parse);
  return decision === undefined ? undefined : { form: decision.form, operation: decision.operation };
}

export function newlineFormRefusalAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  form: NewlineForm
): ReadBackRefusal | undefined {
  if (spec.key !== "Enter") return undefined;
  const model = keyModel(text, parse, places, spec);
  const decision = newlineChoice(model, plainMoveFor(places, spec, model, parse), parse);
  return decision === undefined ? undefined : formFailure(model, form, decision.operation, parse)?.failure;
}

/** The marks a newline key's result drops on each side of its cut, left and right, each by its kind,
 *  beside the model's own split's, and whether the key's drops are the fewest (`dropJudgment`). */
export interface DropJudgment {
  readonly verdict: "confirmed" | "unneeded";
  readonly keyDrops: readonly [readonly string[], readonly string[]];
  readonly modelDrops: readonly [readonly string[], readonly string[]];
}

/** Whether the newline key's result `after`, its text and caret, drops no more of the person's
 *  strong, emphasis and strikethrough marks than the model's own split must (`chosenSpelling`).
 *  On each side of the cut, the key's drops are the fewest of the person's marks (`wordMarks`)
 *  that, left off the characters they cover, leave no character of that side's words
 *  (`paragraphParts`) more marks of a kind than the result gives it: for each character, as many
 *  of the marks of that kind over it as it lost, the outermost first, since an outer mark covers
 *  every character of the marks of its kind inside it. A strikethrough is left out where its
 *  character keeps one, as a strikethrough right inside a strikethrough always loses its tildes;
 *  the model's drops leave strikethroughs out too. `unneeded` where on a side the key drops more
 *  marks than the model, or a character loses every mark of a kind it had, which no drop of the
 *  model's does; else `confirmed`. Undefined where the key drops nothing, and where a side of the
 *  result does not hold the person's characters, a loss of words that no drop gives. */
export function dropJudgment(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  after: SplitText
): DropJudgment | undefined {
  if (spec.key !== "Enter") return undefined;
  const model = keyModel(text, parse, places, spec);
  if (model.paragraph === undefined) return undefined;
  const marks = wordMarks(model.paragraph);
  if (marks.length === 0) return undefined;
  const { held, parts } = paragraphParts(model);
  if (!held[0] || !held[1]) return undefined;
  const read = splitSides(after, parse);
  const key: { readonly kinds: string[]; readonly lost: boolean }[] = [];
  for (const side of [0, 1] as const) {
    const leaves = read[side];
    if (leaves === undefined) return undefined;
    const had = characterMarks(parts[side]);
    const got = characterMarks(leaves);
    if (got.length !== had.length || got.some(({ each }, index) => each !== had[index].each)) return undefined;
    const dropped = new Set<WordMark>();
    let lost = false;
    for (const [index, { leaf, marks: kinds }] of had.entries()) {
      for (const kind of ["emphasis", "strong", "delete"]) {
        const count = kinds.filter((each) => each === kind).length;
        const kept = got[index].marks.filter((each) => each === kind).length;
        if (kept >= count || (kind === "delete" && kept > 0)) continue;
        lost ||= kept === 0;
        const over = marks.filter((mark) => mark.type === kind && mark.open.to <= leaf.start && leaf.end <= mark.close.from).sort((a, b) => a.open.from - b.open.from);
        for (const mark of over.slice(0, count - kept)) dropped.add(mark);
      }
    }
    key.push({ kinds: [...dropped].map((mark) => mark.type).sort(), lost });
  }
  if (key.every(({ kinds }) => kinds.length === 0)) return undefined;
  const item = model.reading.items[model.touched[0]];
  const chosen = model.wordless !== undefined
    ? lineEndSpelling(places, spec, model, parse)
    : item === undefined ? undefined : wordsSpelling(model, item, parse).chosen;
  const modelDrops = ([0, 1] as const).map((side) => (chosen?.drops[side] ?? []).filter((mark) => mark.type !== "delete").map((mark) => mark.type).sort());
  return {
    keyDrops: [key[0].kinds, key[1].kinds],
    modelDrops: [modelDrops[0], modelDrops[1]],
    verdict: key.some(({ kinds, lost }, side) => lost || kinds.length > modelDrops[side].length) ? "unneeded" : "confirmed",
  };
}

/** A respelling or an escape that a newline key's result writes inside the words
 *  (`respellingJudgment`): where it stands in the result, and whether undoing it alone changes how
 *  GFM reads the result. */
export interface WrittenChange {
  readonly kind: "respelling" | "escape";
  readonly at: number;
  readonly needed: boolean;
}

/** Whether every respelling and escape a newline key's result writes inside the words is needed,
 *  and each of them (`respellingJudgment`). */
export interface RespellingJudgment {
  readonly verdict: "needed" | "unneeded";
  readonly changes: readonly WrittenChange[];
}

/** The characters of `person` that `key` keeps, by their index in `key`: the alignment with the
 *  fewest characters put in or left out, where a `*` written as `_`, or the reverse, costs less than
 *  one put in and one left out, so a delimiter the key respelled pairs with the person's. */
function keptCharacters(person: string, key: string): Map<number, number> {
  const width = key.length + 1;
  const step = (i: number, j: number) =>
    person[i - 1] === key[j - 1] ? 0 : "*_".includes(person[i - 1]) && "*_".includes(key[j - 1]) ? 1.5 : Infinity;
  const cost = new Float64Array((person.length + 1) * width);
  for (let i = 0; i <= person.length; i++) {
    for (let j = i === 0 ? 1 : 0; j <= key.length; j++) {
      cost[i * width + j] = Math.min(
        i > 0 && j > 0 ? cost[(i - 1) * width + j - 1] + step(i, j) : Infinity,
        i > 0 ? cost[(i - 1) * width + j] + 1 : Infinity,
        j > 0 ? cost[i * width + j - 1] + 1 : Infinity
      );
    }
  }
  const kept = new Map<number, number>();
  for (let i = person.length, j = key.length; i > 0 || j > 0; ) {
    const here = cost[i * width + j];
    if (i > 0 && j > 0 && cost[(i - 1) * width + j - 1] + step(i, j) === here) kept.set(--j, --i);
    else if (i > 0 && cost[(i - 1) * width + j] + 1 === here) i--;
    else j--;
  }
  return kept;
}

/** Whether each respelling and each escape that the newline key's result `after`, its text and
 *  caret, writes inside the words is needed. On each side of the cut, the result's paragraph is
 *  aligned with the person's words on that side (`keptCharacters`): a person's `*` or `_` written
 *  with the other character is a respelling, and a run of backslashes the person did not write,
 *  each before a `*`, `_`, `~` or backtick the person wrote, is an escape. A respelling is undone
 *  with the mark GFM reads it in: each delimiter of that mark that the key respelled or wrote
 *  itself, as at the cut, is written with the person's character; an escape is undone by taking
 *  its backslashes out. Each is undone alone, and is needed where GFM then reads the result's two
 *  paragraphs otherwise, other marks over other words (`markedCharacters`). A person's delimiter
 *  the result leaves out is a drop, judged apart (`dropJudgment`). Undefined where the result
 *  writes no respelling and no escape. */
export function respellingJudgment(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  after: SplitText
): RespellingJudgment | undefined {
  if (spec.key !== "Enter") return undefined;
  const model = keyModel(text, parse, places, spec);
  const { paragraph, reading } = model;
  const paragraphEnd = paragraph?.position?.end?.offset;
  if (paragraph === undefined || paragraphEnd === undefined) return undefined;
  const first = firstWordOf(reading, paragraph);
  if (!/[*_~`]/.test(reading.text.slice(first, paragraphEnd))) return undefined;
  const { held } = paragraphParts(model);
  if (!held[0] || !held[1]) return undefined;
  const quotes = reading.units.find((unit) => unit.node === paragraph)?.quotes ?? 0;
  const { at } = splitMarks(reading.text, paragraph, Math.max(first, model.caret), quotes);
  const sides = sideParagraphs(after, parse(after.text));
  const undos: { readonly kind: WrittenChange["kind"]; readonly at: number; readonly undone: SplitText }[] = [];
  const respelt = (chars: ReadonlyMap<number, string>): SplitText => {
    let out = after.text;
    for (const [offset, char] of chars) out = `${out.slice(0, offset)}${char}${out.slice(offset + 1)}`;
    return { caret: after.caret, text: out };
  };
  const unescaped = (offsets: readonly number[]): SplitText => ({
    caret: after.caret - offsets.filter((offset) => offset < after.caret).length,
    text: [...offsets].reverse().reduce((out, offset) => `${out.slice(0, offset)}${out.slice(offset + 1)}`, after.text),
  });
  for (const side of [0, 1] as const) {
    const node = sides[side];
    const start = node?.children?.[0]?.position?.start.offset ?? node?.position?.start.offset;
    const end = node?.position?.end?.offset;
    if (node === undefined || start === undefined || end === undefined) return undefined;
    const person = side === 0 ? reading.text.slice(first, at) : reading.text.slice(at, paragraphEnd);
    const key = after.text.slice(start, end);
    const kept = keptCharacters(person, key);
    const marks = wordMarks(node);
    const groups = new Map<WordMark | number, Map<number, string>>();
    for (const [index, from] of kept) {
      if (key[index] === person[from]) continue;
      const offset = start + index;
      const mark = marks.find(({ close, open }) => (open.from <= offset && offset < open.to) || (close.from <= offset && offset < close.to));
      if (mark === undefined) {
        groups.set(offset, new Map([[offset, person[from]]]));
        continue;
      }
      const chars = groups.get(mark) ?? new Map<number, string>();
      chars.set(offset, person[from]);
      groups.set(mark, chars);
    }
    for (const [mark, chars] of groups) {
      if (typeof mark !== "number") {
        // The delimiters the key wrote itself take the character the person's respelled ones had.
        const char = [...chars.values()][0];
        for (const run of [mark.open, mark.close])
          for (let offset = run.from; offset < run.to; offset++) if (!kept.has(offset - start)) chars.set(offset, char);
      }
      undos.push({ at: Math.min(...chars.keys()), kind: "respelling", undone: respelt(chars) });
    }
    const escapes: number[][] = [];
    for (let index = 0; index < key.length; index++) {
      const from = kept.get(index + 1);
      if (key[index] !== "\\" || kept.has(index) || from === undefined || !"*_~`".includes(person[from]) || person[from] !== key[index + 1]) continue;
      const last = escapes.at(-1);
      if (last !== undefined && last.at(-1) === start + index - 2) last.push(start + index);
      else escapes.push([start + index]);
    }
    for (const offsets of escapes) undos.push({ at: offsets[0], kind: "escape", undone: unescaped(offsets) });
  }
  if (undos.length === 0) return undefined;
  const read = (split: SplitText) => JSON.stringify(splitSides(split, parse).map((leaves) => (leaves === undefined ? null : markedCharacters(leaves))));
  const written = read(after);
  const changes = undos.map(({ at, kind, undone }) => ({ at, kind, needed: read(undone) !== written })).sort((a, b) => a.at - b.at);
  return { changes, verdict: changes.every(({ needed }) => needed) ? "needed" : "unneeded" };
}
