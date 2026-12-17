// How the comparison reads list items: the reader both boxes' Markdown is read with, an item's
// words with their inline marks, the blocks outside items' first paragraphs, the squashing items
// and blocks are compared after, the textarea's reading of a box-only line, the box-only test,
// the person's caret, R7's units, and how an offset of a line maps into an item's words.

/** A list item GFM reads: its own words, its parent item's words or null, how many items hold it
 *  with itself counted, and its box: checked, unchecked, or null where it is no task. */
export type GfmItem = readonly [words: string, parent: string | null, depth: number, checked: boolean | null];

/** Words as the comparison reads them, in `serializeLeaves`' form: each run of white space
 *  outside inline code and inline HTML one space, the ends trimmed, and inline code, from its
 *  opening backtick to its closing one, and each raw HTML tag, comment, processing instruction,
 *  declaration or CDATA section as CommonMark reads inline HTML (`RAW_HTML`), byte for byte, since
 *  R2 keeps code's and HTML's bytes, but for a line ending inside inline code, which reads as one
 *  space, as CommonMark reads code: a writer may keep a span's line ending where the other box
 *  wrote the span on one line, and Dispatch reads `` `js\n` `` and `` `js ` `` as the same code.
 *  A text's own backtick and backslash are escaped there, so only an unescaped backtick opens or
 *  closes code, and a hard break in code keeps its backslash apart from a line ending. */
export function proseWords(words: string): string {
  let out = "";
  let code = false;
  let blank = false;
  for (let at = 0; at < words.length; at++) {
    const each = words[at];
    if (!code && /\s/.test(each)) {
      blank = true;
      continue;
    }
    if (blank && out !== "") out += " ";
    blank = false;
    if (each === "\\" && at + 1 < words.length) {
      out += each + words[++at];
      continue;
    }
    if (code && (each === "\n" || each === "\r")) {
      if (each === "\r" && words[at + 1] === "\n") at++;
      out += " ";
      continue;
    }
    if (!code && each === "<") {
      RAW_HTML.lastIndex = at;
      const html = RAW_HTML.exec(words)?.[0];
      if (html !== undefined) {
        out += html;
        at += html.length - 1;
        continue;
      }
    }
    if (each === "`") code = !code;
    out += each;
  }
  return out;
}

/** CommonMark's raw inline HTML at a `<`: an open tag with its attributes, a closing tag, a
 *  comment, a processing instruction, a declaration or a CDATA section. */
const RAW_HTML = new RegExp(
  "<(?:[A-Za-z][A-Za-z0-9-]*(?:\\s+[A-Za-z_:][A-Za-z0-9_.:-]*(?:\\s*=\\s*(?:[^\"'=<>`\\x00-\\x20]+|'[^']*'|\"[^\"]*\"))?)*\\s*/?>" +
    "|/[A-Za-z][A-Za-z0-9-]*\\s*>|!-->|!--->|!--[\\s\\S]*?-->|\\?[\\s\\S]*?\\?>|![A-Za-z][^>]*>|!\\[CDATA\\[[\\s\\S]*?\\]\\]>)",
  "y"
);

/** Leaves' words with every mark but code taken off, through `proseWords`: the plain words a
 *  named difference compares when marks may differ, their inline code read as `proseWords` reads it. */
export function plainWords(leaves: readonly Leaf[]): string {
  return proseWords(serializeLeaves(leaves.map((leaf) => ({ ...leaf, marks: leaf.marks.filter((mark) => mark === "code") }))));
}

/** Items as the comparison reads them: words and parent words through `proseWords`. */
function squashed(items: readonly GfmItem[]) {
  return items.map(([words, parent, depth, checked]) => [
    proseWords(words),
    parent === null ? null : proseWords(parent),
    depth,
    checked,
  ] as const);
}

/** Whether two item lists read alike: words and parent words through `proseWords`, depth and box. */
export function sameItems(left: readonly GfmItem[], right: readonly GfmItem[]): boolean {
  return JSON.stringify(squashed(left)) === JSON.stringify(squashed(right));
}

/** A hard break as both boxes' words write it: a backslash and a line break, which `proseWords`
 *  keeps as written, as it keeps an escape, so a hard break reads apart from a soft line break or
 *  a space (plan v138). A text's own backslash is escaped (`serializeLeaves`), so this pair never
 *  comes from a text before a soft line break. */
export const HARD_BREAK = "\\\n";

/** Items with each link that a hard break splits into two links of one destination read as the
 *  one link around the break: `[a](u)` + hard break + `[b](u)` as `[a` + hard break + `b](u)`; and
 *  a line break, hard or soft, that ends a link's words read right after the link: `[a` + break +
 *  `](u)` as `[a](u)` + the same break (plan v137). Dispatch's tree keeps marks on text only and a
 *  hard break unmarked, so one link or two around a break, or a link with or without its last
 *  break, are the same tree, and its writer writes the one link GFM reads in a text as two; a text
 *  whose editor document reads so is compared through this reading (`linkSplit` in run.ts,
 *  `linkSplitAlike`). */
export function joinLinksSplitAtBreaks(items: readonly GfmItem[]): GfmItem[] {
  const join = (words: string) => {
    const split = /\]\(([^()\s]+)\)(\\\n)\[([^\]]*)\]\(\1\)/;
    let joined = words;
    for (let match = split.exec(joined); match !== null; match = split.exec(joined)) {
      joined = `${joined.slice(0, match.index)}${match[2]}${match[3]}](${match[1]})${joined.slice(match.index + match[0].length)}`;
    }
    return joined
      .replace(new RegExp(LINK_EDGE_BREAK.source, "g"), (_, inner: string, breaks: string, address: string) => `[${inner}](${address})${breaks}`)
      .replace(new RegExp(LINK_EDGE_SOFT_BREAK.source, "g"), (_, inner: string, address: string) => `[${inner}](${address})\n`);
  };
  return items.map(([words, parent, depth, checked]) => [join(words), parent === null ? null : join(parent), depth, checked]);
}

/** A link whose words end in a run of hard breaks, as `serializeLeaves` writes it: the link's
 *  words are characters other than brackets and backslashes, escapes and hard breaks, then that
 *  run, every break of which the editor holds unmarked after the link (table v35 line 74 keeps
 *  them all inside the link). */
const LINK_EDGE_BREAK = /\[((?:[^[\]\\]|\\[^\n]|\\\n)*?)((?:\\\n)+)\]\(([^()\s]+)\)/;
/** The same with a soft line break that ends the link's words. */
const LINK_EDGE_SOFT_BREAK = /\[((?:[^[\]\\]|\\[^\n]|\\\n)*?)\n\]\(([^()\s]+)\)/;

/** Whether `expected` and `editor` read alike only through the joined-link reading. The local
 *  conversion changes only a break's link mark; ordinary prose equality still applies to the
 *  items, while a hard break keeps its token. */
export function linkSplitAlike(expected: readonly GfmItem[], editor: readonly GfmItem[]): boolean {
  if (sameItems(expected, editor)) return false;
  const left = joinLinksSplitAtBreaks(expected);
  const right = joinLinksSplitAtBreaks(editor);
  return sameItems(left, right);
}

/** One piece of a paragraph as `markedTokens` reads it. */
export interface MarkedToken {
  readonly each: string;
  readonly marks: readonly string[];
}

/** A paragraph's leaves one piece each: a character or an atom with its marks, every one counted,
 *  so emphasis inside emphasis holds two, as the newline key keeps both with `_`, but for
 *  strikethrough, which a character holds once however many strikes nest around it, as the editor
 *  holds it on or off for each character and the key writes one strike on each side of a cut; a
 *  run of blanks as one blank, and a hard break, neither with marks, since GFM moves no blank
 *  across a mark's edge and Dispatch's tree holds a break unmarked. The blanks at either end go,
 *  as GFM drops them from a paragraph. */
export function markedTokens(leaves: readonly Leaf[]): MarkedToken[] {
  const tokens: MarkedToken[] = [];
  for (const leaf of leaves) {
    const marks = leaf.marks.filter((mark, index) => mark !== "delete" || leaf.marks.indexOf(mark) === index).sort();
    for (const each of leaf.kind === "atom" ? [leaf.value] : [...leaf.value]) {
      if (each.trim() === "") {
        if (tokens.at(-1)?.each !== " ") tokens.push({ each: " ", marks: [] });
      } else tokens.push({ each, marks: each === HARD_BREAK ? [] : marks });
    }
  }
  while (tokens[0]?.each === " ") tokens.shift();
  while (tokens.at(-1)?.each === " ") tokens.pop();
  return tokens;
}

/** Whether the editor's loaded document holds fewer marks, or fewer words, than GFM's reading of
 *  the same text, and nothing more: item by item (each item's first paragraph's leaves), the
 *  editor's pieces (`markedTokens`) are GFM's in order with some left out, each with GFM's marks or
 *  fewer of them, and at least one piece or mark left out. */
export function marksLostOnLoad(gfm: readonly (readonly Leaf[])[], editor: readonly (readonly Leaf[])[]): boolean {
  if (gfm.length !== editor.length) return false;
  let lost = false;
  const within = (fewer: readonly string[], more: readonly string[]) => {
    const left = [...more];
    return fewer.every((mark) => left.includes(mark) && left.splice(left.indexOf(mark), 1).length === 1);
  };
  for (const [index, leaves] of gfm.entries()) {
    const all = markedTokens(leaves);
    const kept = markedTokens(editor[index]);
    let at = 0;
    for (const token of all) {
      const own = kept[at];
      if (own !== undefined && own.each === token.each && within(own.marks, token.marks)) {
        if (own.marks.length < token.marks.length) lost = true;
        at++;
      } else lost = true;
    }
    if (at !== kept.length) return false;
  }
  return lost;
}

/** Plan v137: whether the stored Markdown's items and blocks are the editor document's exactly, but
 *  for a hard break that ends an item's or a parent's words right after a link, which the document
 *  holds unmarked after the link and the writer drops; at least one such break dropped, every other
 *  word, break, mark, item and block the same. */
export function terminalLinkBreakDropped(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  stored: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): boolean {
  const terminal = /\]\([^()\s]+\)\\\n$/;
  const drop = (words: string) => (terminal.test(words) ? words.slice(0, -HARD_BREAK.length) : words);
  if (!document.items.some(([words]) => terminal.test(words)) || !sameBlocks(document.blocks, stored.blocks)) return false;
  return JSON.stringify(stored.items) === JSON.stringify(document.items.map(([words, parent, depth, checked]) => [drop(words), parent === null ? null : drop(parent), depth, checked]));
}

/** Where `words` end in a run of hard breaks that no escape before it turns into a literal
 *  backslash, the offset where that run starts; `words.length` where no such run ends them. */
function terminalRunStart(words: string): number {
  let end = words.length;
  while (words.endsWith(HARD_BREAK, end)) {
    const start = end - HARD_BREAK.length;
    let escaped = false;
    for (let at = start - 1; at >= 0 && words[at] === "\\"; at--) escaped = !escaped;
    if (escaped) break;
    end = start;
  }
  return end;
}

