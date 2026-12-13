/**
 * Whether an HTML atom the editor holds is a block of HTML, read in the live editor's own engine.
 *
 * The parse draws a block of HTML as a paragraph holding one inline `html` atom
 * (`remarkHtmlBlockParagraphs`, ./html-blocks.ts), so the document no longer says whether an atom
 * was a block or a tag inside a line. Two readings recover it without a stored marker:
 * `readHtmlOccurrences` reads Markdown with the parse's own remark processor and a scratch
 * `ParserState`, collecting each tag that transform draws before it erases the difference; and
 * `classifyHtmlOccurrence` writes a scratch copy of the document with the existing writer and
 * reads it back the same way, with a nonce in the candidate's value, to find whether that very
 * atom reads as the same whole block in the same holder. Nothing it builds reaches the editor:
 * no transaction, no block id, no change to the schema or to either parser.
 */

import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import { type MarkdownNode, ParserState, type RemarkParser } from "@milkdown/transformer";
import {
  type HtmlFlowCollector,
  type HtmlFlowSource,
  htmlFlowCollectorKey,
} from "./html-blocks.js";
import type { MdastNode } from "./typed-block-drawing.js";

/** The live editor's own engine: the remark processor behind its `parserCtx` (`remarkCtx`), its
 *  schema (`schemaCtx`) and its Markdown writer (`serializerCtx`). */
export interface HtmlReadingContext {
  readonly remark: RemarkParser;
  readonly schema: Schema;
  readonly serialize: (doc: ProseMirrorNode) => string;
}

export type HtmlRole = "flow" | "inline";

/**
 * One container between the document and the textblock holding an atom: its type, its index
 * among its parent's written children, its position and the attributes that tell it from a
 * sibling of its type. An empty paragraph is written as nothing, so it takes no index.
 */
export interface HtmlHolderEdge {
  readonly type: string;
  readonly index: number;
  readonly pos: number;
  readonly key: Readonly<Record<string, unknown>>;
}

export interface HtmlHolder {
  readonly path: readonly HtmlHolderEdge[];
}

/** One HTML atom of a reading, with its role there: `flow` for a block of HTML, `inline` for a
 *  tag inside a line. `source` is its offsets in the Markdown read. */
export interface HtmlOccurrence {
  readonly atom: ProseMirrorNode;
  readonly pos: number;
  readonly paragraphPos: number;
  readonly role: HtmlRole;
  readonly holder: HtmlHolder;
  readonly source: HtmlFlowSource | null;
}

/** Flow and inline roles come only from the current occurrence's validated session fact. */
export interface HtmlEvidence {
  readonly context: HtmlReadingContext;
  readonly role: HtmlRole | "unknown";
}

/** The live holder established by nonce or ordered structural correspondence. */
export interface HtmlCorrespondence {
  readonly method: "nonce" | "tree";
  readonly holder: HtmlHolder;
}

/**
 * `flow` where the atom qualifies as a block of HTML, `inline` where it is known or held as a tag
 * inside a line, `unknown` where nothing establishes either. `needsSpread` is whether the reading
 * that proved the block holds the atom's own list item spread while the document holds it tight:
 * the writer then supplies the blank line that separates the block, and the tree and its reading
 * agree only once the item is spread.
 */
export interface HtmlClassification {
  readonly role: HtmlRole | "unknown";
  readonly needsSpread: boolean;
  readonly evidence?: HtmlCorrespondence;
}

interface Reading {
  readonly doc: ProseMirrorNode;
  readonly occurrences: readonly HtmlOccurrence[];
}

/** The containers whose markdown names no attributes of their own beyond `holderKey`'s; every
 *  other container is a typed block. */
const untypedContainers: Record<string, true> = {
  doc: true,
  blockquote: true,
  bullet_list: true,
  ordered_list: true,
  list_item: true,
  footnote_definition: true,
  table: true,
  table_header_row: true,
  table_row: true,
  table_cell: true,
  table_header: true,
};

/** The holders whose content is phrasing: an atom in one is a tag inside a line, whatever it
 *  reads as alone. */
const phrasingHolders: Record<string, true> = {
  heading: true,
  table_cell: true,
  table_header: true,
};

