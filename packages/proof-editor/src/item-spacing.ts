interface SpacedNode {
  type: string;
  value?: string;
  depth?: number;
  ordered?: boolean | null;
  start?: number | null;
  spread?: boolean | null;
  checked?: boolean | null;
  children?: SpacedNode[];
  data?: { directiveLabel?: boolean; htmlBlock?: boolean };
}

type BlockKind =
  | "code"
  | "empty"
  | "footnote"
  | "heading"
  | "item"
  | "list"
  | "paragraph"
  | "quote"
  | "rule"
  | "table"
  | "typed";

interface Block {
  kind: BlockKind;
  node: SpacedNode;
  children: Block[];
  breaks: boolean;
}

interface Scope {
  block: Block;
  outer: Scope | undefined;
  items: number;
  quotes: number;
  footnoteQuotes?: number | undefined;
  typedQuotes?: number | undefined;
}

const KINDS = new Map<string, BlockKind>([
  ["blockquote", "quote"],
  ["code", "code"],
  ["containerDirective", "typed"],
  ["footnoteDefinition", "footnote"],
  ["heading", "heading"],
  ["list", "list"],
  ["listItem", "item"],
  ["table", "table"],
  ["thematicBreak", "rule"],
]);

const HOLDS_BLOCKS = new Set<BlockKind>(["footnote", "item", "list", "quote", "typed"]);

const OPENS_AFTER_A_PARAGRAPH = new Set<BlockKind>(["code", "footnote", "quote", "rule", "typed"]);

const FOOTNOTE_INDENT = "    ";

const EMPTY: Block = { kind: "empty", node: { type: "paragraph" }, children: [], breaks: false };

const WORDS: Block = { kind: "paragraph", node: { type: "text" }, children: [], breaks: false };

const writesNothing = (node: SpacedNode): boolean =>
  node.type === "break" || node.children?.every(writesNothing) === true;

const inlineLeaves = (node: SpacedNode): SpacedNode[] =>
  node.children === undefined ? [node] : node.children.flatMap(inlineLeaves);

function spansLines(node: SpacedNode): boolean {
  const leaves = inlineLeaves(node);
  const first = leaves.findIndex((leaf) => leaf.type === "break");
  return (
    (first >= 0 && leaves.slice(first).some((leaf) => leaf.type !== "break")) ||
    leaves.some((leaf) => leaf.type === "html" && leaf.value?.includes("\n") === true)
  );
}

function blockOf(node: SpacedNode): Block {
  const kind = KINDS.get(node.type) ?? "paragraph";
  if (kind === "paragraph" && writesNothing(node)) return { ...EMPTY, node };
  if (!HOLDS_BLOCKS.has(kind)) return { kind, node, children: [], breaks: spansLines(node) };
  const nodes = (node.children ?? []).filter((child) => child.data?.directiveLabel !== true);
  const children = nodes.map(blockOf);
  if (typeof node.checked === "boolean") children[0] = WORDS;
  else if (kind === "item" && children.length > 1 && children[0]?.kind === "empty")
    children.shift();
  return { kind, node, children: children.length > 0 ? children : [EMPTY], breaks: false };
}

const lastOf = (block: Block): Block => block.children.at(-1) ?? EMPTY;

const isEmpty = (block: Block): boolean =>
  block.children.length === 1 && block.children[0]?.kind === "empty";

const isWritten = (block: Block): boolean => block.kind !== "empty";

const isSpread = (block: Block): boolean => block.node.spread === true;

const startOf = (list: Block): number => list.node.start ?? 1;

const standsOffAlone = (block: Block): boolean =>
  block.kind === "quote" || block.kind === "footnote" || block.kind === "list";

const inFootnote = (scope: Scope | undefined): boolean => scope?.footnoteQuotes !== undefined;

const quotesAround = (scope: Scope | undefined): number => scope?.quotes ?? 0;

const itemsAround = (scope: Scope | undefined): number => scope?.items ?? 0;

const inQuotedTypedBlock = (scope: Scope | undefined): boolean => (scope?.typedQuotes ?? 0) > 0;