/** Whether the stored items are the document's with every item's and parent's terminal hard-break
 *  run written as `write` gives it, at least one run changed; every block must remain exact. */
function terminalRunsWritten(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  stored: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  write: (words: string, start: number) => string
): boolean {
  if (!sameBlocks(document.blocks, stored.blocks)) return false;
  let changed = false;
  const written = (words: string): string => {
    const result = write(words, terminalRunStart(words));
    changed ||= result !== words;
    return result;
  };
  const items = document.items.map(([words, parent, depth, checked]): GfmItem =>
    [written(words), parent === null ? null : written(parent), depth, checked]);
  return changed && JSON.stringify(items) === JSON.stringify(stored.items);
}

/** LINUX-3425 R1's one-marker shapes (plan v250): the document holds an item whose first
 *  paragraph is empty and that is a task whose words were deleted, or that holds a sublist or a
 *  block of its own after that paragraph. An empty item followed only by its sibling is neither. */
export function emptyItemHoldsMore(document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }): boolean {
  return document.items.some(([words, , depth, checked]) => words.trim() === "" && (
    checked !== null ||
    document.items.some(([, parent, itemDepth]) => parent === words && itemDepth === depth + 1) ||
    document.blocks.some(([, , holder, blockDepth]) => holder === words && blockDepth === depth)
  ));
}

/** A list marker alone as a paragraph's words, as `serializeLeaves` writes one. */
const LONE_MARKER = /^(?:\\\*|[-+]|\d{1,9}[.)])$/;

/** LINUX-3425's quoted one-marker shape (plan v251): the document holds an empty item followed by
 *  its sibling as the first items of a list in a quote right after its parent's words, and the
 *  writer writes that item's marker alone on the quote's first line (`> *`), which GFM reads as the
 *  quote's paragraph, since an empty item cannot interrupt one. The stored items are the
 *  document's without that item and its blocks the document's with that paragraph right after the
 *  quote; every other item, word and block the same. */
export function quotedEmptyItemAsWords(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  stored: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): boolean {
  return document.blocks.some(([kind, , parent, depth, quotes, before], at) => {
    const empty = document.items[before];
    const sibling = document.items[before + 1];
    const added = stored.blocks[at + 1];
    if (kind !== "blockquote" || parent === null || empty === undefined || sibling === undefined || added === undefined) return false;
    const parentFirst = document.items[before - 1]?.[0] === parent &&
      !document.blocks.some(([, , holder, holderDepth, , holderBefore], index) => index < at && holder === parent && holderDepth === depth && holderBefore === before);
    const shape = empty[0].trim() === "" && empty[3] === null && empty[1] === parent && empty[2] === depth + 1 && sibling[1] === parent && sibling[2] === depth + 1;
    if (!parentFirst || !shape || added[0] !== "paragraph" || !LONE_MARKER.test(added[1])) return false;
    const blocks: Block[] = [
      ...document.blocks.slice(0, at + 1),
      ["paragraph", added[1], parent, depth, quotes + 1, before],
      ...document.blocks.slice(at + 1).map(([each, words, holder, holderDepth, holderQuotes, holderBefore]): Block =>
        [each, words, holder, holderDepth, holderQuotes, holderBefore > before ? holderBefore - 1 : holderBefore]),
    ];
    return sameItems(stored.items, document.items.filter((_, index) => index !== before)) && sameBlocks(stored.blocks, blocks);
  });
}

/** R4's exact terminal-run loss identifies the writer path without normalizing a textarea's
 *  missing native breaks into equality. Every other item value and block must remain exact. */
export function terminalItemRunsDropped(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  stored: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): boolean {
  return terminalRunsWritten(document, stored, (words, start) => words.slice(0, start));
}

/** Renderer 10's spelling of a terminal run, which R4 also removes: it writes the run less its
 *  last break, so the break before the paragraph's end reads as a literal backslash (serialized
 *  `\\`), and a run of one break as nothing. True only where at least one run of two or more
 *  breaks is so written; every other item value and block must remain exact. */
export function terminalItemRunsBackslashed(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  stored: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): boolean {
  let backslash = false;
  const written = terminalRunsWritten(document, stored, (words, start) => {
    const breaks = (words.length - start) / HARD_BREAK.length;
    if (breaks < 2) return words.slice(0, start);
    backslash = true;
    return `${words.slice(0, start)}${HARD_BREAK.repeat(breaks - 2)}\\\\`;
  });
  return written && backslash;
}

/** Items and blocks, as both readers and the editor's document read them. */
type Reading = { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] };

/** The document with each item's words, and each parent's and holder's words, written as `write`
 *  writes them; undefined where `write` changes no item's words. */
function wordsWritten(document: Reading, write: (words: string) => string): Reading | undefined {
  const items = document.items.map(([words, parent, depth, checked]): GfmItem => [write(words), parent === null ? null : write(parent), depth, checked]);
  if (items.every(([words], index) => words === document.items[index][0])) return undefined;
  return { blocks: document.blocks.map(([kind, words, holder, ...rest]): Block => [kind, words, holder === null ? null : write(holder), ...rest]), items };
}

/** Whether one repair of `markdown` that `repair` makes at a line (the Markdown it gives, or
 *  undefined) reads back, through `readStored`, exactly as `document`: every item and block. */
function lineRepairReads(
  markdown: string,
  document: Reading,
  readStored: (markdown: string) => Reading,
  repair: (lines: readonly string[], index: number) => string | undefined
): boolean {
  const lines = markdown.split("\n");
  return lines.some((_, index) => {
    const repaired = repair(lines, index);
    if (repaired === undefined || repaired === markdown) return false;
    const back = readStored(repaired);
    return sameItems(back.items, document.items) && sameBlocks(back.blocks, document.blocks);
  });
}

/** A line's quotes and indent, then a list marker. */
const MARKER_LEAD = "(?:[ \\t]*>[ \\t]?)*[ \\t]*(?:[-+*]|\\d{1,9}[.)])";
const replaceLine = (lines: readonly string[], index: number, line: string) => [...lines.slice(0, index), line, ...lines.slice(index + 1)].join("\n");

/** LINUX-3425 R5: a paragraph of an item after its sublist, which the writer writes with no blank
 *  line before it, so it reads as a lazy line of the sublist's last item: the stored items are the
 *  document's with that paragraph's words after the last item's words (and its sublist's parent
 *  words so), its blocks the document's without that paragraph. */
export function laterBlockReadAsLazyLine(document: Reading, stored: Reading): boolean {
  return document.blocks.some(([kind, words, holder, depth, , before], at) => {
    const last = document.items[before - 1];
    if (kind !== "paragraph" || holder === null || last === undefined || last[2] <= depth) return false;
    const joined = `${last[0]}\n${words}`;
    const items = document.items.map((item, index): GfmItem => index === before - 1
      ? [joined, item[1], item[2], item[3]]
      : index > before - 1 && item[1] === last[0] && item[2] === last[2] + 1 ? [item[0], joined, item[2], item[3]] : item);
    return sameItems(stored.items, items) && sameBlocks(stored.blocks, document.blocks.filter((_, index) => index !== at));
  });
}

/** LINUX-3468 by its subject (plan v254): an item's words that begin with line feeds, which the
 *  writer writes as they are, its marker alone, as many lines, the words, once. That one located
 *  spelling written as the marker, one space and the words, the stored Markdown reads back exactly
 *  as the document. */
export function leadingLineFeedsWritten(document: Reading, markdown: string, readStored: (markdown: string) => Reading): boolean {
  return document.items.some(([words]) => {
    const opening = /^(\n+)([^\n]+)/.exec(words);
    if (opening === null) return false;
    const [, breaks, line] = opening;
    const written = new RegExp(
      `^((?:[ \\t]*>[ \\t]?)*[ \\t]*)([-+*]|\\d{1,9}[.)])[ \\t]*\\n(?:(?:[ \\t]*>)*[ \\t]*\\n){${breaks.length - 1}}\\1[ \\t]+${line.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`,
      "gm"
    );
    const found = [...markdown.matchAll(written)];
    if (found.length !== 1) return false;
    const [spelling, lead, marker] = found[0];
    const at = found[0].index ?? 0;
    const back = readStored(`${markdown.slice(0, at)}${lead}${marker} ${line}${markdown.slice(at + spelling.length)}`);
    return sameItems(back.items, document.items) && sameBlocks(back.blocks, document.blocks);
  });
}

/** LINUX-3425 R6: an item whose words hold only spaces or tabs, which the live writer writes as
 *  its marker and those blanks, an empty item that cannot interrupt the words above. Written as
 *  the headless engine writes such a text (`&#x20;`), the stored Markdown reads back exactly as the
 *  document. */
export function blankItemWrittenBare(document: Reading, markdown: string, readStored: (markdown: string) => Reading): boolean {
  if (!document.items.some(([words]) => /^[ \t]+$/.test(words))) return false;
  return lineRepairReads(markdown, document, readStored, (lines, index) => {
    const bare = new RegExp(`^(${MARKER_LEAD})[ \\t]+$`).exec(lines[index]);
    return bare === null ? undefined : replaceLine(lines, index, `${bare[1]} &#x20;`);
  });
}

/** LINUX-3461 R4: an item's words that begin with a space, which the writer writes right after the
 *  marker (or before a task's box), where it reads as the marker's padding and moves the item's
 *  content column, so its sublist or a code span's next line no longer reaches it; or, where a
 *  mark or a link holds that space, outside it, so the mark's range loses it. With the padding
 *  one space again, or that space written inside the mark or link it opens (`&#x20;`), the stored
 *  Markdown reads back exactly as the document; nothing put before the words' first character, so
 *  a line that the writer's spelling turned into another block stays that block. */