function holderKey(node: ProseMirrorNode): Record<string, unknown> {
  switch (node.type.name) {
    case "ordered_list":
      return { order: node.attrs.order };
    case "list_item":
      return { checked: node.attrs.checked ?? null };
    case "footnote_definition":
      return { label: node.attrs.label };
  }
  if (untypedContainers[node.type.name] === true) return {};
  return Object.fromEntries(Object.entries(node.attrs).filter(([, value]) => value != null));
}

/**
 * Whether two containers of one type are the same holder by the attributes that tell siblings
 * apart. A typed block's markdown carries its id and the attributes it writes; one it does not
 * write reads back at its default, which says nothing of the live block.
 */
function keysAgree(live: ProseMirrorNode, read: ProseMirrorNode): boolean {
  const liveKey = holderKey(live);
  const readKey = holderKey(read);
  if (untypedContainers[read.type.name] === true) {
    return JSON.stringify(liveKey) === JSON.stringify(readKey);
  }
  const defaults = read.type.spec.attrs ?? {};
  return (
    liveKey.blockId === readKey.blockId &&
    Object.entries(readKey).every(
      ([name, value]) =>
        JSON.stringify(value) === JSON.stringify(defaults[name]?.default) ||
        JSON.stringify(value) === JSON.stringify(liveKey[name])
    )
  );
}

function isEmptyParagraph(node: ProseMirrorNode): boolean {
  return node.type.name === "paragraph" && node.content.size === 0;
}

function holderOf(doc: ProseMirrorNode, paragraphPos: number): HtmlHolder {
  const $pos = doc.resolve(paragraphPos);
  const path: HtmlHolderEdge[] = [];
  for (let depth = 1; depth <= $pos.depth; depth++) {
    const parent = $pos.node(depth - 1);
    let index = 0;
    for (let sibling = 0; sibling < $pos.index(depth - 1); sibling++) {
      if (!isEmptyParagraph(parent.child(sibling))) index++;
    }
    const node = $pos.node(depth);
    path.push({ type: node.type.name, index, pos: $pos.before(depth), key: holderKey(node) });
  }
  return { path };
}

/**
 * Reads `source` as the live editor's parse does, with a collector in the unified file's data
 * that learns which `html` nodes `remarkHtmlBlockParagraphs` draws as blocks. The scratch state's
 * own `next` is wrapped, so each `html` node's atom is the one the state has just pushed, and the
 * atoms are found again by identity once the document is built.
 */
function readMarkdown(source: string, context: HtmlReadingContext): Reading {
  const flow = new Map<MdastNode, HtmlFlowSource | null>();
  const collect: HtmlFlowCollector = (tag, range) => {
    flow.set(tag, range);
  };
  const file = { value: source, data: { [htmlFlowCollectorKey]: collect } };
  const tree = context.remark.runSync(context.remark.parse(file), file);
  const state = new ParserState(context.schema);
  const emitted = new Map<ProseMirrorNode, MdastNode>();
  const next = state.next;
  state.next = (nodes = []) => {
    for (const node of Array.isArray(nodes) ? nodes : [nodes]) {
      next(node);
      if (node.type !== "html") continue;
      const atom = state.top()?.content.at(-1);
      if (atom?.type.name === "html") emitted.set(atom, node as MdastNode);
    }
    return state;
  };
  state.next(tree as MarkdownNode);
  const doc = state.toDoc();
  const occurrences: HtmlOccurrence[] = [];
  doc.descendants((node, pos) => {
    const tag = emitted.get(node);
    if (tag === undefined) return true;
    const paragraphPos = doc.resolve(pos).before();
    const start = tag.position?.start?.offset;
    const end = tag.position?.end?.offset;
    occurrences.push({
      atom: node,
      pos,
      paragraphPos,
      role: flow.has(tag) ? "flow" : "inline",
      holder: holderOf(doc, paragraphPos),
      source: flow.get(tag) ?? (start === undefined || end === undefined ? null : { start, end }),
    });
    return false;
  });
  return { doc, occurrences };
}

/** Every HTML atom `source` reads as in the live editor's engine, in document order, each with
 *  its role and holder there. */
export function readHtmlOccurrences(
  source: string,
  context: HtmlReadingContext
): readonly HtmlOccurrence[] {
  return readMarkdown(source, context).occurrences;
}

