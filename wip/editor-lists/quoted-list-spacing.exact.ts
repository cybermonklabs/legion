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

type Stack = readonly string[];

interface Place {
  readonly quoted: boolean;
  readonly inFootnote: boolean;
  readonly quotedInFootnote: boolean;
  readonly inTypedBlock: boolean;
}

function placeOf(stack: Stack): Place {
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

interface Ending {
  readonly list: List;
  readonly inFootnote: boolean;
}

function innermostListEnding(block: Block | undefined): Ending | undefined {
  if (block?.type === "list") {
    const last = lastItemOf(block)?.children?.at(-1);
    return innermostListEnding(last) ?? { list: block, inFootnote: false };
  }
  if (block?.type !== "footnoteDefinition") return undefined;
  const ending = innermostListEnding(block.children?.at(-1));
  return ending && { ...ending, inFootnote: true };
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

function endsInWords(block: Block): boolean {
  const leaf = lastLeafOf(block);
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

function runsIntoTheBlockAbove(block: Block, above: Block): boolean {
  if (OPENS_BELOW_WORDS.has(block.type)) return false;
  if (block.type === "heading" && !isUnderlined(block)) return false;
  return endsInWords(above) || (block.type === "table" && lastLeafOf(above)?.type === "table");
}

function isWrittenEmpty(block: Block | undefined): boolean {
  if (block?.type !== "footnoteDefinition" && block?.type !== "containerDirective") return false;
  const [only, ...rest] = block.children ?? [];
  return !rest.length && (!only || (only.type === "paragraph" && !only.children?.length));
}

interface Marking {
  readonly marked: List | Item;
  readonly blanks: number;
  readonly inQuoteAlone: boolean;
}

type Below = "container" | "block" | "end";

function markingBelow(block: Block, below: Below, place: Place): Marking | undefined {
  const ending = innermostListEnding(block);
  const item = ending && lastItemOf(ending.list);
  if (ending === undefined || item === undefined) return undefined;
  const last = item.children?.at(-1);
  const inQuoteAlone = place.quoted && !place.inFootnote && !ending.inFootnote;
  if (below !== "end" && place.inFootnote && (below === "container" || place.inTypedBlock)) {
    return { marked: item, blanks: 1, inQuoteAlone };
  }
  if (!place.quoted) return undefined;
  const marked = place.quotedInFootnote || last?.type === "footnoteDefinition" ? item : ending.list;
  const belowAQuote = place.inTypedBlock && !place.quotedInFootnote && last?.type === "blockquote";
  const endsInAnEmptyFootnote = last?.type === "footnoteDefinition" && isWrittenEmpty(last);
  const oneIsEnough =
    below === "container" || (below === "block" && place.inTypedBlock) || endsInAnEmptyFootnote;
  const fewest = oneIsEnough ? 1 : 2;
  return { marked, blanks: belowAQuote ? fewest + 1 : fewest, inQuoteAlone };
}

function markingBelowItem(item: Item, place: Place): Marking | undefined {
  const last = item.children?.at(-1);
  if (last !== undefined && innermostListEnding(last) && (place.quoted || place.inTypedBlock)) {
    return markingBelow(last, "block", place);
  }
  if (place.quoted && last?.type === "footnoteDefinition") {
    return { marked: item, blanks: isWrittenEmpty(last) ? 1 : 2, inQuoteAlone: false };
  }
  return place.inFootnote ? { marked: item, blanks: 1, inQuoteAlone: false } : undefined;
}

function holdsABlankLine(blocks: readonly Block[], stack: Stack): boolean {
  return blocks.some((block, at) => {
    if (at > 0 && blanksBetween(blocks[at - 1], block, stack) !== 0) return true;
    if (block.type !== "footnoteDefinition" && block.type !== "containerDirective") return false;
    if (isWrittenEmpty(block)) return block.type === "containerDirective";
    return holdsABlankLine(block.children, [...stack, block.type]);
  });
}

function showsItsSpread({ marked, inQuoteAlone }: Marking, stack: Stack): boolean {
  if (marked.type === "listItem") return holdsABlankLine(marked.children ?? [], stack);
  return (
    inQuoteAlone &&
    marked.children.slice(0, -1).some((item) => item.children?.at(-1)?.type !== "list")
  );
}

const needsMarking = (marking: Marking, stack: Stack): boolean =>
  !!marking.marked.spread && !showsItsSpread(marking, stack);

function blanksBetween(left: Block | Item, right: Block | Item, stack: Stack): number | undefined {
  const place = placeOf(stack);
  const marking =
    left.type === "listItem"
      ? markingBelowItem(left, place)
      : markingBelow(left, CONTAINERS.has(right.type) ? "container" : "block", place);
  if (marking !== undefined && needsMarking(marking, stack)) return marking.blanks;
  if (CONTAINERS.has(left.type) && runsIntoTheBlockAbove(right, left)) return 1;
  return marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined;
}

export const quotedListJoin: Join = (left, right, _parent, { stack }) =>
  blanksBetween(left, right, stack);

function keepingItsSpacing(write: Handle): Handle {
  return (block: Block, parent, state, info) => {
    const written = write(block, parent, state, info);
    const place = placeOf(state.stack);
    const endsItsContainer =
      parent?.type !== "listItem" &&
      parent?.type !== "footnoteDefinition" &&
      parent?.children.at(-1) === block;
    if (!place.quoted || !endsItsContainer) return written;
    const marking = markingBelow(block, "end", place);
    if (marking === undefined || !needsMarking(marking, state.stack)) return written;
    return written + "\n".repeat(marking.blanks);
  };
}

export const quotedListHandlers = { list: keepingItsSpacing(defaultHandlers.list) };

export function keepSpacingBelowFootnotes({ handlers }: State): void {
  const { footnoteDefinition } = handlers as Record<string, Handle | undefined>;
  if (footnoteDefinition !== undefined) {
    Object.assign(handlers, { footnoteDefinition: keepingItsSpacing(footnoteDefinition) });
  }
}