export function leadingSpaceAsPadding(document: Reading, markdown: string, readStored: (markdown: string) => Reading): boolean {
  if (!document.items.some(([words]) => /^(?:\*\*|\*|~~|__|_|\[)?[ \t]/.test(words))) return false;
  const padded = new RegExp(`^(${MARKER_LEAD}) ( +)(\\[[ xX]\\] )?(?=\\S)(.*)$`);
  return [false, true].some((inside) => lineRepairReads(markdown, document, readStored, (lines, index) => {
    const found = padded.exec(lines[index]);
    if (found === null) return undefined;
    const [, lead, extra, box = "", words] = found;
    const opener = /^(?:\*\*|\*|~~|__|_|\[(?![ xX]\]))/.exec(words)?.[0];
    if (!inside) return replaceLine(lines, index, `${lead} ${extra.slice(1)}${box}${words}`);
    return opener === undefined ? undefined : replaceLine(lines, index, `${lead} ${extra.slice(1)}${box}${opener}&#x20;${words.slice(opener.length)}`);
  }));
}

/** A strong, emphasis or strikethrough range's edge character that CommonMark reads as Unicode
 *  whitespace, so a delimiter beside it is not flanking: U+0009, U+00A0, U+3000, U+FEFF. */
const MARK_EDGE = /^[\t\u00a0\u3000\ufeff]|[\t\u00a0\u3000\ufeff]$/;

/** LINUX-3461 R3: a strong, emphasis or strikethrough range that starts or ends with U+0009,
 *  U+00A0, U+3000 or U+FEFF, which the writer writes with its delimiters beside that character, so
 *  they read back as text: the stored reading is the document's with exactly those delimiters as
 *  escaped text. */
export function markEdgeDelimitersAsText(document: Reading, stored: Reading): boolean {
  const lost = wordsWritten(document, (words) => words.replace(/(\*\*|~~|\*)([^*~\\]+?)\1/g, (mark, delimiter: string, inside: string) =>
    MARK_EDGE.test(inside) ? `${delimiter.replace(/./g, "\\$&")}${inside}${delimiter.replace(/./g, "\\$&")}` : mark));
  return lost !== undefined && sameItems(stored.items, lost.items) && sameBlocks(stored.blocks, lost.blocks);
}

/** LINUX-3568 R1: a paragraph whose first inline is an HTML node whose line opens an HTML block,
 *  which the writer writes at the start of its marker's line, so it reads back as an HTML block
 *  that may take in later lines. With an empty link before the tag, as the textarea writes it, the
 *  stored Markdown reads back exactly as the document. */
export function htmlStartAsBlock(document: Reading, markdown: string, readStored: (markdown: string) => Reading): boolean {
  return lineRepairReads(markdown, document, readStored, (lines, index) => {
    const start = new RegExp(`^(${MARKER_LEAD}[ \\t]+(?:\\[[ xX]\\][ \\t]+)?)(<.*)$`).exec(lines[index]);
    return start === null ? undefined : replaceLine(lines, index, `${start[1]}[]()${start[2]}`);
  });
}

/** LINUX-3461 by its subject (plan v254): a link whose text ends in U+0020 at the end of its
 *  paragraph, which the writer writes outside the link, where CommonMark drops it: the stored
 *  reading is the document's with that space gone from the link, and a link left with no text,
 *  which emits no words, gone. */
export function linkEndSpaceDropped(document: Reading, stored: Reading): boolean {
  const lost = wordsWritten(document, (words) => words.replace(/\[([^\]]*?) +\]\(([^()\s]*)\)$/, (_, text: string, address: string) => (text === "" ? "" : `[${text}](${address})`)));
  return lost !== undefined && sameItems(stored.items, lost.items) && sameBlocks(stored.blocks, lost.blocks);
}

/** LINUX-3461 by its subject (plan v254): a U+00A0 at a link's edge, which the writer writes,
 *  with the blanks beside it, outside the link: the stored reading is the document's with those
 *  edge characters moved out of the links of one item, the writer keeping them elsewhere. */
export function linkEdgeNbspMoved(document: Reading, stored: Reading): boolean {
  const moved = (words: string) => words.replace(/\[([ \u00a0]*)([^\]]*?)([ \u00a0]*)\]\(([^()\s]*)\)/g, (link, lead: string, inside: string, trail: string, address: string) =>
    /\u00a0/.test(lead + trail) ? `${lead}[${inside}](${address})${trail}` : link);
  return document.items.some(([own]) => {
    const lost = wordsWritten(document, (words) => (words === own ? moved(words) : words));
    return lost !== undefined && sameItems(stored.items, lost.items) && sameBlocks(stored.blocks, lost.blocks);
  });
}

/** LINUX-3461 by its subject (plan v254): a code span that starts a paragraph and needs a fence of
 *  three or more backticks, which the writer writes over its lines, so its first line opens fenced
 *  code. With the span written on one line, as the textarea writes it, the stored Markdown reads
 *  back exactly as the document. */
export function codeSpanAsFence(document: Reading, markdown: string, readStored: (markdown: string) => Reading): boolean {
  return lineRepairReads(markdown, document, readStored, (lines, index) => {
    const opening = new RegExp(`^${MARKER_LEAD}[ \\t]+(\`{3,})[^\`]*$`).exec(lines[index]);
    if (opening === null) return undefined;
    const end = lines.findIndex((line, at) => at > index && line.endsWith(opening[1]));
    if (end === -1) return undefined;
    const joined = [lines[index], ...lines.slice(index + 1, end + 1).map((line) => line.replace(/^(?:[ \t]*>[ \t]?)*[ \t]*/, ""))].join(" ");
    return [...lines.slice(0, index), joined, ...lines.slice(end + 1)].join("\n");
  });
}

/** A block of a text that is no list item's first paragraph: a later block of an item (a paragraph
 *  after its first, a quote, a code block) or a block outside every list. Its kind (`paragraph`,
 *  `heading-<level>`, `blockquote`, `code`, `html`, `thematicBreak`), its words (a paragraph's or
 *  a heading's leaves by `serializeLeaves`, a code block's text, an HTML block's value with only
 *  its opening indent read by columns (`htmlBlockValue`), "" for a quote or a break), the words
 *  of the item that holds it or null, how many items hold it, how many quotes
 *  hold it, and how many items start before it in document order, which fixes where it stands
 *  among the items. */
export type Block = readonly [
  kind: string,
  words: string,
  parent: string | null,
  depth: number,
  quotes: number,
  itemsBefore: number,
];

/** Whether two block lists read alike: code values exactly, since R2 keeps a code block's bytes;
 *  HTML values exactly, their opening indent already read by columns (plan v86); other words and
 *  all parent words through `proseWords`, as items' are; the rest exactly. */
export function sameBlocks(left: readonly Block[], right: readonly Block[]): boolean {
  const read = (blocks: readonly Block[]) =>
    blocks.map(([kind, words, parent, ...rest]) => [kind, kind === "html" || kind === "code" ? words : proseWords(words), parent === null ? null : proseWords(parent), ...rest]);
  return JSON.stringify(read(left)) === JSON.stringify(read(right));
}

/** Plan item 37, L3: the words one reading holds as an item's own words (its first paragraph) and
 *  the other only as a later paragraph of an item, in either direction. The comparison's class is
 *  not changed by this; it names the shape so a run can classify it. */
export function paragraphOwnership(
  box: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): string[] {
  const own = (items: readonly GfmItem[]) => new Set(items.map(([words]) => proseWords(words)).filter((words) => words !== ""));
  const later = (blocks: readonly Block[]) =>
    new Set(blocks.filter(([kind, , parent]) => kind === "paragraph" && parent !== null).map(([, words]) => proseWords(words)));
  const [boxOwn, boxLater, documentOwn, documentLater] = [own(box.items), later(box.blocks), own(document.items), later(document.blocks)];
  return [
    ...[...boxOwn].filter((words) => documentLater.has(words) && !documentOwn.has(words)),
    ...[...documentOwn].filter((words) => boxLater.has(words) && !boxOwn.has(words)),
  ].sort();
}

/** `blocks` as the textarea reads a box-only line: a block whose item's words are the box (`[ ]`,
 *  `[x]`) names that item's words as "", as `asTasks` reads the item. */
export function blocksAsTasks(blocks: readonly Block[]): Block[] {
  return blocks.map(([kind, words, parent, ...rest]) => [
    kind,
    words,
    parent !== null && /^\[[ x]\]$/.test(parent.trim()) ? "" : parent,
    ...rest,
  ]);
}

/** The kind `editorBlocks` gives a paragraph of the editor's whose inline content is HTML nodes
 *  alone, with no words or marks outside them: how the editor holds an HTML block. */
export const HTML_PARAGRAPH = "html-paragraph";

/** How many of a document's paragraphs the checked HTML reading met, by the first condition each
 *  failed: GFM's `html` block faces a paragraph with words or marks besides HTML (`notHtmlOnly`),
 *  an HTML-only paragraph whose joined value is not that block's, or that no block of its holder
 *  and place can be told apart from (`valueDiffers`), or one whose stored Markdown, read back,
 *  does not hold the paragraph's own value at its holder and place, or holds there other HTML
 *  blocks than the document's (`roundTripDiffers`); else `admitted`. An item's first paragraph
 *  counts where GFM's item opens with an `html` block. `carried` counts the admitted paragraphs
 *  whose round trip failed only through the writer path `WRITER_EJECTION` names, an
 *  `editor-defect` with its recorded carrier; `leadingBreaks` those whose round trip failed only
 *  because the writer wrote an item's words that begin with blank lines as they are (plan v129),
 *  an `editor-defect` counted apart. */
export interface HtmlReading {
  readonly admitted: number;
  readonly carried: number;
  readonly leadingBreaks: number;
  readonly notHtmlOnly: number;
  readonly valueDiffers: number;
  readonly roundTripDiffers: number;
}

/** The one writer path that may move an HTML block out of its item without failing the reading:
 *  an emptied task written as `*` alone, then its box `[ ]` or `[x]` alone on the next line at
 *  the same quotes, after which readers put the item's later block outside the list (plan v101
 *  item 33; carrier `WRITER_EJECTION_CARRIER` in run.ts). */
export const WRITER_EJECTION = /^((?:[ \t]*>[ \t]?)*[ \t]*)\*[ \t]*\n\1\[[ xX]\][ \t]*$/m;

/** Plan v101 item 33: two HTML values alike but for the first line's leading indentation, up to
 *  three columns; every later line byte for byte. */
export function sameHtmlValue(left: string, right: string): boolean {
  const first = (value: string) => htmlBlockValue(value).replace(/^ {1,3}/, "");
  return first(left) === first(right);
}

/** The checked HTML reading of an editor document (`checkedHtmlBlocks`): its blocks, the items
 *  whose first paragraph was admitted as GFM's HTML block (`firstHtml`), its items with those
 *  first paragraphs read as GFM reads them, the reading's counts, and the stored blocks.
 *  `asGfm` is the document's blocks with each HTML-only paragraph whose value is the GFM block's
 *  it faces read as that block, whatever the stored Markdown wrote: the editor's own document as
 *  GFM reads it, against which plan v248 tells a textarea's difference from a writer's. */
export interface CheckedHtml {
  readonly asGfm: Block[];
  readonly blocks: Block[];
  readonly firstHtml: number[];
  readonly items: GfmItem[] | undefined;
  readonly reading: HtmlReading;
  readonly stored: Block[] | null;
  /** The stored Markdown the reading took: the editor's own, or that Markdown with each located
   *  loss of `restoreHtmlPrefixes` undone, where only that loss kept it from reading as the
   *  document. */
  readonly markdown: string | undefined;
  /** How many HTML values `restoreHtmlPrefixes` restored; 0 where the stored Markdown was taken
   *  as written. */
  readonly prefixesRestored: number;
}

/** Whether a text's start fails its checked HTML reading on the text or the editor's document
 *  (`notHtmlOnly`, `valueDiffers`), which skips its cases. A round trip that only the writer's
 *  stored Markdown fails (`roundTripDiffers`) is the writer's, and the cases are compared against
 *  the editor's document (plan v255). */
export function startHtmlFails(reading: HtmlReading): boolean {
  return reading.notHtmlOnly + reading.valueDiffers > 0;
}

/** A document's multiline HTML values whose later lines LINUX-3831 R1's loss can drop: each
 *  HTML-only paragraph's, and each item's whose first paragraph is HTML-only (`htmlFirst`). */
