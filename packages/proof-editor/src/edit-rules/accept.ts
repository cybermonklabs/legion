import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { Transform } from "@milkdown/prose/transform";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { writtenChildren } from "../read-back.js";
import { type Broken, brokenBy, type ReadAlone, readAlone } from "./alone.js";
import { codePipeProblem } from "./cells.js";
import { notADocument, readFragment, repeatedId } from "./fragment.js";
import { type Joining, joined } from "./joining.js";
import { type Range, trimmed } from "./matches.js";
import type { AcceptChange } from "./messages.js";
import { opensTheDocument, readWords } from "./new-text.js";
import { joinsTwo, padTables } from "./padding.js";
import { type Placing, placeBlocks, rewrites } from "./placing.js";
import { quoted } from "./quoted.js";
import { misreadSince } from "./read-back.js";
import { removalRoot, removed } from "./removal.js";
import { blockNames, idRepeated, marked } from "./replace.js";
import { type EditRefused, invalidOp, type Rule, type Run } from "./run.js";
import { shapeRefusal, typedBlockOf } from "./shape.js";
import {
  covers,
  type MarkedSpan,
  marksKept,
  spansOver,
  type Textblock,
  textblocksIn,
  writtenAsItsText,
} from "./spans.js";

type Nodes = readonly ProseMirrorNode[];

const FIELD = "replace_with";
const SUGGESTION = "proofSuggestion";
const PAIRED_TEXT = 240;

interface Suggested extends Range {
  readonly first: Textblock;
  readonly last: Textblock;
  readonly places: readonly Textblock[];
  readonly words: string;
}

interface Written {
  readonly line?: Nodes;
  readonly blocks: Nodes;
  readonly ids: readonly string[];
}

interface Accepted {
  readonly next: ProseMirrorNode;
  readonly before: Nodes;
  readonly after: Nodes;
}

function endOf({ block, start }: Textblock): number {
  return start + block.content.size;
}

function refuseCutLink({ first, last, from, to, words }: Suggested): void {
  const isCut = (span: MarkedSpan) => !covers({ from, to }, span) && writtenAsItsText(span);
  const cutIn = (place: Textblock) => spansOver(place, { from, to }).find(isCut);
  const link = cutIn(first) ?? cutIn(last);
  if (link === undefined) return;
  const text = quoted(link.runs.map((run) => run.text).join(""));
  throw invalidOp(
    FIELD,
    `replace_with ${quoted(words)} replaces part of the link ${text}, which is written as its own text, so accepting it would leave a link that shows one address and goes to another; reject the suggestion, or reply asking for a suggestion over the whole link (${text})`
  );
}

function codeWritten({ first, last, to, words }: Suggested): string {
  const end = endOf(first);
  if (to > end && to !== endOf(last)) return words;
  const behind = first.block.textBetween(Math.min(to, end) - first.start, end - first.start);
  return /^\n*$/.test(behind) ? words.replace(/\n+$/, "") : words;
}

function readWith(run: Run, suggested: Suggested): Written {
  const { first, last, from, to, words } = suggested;
  if (first.block.type.name === "code_block") {
    const code = codeWritten(suggested);
    return { line: code === "" ? [] : [run.schema.text(code)], blocks: [], ids: [] };
  }
  const opensDocument = opensTheDocument(run, { start: first.start, from });
  const { line } = readWords(
    run,
    {
      markdown: words,
      place: opensDocument ? "opening" : "inside",
      footnotes: [],
      edges: { start: from === first.start, end: to === endOf(last) },
    },
    (refusal) => notADocument(undefined, refusal)
  );
  if (line !== undefined) return { line, blocks: [], ids: [] };
  return readFragment(run, words, { parent: undefined, opensDocument, footnotes: [] }, undefined);
}

function unplaced(placing: Exclude<Joining | Placing, { is: "placed" }>): EditRefused {
  switch (placing.is) {
    case "empties a typed block":
      return invalidOp(
        "anchor",
        "the suggestion runs into an ask or callout from the text before it, and replacing it would join the two and leave the ask or callout empty; suggest a change inside one of them"
      );
    case "no room":
      return invalidOp(
        FIELD,
        "no part of the document can hold it where the suggestion sits (a table cell's whole text, for one, can only be replaced by inline text)"
      );
    case "misshapen":
      return invalidOp(
        "anchor",
        `the suggestion runs across blocks that replacing it would join, which the document cannot hold together (${placing.refusal.message}); reject the suggestion, or suggest a change inside one block`
      );
  }
}

