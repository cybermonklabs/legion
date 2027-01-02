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
  readonly stack: Stack;
}

function innermostListEnding(block: Block | undefined, stack: Stack): Ending | undefined {
  if (block?.type === "list") {
    const last = lastItemOf(block)?.children?.at(-1);
    return innermostListEnding(last, stack) ?? { list: block, stack };
  }
  if (block?.type !== "footnoteDefinition") return undefined;
  return innermostListEnding(block.children?.at(-1), [...stack, block.type]);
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

function holdNothing([only, ...rest]: readonly Block[] = []): boolean {
  return !rest.length && (!only || (only.type === "paragraph" && !only.children?.length));
}

interface Marking {
  readonly marked: List | Item;
  readonly blanks: number;
  readonly stack: Stack;
}

type Below = "container" | "block" | "end";

function markingBelow(block: Block, below: Below, stack: Stack): Marking | undefined {
  const place = placeOf(stack);
  const ending = innermostListEnding(block, stack);
  const item = ending && lastItemOf(ending.list);
  if (ending === undefined || item === undefined) return undefined;
  if (below !== "end" && place.inFootnote && (below === "container" || place.inTypedBlock)) {
    return { marked: item, blanks: 1, stack: ending.stack };
  }
  if (!place.quoted) return undefined;
  const last = item.children?.at(-1);
  const marked = place.quotedInFootnote || last?.type === "footnoteDefinition" ? item : ending.list;
  const belowAQuote = place.inTypedBlock && !place.quotedInFootnote && last?.type === "blockquote";
  const oneIsEnough =
    below === "container" ||
    (below === "block" && place.inTypedBlock) ||
    (last?.type === "footnoteDefinition" && holdNothing(last.children));
  const fewest = oneIsEnough ? 1 : 2;
  return { marked, blanks: belowAQuote ? fewest + 1 : fewest, stack: ending.stack };
}

function markingBelowItem(item: Item, stack: Stack): Marking | undefined {
  const { quoted, inFootnote, inTypedBlock } = placeOf(stack);
  const last = item.children?.at(-1);
  if (last !== undefined && innermostListEnding(last, stack) && (quoted || inTypedBlock)) {
    return markingBelow(last, "block", stack);
  }
  if (quoted && last?.type === "footnoteDefinition") {
    return { marked: item, blanks: holdNothing(last.children) ? 1 : 2, stack };
  }
  return inFootnote ? { marked: item, blanks: 1, stack } : undefined;
}

function holdsABlankLine(blocks: readonly Block[], stack: Stack): boolean {
  return blocks.some((block, at) => {
    if (at > 0 && blanksBetween(blocks[at - 1], block, stack) !== 0) return true;
    if (block.type !== "footnoteDefinition" && block.type !== "containerDirective") return false;
    if (holdNothing(block.children)) return block.type === "containerDirective";
    return holdsABlankLine(block.children, [...stack, block.type]);
  });
}

function showsItsSpread({ marked, stack }: Marking): boolean {
  if (marked.type === "listItem") return holdsABlankLine(marked.children ?? [], stack);
  const { quoted, inFootnote } = placeOf(stack);
  return (
    quoted &&
    !inFootnote &&
    marked.children.slice(0, -1).some((item) => item.children?.at(-1)?.type !== "list")
  );
}

const needsMarking = (marking: Marking): boolean =>
  !!marking.marked.spread && !showsItsSpread(marking);

function blanksBetween(left: Block | Item, right: Block | Item, stack: Stack): number | undefined {
  const marking =
    left.type === "listItem"
      ? markingBelowItem(left, stack)
      : markingBelow(left, CONTAINERS.has(right.type) ? "container" : "block", stack);
  if (marking !== undefined && needsMarking(marking)) return marking.blanks;
  if (CONTAINERS.has(left.type) && runsIntoTheBlockAbove(right, left)) return 1;
  return marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined;
}

export const quotedListJoin: Join = (left, right, _parent, { stack }) =>
  blanksBetween(left, right, stack);

function keepingItsSpacing(write: Handle): Handle {
  return (block: Block, parent, state, info) => {
    const written = write(block, parent, state, info);
    const endsItsContainer =
      parent?.type !== "listItem" &&
      parent?.type !== "footnoteDefinition" &&
      parent?.children.at(-1) === block;
    if (!endsItsContainer || !placeOf(state.stack).quoted) return written;
    const marking = markingBelow(block, "end", state.stack);
    if (marking === undefined || !needsMarking(marking)) return written;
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
