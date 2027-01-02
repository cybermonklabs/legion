import type { SourceBlock } from "@legion/contracts/dispatch-editor-text";
import { Fragment, type Mark, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withoutUnwrittenMarks } from "../read-back.js";
import type { Reading } from "../server-text.js";
import {
  footnotesFor,
  notADocument,
  type Refuse,
  refusedIn,
  type SentPiece,
  spend,
} from "./fragment.js";
import { spaceAtTheEnd, spaceAtTheStart, trimmed } from "./matches.js";
import type { AgentChange } from "./messages.js";
import { quoted } from "./quoted.js";
import type { FoundQuote } from "./quotes.js";
import { LISTS } from "./removal.js";
import { invalidOp, Lacking, type Run } from "./run.js";

type Nodes = readonly ProseMirrorNode[];
type MarkerKind = "heading" | "ordered list" | "bullet list";

interface WrittenMarker {
  readonly kind: MarkerKind;
  readonly level: number;
  readonly written: string;
}

interface OwnMarker {
  readonly kind: MarkerKind;
  readonly level: number;
}

interface Edges {
  readonly start: boolean;
  readonly end: boolean;
}

export interface Words {
  readonly markdown: string;
  readonly place: "opening" | "inside";
  readonly footnotes: readonly string[];
  readonly edges: Edges;
  readonly blockHTML?: () => Nodes;
  readonly spaceOf?: (written: string) => string;
}

export interface WordsRead {
  readonly reading: Reading;
  readonly line?: Nodes;
}

export interface NewText {
  readonly markdown: string;
  readonly line?: Nodes;
  readonly blocks?: Nodes;
  readonly level?: number;
  readonly checked?: boolean;
}

