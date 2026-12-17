// The named differences: the ways the two boxes may differ that the comparison lets pass. Each has
// an id, a one-line reason, and a test. `classify` classes a comparison whose boxes' items or
// blocks differ as the first named difference here whose test it meets, else as an editor defect
// where the editor's stored Markdown loses words or items the textarea keeps; any other such
// comparison, and any comparison where only one box took the key, fails the gate. A key that
// changes nothing under R2 or R7 is held where the editor's own command also left its document
// unchanged, or, for a read-back refusal, where its witness holds (`HELD_NO_OP`, `judgedClass`).
import {
  addressOf,
  asTasks,
  type Block,
  type CheckedHtml,
  definitionsOf,
  type HtmlReading,
  type GfmItem,
  HARD_BREAK,
  type Leaf,
  linkAtEdge,
  markdownLeaves,
  type MarkedToken,
  markedTokens,
  type MarkRun,
  markRuns,
  type MdNode,
  onlyEmptyBoxes,
  plainWords,
  proseWords,
  sameBlocks,
  sameItems,
  serializeLeaves,
  type SourceLeaf,
  terminalItemRunsBackslashed,
  terminalItemRunsDropped,
  terminalLinkBreakDropped,
  withDocumentBoxes,
} from "./items.ts";
import { PLACEHOLDER } from "./cases.ts";
import { boxReadingText, type DropJudgment, type NoOpKind, READ_BACK_REASONS, type ReadBackRefusal, type RespellingJudgment, splitColumnKept, widthOf } from "./noop.ts";
import { type BoxConduct, shapesAt, type TypingPath } from "./typing.ts";

/** One comparison of the two boxes, as a named difference's test reads it. Items' words carry
 *  their marks (`serializeLeaves`), so items that read alike have the same marks. */
export interface Compared {
  readonly key: "Enter" | "Tab" | "Shift-Tab";
  readonly scope: "caret" | "selection" | "mid-line";
  readonly shape: string;
  /** After typing `Zed`: an Enter case's second comparison, and a caret Tab or Shift+Tab's
   *  second comparison. */
  readonly afterTyping: boolean;
  /** The text the key met. */
  readonly beforeKey: string;
  /** The textarea's text at this stage. */
  readonly textareaText: string;
  /** Where the typed `Zed` starts in `textareaText`, after typing. */
  readonly typedAt: number | undefined;
  /** After typing: the textarea's text and caret right before `Zed` was typed. */
  readonly beforeTyping: { readonly text: string; readonly caret: number } | undefined;
  readonly textareaItems: readonly GfmItem[];
  /** The textarea's blocks outside its items' first paragraphs (`Block`). */
  readonly textareaBlocks: readonly Block[];
  /** The editor's stored Markdown at this stage, its items and its blocks. */
  readonly editorMarkdown: string;
  readonly editorItems: readonly GfmItem[];
  readonly editorBlocks: readonly Block[];
  /** Where the comparison is judged against the editor's own document (plan v256): that
   *  document's leaves of each item's first paragraph, which difference (9)'s test reads in place
   *  of the stored Markdown's, the writer having lost what they hold. */
  readonly editorLeaves?: readonly (readonly Leaf[])[];
  /** A failed checked HTML-reading condition is not excused by a named difference. A key that
   *  changes nothing under R2 or R7 (`noOp`) is judged by the editor's own document, not by this
   *  reading (`judgedClass`), so it is not read there. */
  readonly htmlReading?: HtmlReading;
  /** Right after a Tab or Shift+Tab: the box changed neither text nor caret/selection, the model
   *  found no R2 no-op or read-back refusal, and the editor's document moved. */
  readonly refusedMove?: boolean;
  /** The editor's own list items at this stage, read from its document. */
  readonly docItems: readonly GfmItem[];
  /** For Enter, at either stage: whether the characters right after and right before the key's
   *  caret in the text the key met are blanks, a soft line break inside marked words included, and
   *  the kinds of marks whose words hold each (`keyCaretAt`). */
  readonly keyCaret:
    | {
        readonly blank: boolean;
        readonly marks: readonly string[];
        readonly blankBefore: boolean;
        readonly marksBefore: readonly string[];
      }
    | undefined;
  /** For Enter, at either stage: the index, in `read`'s order, of the textarea's last item whose
   *  marker starts at or before its caret right after the key, the item the split made. */
  readonly keyItem?: number;
  /** For Enter, at either stage: the two boxes right after the key, before typing, and the items
   *  of the editor's own document then (`editorDocItems`). */
  readonly atKey:
    | { readonly textareaText: string; readonly editorMarkdown: string; readonly editorDocItems?: readonly GfmItem[] }
    | undefined;
  /** For the typed stage of a caret Tab or Shift+Tab: whether the key left the caret where the
   *  person put it (`caretKept`), and where that place stands (`personCaret`): at an edge of a
   *  mark, a delimiter run's in the text or the editor's at a hard break inside a mark
   *  (`breakEdgeAt`), inside a delimiter run, or inside a construct the editor holds as one unit. */
  readonly personCaret?:
    | { readonly kept: boolean; readonly where: "edge" | "inside" | "unit" | undefined }
    | undefined;
  /** After typing: the word shape and path, and whether this path's textarea text differs from
   *  another path's where the editor results read alike (`pathsDiffering`). */
  readonly typing?: { readonly words: string; readonly path: TypingPath; readonly pathDiffers: boolean };
  /** Right after the key, the independently modelled `first-item`, `first-level` or
   *  `read-back-refusal` condition (`noOpDecision` in noop.ts), whether the box's reading of the
   *  input decided `first-item` or `first-level` (`byBox`), and whether the box took the key and kept
   *  its text and caret/selection. Undefined after typing and where the model says act: a box's
   *  refusal there must still be compared with the editor, not excused as `held-no-op`. */
  readonly noOp?: { readonly kind: NoOpKind; readonly kept: boolean; readonly byBox?: boolean };
  /** Right after a Tab that sinks items under an empty item only the box reads (difference (2)):
   *  the independent model's plain-move line count, and each sunk item's line and marker column
   *  there (`boxEmptySinkColumns`), R2's byte rule from the input, never the box's output. */
  readonly boxEmptySink?: {
    readonly lines: number;
    readonly at: readonly { readonly line: number; readonly column: number }[];
  };
  /** Right after Enter at the end of an item's words (plan item 34): the textarea's new item's
   *  line up to its caret, quotes and indent taken off. Readings cannot see marker padding on an
   *  empty item, so this byte rule requires one space after the marker and after a new task box. */
  readonly newItemLine?: string;
  /** Right after Enter inside an item's words (plan v128): whether the new item that holds words
   *  keeps the split item's content column with spaces, that item read as the box reads the text
   *  (`boxSplitColumnKept`); undefined elsewhere. */
  readonly splitColumn?: boolean;
  /** Moved source lines whose outer quote padding must be spaces (`movedQuoteLinesAt`). */
  readonly movedQuoteLines?: readonly { readonly line: number; readonly quotes: number }[];
  /** Lines of the plain move's text where the key moves an empty item's marker to a new place,
   *  each with the bytes the independent model writes there (`movedEmptyMarkersAt`): its quotes
   *  and indent, the marker and one space; and how many lines the plain move's text has. From the
   *  text the key met and the key, never the box's output. */
  readonly movedEmptyMarkers?: readonly { readonly line: number; readonly text: string; readonly lines: number }[];
  /** Every line of the plain move's text the key moves to a new place but code and HTML content,
   *  with the independent model's bytes there, whether GFM reads it as part of a link reference
   *  definition, and how many lines that text has (`movedLinesAt`). */
  readonly movedLines?: { readonly lines: number; readonly at: readonly { readonly line: number; readonly text: string; readonly definition?: boolean }[] };
  /** Where difference (2)'s lines of the text the key met interlock (`interlockedChains`): the
   *  independent model's own result of the key there, in the box's reading (`plainMoveAt` for Tab
   *  and Shift+Tab, `plainNewlineAt` with its caret for the newline key), from the text the key met
   *  and the key, never the box's output. */
  readonly plainResult?: { readonly text: string; readonly caret: number | undefined };
  /** Right after the key: the textarea's caret, where it took the key. */
  readonly textareaCaret?: number;
  /** The editor's loaded document of the text the key met holds fewer marks or words than GFM's
   *  reading of that text (`marksLostOnLoad`), so the comparison is judged by GFM's reading
   *  (`MARK_LOST_ON_LOAD`). */
  readonly markLostOnLoad?: boolean;
  /** Reads Markdown as both boxes' items are read here, and their blocks. */
  read(markdown: string): readonly GfmItem[];
  readBlocks(markdown: string): readonly Block[];
  /** Each item's first paragraph as leaves, in the order of `read`. */
  leaves(markdown: string): readonly (readonly Leaf[])[];
  /** GFM's tree of a text, with positions. */
  parse(markdown: string): MdNode;
}

export interface NamedDifference {
  /** The difference's number in R7's list of nine. */
  readonly number: number;
  readonly id: string;
  readonly reason: string;
  /** The test compares the blocks itself, through the one edit it names; for every other named
   *  difference the two boxes' blocks must read alike. */
  readonly comparesBlocks?: true;
  test(compared: Compared): boolean;
}

/** A line's quote prefix: each `>` with the spaces around it. */
const quotePrefix = (line: string) => /^(?:[ \t]*>[ \t]?)*/.exec(line)?.[0] ?? "";
const quoteDepth = (line: string) => (quotePrefix(line).match(/>/g) ?? []).length;
/** A line holding only list markers, one or stacked (`- - `), and maybe a task's box after the
 *  last, after its quotes. */
const markerOnly = /^[ \t]*(?:(?:[-+*]|\d{1,9}[.)])[ \t]+)*(?:[-+*]|\d{1,9}[.)])(?:[ \t]+\[[ x]\])?[ \t]*$/;
/** What precedes a word typed right after a marker or a box with no space between. */
const markerRightBefore = /^(?:[ \t]*>[ \t]?)*[ \t]*(?:[-+*]|\d{1,9}[.)])(?:[ \t]+\[[ xX]\])?$/;

/** What precedes a plain item's first words: quotes, indent, a marker and its space. */
const markerRightBeforeWords = /^(?:[ \t]*>[ \t]?)*[ \t]*(?:[-+*]|\d{1,9}[.)])[ \t]+$/;
/** A line that starts with a list marker, after its quotes. */
const listMarkerLine = /^[ \t]*(?:[-+*]|\d{1,9}[.)])(?:[ \t]|$)/;
/** A line holding only list markers, one or stacked (`- - `), and blanks, after its quotes:
 *  group 1 is the markers. */
const markerRun = /^[ \t]*((?:[-+*]|\d{1,9}[.)])(?:[ \t]+(?:[-+*]|\d{1,9}[.)]))*)[ \t]*$/;
/** A marker line's lead after its quotes, up to its words: outer markers if stacked, then the
 *  line's own marker (group 1) and the spaces after it. */
const itemMarkerLead = /^(?:[ \t]*(?:[-+*]|\d{1,9}[.)])[ \t]+)*[ \t]*([-+*]|\d{1,9}[.)])[ \t]+/;
/** A line, after its quotes, that holds one list marker and then only a task's box in one of the
 *  editor's spellings (`[ ]` or `[x]`) and maybe blanks: group 1 is the indent, the marker and its
 *  padding, up to the box. */
const boxAloneLead = /^([ \t]*(?:[-+*]|\d{1,9}[.)])[ \t]+)\[[ x]\][ \t]*$/;

/** `text` with one blank line, holding the quotes of the line after it, before each line that
 *  holds only list markers (and a box), one or stacked, and follows a line of a parsed paragraph
 *  (or of the heading that line underlines) at the same quote depth, only where CommonMark starts
 *  fewer items than the line holds markers (triage G5, the test `markerLinesUnderWords` applies):
 *  a blank line before a marker line CommonMark already reads as items would end an empty one of
 *  them before its children, and marker-like text after code, a fence or HTML is that block's.
 *  The line alone decides (spec v79's difference (2), plan v125): a later block of the chain's
 *  last item does not exclude it. A marker-only line right under a line the box reads as empty
 *  items, whose first marker stands at or past the last of those items' content column (one
 *  column past its marker, CommonMark's for an item that starts empty, not where a tab after the
 *  marker ends), is that item's child in the box's reading, under no words: no blank goes before
 *  it, since one would end that empty item (plan v139's numbered child, `  1.<TAB>` / `     - `). */
export function blankBeforeMarkerOnlyLines(text: string, parse: (text: string) => MdNode): string {
  const lines = text.split("\n");
  const tree = parse(text);
  const starts = itemStartsOf(tree);
  const prose: [type: string, start: number, end: number][] = [];
  const visit = (node: MdNode) => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if ((node.type === "paragraph" || node.type === "heading") && start !== undefined && end !== undefined) prose.push([node.type, start, end]);
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  const out: string[] = [];
  let from = 0;
  // The line the box last read as empty items, and the content column of the last of them.
  let empty: { readonly index: number; readonly column: number } | undefined;
  for (const [index, line] of lines.entries()) {
    const before = lines[index - 1];
    const rest = line.slice(quotePrefix(line).length);
    const markers = rest.replace(/[ \t]+\[[ x]\][ \t]*$/, "").trim().split(/[ \t]+/).length;
    const last = from - 1 - ((before ?? "").length - (before ?? "").trimEnd().length) - 1;
    const underProse = prose.some(([type, start, end]) => start <= last && (type === "paragraph" ? last < end : end > from));
    if (
      before !== undefined &&
      markerOnly.test(rest) &&
      before.slice(quotePrefix(before).length).trim() !== "" &&
      underProse &&
      quoteDepth(before) === quoteDepth(line) &&
      starts.filter((at) => at >= from && at <= from + line.length).length < markers
    ) {
      const run = markerRun.exec(rest)?.[1];
      // A thematic break (`- - -`) or code after a marker is no chain of empty items, so stays spaced.
      const chain = run !== undefined && emptyItemChain(run, markers, parse);
      const child = chain && empty?.index === index - 1 && widthOf(line.slice(0, quotePrefix(line).length + rest.search(/\S/))) >= empty.column;
      if (!child) out.push(quotePrefix(line).trimEnd());
      empty = chain && run !== undefined
        ? { column: widthOf(line.slice(0, quotePrefix(line).length + rest.indexOf(run) + run.length)) + 1, index }
        : undefined;
    }
    out.push(line);
    from += line.length + 1;
  }
  return out.join("\n");
}

/** A line of only list markers under the item directly above it (`ownMarkerLines`): its offsets
 *  in the text, its first marker, whether that marker is the item's own (its bullet, or `1` with
 *  its delimiter in a numbered list), how many markers it holds, and the item's words from its
 *  marker line down to this line, whose reading the line changes. */
export interface OwnMarkerLine {
  readonly from: number;
  readonly to: number;
  readonly marker: string;
  readonly own: boolean;
  readonly markers: number;
  readonly words: string;
}

/** Each line of `text` that holds only list markers directly under an item's words: with no
 *  blank line between, at the same quote depth, the item's marker line with words and then any
 *  lines that continue them. */
function ownMarkerLines(text: string, tree: MdNode): OwnMarkerLine[] {
  const lines = text.split("\n");
  const paragraphs = new Map<number, number>();
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      const first = node.children?.[0];
      const marker = node.position?.start.offset;
      const start = first?.position?.start.offset;
      const end = first?.position?.end?.offset;
      if (marker !== undefined && start !== undefined && end !== undefined &&
        (first?.type === "paragraph" || (first?.type === "heading" && text[start] !== "#"))) {
        const line = text.lastIndexOf("\n", marker - 1) + 1;
        paragraphs.set(line, end);
      }
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  const starts: number[] = [];
  for (let at = 0, index = 0; index < lines.length; at += lines[index].length + 1, index++) starts.push(at);
  const found: OwnMarkerLine[] = [];
  let from = 0;
  for (const [index, line] of lines.entries()) {
    const run = markerRun.exec(line.slice(quotePrefix(line).length));
    const markers = run === null ? [] : run[1].split(/[ \t]+/);
    // A marker chain can continue only the item's parsed paragraph (or its setext heading),
    // never words reached by walking through a fence, indented code, HTML or another block.
    for (let above = index - 1; run !== null && above >= 0 && quoteDepth(lines[above]) === quoteDepth(line); above--) {
      const rest = lines[above].slice(quotePrefix(lines[above]).length);
      if (rest.trim() === "") break;
      const lead = itemMarkerLead.exec(rest);
      if (lead === null) continue;
      const own = /^\d/.test(lead[1]) ? `1${lead[1].slice(-1)}` : lead[1];
      if (rest.slice(lead[0].length).trim() !== "" &&
        (paragraphs.get(starts[above]) ?? -1) >= starts[index - 1] + lines[index - 1].length) {
        // The item's words, without a task's box, then each line that continues them.
        const first = rest.slice(lead[0].length).replace(/^\[[ xX]\][ \t]+/, "");
        const continued = lines.slice(above + 1, index).map((each) => each.slice(quotePrefix(each).length));
        found.push({
          from,
          marker: markers[0],
          markers: markers.length,
          own: markers[0] === own,
          to: from + line.length,
          words: [first, ...continued].join("\n"),
        });
      }
      break;
    }
    from += line.length + 1;
  }
  return found;
}

/** The start offset of each list item of `tree`. */
function itemStartsOf(tree: MdNode): number[] {
  const starts: number[] = [];
  const walk = (node: MdNode) => {
    if (node.type === "listItem" && node.position?.start.offset !== undefined) starts.push(node.position.start.offset);
    for (const child of node.children ?? []) walk(child);
  };
  walk(tree);
  return starts;
}

/** Each line of `text`, whose tree is `tree`, that holds only its item's own marker directly under
 *  the item's words (`ownMarkerLines`) where CommonMark starts no list item: CommonMark and the
 *  editor read that line as words of the item above, or a `-` line as a heading underline under
 *  them, where the box reads it as an empty item. */
export function ownMarkersUnderWords(text: string, tree: MdNode): OwnMarkerLine[] {
  const starts = itemStartsOf(tree);
  return ownMarkerLines(text, tree).filter(({ from, to, markers, own }) => own && markers === 1 && !starts.some((at) => at >= from && at <= to));
}

/** Whether `run`, a line's markers read alone at the start of a block, is `count` list items,
 *  each holding only the next and the last empty (spec v70): no thematic break (`- - -`) and no
 *  code after a marker and five spaces. */
function emptyItemChain(run: string, count: number, parse: (text: string) => MdNode): boolean {
  let nodes = parse(run).children ?? [];
  for (let depth = 0; depth < count; depth++) {
    const list = nodes.length === 1 ? nodes[0] : undefined;
    if (list?.type !== "list" || list.children?.length !== 1) return false;
    nodes = list.children[0].children ?? [];
  }
  return nodes.length === 0;
}

/** Difference (2)'s lines as GFM's own reading of the text shows them, for the comparison's named
 *  difference, the editor's seed and the census's sampled lines: each line of one or more markers
 *  directly under an item's first paragraph that starts on its marker line (`ownMarkerLines`), of
 *  any list marker kind, whose markers alone read as a chain of empty items (`emptyItemChain`),
 *  where CommonMark starts fewer items than the line holds markers; `started` counts the outer ones
 *  CommonMark already reads. The box's own reading, which also reads the lines that only it puts
 *  under an item's words, is `boxMarkerLines`. */
export function markerLinesUnderWords(
  text: string,
  parse: (text: string) => MdNode
): (OwnMarkerLine & { readonly started: number })[] {
  const tree = parse(text);
  const starts = itemStartsOf(tree);
  return ownMarkerLines(text, tree).flatMap((line) => {
    const source = text.slice(line.from, line.to);
    const run = markerRun.exec(source.slice(quotePrefix(source).length))?.[1] ?? "";
    const started = starts.filter((at) => at >= line.from && at <= line.to).length;
    return started < line.markers && emptyItemChain(run, line.markers, parse)
      ? [{ ...line, started }]
      : [];
  });
}

/** A list marker held as a word, as an item's words spell it (`*` escaped). */
const markerWord = /^(?:[-+]|\\\*|\d{1,9}[.)])$/;

/** `words`, in `proseWords`' form, without each word that is a list marker alone. */
const withoutMarkerWords = (words: string) => words.split(" ").filter((each) => !markerWord.test(each)).join(" ");

