import { defaultHandlers, type Handle, type State } from "mdast-util-to-markdown";
import type { Options } from "remark-stringify";

type Join = NonNullable<Options["join"]>[number];
type Block = Parameters<Join>[0];
type List = Extract<Block, { type: "list" }>;
type Item = List["children"][number];

const CONTAINERS = new Set<string>(["list", "blockquote", "footnoteDefinition"]);
const OPENS_BELOW_WORDS = new Set<string>([
  ...CONTAINERS,
  "code",
  "containerDirective",
  "thematicBreak",
]);
const OPENS_AN_HTML_BLOCK = /^<(?:[!?]|[^\n]*>)/;

interface Place {
  readonly quoted: boolean;
  readonly inFootnote: boolean;
  readonly quotedInFootnote: boolean;
  readonly inTypedBlock: boolean;
}

function placeOf({ stack }: State): Place {
  const quote = stack.indexOf("blockquote");
  const footnote = stack.lastIndexOf("footnoteDefinition");
  const outermost = footnote >= 0 ? footnote : quote;
  return {
    quoted: quote >= 0,
    inFootnote: footnote >= 0,
    quotedInFootnote: footnote >= 0 && stack.lastIndexOf("blockquote") > footnote,
    inTypedBlock: outermost >= 0 && stack.indexOf("containerDirective", outermost) >= 0,
  };
}

const lastItemOf = (list: List): Item | undefined => list.children?.at(-1);

function innermostLastList(list: List): List {
  const last = lastItemOf(list)?.children?.at(-1);
  return last?.type === "list" ? innermostLastList(last) : list;
}

function lastLeafOf(block: Block | undefined): Block | undefined {
  switch (block?.type) {
    case "list":
      return lastLeafOf(lastItemOf(block)?.children?.at(-1));
    case "blockquote":
    case "footnoteDefinition":
      return lastLeafOf(block.children?.at(-1));
    default:
      return block;
  }
}

function endsInWords(list: List): boolean {
  const leaf = lastLeafOf(list);
  if (leaf?.type !== "paragraph" || !leaf.children?.length) return false;
  const [first, ...rest] = leaf.children;
  return rest.length > 0 || first.type !== "html" || !OPENS_AN_HTML_BLOCK.test(first.value);
}

interface Inline {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly Inline[];
}

function holdsALineBreak(inline: Inline): boolean {
  return (
    inline.type === "break" ||
    /[\r\n]/.test(inline.value ?? "") ||
    !!inline.children?.some(holdsALineBreak)
  );
}

function isUnderlined(block: Block): boolean {
  return block.type === "heading" && block.depth < 3 && holdsALineBreak(block);
}

function runsIntoTheListAbove(block: Block, list: List): boolean {
  if (OPENS_BELOW_WORDS.has(block.type)) return false;
  if (block.type === "heading" && !isUnderlined(block)) return false;
  return endsInWords(list) || (block.type === "table" && lastLeafOf(list)?.type === "table");
}

function showsItsSpread(marked: List | Item, inQuoteAlone: boolean): boolean {
  if (marked.type === "listItem") return (marked.children?.length ?? 0) > 1;
  return (
    inQuoteAlone &&
    marked.children.slice(0, -1).some((item) => item.children?.at(-1)?.type !== "list")
  );
}

interface Marking {
  readonly marked: List | Item;
  readonly blanks: 1 | 2;
}

function markingBelow(list: List, place: Place, beforeContainer: boolean): Marking | undefined {
  const inner = innermostLastList(list);
  const item = lastItemOf(inner);
  const last = item?.children?.at(-1)?.type;
  if (item === undefined) return undefined;
  if (place.inFootnote) {
    if (beforeContainer || place.inTypedBlock) return { marked: item, blanks: 1 };
    if (!place.quoted) return undefined;
    const marksTheItem = place.quotedInFootnote || last === "footnoteDefinition";
    return { marked: marksTheItem ? item : inner, blanks: 2 };
  }
  if (!place.quoted) return undefined;
  const marked = last === "footnoteDefinition" ? item : inner;
  if (place.inTypedBlock) return { marked, blanks: last === "blockquote" ? 2 : 1 };
  return { marked, blanks: beforeContainer ? 1 : 2 };
}

function markingBelowItem(item: Item, place: Place): Marking | undefined {
  const last = item.children?.at(-1);
  if (last?.type === "list") return markingBelow(last, place, false);
  if (last?.type === "footnoteDefinition" && place.quoted) return { marked: item, blanks: 2 };
  return place.inFootnote ? { marked: item, blanks: 1 } : undefined;
}

function needsMarking({ marked }: Marking, place: Place): boolean {
  return !!marked.spread && !showsItsSpread(marked, place.quoted && !place.inFootnote);
}

export const quotedListJoin: Join = (left, right, _parent, state) => {
  if (left.type !== "list" && left.type !== "listItem") return;
  const place = placeOf(state);
  const marking =
    left.type === "list"
      ? markingBelow(left, place, CONTAINERS.has(right.type))
      : markingBelowItem(left, place);
  if (marking === undefined) return;
  if (needsMarking(marking, place)) return marking.blanks;
  if (left.type === "list" && runsIntoTheListAbove(right, left)) return 1;
  return !marking.marked.spread && marking.blanks === 1 ? 0 : undefined;
};

const listWithItsSpacing: Handle = (list: List, parent, state, info) => {
  const written = defaultHandlers.list(list, parent, state, info);
  const place = placeOf(state);
  if (!place.quoted || place.inFootnote || parent?.children.at(-1) !== list) return written;
  if (parent.type !== "blockquote" && parent.type !== "containerDirective") return written;
  const marking = markingBelow(list, place, false);
  if (marking === undefined || !needsMarking(marking, place)) return written;
  return written + "\n".repeat(marking.blanks + (place.inTypedBlock ? 1 : 0));
};

export const quotedListHandlers = { list: listWithItsSpacing };