function entered(block: Block, outer: Scope | undefined): Scope {
  const scope: Scope = {
    block,
    outer,
    items: itemsAround(outer) + (block.kind === "item" ? 1 : 0),
    quotes: quotesAround(outer) + (block.kind === "quote" ? 1 : 0),
    footnoteQuotes: outer?.footnoteQuotes,
    typedQuotes: outer?.typedQuotes,
  };
  if (block.kind === "footnote") scope.footnoteQuotes = scope.quotes;
  if (block.kind === "typed") scope.typedQuotes = scope.quotes;
  return scope;
}

function itemAround(scope: Scope | undefined): Block | undefined {
  for (let at = scope; at !== undefined; at = at.outer) {
    if (at.block.kind === "quote") return undefined;
    if (at.block.kind === "item") return at.block;
  }
  return undefined;
}

function endsInParagraph(block: Block): boolean {
  if (block.kind === "list") return endsInParagraph(lastOf(lastOf(block)));
  if (block.kind === "quote") return endsInParagraph(lastOf(block));
  return block.kind === "paragraph";
}

function endsInClosedList(block: Block): boolean {
  const last = lastOf(block);
  if (last.kind === "list") return !endsInParagraph(last);
  return last.kind === "quote" && endsInClosedList(last);
}

function opensAfterParagraph(block: Block): boolean {
  if (block.kind === "heading") return !block.breaks;
  if (block.kind !== "list") return OPENS_AFTER_A_PARAGRAPH.has(block.kind);
  if (block.node.ordered === true && startOf(block) !== 1) return false;
  const item = block.children[0] ?? EMPTY;
  const opening = item.children[0] ?? EMPTY;
  return opening.kind === "list" ? opensAfterParagraph(opening) : !isEmpty(item);
}

function opensAfter(previous: Block, block: Block): boolean {
  if (block.kind === "table") return previous.kind === "paragraph";
  if (block.kind === "list" && previous.kind !== "paragraph") return true;
  return opensAfterParagraph(block);
}

function continuesTable(block: Block): boolean {
  if (block.kind === "heading") return block.breaks && (block.node.depth ?? 1) <= 2;
  if (block.kind === "list") return block.node.ordered === true && startOf(block) !== 1;
  return block.kind === "paragraph" || block.kind === "table";
}

function opensWithListThatCannotInterrupt(block: Block): boolean {
  let first = block;
  while (first.kind === "quote" && first.children[0] !== undefined) {
    first = first.children[0];
    if (first.kind === "list") return !opensAfterParagraph(first);
  }
  return false;
}

function separatesItsBlocks(blocks: readonly Block[]): boolean {
  return blocks
    .slice(0, -1)
    .some((previous) => previous.kind !== "footnote" && previous.kind !== "list");
}

function spreadByItsOwnLines(block: Block, quoted: boolean, nested: boolean): boolean {
  if (!isSpread(block)) return false;
  if (block.kind === "item") {
    const [only] = block.children;
    if (block.children.length === 1 && only?.kind === "footnote") {
      return separatesItsBlocks(only.children);
    }
    return block.children.length > 1;
  }
  return (
    quoted &&
    block.children
      .slice(0, -1)
      .some((item) => lastOf(item).kind !== "list" && !(nested && isEmpty(item)))
  );
}

function spacedAfter(list: Block, quoted: boolean): Block {
  const item = lastOf(list);
  const last = lastOf(item);
  if (last.kind === "list") return spacedAfter(last, quoted);
  return quoted && last.kind !== "footnote" ? list : item;
}

function spacingAfterList(
  list: Block,
  next: Block,
  scope: Scope | undefined
): { spaced: Block; blanks: number } | undefined {
  const quotes = quotesAround(scope);
  const apart = standsOffAlone(next);
  const inTyped = inQuotedTypedBlock(scope);
  let spaced: Block;
  let blanks = 1;
  if (inFootnote(scope)) {
    if (quotes === 0 && !apart) return undefined;
    spaced = spacedAfter(list, !apart && quotes === scope?.footnoteQuotes);
    if (!apart) blanks = 2;
  } else if (quotes > 0) {
    spaced = spacedAfter(list, true);
    if (apart || inTyped) {
      if (inTyped && lastOf(lastOf(spaced)).kind === "quote") blanks = 2;
    } else {
      blanks = 2;
    }
  } else {
    return undefined;
  }
  const quoted = quotes > 0 && !inFootnote(scope);
  return spreadByItsOwnLines(spaced, quoted, itemsAround(scope) > 0)
    ? undefined
    : { spaced, blanks };
}