export function htmlValuesOf(document: readonly Block[], docItems: readonly GfmItem[] | undefined, htmlFirst: readonly number[]): string[] {
  return [
    ...document.filter(([kind]) => kind === HTML_PARAGRAPH).map(([, words]) => words),
    ...htmlFirst.flatMap((index) => (docItems?.[index] === undefined ? [] : [docItems[index][0]])),
  ];
}

/** A line's quotes and list markers before its content, and the same as a continuation line's
 *  prefix: each list marker written as spaces of its width, every quote and blank kept. */
const LINE_PREFIX = /^(?:[ \t]*>[ \t]?)*[ \t]*(?:(?:[-+*]|\d{1,9}[.)])[ \t]+)*$/;
const continuationOf = (prefix: string) => prefix.replace(/(?:[-+*]|\d{1,9}[.)])(?=[ \t])/g, (marker) => " ".repeat(marker.length));

/** The Go renderer's loss that LINUX-3831 R1 carries: it writes a multiline HTML value's first
 *  line after its container's prefix and every later line with no prefix at all, so a reader ends
 *  the item or quote there. For each value of `values` (an HTML-only paragraph's joined value),
 *  each place where `markdown` holds its first line after a line prefix, as written or without
 *  the up to three leading spaces that plan v101 item 33 lets a writer drop (`sameHtmlValue`),
 *  and right after it its later lines exactly with none, gets those lines' prefix back: the first
 *  line's, with list markers as spaces (a blank value line takes that prefix without its trailing
 *  blanks). The restored Markdown and the count of restored values; undefined where none is
 *  found. */
export function restoreHtmlPrefixes(markdown: string, values: readonly string[]): { readonly markdown: string; readonly restored: number } | undefined {
  const lines = markdown.split("\n");
  let restored = 0;
  for (const value of new Set(values)) {
    const [first, ...later] = value.split("\n");
    if (later.length === 0 || first === "") continue;
    const firsts = [...new Set([first, first.replace(/^ {1,3}/, "")])];
    for (let at = 0; at + later.length < lines.length; at++) {
      const line = lines[at];
      const head = firsts.find((each) => line.endsWith(each));
      if (head === undefined) continue;
      const prefix = line.slice(0, line.length - head.length);
      if (prefix === "" || !LINE_PREFIX.test(prefix) || !later.every((each, index) => lines[at + 1 + index] === each)) continue;
      const continuation = continuationOf(prefix);
      for (const [index, each] of later.entries())
        lines[at + 1 + index] = each === "" ? continuation.replace(/[ \t]+$/, "") : continuation + each;
      restored++;
      at += later.length;
    }
  }
  return restored === 0 ? undefined : { markdown: lines.join("\n"), restored };
}

/** Plan v98 item 31 with plan v101 item 33: the editor's document blocks (`document`, from
 *  `editorBlocks`) read against GFM's blocks of the compared text (`gfm`) and the editor's own
 *  stored Markdown of that document (`storedMarkdown`, read back as `stored`). Each block is
 *  matched by its holder and place (`Block`'s parent, depth, quotes and items before it) and its
 *  rank among the blocks there, never by its array slot (plan item 37). An HTML-only paragraph
 *  reads as GFM's `html` block of its holder and place only where its joined value is that
 *  block's (`sameHtmlValue`) and the stored Markdown holds the paragraph's own value there, or
 *  where that round trip failed only through `WRITER_EJECTION`. Any other stays a paragraph, so
 *  the blocks differ and the comparison fails. `stored` is the stored blocks with each admitted
 *  non-carried round trip read as GFM's block, so item 33's first-line indentation applies only
 *  where the HTML conditions held; every other stored HTML block stays exact.
 *
 *  The same three conditions hold for an item's first paragraph (plan item 37). Where GFM's
 *  item of `docItems` opens with an `html` block, the editor's first paragraph of that item,
 *  HTML-only where `htmlFirst` holds the item's index (`EditorItem.htmlOnly`), is read as a block
 *  of the item at that place: `items` is `docItems` with that item's words "" as GFM's, and its
 *  own blocks and sublist items name "" as their holder. `firstHtml` lists the items whose first
 *  paragraph was admitted as GFM's block. `readStored` is the reader `stored` came from, for
 *  stored Markdown the reading must read again (plan v129's leading line breaks, and the loss
 *  `restoreHtmlPrefixes` undoes); without it neither writer path is admitted. */
