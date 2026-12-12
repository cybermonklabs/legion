// R2's and R7's keys that change nothing (spec v71, with plan v77, v78 and v82's independent plain move).
// A held key must leave the box's text and caret as they were, whatever the editor does.
// No-item keys follow the editor's reading, except for difference (2)'s own-marker items.
// A read-back refusal follows the plain move alone: no outside line is repaired.
import { type CaseSpec, type ItemPlaces, offsetOf, type Place, r7Offset } from "./cases.ts";
import {
  definitionsOf,
  type GfmItem,
  markdownLeaves,
  type MdNode,
  sameItems,
  serializeLeaves,
  tableWords,
} from "./items.ts";
import { markerLinesUnderWords } from "./named.ts";

/** Stable ids for the PR's no-change counts: Tab with no item to sink, Shift+Tab with no item
 *  to lift, and a plain move that the box's read-back refuses. */
export type NoOpKind = "first-item" | "first-level" | "read-back-refusal";
export const NO_OP_KINDS: readonly NoOpKind[] = ["first-item", "first-level", "read-back-refusal"];

/** A list item of the text's GFM tree, in document order (the order of `itemPlaces`): its node,
 *  the list that holds it and its index there, its parent item's index (-1 at a list's first
 *  level), how many items hold it with itself counted, its lines (from 0), its marker's offset in
 *  the text and in its line, its marker's column after the line's quotes, its marker and the width
 *  the marker and its padding take. Where only blanks follow the marker on its line, the width
 *  ends one column past the marker: trailing padding is no content (plan v78 item 21). Every
 *  content column of the plain move is the marker's column plus this width. */
interface ListItem {
  readonly node: MdNode;
  readonly list: MdNode;
  readonly index: number;
  readonly parent: number;
  readonly depth: number;
  readonly startLine: number;
  readonly endLine: number;
  readonly markerAt: number;
  readonly markerIndex: number;
  readonly markerCol: number;
  readonly token: string;
  readonly width: number;
}

/** A line's quotes, which a line's indent is counted after. */
const LEAD = /^(?:[ \t]*>[ \t]?)*/;

/** The width of `blanks`, a tab to the next multiple of four. */
function widthOf(blanks: string): number {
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

const squash = (words: string) => words.replace(/\s+/g, " ").trim();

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
  const visit = (node: MdNode, parent: number, depth: number) => {
    for (const child of node.children ?? []) {
      if (child.type !== "list") {
        visit(child, parent, depth);
        continue;
      }
      for (const [index, item] of (child.children ?? []).entries()) {
        const markerAt = item.position?.start.offset ?? 0;
        const end = item.position?.end?.offset ?? markerAt;
        const startLine = lineOf(starts, markerAt);
        const line = lines[startLine];
        // A quote's content starts one column after `>`, even where that column is part of a tab.
        let quoteContent = 0;
        for (const quote of (LEAD.exec(line)?.[0] ?? "").matchAll(/[ \t]*>/g)) {
          const end = (quote.index ?? 0) + quote[0].length;
          quoteContent = widthOf(line.slice(0, end)) + Number(line[end] === " " || line[end] === "\t");
        }
        const token = /^(?:[-+*]|\d{1,9}[.)])/.exec(text.slice(markerAt))?.[0] ?? "-";
        const after = text.slice(markerAt + token.length, starts[startLine] + line.length);
        const padding = /^[ \t]*/.exec(after)?.[0] ?? "";
        const beforePadding = line.slice(0, markerAt - starts[startLine] + token.length);
        const paddingWidth = widthOf(beforePadding + padding) - widthOf(beforePadding);
        const width = after.trim() === "" || paddingWidth >= 5 ? token.length + 1 : token.length + paddingWidth;
        out.push({
          depth: depth + 1,
          endLine: lineOf(starts, Math.max(markerAt, end - 1)),
          index,
          list: child,
          markerAt,
          markerCol: widthOf(line.slice(0, markerAt - starts[startLine])) - quoteContent,
          markerIndex: markerAt - starts[startLine],
          node: item,
          parent,
          startLine,
          token,
          width,
        });
        visit(item, out.length - 1, depth + 1);
      }
    }
  };
  visit(tree, -1, 0);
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
  return parent === undefined ? 0 : widthOf(lines[parent.startLine].slice(0, parent.markerIndex)) + parent.width;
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
    if (item !== undefined) return widthOf(lines[item.startLine].slice(0, item.markerIndex)) + item.width;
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