/**
 * Pairs `live`'s children with `read`'s in order, through child `last`: an empty live paragraph
 * pairs with an empty paragraph the reader made in its place or with nothing, and every other
 * child with a child of its own type. `used` is how many of `read`'s children were paired.
 */
function pairChildren(
  live: ProseMirrorNode,
  read: ProseMirrorNode,
  last = live.childCount - 1
): { readonly pairs: readonly (number | undefined)[]; readonly used: number } | undefined {
  const pairs: (number | undefined)[] = [];
  let used = 0;
  for (let index = 0; index <= last; index++) {
    const child = live.child(index);
    const other = read.maybeChild(used);
    if (isEmptyParagraph(child)) {
      pairs.push(other !== null && isEmptyParagraph(other) ? used++ : undefined);
      continue;
    }
    if (other === null || isEmptyParagraph(other) || other.type.name !== child.type.name) {
      return undefined;
    }
    pairs.push(used++);
  }
  return { pairs, used };
}

interface Alignment {
  /** The paragraph's position in the reading. */
  readonly paragraphPos: number;
  /** The paragraph's own list item, live and as read, where its parent is one. */
  readonly item?: { readonly live: ProseMirrorNode; readonly read: ProseMirrorNode };
  /** How many written blocks follow the paragraph in its parent, live and as read. */
  readonly following: { readonly live: number; readonly read: number };
}

function writtenAfter(parent: ProseMirrorNode, index: number): number {
  let count = 0;
  for (let sibling = index + 1; sibling < parent.childCount; sibling++) {
    if (!isEmptyParagraph(parent.child(sibling))) count++;
  }
  return count;
}

/**
 * The reading's counterpart of the live paragraph at `paragraphPos`, found by walking both trees
 * from the root in document order: at each depth the containers before the path pair one to one
 * by type, and the container on the path matches by type and by the attributes that tell its
 * siblings apart. So two equal-looking sibling holders never stand in for each other. What
 * follows the path is not paired: a block of HTML may have taken it in, which the caller judges.
 */
function alignPath(
  live: ProseMirrorNode,
  read: ProseMirrorNode,
  paragraphPos: number
): Alignment | undefined {
  const $pos = live.resolve(paragraphPos);
  let readParent = read;
  let readStart = 0;
  for (let depth = 0; depth <= $pos.depth; depth++) {
    const liveParent = $pos.node(depth);
    const liveIndex = $pos.index(depth);
    const readIndex = pairChildren(liveParent, readParent, liveIndex)?.pairs[liveIndex];
    if (readIndex === undefined) return undefined;
    const liveChild = liveParent.child(liveIndex);
    const readChild = readParent.child(readIndex);
    let readPos = readStart;
    for (let sibling = 0; sibling < readIndex; sibling++) {
      readPos += readParent.child(sibling).nodeSize;
    }
    if (depth === $pos.depth) {
      return {
        paragraphPos: readPos,
        item:
          liveParent.type.name === "list_item" ? { live: liveParent, read: readParent } : undefined,
        following: {
          live: writtenAfter(liveParent, liveIndex),
          read: writtenAfter(readParent, readIndex),
        },
      };
    }
    if (!keysAgree(liveChild, readChild)) return undefined;
    readParent = readChild;
    readStart = readPos + 1;
  }
  return undefined;
}

/** Whether the reading is the live document block for block: every container pairs, in order,
 *  with one of its type and keys, and every block with one of its type. */
function sameTree(live: ProseMirrorNode, read: ProseMirrorNode): boolean {
  if (live.type.name !== read.type.name) return false;
  if (live.isTextblock || live.isLeaf) return true;
  if (!keysAgree(live, read)) return false;
  const paired = pairChildren(live, read);
  if (paired === undefined || paired.used !== read.childCount) return false;
  return paired.pairs.every(
    (readIndex, index) =>
      readIndex === undefined || sameTree(live.child(index), read.child(readIndex))
  );
}

function replaceAt(
  doc: ProseMirrorNode,
  pos: number,
  replacement: ProseMirrorNode
): ProseMirrorNode {
  const $pos = doc.resolve(pos);
  let node = replacement;
  for (let depth = $pos.depth; depth >= 0; depth--) {
    const parent = $pos.node(depth);
    node = parent.copy(parent.content.replaceChild($pos.index(depth), node));
  }
  return node;
}