function isAPairOfBlocks(run: Run, { first, places, from, to }: Suggested): boolean {
  const reached = places.filter((place) => to > place.start && from < endOf(place) - 1);
  if (reached.length !== 2 || run.doc.resolve(first.start).depth !== 1) return false;
  const [one, other] = reached;
  const units = reached.reduce((sum, { block }) => sum + Math.max(block.content.size - 1, 0), 0);
  return units <= PAIRED_TEXT && from === one.start && to === endOf(other);
}

function withoutUnwrittenHalves(
  node: ProseMirrorNode,
  [first, last]: readonly [number, number] = [0, node.childCount - 1]
): ProseMirrorNode {
  if (node.isLeaf || node.isTextblock) return node;
  const written = new Set(writtenChildren(node));
  const children = node.children.flatMap((child, index) => {
    if (index < first || index > last) return [child];
    const stays = written.has(child) || blockIdOf(child) !== null;
    return stays ? [withoutUnwrittenHalves(child)] : [];
  });
  const isSame =
    children.length === node.childCount &&
    children.every((child, index) => child === node.child(index));
  return isSame ? node : node.copy(Fragment.fromArray(children));
}

function padded(
  run: Run,
  suggested: Suggested,
  { line }: Written,
  { next, shortened }: Extract<Joining, { is: "placed" }>
): Accepted {
  const first = run.doc.resolve(suggested.from).index(0);
  const last = run.doc.resolve(suggested.to).index(0);
  const lastIn = (doc: ProseMirrorNode) =>
    Math.max(first, last + doc.childCount - run.doc.childCount);
  const accepted = (doc: ProseMirrorNode) => {
    const settled =
      suggested.words === "" ? doc : withoutUnwrittenHalves(doc, [first, lastIn(doc)]);
    return {
      next: settled,
      before: run.doc.children.slice(first, last + 1),
      after: settled.children.slice(first, lastIn(settled) + 1),
    };
  };
  const joins = ["table", "table_row"].some((type) => joinsTwo(run.doc, suggested, type));
  if (joins || (line === undefined && !isAPairOfBlocks(run, suggested))) return accepted(next);
  const padding = padTables(run, next, [first, lastIn(next)], shortened);
  if (padding instanceof Transform) return accepted(padding.doc);
  throw invalidOp(
    FIELD,
    `padding the tables the suggestion cuts back to their width would pad past the limit (${padding.message}); reject the suggestion, or suggest a change inside one table row`
  );
}

function holderName({ type: { name } }: ProseMirrorNode): string {
  return name === "doc" ? "document" : name.replaceAll("_", " ");
}

function ancestorsOf(run: Run, { start }: Textblock): Nodes {
  const $start = run.doc.resolve(start);
  return Array.from({ length: $start.depth }, (_, above) => $start.node(-1 - above));
}

function isBlank(nodes: Nodes): boolean {
  return nodes.every((node) => node.isText && trimmed(node.text ?? "") === "");
}

function refuseReshapedCode(
  run: Run,
  { first, words }: Suggested,
  { after }: Accepted,
  reshaped: Broken | undefined
): void {
  if (reshaped === undefined) return;
  const { at, reason } = reshaped;
  const holder = ancestorsOf(run, first).find(({ type }) => typedBlockOf(type));
  const opening = `replace_with ${quoted(words)} changes how the`;
  if (at === 0 && holder !== undefined) {
    const name = holderName(holder);
    throw invalidOp(
      FIELD,
      `${opening} ${name} holding this code block reads back (${reason}); reject the suggestion, or reply asking for code the ${name} can hold`
    );
  }
  throw invalidOp(
    FIELD,
    `${opening} ${holderName(after[at])} reads back (${reason}); reject the suggestion, or reply asking for a change that stays inside the code block`
  );
}

function emptiedAdvice(run: Run, { block, start }: Textblock, parent: ProseMirrorNode): string {
  const holder = holderName(parent);
  if (parent.childCount === 1) {
    return `reject the suggestion, or delete the ${holder} in the document`;
  }
  const without = removed(run, removalRoot(run, start - 1));
  return blockIdOf(block) !== null && shapeRefusal(run.doc, without) === undefined
    ? `reject the suggestion, or delete the paragraph in the document, which leaves the rest of the ${holder}`
    : `reject the suggestion, since the rest of the ${holder} cannot be written without this paragraph`;
}