const endsInFootnote = (item: Block, scope: Scope | undefined): boolean =>
  quotesAround(scope) > 0 && !inFootnote(scope) && lastOf(item).kind === "footnote";

const blanksSpreadingFootnote = (next: Block): number => (standsOffAlone(next) ? 1 : 2);

function blanksAfterFootnoteItem(item: Block, next: Block, scope: Scope | undefined): number {
  if (isSpread(item) && !spreadByItsOwnLines(item, true, itemsAround(scope) > 0)) {
    return blanksSpreadingFootnote(next);
  }
  return standsOffAlone(next) || next.kind === "item" || endsInClosedList(lastOf(item)) ? 0 : 1;
}

function blanksAfterList(
  list: Block,
  next: Block,
  scope: Scope | undefined
): { blanks: number; exact: boolean } {
  if (endsInFootnote(lastOf(list), scope)) {
    return { blanks: blanksAfterFootnoteItem(lastOf(list), next, scope), exact: true };
  }
  const spacing = spacingAfterList(list, next, scope);
  if (spacing !== undefined && isSpread(spacing.spaced)) {
    return { blanks: spacing.blanks, exact: true };
  }
  const opensOnNextLine =
    next.kind === "list" || opensAfterParagraph(next) || !endsInParagraph(list);
  const blankWouldSpread =
    spacing?.blanks === 1 ||
    (inFootnote(scope) &&
      scope?.typedQuotes !== undefined &&
      scope.quotes === 0 &&
      !isSpread(spacedAfter(list, false))) ||
    (itemsAround(scope) > 0 && isEmpty(lastOf(list)));
  return opensOnNextLine && blankWouldSpread
    ? { blanks: 0, exact: true }
    : { blanks: 1, exact: false };
}

function blanksAfterItem(list: Block, item: Block, scope: Scope | undefined): number {
  const quotes = quotesAround(scope);
  const last = lastOf(item);
  if (inFootnote(scope)) {
    if (quotes > 0 && last.kind === "list") {
      return isSpread(spacedAfter(last, quotes === scope?.footnoteQuotes)) ? 2 : 0;
    }
    return isSpread(item) && !spreadByItsOwnLines(item, false, false) ? 1 : 0;
  }
  if (quotes > 0 && last.kind === "list") {
    const spaced = spacedAfter(last, true);
    return isSpread(spaced) && !spreadByItsOwnLines(spaced, true, true) ? 2 : 0;
  }
  if (itemsAround(scope) > 0 && isEmpty(item)) {
    if (quotes > 0) return 0;
    const atAnother = list.children
      .slice(0, -1)
      .some((other) => !isEmpty(other) && lastOf(other).kind !== "list");
    if (atAnother) return 0;
  }
  return isSpread(list) ? 1 : 0;
}

const blankLines = (prefix: string, count: number): string => `${prefix.trimEnd()}\n`.repeat(count);

function otherMarkers(blocks: readonly Block[]): boolean[] {
  let ordered: boolean | undefined;
  let other = false;
  return blocks.map((block) => {
    if (!isWritten(block)) return false;
    const next = block.kind === "list" ? block.node.ordered === true : undefined;
    other = next !== undefined && next === ordered && !other;
    ordered = next;
    return other;
  });
}

function writeBlocks(blocks: readonly Block[], prefix: string, scope: Scope | undefined): string {
  const others = otherMarkers(blocks);
  let text = "";
  for (const [index, block] of blocks.entries()) {
    const previous = blocks[index - 1];
    if (previous !== undefined) {
      const blanks = previous.kind === "list" ? blanksAfterList(previous, block, scope).blanks : 1;
      text += `\n${blankLines(prefix, blanks)}${prefix}`;
    }
    text += writeBlock(block, prefix, scope, others[index] === true);
  }
  return text;
}