/**
 * Where the nonce goes in `value`: the end of its last line after the first that holds more than
 * whitespace. Letters and digits there add no line, open no block, and end none, since every
 * closing delimiter of an HTML block ends in `>`, a block of kind 6 or 7 ends at a blank line,
 * and the opener stands on the first line. Where only the first line holds anything (a raw block
 * left open, whose later lines are blank), the end of that line keeps its opener unless the line
 * ends at the tag's name; `firstLine` says the place may be unsound.
 */
function nonceOffset(value: string): { readonly offset: number; readonly firstLine: boolean } {
  const lines = [...value.matchAll(/[^\r\n]*(?:\r\n|\r|\n|$)/g)];
  for (let line = lines.length - 1; line >= 1; line--) {
    const match = lines[line];
    if (match === undefined || match[0].trim() === "") continue;
    const text = match[0].replace(/[\r\n]+$/, "");
    return { offset: match.index + text.length, firstLine: false };
  }
  return { offset: (lines[0]?.[0] ?? "").replace(/[\r\n]+$/, "").length, firstLine: true };
}

function freshNonce(markdown: string): string {
  for (;;) {
    const words = crypto.getRandomValues(new Uint32Array(3));
    const nonce = `n${Array.from(words, (word) => word.toString(36)).join("")}`;
    if (!markdown.includes(nonce)) return nonce;
  }
}

type Proof =
  | {
      readonly kind: "exact";
      readonly method: "nonce" | "tree";
      readonly alignment: Alignment;
    }
  | { readonly kind: "absorbed" | "none" };

/**
 * Writes `written` (the live document, or a scratch copy that differs from it only in its
 * candidate's item spacing) with a nonce in the candidate's value and reads it back. `exact`: the
 * live paragraph's counterpart holds a block of HTML whose value is the marked value, which
 * holds the nonce the writer wrote once and changed nothing else for. `absorbed`: that block
 * opens there with the whole marked value but goes on into blocks that follow the paragraph.
 * Where the nonce's place may be unsound, the unmarked reading proves the block only if it is the
 * live document block for block.
 */
function prove(
  context: HtmlReadingContext,
  live: ProseMirrorNode,
  written: ProseMirrorNode,
  paragraphPos: number,
  atom: ProseMirrorNode
): Proof {
  const value = String(atom.attrs.value);
  let plain: string;
  let marked: string;
  let markedValue: string;
  let firstLine: boolean;
  try {
    plain = context.serialize(written);
    const nonce = freshNonce(plain);
    const place = nonceOffset(value);
    firstLine = place.firstLine;
    markedValue = value.slice(0, place.offset) + nonce + value.slice(place.offset);
    const markedAtom = atom.type.create({ ...atom.attrs, value: markedValue }, null, atom.marks);
    marked = context.serialize(replaceAt(written, paragraphPos + 1, markedAtom));
    const at = marked.indexOf(nonce);
    if (at < 0 || marked.slice(0, at) + marked.slice(at + nonce.length) !== plain) {
      firstLine = true;
      marked = "";
    }
  } catch {
    return { kind: "none" };
  }
  let outcome: Proof = { kind: "none" };
  if (marked !== "") {
    const reading = readOrNothing(marked, context);
    const alignment = reading && alignPath(live, reading.doc, paragraphPos);
    const found =
      alignment && reading?.occurrences.find((o) => o.paragraphPos === alignment.paragraphPos);
    const read = found?.role === "flow" ? String(found.atom.attrs.value) : undefined;
    if (alignment !== undefined && read === markedValue) {
      return { kind: "exact", method: "nonce", alignment };
    }
    if (
      alignment !== undefined &&
      read?.startsWith(`${markedValue}\n`) === true &&
      alignment.following.read < alignment.following.live
    ) {
      outcome = { kind: "absorbed" };
    }
  }
  if (!firstLine) return outcome;
  const reading = readOrNothing(plain, context);
  if (reading === undefined || !sameTree(live, reading.doc)) return outcome;
  const alignment = alignPath(live, reading.doc, paragraphPos);
  const found =
    alignment && reading.occurrences.find((o) => o.paragraphPos === alignment.paragraphPos);
  return alignment !== undefined && found?.role === "flow" && found.atom.attrs.value === value
    ? { kind: "exact", method: "tree", alignment }
    : outcome;
}