function brokenWords(
  run: Run,
  { first, from, words }: Suggested,
  { line, blocks }: Written,
  { next, reason }: { readonly next: ProseMirrorNode; readonly reason: string }
): string {
  const ancestors = ancestorsOf(run, first);
  const { parent: landed } = next.resolve(Math.min(from, next.content.size));
  const isEmptied = landed.isTextblock && isBlank(landed.children);
  if (line === undefined) {
    const holds = (each: ProseMirrorNode) => !typedBlockOf(each.type) || !rewrites(blocks, each);
    const holder = holderName(ancestors.find(holds) ?? run.doc);
    const [where, ask] =
      holder === "list item" && isEmptied
        ? ["at the start of this list item", "the block to follow text on the item's line"]
        : [`in this ${holder}`, `text the ${holder} can hold`];
    return `replace_with ${quoted(words)} writes ${blockNames(blocks)} ${where}, which the document cannot read back there (${reason}); reject the suggestion, or reply asking for ${ask}`;
  }
  if (isBlank(line) && (isEmptied || !landed.isTextblock)) {
    const holder = holderName(ancestors[0]);
    return `replace_with ${quoted(words)} empties the paragraph this ${holder} holds, and the ${holder} cannot be written with it empty; ${emptiedAdvice(run, first, ancestors[0])}`;
  }
  return `replace_with ${quoted(words)} leaves text the document reads back as another block where it lands (${reason}); reject the suggestion, or reply asking for the text inside a line`;
}

function refuseBroken(run: Run, suggested: Suggested, written: Written, accepted: Accepted): void {
  const { next, before, after } = accepted;
  const ancestors = ancestorsOf(run, suggested.first);
  const isCode = suggested.first.block.type.name === "code_block";
  const isInAnAsk = ancestors.some(({ type }) => typedBlockOf(type)?.waits_on_person);
  if (isInAnAsk && !isCode) return;
  const held = before.map((block) => readAlone(run, run.doc, block));
  const read = after.map((block) => readAlone(run, next, block));
  const broken = (judge: (each: ReadAlone) => string | undefined) => brokenBy(judge, held, read);
  const reshaped = broken((each) => each.reshaped);
  if (isCode) refuseReshapedCode(run, suggested, accepted, reshaped);
  if (isInAnAsk) return;
  const reason = (broken((each) => each.unreadable) ?? reshaped)?.reason;
  if (reason === undefined) return;
  throw invalidOp(FIELD, brokenWords(run, suggested, written, { next, reason }));
}

export const acceptSuggestion: Rule<AcceptChange> = (run, { at, mark, with: words = "" }) => {
  const [match] = run.rangesOf(at);
  const places = textblocksIn(run.doc, match);
  const [first, last = first] = [places[0], places.at(-1)];
  const suggested = { ...match, first, last, places, words };
  refuseCutLink(suggested);
  const written = readWith(run, suggested);
  const isOwn = ({ type, attrs }: ProseMirrorNode["marks"][number]) =>
    type.name === SUGGESTION && attrs.id === mark;
  const { anchors, written: spans } = marksKept(
    places,
    match,
    [],
    (each) => mark === undefined || each.marks.some(isOwn)
  );
  const marks = { anchors: anchors.filter((each) => !isOwn(each)), written: spans };
  const placing =
    written.line === undefined
      ? placeBlocks(run, match, match, written.blocks)
      : joined(run, run.doc, match, marked(written.line, marks));
  if (placing.is !== "placed") throw unplaced(placing);
  const accepted = padded(run, suggested, written, placing);
  const { next, before, after } = accepted;
  const pipes = codePipeProblem(before, after, { opening: FIELD, value: words });
  if (pipes !== undefined) {
    throw invalidOp(
      FIELD,
      `${pipes}; reject the suggestion, or reply asking for text the cell can hold`
    );
  }
  refuseBroken(run, suggested, written, accepted);
  const repeated = idRepeated(run, next, written.ids);
  if (repeated !== undefined) {
    throw notADocument(undefined, { wraps: "outside Proof schema", message: repeatedId(repeated) });
  }
  const step = run.step(next);
  run.deferred = () => {
    const misread = misreadSince(run, run.start);
    if (misread === undefined) return;
    throw invalidOp(
      FIELD,
      `replace_with ${quoted(words)} leaves blocks the document reads back otherwise (${misread}); reject the suggestion`
    );
  };
  return step;
};