/** The lines that the box reads as difference (2)'s empty items, each holding the next (spec v93,
 *  R7), each with how many items the box's reading started on it before it was read so. Such a
 *  line holds only list markers and stands directly under an item's words as the box reads the
 *  text, at the quote depth of those words, whatever stands above it among them, a lazy line
 *  included (table v36 line 12): it continues a paragraph that an item holds, on the item's marker
 *  line or later, or it underlines that paragraph as a setext heading. Its markers alone read as a
 *  chain of empty items (`emptyItemChain`), the reading starts fewer items on it than it holds
 *  markers, and a blank line before it, which ends that paragraph, makes the reading start one
 *  item at each of its markers; a line that this blank line turns into code is none. A line that
 *  the reading already starts as all items stays so and takes no blank line. A blank line changes
 *  how the lines after it read, never the lines before it, so the text is read again after each
 *  one, from the next line down, until no line changes. */
export function boxMarkerLines(text: string, parse: (text: string) => MdNode): ReadonlyMap<number, number> {
  const lines = text.split("\n");
  const found = new Map<number, number>();
  const read = () => {
    const box: string[] = [];
    const sources: (number | undefined)[] = [];
    for (const [index, line] of lines.entries()) {
      if (found.has(index)) {
        box.push(quotePrefix(line).trimEnd());
        sources.push(undefined);
      }
      box.push(line);
      sources.push(index);
    }
    const starts: number[] = [];
    for (let at = 0, index = 0; index < box.length; at += box[index].length + 1, index++) starts.push(at);
    const items: number[] = [];
    const words: [start: number, end: number, heading: boolean, quotes: number][] = [];
    const visit = (node: MdNode, parent: MdNode | undefined, quotes: number) => {
      const start = node.position?.start.offset;
      const end = node.position?.end?.offset;
      if (node.type === "listItem" && start !== undefined) items.push(start);
      if ((node.type === "paragraph" || node.type === "heading") && parent?.type === "listItem" && start !== undefined && end !== undefined) {
        // GFM starts a task's words that open on the line under its box there; the box, which the
        // box reads as the task's own, stands where those words start.
        const box = typeof parent.checked === "boolean" && parent.children?.[0] === node ? parent.position?.start.offset ?? start : start;
        words.push([Math.min(start, box), end, node.type === "heading", quotes]);
      }
      for (const child of node.children ?? []) visit(child, node, quotes + Number(node.type === "blockquote"));
    };
    visit(parse(box.join("\n")), undefined, 0);
    const startedOn = (line: number) => items.filter((at) => at >= starts[line] && at <= starts[line] + box[line].length).length;
    return { box, sources, starts, startedOn, words };
  };
  let reading = read();
  for (let line = 1; line < reading.box.length; line++) {
    const { box, sources, starts, words } = reading;
    const source = sources[line];
    const run = markerRun.exec(box[line].slice(quotePrefix(box[line]).length))?.[1];
    const above = box[line - 1];
    if (source === undefined || run === undefined || above.slice(quotePrefix(above).length).trim() === "") continue;
    const last = starts[line] - 2 - (above.length - above.trimEnd().length);
    const depth = quoteDepth(box[line]);
    if (!words.some(([start, end, heading, quotes]) => quotes === depth && start <= last && (heading ? end > starts[line] : last < end))) continue;
    const markers = run.split(/[ \t]+/).length;
    const started = reading.startedOn(line);
    if (started >= markers || !emptyItemChain(run, markers, parse)) continue;
    found.set(source, started);
    const next = read();
    if (next.startedOn(line + 1) === markers) {
      reading = next;
      line++;
    } else found.delete(source);
  }
  return found;
}

/** A difference (2) line as `ownMarkerReadings` reads it: its offsets, its first marker and how
 *  many markers it holds, the words it stands under, and how many items GFM's reading starts on it;
 *  and its line and the first and last line of the paragraph it stands under in the box's reading,
 *  where the box's reading finds it. */
type ChainLine = Omit<OwnMarkerLine, "own"> & {
  readonly started: number;
  readonly line: number;
  readonly holder?: readonly [first: number, last: number];
};

/** Difference (2)'s lines of `text`: those GFM's reading shows under an item's first paragraph
 *  (`markerLinesUnderWords`), and those that only the box's reading finds (`boxMarkerLines`),
 *  under an item's later paragraph or under words that a lazy line ends, each with the words of
 *  the paragraph it stands under in the box's reading, the blank line the box reads before it
 *  ending that paragraph. Read once per text: every comparison of a case meets the same text. */
function chainLines(text: string, parse: (text: string) => MdNode): readonly ChainLine[] {
  const known = chainsOf.get(text);
  if (known !== undefined) return known.lines;
  const lines = readChainLines(text, parse);
  chainsOf.set(text, { interlocked: interlockedIn(text, parse, lines), lines });
  return lines;
}

/** `chainLines` and `interlockedChains` of each text read so far. */
const chainsOf = new Map<string, { readonly lines: readonly ChainLine[]; readonly interlocked: boolean }>();

function readChainLines(text: string, parse: (text: string) => MdNode): ChainLine[] {
  const gfm = markerLinesUnderWords(text, parse);
  const found = boxMarkerLines(text, parse);
  const lines = text.split("\n");
  const starts: number[] = [];
  const box: string[] = [];
  const sources: (number | undefined)[] = [];
  const boxLine: number[] = [];
  for (const [index, line] of lines.entries()) {
    starts.push(index === 0 ? 0 : starts[index - 1] + lines[index - 1].length + 1);
    if (found.has(index)) {
      box.push(quotePrefix(line).trimEnd());
      sources.push(undefined);
    }
    boxLine.push(box.length);
    box.push(line);
    sources.push(index);
  }
  const boxText = box.join("\n");
  const boxStarts: number[] = [];
  for (let at = 0, index = 0; index < box.length; at += box[index].length + 1, index++) boxStarts.push(at);
  const boxLineOf = (offset: number) => boxStarts.findLastIndex((start) => start <= offset);
  // An item's paragraphs in the box's reading, from their first word: GFM starts a task's words
  // after its box.
  const paragraphs: [start: number, end: number][] = [];
  const visit = (node: MdNode, parent: MdNode | undefined) => {
    const start = node.children?.[0]?.position?.start.offset ?? node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (node.type === "paragraph" && parent?.type === "listItem" && start !== undefined && end !== undefined && start < end) paragraphs.push([start, end]);
    for (const child of node.children ?? []) visit(child, node);
  };
  visit(parse(boxText), undefined);
  const itemStarts = itemStartsOf(parse(text));
  // The paragraph each line the box finds stands under: the one that ends on the line above the
  // blank line the box's reading puts before it.
  const under = (index: number) => {
    const above = boxLine[index] - 2;
    return paragraphs.find(([, end]) => end > boxStarts[above] && end <= boxStarts[above] + box[above].length);
  };
  const chains = [...found.keys()].flatMap((index): ChainLine[] => {
    const from = starts[index];
    const paragraph = under(index);
    const first = paragraph === undefined ? undefined : sources[boxLineOf(paragraph[0])];
    const last = paragraph === undefined ? undefined : sources[boxLineOf(paragraph[1] - 1)];
    const holder = first === undefined || last === undefined ? undefined : ([first, last] as const);
    const known = gfm.find((line) => line.from === from);
    if (known !== undefined) return [{ ...known, line: index, ...(holder === undefined ? {} : { holder }) }];
    if (paragraph === undefined || holder === undefined) return [];
    const words = boxText.slice(...paragraph).split("\n").map((each, at) => (at === 0 ? each : each.slice(quotePrefix(each).length).trimStart())).join("\n");
    const markers = (markerRun.exec(lines[index].slice(quotePrefix(lines[index]).length))?.[1] ?? "").split(/[ \t]+/);
    const to = from + lines[index].length;
    return [{ from, holder, line: index, marker: markers[0], markers: markers.length, started: itemStarts.filter((at) => at >= from && at <= to).length, to, words }];
  });
  const unread = gfm.flatMap((line) => (chains.some((each) => each.from === line.from) ? [] : [{ ...line, line: starts.indexOf(line.from) }]));
  return [...chains, ...unread].sort((left, right) => left.from - right.from);
}

/** Whether two of difference (2)'s lines of `text` (`chainLines`) interlock: a line of one line's
 *  run, that line and the lines of list markers alone right under it, whose empty items the run's
 *  items hold in the box's reading, stands in a paragraph or heading of GFM's that also holds a
 *  line of the paragraph the box reads another line under. Markdown then reads the words the box's
 *  second chain stands under as more words of the first chain's run, so neither line's two
 *  readings are apart from the other's: `- a` / `  - - ` / `  b` / `  - - ` / `  b`, where Markdown
 *  reads the first `b` as words of the item on the first chain's line and the box as `a`'s
 *  paragraph over the second chain; and V1's `  - - ` / `    1. 1.` / `  b`, where Markdown reads
 *  `b` as words of the inner `1.` under the chain. */
export function interlockedChains(text: string, parse: (text: string) => MdNode): boolean {
  chainLines(text, parse);
  return chainsOf.get(text)?.interlocked === true;
}

function interlockedIn(text: string, parse: (text: string) => MdNode, chains: readonly ChainLine[]): boolean {
  if (chains.length < 2) return false;
  const lines = text.split("\n");
  const starts = lineStartsOf(text);
  const lineOf = (offset: number) => starts.findLastIndex((start) => start <= offset);
  const prose: [first: number, last: number][] = [];
  const visit = (node: MdNode) => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if ((node.type === "paragraph" || node.type === "heading") && start !== undefined && end !== undefined) prose.push([lineOf(start), lineOf(end - 1)]);
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(text));
  const chainAt = new Set(chains.map((each) => each.line));
  return chains.some((one) => {
    let last = one.line;
    while (last + 1 < lines.length && !chainAt.has(last + 1) && markerRun.test(lines[last + 1].slice(quotePrefix(lines[last + 1]).length))) last++;
    const runs = prose.filter(([first, end]) => first <= last && one.line <= end);
    return chains.some(({ holder, line }) => line !== one.line && holder !== undefined &&
      runs.some(([first, end]) => holder[0] <= end && first <= holder[1]));
  });
}

/** The first of `ownMarkersUnderWords`, undefined where the text holds none. */
export function ownMarkerUnderWords(text: string, tree: MdNode): OwnMarkerLine | undefined {
  return ownMarkersUnderWords(text, tree)[0];
}

/** Plan v139 (architect 26d74bf8; the parent's scope): the editor's start text for a text whose
 *  difference (2) marker line ends in an item that, in the box's reading, holds a later block, as
 *  `- a` / `  -<TAB>` / `    - kid`. A GFM-seeded editor would start from another tree (a heading
 *  or words of the item above, the later block under that), so the editor starts from the box's:
 *  such a line whose item holds no words of its own has its last marker filled with one space and
 *  `PLACEHOLDER`, which the editor empties before any key (`emptyPlaceholders`). One space puts the
 *  filled item's content where the box's empty item has it, one column past the marker. Plan v254:
 *  the seed ends the filled paragraph with a blank line where the next line would otherwise go on
 *  with it (`Qqq \*`, `Qqq 2.`, `Qqq C`), and a marker line it does not fill, whose item holds its
 *  words on the next line or holds nothing, takes the blank line before it that the box's reading
 *  puts there wherever the seed would otherwise read it as words or an underline, so the seed
 *  starts every such line's items as the box does. Whether the seeded editor then reads as the
 *  box's reading is the baseline's check (`collect`). `offsetIn` maps an offset of `text` to the
 *  seed; `filled` lists the filled lines' starts in the seed. Undefined where no marker line's item
 *  holds a later block: those texts keep the text itself as the editor's seed. */
export function boxReadingSeed(
  text: string,
  parse: (text: string) => MdNode
): { readonly seed: string; readonly offsetIn: (offset: number) => number; readonly filled: readonly number[] } | undefined {
  // The box's reading: the text with a blank line before each marker-only line under words. Each
  // line of `text` is found again there, past the blank lines put in.
  const lines = text.split("\n");
  const lineStart: number[] = [];
  for (let at = 0, index = 0; index < lines.length; at += lines[index].length + 1, index++) lineStart.push(at);
  const spaced = blankBeforeMarkerOnlyLines(text, parse);
  const spacedLines = spaced.split("\n");
  const spacedStart: number[] = [];
  for (let at = 0, index = 0; index < spacedLines.length; at += spacedLines[index].length + 1, index++) spacedStart.push(at);
  const lineIn: number[] = [];
  for (let index = 0, at = 0; index < lines.length && at < spacedLines.length; at++) if (spacedLines[at] === lines[index]) lineIn[index++] = at;
  const itemStarts: { readonly start: number; readonly children: number; readonly words: boolean }[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "listItem" && node.position?.start.offset !== undefined)
      itemStarts.push({ children: node.children?.length ?? 0, start: node.position.start.offset, words: node.children?.[0]?.type === "paragraph" });
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(spaced));
  const chain = markerLinesUnderWords(text, parse).flatMap(({ from, to, markers }) => {
    const line = text.slice(from, to);
    const run = markerRun.exec(line.slice(quotePrefix(line).length));
    const index = text.slice(0, from).split("\n").length - 1;
    const at = lineIn[index];
    if (run === null || at === undefined) return [];
    // The chain's last item in the box's reading, the innermost that starts on that line, holds a
    // later block where it has a child that is no paragraph of its own words.
    const last = itemStarts.filter(({ start }) => start >= spacedStart[at] && start <= spacedStart[at] + spacedLines[at].length).at(-1);
    const markerEnd = quotePrefix(line).length + line.slice(quotePrefix(line).length).indexOf(run[1]) + run[1].length;
    return [{ fill: last !== undefined && last.children > 0 && !last.words, holds: last !== undefined && last.children > 0, index, markerEnd, markers }];
  });
  if (!chain.some(({ holds }) => holds)) return undefined;
  // Each line of the text in the seed: the blank lines put before it, and the line, filled.
  const before = lines.map((): string[] => []);
  const own = [...lines];
  for (const { fill, index, markerEnd } of chain) if (fill) own[index] = `${lines[index].slice(0, markerEnd)} ${PLACEHOLDER}`;
  const layout = () => {
    const starts: number[] = [];
    let at = 0;
    for (const [index, line] of own.entries()) {
      for (const blank of before[index]) at += blank.length + 1;
      starts.push(at);
      at += line.length + 1;
    }
    return { seed: lines.flatMap((_, index) => [...before[index], own[index]]).join("\n"), starts };
  };
  for (const { fill, index, markers } of chain) {
    const { seed, starts } = layout();
    const end = starts[index] + own[index].length;
    const items: MdNode[] = [];
    const collect = (node: MdNode) => {
      const start = node.position?.start.offset;
      if (node.type === "listItem" && start !== undefined && start >= starts[index] && start <= end) items.push(node);
      for (const child of node.children ?? []) collect(child);
    };
    collect(parse(seed));
    const paragraph = items.at(-1)?.children?.[0];
    if (fill && index + 1 < lines.length && paragraph?.type === "paragraph" && (paragraph.position?.end?.offset ?? 0) > end)
      before[index + 1].push(quotePrefix(lines[index + 1]).trimEnd());
    else if (!fill && items.length < markers) before[index].push(quotePrefix(lines[index]).trimEnd());
  }
  const { seed, starts } = layout();
  const filled = chain.flatMap(({ fill, index }) => (fill ? [starts[index]] : []));
  const offsetIn = (offset: number) => {
    const index = lineStart.findLastIndex((start) => start <= offset);
    const column = offset - lineStart[index];
    const fill = chain.find((each) => each.fill && each.index === index);
    return starts[index] + (fill !== undefined && column > fill.markerEnd ? fill.markerEnd + 1 : column);
  };
  return { filled, offsetIn, seed };
}

/** Each text the key met as the box reads it (`boxReadingText`), read once per text. */
const boxTexts = new Map<string, string>();

/** `splitColumnKept` with the split item read as the box reads the text the key met
 *  (`boxReadingText`): under a chain of difference (2) the box may hold the split words in another
 *  item than GFM does, as `b` in `a`'s item under `- a` / `  - - ` / `    1. 1.` / `  b`, where GFM
 *  reads `b` as words of the chain. */
export function boxSplitColumnKept(before: string, offset: number, after: string, caret: number, parse: (text: string) => MdNode): boolean | undefined {
  let box = boxTexts.get(before);
  if (box === undefined) boxTexts.set(before, (box = boxReadingText(before, parse)));
  if (box === before) return splitColumnKept(before, offset, after, caret, parse);
  // Each line of `before` is found again in the box's text, past the blank lines put in.
  const lines = before.split("\n");
  const boxLines = box.split("\n");
  const lineStart = before.lastIndexOf("\n", offset - 1) + 1;
  const line = before.slice(0, lineStart).split("\n").length - 1;
  let start = 0;
  for (let index = 0, at = 0; at < boxLines.length; start += boxLines[at].length + 1, at++)
    if (boxLines[at] === lines[index] && index++ === line) break;
  return splitColumnKept(box, start + offset - lineStart, after, caret, parse);
}

/** How many lines of `text` open with a list marker, of any kind: after the line's quotes and
 *  indent, a marker, then a blank or the line's end. A key that moves an empty item writes the
 *  marker of the list it joins (ruling 6), so the spelling of the marker is not counted. */
function markerLineCount(text: string): number {
  return text.split("\n").filter((line) => listMarkerLine.test(line.slice(quotePrefix(line).length))).length;
}

/** The words of `text`: each run of letters and digits that starts with a letter, so a marker
 *  such as `1.` is none. */
const letterWords = (text: string) => text.match(/\p{L}[\p{L}\p{N}]*/gu) ?? [];

/** The words typed at this stage (`letterWords` of the word shape): none right after the key, and
 *  `Zed` where the typing is unknown, which every word shape holds. */
const typedWords = (compared: Compared) => (compared.afterTyping ? letterWords(compared.typing?.words ?? "Zed") : []);

/** Remove only the given words; used to read a word split by typing (`ChaZedrlie`) as it was. */
const withoutWords = (text: string, words: readonly string[]) =>
  words.reduce((rest, word) => rest.split(word).join(""), text);

/** Whether each word stands in both boxes' items or blocks, optionally after the separately
 *  checked typed words are taken out (triage G2). */
function inBothBoxes(compared: Compared, words: readonly string[], without: readonly string[] = []): boolean {
  const wordsIn = (items: readonly GfmItem[], blocks: readonly Block[]) =>
    withoutWords([...items.map(([own]) => own), ...blocks.map(([, own]) => own)].join("\n"), without);
  const box = wordsIn(compared.textareaItems, compared.textareaBlocks);
  const editor = wordsIn(compared.editorItems, compared.editorBlocks);
  return words.every((word) => box.includes(word) && editor.includes(word));
}

/** The last item at `depth` among the first `before` items: the item that holds a block of that
 *  depth with `before` items ahead of it; -1 where there is none. */
const holderAt = (items: readonly GfmItem[], depth: number, before: number) =>
  items.findLastIndex(([, , itemDepth], index) => index < before && itemDepth === depth);

/** The words a comparison must keep in both boxes (`keptWords`): those of the text the key met,
 *  the typed ones, and whether both boxes hold them all. */
export interface KeptWords {
  readonly words: readonly string[];
  readonly typed: readonly string[];
  readonly kept: boolean;
}

/** The words a comparison must keep under difference (2) (triage G2): every word of the text the
 *  key met, as the newline key left it where it split one (`Cha`, `rlie`: the box's text right
 *  after the key then holds every letter of the text the key met, in order), and every typed word;
 *  and whether both boxes' items or blocks hold them all. */
export function keptWords(compared: Compared): KeptWords {
  const { beforeKey, read, readBlocks } = compared;
  const typed = typedWords(compared);
  const afterKey = compared.afterTyping ? compared.beforeTyping?.text ?? compared.atKey?.textareaText : compared.textareaText;
  const letters = (text: string) => (text.match(/\p{L}/gu) ?? []).join("");
  const source = compared.key === "Enter" && afterKey !== undefined && letters(afterKey) === letters(beforeKey) ? afterKey : beforeKey;
  const words = letterWords([...read(source).map(([own]) => own), ...readBlocks(source).map(([, own]) => own)].join("\n"));
  return { kept: inBothBoxes(compared, typed) && inBothBoxes(compared, words, typed), typed, words };
}

/** Difference (2), spec v72: the marker chain and the holder's words may split, join or nest
 *  differently under the two readings. All pre-key words and all typed words stay in both.
 *  Collapse only that run; every other item's words, parent place, depth and task state, and
 *  every other block, must still match. Triage G2–G8 name the individual boundaries below. */
