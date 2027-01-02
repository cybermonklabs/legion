import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import type { Options } from "remark-stringify";

import { opensWithABareMarker } from "./empty-list-paragraph.js";
import { engineReader } from "./engine-reader.js";
import { footnoteHandlers } from "./footnote-writer.js";

type Join = NonNullable<Options["join"]>[number];
type Block = Parameters<Join>[0];
type Parents = Parameters<Join>[2];
type List = Extract<Block, { type: "list" }>;
type Item = List["children"][number];

const CONTAINERS = new Set<string>(["list", "blockquote", "footnoteDefinition"]);
const OPENS_BELOW_WORDS = new Set<string>([
  ...CONTAINERS,
  "code",
  "containerDirective",
  "html",
  "thematicBreak",
]);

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

interface Leaf {
  readonly block: Block | undefined;
  readonly item?: Item;
}

function lastLeafOf(block: Block | undefined, item?: Item): Leaf {
  switch (block?.type) {
    case "list": {
      const last = lastItemOf(block);
      return lastLeafOf(last?.children?.at(-1), last);
    }
    case "blockquote":
    case "footnoteDefinition":
      return lastLeafOf(block.children?.at(-1));
    default:
      return { block, item };
  }
}

function isAnHtmlBlock(block: Block, lineAbove = ""): boolean {
  if (block.type !== "paragraph") return false;
  const [only, ...rest] = block.children ?? [];
  if (only?.type !== "html" || rest.length > 0) return false;
  const [opening] = only.value.split(/[\r\n]/, 1);
  return engineReader.parse(lineAbove + opening).children.at(-1)?.type === "html";
}

function endsInWords(block: Block): boolean {
  const { block: leaf, item } = lastLeafOf(block);
  if (leaf?.type !== "paragraph" || !leaf.children?.length) return false;
  const followsACheckbox = typeof item?.checked === "boolean" && item.children.at(0) === leaf;
  return followsACheckbox || !isAnHtmlBlock(leaf);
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
  if (above.type === "blockquote" && block.type === "blockquote") return true;
  if (OPENS_BELOW_WORDS.has(block.type) || isAnHtmlBlock(block, "words\n")) return false;
  if (block.type === "heading" && !isUnderlined(block)) return false;
  return endsInWords(above) || lastLeafOf(above).block?.type === "table";
}

function holdNothing(blocks: readonly Block[] = []): boolean {
  return blocks.every(isWrittenAsNothing);
}

function isWrittenAsNothing(block: Block): boolean {
  if (block.type === "footnoteDefinition") return holdNothing(block.children);
  return block.type === "paragraph" && !block.children?.length;
}

interface Marking {
  readonly marked: List | Item;
  readonly blanks: number;
  readonly stack: Stack;
}

type Below = "container" | "block" | "end";

function isEmptyInAnotherItem({ children = [] }: Item, stack: Stack): boolean {
  const isEmpty = children.every((block) => block.type === "paragraph" && holdNothing([block]));
  return isEmpty && stack.includes("listItem");
}

function markingBelow(block: Block, below: Below, stack: Stack): Marking | undefined {
  const place = placeOf(stack);
  const ending = innermostListEnding(block, stack);
  const item = ending && lastItemOf(ending.list);
  if (ending === undefined || item === undefined) return undefined;
  const { stack: within } = ending;
  if (isEmptyInAnotherItem(item, stack)) return undefined;
  const last = item.children?.at(-1);
  const endsInAFootnote = last?.type === "footnoteDefinition";
  const endsInNothing = endsInAFootnote && holdNothing(last.children);
  if (endsInNothing && below === "container") return { marked: item, blanks: 0, stack: within };
  if (below !== "end" && place.inFootnote && (below === "container" || place.inTypedBlock)) {
    return { marked: item, blanks: 1, stack: within };
  }
  if (!place.quoted) return undefined;
  const marked = place.quotedInFootnote || endsInAFootnote ? item : ending.list;
  const belowAQuote = place.inTypedBlock && !place.quotedInFootnote && last?.type === "blockquote";
  const oneIsEnough =
    below === "container" || (below === "block" && place.inTypedBlock) || endsInNothing;
  const fewest = oneIsEnough ? 1 : 2;
  return { marked, blanks: belowAQuote ? fewest + 1 : fewest, stack: within };
}

function markingBelowItem(item: Item, stack: Stack): Marking | undefined {
  if (isEmptyInAnotherItem(item, stack)) return undefined;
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

function markingBetween(above: Block, block: Block, parent: Parents, stack: Stack) {
  if (above.type === "listItem") return markingBelowItem(above, stack);
  const below = CONTAINERS.has(block.type) ? "container" : "block";
  const marking = markingBelow(above, below, stack);
  if (marking || parent.type !== "listItem" || above.type !== "footnoteDefinition") return marking;
  if (below === "container" || !placeOf(stack).quoted || holdNothing(above.children))
    return undefined;
  return { marked: parent, blanks: 2, stack };
}

function holdsABlankLine(parent: Parents, stack: Stack): boolean {
  const blocks: readonly Block[] = parent.children ?? [];
  return blocks.some((block, at) => {
    if (at > 0 && !markingBetween(blocks[at - 1], block, parent, stack)) return true;
    if (block.type !== "footnoteDefinition" && block.type !== "containerDirective") return false;
    if (holdNothing(block.children)) return block.type === "containerDirective";
    return holdsABlankLine(block, [...stack, block.type]);
  });
}

function showsItsSpread({ marked, stack }: Marking): boolean {
  if (marked.type === "listItem") return holdsABlankLine(marked, stack);
  const { inTypedBlock } = placeOf(stack);
  return marked.children.slice(0, -1).some((item) => {
    if (inTypedBlock && item.children?.at(-1)?.type === "blockquote") return false;
    return !markingBelowItem(item, stack);
  });
}

const needsMarking = (marking: Marking): boolean =>
  marking.blanks > 0 && !!marking.marked.spread && !showsItsSpread(marking);

export const quotedListJoin: Join = (above, block, parent, { stack }) => {
  const marking = markingBetween(above, block, parent, stack);
  if (marking !== undefined && needsMarking(marking)) return marking.blanks;
  if (CONTAINERS.has(above.type) && runsIntoTheBlockAbove(block, above)) return 1;
  return marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined;
};

function keepingItsSpacing(write: Handle): Handle {
  return (block: Block, parent, state, info) => {
    const written = write(block, parent, state, info);
    const endsItsContainer =
      parent?.type !== "listItem" &&
      parent?.type !== "footnoteDefinition" &&
      parent?.children.at(-1) === block;
    if (!endsItsContainer) return written;
    const marking = markingBelow(block, "end", state.stack);
    if (marking === undefined || !needsMarking(marking)) return written;
    return written + "\n".repeat(marking.blanks);
  };
}

const writeQuote: Handle = (quote, parent, state, info) => {
  const written = defaultHandlers.blockquote(quote, parent, state, info);
  if (parent?.type !== "listItem" || parent.spread || !opensWithABareMarker(quote)) return written;
  const above = parent.children[parent.children.indexOf(quote) - 1];
  const isBelowWords = above?.type === "paragraph" && !!above.children?.length;
  return isBelowWords ? `>\n${written}` : written;
};

export const quotedListHandlers = {
  blockquote: writeQuote,
  list: keepingItsSpacing(defaultHandlers.list),
  footnoteDefinition: keepingItsSpacing(footnoteHandlers.footnoteDefinition),
};