const MARKERS: readonly (readonly [MarkerKind, RegExp])[] = [
  ["heading", /^[ \t]*(#{1,6})[ \t]+/],
  ["ordered list", /^[ \t]*[0-9]{1,9}[.)][ \t]+/],
  ["bullet list", /^[ \t]*[-*+][ \t]+/],
];

const HEADING_MARKER = /^#{1,6} +/;
const CHECKBOX = /^\[([ xX])\][ \t]+/;
const MARKDOWN_SPACE = " \t\n";
const LAST_LIST_NUMBER = 999_999_999;

function markerAtTheStart(markdown: string): WrittenMarker | undefined {
  for (const [kind, pattern] of MARKERS) {
    const found = pattern.exec(markdown);
    if (found !== null) return { kind, level: found[1]?.length ?? 0, written: found[0] };
  }
  return undefined;
}

export function withoutDroppedSpace(find: string, words: string, matched: string): string {
  if (trimmed(words) === "") return words;
  const [open, end] = [spaceAtTheStart(find), spaceAtTheEnd(find)];
  const dropsOpen = open === spaceAtTheStart(words) && !matched.startsWith(open);
  const dropsEnd = end === spaceAtTheEnd(words) && !matched.endsWith(end);
  return words.slice(dropsOpen ? open.length : 0, words.length - (dropsEnd ? end.length : 0));
}

export function matchedText({ block, start, from, to }: FoundQuote): string {
  return block.textBetween(from - start, to - start, undefined, "\uFFFC");
}

function itemOf(run: Run, { block, start, from }: FoundQuote) {
  const $block = run.doc.resolve(start - 1);
  const opensAnItem =
    from === start &&
    block.type.name === "paragraph" &&
    $block.parent.type.name === "list_item" &&
    $block.index() === 0;
  return opensAnItem ? { $block, item: $block.parent, list: $block.node(-1) } : undefined;
}

function ownMarker(run: Run, found: FoundQuote): OwnMarker | undefined {
  const { block, start, from } = found;
  if (block.type.name === "heading") {
    return from === start ? { kind: "heading", level: block.attrs.level } : undefined;
  }
  const list = itemOf(run, found)?.list.type.name;
  if (list === undefined) return undefined;
  return { kind: list === "ordered_list" ? "ordered list" : "bullet list", level: 0 };
}

function takesTheOtherMarker(blocks: Nodes): boolean {
  let before: string | undefined;
  let other = false;
  for (const { type, childCount } of blocks) {
    if (type.name === "paragraph" && childCount === 0) continue;
    const list = LISTS.has(type.name) ? type.name : undefined;
    other = list !== undefined && list === before && !other;
    before = list;
  }
  return other;
}

function markerRendered(run: Run, found: FoundQuote, { kind, level }: OwnMarker): string {
  const opened = itemOf(run, found);
  if (kind === "heading" || opened === undefined) return `${"#".repeat(level)} `;
  const { $block, list } = opened;
  if (!run.whole && $block.depth === 2) throw new Lacking({ is: "document" });
  const at = $block.index(-2);
  const other = takesTheOtherMarker($block.node(-2).children.slice(0, at + 1));
  if (kind === "bullet list") return other ? "* " : "- ";
  const item = run.pathTo($block.before()).at(-1) as number;
  const number = Math.min((list.attrs.order ?? 1) + item, LAST_LIST_NUMBER);
  return `${number}${other ? ")" : "."} `;
}

function escapedExample(words: string, { written }: WrittenMarker): string {
  const punctuation = written.search(/[.)]/);
  const at = punctuation === -1 ? written.search(/[#\-*+]/) : punctuation;
  return `\`${words.slice(0, at)}\\${words.slice(at)}\``;
}

function opensATask(run: Run, found: FoundQuote): boolean {
  return (itemOf(run, found)?.item.attrs.checked ?? null) !== null;
}

function withoutTheMarker(
  run: Run,
  find: string,
  found: FoundQuote,
  words: string,
  isText: boolean
): { readonly words: string; readonly level?: number } {
  const own = ownMarker(run, found);
  const marker = markerAtTheStart(words);
  if (own === undefined || marker === undefined || marker.kind !== own.kind) return { words };
  const behind = words.slice(marker.written.length);
  const title = find.replace(HEADING_MARKER, "");
  if (own.kind === "heading" && title !== find && title !== "") {
    const keeps = markerAtTheStart(find)?.level !== own.level || marker.level === own.level;
    return { words: behind, ...(!keeps && { level: marker.level }) };
  }
  if (found.byMarker) {
    const box = opensATask(run, found) ? (CHECKBOX.exec(behind)?.[0].length ?? 0) : 0;
    if (trimmed(behind.slice(box)) !== "") return { words: behind };
    throw invalidOp(
      "with",
      `with ${quoted(words)} is the selected item's marker with no text after it, which would empty the item; give the item's new text after the marker, or pass an empty with to delete the item's text on purpose`
    );
  }
  if (isText) return { words };
  const rendered = markerRendered(run, found, own);
  throw invalidOp(
    "with",
    `with begins with a marker of the same kind as the matched block's own (${marker.kind}, which the block renders as ${quoted(rendered)}), so the result would carry it twice; omit the marker to replace the block's text, backslash-escape it (${escapedExample(words, marker)}) to keep prose that merely looks like a marker, or write the block's new text on the first line and the new blocks on the lines under it (\`p\\n- q\` gives the block the text \`p\` and writes the list under it)`
  );
}

export function opensTheDocument(run: Run, { start, from }: FoundQuote): boolean {
  return from === 1 && run.doc.resolve(start).depth === 1 && run.pathTo(0)[0] === 0;
}

function edgeSpaceOf({ source }: { readonly source: readonly SourceBlock[] }, markdown: string) {
  const line = source.find(({ type }) => type === "paragraph");
  if (line === undefined) return "";
  const bytes = new TextEncoder().encode(markdown);
  const decoder = new TextDecoder();
  const before = spaceAtTheEnd(decoder.decode(bytes.subarray(0, line.from)));
  const after = spaceAtTheStart(decoder.decode(bytes.subarray(line.to)));
  return `${before.slice(before.lastIndexOf("\n") + 1)}x${after.split("\n", 1)[0]}`;
}

function continued(run: Run, line: Nodes, written: string, { start, end }: Edges): Nodes {
  if (line.length === 0) return line;
  const isSpace = (at: number) => MARKDOWN_SPACE.includes(written.charAt(at));
  let first = 0;
  while (first < written.length && isSpace(first)) first++;
  let last = written.length;
  while (last > first && isSpace(last - 1)) last--;
  const textOf = (space: string) => {
    const kept = space.replaceAll("\n", "");
    return kept === "" ? [] : [run.schema.text(kept)];
  };
  const opening = start ? [] : textOf(written.slice(0, first));
  const ending = end ? [] : textOf(written.slice(last));
  return Fragment.fromArray([...opening, ...line, ...ending]).content;
}

function behindAWord(markdown: string, footnotes: readonly string[]): SentPiece {
  return { markdown: `x ${markdown.replace(/^[ \t\n]+/, "")}`, place: "inside", footnotes };
}

function htmlLine(run: Run, markdown: string, footnotes: readonly string[]): Nodes {
  const refused = (reason: string) =>
    invalidOp(
      "with",
      `with ${quoted(markdown)} is HTML that opens a block where it lands, and the Proof schema carries no block HTML, so the with writes one textblock's text, which the text beside the HTML is more than (${reason}); keep the HTML inside a line, where it opens no block, or insert the blocks you mean as blocks of their own`
    );
  const piece = behindAWord(markdown, footnotes);
  const [reading] = run.text.readPieces([{ ...piece, source: "sent" }]);
  const { blocks } = spend(run, piece, reading, ({ message }) => refused(message));
  if (blocks.length > 1) {
    throw refused(`outside Proof schema: inline markdown forms ${blocks.length} paragraphs`);
  }
  return blocks[0].cut(2).children;
}

function isLine([first, ...others]: Nodes): boolean {
  return first === undefined || (others.length === 0 && first.type.name === "paragraph");
}

function standOnPartOfALine(words: string, { start, end }: Edges): boolean {
  return !(start && end) && !/[\n\r]/.test(words);
}

export function readWords(run: Run, words: Words, refuse: Refuse): WordsRead {
  const { markdown, place, footnotes, edges, blockHTML, spaceOf = (written) => written } = words;
  const lineOf = (nodes: Nodes, written: string) =>
    continued(run, nodes.map(withoutUnwrittenMarks), written, edges);
  const piece = { markdown, place, footnotes } as const;
  const [reading] = run.text.readPieces([{ ...piece, source: "sent" }]);
  const { blocks, links } = reading;
  const refused = refusedIn(reading);
  if (refused?.kind === "html" && !links && blockHTML) {
    return { reading, line: lineOf(blockHTML(), markdown) };
  }
  const opensABlock = refused !== undefined || links || !isLine(blocks);
  if (opensABlock && refused?.kind !== "html" && standOnPartOfALine(markdown, edges)) {
    const behind = behindAWord(markdown, footnotes);
    const [asText] = run.text.readPieces([{ ...behind, source: "sent" }]);
    if (refused === undefined || refusedIn(asText) === undefined) {
      spend(run, behind, asText, refuse);
      return { reading: asText, line: lineOf(asText.blocks[0].cut(2).children, markdown) };
    }
  }
  if (refused === undefined && !isLine(blocks)) return { reading };
  spend(run, piece, reading, refuse);
  const line = blocks[0]?.children ?? [];
  return { reading, line: lineOf(line, links ? spaceOf(edgeSpaceOf(reading, markdown)) : markdown) };
}

export function readNewText(
  run: Run,
  change: AgentChange,
  found: FoundQuote,
  marks: readonly Mark[]
): NewText {
  const { find = "", with: asked = "" } = change;
  const matched = matchedText(found);
  const { block, start, from, to } = found;
  const edges = { start: from === start, end: to === start + block.content.size };
  const sent = withoutDroppedSpace(find, asked, matched);
  const isText = standOnPartOfALine(sent, edges);
  const { words, level } = withoutTheMarker(run, find, found, sent, isText);
  const box = opensATask(run, found) ? CHECKBOX.exec(words) : null;
  const markdown = words.slice(box?.[0].length ?? 0);
  if (box !== null && trimmed(markdown) === "") {
    throw invalidOp(
      "with",
      `with ${quoted(asked)} sets the item's checkbox but leaves it no text, and an empty task item is written as a plain item; write the box and the item's text, or pass an empty with to delete the text`
    );
  }
  const own = {
    markdown,
    ...(level !== undefined && { level }),
    ...(box !== null && { checked: box[1] !== " " }),
  };
  const inCode = marks.some(({ type }) => type.name === "inlineCode");
  const footnotes = inCode ? [] : footnotesFor(run);
  const { reading, line } = readWords(
    run,
    {
      markdown,
      place: opensTheDocument(run, found) ? "opening" : "inside",
      footnotes,
      edges,
      blockHTML: () => htmlLine(run, markdown, footnotes),
      spaceOf: (written) => withoutDroppedSpace(find, written, matched),
    },
    (refusal) => notADocument("with", refusal)
  );
  if (line === undefined) return { ...own, blocks: reading.blocks };
  if (line.length === 0 && markdown !== "" && !reading.links) {
    throw invalidOp(
      "with",
      `with ${quoted(markdown)} is whitespace alone, which renders to no text, so there would be nothing to put in the match's place; write the new text, or pass an empty with to delete the matched text`
    );
  }
  return { ...own, line };
}