function blanksInItem(
  blocks: readonly Block[],
  index: number,
  spread: boolean,
  scope: Scope | undefined
): number {
  const previous = blocks[index - 1] ?? EMPTY;
  const block = blocks[index] ?? EMPTY;
  const afterParagraph = previous.kind === "paragraph" || previous.kind === "empty";
  const blanks =
    spread ||
    (afterParagraph && (block.kind === "paragraph" || block.kind === "empty")) ||
    (previous.kind === "table" && continuesTable(block)) ||
    (!opensAfter(previous, block) && endsInParagraph(previous)) ||
    (previous.kind === "quote" && block.kind === "quote")
      ? 1
      : 0;
  if (previous.kind === "list") {
    const after = blanksAfterList(previous, block, scope);
    return after.exact ? after.blanks : blanks;
  }
  if (previous.kind !== "footnote" || quotesAround(scope) === 0 || standsOffAlone(block)) {
    return blanks;
  }
  const own = isEmpty(previous) ? 1 : 0;
  if (spread && !separatesItsBlocks(blocks)) return blanksSpreadingFootnote(block) - own;
  if (spread || (own === 0 && !opensAfterParagraph(block) && !endsInClosedList(previous))) return 1;
  return blanks;
}

function writeItemBlocks(
  blocks: readonly Block[],
  spread: boolean,
  prefix: string,
  indent: string,
  scope: Scope | undefined
): string {
  const others = otherMarkers(blocks);
  let text = "";
  for (const [index, block] of blocks.entries()) {
    if (index > 0) {
      const blanks = blanksInItem(blocks, index, spread, scope);
      text += `\n${blankLines(prefix, blanks)}${indent}`;
      const afterParagraph = blocks[index - 1]?.kind === "paragraph";
      if (blanks === 0 && afterParagraph && opensWithListThatCannotInterrupt(block)) {
        text += `>\n${indent}`;
      }
    }
    text += writeBlock(block, indent, scope, others[index] === true);
  }
  return text;
}

function nestsEmptyBullets(item: Block): boolean {
  let inner = item;
  let levels = 0;
  for (let list = item.children[0]; list?.kind === "list" && list.node.ordered !== true; ) {
    inner = list.children[0] ?? EMPTY;
    list = inner.children[0];
    levels += 1;
  }
  return levels > 1 && isEmpty(inner);
}

function writeList(list: Block, prefix: string, scope: Scope | undefined, other: boolean): string {
  let text = "";
  for (const [index, item] of list.children.entries()) {
    const previous = list.children[index - 1];
    if (previous !== undefined) {
      const blanks = endsInFootnote(previous, scope)
        ? blanksAfterFootnoteItem(previous, item, scope)
        : blanksAfterItem(list, previous, scope);
      text += `\n${blankLines(prefix, blanks)}${prefix}`;
    }
    const number = Math.min(startOf(list) + index, 999_999_999);
    const bullet = other ? "* " : "- ";
    const marker = list.node.ordered === true ? `${number}${other ? ")" : "."} ` : bullet;
    const indent = prefix + " ".repeat(marker.length);
    const ownLine = marker === "- " && nestsEmptyBullets(item) ? `\n${indent}` : "";
    const body = writeItemBlocks(
      item.children,
      isSpread(item),
      prefix,
      indent,
      entered(item, scope)
    );
    text += marker + ownLine + body;
  }
  return text;
}

function endsAtFence(scope: Scope): boolean {
  for (let at = scope; at.outer !== undefined; at = at.outer) {
    if (lastOf(at.outer.block) !== at.block) return false;
    if (at.outer.block.kind === "typed") return true;
    if (at.outer.block.kind !== "quote") return false;
  }
  return false;
}

function blanksEndingQuotedList(
  blocks: readonly Block[],
  prefix: string,
  scope: Scope,
  atFence: boolean
): string {
  const last = blocks.at(-1);
  if (last?.kind !== "list" || inFootnote(scope) || scope.quotes === 0) return "";
  const spaced = spacedAfter(last, true);
  if (!isSpread(spaced) || spreadByItsOwnLines(spaced, true, scope.items > 0)) return "";
  const afterQuote =
    atFence && inQuotedTypedBlock(scope) && lastOf(lastOf(spaced)).kind === "quote";
  return `\n${prefix.trimEnd()}`.repeat(afterQuote ? 3 : 2);
}