export function checkedHtmlBlocks(
  document: readonly Block[],
  gfm: readonly Block[],
  stored: readonly Block[] | null,
  storedMarkdown?: string,
  docItems?: readonly GfmItem[],
  htmlFirst: readonly number[] = [],
  readStored?: (markdown: string) => { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): CheckedHtml {
  const raw = checkHtml(document, gfm, stored, storedMarkdown, docItems, htmlFirst, readStored);
  const { reading } = raw;
  // Plans v248 and v255: a stored Markdown that reads otherwise than the document only through
  // LINUX-3831 R1's loss is taken with that loss undone, where it then reads exactly as the
  // document: every item, and every block with each HTML-only paragraph as the HTML block GFM
  // reads at its own holder and place in that Markdown. The compared text's reading does not
  // decide that: difference (2) or (9) can hold the text's HTML block at another place than the
  // document's paragraph, which then faces no block in it.
  if (reading.notHtmlOnly + reading.valueDiffers > 0) return raw;
  if (stored === null || storedMarkdown === undefined || readStored === undefined) return raw;
  const repaired = restoreHtmlPrefixes(storedMarkdown, htmlValuesOf(document, docItems, htmlFirst));
  if (repaired === undefined) return raw;
  const back = readStored(repaired.markdown);
  const own = checkHtml(document, back.blocks, back.blocks, repaired.markdown, docItems, htmlFirst, readStored);
  const ownFails = own.reading.notHtmlOnly + own.reading.valueDiffers + own.reading.roundTripDiffers > 0;
  if (ownFails || !sameItems(back.items, own.items ?? docItems ?? []) || !sameBlocks(back.blocks, own.asGfm)) return raw;
  const checked = checkHtml(document, gfm, back.blocks, repaired.markdown, docItems, htmlFirst, readStored);
  const failed = checked.reading.notHtmlOnly + checked.reading.valueDiffers + checked.reading.roundTripDiffers > 0;
  return failed ? raw : { ...checked, prefixesRestored: repaired.restored };
}

function checkHtml(
  document: readonly Block[],
  gfm: readonly Block[],
  stored: readonly Block[] | null,
  storedMarkdown?: string,
  docItems?: readonly GfmItem[],
  htmlFirst: readonly number[] = [],
  readStored?: (markdown: string) => { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): CheckedHtml {
  const reading = { admitted: 0, carried: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
  const storedBlocks = stored === null ? null : [...stored];
  const items = docItems === undefined ? undefined : [...docItems];
  const projected = [...document];
  const firstAt = new Map<number, number>();
  for (const [index, [words, parent, depth, checked]] of (docItems ?? []).entries()) {
    const opening = gfm.find(([, , holder, itemDepth, , before]) => holder === "" && itemDepth === depth && before === index + 1);
    if (items === undefined || words === "" || opening?.[0] !== "html") continue;
    if (!htmlFirst.includes(index)) {
      reading.notHtmlOnly++;
      continue;
    }
    const next = items.findIndex(([, , later], at) => at > index && later <= depth);
    const end = next === -1 ? items.length : next;
    items[index] = ["", parent, depth, checked];
    for (let at = index + 1; at < end; at++)
      if (items[at][2] === depth + 1 && items[at][1] === words) items[at] = [items[at][0], "", items[at][2], items[at][3]];
    for (const [at, [kind, value, holder, blockDepth, quotes, before]] of projected.entries())
      if (holder === words && blockDepth === depth && before > index && before <= end) projected[at] = [kind, value, "", blockDepth, quotes, before];
    const after = projected.findIndex((block) => block[5] > index);
    const at = after === -1 ? projected.length : after;
    projected.splice(at, 0, [HTML_PARAGRAPH, words, "", depth, opening[4], index + 1]);
    firstAt.set(at, index);
  }
  const writerEjected = (target: Block, words: string): boolean => {
    if (stored === null || storedMarkdown === undefined || !WRITER_EJECTION.test(storedMarkdown) || docItems === undefined) return false;
    const [, , parent, depth, quotes, before] = target;
    const holder = docItems.findLastIndex(([, , itemDepth], index) => index < before && itemDepth === depth);
    const task = docItems[holder];
    if (parent !== "" || task?.[0] !== "" || typeof task[3] !== "boolean") return false;
    const box = task[3] ? "[x]" : "[ ]";
    const at = stored.findIndex(([kind, value, container, itemDepth, quoteDepth, count]) =>
      kind === "paragraph" && value.trim() === box && container === task[1] &&
      itemDepth === depth - 1 && quoteDepth === quotes && count === before);
    const html = stored[at + 1];
    if (at === -1) {
      // A type 7 HTML block cannot interrupt the box paragraph. Its ejected bytes are still
      // the paragraph's inline HTML, after the box which the GFM task parser takes off.
      const intact = stored.some(([kind, value, container, itemDepth, quoteDepth, count]) =>
        kind === "paragraph" && value === `\n${words}` && container === task[1] &&
        itemDepth === depth - 1 && quoteDepth === quotes && count === before);
      const match = WRITER_EJECTION.exec(storedMarkdown);
      if (!intact || match === null || !match[0].endsWith(`${box} `)) return false;
      const rest = storedMarkdown.slice(match.index + match[0].length + 1);
      const indent = /^ */.exec(rest)?.[0] ?? "";
      return rest.startsWith(words.split("\n").map((line) => indent + line).join("\n"));
    }
    if (html?.[0] !== "html" || JSON.stringify(html.slice(2)) !== JSON.stringify(stored[at].slice(2))) return false;
    // Ejection leaves the item's content indent in each HTML line. No byte besides that common
    // prefix may differ: a changed later line, value, kind or holder is not this writer path.
    const oldIndent = /^ */.exec(words)?.[0].length ?? 0;
    const newIndent = /^ */.exec(html[1])?.[0].length ?? 0;
    if (newIndent < oldIndent) return false;
    const prefix = " ".repeat(newIndent - oldIndent);
    return html[1].split("\n").every((line) => line.startsWith(prefix)) &&
      html[1].split("\n").map((line) => line.slice(prefix.length)).join("\n") === words;
  };
  // Plan v129, item 33's case: the writer writes the line breaks that open an item's words as
  // they are, after the item's marker alone, so readers end the item there and put its words and
  // later blocks outside it. That item must hold the HTML, or be the parent of the item the HTML
  // opens; its words must begin with line breaks, which the editor holds as characters of its text
  // and not as hard breaks, and then words; and the stored Markdown must write its marker alone, as
  // many blank lines, and those words, once. That one located loss undone (the words back on the
  // marker line after one space), the stored Markdown must read again exactly as the document:
  // every item, with its words, marks, depth and box, and every block, the HTML's own value
  // included, as the document holds them.
  const breaksWritten = (target: Block): boolean => {
    if (stored === null || storedMarkdown === undefined || docItems === undefined || items === undefined || readStored === undefined) return false;
    const [, , , depth, , before] = target;
    const holder = docItems.findLastIndex(([, , itemDepth], index) => index < before && itemDepth === depth);
    const parent = docItems.findLastIndex(([, , itemDepth], index) => index < holder && itemDepth === depth - 1);
    const opening = [holder, parent].filter((index) => index !== -1).map((index) => /^(\n+)([^\n]+)/.exec(docItems[index][0])).find((match) => match !== null);
    if (opening == null) return false;
    const [, breaks, line] = opening;
    const written = new RegExp(
      `^((?:[ \\t]*>[ \\t]?)*[ \\t]*)([-+*]|\\d{1,9}[.)])[ \\t]*\\n(?:(?:[ \\t]*>)*[ \\t]*\\n){${breaks.length - 1}}\\1[ \\t]+${line.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`,
      "gm"
    );
    const found = [...storedMarkdown.matchAll(written)];
    if (found.length !== 1) return false;
    const [spelling, lead, marker] = found[0];
    const at = found[0].index ?? 0;
    const back = readStored(`${storedMarkdown.slice(0, at)}${lead}${marker} ${line}${storedMarkdown.slice(at + spelling.length)}`);
    const asDocument = projected.map((block, index) => (block[0] === HTML_PARAGRAPH && facesHtml(index) ? faced[index] ?? block : block));
    return sameItems(back.items, items) && sameBlocks(back.blocks, asDocument);
  };
  // Plan item 37: a block faces the block of the same holder and place, never the one at its
  // array slot, which an earlier block that one reading holds and the other does not shifts.
  // Paragraph-like blocks of one holder and place pair by rank only where both readings hold as
  // many there; any other count is ambiguous or missing, and no HTML is admitted there.
  const placeOf = (block: Block) => JSON.stringify(block.slice(2));
  const byPlace = (blocks: readonly Block[], kinds: readonly string[]) => {
    const found = new Map<string, number[]>();
    for (const [at, block] of blocks.entries())
      if (kinds.includes(block[0])) found.set(placeOf(block), [...(found.get(placeOf(block)) ?? []), at]);
    return found;
  };
  const documentAt = byPlace(projected, [HTML_PARAGRAPH, "paragraph"]);
  const gfmAt = byPlace(gfm, ["html", "paragraph"]);
  const storedAt = stored === null ? new Map<string, number[]>() : byPlace(stored, ["html"]);
  /** The GFM block a paragraph-like document block faces; null where none can be told apart. */
  const faced = projected.map((block, index): Block | null | undefined => {
    const mine = documentAt.get(placeOf(block));
    if (mine === undefined) return undefined;
    const theirs = gfmAt.get(placeOf(block)) ?? [];
    return mine.length === theirs.length ? gfm[theirs[mine.indexOf(index)]] : null;
  });
  const facesHtml = (index: number) => {
    const target = faced[index];
    return projected[index][0] === HTML_PARAGRAPH && target?.[0] === "html" && sameHtmlValue(projected[index][1], target[1]);
  };
  const blocks = projected.map((block, index): Block => {
    const [kind, words, ...place] = block;
    const key = placeOf(block);
    const target = faced[index];
    if (kind !== HTML_PARAGRAPH) {
      const htmlThere = target === null ? (gfmAt.get(key) ?? []).some((at) => gfm[at][0] === "html") : target?.[0] === "html";
      if (kind === "paragraph" && htmlThere) reading.notHtmlOnly++;
      return block;
    }
    const paragraph: Block = ["paragraph", words, ...place];
    if (target === null) {
      reading.valueDiffers++;
      return paragraph;
    }
    if (target === undefined || target[0] !== "html") return paragraph;
    if (!facesHtml(index)) {
      reading.valueDiffers++;
      return paragraph;
    }
    // A preceding later paragraph may become its item's first paragraph when written, so the
    // stored block index can change. Match this block's holder, place and rank there.
    const siblings = (documentAt.get(key) ?? []).filter(facesHtml);
    const storedThere = storedAt.get(key) ?? [];
    if (storedThere.length > 0 && storedThere.length !== siblings.length) {
      reading.roundTripDiffers++;
      return paragraph;
    }
    const ownIndex = storedThere[siblings.indexOf(index)] ?? -1;
    const own = stored?.[ownIndex];
    if (own !== undefined && htmlBlockValue(own[1]) === htmlBlockValue(words)) {
      reading.admitted++;
      if (storedBlocks !== null) storedBlocks[ownIndex] = target;
    } else if (writerEjected(target, words)) {
      reading.admitted++;
      reading.carried++;
    } else if (breaksWritten(target)) {
      reading.admitted++;
      reading.leadingBreaks++;
    } else {
      reading.roundTripDiffers++;
      return paragraph;
    }
    return target;
  });
  const firstHtml = [...firstAt].filter(([at]) => blocks[at][0] === "html").map(([, index]) => index);
  const asGfm = projected.map((block, index): Block => {
    const [kind, words, ...place] = block;
    return kind !== HTML_PARAGRAPH ? block : facesHtml(index) ? (faced[index] as Block) : ["paragraph", words, ...place];
  });
  return { asGfm, blocks, firstHtml, items, markdown: storedMarkdown, prefixesRestored: 0, reading, stored: storedBlocks };
}

/** An editor item whose first paragraph holds words and then HTML nodes to its end
 *  (`EditorItem.htmlTail`): its index, those words, and the HTML nodes' joined value. */
export type HtmlTail = readonly [index: number, words: string, html: string];

/** Plan v129: words typed at the start of an HTML block that the editor holds as an HTML-only
 *  paragraph join that paragraph, which then holds words and then HTML nodes to its end
 *  (`EditorItem.htmlTail`); the textarea writes the words as the item's and keeps the HTML block
 *  under them in the same item. The document's item at `index` of each tail `[index, words,
 *  html]` reads as those words and that block only where all of these hold: `words` is exactly
 *  the textarea's words of its item at that index, which has the same depth and box; and the
 *  textarea's first block of that item, held by those words at its depth right after its
 *  paragraph, is an `html` block whose value is `html` but for its first line's opening indent of
 *  up to three columns (`sameHtmlValue`, item 33). The item's words are then `words`, its sublist
 *  items and blocks name them as their holder, and that HTML block, the textarea's, is the item's
 *  first block. Every other item, owner, depth, word, mark and block stays as the document holds
 *  it, for the comparison to read exactly. `read` lists the tails read so. The HTML-only reading
 *  (`checkedHtmlBlocks`) runs first and is not changed by this one. */
export function wordsBeforeHtml(
  document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] },
  tails: readonly HtmlTail[],
  textarea: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] }
): { readonly blocks: Block[]; readonly items: GfmItem[]; readonly read: HtmlTail[] } {
  const items = [...document.items];
  const blocks = [...document.blocks];
  const read: HtmlTail[] = [];
  for (const tail of tails) {
    const [index, words, html] = tail;
    const own = items[index];
    const theirs = textarea.items[index];
    if (own === undefined || theirs === undefined || theirs[0] !== words || theirs[2] !== own[2] || theirs[3] !== own[3]) continue;
    const first = textarea.blocks.find(([, , holder, depth, , before]) => holder === words && depth === own[2] && before === index + 1);
    if (first?.[0] !== "html" || !sameHtmlValue(first[1], html)) continue;
    const next = items.findIndex(([, , depth], at) => at > index && depth <= own[2]);
    const end = next === -1 ? items.length : next;
    items[index] = [words, own[1], own[2], own[3]];
    for (let at = index + 1; at < end; at++)
      if (items[at][2] === own[2] + 1 && items[at][1] === own[0]) items[at] = [items[at][0], words, items[at][2], items[at][3]];
    for (const [at, [kind, value, holder, depth, quotes, before]] of blocks.entries())
      if (holder === own[0] && depth === own[2] && before > index && before <= end) blocks[at] = [kind, value, words, depth, quotes, before];
    const after = blocks.findIndex((block) => block[5] > index);
    blocks.splice(after === -1 ? blocks.length : after, 0, first);
    read.push(tail);
  }
  return { blocks, items, read };
}

/** Plan v129's writer path for words typed before an HTML block (`wordsBeforeHtml`): the stored
 *  Markdown writes the words and the HTML block's first line as one line of the item, so readers
 *  hold the HTML as inline HTML of the item's words and the block is lost. */
export function wordsAndHtmlOnOneLine(markdown: string, [, words, html]: HtmlTail): boolean {
  const escape = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(
    `^(?:[ \\t]*>[ \\t]?)*[ \\t]*(?:(?:[-+*]|\\d{1,9}[.)])[ \\t]+)?${escape(words + html.split("\n")[0])}[ \\t]*$`,
    "m"
  ).test(markdown);
}

/** `items` as the textarea reads a box-only line (`- [ ]`, `- [x]`), its empty task: GFM reads an
 *  item whose words are the box, and here it is an item whose words are "" and whose box is that
 *  one, and so is a parent item's words that are a box. Both boxes' items are read so. */
export function asTasks(items: readonly GfmItem[]): GfmItem[] {
  const box = (words: string) => /^\[([ x])\]$/.exec(words.trim());
  return items.map(([words, parent, depth, checked]) => {
    const own = checked === null ? box(words) : null;
    return [
      own === null ? words : "",
      parent !== null && box(parent) !== null ? "" : parent,
      depth,
      own === null ? checked : own[1] !== " ",
    ];
  });
}

/** Whether the box's items (`box`) and the server's reading (`server`) differ, and only in empty
 *  tasks' boxes: each item that differs has a box in the box where the server's reading has none,
 *  at an item that the editor's own document (`doc`, in the same order) holds as a task whose
 *  first paragraph is empty with that same box, the server writing that empty task with no box;
 *  where the box's item has words, only an unchecked box. */
export function onlyEmptyBoxes(
  box: readonly GfmItem[],
  server: readonly GfmItem[],
  doc: readonly GfmItem[]
): boolean {
  const [one, other] = [squashed(box), squashed(server)];
  const emptyTask = (index: number, checked: boolean) =>
    doc.length === one.length && doc[index][0].trim() === "" && doc[index][3] === checked;
  return (
    !sameItems(box, server) &&
    one.length === other.length &&
    one.every(
      ([words, parent, depth, checked], index) =>
        words === other[index][0] &&
        parent === other[index][1] &&
        depth === other[index][2] &&
        (checked === other[index][3] ||
          (checked !== null && other[index][3] === null && (words === "" || !checked) && emptyTask(index, checked)))
    )
  );
}

/** The server's reading (`server`) with the editor's own document's (`doc`, in the same order)
 *  empty-task boxes put back: where the document holds an empty task and the server's reading
 *  the same item empty with no box, at the same depth, that task's box with the document's
 *  checked state, since the writer drops only that box (difference (1)). Every other item, and
 *  the whole reading where the two have not as many items, stays as the server wrote it. */
export function withDocumentBoxes(server: readonly GfmItem[], doc: readonly GfmItem[]): readonly GfmItem[] {
  if (server.length !== doc.length) return server;
  return server.map((item, index) => {
    const [words, parent, depth, checked] = item;
    const [docWords, , docDepth, docChecked] = doc[index];
    return words.trim() === "" && checked === null && docWords.trim() === "" && docChecked !== null && depth === docDepth
      ? [words, parent, depth, docChecked]
      : item;
  });
}