function ownMarkerReadings(compared: Compared, line: ChainLine): boolean {
  const { beforeKey, textareaText, editorItems, editorBlocks, read, readBlocks, parse } = compared;
  const typed = typedWords(compared);
  const beforeItems = read(beforeKey);
  const beforeBlocks = readBlocks(beforeKey);
  const afterKey = compared.afterTyping
    ? compared.beforeTyping?.text ?? compared.atKey?.textareaText
    : textareaText;
  if (!keptWords(compared).kept) return false;
  // The marker line's markers as the editor holds them. The first that CommonMark reads as a word
  // is the line's own marker, or, where CommonMark already starts items on the line, the first
  // marker after them, a word of the item it finds there (plan v250: `- -` and `1. -`).
  const lineSource = beforeKey.slice(line.from, line.to);
  const markerWords = (markerRun.exec(lineSource.slice(quotePrefix(lineSource).length))?.[1] ?? line.marker)
    .split(/[ \t]+/).map((marker) => (marker === "*" ? "\\*" : marker));
  const asWord = markerWords[line.started] ?? markerWords[0];
  // G6: R7's Enter on this empty marker line may remove its marker and add blank separators,
  // but may change no other nonblank line. No other loss of a marker line is excused.
  const nonblank = (text: string) => text.split("\n").filter((each) => each.slice(quotePrefix(each).length).trim() !== "").join("\n");
  const removed = compared.key === "Enter" && line.markers === 1 && afterKey !== undefined &&
    nonblank(afterKey) === nonblank(`${beforeKey.slice(0, line.from)}${beforeKey.slice(line.to)}`);
  if (markerLineCount(textareaText) < markerLineCount(beforeKey) - Number(removed)) return false;
  const starts = itemStartsOf(parse(beforeKey));
  const lineItem = line.started === 0 ? -1 : starts.findLastIndex((at) => at >= line.from && at <= line.to);
  const holderBefore = starts.findLastIndex((at) => at < line.from);
  // The holder's words are its paragraph's as GFM reads the text the key met, the later lines
  // that Markdown reads as more of them included (`2. C` under `- A` / `  1. `, an item with a
  // number other than 1 that Markdown reads as words of the item above). Where CommonMark finds an
  // item on the line, the words it reads there, those of any line that continues them included
  // (`2. C` under `- -`), are run words too.
  const holderParagraph = beforeItems[holderBefore]?.[0] ?? "";
  const lineParagraph = lineItem === -1 ? "" : beforeItems[lineItem][0];
  const holderWords = [...letterWords(line.words), ...letterWords(holderParagraph), ...letterWords(lineParagraph)];
  // The list markers that the editor may hold as words where the box holds them as markers: the
  // marker line's own, and those GFM read as words in those words of the text the key met (`2.`),
  // each as often as either holds it.
  const markerWordsOf = (words: string) => proseWords(words).split(" ").filter((each) => markerWord.test(each));
  const paragraphMarkers = [...markerWordsOf(holderParagraph), ...markerWordsOf(lineParagraph)];
  const timesIn = (words: readonly string[], word: string) => words.filter((each) => each === word).length;
  const readAsWords = [...new Set([...markerWords, ...paragraphMarkers])].flatMap((word) =>
    Array<string>(Math.max(timesIn(markerWords, word), timesIn(paragraphMarkers, word))).fill(word));
  const runWords = [...typed, ...holderWords];
  const onlyWords = (words: string, allowed: readonly string[]) => !/\p{L}/u.test(withoutWords(words, allowed));
  // G3: typing alone adds an item to the run only when it holds no other words; `ZedCharlie`
  // and `ChaZedrlie` stay Charlie's own item, outside the run.
  const inRun = (words: string) => holderWords.some((word) => words.includes(word)) ||
    (typed.some((word) => words.includes(word)) && onlyWords(words, runWords));
  // G7': a lifted empty item may adopt its holder's later paragraph as its first words.
  // Count that adjacent item as the very same paragraph, not as unrelated new item words.
  const adopted = compared.key !== "Shift-Tab" ? [] : beforeBlocks.filter(([kind, , , depth, , count]) =>
    kind === "paragraph" && holderAt(beforeItems, depth, count) === holderBefore);
  // Each typed word with its shape's own syntax right around it (the shape's characters that are
  // no blank, between it and the next word or the shape's end), each written as is, escaped, or
  // read as syntax and so absent; blanks between them may go too. A line break between two typed
  // words is syntax the person typed or pasted (plan v143 decision A): a blank in the box, and in
  // the editor maybe a hard break.
  const shape = compared.typing?.words ?? "Zed";
  const syntaxClass = (between: string) => {
    const characters = [...new Set(between.replace(/\s/g, ""))].map((each) => each.replace(/[\\\]^-]/g, "\\$&")).join("");
    const pieces = [...(characters === "" ? [] : [`\\\\?[${characters}]`]), ...(between.includes("\n") ? [escapeRegExp(HARD_BREAK)] : [])];
    return pieces.length === 0 ? "" : `(?:${pieces.join("|")}| )*`;
  };
  const typedSpans = typed.map((word, index) => {
    const at = shape.indexOf(word);
    const previous = index === 0 ? 0 : shape.indexOf(typed[index - 1]) + typed[index - 1].length;
    const next = index + 1 < typed.length ? shape.indexOf(typed[index + 1], at + word.length) : shape.length;
    return new RegExp(`${syntaxClass(shape.slice(previous, at))}${escapeRegExp(word)}${syntaxClass(shape.slice(at + word.length, next))}`, "g");
  });
  // A span that took a blank at its edge leaves one, so the words on its two sides stay apart
  // (`**Zed**-` is the run's words and then the marker `-`).
  const withoutTyped = (text: string) =>
    typedSpans.reduce((rest, span) => rest.replace(span, (taken) => (/^\s|\s$/.test(taken) ? " " : "")), text);
  // The editor holds that marker as a word, not only as the typed words' own syntax (`- Zed`), in
  // an item's first paragraph or in a later one that a pasted blank line made (`Zed` / blank /
  // `More-`); or a `-` line underlines the words above as a heading.
  const headed = line.marker === "-" && editorBlocks.some(([kind]) => kind.startsWith("heading-"));
  const heldAsWord = editorItems.some(([words]) => withoutTyped(words).includes(asWord)) ||
    editorBlocks.some(([kind, words]) => kind === "paragraph" && withoutTyped(words).includes(asWord));
  if (!headed && !heldAsWord) return false;
  const withRun = (sourceItems: readonly GfmItem[], sourceBlocks: readonly Block[], editor: boolean) => {
    const items = sourceItems.map((item) => item);
    const blocks = sourceBlocks.map((block) => block);
    if (!editor) {
      let next = items.findIndex(([own]) => holderWords.some((word) => own.includes(word))) + 1;
      for (const [, own, , , quotes] of adopted) {
        const item = items[next];
        if (next === 0 || item === undefined || proseWords(item[0]) !== proseWords(own) ||
          item[2] !== beforeItems[holderBefore]?.[2]) break;
        items[next] = ["", item[1], item[2], item[3]];
        const at = blocks.findIndex(([, , , , , count]) => count >= next + 1);
        blocks.splice(at === -1 ? blocks.length : at, 0, ["paragraph", own, "", item[2], quotes, next + 1]);
        next++;
      }
    }
    const words = items.map(([own]) => proseWords(editor ? own.split(asWord).join("") : own));
    const raw = items.map(([own]) => proseWords(own));
    const headings = new Map<number, number>();
    for (const [index, [kind, own, parent, depth, , count]] of blocks.entries()) {
      const holder = holderAt(items, depth, count);
      if (kind.startsWith("heading-") && parent !== null && holder !== -1) {
        headings.set(index, holder);
        // A task's box at the start of the words the editor holds as a heading is a word of that
        // heading there (`## \[ ] Alpha`), and the box the box reads on the holder: the heading's
        // item, whatever words the editor's Enter or typing put before the heading in it.
        const [holderOwn, holderParent, holderDepth, holderChecked] = items[holder];
        const box = editor && holderChecked === null ? /^\[([ xX])\][ \t]+/.exec(own) : null;
        const heading = box === null ? own : own.slice(box[0].length);
        if (box !== null) items[holder] = [holderOwn, holderParent, holderDepth, box[1] !== " "];
        words[holder] = proseWords(`${words[holder]} ${heading}`);
        raw[holder] = proseWords(`${raw[holder]} ${heading}`);
      }
    }
    let from = words.findIndex(inRun);
    if (from === -1) return undefined;
    const holderIndex = from;
    // G3: the run is the holder and the items right around it that are run items or empty, or,
    // after it, hold list markers alone, which the editor holds as words of the chain (`- 2.` of
    // `dash-chain`, plan v250; those markers are checked as words below); an item past another
    // item's words, such as the new item that the key made after `Charlie` and typing filled,
    // stays outside it.
    let to = from;
    while (to + 1 < words.length && (withoutMarkerWords(words[to + 1]) === "" || inRun(words[to + 1]))) to++;
    while (from > 0 && words[from - 1] === "") from--;
    if (!onlyWords(words.slice(from, to + 1).join(""), runWords)) return undefined;
    // G7: a run item's later paragraph that holds a typed word and no word but the run's is part
    // of the run, its words at their place among the run's: typed words after a typed or pasted
    // blank line, and a word of the marker line's item that the editor holds after them
    // (`Zed` / blank / `More- 2. C`).
    const joined = new Set<number>();
    for (const [index, [kind, own, , blockDepth, , count]] of blocks.entries()) {
      const holder = holderAt(items, blockDepth, count);
      if (kind !== "paragraph" || holder < from || holder > to || !typed.some((word) => own.includes(word)) || !onlyWords(own, runWords))
        continue;
      joined.add(index);
      const at = Math.min(count - 1, to);
      raw[at] = proseWords(`${raw[at]} ${own}`);
    }
    // The run's own words in order, marks and punctuation kept, with only the typed words and
    // their shape's syntax taken out and every list marker held as a word apart (`markers`), and
    // the holder's box.
    const own = withoutTyped(raw.slice(from, to + 1).filter((each) => each !== "").join(" "));
    const text = withoutMarkerWords(proseWords(own));
    const markers = markerWordsOf(own);
    // G4: identify a parent by its place, including an empty parent or one holding just a marker
    // word. Its words are checked on the parent itself, not used as its identity.
    const parentOf = (index: number) => index === -1 ? null :
      from <= index && index <= to ? "<run>" : `<item:${index > to ? index - (to - from) : index}>`;
    const depth = Math.min(...items.slice(from, to + 1).map(([, , itemDepth]) => itemDepth));
    // The run's items stand at other depths in the two readings, and what a key moves with one of
    // them moves with it (R2): read `nested`, an item or a block that a run item holds, directly
    // or through other items, stands as deep below the run as below that run item (`C` and the
    // code under the box's lifted empty item and under the editor's lifted `-` item).
    const runHolder = (index: number) => {
      let at = index;
      while (at !== -1 && (at < from || at > to)) at = holderAt(items, items[at][2] - 1, at);
      return at;
    };
    const placed = (nested: boolean) => {
      const depthOf = (ownDepth: number, holder: number) => {
        const at = nested ? runHolder(holder) : -1;
        return at === -1 ? ownDepth : depth + ownDepth - items[at][2];
      };
      const runItems = items.flatMap(([own, , itemDepth, checked], index): GfmItem[] => {
        if (index === from) return [["<run>", null, depth, null]];
        const holder = holderAt(items, itemDepth - 1, index);
        return index > from && index <= to ? [] : [[own, parentOf(holder), depthOf(itemDepth, holder), checked]];
      });
      const runBlocks = blocks.flatMap(([kind, own, , blockDepth, quotes, count], index): Block[] => {
        const holder = holderAt(items, blockDepth, count);
        if ((headings.has(index) && from <= holder && holder <= to) || joined.has(index)) return [];
        const before = count <= from ? count : count <= to + 1 ? from + 1 : count - (to - from);
        return [[kind, own, parentOf(holder), depthOf(blockDepth, holder), quotes, before]];
      });
      return { blocks: runBlocks, items: runItems };
    };
    return { ...placed(false), checked: items[holderIndex][3], from, depth, markers, nested: placed(true), text };
  };
  const editor = withRun(editorItems, editorBlocks, true);
  if (editor === undefined) return false;
  // List markers held as words: the box's are among the editor's, and each other one the editor
  // holds is a marker that GFM read as a word in the text the key met: the marker line's own, or
  // a later line's number (`2.`), which typed words can also join to the box's item.
  const take = (words: string[], word: string) => {
    const at = words.indexOf(word);
    if (at !== -1) words.splice(at, 1);
    return at !== -1;
  };
  // G8, spec v72: only a caret key on the marker line may move the editor's holder by one
  // level while the box moves its empty item. Outside that source line the key's text is fixed.
  const keyLines = afterKey?.split("\n");
  const beforeLines = beforeKey.split("\n");
  const markerLine = beforeKey.slice(0, line.from).split("\n").length - 1;
  const onMarkerLine = compared.scope !== "selection" && keyLines !== undefined &&
    keyLines.length === beforeLines.length && keyLines[markerLine] !== beforeLines[markerLine] &&
    beforeLines.every((each, index) => index === markerLine || each === keyLines[index]);
  const step = compared.key === "Shift-Tab" ? -1 : compared.key === "Tab" ? 1 : 0;
  // Where the key changed the marker line, it moved the run's own items, and what each holds
  // moved with it (`nested`); so where a Tab sank later items of the list the box reads the empty
  // item in under that item, each at the column the model's plain move pins (`boxEmptySink`): the
  // editor holds the first of them as the first item of its list and changes nothing (R7 (2)).
  // Where the key left that line and sank nothing under it, a later item keeps its depth.
  const runMoved = (keyLines !== undefined && keyLines[markerLine] !== beforeLines[markerLine]) || compared.boxEmptySink !== undefined;
  const held = codeHeldLines(beforeKey, parse);
  const readsAsEditor = (text: string) => {
    const spaced = blankBeforeMarkerOnlyLines(text, parse);
    const edited = codeHeldEdit(held, spaced, parse);
    return [spaced, ...(edited === undefined ? [] : [edited])].some((boxText) => {
      const box = withRun(read(boxText), readBlocks(boxText), false);
      if (box === undefined || box.text !== editor.text || box.checked !== editor.checked) return false;
      const spare = [...editor.markers];
      const allowed = [...readAsWords];
      if (!box.markers.every((word) => take(spare, word)) || !spare.every((word) => take(allowed, word))) return false;
      if (onMarkerLine && step !== 0 && box.depth === beforeItems[holderBefore]?.[2] && editor.depth === box.depth + step)
        box.items[box.from] = ["<run>", null, editor.depth, null];
      return (sameItems(box.items, editor.items) && sameBlocks(box.blocks, editor.blocks)) ||
        (runMoved && sameItems(box.nested.items, editor.nested.items) && sameBlocks(box.nested.blocks, editor.nested.blocks));
    });
  };
  // Typed words that also join later content of their item, which difference (3) lets the box's
  // paragraph take in, read with its one edit as well (`typedJoinedEdit`). Either is also read
  // with each empty item that Dispatch read as words before the key, where it held indented code
  // open, as those words again (`codeHeldEdit`).
  const joined = typedJoinedEdit(compared);
  return readsAsEditor(textareaText) || (joined !== undefined && readsAsEditor(joined));
}

/** A line's list markers and quotes, without the blanks between them. */
const structureTokens = (line: string) => (LINE_STRUCTURE.exec(line)?.[0] ?? "").replace(/[ \t]/g, "");

/** The offset in `line` of the marker that ends a line of quotes and list markers alone, after
 *  which only blanks stand; undefined for any other line. */
const emptyMarkerAt = (line: string) => {
  const end = MARKER_LINE_END.exec(line);
  return end === null ? undefined : end[1].length;
};

/** The offset at which each line of `text` starts. */
function lineStartsOf(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts;
}

/** The lines of the text the key met, by their list markers and quotes (`structureTokens`), that
 *  end in an empty item's marker which Dispatch read as words, because the line follows indented
 *  code, with only blank lines between, that its readers still held open there. Read once per
 *  text. */