/** A reading of Markdown the editor's own writer wrote, or nothing where the parse refuses it. */
function readOrNothing(markdown: string, context: HtmlReadingContext): Reading | undefined {
  try {
    return readMarkdown(markdown, context);
  } catch {
    return undefined;
  }
}

const UNKNOWN: HtmlClassification = { role: "unknown", needsSpread: false };
const INLINE: HtmlClassification = { role: "inline", needsSpread: false };

/** Classifications by immutable document, then by context, position, role and occurrence. */
const classified = new WeakMap<ProseMirrorNode, Map<string, HtmlClassification>>();
const identities = new WeakMap<object, number>();
let lastIdentity = 0;

function identity(object: object): number {
  let id = identities.get(object);
  if (id === undefined) {
    lastIdentity += 1;
    id = lastIdentity;
    identities.set(object, id);
  }
  return id;
}

/**
 * Classifies the HTML atom of the paragraph at `paragraphPos` (see `HtmlClassification`). Known
 * inline is never probed. Only a paragraph holding one atom whose value holds a line ending can
 * qualify: a one-line value is never read as a block here, and an atom in a heading or a table
 * cell is inline. Otherwise the document as the writer writes it must read back with that atom's
 * whole value as a block of HTML in the same holder.
 *
 * Where the paragraph is a child of a tight list item, a block of HTML may take in the blocks
 * after it, since nothing then separates them. A `flow` occurrence may then be read from a
 * scratch copy that spreads that one item. An `unknown` one may only where its own reading
 * already opens that block at the paragraph with its whole value and goes on solely into the
 * blocks after it: the separator then ends the block, and never makes a line open one.
 */
export function classifyHtmlOccurrence(
  doc: ProseMirrorNode,
  paragraphPos: number,
  evidence: HtmlEvidence
): HtmlClassification {
  if (evidence.role === "inline") return INLINE;
  if (paragraphPos < 0 || paragraphPos >= doc.content.size) return UNKNOWN;
  const block = doc.nodeAt(paragraphPos);
  const atom = block?.firstChild;
  if (block === null || block.childCount !== 1 || atom?.type.name !== "html") return UNKNOWN;
  const $pos = doc.resolve(paragraphPos);
  for (let depth = 1; depth <= $pos.depth; depth++) {
    if (phrasingHolders[$pos.node(depth).type.name] === true) return INLINE;
  }
  if (phrasingHolders[block.type.name] === true) return INLINE;
  const value = atom.attrs.value;
  if (block.type.name !== "paragraph" || typeof value !== "string" || !/[\r\n]/.test(value)) {
    return UNKNOWN;
  }
  const role = evidence.role;
  const key = `${identity(evidence.context)} ${paragraphPos} ${role}`;
  let byKey = classified.get(doc);
  if (byKey === undefined) {
    byKey = new Map();
    classified.set(doc, byKey);
  }
  const known = byKey.get(key);
  if (known !== undefined) return known;
  const result = classifyCandidate(evidence.context, doc, paragraphPos, atom, role);
  byKey.set(key, result);
  return result;
}

function classifyCandidate(
  context: HtmlReadingContext,
  doc: ProseMirrorNode,
  paragraphPos: number,
  atom: ProseMirrorNode,
  role: "flow" | "unknown"
): HtmlClassification {
  const proved = (proof: Proof & { kind: "exact" }): HtmlClassification => ({
    role: "flow",
    needsSpread:
      proof.alignment.item?.live.attrs.spread === false &&
      proof.alignment.item.read.attrs.spread === true,
    evidence: { method: proof.method, holder: holderOf(doc, paragraphPos) },
  });
  const unseparated = prove(context, doc, doc, paragraphPos, atom);
  if (unseparated.kind === "exact") return proved(unseparated);

  const $pos = doc.resolve(paragraphPos);
  const item = $pos.parent;
  const tight =
    item.type.name === "list_item" &&
    item.attrs.spread === false &&
    writtenAfter(item, $pos.index()) > 0;
  if (tight && (role === "flow" || unseparated.kind === "absorbed")) {
    const spread = item.type.create({ ...item.attrs, spread: true }, item.content, item.marks);
    const separated = prove(
      context,
      doc,
      replaceAt(doc, $pos.before(), spread),
      paragraphPos,
      atom
    );
    if (separated.kind === "exact") return proved(separated);
  }
  return UNKNOWN;
}