/** A node of the tree `fromMarkdown` builds (with GFM), as far as the readers need it. */
export interface MdNode {
  readonly type: string;
  readonly value?: string;
  readonly url?: string;
  readonly alt?: string | null;
  readonly identifier?: string;
  /** A footnote definition's or footnote call's label, as written. */
  readonly label?: string;
  /** A heading's level. */
  readonly depth?: number;
  /** A reference link's form: `full` (`[text][id]`), `collapsed` (`[text][]`) or `shortcut`
   *  (`[text]`). */
  readonly referenceType?: string;
  readonly checked?: boolean | null;
  readonly children?: readonly MdNode[];
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end?: { readonly offset?: number };
  };
}

/** A piece of an item's words: text under a set of marks (`strong`, `emphasis`, `delete`,
 *  `code`, `link:<href>`), or an inline atom such as a picture or an HTML tag, which the editor
 *  holds as one node. */
export interface Leaf {
  readonly kind: "text" | "atom";
  readonly value: string;
  readonly marks: readonly string[];
}

/** A leaf of the Markdown, with where it stands in the source. */
export interface SourceLeaf extends Leaf {
  readonly start: number;
  readonly end: number;
  /** The source of a text leaf, `start`..`end`; a code span's words start `valueStart` in, past
   *  its fence and the blank CommonMark strips (`codeWords`), and 0 for any other leaf. */
  readonly source: string;
  readonly valueStart: number;
}

const markRank = ["link", "strong", "emphasis", "delete", "code"];
const rankOf = (mark: string) => {
  const rank = markRank.indexOf(mark.split(":")[0]);
  return rank === -1 ? markRank.length : rank;
};
const opener = (mark: string) =>
  mark.startsWith("link:") ? "[" : ({ code: "`", delete: "~~", emphasis: "*", strong: "**" }[mark] ?? `{${mark}}`);
const closer = (mark: string) =>
  mark.startsWith("link:") ? `](${mark.slice(5)})` : ({ code: "`", delete: "~~", emphasis: "*", strong: "**" }[mark] ?? `{/${mark}}`);

/** Leaves written in one form whichever writer made them: each mark opens and closes around the
 *  run of leaves it covers, outer marks first (a link, then strong, emphasis, strikethrough,
 *  code), so the same words under the same marks read alike from both boxes. A text's own `\`,
 *  `*`, `~` and `` ` `` are escaped, so literal delimiters read apart from marks. */