function unitsOf(text: string, tree: MdNode, sourceLines: readonly (number | undefined)[]): Unit[] {
  const starts = lineStarts(text);
  const definitions = definitionsOf(tree);
  const words = (node: MdNode) => squash(serializeLeaves(markdownLeaves(text, node.children ?? [], definitions)));
  const raw: { node: MdNode; line: number; at: number; container: MdNode | null; kind: string; words: string; depth: number; quotes: number; checked: boolean | null }[] = [];
  const add = (node: MdNode, container: MdNode | null, kind: string, own: string, depth: number, quotes: number) => {
    const at = node.position?.start.offset ?? 0;
    const line = sourceLines[lineOf(starts, at)];
    if (line !== undefined)
      raw.push({ at, checked: node.checked ?? null, container, depth, kind, line, node, quotes, words: own });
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
      } else if (child.type === "paragraph") add(child, container, "paragraph", words(child), depth, quotes);
      else if (child.type === "heading") add(child, container, `heading-${child.depth ?? 0}`, words(child), depth, quotes);
      else if (child.type === "table") {
        const rows = (child.children ?? []).map((row) => (row.children ?? []).map((cell) => markdownLeaves(text, cell.children ?? [], definitions)));
        add(child, container, "table", squash(tableWords(rows)), depth, quotes);
      } else if (child.type !== "definition") add(child, container, child.type, child.type === "html" ? htmlWords(text, child) : child.value ?? "", depth, quotes);
    }
  };
  visit(tree, null, 0, 0);
  const ids = new Map<MdNode, string>();
  const groups = new Map<string, typeof raw>();
  for (const unit of raw) {
    const family = unit.kind === "item" || unit.kind === "blockquote" ? unit.kind : "leaf";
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

/** Evidence for a `read-back-refusal`: the first outside unit the plain move changes, or the
 *  first adopted parent block that no longer reads inside the lifted item. `expected` is the
 *  reading the read-back needed (for an adopted block, with the lifted item as its container) and
 *  `actual` what it read; each is JSON `[kind, words, container, depth, quotes, checked]`, null
 *  where the unit is absent. */
export interface ReadBackRefusal {
  readonly reason: "outside-block-changed" | "moved-item-not-preserved";
  readonly unit: string;
  readonly expected: string | null;
  readonly actual: string | null;
}

function readingOf(unit: Unit, container: string | null): string {
  return JSON.stringify([unit.kind, unit.words, container, unit.depth, unit.quotes, unit.checked]);
}

/** A key's plain move on the box's reading lines: the lines after it, the lines it moved and
 *  removed, R7's separators beside an emptied line, and Shift+Tab's adopted parent blocks. */
interface PlainMove {
  readonly lines: readonly string[];
  readonly moved: ReadonlySet<number>;
  readonly removed: ReadonlySet<number>;
  readonly separators: ReadonlySet<number>;
  readonly taken: readonly TakenBlocks[];
}

/** The plain move's lines as the read-back reads them, each with its original source line:
 *  removed lines and difference (2)'s inserted blanks dropped, R7's separators added. */
function plainLinesOf(reading: BoxReading, { lines, removed, separators }: PlainMove): { readonly text: string; readonly source: number | undefined }[] {
  const result: { readonly text: string; readonly source: number | undefined }[] = [];
  for (const [index, line] of lines.entries()) {
    const source = reading.sourceLines[index];
    if (source !== undefined && !removed.has(index)) result.push({ source, text: line });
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
 *  children, so moved items entering/leaving it do not count as a change. */
function readBack(reading: BoxReading, parse: (text: string) => MdNode, move: PlainMove): ReadBackRefusal | undefined {
  const { moved, taken } = move;
  const result = plainLinesOf(reading, move);
  const before = reading.units;
  const afterText = boxTextOf(result.map((each) => each.text).join("\n"), parse);
  const after = unitsOf(
    afterText.text,
    parse(afterText.text),
    afterText.sourceLines.map((line) => (line === undefined ? undefined : result[line].source))
  );
  const movedSources = new Set<number>();
  for (const line of moved) {
    const source = reading.sourceLines[line];
    if (source !== undefined) movedSources.add(source);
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
  return undefined;
}

/** Move one item's lines by `by` (`shiftLine`), each code or HTML line at its own block's
 *  boundary. A stacked marker's old outer marker is removed. Only the quotes around the item's
 *  list stay fixed: a quote inside the item moves with its blocks, so its code lines and its other
 *  lines stay one quote. */
function shift(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  item: ListItem,
  by: number,
  moved: Set<number>
): void {
  const quotes = (LEAD.exec(lines[item.startLine])?.[0].match(/>/g) ?? []).length;
  const listQuotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}`);
  for (let line = item.startLine; line <= item.endLine; line++) {
    const lead = listQuotes.exec(lines[line])?.[0] ?? "";
    const first = line === item.startLine;
    const before = first ? lines[line].slice(lead.length, item.markerIndex) : "";
    lines[line] =
      first && before.trim() !== ""
        ? `${lead}${" ".repeat(Math.max(0, item.markerCol + by))}${lines[line].slice(item.markerIndex)}`
        : shiftLine(lines[line], by, lead, literalLines.get(line));
    moved.add(line);
  }
}

/** R2's only deletion: blank lines that would end an empty item before blocks put into it. */
function joinEmpty(lines: readonly string[], item: ListItem, before: number, removed: Set<number>): void {
  if ((item.node.children?.length ?? 0) !== 0) return;
  for (let line = item.endLine + 1; line < before; line++)
    if (indentOf(lines[line]).rest === "") removed.add(line);
}

/** R2 counts a moved first item of a new numbered sublist from 1, keeping its marker width. */
function numberFromOne(lines: string[], item: ListItem): void {
  const number = /^\d+/.exec(item.token)?.[0];
  if (number === undefined || number === "1") return;
  const line = lines[item.startLine];
  const at = line.indexOf(item.token, indentOf(line).lead.length);
  lines[item.startLine] = `${line.slice(0, at)}1${item.token.slice(number.length)}${" ".repeat(number.length - 1)}${line.slice(at + item.token.length)}`;
}

/** Tab's change on `movers`, consecutive items of one list, under `target`, the item before the
 *  first of them: each line of theirs moves to the column of the sublist that ends the target, or
 *  to its content column where no sublist ends it, where they start a new sublist, its first item
 *  numbered 1 where it is numbered, its width kept (`sinkListItem` appends to a sublist that is the
 *  item's last block, and else makes one). */
function sink(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  items: readonly ListItem[],
  target: number,
  movers: readonly number[],
  moved: Set<number>,
  removed: Set<number>
) {
  const host = items[target];
  const lastBlock = host.node.children?.[(host.node.children?.length ?? 0) - 1];
  const sublist = lastBlock?.type === "list" ? lastBlock : undefined;
  const sublistItem = sublist === undefined ? undefined : items.find((item) => item.list === sublist);
  const column = sublistItem?.markerCol ?? host.markerCol + host.width;
  const first = items[movers[0]];
  for (const index of movers) shift(lines, literalLines, items[index], column - first.markerCol, moved);
  if (sublist === undefined) numberFromOne(lines, first);
  joinEmpty(lines, host, first.startLine, removed);
}

/** Lift the run and put its later siblings under its last item, a new numbered sublist counted
 *  from 1. Shift+Tab (`elsewhere` set) also moves the parent's later blocks by the difference of
 *  the lifted and parent content columns; the newline key leaves them outside. `elsewhere`
 *  holds lines another selected run lifts itself. */
function lift(
  lines: string[],
  literalLines: ReadonlyMap<number, number>,
  items: readonly ListItem[],
  run: readonly number[],
  moved: Set<number>,
  removed: Set<number>,
  elsewhere?: ReadonlySet<number>
): TakenBlocks | undefined {
  const first = items[run[0]];
  const last = items[run[run.length - 1]];
  const parent = items[first.parent];
  for (const index of run) shift(lines, literalLines, items[index], parent.markerCol - first.markerCol, moved);
  const content = parent.markerCol + last.width;
  const siblings = items.filter((item) => item.list === first.list);
  const listEnd = Math.max(...siblings.map((item) => item.endLine));
  const later = siblings.filter((item) => item.index > last.index);
  for (const sibling of later) shift(lines, literalLines, sibling, content - sibling.markerCol, moved);
  if (later.length > 0) joinEmpty(lines, last, later[0].startLine, removed);
  if (later.length > 0 && last.node.children?.[(last.node.children?.length ?? 0) - 1]?.type !== "list")
    numberFromOne(lines, later[0]);
  if (elsewhere === undefined) return undefined;
  // Adopted parent blocks keep the quotes around the parent's list. A code or HTML line keeps its
  // bytes past its block's boundary; any other line moves its whole indent by `adoptedBy`.
  const quotes = (LEAD.exec(lines[parent.startLine])?.[0].match(/>/g) ?? []).length;
  const listQuotes = new RegExp(`^(?:[ \\t]*>[ \\t]?){0,${quotes}}`);
  const adoptedBy = content - (parent.markerCol + parent.width);
  for (let line = listEnd + 1; line <= parent.endLine; line++) {
    if (elsewhere.has(line)) continue;
    const prefix = listQuotes.exec(lines[line])?.[0] ?? "";
    lines[line] = shiftLine(lines[line], adoptedBy, prefix, literalLines.get(line));
    moved.add(line);
  }
  let next = last.endLine + 1;
  while (next <= parent.endLine && indentOf(lines[next]).rest === "") next++;
  if (later.length === 0 && next <= parent.endLine && !elsewhere.has(next)) joinEmpty(lines, last, next, removed);
  return { elsewhere, from: listEnd + 1, into: last.node, parent: parent.node, to: parent.endLine };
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
 *  goes before each line of one or more markers under an item's words (spec v67), which then
 *  reads as nested empty items. Inserted blank lines have no source. The plain move never writes
 *  them, and read-back inserts them afresh on its result, so both sides use the box's reading.
 *  `ownLines` maps each such source line to how many of its outer items CommonMark already reads. */
interface BoxText {
  readonly text: string;
  readonly sourceLines: readonly (number | undefined)[];
  readonly lineIn: readonly number[];
  readonly ownLines: ReadonlyMap<number, number>;
}

interface BoxReading extends BoxText {
  readonly units: readonly Unit[];
  /** Its list items (`listItemsOf`). */
  readonly items: readonly ListItem[];
  /** Each line inside a code or HTML AST span, with its block's content boundary (`literalLinesOf`). */
  readonly literalLines: ReadonlyMap<number, number>;
  readonly containerPadding: ReadonlyMap<number, readonly { readonly from: number; readonly boundary: number }[]>;
  /** For each item of the original text's GFM reading, in document order, its index in `items`. */
  readonly kept: readonly number[];
  /** For each line of the original text that the box reads as empty items, the innermost one's
   *  index in `items`, the item a caret there acts on. */
  readonly added: ReadonlyMap<number, number>;
  /** Every item the box reads on those lines that CommonMark does not. */
  readonly ownItems: ReadonlySet<number>;
  /** The line of an offset of the original text. */
  readonly lineAt: (offset: number) => number;
  /** The offset in `text` of an offset of the original text. */
  readonly offsetIn: (offset: number) => number;
}

function boxTextOf(text: string, parse: (text: string) => MdNode): BoxText {
  const starts = lineStarts(text);
  const ownLines = new Map(markerLinesUnderWords(text, parse).map((line) => [lineOf(starts, line.from), line.started]));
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

function boxReadingOf(text: string, parse: (text: string) => MdNode): BoxReading {
  const starts = lineStarts(text);
  const box = boxTextOf(text, parse);
  const { lineIn, ownLines } = box;
  const boxText = box.text;
  const boxStarts = lineStarts(boxText);
  const tree = parse(boxText);
  const items = listItemsOf(boxText, tree);
  const added = new Map<number, number>();
  const ownItems = new Set<number>();
  for (const [line, started] of ownLines) {
    const onLine = items.flatMap((item, index) => (item.startLine === lineIn[line] ? [index] : []));
    if (onLine.length <= started) throw new Error(`no empty item on line ${line} of ${JSON.stringify(boxText)}`);
    added.set(line, onLine[onLine.length - 1]);
    for (const index of onLine.slice(started)) ownItems.add(index);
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
  return {
    ...box,
    added,
    literalLines,
    containerPadding,
    items,
    kept: items.flatMap((_, index) => (ownItems.has(index) ? [] : [index])),
    lineAt: (offset) => lineOf(starts, offset),
    offsetIn: (offset) => {
      const line = lineOf(starts, offset);
      return boxStarts[lineIn[line]] + offset - starts[line];
    },
    ownItems,
    units: unitsOf(boxText, tree, box.sourceLines),
  };
}

/** Each text's box reading and each plain move's refusal, read once. */
const readings = new Map<string, BoxReading>();
const cache = new Map<string, ReadBackRefusal | null>();

/** The text as the box reads it, the items touched at R7's places, and the touched items that
 *  move with no moving ancestor. As the editor's `moveSelectedItems` does, an ancestor that cannot
 *  move (Tab's first item, Shift+Tab's first level) leaves its touched branches to be visited. */
interface KeyModel {
  readonly reading: BoxReading;
  readonly touched: readonly number[];
  readonly roots: readonly number[];
  readonly onContinuation: boolean;
}

/** The items the case `spec` of `text`, whose items stand at `places` (`itemPlaces`), touches.
 *  The text is read as the box reads it (`BoxReading`): a place on a line the box reads as an
 *  empty item under an item's words is a place of that item, at its marker. The key acts on the
 *  item of its place, the inner item where markers share a line. A selection touches the items
 *  whose words it overlaps as the editor reads them (`list-tab.ts`, `touchesParagraph`): each end
 *  where R7 reads it (`r7Offset`), held to its own item's words, which an item without words on
 *  its marker line has empty at its marker; an empty item's words are touched where an end reaches
 *  them, any other item's where the selection takes in one of their characters. */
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
  // The empty item the box reads on the place's line, a line that continues an item's words.
  const ownItem = (place: Place) =>
    place.name.startsWith("cont-") ? reading.added.get(reading.lineAt(offsetOf(places, place))) : undefined;
  const acting = (place: Place) => {
    const own = ownItem(place);
    if (own !== undefined) return own;
    let index = place.item;
    while (places[index].sharesLine && index + 1 < places.length && places[index + 1].lineStart === places[index].lineStart) index++;
    return kept[index];
  };
  let touched: number[];
  if (spec.scope === "selection" && spec.to !== undefined) {
    const words = items.map((item) => {
      const first = item.node.children?.[0];
      if (first?.type === "paragraph") {
        const start = first.children?.[0]?.position?.start.offset ?? first.position?.start.offset ?? item.markerAt;
        return [start, first.position?.end?.offset ?? start] as const;
      }
      return [item.markerAt, item.markerAt] as const;
    });
    const end = (place: Place) => {
      const [start, stop] = words[ownItem(place) ?? kept[place.item]];
      return Math.min(Math.max(reading.offsetIn(r7Offset(text, places, place, spec.key, "selection")), start), stop);
    };
    const from = end(spec.from);
    const to = end(spec.to);
    touched = items.flatMap((_, index) => {
      const [start, stop] = words[index];
      const hit = start === stop ? from <= stop && start <= to : from < stop && start < to;
      return hit ? [index] : [];
    });
  } else touched = [acting(spec.from)];
  const movable = new Set(touched.filter((index) => (spec.key === "Tab" ? items[index].index > 0 : items[index].depth > 1)));
  const roots = [...movable].filter((index) => {
    for (let parent = items[index].parent; parent !== -1; parent = items[parent].parent)
      if (movable.has(parent)) return false;
    return true;
  });
  return {
    onContinuation: spec.from.name.startsWith("cont-") && ownItem(spec.from) === undefined,
    reading,
    roots,
    touched,
  };
}

/** The editor's own list items (`editorItems`) right before its key and right after it, and
 *  whether the editor took the key. */
export interface EditorItemsAtKey {
  readonly before: readonly GfmItem[];
  readonly after: readonly GfmItem[];
  readonly taken: boolean;
}

/** The three no-change kinds, decided without the box's result. The editor identifies keys
 *  with no item to move, except where a touched item's list contains a difference (2) empty item
 *  only the box reads. R2's first item/first level then use the box's input reading (spec v72,
 *  plan item 14, triage P4a); the editor's no-op never excuses the box's result on a later item.
 *  Other keys are held only where the plain move fails its read-back. */
export function noOpOf(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  editor: EditorItemsAtKey
): NoOpKind | undefined {
  const model = keyModel(text, parse, places, spec);
  if (spec.key !== "Enter") {
    const boxList = model.touched.some((index) => {
      for (const own of model.reading.ownItems)
        if (model.reading.items[own].list === model.reading.items[index].list) return true;
      return false;
    });
    const noItem = !boxList
      ? editor.taken && sameItems(editor.before, editor.after)
      : model.touched.length > 0 &&
        (spec.key === "Tab"
          ? model.touched.every((index) => model.reading.items[index].index === 0)
          : model.touched.every((index) => model.reading.items[index].depth === 1));
    if (noItem) return spec.key === "Tab" ? "first-item" : "first-level";
  }
  return readBackRefusalFor(text, parse, places, spec, model) === undefined ? undefined : "read-back-refusal";
}

/** The plain move's read-back evidence, independent of either box's result. Tab sinks touched
 *  runs; Shift+Tab lifts them and moves the parent's later blocks to the lifted content column.
 *  Enter acts here only on empty items; its lift leaves those later blocks outside. */
export function readBackRefusalAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): ReadBackRefusal | undefined {
  return readBackRefusalFor(text, parse, places, spec, keyModel(text, parse, places, spec));
}

/** Diagnostic seam for fixtures: the actual plain text sent to read-back, constructed by the
 *  same move and source-line builder as `readBackRefusalAt`, without depending on a refusal. */
export function plainMoveAt(
  text: string,
  parse: (text: string) => MdNode,
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">
): string {
  const model = keyModel(text, parse, places, spec);
  const result = plainLinesOf(model.reading, plainMoveFor(places, spec, model));
  return result.map((each) => each.text).join("\n");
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
  const move = plainMoveFor(places, spec, model);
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
  const result = plainLinesOf(model.reading, plainMoveFor(places, spec, model));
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
  const { onContinuation, reading, touched } = model;
  const key = `${text}\u0000${spec.key}\u0000${spec.scope === "mid-line" ? "caret" : spec.scope}\u0000${touched.join(",")}\u0000${onContinuation}`;
  const known = cache.get(key);
  if (known !== undefined) return known ?? undefined;
  const move = plainMoveFor(places, spec, model);
  const refusal = move.moved.size === 0 ? undefined : readBack(reading, parse, move);
  cache.set(key, refusal ?? null);
  return refusal;
}

/** The independent line move shared by refusal checking and the diagnostic plain-text seam. */
function plainMoveFor(
  places: readonly ItemPlaces[],
  spec: Pick<CaseSpec, "key" | "scope" | "from" | "to">,
  { onContinuation, reading, roots, touched }: KeyModel
): PlainMove {
  const { literalLines, kept } = reading;
  const originalLines = reading.text.split("\n");
  const lines = [...originalLines];
  let items = reading.items;
  // Each actual marker/quote's structural blanks end at the next container token or the parsed
  // block's content boundary, for every key's moved lines, Enter's empty-item lift included.
  // Only a cut tab's rest becomes spaces; whole content bytes and empty-item padding stay.
  if (reading.containerPadding.size > 0) {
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
    items = items.map((item) => ({
      ...item,
      markerIndex: item.markerIndex + (edits.get(item.startLine) ?? []).reduce((delta, edit) => delta + (edit.from < item.markerIndex ? edit.delta : 0), 0),
    }));
  }
  const moved = new Set<number>();
  const removed = new Set<number>();
  const separators = new Set<number>();
  const taken: TakenBlocks[] = [];
  if (spec.key === "Tab") {
    for (const run of runsOf(items, roots)) {
      const head = items[run[0]];
      const target = items.findIndex((item) => item.list === head.list && item.index === head.index - 1);
      sink(lines, literalLines, items, target, run, moved, removed);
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
      const blocks = lift(lines, literalLines, items, run, moved, removed, elsewhere);
      if (blocks !== undefined) taken.push(blocks);
    }
  } else {
    const index = touched[0];
    const item = items[index];
    const content = item.node.children ?? [];
    const original = kept.indexOf(index);
    const box = original === -1 ? undefined : places[original].box;
    const empty = content.length === 0 || (box !== undefined && content.length === 1);
    if (onContinuation || !empty) return { lines: originalLines, moved, removed, separators, taken };
    const last = item.index === (item.list.children ?? []).length - 1;
    if (item.depth > 1 && last) lift(lines, literalLines, items, [index], moved, removed);
    else {
      lines[item.startLine] = indentOf(lines[item.startLine]).lead.trimEnd();
      moved.add(item.startLine);
      separators.add(item.startLine);
    }
  }
  return { lines: lines.map((line, index) => moved.has(index) ? line : originalLines[index]), moved, removed, separators, taken };
}