function writeFootnote(block: Block, prefix: string, outer: Scope | undefined): string {
  const scope = entered(block, outer);
  const indent = prefix + FOOTNOTE_INDENT;
  const item = outer?.block.kind === "item" ? outer.block : undefined;
  const opensOnALaterLine =
    item !== undefined &&
    outer?.quotes === 0 &&
    !inFootnote(outer) &&
    isSpread(item) &&
    !spreadByItsOwnLines(item, false, false);
  const around = itemAround(outer);
  const body =
    around !== undefined && !isSpread(around)
      ? writeItemBlocks(block.children, false, prefix, indent, scope)
      : writeBlocks(block.children, indent, scope);
  return `[^a]:${opensOnALaterLine ? `\n${indent}` : " "}${body}`;
}

function colonsOf(block: Block): number {
  const inner = Math.max(2, ...block.children.map(colonsOf));
  return block.kind === "typed" ? inner + 1 : inner;
}

function writeTyped(block: Block, prefix: string, outer: Scope | undefined): string {
  const fence = ":".repeat(colonsOf(block));
  const item = itemAround(outer);
  const alone = item !== undefined && isSpread(item) && item.children.length === 1;
  const fills = alone && item.children[0] === block;
  if (isEmpty(block) && item !== undefined && !fills) return `${fence}a\n${prefix}${fence}`;
  const scope = entered(block, outer);
  const body =
    item !== undefined && !isSpread(item)
      ? writeItemBlocks(block.children, false, prefix, prefix, scope)
      : writeBlocks(block.children, prefix, scope);
  const end = blanksEndingQuotedList(block.children, prefix, scope, true);
  const blank = fills && !inFootnote(scope) && !isEmpty(block) ? `\n${prefix.trimEnd()}` : "";
  return `${fence}a\n${prefix}${body}${end}${blank}\n${prefix}${fence}`;
}

function writeBlock(
  block: Block,
  prefix: string,
  scope: Scope | undefined,
  other: boolean
): string {
  switch (block.kind) {
    case "empty":
      return "";
    case "heading":
      return block.breaks && (block.node.depth ?? 1) <= 2 ? `a\\\n${prefix}a\n${prefix}---` : "# a";
    case "quote": {
      const inner = entered(block, scope);
      const body = writeBlocks(block.children, `${prefix}> `, inner);
      const end = blanksEndingQuotedList(block.children, `${prefix}> `, inner, endsAtFence(inner));
      return `> ${body}${end}`;
    }
    case "list":
      return writeList(block, prefix, scope, other);
    case "code":
      return `\`\`\`\n${prefix}a\n${prefix}\`\`\``;
    case "rule":
      return "___";
    case "table":
      return `| a |\n${prefix}| - |`;
    case "footnote":
      return writeFootnote(block, prefix, scope);
    case "typed":
      return writeTyped(block, prefix, scope);
    default:
      return "a";
  }
}

function copySpread(block: Block, read: SpacedNode): void {
  if ((KINDS.get(read.type) ?? "paragraph") !== block.kind) return;
  if (block.kind === "list" || block.kind === "item") block.node.spread = read.spread;
  const written = block.children.filter(isWritten);
  const readChildren = read.children ?? [];
  if (written.length !== readChildren.length) return;
  for (const [index, child] of written.entries()) copySpread(child, readChildren[index]);
}

const holdsList = (node: SpacedNode): boolean =>
  node.type === "list" || node.children?.some(holdsList) === true;

const holdsHtmlBlock = (node: SpacedNode): boolean =>
  node.data?.htmlBlock === true || node.children?.some(holdsHtmlBlock) === true;

export function settleItemSpacing(node: SpacedNode, parse: (text: string) => SpacedNode): void {
  if (!holdsList(node) || holdsHtmlBlock(node)) return;
  const block = blockOf(node);
  const [read, ...rest] = parse(writeBlock(block, "", undefined, false)).children ?? [];
  if (read !== undefined && rest.length === 0) copySpread(block, read);
}