export function serializeLeaves(leaves: readonly Leaf[]): string {
  let out = "";
  const open: string[] = [];
  const closeTo = (depth: number) => {
    while (open.length > depth) out += closer(open.pop() ?? "");
  };
  for (const leaf of leaves) {
    if (leaf.value === "") continue;
    const marks = [...new Set(leaf.marks)].sort((a, b) => rankOf(a) - rankOf(b) || a.localeCompare(b));
    let kept = 0;
    while (kept < open.length && open[kept] === marks[kept]) kept++;
    closeTo(kept);
    for (const mark of marks.slice(kept)) {
      out += opener(mark);
      open.push(mark);
    }
    out += leaf.kind === "text" ? leaf.value.replace(/[\\*~`]/g, "\\$&") : leaf.value;
  }
  closeTo(0);
  return out;
}

/** The leaves of inline `nodes` of the Markdown `text`, with their places in it. `definitions`
 *  gives a reference link's or picture's address. */
export function markdownLeaves(
  text: string,
  nodes: readonly MdNode[],
  definitions: ReadonlyMap<string, string>,
  marks: readonly string[] = []
): SourceLeaf[] {
  const leaves: SourceLeaf[] = [];
  const at = (node: MdNode) => ({ end: node.position?.end?.offset ?? 0, start: node.position?.start.offset ?? 0 });
  const push = (node: MdNode, kind: Leaf["kind"], value: string, leafMarks: readonly string[]) => {
    const { start, end } = at(node);
    const source = text.slice(start, end);
    const valueStart = node.type === "inlineCode" ? codeWords(text, start, end).wordsStart - start : 0;
    leaves.push({ end, kind, marks: leafMarks, source, start, value, valueStart });
  };
  const address = (node: MdNode) => addressOf(node, definitions);
  for (const node of nodes) {
    switch (node.type) {
      case "text":
        push(node, "text", node.value ?? "", marks);
        break;
      case "strong":
      case "emphasis":
      case "delete":
        leaves.push(...markdownLeaves(text, node.children ?? [], definitions, [...marks, node.type]));
        break;
      case "inlineCode":
        push(node, "text", node.value ?? "", [...marks, "code"]);
        break;
      case "link":
      case "linkReference":
        leaves.push(...markdownLeaves(text, node.children ?? [], definitions, [...marks, `link:${address(node)}`]));
        break;
      case "image":
      case "imageReference":
        push(node, "atom", `![${node.alt ?? ""}](${address(node)})`, marks);
        break;
      case "html":
        push(node, "atom", node.value ?? "", marks);
        break;
      case "break":
        push(node, "atom", HARD_BREAK, marks);
        break;
      // The editor holds a footnote call as an atom of its label (`editorLeaves`).
      case "footnoteReference":
        push(node, "atom", `[^${node.label ?? node.identifier ?? ""}]`, marks);
        break;
      default:
        if (node.children !== undefined) leaves.push(...markdownLeaves(text, node.children, definitions, marks));
        else push(node, "atom", `{${node.type}}`, marks);
    }
  }
  return leaves;
}

/** Each definition of the tree: its identifier and address. */
export function definitionsOf(tree: MdNode): Map<string, string> {
  const definitions = new Map<string, string>();
  const visit = (node: MdNode) => {
    if (node.type === "definition" && node.identifier !== undefined) definitions.set(node.identifier, node.url ?? "");
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return definitions;
}

/** The list items of the GFM tree `tree`, parsed from `text`, in document order, as `gfmItems`
 *  walks them: an item's words are its first paragraph's leaves written by `serializeLeaves`, so
 *  its marks and its links' addresses are part of them. */
export function listItems(text: string, tree: MdNode): GfmItem[] {
  const definitions = definitionsOf(tree);
  const items: GfmItem[] = [];
  const walk = (node: MdNode, parent: string | null, depth: number) => {
    let words: string | undefined;
    if (node.type === "listItem") {
      const first = node.children?.[0];
      words = first?.type === "paragraph" ? serializeLeaves(markdownLeaves(text, first.children ?? [], definitions)) : "";
      items.push([words, parent, depth + 1, node.checked ?? null]);
    }
    for (const child of node.children ?? []) walk(child, words ?? parent, words === undefined ? depth : depth + 1);
  };
  walk(tree, null, 0);
  return items;
}

/** Plan v86: read only an HTML block's opening-line blanks by columns, expanding tabs from
 *  `column`, the node's real source column (zero for a document's value alone). Every other
 *  byte, including the opening tag and every later line's tabs, stays exact. */
export function htmlBlockValue(value: string, column = 0): string {
  let end = 0;
  let after = column;
  while (value[end] === " " || value[end] === "\t")
    after += value[end++] === "\t" ? 4 - (after % 4) : 1;
  return `${" ".repeat(after - column)}${value.slice(end)}`;
}

/** The blocks of the GFM tree `tree`, parsed from `text`, that are no list item's first paragraph
 *  (`Block`), in document order. A reference definition is no block: the editor and the server
 *  hold no definitions, their links carrying the address. A footnote definition is a block whose
 *  words are its label, and the blocks it holds follow it, held by what holds it. */
export function listBlocks(text: string, tree: MdNode): Block[] {
  const definitions = definitionsOf(tree);
  const words = (node: MdNode) => serializeLeaves(markdownLeaves(text, node.children ?? [], definitions));
  const blocks: Block[] = [];
  const htmlWords = (node: MdNode) => {
    const at = node.position?.start.offset ?? 0;
    const start = text.lastIndexOf("\n", at - 1) + 1;
    let column = 0;
    for (let index = start; index < at; index++)
      column += text[index] === "\t" ? 4 - (column % 4) : 1;
    return htmlBlockValue(node.value ?? "", column);
  };
  let items = 0;
  const visit = (node: MdNode, parent: string | null, depth: number, quotes: number, inItem: boolean) => {
    for (const [index, child] of (node.children ?? []).entries()) {
      if (inItem && index === 0 && child.type === "paragraph") continue;
      const at = (kind: string, own: string) => blocks.push([kind, own, parent, depth, quotes, items]);
      if (child.type === "list") visit(child, parent, depth, quotes, false);
      else if (child.type === "listItem") {
        const first = child.children?.[0];
        items++;
        visit(child, first?.type === "paragraph" ? words(first) : "", depth + 1, quotes, true);
      } else if (child.type === "blockquote") {
        at("blockquote", "");
        visit(child, parent, depth, quotes + 1, false);
      } else if (child.type === "footnoteDefinition") {
        at("footnoteDefinition", child.label ?? "");
        visit(child, parent, depth, quotes, false);
      } else if (child.type === "paragraph") at("paragraph", words(child));
      else if (child.type === "heading") at(`heading-${child.depth ?? 0}`, words(child));
      else if (child.type === "table")
        at("table", tableWords(withBodyRow((child.children ?? []).map((row) => (row.children ?? []).map((cell) => markdownLeaves(text, cell.children ?? [], definitions))))));
      else if (child.type !== "definition") at(child.type, child.type === "html" ? htmlWords(child) : child.value ?? "");
    }
  };
  visit(tree, null, 0, 0, false);
  return blocks;
}

/** A table's words as both boxes' readers write them: each row's cells' words with their marks
 *  (`serializeLeaves`) between ` | `, the rows on lines of their own, the header row first. The
 *  delimiter row's alignments are not compared. */
export function tableWords(rows: readonly (readonly (readonly Leaf[])[])[]): string {
  return rows.map((cells) => cells.map(serializeLeaves).join(" | ")).join("\n");
}

/** A table's rows as Dispatch reads them: a table with no body row holds one empty row, as the
 *  server's `parse.go` and the editor's `table-repair.ts` read it (triage A′). The editor loads a
 *  header-only table with a body row that holds no cells, and that row reads as the same empty row
 *  of the header's width. This is no named difference; both boxes' block readers apply it, and a
 *  row with words is never added or lost. */
export function withBodyRow(rows: readonly (readonly (readonly Leaf[])[])[]): readonly (readonly (readonly Leaf[])[])[] {
  if (rows.length === 0) return rows;
  const empty = rows[0].map(() => []);
  const body = rows.slice(1).map((cells) => (cells.length === 0 ? empty : cells));
  return [rows[0], ...(body.length === 0 ? [empty] : body)];
}

/** A text leaf's characters in its source: an escape or an entity is one, and so is a line break
 *  with the blanks the paragraph strips before it (`softBreak`) and the quotes and indent it strips
 *  after it (`wordsResume`). */
const sourceCharacter = /\\[!-/:-@[-`{-~]|&(?:#[0-9]+|#[xX][0-9a-fA-F]+|[A-Za-z][A-Za-z0-9]*);|[\s\S]/y;

/** A text's line break with the blanks before it, which CommonMark strips from the line's end. */
const softBreak = /[ \t]*\n/y;

/** Where the line that starts `at` into `leaf`'s source, right after a line break of its words,
 *  goes on with them as Dispatch reads them: past the quotes and indent the paragraph strips, at
 *  the first blank or `>` the leaf's words keep there, which open that line of its value: code's
 *  blanks past the paragraph's content column, or `>` of a lazy line. A tab whose columns the code
 *  keeps only in part is in the words. */
function wordsResume(leaf: SourceLeaf, at: number): number {
  const lead = /^[ \t>]*/.exec(leaf.source.slice(at))?.[0] ?? "";
  const line = leaf.source.slice(leaf.valueStart, at).split("\n").length - 1;
  const kept = /^[ \t>]*/.exec(leaf.value.split("\n")[line] ?? "")?.[0] ?? "";
  let shared = Math.min(kept.length, lead.length);
  while (shared > 0 && !lead.endsWith(kept.slice(0, shared))) shared--;
  const partTab = lead[lead.length - shared - 1] === "\t" && kept[shared] === " ";
  return at + lead.length - shared - (partTab ? 1 : 0);
}

/** Where the line of `text` that starts at `lineStart`, one the paragraph of `leaves` goes on
 *  over, goes on with its words (`wordsResume`), the same place `inlineOffset` puts right after
 *  the soft break; past all its quotes and indent where no leaf's words go on over that line
 *  break, as where a mark's delimiters open the line. */
export function lineWordsStart(text: string, leaves: readonly SourceLeaf[], lineStart: number): number {
  const leaf = leaves.find((each) => each.kind === "text" && each.start < lineStart && lineStart < each.end);
  return leaf === undefined
    ? lineStart + (/^[ \t>]*/.exec(text.slice(lineStart))?.[0].length ?? 0)
    : leaf.start + wordsResume(leaf, lineStart - leaf.start);
}

/** How far into the words of the leaves the source offset `offset` stands, counting a text
 *  leaf's characters and one for each atom: an offset between two leaves (in a mark's delimiters,
 *  a link's address, a code span's backticks) stands at the boundary between them, and one inside
 *  an atom or a character's escape before it. */
export function inlineOffset(leaves: readonly SourceLeaf[], offset: number): number {
  let inline = 0;
  for (const leaf of leaves) {
    if (offset <= leaf.start) return inline;
    const size = leaf.kind === "atom" ? 1 : leaf.value.length;
    if (offset < leaf.end) {
      if (leaf.kind === "atom") return inline;
      // A code span's characters are its words' source past the fence, one each, but a line
      // break with the quotes and indent the paragraph strips after it is one, and an offset in
      // those stands after it; an offset in the opening fence is the start of its words.
      if (leaf.valueStart > 0) {
        let characters = 0;
        for (let at = leaf.valueStart; at < offset - leaf.start; characters++)
          at = leaf.source[at] === "\n" ? wordsResume(leaf, at + 1) : at + 1;
        return inline + Math.min(characters, size);
      }
      // Count the source characters wholly before `offset`.
      let characters = 0;
      for (let at = 0; at < offset - leaf.start; characters++) {
        softBreak.lastIndex = at;
        sourceCharacter.lastIndex = at;
        let next: number;
        if (softBreak.test(leaf.source)) next = wordsResume(leaf, softBreak.lastIndex);
        else {
          sourceCharacter.exec(leaf.source);
          next = sourceCharacter.lastIndex;
        }
        if (next > offset - leaf.start) break;
        at = next;
      }
      return inline + Math.min(characters, size);
    }
    inline += size;
  }
  return inline;
}

/** The inline size the leaves take in the editor: a character each, one for each atom. */
export function inlineSize(leaves: readonly Leaf[]): number {
  return leaves.reduce((sum, leaf) => sum + (leaf.kind === "atom" ? 1 : leaf.value.length), 0);
}

/** The kinds of the marks (`strong`, `emphasis`, `delete`, `link`, `linkReference`,
 *  `inlineCode`) whose words hold the character at `offset` of the tree's source. */
export function marksAt(tree: MdNode, offset: number): string[] {
  const kinds: string[] = [];
  const visit = (node: MdNode) => {
    const children = node.children ?? [];
    const first = children[0]?.position?.start.offset;
    const last = children[children.length - 1]?.position?.end?.offset;
    if (
      ["strong", "emphasis", "delete", "link", "linkReference"].includes(node.type) &&
      first !== undefined &&
      last !== undefined &&
      first <= offset &&
      offset < last
    )
      kinds.push(node.type);
    if (node.type === "inlineCode") {
      const start = node.position?.start.offset ?? 0;
      const end = node.position?.end?.offset ?? 0;
      if (start < offset && offset < end - 1) kinds.push("inlineCode");
    }
    for (const child of children) visit(child);
  };
  visit(tree);
  return kinds;
}

/** For the newline key's caret at `caret` of `text`, whose tree is `tree`, as difference (5) reads
 *  it: whether the character right after the caret and the one right before it are blanks, and
 *  the kinds of marks whose words hold each (`marksAt`). GFM's marks close before and open after
 *  Unicode whitespace (micromark's `/\s/`, U+00A0 and U+3000 included), as they do around a space,
 *  so a split there is a split at a blank. A soft line break inside marked words, which the editor
 *  holds as a space inside the mark, is such a blank too: at the caret (the end of its line, where
 *  the words go on past it), a split just before a space; right before the caret with nothing but
 *  the caret's line's quotes and indent between, a split just after one, its marks the line
 *  break's. A hard break, which the editor holds as a node of its own, is none. */
export function keyCaretAt(
  text: string,
  tree: MdNode,
  caret: number
): { readonly blank: boolean; readonly marks: string[]; readonly blankBefore: boolean; readonly marksBefore: string[] } {
  const lineStart = text.lastIndexOf("\n", caret - 1) + 1;
  const hardBreak = (node: MdNode): boolean =>
    (node.type === "break" && node.position?.end?.offset === lineStart) || (node.children ?? []).some(hardBreak);
  const afterLineBreak =
    lineStart > 0 && /^(?:[ \t]*>[ \t]?)*[ \t]*$/.test(text.slice(lineStart, caret)) && !hardBreak(tree);
  const before = afterLineBreak ? lineStart - 1 : caret - 1;
  return {
    blank: /\s/.test(text[caret] ?? ""),
    blankBefore: afterLineBreak || (caret > 0 && /[^\S\n\r]/.test(text[caret - 1] ?? "")),
    marks: marksAt(tree, caret),
    marksBefore: before >= 0 ? marksAt(tree, before) : [],
  };
}

/** A delimiter run of a mark of a tree: the source from `from` to `to`, and its node's type. */
export interface MarkRun {
  readonly from: number;
  readonly to: number;
  readonly type: string;
}

/** The delimiter runs of the marks of `tree`, parsed from `text`: each strong, emphasis,
 *  strikethrough or link opens with the run before its first child (`**`, `[`, an autolink's `<`)
 *  and closes with the run after its last (`**`, `](address)` or `][label]`, `>`), and a code span
 *  with its fences and the blank CommonMark strips inside each (`codeWords`). An empty run, such
 *  as a bare web address's, is none. */
export function markRuns(text: string, tree: MdNode): MarkRun[] {
  const runs: MarkRun[] = [];
  const visit = (node: MdNode) => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    const children = node.children ?? [];
    if (start !== undefined && end !== undefined) {
      if (["strong", "emphasis", "delete", "link", "linkReference"].includes(node.type) && children.length > 0) {
        const first = children[0].position?.start.offset ?? start;
        const last = children[children.length - 1].position?.end?.offset ?? end;
        runs.push({ from: start, to: first, type: node.type }, { from: last, to: end, type: node.type });
      } else if (node.type === "inlineCode") {
        const { wordsStart, wordsEnd } = codeWords(text, start, end);
        runs.push({ from: start, to: wordsStart, type: node.type }, { from: wordsEnd, to: end, type: node.type });
      }
    }
    for (const child of children) visit(child);
  };
  visit(tree);
  return runs.filter(({ from, to }) => to > from);
}

/** Where `offset` of `text`, whose tree is `tree`, stands against the delimiter runs of the marks
 *  (`markRuns`: strong, emphasis, strikethrough, a link with its `[` and `](address)` or
 *  `][label]`, an autolink's `<` and `>`, a code span's backticks): `inside` a run (between the
 *  two `*` of `**`, inside `](address)`), at an `edge` of one (right before or right after it), or
 *  neither. */
export function markEdgeAt(text: string, tree: MdNode, offset: number): "edge" | "inside" | undefined {
  let edge = false;
  for (const { from, to } of markRuns(text, tree)) {
    if (from < offset && offset < to) return "inside";
    if (offset === from || offset === to) edge = true;
  }
  return edge ? "edge" : undefined;
}

/** Whether `offset` of `text`, whose tree is `tree`, stands at a mark's edge in the editor's tree
 *  where it stands at none in the text: right after a hard break inside strong, emphasis,
 *  strikethrough or a link, past the break's line ending and the next line's indent and quotes,
 *  where the words go on. Dispatch's tree holds marks on text only and the hard break unmarked, so
 *  the mark's words start again after the break, as a second link of the same address: in
 *  `[Bold  ` and then `  text](address)`, a caret before `text` is at the start of the editor's
 *  second link. */
export function breakEdgeAt(text: string, tree: MdNode, offset: number): boolean {
  const visit = (node: MdNode, marked: boolean): boolean => {
    const end = node.position?.end?.offset;
    if (node.type === "break" && marked && end !== undefined)
      return offset >= end && /^[ \t>]*$/.test(text.slice(end, offset));
    const marks = marked || ["strong", "emphasis", "delete", "link", "linkReference"].includes(node.type);
    return (node.children ?? []).some((child) => visit(child, marks));
  };
  return visit(tree, false);
}

/** The link of R7's sixth difference whose start or end stands at `offset` of `text`, whose tree
 *  is `tree`: an autolink `<address>`, a bare web address (a GFM autolink literal), or a
 *  collapsed (`[text][]`) or shortcut (`[text]`) reference link, the whole reference. A link
 *  written `[words](address)` and a full reference link (`[text][id]`) are not such links. */
export function linkAtEdge(text: string, tree: MdNode, offset: number): MdNode | undefined {
  const visit = (node: MdNode): MdNode | undefined => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    const ofSixth =
      (node.type === "link" && start !== undefined && text[start] !== "[") ||
      (node.type === "linkReference" && (node.referenceType === "collapsed" || node.referenceType === "shortcut"));
    if (ofSixth && start !== undefined && end !== undefined) return offset === start || offset === end ? node : undefined;
    for (const child of node.children ?? []) {
      const found = visit(child);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  return visit(tree);
}

/** A link's or picture's address: its own, or its reference's definition's. */
export function addressOf(node: MdNode, definitions: ReadonlyMap<string, string>): string {
  return node.url ?? definitions.get(node.identifier ?? "") ?? `?${node.identifier}`;
}

/** A marker line's prefix before its item's words: quotes, indent, every marker of the line (a
 *  line of two markers, `- - Bravo`, holds the inner item's words), a task's box, the space. */
const linePrefix = /^(?:[ \t]*>[ \t]?)*(?:[ \t]*(?:[-+*]|\d{1,9}[.)])[ \t]+)+(?:\[[ xX]\][ \t]+)?/;

/** A line's quotes and indent. */
const lineLead = /^(?:[ \t]*>[ \t]?)*[ \t]*/;

/** The words of its item before `caret`: on a marker line, from the start of the line's words
 *  (after its quotes, indent, markers and box) to the caret; on a line with no marker that goes on
 *  with the words of the lines above it, the words of those lines back to the marker line, each
 *  without its quotes and indent and each followed by a line break, then the caret's own line's
 *  words up to the caret. Undefined for a caret before the words, or where a blank line or the
 *  text's start comes before any marker line. */
function wordsBefore(text: string, caret: number): string | undefined {
  const parts: string[] = [];
  let lineStart = text.lastIndexOf("\n", caret - 1) + 1;
  let upTo = caret;
  for (;;) {
    const newline = text.indexOf("\n", lineStart);
    const line = text.slice(lineStart, newline === -1 ? text.length : newline);
    const marker = linePrefix.exec(line);
    const lead = marker?.[0].length ?? lineLead.exec(line)?.[0].length ?? 0;
    // A line with no marker and no words is a blank line, in no paragraph.
    if (upTo < lineStart + lead || (marker === null && line.slice(lead).trim() === "")) return undefined;
    parts.unshift(text.slice(lineStart + lead, upTo));
    if (marker !== null) return parts.join("\n");
    if (lineStart === 0) return undefined;
    upTo = lineStart - 1;
    lineStart = text.lastIndexOf("\n", upTo - 1) + 1;
  }
}

/** Whether a key left the caret where the person put it: the caret stands after the same words
 *  of its item in the text after the key (`afterCaret` in `after`) as in the text before it
 *  (`caret` in `before`), so the box changed no text before the caret but what stands before the
 *  words of each line: the line's quotes, indent, markers and box, as Shift+Tab takes the outer
 *  marker off `- - [Bold`, or the indent Tab puts before a line that continues the item's words
 *  (`wordsBefore`). */
export function caretKept(before: string, caret: number, after: string, afterCaret: number): boolean {
  const was = wordsBefore(before, caret);
  return was !== undefined && was === wordsBefore(after, afterCaret);
}

/** For the typed stage of a caret Tab or Shift+Tab: whether the key left the box's caret where the
 *  person put it (`caretKept`: at `caret` of `text`, the text before the key, and `afterCaret` of
 *  `after`, the text after it), and where that place stands (over `tree`, the tree of `text`):
 *  `inside` a mark's delimiter run (`markEdgeAt`); else `unit`, inside a construct the editor holds
 *  as one unit (`unitInterior`, with `isReference` for character references); else at an `edge`
 *  of a mark on either side: of a delimiter run in the text, or of a mark the editor's tree splits
 *  at a hard break inside it (`breakEdgeAt`); else none. R7 (spec v32) keeps a caret inside the
 *  words, a unit's inside included, and moves one before the words (line start, indent, quotes,
 *  marker, box) to their start: `caretKept` reads no words place there, so such a caret is never
 *  kept. */
export function personCaret(input: {
  readonly text: string;
  readonly tree: MdNode;
  readonly caret: number;
  readonly after: string;
  readonly afterCaret: number;
  readonly isReference: (name: string) => boolean;
}): { readonly kept: boolean; readonly where: "edge" | "inside" | "unit" | undefined } {
  const { text, tree, caret, after, afterCaret, isReference } = input;
  const mark = markEdgeAt(text, tree, caret);
  const where =
    mark === "inside"
      ? "inside"
      : unitInterior(text, tree, caret, isReference)
        ? "unit"
        : (mark ?? (breakEdgeAt(text, tree, caret) ? "edge" : undefined));
  return { kept: caretKept(text, caret, after, afterCaret), where };
}

/** Whether `offset` of `text`, whose tree is `tree`, stands inside a construct the editor holds as
 *  one unit: one R7 names (spec v31) for the newline key's caret and difference (8) alike, a
 *  picture, an HTML tag, an autolink, a bare web address, a collapsed or shortcut reference link,
 *  an escape, a character reference (a name only where `isReference` says HTML names a character),
 *  or a code span whose split there would change its code (`unitsOf`, `unitEdge`); or, for
 *  difference (8) alone, a hard break, which the editor holds as one node: after the first of the
 *  two or more spaces, or after the backslash, that GFM reads with the line break after them as a
 *  hard break, up to that line break. R7 does not move the newline key's caret out of a hard
 *  break, so `unitsOf` leaves it out; a soft break is none. */
export function unitInterior(
  text: string,
  tree: MdNode,
  offset: number,
  isReference: (name: string) => boolean
): boolean {
  const inBreak = (node: MdNode): boolean => {
    const start = node.position?.start.offset;
    if (node.type === "break" && start !== undefined) return start < offset && offset <= text.indexOf("\n", start);
    return (node.children ?? []).some(inBreak);
  };
  const inParagraph = (node: MdNode): boolean => {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (start === undefined || end === undefined || offset <= start || offset >= end) return false;
    if (node.type === "paragraph")
      return unitEdge(text, unitsOf(text, node.children ?? [], isReference), offset) !== offset || inBreak(node);
    return (node.children ?? []).some(inParagraph);
  };
  return (tree.children ?? []).some(inParagraph);
}

/** A construct the editor holds as one unit (R7): a picture, an HTML tag, an autolink, a bare web
 *  address, a collapsed or shortcut reference link, a footnote call, an escape or a character
 *  reference, from `start` to `end` of the source; or a code span, a unit only where its split
 *  would change its code (`code`). */
export interface Unit {
  readonly start: number;
  readonly end: number;
  readonly code?: {
    readonly wordsStart: number;
    readonly wordsEnd: number;
    readonly fence: number;
    readonly padded: boolean;
  };
}

/** A backslash and the ASCII punctuation character it escapes, or a character reference as
 *  CommonMark reads one: `&`, then a name of up to 31 letters and digits (group 1), `#` and up to
 *  seven digits, or `#x` and up to six hexadecimal digits, then `;`. A name is a reference only
 *  where HTML names a character so; an escaped `&` is no reference's start, so the escape comes
 *  first. */
const escapeOrReference = /\\[!-/:-@[-`{-~]|&(?:([0-9A-Za-z]{1,31})|#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6});/g;

/** The units (`Unit`) of the inline `nodes` of `text`, at any depth of marks. A full reference
 *  link (`[text][id]`) is a mark over its words, as a link written `[text](address)` is, so only
 *  its words' own units count; a collapsed (`[text][]`) or shortcut (`[text]`) one is a unit.
 *  `isReference` says whether a name is one of HTML's character references (the checkout's
 *  `decodeNamedCharacterReference`). */
export function unitsOf(text: string, nodes: readonly MdNode[], isReference: (name: string) => boolean): Unit[] {
  const units: Unit[] = [];
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end?.offset;
    if (start === undefined || end === undefined) continue;
    if (node.type === "text") {
      for (const found of text.slice(start, end).matchAll(escapeOrReference)) {
        const named = found[1];
        if (named !== undefined && !isReference(named)) continue;
        const at = start + (found.index ?? 0);
        units.push({ end: at + found[0].length, start: at });
      }
    } else if (node.type === "inlineCode") {
      units.push({ code: codeWords(text, start, end), end, start });
    } else if (
      node.type === "image" ||
      node.type === "imageReference" ||
      node.type === "html" ||
      node.type === "footnoteReference" ||
      (node.type === "linkReference" && node.referenceType !== "full") ||
      (node.type === "link" && text[start] !== "[")
    ) {
      units.push({ end, start });
    } else if (node.children !== undefined) units.push(...unitsOf(text, node.children, isReference));
  }
  return units;
}

/** A code span's fence and words in `text`, the span from `start` to `end`: its words start past
 *  the opening fence and end before the closing one, and where CommonMark strips one space or line
 *  ending from each end (both ends hold one and the words are not all of them), those stripped
 *  blanks are the span's delimiters, not its words (`padded`). */
function codeWords(text: string, start: number, end: number): NonNullable<Unit["code"]> {
  const fence = /^`*/.exec(text.slice(start, end))?.[0].length ?? 1;
  const pad = stripsSpace(text.slice(start + fence, end - fence)) ? 1 : 0;
  return { fence, padded: pad === 1, wordsEnd: end - fence - pad, wordsStart: start + fence + pad };
}

/** Whether CommonMark strips a blank from each end of the code `code`: a space or a line ending
 *  at both ends, and not all of it blanks. */
function stripsSpace(code: string): boolean {
  return /^[ \r\n]/.test(code) && /[ \r\n]$/.test(code) && /[^ \r\n]/.test(code);
}

/** Whether a part of a code span's words reads back as itself, written alone between the span's
 *  own delimiters, as GFM reads a code span: no backtick at its edges, no run of the fence's
 *  length, and a blank stripped from each end only where the span's padding put it there. */
function codeReads(code: NonNullable<Unit["code"]>, part: string): boolean {
  const written = code.padded ? ` ${part} ` : part;
  if (/^`|`$/.test(written) || (part.match(/`+/g) ?? []).some((run) => run.length === code.fence)) return false;
  return stripsSpace(written) === code.padded;
}

/** Whether splitting the code span at `offset` of `text`, inside its words, would change its
 *  code: a part that does not read back as itself (`codeReads`), or a split where the marker
 *  line ends inside the span with none of its words left on the line, since the editor keeps
 *  that line break in the code. */
function codeSplitChanges(text: string, code: NonNullable<Unit["code"]>, offset: number): boolean {
  const lineEnd = text.indexOf("\n", offset);
  if (lineEnd !== -1 && lineEnd < code.wordsEnd && text.slice(offset, lineEnd).trim() === "") return true;
  return !codeReads(code, text.slice(code.wordsStart, offset)) || !codeReads(code, text.slice(offset, code.wordsEnd));
}

/** Where a caret or a selection end at `offset` of `text` stands by R7: inside a unit (`units`),
 *  at its nearer edge, its start where both are as near (every caret inside an escape) or, for
 *  the newline key, where the unit goes on past the marker line's end `lineEnd`; a code span is a
 *  unit only where its split there would change its code. Anywhere else, at `offset`. */
export function unitEdge(
  text: string,
  units: readonly Unit[],
  offset: number,
  lineEnd = Number.POSITIVE_INFINITY
): number {
  for (const unit of units) {
    if (offset <= unit.start || offset >= unit.end) continue;
    if (unit.code !== undefined) {
      const inWords = unit.code.wordsStart < offset && offset < unit.code.wordsEnd;
      if (!inWords || !codeSplitChanges(text, unit.code, offset)) continue;
    }
    return offset - unit.start <= unit.end - offset || unit.end > lineEnd ? unit.start : unit.end;
  }
  return offset;
}