function codeHeldLines(text: string, parse: (text: string) => MdNode): readonly string[] {
  const known = codeHeldOf.get(text);
  if (known !== undefined) return known;
  const lines = text.split("\n");
  const starts = lineStartsOf(text);
  const tree = parse(text);
  const items = itemStartsOf(tree);
  const codeEnds: number[] = [];
  const visit = (node: MdNode) => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (node.type === "code" && start !== undefined && end !== undefined && !/^[ \t>]*(?:```|~~~)/.test(text.slice(starts.findLastIndex((at) => at <= start), start + 3)))
      codeEnds.push(starts.findLastIndex((at) => at <= end - 1));
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  const held = lines.flatMap((line, index) => {
    const marker = emptyMarkerAt(line);
    if (marker === undefined || items.includes(starts[index] + marker)) return [];
    let above = index - 1;
    while (above >= 0 && lines[above].slice(quotePrefix(lines[above]).length).trim() === "") above--;
    return codeEnds.includes(above) ? [structureTokens(line)] : [];
  });
  codeHeldOf.set(text, held);
  return held;
}

/** `codeHeldLines` of each text read so far. */
const codeHeldOf = new Map<string, readonly string[]>();

/** `text`, the box's reading after the key, with the marker of each of `held`'s lines escaped
 *  where that reading starts an item at it: Dispatch read that marker as words before the key,
 *  where its readers held indented code open, the key brought Dispatch to the box's reading, and
 *  the editor keeps the words it read. The line is found by its list markers and quotes, once;
 *  undefined where no line takes the edit. A line that Dispatch read before the key as the box
 *  does is no line of `held`, so it takes none. */
function codeHeldEdit(held: readonly string[], text: string, parse: (text: string) => MdNode): string | undefined {
  if (held.length === 0) return undefined;
  const lines = text.split("\n");
  const starts = lineStartsOf(text);
  const items = itemStartsOf(parse(text));
  const edited = [...lines];
  for (const tokens of held) {
    const at = lines.flatMap((line, index) => (structureTokens(line) === tokens && emptyMarkerAt(line) !== undefined ? [index] : []));
    const marker = at.length === 1 ? emptyMarkerAt(lines[at[0]]) : undefined;
    if (marker !== undefined && items.includes(starts[at[0]] + marker)) edited[at[0]] = `${lines[at[0]].slice(0, marker)}\\${lines[at[0]].slice(marker)}`;
  }
  const result = edited.join("\n");
  return result === text ? undefined : result;
}

/** `text` with one blank line, holding the typed line's quotes, right after the line that holds
 *  `at`; undefined when that line is the last. */
function blankAfterLine(text: string, at: number): string | undefined {
  const end = text.indexOf("\n", at);
  if (end === -1) return undefined;
  const start = text.lastIndexOf("\n", at - 1) + 1;
  return `${text.slice(0, end)}\n${quotePrefix(text.slice(start, end)).trimEnd()}${text.slice(end)}`;
}

/** Difference (3)'s one edit for words typed in an item whose first paragraph was empty, right
 *  before a line of the item's later content that their paragraph takes in: the blank line that
 *  splits them from that content. That line is a paragraph's, or one that a paragraph can
 *  continue on (spec v94), indented code or a list that starts at a number other than 1; a bullet
 *  or a list that starts at 1 interrupts a paragraph, so typing joins it to none. Undefined
 *  otherwise. */
function typedJoinedEdit({ textareaText, typedAt, typing }: Pick<Compared, "textareaText" | "typedAt" | "typing">): string | undefined {
  if (typedAt === undefined) return undefined;
  // Only words typed as a plain item's first words. Task items must keep the paragraph boundary,
  // under (3)'s task exception.
  const lineStart = textareaText.lastIndexOf("\n", typedAt - 1) + 1;
  if (!markerRightBeforeWords.test(textareaText.slice(lineStart, typedAt))) return undefined;
  // The item's first paragraph was empty: from the typed words on, its line holds only the
  // typed words' first line.
  const nextStart = textareaText.indexOf("\n", typedAt) + 1;
  if (nextStart === 0) return undefined;
  const shape = typing?.words ?? "Zed";
  if (textareaText.slice(typedAt, nextStart - 1).trimEnd() !== shape.slice(shape.indexOf("Zed")).split("\n")[0].trimEnd()) return undefined;
  const nextEnd = textareaText.indexOf("\n", nextStart);
  const next = textareaText.slice(nextStart, nextEnd === -1 ? undefined : nextEnd);
  const nextWords = next.slice(quotePrefix(next).length);
  const number = /^[ \t]*(\d{1,9})[.)](?:[ \t]|$)/.exec(nextWords)?.[1];
  if (nextWords.trim() === "" || (listMarkerLine.test(nextWords) && (number === undefined || Number(number) === 1))) return undefined;
  return blankAfterLine(textareaText, typedAt);
}

/** Difference (3)'s one edit for words typed in an item whose first paragraph was empty, right
 *  before the label of a footnote definition that is the item's first block on its marker line,
 *  where Tab or Shift+Tab left the caret (`- ‸[^1]: - a`): the box joins the words to the label,
 *  which then reads as words, where the editor keeps them as the item's own paragraph before the
 *  definition. The edit puts the label on a line of its own at the item's content column. Typing
 *  must have put the words in at that caret alone, and GFM must read the definition as the
 *  item's first block there before typing. Undefined otherwise. */
function typedBeforeLabelEdit({ beforeTyping, parse, textareaText }: Pick<Compared, "beforeTyping" | "parse" | "textareaText">): string | undefined {
  if (beforeTyping === undefined) return undefined;
  const { caret, text } = beforeTyping;
  const typed = textareaText.length - text.length;
  if (typed <= 0 || textareaText.slice(0, caret) !== text.slice(0, caret) || textareaText.slice(caret + typed) !== text.slice(caret)) return undefined;
  if (textareaText.slice(caret, caret + typed).includes("\n")) return undefined;
  const lineStart = text.lastIndexOf("\n", caret - 1) + 1;
  const lead = text.slice(lineStart, caret);
  if (!markerRightBeforeWords.test(lead)) return undefined;
  let opens = false;
  const visit = (node: MdNode) => {
    if (node.type === "listItem" && node.children?.[0]?.type === "footnoteDefinition" && node.children[0].position?.start.offset === caret) opens = true;
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(text));
  if (!opens) return undefined;
  const quotes = quotePrefix(lead);
  return `${textareaText.slice(0, caret + typed)}\n${quotes}${" ".repeat(widthOf(lead) - widthOf(quotes))}${text.slice(caret)}`;
}

/** The start of each list item GFM reads in `tree`, with the start of each paragraph that is its
 *  second block, after a first paragraph or a box GFM takes off that paragraph. */
function laterParagraphsByItem(tree: MdNode): Map<number, number> {
  const later = new Map<number, number>();
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      const item = node.position?.start.offset;
      const children = node.children ?? [];
      const paragraph = children.findIndex((child, index) => index > 0 && child.type === "paragraph");
      const start = paragraph === -1 ? undefined : children[paragraph].position?.start.offset;
      if (item !== undefined && start !== undefined && children.slice(0, paragraph).every((child) => child.type === "paragraph"))
        later.set(item, start);
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return later;
}

/** The kept-box branch's parsed paragraph boundary, at one task's marker. */
export function keptBoxAt(text: string, tree: MdNode, markerAt: number): boolean {
  const start = text.lastIndexOf("\n", markerAt - 1) + 1;
  const end = text.indexOf("\n", markerAt);
  const line = text.slice(start, end === -1 ? undefined : end);
  return boxAloneLead.test(line.slice(quotePrefix(line).length)) && laterParagraphsByItem(tree).has(markerAt);
}

/** For a task item whose first paragraph is empty before a later paragraph of the same item
 *  (difference (3)): `text`, the textarea's text, as the editor stores it. Each such item has a
 *  task's box alone on its marker line (`boxAloneLead`: the box, then blanks or the line's end),
 *  and one or more blank lines of the same quotes and then a paragraph of that item follow. GFM's
 *  tree `tree` must hold both the list item and that later paragraph, so a heading, code, HTML,
 *  a table, a break, a definition or literal text cannot pass by its characters alone. The edit
 *  for each: the box and the blank lines dropped, and the paragraph's first line, without its
 *  quotes and indent, on the marker line after the marker's padding. GFM reads the box as words
 *  until words follow it; the editor's stored Markdown writes the empty task with no box and that
 *  paragraph as its first. Undefined where the text holds no such item. */
function keptBoxesEdit(text: string, tree: MdNode): string | undefined {
  const lines = text.split("\n");
  const starts: number[] = [];
  for (let at = 0, index = 0; index < lines.length; at += lines[index].length + 1, index++) starts.push(at);
  const later = laterParagraphsByItem(tree);
  const rest = (at: number) => lines[at].slice(quotePrefix(lines[at]).length);
  let changed = false;
  for (let index = lines.length - 1; index >= 0; index--) {
    const lead = boxAloneLead.exec(rest(index));
    if (lead === null) continue;
    const depth = quoteDepth(lines[index]);
    let next = index + 1;
    while (next < lines.length && quoteDepth(lines[next]) === depth && rest(next).trim() === "") next++;
    if (next === index + 1 || next === lines.length || quoteDepth(lines[next]) !== depth) continue;
    const words = rest(next);
    const indent = /^[ \t]*/.exec(words)?.[0].length ?? 0;
    const markerIndent = /^[ \t]*/.exec(lead[1])?.[0].length ?? 0;
    const item = starts[index] + quotePrefix(lines[index]).length + markerIndent;
    const paragraph = starts[next] + quotePrefix(lines[next]).length + indent;
    if (later.get(item) !== paragraph) continue;
    lines.splice(index, next - index + 1, quotePrefix(lines[index]) + lead[1] + words.slice(indent));
    changed = true;
  }
  return changed ? lines.join("\n") : undefined;
}

export const NAMED: readonly NamedDifference[] = [
  {
    number: 1,
    id: "box-only",
    reason:
      "an empty task cannot be written in Markdown: the server writes it as a plain `- `, with no box",
    test: ({ textareaItems, editorItems, docItems }) => onlyEmptyBoxes(textareaItems, editorItems, docItems),
  },
  {
    number: 2,
    id: "tab-empty-under-words",
    reason:
      "while an empty item directly under an item's words stays empty, the editor writes a blank line before it and drops it once words are typed, where the box leaves no blank line; and a line of one or more list markers directly under an item's words is the empty items Tab writes there in the box and words of the item above or of an item Markdown already finds on that line (or, for `-`, a heading underline) in Markdown and the editor, so a key on that line, on the item above or on a later item of the list in which the box reads the empty item (spec v72), and words typed on either line, act on the two readings, every word kept in both",
    comparesBlocks: true,
    test: (compared) => {
      const { beforeKey, textareaText, textareaItems, editorItems, editorBlocks, parse, read, readBlocks } = compared;
      // An empty item directly under words, whichever key or typing left it there (plan v139,
      // architect 26d74bf8): a blank line before each marker-only line.
      if (!sameItems(textareaItems, editorItems)) {
        const spaced = blankBeforeMarkerOnlyLines(textareaText, parse);
        if (spaced !== textareaText && sameItems(read(spaced), editorItems) && sameBlocks(readBlocks(spaced), editorBlocks))
          return true;
      }
      // Lines of one or more list markers stood directly under an item's words in the text the
      // key met, their markers alone a chain of empty items (S1, S2, triage G1), as GFM's reading
      // shows them or as only the box reads them (`chainLines`): the two readings of any of them,
      // every word kept.
      return chainLines(beforeKey, parse).some((line) => ownMarkerReadings(compared, line));
    },
  },
  {
    number: 3,
    id: "typed-after-blank-paragraph",
    reason:
      "Markdown cannot write an empty first paragraph before a second paragraph, so typed words join the later paragraph, or the lines of a later list that starts at a number other than 1 or of indented code, which cannot interrupt a paragraph, or the label of a footnote definition that follows them on the item's marker line, which then reads as words; and a task item whose first paragraph is empty before a later paragraph of it keeps the box the person wrote, which Markdown reads as words until words follow it, where the editor's stored Markdown drops the box and the blank line and writes that paragraph as the item's first",
    comparesBlocks: true,
    test: (compared) => {
      const { textareaText, textareaItems, editorItems, editorBlocks, docItems, parse, read, readBlocks } = compared;
      // A task item whose first paragraph is empty before a later paragraph of it: the box the
      // person wrote and the blank line it keeps, which the editor's writer drops (`keptBoxesEdit`).
      const stored = keptBoxesEdit(textareaText, parse(textareaText));
      if (stored !== undefined && sameBlocks(readBlocks(stored), editorBlocks)) {
        const storedItems = read(stored);
        if (sameItems(asTasks(textareaItems), docItems) && sameItems(storedItems, editorItems)) return true;
        // The same kept box where the key or typed words left another empty task elsewhere: the
        // editor's document holds every task the textarea holds, and after the kept-box edit only
        // empty tasks' boxes differ (difference (1)'s Markdown limit). Every word, item, depth and
        // other block must still read alike.
        if (sameItems(textareaItems, docItems) && onlyEmptyBoxes(storedItems, editorItems, docItems)) return true;
      }
      // The newline key, Tab or Shift-Tab, each of which can leave an empty item over its later
      // blocks, on the lines under its marker: the one edit.
      const spaced = typedJoinedEdit(compared) ?? typedBeforeLabelEdit(compared);
      return spaced !== undefined && sameItems(read(spaced), editorItems) && sameBlocks(readBlocks(spaced), editorBlocks);
    },
  },
  {
    number: 4,
    id: "bare-marker-typed",
    reason:
      "a bare marker, or an empty item's marker followed by a tab, has no editor state: the editor writes one space; the textarea keeps the tab, so typed words can start past the empty item's content column and make an item under it its sibling",
    comparesBlocks: true,
    test: (compared) => {
      const { shape, afterTyping, textareaText, typedAt, editorItems, editorBlocks, read, readBlocks } = compared;
      if (!afterTyping || typedAt === undefined) return false;
      // The tab spelling (spec v71): the one edit is that empty item's padding as one space.
      const tabbed = tabPaddingEdit(compared);
      if (tabbed !== undefined)
        return sameItems(read(tabbed), editorItems) && sameBlocks(readBlocks(tabbed), editorBlocks);
      if (shape !== "empty-bare") return false;
      const lineStart = textareaText.lastIndexOf("\n", typedAt - 1) + 1;
      if (!textareaText.startsWith("Zed", typedAt) || !markerRightBefore.test(textareaText.slice(lineStart, typedAt)))
        return false;
      // The one edit for a bare marker: the space the editor writes after it.
      const spaced = `${textareaText.slice(0, typedAt)} ${textareaText.slice(typedAt)}`;
      return sameItems(read(spaced), editorItems) && sameBlocks(readBlocks(spaced), editorBlocks);
    },
  },
  {
    number: 5,
    id: "split-space-in-mark",
    reason:
      "the box splits a mark at a blank with the blank outside the mark, so the editor's item keeps a blank inside the mark that the box's has outside it, and the word typed after the new marker carries no mark where the editor's carries it; a soft line break inside marked words, which the editor holds as a space, is such a blank",
    test: (compared) => {
      const { key, afterTyping, keyCaret, atKey, read } = compared;
      if (key !== "Enter" || keyCaret === undefined || atKey === undefined) return false;
      const marked = (kinds: readonly string[]) => kinds.filter((kind) => SPLIT_MARKS.includes(kind));
      // Right before a blank inside marked words, the new item's words open with it; right after
      // one, the split item's words close with it.
      const trims: Trims = {
        closing: keyCaret.blankBefore && marked(keyCaret.marksBefore).length > 0,
        opening: keyCaret.blank && marked(keyCaret.marks).length > 0,
      };
      if (!trims.opening && !trims.closing) return false;
      const splitMarks = [
        ...new Set([
          ...(trims.opening ? marked(keyCaret.marks) : []),
          ...(trims.closing ? marked(keyCaret.marksBefore) : []),
        ]),
      ];
      // Right after the key the boxes split alike. After typing, where the writer lost the mark
      // at the key (it wrote the delimiters beside Unicode whitespace, which GFM reads as text;
      // counted then as the editor's defect), the editor's own document right after the key
      // stands in for its stored Markdown: the typed words have since given the mark back.
      const box = read(atKey.textareaText);
      const splitAlike =
        splitAtKey(box, read(atKey.editorMarkdown), trims) ||
        (afterTyping && atKey.editorDocItems !== undefined && splitAtKey(box, atKey.editorDocItems, trims));
      if (!splitAlike) return false;
      return !afterTyping || zedUnmarked(compared, splitMarks, trims);
    },
  },
  {
    number: 6,
    id: "typed-at-address-edge",
    reason:
      "in the editor a link is a mark over words that keeps its own address, so words typed at an edge of an autolink, a bare web address, or a collapsed or shortcut reference link join the link and its address stays; in the box the address or the reference is the link's syntax, so typed words stand outside the link or change a bare address",
    test: (compared) => {
      const { afterTyping, beforeTyping, editorMarkdown, parse } = compared;
      if (!afterTyping || beforeTyping === undefined) return false;
      const { text, caret } = beforeTyping;
      const tree = parse(text);
      const node = linkAtEdge(text, tree, caret);
      const pieces = itemLeavesAt(text, parse, caret)?.pieces;
      const start = node?.position?.start.offset;
      const end = node?.position?.end?.offset;
      if (node === undefined || pieces === undefined || start === undefined || end === undefined) return false;
      // Words typed at the start of a bare address that ends in a backslash before a line break
      // end the address in the box, where that backslash then makes a hard break: read the box
      // with the backslash GFM's address takes (`addressBackslashEdit`).
      const edited = addressBackslashEdit(compared);
      const box =
        edited === undefined ? compared : { ...compared, textareaItems: compared.read(edited), textareaText: edited };
      const span = typedSpan(compared, box.textareaText);
      const link = {
        bare: node.type === "link" && text[start] !== "<",
        from: charactersBefore(pieces, start),
        mark: `link:${addressOf(node, definitionsOf(tree))}`,
        to: charactersBefore(pieces, end),
      };
      return (
        span !== undefined &&
        JSON.stringify(plainItems(box, box.textareaText)) === JSON.stringify(plainItems(box, editorMarkdown)) &&
        onlyLinkAroundZed(box, span, link)
      );
    },
  },
  {
    number: 7,
    id: "typed-at-person-caret",
    reason:
      "Tab and Shift+Tab keep the person's caret where the person put it, a mark's edge included, so words typed there take whichever side of the edge each box keeps; their marks are not compared",
    test: (compared) =>
      compared.key !== "Enter" &&
      compared.scope === "caret" &&
      compared.afterTyping &&
      compared.personCaret?.kept === true &&
      compared.personCaret.where === "edge" &&
      typedAtEdgeAlike(compared),
  },
  {
    number: 8,
    id: "typed-in-delimiters",
    reason:
      "Tab and Shift+Tab keep the person's caret inside a mark's delimiters, at the edge of a delimiter run whose opening or closing the typed characters change, or inside a construct the editor holds as one unit, so words typed there change the syntax itself or stand inside the unit; only the items, their depths and their boxes are compared, and every other block with its holder taken by its place",
    comparesBlocks: true,
    test: (compared) => {
      if (compared.key === "Enter" || compared.scope !== "caret" || !compared.afterTyping) return false;
      if (compared.personCaret?.kept !== true) return false;
      // Inside a delimiter run or a unit; or at the edge of a run whose opening or closing the
      // typed characters change (`runTurned`), as `Zed` typed before `**[` leaves `**` literal.
      const where = compared.personCaret.where;
      if (where !== "inside" && where !== "unit" && !runTurned(compared)) return false;
      const shape = (items: readonly GfmItem[]) => items.map(([, , depth, checked]) => [depth, checked]);
      if (JSON.stringify(shape(compared.textareaItems)) !== JSON.stringify(shape(compared.editorItems))) return false;
      // A block names its holder by the holder's words, which the typed characters change; with
      // the items' depths alike, the holder's place is the same item in both.
      const byPlace = (items: readonly GfmItem[], blocks: readonly Block[]) =>
        blocks.map(([kind, own, parent, depth, quotes, count]): Block =>
          [kind, own, parent === null ? null : String(holderAt(items, depth, count)), depth, quotes, count]);
      return sameBlocks(byPlace(compared.textareaItems, compared.textareaBlocks), byPlace(compared.editorItems, compared.editorBlocks));
    },
  },
  {
    number: 9,
    id: "typed-syntax",
    reason:
      "Markdown syntax that the person types or pastes, such as a leading `- ` or `1. `, a mark's delimiters, a blank line typed in one text, or an indent that the words typed in an empty item make mean a later block of it: a textarea holds Markdown, so that syntax stays syntax there and a blank line stays a paragraph break; the editor writes typed syntax as literal words and a typed blank line as line breaks inside one paragraph, reads a paste as Markdown, which also drops the blanks at both ends of the pasted words, and keeps a block it read outside the list there",
    comparesBlocks: true,
    test: (compared) => {
      const { typing, typedAt, read, readBlocks } = compared;
      if (!compared.afterTyping || typing === undefined) return false;
      if (typedBreaksAlike(compared)) return true;
      if (typedAt === undefined) return false;
      const readsAsEditor = (edited: string) => {
        const { items: editorItems, blocks: editorBlocks } = typedLineFeedsAsBreaks(compared, edited);
        return sameItems(read(edited), editorItems) && sameBlocks(readBlocks(edited), editorBlocks);
      };
      // The one edit, and nothing else: the typed words as the editor holds them.
      const edited = typedSyntaxEdit(compared);
      if (edited !== undefined) return readsAsEditor(edited);
      // Or words typed in an empty item over a block at its content column that GFM read outside
      // the list before them: that block at the list's margin, every typed word in both boxes.
      const outside = indentReadOutside(compared);
      if (outside !== undefined && inBothBoxes(compared, typedWords(compared)) && readsAsEditor(outside)) return true;
      return typedIndentBlock(compared);
    },
  },
];

/** For words typed in an empty item (a line of only list markers, and maybe a box) that a blank
 *  line and then a block at the item's content column follow, where GFM read that block outside
 *  the list before the words were typed (an empty item ends at a blank line): the textarea's text
 *  with that block's lines moved to the list's margin, as the editor, which read the text before
 *  the words and keeps the block outside the list, holds it. In the box the block's indent is
 *  syntax the person typed, which the typed words make mean a later block of the item. Undefined
 *  where the words did not go in at the caret alone (`typedInAtCaret`), or the text before them is
 *  not that shape. */
function indentReadOutside(compared: Pick<Compared, "beforeTyping" | "parse" | "textareaText">): string | undefined {
  const typed = typedInAtCaret(compared);
  if (typed === undefined) return undefined;
  const { text, caret, added } = typed;
  const lines = text.split("\n");
  const index = text.slice(0, caret).split("\n").length - 1;
  const rest = (at: number) => lines[at].slice(quotePrefix(lines[at]).length);
  if (!markerOnly.test(rest(index)) || lines[index + 2] === undefined || rest(index + 1).trim() !== "") return undefined;
  // The item's content column: past its last marker and the space after it.
  const column = (/^[ \t]*(?:(?:[-+*]|\d{1,9}[.)])[ \t]+)*(?:[-+*]|\d{1,9}[.)])/.exec(rest(index))?.[0].length ?? 0) + 1;
  const indent = /^ */.exec(rest(index + 2))?.[0].length ?? 0;
  if (indent !== column || rest(index + 2).trim() === "") return undefined;
  const blockStart =
    lines.slice(0, index + 2).reduce((sum, line) => sum + line.length + 1, 0) + quotePrefix(lines[index + 2]).length + indent;
  // GFM read the block outside every list item: the block that holds its start, and how far it
  // goes.
  let outsideEnd: number | undefined;
  let inItem = false;
  const visit = (node: MdNode, item: boolean) => {
    const start = node.position?.start.offset ?? -1;
    const end = node.position?.end?.offset ?? -1;
    if (start > blockStart || end <= blockStart) return;
    if (node.type === "listItem") inItem = true;
    else if (!item && start === blockStart) outsideEnd = end;
    for (const child of node.children ?? []) visit(child, item || node.type === "listItem");
  };
  visit(compared.parse(text), false);
  if (inItem || outsideEnd === undefined) return undefined;
  const lastLine = text.slice(0, outsideEnd).split("\n").length - 1;
  const moved = lines.map((line, at) => {
    if (at < index + 2 || at > lastLine) return line;
    const quotes = quotePrefix(line);
    return quotes + line.slice(quotes.length).replace(new RegExp(`^ {0,${column}}`), "");
  });
  const outside = moved.join("\n");
  return outside.slice(0, caret) + compared.textareaText.slice(caret, caret + added) + outside.slice(caret);
}

/** Plan v139 (architect 1d278d20): words typed in an empty item that a blank line and then a block
 *  past the item's content column follow, the block's lines as the text the key met holds them, so
 *  their indent is the person's, where GFM read that block outside the list before the words were
 *  typed and every block outside the list read as in the text the key met. In the box the typed
 *  words make that indent mean a later block of the item, a paragraph where it reaches less than
 *  indented code's four columns past the content column, while the editor keeps the block as GFM
 *  read it before typing. Only that block's owner, and its kind where it becomes a paragraph, may
 *  differ: its words, the code's included, every item and every other block are exact. */
function typedIndentBlock(compared: Compared): boolean {
  const typed = typedInAtCaret(compared);
  if (typed === undefined) return false;
  const { text, caret } = typed;
  const lines = text.split("\n");
  const index = text.slice(0, caret).split("\n").length - 1;
  const rest = (at: number) => lines[at].slice(quotePrefix(lines[at]).length);
  if (!markerOnly.test(rest(index)) || lines[index + 2] === undefined || rest(index + 1).trim() !== "") return false;
  const column = (/^[ \t]*(?:(?:[-+*]|\d{1,9}[.)])[ \t]+)*(?:[-+*]|\d{1,9}[.)])/.exec(rest(index))?.[0].length ?? 0) + 1;
  const indent = /^ */.exec(rest(index + 2))?.[0].length ?? 0;
  if (indent <= column || rest(index + 2).trim() === "") return false;
  const blockStart = lines.slice(0, index + 2).reduce((sum, line) => sum + line.length + 1, 0) + quotePrefix(lines[index + 2]).length;
  let blockEnd: number | undefined;
  const visit = (node: MdNode, item: boolean) => {
    const start = node.position?.start.offset ?? -1;
    const end = node.position?.end?.offset ?? -1;
    if (end <= blockStart || start > blockStart + indent) return;
    if (!item && node.type !== "root" && start >= blockStart) blockEnd ??= end;
    for (const child of node.children ?? []) visit(child, item || node.type === "listItem");
  };
  visit(compared.parse(text), false);
  if (blockEnd === undefined) return false;
  // The key wrote none of the block's lines: they stand in the text the key met as they are.
  const blockLines = lines.slice(index + 2, text.slice(0, blockEnd).split("\n").length);
  const keyLines = compared.beforeKey.split("\n");
  if (!keyLines.some((_, at) => blockLines.every((line, offset) => keyLines[at + offset] === line))) return false;
  // The key's own text kept every block outside the list as it was, code and HTML byte for byte.
  const exactWords = (kind: string, words: string) => (kind === "code" || kind === "html" ? words : proseWords(words));
  const outsideBlocks = (blocks: readonly Block[]) =>
    JSON.stringify(blocks.filter(([, , parent]) => parent === null).map(([kind, words, , depth, quotes]) => [kind, exactWords(kind, words), depth, quotes]));
  const before = compared.readBlocks(text);
  if (outsideBlocks(before) !== outsideBlocks(compared.readBlocks(compared.beforeKey))) return false;
  // After typing, exactly one block reads otherwise than before: that block, now a later block of
  // the item that holds the typed words, with the same quotes, and the same kind with the same
  // words, a code or HTML block's byte for byte, or a paragraph of the same words. The editor
  // holds every block as GFM read it before typing, and every item alike.
  const after = compared.textareaBlocks;
  if (after.length !== before.length) return false;
  const changed = after.flatMap((block, at) => (JSON.stringify(block) === JSON.stringify(before[at]) ? [] : [at]));
  if (changed.length !== 1) return false;
  const [kind, words, parent, , quotes] = after[changed[0]];
  const [kindBefore, wordsBefore, parentBefore, , quotesBefore] = before[changed[0]];
  const typedIn = typedWords(compared);
  const sameKindAndWords = kind === kindBefore ? exactWords(kind, words) === exactWords(kindBefore, wordsBefore) : kind === "paragraph" && proseWords(words) === proseWords(wordsBefore);
  return parentBefore === null && parent !== null && typedIn.length > 0 && typedIn.every((word) => parent.includes(word)) &&
    sameKindAndWords && quotes === quotesBefore &&
    sameBlocks(compared.editorBlocks, before) && sameItems(compared.textareaItems, compared.editorItems);
}

/** The text right before typing, its caret, and how many characters typing added, where the typed
 *  words went in at that caret alone: the textarea's text is that text with words put in at the
 *  caret, all before and after it unchanged. Undefined otherwise. */
function typedInAtCaret(
  compared: Pick<Compared, "beforeTyping" | "textareaText">
): { readonly text: string; readonly caret: number; readonly added: number } | undefined {
  const { beforeTyping, textareaText } = compared;
  if (beforeTyping === undefined) return undefined;
  const { text, caret } = beforeTyping;
  const added = textareaText.length - text.length;
  if (added <= 0 || !textareaText.startsWith(text.slice(0, caret)) || !textareaText.endsWith(text.slice(caret)))
    return undefined;
  return { added, caret, text };
}

/** Three private-use characters that stand for the typed `Zed` at its place (`onlyTypedWordsLost`):
 *  as `Zed`'s letters, none is a blank or a punctuation mark, so a text reads with them as it does
 *  with `Zed`, and no text holds them. */
const TYPED_ZED = "\uE000\uE001\uE002";

/** Where the typed words start in the textarea's text, by the typing step's own place: at the caret
 *  where typing put them in alone (`typedInAtCaret`); else, where the textarea's typing rule wrote
 *  them at a line of two markers, at the first place the text differs from the text right before
 *  typing, or up to their length before it. Undefined where the words do not stand there whole. */
function typedWordsAt(compared: Pick<Compared, "beforeTyping" | "textareaText">, words: string): number | undefined {
  const { beforeTyping, textareaText } = compared;
  if (beforeTyping === undefined) return undefined;
  const typed = typedInAtCaret(compared);
  if (typed !== undefined) return textareaText.startsWith(words, typed.caret) ? typed.caret : undefined;
  const before = beforeTyping.text;
  let differs = 0;
  while (differs < before.length && differs < textareaText.length && before[differs] === textareaText[differs]) differs++;
  for (let at = Math.max(0, differs - words.length); at <= differs; at++) if (textareaText.startsWith(words, at)) return at;
  return undefined;
}

/** Where typing put its characters: the box's item that holds them (`item`) and the item of the
 *  text before typing that held the caret (`before`), each counted as `Compared.leaves` lists
 *  items, and the range of the box item's non-blank characters (`characters`) that typing put in,
 *  `from` up to `to`. */
interface TypedSpan {
  readonly item: number;
  readonly before: number;
  readonly from: number;
  readonly to: number;
}

/** The typed characters' place, from the caret and from how many characters typing added
 *  (`typedInAtCaret`: at the caret alone), never found by their spelling: in the box's text
 *  (`text`, by default the textarea's), the item whose first paragraph holds the caret, and the
 *  range its characters gained there, which starts after as many characters as the item held
 *  before the caret right before typing. The box item's characters must be that item's before
 *  typing with only those put in. Undefined otherwise. */
function typedSpan(compared: Compared, text = compared.textareaText): TypedSpan | undefined {
  const typed = typedInAtCaret(compared);
  if (typed === undefined) return undefined;
  const box = itemLeavesAt(text, compared.parse, typed.caret);
  const before = itemLeavesAt(typed.text, compared.parse, typed.caret);
  if (box === undefined || before === undefined) return undefined;
  const after = characters(box.pieces).map(({ each }) => each);
  const was = characters(before.pieces).map(({ each }) => each);
  const from = charactersBefore(before.pieces, typed.caret);
  const to = from + after.length - was.length;
  const put = [...compared.textareaText.slice(typed.caret, typed.caret + typed.added)].filter((each) => each.trim() !== "").length;
  const alike = (one: readonly string[], other: readonly string[]) => one.length === other.length && one.every((each, at) => each === other[at]);
  return to >= from && to - from <= put && alike(after.slice(0, from), was.slice(0, from)) && alike(after.slice(to), was.slice(from))
    ? { before: before.item, from, item: box.item, to }
    : undefined;
}

/** Plan v143 decision A, under difference (9): a line break the person typed or pasted is their
 *  syntax, which the textarea holds as a soft break and the editor may write as a hard break. Only
 *  inside the typed words (`typedSpan`: after the first typed character and before the last) does
 *  the editor's hard break read as a soft break; every break that stood before the key or that the
 *  key wrote keeps plan v138's hard-break token. Items retain their ordinary prose equality,
 *  while words, marks and items changed by the typing and every block remain constrained; the
 *  typed item's words, so read, also name it as the parent of the items and blocks under it. */
function typedBreaksAlike(compared: Compared): boolean {
  if (compared.typing === undefined || !compared.typing.words.includes("\n")) return false;
  const span = typedSpan(compared) ?? emptyItemSpan(compared);
  if (span === undefined) return false;
  const soft = (pieces: readonly Leaf[]) => {
    let at = 0;
    return pieces.map((leaf): Leaf => {
      if (leaf.kind === "atom" && leaf.value === HARD_BREAK) return at > span.from && at < span.to ? { ...leaf, kind: "text", value: "\n" } : leaf;
      at += leaf.kind === "atom" ? Number(leaf.value.trim() !== "") : [...leaf.value].filter((each) => !noCharacter(each)).length;
      return leaf;
    });
  };
  const located = (items: readonly GfmItem[], blocks: readonly Block[], leaves: readonly (readonly Leaf[])[]) => {
    const own = items[span.item];
    const pieces = leaves[span.item];
    if (own === undefined || pieces === undefined) return undefined;
    const words = serializeLeaves(soft(pieces));
    return {
      blocks: blocks.map(([kind, each, parent, depth, quotes, count]): Block => [kind, each, parent === own[0] ? words : parent, depth, quotes, count]),
      items: items.map(([each, parent, depth, checked], index): GfmItem => [index === span.item ? words : each, parent === own[0] ? words : parent, depth, checked]),
    };
  };
  const box = located(compared.read(compared.textareaText), compared.textareaBlocks, compared.leaves(compared.textareaText));
  const editor = located(compared.editorItems, compared.editorBlocks, compared.editorLeaves ?? compared.leaves(compared.editorMarkdown));
  return box !== undefined && editor !== undefined && sameItems(box.items, editor.items) && sameBlocks(box.blocks, editor.blocks);
}

/** Difference (9)'s editor side where the comparison is judged against the editor's own document
 *  (`Compared.editorLeaves`, plan v256): a line feed the person typed is a character of the
 *  document's words, which Markdown can hold inside one paragraph only as a hard break, the
 *  spelling (9)'s one edit writes (`blankLineEdit`). So inside the typed words as `text`, the
 *  text (9) compares, holds them (`typedSpan`, else from the typing step's own place,
 *  `typedWordsSpan`), and outside code, each such line feed reads as that hard break; every other
 *  word, and the item's name as the parent of the items and blocks under it, follows. Elsewhere,
 *  and where the stored Markdown is the editor's side, the editor's items and blocks as they are. */
function typedLineFeedsAsBreaks(compared: Compared, text: string): { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] } {
  const { editorItems: items, editorBlocks: blocks, editorLeaves } = compared;
  const span = editorLeaves === undefined ? undefined : (typedSpan(compared, text) ?? typedWordsSpan(compared, text));
  const pieces = span === undefined ? undefined : editorLeaves?.[span.item];
  const own = span === undefined ? undefined : items[span.item];
  if (span === undefined || pieces === undefined || own === undefined) return { items, blocks };
  let at = 0;
  const hard: Leaf[] = [];
  for (const leaf of pieces) {
    if (leaf.kind === "atom" || leaf.marks.includes("code")) {
      hard.push(leaf);
      at += leaf.kind === "atom" ? Number(leaf.value.trim() !== "") : [...leaf.value].filter((each) => !noCharacter(each)).length;
      continue;
    }
    let run = "";
    for (const each of leaf.value) {
      if (each === "\n" && at > span.from && at < span.to) {
        if (run !== "") hard.push({ ...leaf, value: run });
        hard.push({ kind: "atom", marks: [], value: HARD_BREAK });
        run = "";
        continue;
      }
      run += each;
      if (!noCharacter(each)) at++;
    }
    if (run !== "") hard.push({ ...leaf, value: run });
  }
  const words = serializeLeaves(hard);
  return {
    blocks: blocks.map(([kind, each, parent, depth, quotes, count]): Block => [kind, each, parent === own[0] ? words : parent, depth, quotes, count]),
    items: items.map(([each, parent, depth, checked], index): GfmItem => [index === span.item ? words : each, parent === own[0] ? words : parent, depth, checked]),
  };
}

/** The typed words in `text`'s item whose first paragraph holds them from the typing step's own
 *  place (`Compared.typedAt`), counted as `typedSpan` counts them: from the characters before that
 *  place to past every character of the words. Undefined where no item's first paragraph holds
 *  that place, or the words do not fit in it. */
function typedWordsSpan(compared: Compared, text: string): Pick<TypedSpan, "from" | "item" | "to"> | undefined {
  const { typedAt, typing } = compared;
  if (typedAt === undefined || typing === undefined) return undefined;
  const box = itemLeavesAt(text, compared.parse, typedAt);
  if (box === undefined) return undefined;
  const from = charactersBefore(box.pieces, typedAt);
  const to = from + [...typing.words].filter((each) => !noCharacter(each)).length;
  return to <= characters(box.pieces).length ? { from, item: box.item, to } : undefined;
}

/** Words typed into an item that held no words right before typing, as its whole first paragraph.
 *  An item holds no words where GFM reads no paragraph in it, or where the caret's line is markers
 *  the box reads as empty items (`markerLinesUnderWords`, difference (2)), whose last marker GFM
 *  reads as words. Where typing put the words in at the caret alone, the box item whose first
 *  paragraph holds the caret, which holds exactly the characters typing put in but the quotes and
 *  indent that lead each later line (the typing rule writes them at a line of two markers, so
 *  `More` stays in the item: `> - Zed` / `>   More`); where the typing rule rewrote the caret's
 *  line otherwise, the item, among those whose marker stood on the caret's line, that held no
 *  words and now holds exactly the typed characters. Never found by the words' spelling
 *  elsewhere in the text. */
function emptyItemSpan(compared: Compared): Pick<TypedSpan, "from" | "item" | "to"> | undefined {
  const typed = typedInAtCaret(compared);
  const charactersOf = (value: string) => [...value].filter((each) => each.trim() !== "").join("");
  const markerLine = (text: string, caret: number) => markerLinesUnderWords(text, compared.parse).some(({ from, to }) => from <= caret && caret <= to);
  if (typed !== undefined) {
    if (itemLeavesAt(typed.text, compared.parse, typed.caret) !== undefined && !markerLine(typed.text, typed.caret)) return undefined;
    const box = itemLeavesAt(compared.textareaText, compared.parse, typed.caret);
    if (box === undefined) return undefined;
    const own = characters(box.pieces).map(({ each }) => each).join("");
    const put = compared.textareaText.slice(typed.caret, typed.caret + typed.added).replace(/\n[ \t>]*/g, "\n");
    return own === charactersOf(put) ? { from: 0, item: box.item, to: [...own].length } : undefined;
  }
  const { beforeTyping, typing } = compared;
  if (beforeTyping === undefined || typing === undefined) return undefined;
  const starts: number[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "listItem") starts.push(node.position?.start.offset ?? 0);
    for (const child of node.children ?? []) visit(child);
  };
  visit(compared.parse(beforeTyping.text));
  const lineStart = beforeTyping.text.lastIndexOf("\n", beforeTyping.caret - 1) + 1;
  const lineEnd = beforeTyping.text.indexOf("\n", beforeTyping.caret);
  const wanted = charactersOf(typing.words);
  const was = compared.leaves(beforeTyping.text);
  const now = compared.leaves(compared.textareaText);
  const item = starts.findIndex((at, index) => at >= lineStart && (lineEnd === -1 || at <= lineEnd) &&
    ((was[index] ?? []).length === 0 || markerLine(beforeTyping.text, beforeTyping.caret)) &&
    characters(now[index] ?? []).map(({ each }) => each).join("") === wanted);
  return item === -1 ? undefined : { from: 0, item, to: [...wanted].length };
}

/** The list item of `text` whose first paragraph holds `offset`: its index among the text's items
 *  in document order, as `Compared.leaves` lists them, and that paragraph's leaves with their
 *  places. Undefined where no item's first paragraph holds it. */
function itemLeavesAt(
  text: string,
  parse: (text: string) => MdNode,
  offset: number
): { readonly item: number; readonly pieces: readonly SourceLeaf[] } | undefined {
  const tree = parse(text);
  const definitions = definitionsOf(tree);
  let index = -1;
  let found: { readonly item: number; readonly pieces: readonly SourceLeaf[] } | undefined;
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      index++;
      const first = node.children?.[0];
      const start = first?.position?.start.offset;
      const end = first?.position?.end?.offset;
      if (first?.type === "paragraph" && start !== undefined && end !== undefined && start <= offset && offset <= end)
        found = { item: index, pieces: markdownLeaves(text, first.children ?? [], definitions) };
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return found;
}

/** How many of the characters of `pieces` (`characters`) stand before `offset` of their text. An
 *  atom counts once it ends there. */
function charactersBefore(pieces: readonly SourceLeaf[], offset: number): number {
  const counted = (value: string) => [...value].filter((each) => !noCharacter(each)).length;
  let count = 0;
  for (const leaf of pieces) {
    if (leaf.start >= offset) break;
    if (leaf.end <= offset) count += leaf.kind === "atom" ? Number(!noCharacter(leaf.value)) : counted(leaf.value);
    else if (leaf.kind === "text") count += counted(leaf.value.slice(0, valueBefore(leaf, offset)));
  }
  return count;
}

/** How much of a text leaf's value stands before `offset` of its text: a code span's from where
 *  its words start; any other walked beside its source, where an escape or a character reference
 *  is one character of the value and a blank the value drops (a line's indent) is none. */
function valueBefore(leaf: SourceLeaf, offset: number): number {
  const upTo = offset - leaf.start;
  if (leaf.marks.includes("code")) return Math.max(0, Math.min(leaf.value.length, upTo - leaf.valueStart));
  const { source, value } = leaf;
  let at = 0;
  for (let from = 0; from < upTo && at < value.length; ) {
    if (source[from] === value[at]) {
      from++;
      at++;
      continue;
    }
    if (source[from] === "\\" && source[from + 1] === value[at]) {
      from += 2;
      at++;
      continue;
    }
    const reference = source[from] === "&" ? /^&(?:#\d{1,7}|#[xX][\da-fA-F]{1,6}|[A-Za-z][A-Za-z\d]*);/.exec(source.slice(from))?.[0] : undefined;
    if (reference !== undefined) {
      from += reference.length;
      at += (value.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
      continue;
    }
    from++;
  }
  return at;
}

/** For difference (4)'s tab spelling: the whole marker line is empty, with tab-led padding, and
 *  `caret` stands immediately after the first padding tab, even when more blanks follow it.
 *  Return the marker and padding offsets, the empty item's content column and the column where
 *  words typed at that caret start. Undefined for any other line or caret. */
export function tabPaddedEmpty(
  text: string,
  caret: number
): { readonly markerAt: number; readonly paddingAt: number; readonly emptyColumn: number; readonly typedColumn: number } | undefined {
  const lineStart = text.lastIndexOf("\n", caret - 1) + 1;
  const lineEnd = text.indexOf("\n", lineStart);
  const end = lineEnd === -1 ? text.length : lineEnd;
  const line = text.slice(lineStart, end);
  const quotes = quotePrefix(line);
  const marker = /^([ \t]*)(?:[-+*]|\d{1,9}[.)])(\t[ \t]*)$/.exec(line.slice(quotes.length));
  if (marker === null) return undefined;
  const paddingAt = end - marker[2].length;
  if (caret !== paddingAt + 1) return undefined;
  // Tab stops are every four columns from the line's start, its quotes included.
  let typedColumn = 0;
  let emptyColumn = 0;
  for (let at = lineStart; at < caret; at++) {
    if (at === paddingAt) emptyColumn = typedColumn + 1;
    typedColumn += text[at] === "\t" ? 4 - (typedColumn % 4) : 1;
  }
  return { emptyColumn, markerAt: lineStart + quotes.length + marker[1].length, paddingAt, typedColumn };
}

/** The list items of the lists directly under the node that holds the list item starting at `at`
 *  of `tree`: that item and its siblings, at one depth under one parent. */
function siblingsAt(tree: MdNode, at: number): readonly MdNode[] | undefined {
  const items = (tree.children ?? []).flatMap((child) => (child.type === "list" ? (child.children ?? []) : []));
  if (items.some((item) => item.position?.start.offset === at)) return items;
  for (const child of tree.children ?? []) {
    const found = siblingsAt(child, at);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** For difference (4)'s tab spelling, the textarea's text with the first padding tab of the empty
 *  item typed in as the editor's one space, and nothing else changed. Only where the key
 *  left the caret after that item's first padding tab (`tabPaddedEmpty`), the key moved no line of
 *  that spelling (spec v84 and v86: R2 writes a moved one with one space), typing alone put `Zed` in at
 *  that caret, the tab's column is past the empty item's content column, and an item under the
 *  empty item right before typing is its sibling after it. An Enter case's two boxes right after
 *  the key (`atKey`) must read alike. Undefined otherwise. */
function tabPaddingEdit(compared: Compared): string | undefined {
  const { typedAt, textareaText, atKey, beforeKey, movedEmptyMarkers, parse, read, readBlocks } = compared;
  const before = typedInAtCaret(compared);
  if (before === undefined || typedAt !== before.caret || !textareaText.startsWith("Zed", typedAt)) return undefined;
  const { text, caret, added } = before;
  const padded = tabPaddedEmpty(text, caret);
  if (padded === undefined || padded.typedColumn === padded.emptyColumn) return undefined;
  // A line the key moved: one the model's plain move writes with an empty marker and one space
  // (`movedEmptyMarkers`, spec v86), or one the text before the key does not hold as often.
  const lineEnd = text.indexOf("\n", caret);
  const line = text.slice(text.lastIndexOf("\n", caret - 1) + 1, lineEnd === -1 ? undefined : lineEnd);
  const lineAt = text.slice(0, caret).split("\n").length - 1;
  const count = (source: string) => source.split("\n").filter((each) => each === line).length;
  if (movedEmptyMarkers?.some((moved) => moved.line === lineAt) || count(text) > count(beforeKey)) return undefined;
  if (
    atKey !== undefined &&
    (atKey.textareaText !== text ||
      !sameItems(read(text), read(atKey.editorMarkdown)) ||
      !sameBlocks(readBlocks(text), readBlocks(atKey.editorMarkdown)))
  )
    return undefined;
  const item = siblingsAt(parse(text), padded.markerAt)?.find((node) => node.position?.start.offset === padded.markerAt);
  if (item === undefined) return undefined;
  const children = (item.children ?? []).flatMap((node) => (node.type === "list" ? (node.children ?? []) : []));
  const after = siblingsAt(parse(textareaText), padded.markerAt) ?? [];
  const becameSibling = children.some((child) => {
    const start = child.position?.start.offset;
    return start !== undefined && after.some((sibling) => sibling.position?.start.offset === start + added);
  });
  // Only the tab before the caret becomes the editor's one space; any padding after it stays.
  return becameSibling ? `${textareaText.slice(0, padded.paddingAt)} ${textareaText.slice(caret)}` : undefined;
}

/** For words typed at the start of a bare web address (a GFM autolink literal) that ends in a
 *  backslash right before a line break: GFM's address takes that backslash, so the line break
 *  after it is a soft break, and the editor keeps the backslash in the link's words. In the box
 *  the typed words end the address (GFM starts none right after a letter), and the backslash then
 *  makes a hard break. The box's text with that backslash escaped, which reads as the backslash
 *  and the soft break the editor keeps; undefined where the typed words left no such hard break. */
function addressBackslashEdit(compared: Compared): string | undefined {
  const typed = typedInAtCaret(compared);
  if (typed === undefined) return undefined;
  const { text, caret, added } = typed;
  const address = (node: MdNode): MdNode | undefined =>
    node.type === "link" && node.position?.start.offset === caret && text[caret] !== "[" && text[caret] !== "<"
      ? node
      : (node.children ?? []).map(address).find((found) => found !== undefined);
  const end = address(compared.parse(text))?.position?.end?.offset;
  if (end === undefined || text[end - 1] !== "\\" || text[end] !== "\n") return undefined;
  const backslash = end - 1 + added;
  const hardBreak = (node: MdNode): boolean =>
    (node.type === "break" && node.position?.start.offset === backslash) || (node.children ?? []).some(hardBreak);
  const box = compared.textareaText;
  return hardBreak(compared.parse(box)) ? `${box.slice(0, backslash)}\\${box.slice(backslash)}` : undefined;
}

/** Whether the words typed at a kept caret change whether a delimiter run at its edge opens or
 *  closes a mark: a mark's run (`markRuns`) that touches the caret in the text before typing is no
 *  longer that run of that mark after it (GFM reads `**` right after a letter and before `[` as
 *  literal), or a run that touches the typed words after typing was none before. The typed words
 *  must have gone in at the caret alone (`typedInAtCaret`). */
function runTurned(compared: Compared): boolean {
  const typed = typedInAtCaret(compared);
  if (typed === undefined) return false;
  const { text, caret, added } = typed;
  const key = ({ from, to, type }: MarkRun) => `${type} ${from} ${to}`;
  // A run of the text before typing, keyed where it stands after typing.
  const moved = (run: MarkRun) => key(run.from >= caret ? { ...run, from: run.from + added, to: run.to + added } : run);
  const before = markRuns(text, compared.parse(text));
  const after = markRuns(compared.textareaText, compared.parse(compared.textareaText));
  const afterKeys = new Set(after.map(key));
  const beforeKeys = new Set(before.map(moved));
  return (
    before.some((run) => (run.from === caret || run.to === caret) && !afterKeys.has(moved(run))) ||
    after.some((run) => (run.to === caret || run.from === caret + added) && !beforeKeys.has(key(run)))
  );
}

/** Difference (9)'s one edit after typing: the typed words as the editor holds them
 *  (`syntaxEdit`), or a blank line typed in one text in the editor's spelling (`blankLineEdit`).
 *  Undefined before typing and for other words. */
function typedSyntaxEdit(compared: Pick<Compared, "parse" | "textareaText" | "typedAt" | "typing">): string | undefined {
  const { typing, typedAt, textareaText } = compared;
  if (typing === undefined || typedAt === undefined) return undefined;
  return syntaxEdit(compared, typing, typedAt) ?? blankLineEdit(textareaText, typing, typedAt);
}

/** For words that hold syntax (`leadingMarker`, `markDelimiter`), or pasted or dropped words with
 *  blanks at either end: the textarea's text with the typed words, found whole where it holds
 *  them, replaced by the words the editor holds, as literal words where typed (`literalWords`),
 *  read as Markdown where pasted (`pastedWords`). Undefined for other words, or where the textarea
 *  does not hold them whole. */
function syntaxEdit(compared: Pick<Compared, "parse" | "textareaText">, typing: NonNullable<Compared["typing"]>, typedAt: number): string | undefined {
  const { words, path } = typing;
  const pastes = path === "paste" || path === "drop";
  const syntax = leadingMarker.test(words) || markDelimiter.test(words);
  if (!syntax && !(pastes && words.trim() !== words)) return undefined;
  const start = typedAt - words.indexOf("Zed");
  if (start < 0 || compared.textareaText.slice(start, start + words.length) !== words) return undefined;
  const held = pastes ? pastedWords(compared, words) : literalWords(words);
  if (held === words) return undefined;
  return compared.textareaText.slice(0, start) + held + compared.textareaText.slice(start + words.length);
}

/** For words without syntax that hold a blank line (`blankLineIn`), put in as one text (one
 *  insertText or a composition): the textarea's text with those words, found as its typing rule
 *  writes them at a line of two markers, replaced by the editor's spelling of them, one paragraph
 *  whose lines a hard break ends (`\` at the line's end), each later line at the same lead. The
 *  rule writes the words' first line where they go, each later line at the inner marker's column
 *  inside the line's quotes (its lead), an empty line as the quotes alone, and right after the
 *  words a line break, a blank line holding the quotes where the inner item cannot interrupt a
 *  paragraph, and the inner marker at that lead. So the region is found from the words' lines,
 *  the typed `Zed` at `typedAt` and the inner marker's line right after it at the same lead.
 *  Undefined for other words or paths, or where the textarea does not hold the words so. */
function blankLineEdit(text: string, typing: NonNullable<Compared["typing"]>, typedAt: number): string | undefined {
  const { words, path } = typing;
  if (path !== "insert-text" && path !== "composition") return undefined;
  if (!blankLineIn.test(words) || leadingMarker.test(words) || markDelimiter.test(words)) return undefined;
  const [first, ...later] = words.split("\n");
  if (later.every((line) => line === "")) return undefined;
  const zedLineStart = text.lastIndexOf("\n", typedAt - 1) + 1;
  const quotes = quotePrefix(text.slice(zedLineStart));
  const bare = escapeRegExp(quotes.trimEnd());
  let leadSeen = false;
  const laterLines = later.map((line) => {
    if (line === "") return `\\n${bare}`;
    const lead = leadSeen ? "\\k<lead>" : `(?<lead>${escapeRegExp(quotes)}[ \\t]*)`;
    leadSeen = true;
    return `\\n${lead}${escapeRegExp(line)}`;
  });
  const innerMarkerLine = `(?=\\n(?:${bare}\\n)?\\k<lead>(?:[-+*]|\\d{1,9}[.)])(?:[ \\t]|\\n|$))`;
  const pattern = new RegExp(`${escapeRegExp(first)}${laterLines.join("")}${innerMarkerLine}`, "g");
  for (const match of text.matchAll(pattern)) {
    const start = match.index ?? 0;
    const lead = match.groups?.lead;
    if (lead === undefined || start + match[0].indexOf("Zed") !== typedAt) continue;
    const spelled = [first, ...later.map((line) => lead + line)].join("\\\n");
    return text.slice(0, start) + spelled + text.slice(start + match[0].length);
  }
  return undefined;
}

/** A blank line among words: a line break, maybe blanks, and a line break. */
const blankLineIn = /\n[ \t]*\n/;
const escapeRegExp = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** A leading list marker of typed words, after any blanks: `- `, `* `, `+ `, `1. `, `1) `. */
const leadingMarker = /^\s*(?:[-*+]|\d{1,9}[.)])[ \t]/;
/** A mark's delimiter: emphasis or strong, strikethrough, inline code. */
const markDelimiter = /[*_~`]/;

/** `words` as the editor holds words typed as text: each character Markdown can read as syntax
 *  escaped, so the textarea reads the literal words the editor writes. */
function literalWords(words: string): string {
  return words.replace(/[`*_~+-]/g, "\\$&").replace(/^(\s*\d{1,9})([.)])/, "$1\\$2");
}

/** `words` as the editor's paste holds them: read as Markdown, its first paragraph's words with
 *  their marks (`serializeLeaves`). A list marker is gone, delimiters that make a mark are the
 *  mark, a lone delimiter is a literal one, and the blanks at both ends are dropped. */
function pastedWords(compared: Pick<Compared, "parse">, words: string): string {
  const tree = compared.parse(words);
  const paragraph = (node: MdNode): MdNode | undefined =>
    node.type === "paragraph" ? node : (node.children ?? []).map(paragraph).find((found) => found !== undefined);
  const first = paragraph(tree);
  return first === undefined ? "" : serializeLeaves(markdownLeaves(words, first.children ?? [], definitionsOf(tree)));
}

/** A box that changed its text or its caret or selection, or did not take the key, where R2's or
 *  R7's condition for a key that changes nothing holds on the text the key met (`Compared.noOp`). */
export const NO_OP_CHANGED = "no-op-changed";
/** A box that took the key and kept its text and caret or selection where R2's `first-item` or
 *  `first-level` condition holds, while the editor's own command changed its document. */
export const HELD_EDITOR_MOVED = "held-editor-moved";
/** A box that took the key and kept its text and caret or selection where the model's
 *  `read-back-refusal` holds, while the editor's own command changed its document and the
 *  refusal's witness does not hold (`witnessHolds`). */
export const HELD_UNWITNESSED = "held-unwitnessed";
/** The box's own code threw during the key or an input: out of its key handler or a helper, or
 *  in a listener, which the window reports (`BoxConduct.errors`). */
export const BOX_THREW = "box-threw";
/** The box changed its text otherwise than by exactly one native command that gives the change,
 *  or issued one where its text did not change (`BoxConduct.breaches`, `nativeEditBreach`). */
export const NATIVE_EDIT_BREACH = "native-edit-breach";
/** The independent model threw on the text the key met, as on a newline intent it has no form or
 *  named refusal for: the case is listed with the model's error and judged no further. */
export const MODEL_THREW = "model-threw";
/** The newline key's result drops more of the person's marks than the independent model's own
 *  split must, or a mark that split keeps (`dropJudgment`'s `unneeded`): right after the key, it
 *  comes after `box-threw` and `native-edit-breach` and before every other class (`judgedClass`). */
export const UNNEEDED_DROP = "unneeded-drop";
/** The newline key's result writes a respelling or an escape inside the words that GFM reads alike
 *  without (`respellingJudgment`'s `unneeded`): right after the key, it comes after `unneeded-drop`
 *  and before every other class but `box-threw` and `native-edit-breach` (`judgedClass`). */
export const UNNEEDED_RESPELLING = "unneeded-respelling";
/** The classes that fail the gate: `differs` (the items or blocks differ), `path-differs` (after
 *  typing, the textarea's paths disagree where the editor's agree: `pathsDiffering`),
 *  `taken-differs` (the items and blocks are the same, and one box took the key and the other did
 *  not), `no-op-changed` (`NO_OP_CHANGED`), `held-editor-moved` and `held-unwitnessed` (a kept box
 *  the editor's document does not hold to), `box-threw` and `native-edit-breach` (what the box's
 *  own code did besides its text), `render-error` (the writer refused the document),
 *  `model-threw` (`MODEL_THREW`), `unneeded-drop` (`UNNEEDED_DROP`) and `unneeded-respelling`
 *  (`UNNEEDED_RESPELLING`). */
export const FAILING = ["differs", "path-differs", "taken-differs", NO_OP_CHANGED, HELD_EDITOR_MOVED, HELD_UNWITNESSED, BOX_THREW, NATIVE_EDIT_BREACH, "render-error", MODEL_THREW, UNNEEDED_DROP, UNNEEDED_RESPELLING];
/** The editor's stored Markdown loses words or list items that the textarea keeps, where no named
 *  difference applies, right after the key or after typing: the textarea's items and blocks read
 *  as the editor's own document's (`editorItems`, `editorBlocks` of its document), and the stored
 *  Markdown reads otherwise; or, after typing, the textarea's items or blocks hold `Zed` and the
 *  stored Markdown holds no `Zed` at all, where the document lost only those typed words too.
 *  Counted apart; it does not fail the gate. */
export const EDITOR_DEFECT = "editor-defect";
/** The editor loses a mark, or a word, when it loads the text the key met (`Compared.markLostOnLoad`),
 *  as ProseMirror holds no mark inside a mark of its own kind, so its result cannot judge the
 *  box's marks; GFM's reading of that text judges them (`keptThroughLoad`). Counted apart, an
 *  editor defect; it does not fail the gate. Where the box loses a word or a mark of that
 *  reading, the comparison `differs`, whatever the editor holds. */
export const MARK_LOST_ON_LOAD = "mark-lost-on-load";
/** A key that changes nothing under R2 or R7 (spec v65/v66): one of the three modelled kinds in
 *  `Compared.noOp`, with the box taking the key and keeping its text and caret/selection, and the
 *  editor's own command leaving its document unchanged, or for a read-back refusal its witness
 *  holding (`judgedClass`). Counted by kind and reason. A box refusal is not itself this
 *  condition. */
export const HELD_NO_OP = "held-no-op";
/** Where two or more of difference (2)'s lines of the text the key met interlock
 *  (`interlockedChains`), so that no one line's two readings stand apart for the editor's document
 *  to be compared with: the box's text right after the key is the independent model's own result
 *  of the key in the box's reading (`Compared.plainResult`, with its caret for the newline key),
 *  and every word of the text the key met and every typed word stands in both boxes (`keptWords`).
 *  R7 (2): the keys act on the two readings, every word the person typed kept in both. Counted
 *  apart; it does not fail the gate. */
export const INTERLOCKED_CHAINS = "interlocked-chains";
/** Every class: `same`, the named differences, `editor-defect`, `mark-lost-on-load`,
 *  `held-no-op`, `interlocked-chains`, then the failing classes. */
export const CLASSES = ["same", ...NAMED.map((named) => named.id), EDITOR_DEFECT, MARK_LOST_ON_LOAD, HELD_NO_OP, INTERLOCKED_CHAINS, ...FAILING];

/** `MARK_LOST_ON_LOAD`'s test: the box keeps every word and mark of GFM's reading of the text the
 *  key met (`markedTokens`), and the editor's own document gives only where the items stand: the
 *  box holds as many items, each at the same depth with the same box. After Tab or Shift+Tab each
 *  item holds GFM's item's words at its index; after Enter the split item and the new one
 *  (`keyItem` and the item before it) together hold GFM's split item's, but for a blank at the
 *  cut, which the split may drop (difference (5)), and every other item GFM's item it stands
 *  for. After typing, the box's text right before typing is so judged, and typing put the typed
 *  words in at its caret alone. */
function keptThroughLoad(
  compared: Pick<Compared, "afterTyping" | "beforeKey" | "beforeTyping" | "key" | "keyItem" | "leaves" | "read" | "textareaText" | "typing">,
  document: { readonly items: readonly GfmItem[] }
): boolean {
  const { afterTyping, beforeKey, key, keyItem, leaves, read } = compared;
  let text = compared.textareaText;
  if (afterTyping) {
    const typed = typedInAtCaret(compared);
    if (typed === undefined || compared.typing === undefined || text.slice(typed.caret, typed.caret + typed.added) !== compared.typing.words) return false;
    text = typed.text;
  }
  // An item `read` holds empty, as a box-only line's task, holds no pieces, though GFM reads its
  // box as words.
  const pieces = (markdown: string, items: readonly GfmItem[]) =>
    leaves(markdown).map((each, index) => (items[index]?.[0] === "" ? [] : markedTokens(each)));
  const box = read(text);
  const own = pieces(text, box);
  const gfm = pieces(beforeKey, read(beforeKey));
  if (box.length !== document.items.length || own.length !== box.length) return false;
  if (box.some(([, , depth, checked], index) => depth !== document.items[index][2] || checked !== document.items[index][3])) return false;
  const same = (one: readonly MarkedToken[], other: readonly MarkedToken[] | undefined) => JSON.stringify(one) === JSON.stringify(other);
  if (key !== "Enter") return own.length === gfm.length && own.every((tokens, index) => same(tokens, gfm[index]));
  if (keyItem === undefined || keyItem < 1 || own.length !== gfm.length + 1) return false;
  const split = keyItem - 1;
  if (!own.every((tokens, index) => index === split || index === keyItem || same(tokens, gfm[index < split ? index : index - 1]))) return false;
  const joined = [...own[split], ...own[keyItem]];
  const original = gfm[split];
  const cut = own[split].length;
  return same(joined, original) || (original[cut]?.each === " " && same(joined, [...original.slice(0, cut), ...original.slice(cut + 1)]));
}

/** `INTERLOCKED_CHAINS`' test: the text the key met holds interlocking difference (2) lines, the
 *  box's text right after the key (at the typed stage, right before typing) is the model's own
 *  result, at the model's caret for the newline key, and both boxes keep every word. */
function chainsJudged(compared: Compared): boolean {
  const { afterTyping, beforeTyping, key, plainResult } = compared;
  if (plainResult === undefined || !interlockedChains(compared.beforeKey, compared.parse)) return false;
  const afterKey = afterTyping ? beforeTyping : { caret: compared.textareaCaret, text: compared.textareaText };
  if (afterKey === undefined || afterKey.text !== plainResult.text) return false;
  if (!afterTyping && key === "Enter" && afterKey.caret !== plainResult.caret) return false;
  return keptWords(compared).kept;
}

/** A read-back refusal's witness on the text the key met (`input`): the reason, unit and readings
 *  `readBackRefusalAt` gives and the plain move `plainMoveAt` gives. */
export type ReadBackWitness = ReadBackRefusal & { readonly input: string; readonly plainMove: string };

/** Whether `witness` holds: it names a unit and one of the refusal's reasons, the plain move
 *  changes the text, and the unit reads otherwise after it than the read-back needed. */
export function witnessHolds(witness: ReadBackWitness | undefined): boolean {
  return (
    witness !== undefined &&
    witness.unit !== "" &&
    (READ_BACK_REASONS as readonly string[]).includes(witness.reason) &&
    witness.plainMove !== witness.input &&
    witness.expected !== witness.actual
  );
}

/** A no-change condition (`Compared.noOp`) with the editor's side of its key: whether the
 *  editor's own command changed its document, and for a read-back refusal its witness. */
export type HeldKey = NonNullable<Compared["noOp"]> & { readonly editorChanged: boolean; readonly witness: ReadBackWitness | undefined };

/** A comparison's class from `classify`'s (`classified`): `box-threw` where the box's own code
 *  threw during the key or the input (`conduct`), else `native-edit-breach` where it broke one
 *  native edit per change; else, for the newline key's result (`written`), `unneeded-drop` where
 *  it drops more marks than the model's own split must (`dropJudgment`), and else
 *  `unneeded-respelling` where it writes a respelling or an escape GFM reads alike without
 *  (`respellingJudgment`); else, where `classify` held the key (`held-no-op`), held where the
 *  editor's own command left its document unchanged, where the box's reading of the input decided
 *  `first-item` or `first-level` (R7 holds such a key to no editor result), or for a read-back
 *  refusal where its witness holds (`witnessHolds`), and else `held-editor-moved` or
 *  `held-unwitnessed`; else `classified`. */
export function judgedClass(
  classified: string,
  conduct: BoxConduct | undefined,
  held: HeldKey | undefined,
  written?: { readonly drops?: DropJudgment; readonly respellings?: RespellingJudgment }
): string {
  if ((conduct?.errors?.length ?? 0) > 0) return BOX_THREW;
  if ((conduct?.breaches?.length ?? 0) > 0) return NATIVE_EDIT_BREACH;
  if (written?.drops?.verdict === "unneeded") return UNNEEDED_DROP;
  if (written?.respellings?.verdict === "unneeded") return UNNEEDED_RESPELLING;
  if (classified !== HELD_NO_OP || held === undefined || !held.editorChanged) return classified;
  if (held.kind !== "read-back-refusal") return held.byBox === true ? HELD_NO_OP : HELD_EDITOR_MOVED;
  return witnessHolds(held.witness) ? HELD_NO_OP : HELD_UNWITNESSED;
}

/** A comparison as `classify` reads it: the editor's side comes apart, from its document. */
type ClassifiedComparison = Omit<Compared, "editorItems" | "editorMarkdown" | "editorBlocks">;

/** A line's quotes and list markers, in any order, with the blanks between and after them, as far
 *  as each list marker stands before a blank or the line's end. */
const LINE_STRUCTURE = /^(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])(?=[ \t]|$)))*[ \t]*/;
const LIST_MARKER_END = /(?:[-+*]|\d{1,9}[.)])[ \t]*$/;
/** A line of quotes and list markers only that ends in a list marker and blanks: its structure
 *  before that marker, the marker, and the blanks after it. */
const MARKER_LINE_END = /^((?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])(?=[ \t])))*[ \t]*)((?:[-+*]|\d{1,9}[.)]))([ \t]*)$/;

/** Whether a checked HTML reading (`checkedHtmlBlocks`) failed one of its conditions. */
function htmlReadingFails(reading: HtmlReading): boolean {
  return reading.notHtmlOnly + reading.valueDiffers + reading.roundTripDiffers > 0;
}

/** The checked HTML reading of the editor's document against the textarea's text, `against` its
 *  blocks. Where a line of list markers alone stands directly under an item's words, the box reads
 *  empty items there and GFM does not (difference (2)); where typed syntax makes the box's words
 *  a sublist that the editor holds as literal words, the box holds an item more (difference (9)).
 *  Either way a later HTML block stands after another count of items in each reading. Where the
 *  reading of the text as GFM reads it fails, it is read again at the box's reading
 *  (`blankBeforeMarkerOnlyLines`), and then, after typing, at difference (9)'s one edit
 *  (`typedSyntaxEdit`); either is taken only where it passes: the HTML's value must still match,
 *  and the difference's own test still decides the class. */
export function htmlReadingOfBox(
  textareaText: string,
  parse: (text: string) => MdNode,
  readBlocks: (text: string) => readonly Block[],
  against: (blocks: readonly Block[]) => CheckedHtml,
  typed?: Pick<Compared, "typedAt" | "typing">
): CheckedHtml {
  const raw = against(readBlocks(textareaText));
  if (!htmlReadingFails(raw.reading)) return raw;
  const readings = [blankBeforeMarkerOnlyLines(textareaText, parse), typed === undefined ? undefined : typedSyntaxEdit({ ...typed, parse, textareaText })];
  for (const text of readings) {
    if (text === undefined || text === textareaText) continue;
    const box = against(readBlocks(text));
    if (!htmlReadingFails(box.reading)) return box;
  }
  return raw;
}

/** A comparison's class on the box's side. Right after a key where R2's or R7's condition for a
 *  key that changes nothing holds (`Compared.noOp`), `held-no-op` where the box took the key and
 *  kept its text and its caret or selection, which `judgedClass` then holds to the editor's own
 *  document, else `no-op-changed`, the editor's result not compared, its checked HTML reading
 *  included. Else `differs` where that reading failed (`Compared.htmlReading`). Else
 *  `path-differs` where this path's textarea text differs from another path's where the editor
 *  results read alike (`Compared.typing`), whatever else holds. `render-error` where the writer
 *  refused the document. Where only one box took the key, `taken-differs` (items and blocks
 *  alike) or `differs`: no named difference excuses a different key-taken outcome. Else `same`
 *  where the items and the blocks read alike; else the first named difference, in R7's order,
 *  whose test it meets, with the blocks alike unless that difference compares them itself
 *  (`comparesBlocks`); else `interlocked-chains` where difference (2)'s lines interlock and the
 *  box wrote the model's own result, every word kept (`INTERLOCKED_CHAINS`); else `editor-defect`
 *  where the stored Markdown loses what the textarea keeps (`EDITOR_DEFECT`); else `differs`. */
export function classify(
  compared: ClassifiedComparison,
  editor: {
    readonly items: readonly GfmItem[] | null;
    readonly blocks: readonly Block[] | null;
    readonly markdown: string | undefined;
    /** The editor's own items and blocks, read from its document, not from its Markdown. */
    readonly document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] };
    /** That document's leaves of each item's first paragraph, where it stands in the stored
     *  Markdown's place (`againstOwnDocument`). */
    readonly leaves?: readonly (readonly Leaf[])[];
  },
  textareaTaken: boolean,
  editorTaken: boolean
): string {
  if (compared.noOp !== undefined) return compared.noOp.kept ? HELD_NO_OP : NO_OP_CHANGED;
  const html = compared.htmlReading;
  if (html !== undefined && htmlReadingFails(html)) return "differs";
  if (!compared.afterTyping && compared.refusedMove === true) return "differs";
  if (compared.typing?.pathDiffers === true) return "path-differs";
  const { items, blocks, markdown, document } = editor;
  if (items === null || blocks === null || markdown === undefined) return "render-error";
  const blocksAlike = sameBlocks(compared.textareaBlocks, blocks);
  const alike = blocksAlike && sameItems(compared.textareaItems, items);
  if (textareaTaken !== editorTaken) return alike ? "taken-differs" : "differs";
  // R2's byte rule for a Tab into a padded empty item only the box reads (plan v78 item 21):
  // the sunk item's marker must stand at the column the model's plain move gives, one past the
  // empty item's marker. GFM reads Charlie at column 5 under `  -\t ` as that item's child, so the
  // readings alone cannot see a wrong column.
  const sink = compared.boxEmptySink;
  if (sink !== undefined && !compared.afterTyping) {
    const lines = compared.textareaText.split("\n");
    const markerColumn = (line: string) => {
      let column = 0;
      for (const character of /^(?:[ \t]*>[ \t]?)*[ \t]*/.exec(line)?.[0] ?? "")
        column = character === "\t" ? column + 4 - (column % 4) : column + 1;
      return column;
    };
    if (lines.length !== sink.lines || sink.at.some(({ line, column }) => markerColumn(lines[line]) !== column)) return "differs";
  }
  if (!compared.afterTyping && compared.newItemLine !== undefined && !/^(?:[-+*]|\d{1,9}[.)]) (?:\[ \] )?$/.test(compared.newItemLine))
    return "differs";
  if (!compared.afterTyping && compared.splitColumn === false) return "differs";
  if (!compared.afterTyping && compared.movedQuoteLines !== undefined) {
    const lines = compared.textareaText.split("\n");
    if (compared.movedQuoteLines.some(({ line, quotes }) =>
      />\t/.test(new RegExp(`^(?:[ \\t]*>[ \\t]?){${quotes}}`).exec(lines[line] ?? "")?.[0] ?? "")))
      return "differs";
  }
  // Spec v86 R2: on a line the key moves to a new place, an empty item's marker gets one space
  // after it, a tab replaced too (`movedEmptyMarkersAt`); GFM reads `-<TAB>` and `- ` alike, so
  // the readings alone cannot see the tab. The textarea's line is found by the line the model's
  // marker stands on, never by an item index, which GFM's reading of a marker line right under
  // words shifts: at the model's index where the textarea has the plain move's lines; where a
  // newline form wrote a blank line the plain move does not hold (form 2's, form 3's), before the
  // lines the key writes, as many lines before the text's end as the model's line stands before
  // the plain move's end, since the key leaves the lines after it. Where that line ends in a
  // marker with nothing after it, exactly one space must follow; where the textarea has the plain
  // move's lines, the quotes, indent and outer markers before it are also the model's bytes, and
  // the marker is of the model's kind; a numbered marker's number is not compared.
  if (!compared.afterTyping && compared.movedEmptyMarkers !== undefined && compared.movedEmptyMarkers.length > 0) {
    const lines = compared.textareaText.split("\n");
    const kind = (marker: string) => marker.replace(/^\d+/, "1");
    const wrong = compared.movedEmptyMarkers.some(({ line, lines: count, text: model }) => {
      const got = MARKER_LINE_END.exec(lines[lines.length - count + line] ?? "");
      if (got === null || got[3].trim() !== "") return false;
      if (got[3] !== " ") return true;
      const want = MARKER_LINE_END.exec(model);
      return lines.length === count && want !== null && (got[1] !== want[1] || kind(got[2]) !== kind(want[2]));
    });
    if (wrong) return "differs";
  }
  // Spec v86 R2 writes each structural whitespace piece of a moved line as spaces of its width
  // (`movedLinesAt`), code and HTML content apart. Where the textarea has the plain move's lines,
  // its line that holds the same bytes after its quotes, markers and padding as the model's holds
  // no tab in them where the model's holds none, and an empty quote line is the model's bytes. A
  // moved line of a link reference definition must hold the model's bytes after its quotes,
  // markers and padding: no reading here compares a definition, so only its bytes show its loss.
  if (!compared.afterTyping && compared.movedLines !== undefined) {
    const lines = compared.textareaText.split("\n");
    const split = (line: string) => {
      const structure = LINE_STRUCTURE.exec(line)?.[0] ?? "";
      return { rest: line.slice(structure.length), structure };
    };
    const wrong = lines.length === compared.movedLines.lines && compared.movedLines.at.some(({ definition, line, text }) => {
      const got = lines[line] ?? "";
      const box = split(got);
      const model = split(text);
      if (box.rest !== model.rest) return definition === true;
      if (box.structure.includes("\t") && !model.structure.includes("\t")) return true;
      return model.rest === "" && model.structure.includes(">") && !LIST_MARKER_END.test(model.structure) && got !== text;
    });
    if (wrong) return "differs";
  }
  // Every named test but (1), which names the writer's dropped box itself, reads the stored
  // Markdown with the editor document's empty-task boxes put back (`withDocumentBoxes`), so no
  // named difference excuses a box the textarea lost, or counts one it kept as a difference.
  const restored = withDocumentBoxes(items, document.items);
  const stored: Compared = { ...compared, editorBlocks: blocks, editorItems: items, editorLeaves: editor.leaves, editorMarkdown: markdown };
  const full: Compared = { ...stored, editorItems: restored, read: (text) => (text === markdown ? restored : compared.read(text)) };
  // The writer cannot write an empty task's box, so the stored Markdown hides a box the textarea
  // lost or changed: at the key and after typing, whether or not the two read alike, each empty
  // task of the editor's document must hold the same box in the textarea. Plan v254: on a
  // difference-(2) line, a marker line under words that holds no box, the box's item is the line's
  // plain item, which never had a box, where the editor holds the marker as a word and its Enter
  // after a task's words makes an empty task (`lazy-marker-*`): the task state is part of the item
  // each reading holds. So where the textarea's item is plain, every such line holds no box, and
  // the textarea holds as many boxes as the box read in the text the key met (it dropped none),
  // only difference (2)'s own test may class the comparison.
  const lostBoxes = document.items.length !== compared.textareaItems.length ? [] : document.items.flatMap(([words, , , checked], index) =>
    words.trim() === "" && checked !== null && compared.textareaItems[index][3] !== checked ? [index] : []);
  if (lostBoxes.length > 0) {
    const twoLines = markerLinesUnderWords(compared.beforeKey, compared.parse);
    const boxes = (each: readonly GfmItem[]) => each.filter(([, , , checked]) => checked !== null).length;
    const two = NAMED.find((difference) => difference.number === 2);
    const boxless = twoLines.length > 0 && twoLines.every(({ from, to }) => !/\[[ xX]\]/.test(compared.beforeKey.slice(from, to))) &&
      lostBoxes.every((index) => compared.textareaItems[index][3] === null) &&
      boxes(compared.textareaItems) === boxes(compared.read(blankBeforeMarkerOnlyLines(compared.beforeKey, compared.parse)));
    return boxless && two !== undefined && two.test(full) ? two.id : "differs";
  }
  // The editor lost a mark when it loaded the text the key met, so no reading of its result can
  // judge the box's marks, a result that reads as the editor's included: GFM's reading of that
  // text does (`keptThroughLoad`).
  if (compared.markLostOnLoad === true)
    return blocksAlike && keptThroughLoad(compared, document) ? MARK_LOST_ON_LOAD : "differs";
  // Plan v137 and v138: the stored Markdown drops a hard break that ends a link's words, which the
  // editor's document holds unmarked after the link. Where the textarea reads as that stored
  // Markdown, it is the editor's defect only where the textarea is the document exactly, every
  // word, break, mark and block; a textarea that lost the break itself differs.
  if (alike && terminalLinkBreakDropped(document, { blocks, items }))
    return JSON.stringify(compared.textareaItems) === JSON.stringify(document.items) && sameBlocks(compared.textareaBlocks, document.blocks)
      ? EDITOR_DEFECT
      : "differs";
  // Matching R4's lossy output, the omitted run or renderer 10's literal backslash, cannot excuse a
  // textarea that also lost native break nodes.
  if (alike && (terminalItemRunsDropped(document, { blocks, items }) || terminalItemRunsBackslashed(document, { blocks, items })))
    return "differs";
  if (alike) return "same";
  // A carried HTML writer loss (the empty-task ejection, or an item's words written with their
  // opening blank lines, plan v129) is an editor defect, never difference (3).
  const named = NAMED.find((difference) =>
    (difference.comparesBlocks === true || blocksAlike) &&
    !(difference.number === 3 && (compared.htmlReading?.carried ?? 0) + (compared.htmlReading?.leadingBreaks ?? 0) > 0) &&
    difference.test(difference.number === 1 ? stored : full));
  if (named !== undefined) return named.id;
  if (chainsJudged(full)) return INTERLOCKED_CHAINS;
  // The textarea reads as the editor's document, so only the stored Markdown reads otherwise; or
  // it reads so under difference (3)'s key-stage state, and the writer wrote that item's marker
  // alone before its later paragraph (`blankParagraphCarried`).
  const documentKept =
    (sameItems(compared.textareaItems, document.items) && sameBlocks(compared.textareaBlocks, document.blocks)) ||
    blankParagraphCarried(compared, document, markdown);
  // At a split at a blank inside marked words the textarea keeps the blank outside the marks
  // where the editor's document holds it inside (difference (5)). Where the textarea then reads
  // as that document by difference (5)'s own trimmed comparison, with that trim only on the item
  // the split made (`keyItem`, or the item before it for the blank that closes the split item's
  // words), and the stored Markdown reads otherwise than the document, the writer lost the mark
  // (it wrote delimiters beside Unicode whitespace, which GFM reads as text).
  const caret = compared.keyCaret;
  const marked = (kinds: readonly string[]) => kinds.some((kind) => SPLIT_MARKS.includes(kind));
  const trims = caret === undefined
    ? { closing: false, opening: false }
    : { closing: caret.blankBefore && marked(caret.marksBefore), opening: caret.blank && marked(caret.marks) };
  const keyItem = compared.keyItem;
  const located = keyItem === undefined
    ? new Set<number>()
    : new Set([...(trims.opening ? [keyItem] : []), ...(trims.closing ? [keyItem - 1] : [])]);
  const markLost =
    compared.key === "Enter" &&
    located.size > 0 &&
    !sameItems(items, document.items) &&
    splitAtKey(compared.textareaItems, document.items, trims, located) &&
    sameBlocks(compared.textareaBlocks, document.blocks);
  const wordsLost =
    compared.typing !== undefined &&
    onlyTypedWordsLost(compared, compared.typing.words, document, markdown, textareaTaken, editorTaken);
  return documentKept || markLost || wordsLost ? EDITOR_DEFECT : "differs";
}

/** Plan v248 and v250: the editor's side of a comparison judged again against the editor's own
 *  document as GFM reads it (`own`: an HTML-only paragraph as the block it faces,
 *  `CheckedHtml.asGfm`), with the HTML reading's round trip, the writer's, not counted. That
 *  document stands in the stored Markdown's place and is the document every check reads, so a
 *  check that folds the document (`blankParagraphCarried`) meets the HTML block that the round
 *  trip lost, not a paragraph; the stored Markdown is kept for the writer's own spelling, and the
 *  document's own leaves (`leaves`, plan v256) for difference (9)'s test, which reads the words
 *  the writer lost. */
export function againstOwnDocument(
  own: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  markdown: string | undefined,
  reading: HtmlReading,
  leaves?: readonly (readonly Leaf[])[]
): { readonly editor: Parameters<typeof classify>[1]; readonly htmlReading: HtmlReading } {
  return { editor: { blocks: own.blocks, document: own, items: own.items, leaves, markdown }, htmlReading: { ...reading, roundTripDiffers: 0 } };
}

/** Difference (3)'s key-stage state: the newline key made an item whose first paragraph is empty
 *  before a later paragraph, or Shift-Tab lifted an empty item with the later paragraph of its
 *  holder that it takes (spec v37); Markdown can hold that paragraph only as the item's first
 *  words. For Enter the item is the one the split made (`keyItem`); for Shift-Tab, the item that
 *  the editor's document holds empty where the textarea's holds words, the only item the fold
 *  below can make alike. Fold exactly that paragraph into the item, with its words as the
 *  comparison reads words (`proseWords`, so a lazy line's break that the editor holds as a space
 *  reads alike) and at the item's own quote depth, and require every other item, owner, depth,
 *  task state, word, mark and block to read as the editor's document. The stored Markdown's
 *  marker-alone-before-a-block spelling, the blank line after the marker written as the item's
 *  quotes alone inside a quote, is the writer path that loses the paragraph's owner and may
 *  swallow later items; that loss is an editor defect, not difference (3)'s permission to change
 *  any other part of the document. */
export function blankParagraphCarried(
  compared: Pick<Compared, "afterTyping" | "key" | "keyItem" | "parse" | "textareaItems" | "textareaBlocks" | "textareaText">,
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  markdown: string
): boolean {
  if (compared.afterTyping || compared.key === "Tab") return false;
  const index = compared.key === "Enter"
    ? compared.keyItem
    : document.items.findIndex(([words], at) => words === "" && (compared.textareaItems[at]?.[0] ?? "") !== "");
  if (index === undefined || index === -1) return false;
  const box = compared.textareaItems[index];
  const own = document.items[index];
  if (box === undefined || own === undefined || box[0] === "" || own[0] !== "" || box[3] !== null) return false;
  const [, parent, depth, checked] = own;
  // The quotes around the box's item, which its first paragraph takes; the folded paragraph must
  // stand at the same depth of quotes.
  let quotes: number | undefined;
  let seen = 0;
  const quoteDepth = (node: MdNode, depthOfQuotes: number) => {
    for (const child of node.children ?? []) {
      if (quotes !== undefined) return;
      if (child.type === "listItem" && seen++ === index) quotes = depthOfQuotes;
      quoteDepth(child, depthOfQuotes + Number(child.type === "blockquote"));
    }
  };
  quoteDepth(compared.parse(compared.textareaText), 0);
  const block = document.blocks.findIndex(([, , holder, blockDepth, , before]) => holder === "" && blockDepth === depth && before === index + 1);
  const paragraph = document.blocks[block];
  if (paragraph?.[0] !== "paragraph" || proseWords(paragraph[1]) !== proseWords(box[0]) || paragraph[4] !== quotes) return false;
  const next = document.items.findIndex(([, , later], at) => at > index && later <= depth);
  const end = next === -1 ? document.items.length : next;
  const items = document.items.map((item, at): GfmItem => {
    if (at === index) return [paragraph[1], parent, depth, checked];
    return at > index && at < end && item[1] === "" && item[2] === depth + 1 ? [item[0], paragraph[1], item[2], item[3]] : item;
  });
  const blocks = document.blocks.flatMap((each, at): Block[] => {
    if (at === block) return [];
    const [kind, words, holder, blockDepth, quotes, before] = each;
    return [[kind, words, holder === "" && blockDepth === depth && before > index && before <= end ? paragraph[1] : holder, blockDepth, quotes, before]];
  });
  if (!sameItems(compared.textareaItems, items) || !sameBlocks(compared.textareaBlocks, blocks)) return false;
  const storedItems: MdNode[] = [];
  const visit = (node: MdNode) => {
    if (node.type === "listItem") storedItems.push(node);
    for (const child of node.children ?? []) visit(child);
  };
  visit(compared.parse(markdown));
  const at = storedItems[index]?.position?.start.offset;
  if (at === undefined) return false;
  const line = markdown.indexOf("\n", at);
  return line !== -1 && /^(?:[-+*]|\d{1,9}[.)])[ \t]*$/.test(markdown.slice(at, line)) &&
    new RegExp(`^(?:[ \\t]*>){${quotes ?? 0}}[ \\t]*\\n`).test(markdown.slice(line + 1));
}

/** Whether the editor lost only the typed words. The textarea must have gained just them, put in
 *  whole at the typing step's own place (`typedWordsAt`; its text without them is the text right
 *  before typing, or, at a caret where the textarea's typing rule writes words at a line of two
 *  markers (`shapesAt`), a text that may be spelled otherwise); its items and blocks with them
 *  taken out of the one item or block that holds them, and of the parent words that name it, must
 *  be a reading of the text right before typing (GFM's, or difference (2)'s with its blank lines
 *  before marker-only lines, since typed words can turn such a line into an item), so typing
 *  changed no other structure in the box. The typed `Zed` is told apart from any `Zed` the text
 *  held before by its place: it is read as `TYPED_ZED` there, never found by its spelling. The one
 *  other change typing may make is difference (9)'s: words typed in an empty item make the block
 *  at its content column after a blank line a later block of it, so the box's text with that block
 *  at the list's margin (`indentReadOutside`), the words taken out, must read as that text
 *  instead. And that text against the editor's own document must class as the comparison classes
 *  it: same, a named difference or the writer's defect. Another lost item, word or mark, or a
 *  changed structure, is no editor defect. */
function onlyTypedWordsLost(
  compared: ClassifiedComparison,
  words: string,
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  markdown: string,
  textareaTaken: boolean,
  editorTaken: boolean
): boolean {
  const { beforeTyping, textareaText } = compared;
  const zed = words.indexOf("Zed");
  const at = typedWordsAt(compared, words);
  if (beforeTyping === undefined || zed === -1 || at === undefined) return false;
  const rest = textareaText.slice(0, at) + textareaText.slice(at + words.length);
  if (rest !== beforeTyping.text && shapesAt(beforeTyping.text, beforeTyping.caret, compared.parse).length === 1) return false;
  const before = beforeTyping.text;
  const marked = (text: string) => `${text.slice(0, at + zed)}${TYPED_ZED}${text.slice(at + zed + 3)}`;
  const typedOut = (text: string) => {
    const items = compared.read(marked(text));
    const blocks = compared.readBlocks(marked(text));
    const holders = [...items.map(([own]) => own), ...blocks.map(([, own]) => own)];
    const span = [words.replace("Zed", TYPED_ZED), TYPED_ZED].find((each) => holders.filter((own) => own.includes(each)).length === 1);
    if (span === undefined) return undefined;
    const remove = (value: string) => value.replace(span, "");
    return {
      blocks: blocks.map(([kind, own, parent, ...place]): Block => [kind, remove(own), parent === null ? null : remove(parent), ...place]),
      items: items.map(([own, parent, depth, checked]): GfmItem => [remove(own), parent === null ? null : remove(parent), depth, checked]),
    };
  };
  const readsAs = (reading: ReturnType<typeof typedOut>, text: string) =>
    reading !== undefined && sameItems(reading.items, compared.read(text)) && sameBlocks(reading.blocks, compared.readBlocks(text));
  const box = typedOut(textareaText);
  const outside = indentReadOutside(compared);
  const nine = outside !== undefined && outside.startsWith(words, at) && readsAs(typedOut(outside), before);
  if (!readsAs(box, before) && !readsAs(box, blankBeforeMarkerOnlyLines(before, compared.parse)) && !nine) return false;
  const rested = classify(
    {
      ...compared,
      afterTyping: false,
      beforeTyping: undefined,
      personCaret: undefined,
      textareaBlocks: compared.readBlocks(before),
      textareaItems: compared.read(before),
      textareaText: before,
      typedAt: undefined,
      typing: undefined,
    },
    { blocks: document.blocks, document, items: document.items, markdown },
    textareaTaken,
    editorTaken
  );
  return rested === "same" || rested === EDITOR_DEFECT || NAMED.some((named) => named.id === rested);
}

/** Paths whose textarea texts disagree where the editor results read alike. Editor agreement
 *  uses the same items, marks, depths, task states and blocks as a normal comparison, not Markdown
 *  spelling. Both paths of such a pair fail; a path the writer refused agrees with none. */
export function pathsDiffering(
  paths: readonly { readonly path: TypingPath; readonly text: string; readonly markdown: string | undefined }[],
  read: Compared["read"],
  readBlocks: Compared["readBlocks"]
): Set<TypingPath> {
  const differing = new Set<TypingPath>();
  const editor = paths.map(({ markdown }) =>
    markdown === undefined ? undefined : { blocks: readBlocks(markdown), items: read(markdown) }
  );
  for (let left = 0; left < paths.length; left++) {
    const one = editor[left];
    if (one === undefined) continue;
    for (let right = left + 1; right < paths.length; right++) {
      const other = editor[right];
      if (
        other !== undefined &&
        paths[left].text !== paths[right].text &&
        sameItems(one.items, other.items) &&
        sameBlocks(one.blocks, other.blocks)
      ) {
        differing.add(paths[left].path);
        differing.add(paths[right].path);
      }
    }
  }
  return differing;
}

/** The items of `markdown` without their marks: each item's own plain words (by `words`, by
 *  default `plainWords`, its inline code byte for byte but for a line ending, read as one space
 *  (`proseWords`), from `pieces`, by default its leaves; ""
 *  for an item `read` reads as empty, such as a box-only line's), its parent's, its depth and its
 *  box. */
function plainItems(
  compared: Compared,
  markdown: string,
  words: (leaves: readonly Leaf[]) => string = plainWords,
  pieces: readonly (readonly Leaf[])[] = compared.leaves(markdown)
): GfmItem[] {
  const items = compared.read(markdown);
  const own = items.map(([text], index) => (text === "" ? "" : words(pieces[index] ?? [])));
  return items.map(([, , depth, checked], index) => {
    let parent: string | null = null;
    for (let before = index - 1; before >= 0; before--) {
      if (items[before][2] === depth - 1) {
        parent = own[before];
        break;
      }
    }
    return [own[index], depth > 1 ? parent : null, depth, checked];
  });
}

/** Difference (7)'s reading of words typed at a mark's edge the caret kept. With every mark off,
 *  both boxes' items are alike, so the typed words stand at the same place among the same words.
 *  Every item has the same characters in both boxes, each with the same marks, but the typed
 *  characters (`typedSpan`: where typing put them, from the caret and the typed length, never
 *  found by their spelling, in the box and at the same place in the editor), whose marks alone
 *  may differ. With inline code byte for byte, but for a line ending read as one space, every
 *  item is alike once the typed characters are
 *  taken out of their item in both boxes: at a code span's edge they may stand inside the code in
 *  one box and before it in the other, and no other byte of any code may differ. */
function typedAtEdgeAlike(compared: Compared): boolean {
  const span = typedSpan(compared);
  if (span === undefined) return false;
  const unmarked = (leaves: readonly Leaf[]) => proseWords(serializeLeaves(leaves.map((leaf) => ({ ...leaf, marks: [] }))));
  const { textareaText, editorMarkdown } = compared;
  if (JSON.stringify(plainItems(compared, textareaText, unmarked)) !== JSON.stringify(plainItems(compared, editorMarkdown, unmarked))) return false;
  const boxLeaves = compared.leaves(textareaText);
  const editorLeaves = compared.leaves(editorMarkdown);
  const typed = (item: number, at: number) => item === span.item && span.from <= at && at < span.to;
  const alike = boxLeaves.length === editorLeaves.length && boxLeaves.every((pieces, item) => {
    const one = characters(pieces);
    const other = characters(editorLeaves[item]);
    return one.length === other.length && one.every(({ each, marks }, at) =>
      each === other[at].each && (typed(item, at) || JSON.stringify(marks) === JSON.stringify(other[at].marks)));
  });
  if (!alike) return false;
  const untyped = (markdown: string, pieces: readonly (readonly Leaf[])[]) =>
    JSON.stringify(plainItems(compared, markdown, plainWords, pieces.map((each, item) => (item === span.item ? withoutCharacters(each, span.from, span.to) : each))));
  return untyped(textareaText, boxLeaves) === untyped(editorMarkdown, editorLeaves);
}

/** `pieces` without their non-blank characters (`characters`) `from` up to `to`. */
function withoutCharacters(pieces: readonly Leaf[], from: number, to: number): Leaf[] {
  let at = 0;
  const kept = (each: string) => {
    if (noCharacter(each)) return true;
    at++;
    return at - 1 < from || at - 1 >= to;
  };
  return pieces.map((leaf) =>
    leaf.kind === "atom" ? (kept(leaf.value) ? leaf : { ...leaf, value: "" }) : { ...leaf, value: [...leaf.value].filter(kept).join("") });
}

/** The marks whose words a split at a blank keeps on both sides: strong, emphasis,
 *  strikethrough and a link. */
const SPLIT_MARKS = ["strong", "emphasis", "delete", "link", "linkReference"];
/** The mark (as `Leaf.marks` writes it) of each mark kind `marksAt` names. */
const markOfKind = (kind: string, mark: string) =>
  kind === "link" || kind === "linkReference" ? mark.startsWith("link:") : mark === kind;

/** Words without the blanks that open them inside the marks they start with. */
const trimOpening = (words: string) => proseWords(words).replace(/^((?:\*\*|\*|~~|\[)+)\s+/, "$1");
/** Words without the blanks that close them inside the marks they end with. */
const trimClosing = (words: string) => proseWords(words).replace(/\s+((?:\*\*|\*|~~|\]\([^)]*\))+)$/, "$1");

/** Which blanks inside a mark a split may leave on one side and not the other: the blank that
 *  opens the new item's marked words (`opening`), or the one that closes the split item's
 *  (`closing`). */
interface Trims {
  readonly opening: boolean;
  readonly closing: boolean;
}
/** Words with the blanks `trims` lets go trimmed off. */
const trimmed = (trims: Trims, words: string) => {
  const opened = trims.opening ? trimOpening(words) : proseWords(words);
  return trims.closing ? trimClosing(opened) : opened;
};

/** Whether the boxes right after the key differ, if at all, only as the split leaves them: one
 *  item's words open (`trims.opening`) or close (`trims.closing`) with the blank inside the mark
 *  in the editor and without it in the box, the same words with the same marks once that blank
 *  is trimmed, and the items under it name it so; every other item the same. Where `at` is given,
 *  that one item must be among those indices. */
function splitAtKey(textarea: readonly GfmItem[], editor: readonly GfmItem[], trims: Trims, at?: ReadonlySet<number>): boolean {
  if (textarea.length !== editor.length) return false;
  let split = 0;
  for (const [index, [words, parent, depth, checked]] of textarea.entries()) {
    const [editorWords, editorParent, editorDepth, editorChecked] = editor[index];
    if (depth !== editorDepth || checked !== editorChecked) return false;
    if (proseWords(words) !== proseWords(editorWords)) {
      const opensInside = trims.opening && /^(?:\*\*|\*|~~|\[)+\s/.test(proseWords(editorWords));
      const closesInside = trims.closing && /\s(?:\*\*|\*|~~|\]\([^)]*\))+$/.test(proseWords(editorWords));
      const alike = trimmed(trims, words) === trimmed(trims, editorWords) && trimmed(trims, words) === proseWords(words);
      if (!(opensInside || closesInside) || !alike || (at !== undefined && !at.has(index))) return false;
      split++;
    }
    const parents = [parent, editorParent].map((each) => (each === null ? null : trimmed(trims, each)));
    if (parents[0] !== parents[1]) return false;
  }
  return split <= 1;
}

/** The index of the item that holds the typed `Zed` in both boxes, where every other item is the
 *  same (`itemsAlikeBut`); -1 otherwise. */
function zedItem(compared: Compared, words = proseWords): number {
  const { textareaItems, editorItems } = compared;
  if (textareaItems.length !== editorItems.length) return -1;
  const zed = textareaItems.findIndex(([own]) => own.includes("Zed"));
  if (zed === -1 || !editorItems[zed][0].includes("Zed")) return -1;
  return itemsAlikeBut(compared, zed, words) ? zed : -1;
}

/** Whether the boxes have as many items, each with the same depth and box, and every item but
 *  the one at `at` the same words, and its parent's words but where that parent is that item,
 *  their words read through `words` (`proseWords`, by default). */
function itemsAlikeBut({ textareaItems, editorItems }: Compared, at: number, words = proseWords): boolean {
  if (textareaItems.length !== editorItems.length) return false;
  return textareaItems.every(([own, parent, depth, checked], index) => {
    const [editorOwn, editorParent, editorDepth, editorChecked] = editorItems[index];
    if (depth !== editorDepth || checked !== editorChecked) return false;
    if (index === at) return true;
    if (words(own) !== words(editorOwn)) return false;
    const underIt = parent === textareaItems[at][0] && editorParent === editorItems[at][0];
    return underIt || (parent === null ? null : words(parent)) === (editorParent === null ? null : words(editorParent));
  });
}

/** Whether, after typing, the boxes differ only in the split's blank and, on the typed `Zed`,
 *  the split marks: the same words (`Zed text`) and, on every other non-blank character, the same
 *  marks; every other item is the same (`zedItem`), with the blanks `trims` lets go trimmed. Only
 *  a split before the blank (`trims.opening`) lets the editor's `Zed` carry split marks the box's
 *  lacks: one, or each of a link and the strong, emphasis or strikethrough nested in or around it,
 *  whichever is outside (`**[Bold text](address)**`, `[*Bold text*](address)`), since marks are
 *  read per character and not in their order of nesting. After the blank, the spec allows the one
 *  dropped space and nothing more, so `Zed` has the same marks in both boxes. */
function zedUnmarked(compared: Compared, splitMarks: readonly string[], trims: Trims): boolean {
  const { textareaText, editorMarkdown, leaves } = compared;
  const zed = zedItem(compared, (words) => trimmed(trims, words));
  if (zed === -1) return false;
  // The `Zed` item: the same plain words; then each non-blank character and its marks.
  const boxLeaves = leaves(textareaText)[zed] ?? [];
  const editorLeaves = leaves(editorMarkdown)[zed] ?? [];
  if (plainWords(boxLeaves) !== plainWords(editorLeaves)) return false;
  const box = characters(boxLeaves);
  const editor = characters(editorLeaves);
  if (box.map(({ each }) => each).join("") !== editor.map(({ each }) => each).join("")) return false;
  const at = box.map(({ each }) => each).join("").indexOf("Zed");
  if (at === -1) return false;
  return box.every(({ marks }, index) => {
    const editorMarks = editor[index].marks;
    if (index < at || index >= at + 3 || !trims.opening) return JSON.stringify(marks) === JSON.stringify(editorMarks);
    const extra = editorMarks.filter((mark) => !marks.includes(mark));
    return (
      marks.every((mark) => editorMarks.includes(mark)) &&
      extra.length > 0 &&
      extra.every((mark) => splitMarks.some((kind) => markOfKind(kind, mark)))
    );
  });
}

/** Whether a piece of a leaf is no character of `characters`: a blank, or a hard break, which
 *  Dispatch's tree holds as a node of its own with no mark, so its marks are never compared. */
const noCharacter = (each: string) => each.trim() === "" || each === HARD_BREAK;

/** Each of `pieces`' characters but blanks and hard breaks (`noCharacter`; an atom is one), with
 *  its sorted marks, and whether a blank or a hard break came right before it. */
function characters(pieces: readonly Leaf[]) {
  const out: { readonly each: string; readonly marks: readonly string[]; readonly afterBlank: boolean }[] = [];
  let blank = false;
  for (const leaf of pieces) {
    for (const each of leaf.kind === "atom" ? [leaf.value] : [...leaf.value]) {
      if (noCharacter(each)) {
        blank = true;
        continue;
      }
      out.push({ afterBlank: blank, each, marks: [...leaf.marks].sort() });
      blank = false;
    }
  }
  return out;
}

const isLink = (mark: string) => mark.startsWith("link:");

/** Whether, after typing, the boxes differ only where R7's sixth difference lets them, on the
 *  typed item (`span.item`), every other item being the same (`itemsAlikeBut`). The run is the
 *  typed characters (`span`) and the characters the link at the caret's edge (`link`) held right
 *  before typing. Both boxes have the same characters. Outside the run each character has the same
 *  marks in both boxes, and in the box the marks it had before typing. On the run the marks but
 *  links are the same in both, and each link the editor holds there is that link with its own
 *  address, as the typed words join it. In the box each character the link held keeps the marks
 *  it had before typing, that link included, but at a bare web address, which GFM reads anew
 *  around the typed words. */
function onlyLinkAroundZed(
  compared: Compared,
  span: TypedSpan,
  link: { readonly from: number; readonly to: number; readonly mark: string; readonly bare: boolean }
): boolean {
  const { textareaText, editorMarkdown, leaves, beforeTyping } = compared;
  if (beforeTyping === undefined || !itemsAlikeBut(compared, span.item)) return false;
  const box = characters(leaves(textareaText)[span.item] ?? []);
  const editor = characters(leaves(editorMarkdown)[span.item] ?? []);
  const before = characters(leaves(beforeTyping.text)[span.before] ?? []);
  const added = span.to - span.from;
  if (box.length !== editor.length || box.length !== before.length + added || box.some(({ each }, at) => each !== editor[at].each)) return false;
  const same = (one: readonly string[], other: readonly string[]) => JSON.stringify(one) === JSON.stringify(other);
  const unlinked = (marks: readonly string[]) => marks.filter((mark) => !isLink(mark));
  const ownLink = (marks: readonly string[]) => marks.every((mark) => !isLink(mark) || mark === link.mark);
  return box.every(({ marks }, at) => {
    const editorMarks = editor[at].marks;
    const onRun = same(unlinked(marks), unlinked(editorMarks)) && ownLink(editorMarks);
    if (span.from <= at && at < span.to) return onRun;
    const place = at < span.from ? at : at - added;
    const was = before[place].marks;
    if (place < link.from || place >= link.to) return same(marks, editorMarks) && same(marks, was);
    return onRun && (link.bare ? same(unlinked(marks), unlinked(was)) : same(marks, was));
  });
}
