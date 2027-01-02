import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { labelKey } from "../piece-reader.js";
import {
  attributeDrift,
  type Misread,
  misreads,
  readsAlike,
  withoutUnwrittenMarks,
} from "../read-back.js";
import type { Writing } from "../server-text.js";
import { schemaRefusal } from "./reader-refusals.js";
import { invalidOp, Lacking, type Run } from "./run.js";
import { changesBetween } from "./seats.js";
import { inGoQuotes, outsideSchema, typedBlockOf, typedContentRefusal } from "./shape.js";
import { DocumentWriter, eachBlock, footnotesOf, opensWithItsFrontmatter } from "./writing.js";

type Nodes = readonly ProseMirrorNode[];

const SPREAD: ReadonlySet<string> = new Set(["spread"]);

const NESTS: ReadonlySet<string> = new Set([
  "blockquote",
  "bullet_list",
  "footnote_definition",
  "list_item",
  "ordered_list",
]);

const NESTED_TOO_DEEP =
  / line [0-9]+ opens a (typed )?block inside [0-9]+ (?:typed )?blocks; (.*)$/s;

const HOLDS_OTHER_WORDS = /^an? [a-z ]+ reads back holding "/;

function nestingOf(node: ProseMirrorNode, typedOnly: boolean): number {
  const { type } = node;
  const own = typedBlockOf(type) !== undefined || (!typedOnly && NESTS.has(type.name)) ? 1 : 0;
  return own + Math.max(0, ...node.children.map((child) => nestingOf(child, typedOnly)));
}

function unreadableReason(doc: ProseMirrorNode, reason: string): string {
  const { message } = schemaRefusal(reason);
  const nested = NESTED_TOO_DEEP.exec(message);
  if (nested === null) return message;
  const [, typed = "", bound] = nested;
  return outsideSchema(
    `the result nests ${nestingOf(doc, typed !== "")} ${typed}blocks inside one another; ${bound}`
  ).message;
}

function readsAsItIs(block: ProseMirrorNode): boolean {
  let reads = true;
  eachBlock(block, (each) => {
    if (typedBlockOf(each.type)?.waits_on_person) reads &&= typedContentRefusal(each) === undefined;
  });
  return reads;
}

interface Compared {
  readonly written: ProseMirrorNode;
  readonly back: ProseMirrorNode;
}

function comparedIn({ schema }: Run, nodes: Nodes, writing: Writing): Compared | string {
  if (writing.kind === "refused") return writing.reason;
  if ("unreadable" in writing) return writing.unreadable;
  const documentOf = (blocks: Nodes) => schema.topNodeType.create(null, blocks);
  return {
    written: documentOf(nodes.map(withoutUnwrittenMarks)),
    back: documentOf(writing.read ?? []),
  };
}

function wholeRead(run: Run, doc: ProseMirrorNode): Compared | string {
  const nodes = doc.children.filter(readsAsItIs);
  return comparedIn(run, nodes, new DocumentWriter(run, doc).inPlaceOf(doc.children, 0)(nodes));
}

function keyOf({ block, differs }: Misread): string {
  return JSON.stringify([blockIdOf(block), differs]);
}

function newMisread(run: Run, before: ProseMirrorNode): string | undefined {
  const now = wholeRead(run, run.doc);
  if (typeof now !== "string" && readsAlike(now.written, now.back, SPREAD)) return undefined;
  const was = wholeRead(run, before);
  if (typeof was === "string") return undefined;
  if (typeof now === "string") return unreadableReason(run.doc, now);
  const drift = new Set([...SPREAD, ...attributeDrift(was.written, was.back)]);
  const known = new Set<string>();
  for (const stale of misreads(was.written, was.back, drift)) known.add(keyOf(stale));
  for (const found of misreads(now.written, now.back, drift)) {
    if (blockIdOf(found.block) !== null && known.has(keyOf(found))) continue;
    return HOLDS_OTHER_WORDS.test(found.reason) ? inGoQuotes(found.reason) : found.reason;
  }
  return undefined;
}

function changesReadAlike(run: Run, before: ProseMirrorNode): boolean {
  if (!opensWithItsFrontmatter(run.doc)) return false;
  const writer = new DocumentWriter(run, run.doc);
  return changesBetween(before.children, run.doc.children).every(({ nodes }) => {
    const sent = nodes.filter(readsAsItIs);
    if (sent.length === 0) return true;
    const at = run.doc.children.indexOf(nodes[0]);
    const pos = run.doc.children.slice(0, at).reduce((end, { nodeSize }) => end + nodeSize, 0);
    const compared = comparedIn(run, sent, writer.inPlaceOf(nodes, run.pathTo(pos)[0])(sent));
    return typeof compared !== "string" && readsAlike(compared.written, compared.back, SPREAD);
  });
}

export function refersAhead({ doc, labels }: Run, written: Nodes): boolean {
  if (labels.length === 0) return false;
  const referred = new Set<string>();
  const defined = new Set<string>();
  const noteIn = (node: ProseMirrorNode, type: string, labels: Set<string>) =>
    node.descendants(({ type: { name }, attrs }) => {
      if (name === type) labels.add(labelKey(attrs.label));
    });
  for (const block of written) noteIn(block, "footnote_reference", referred);
  if (referred.size === 0) return false;
  noteIn(doc, "footnote_definition", defined);
  return labels.some((label) => referred.has(labelKey(label)) && !defined.has(labelKey(label)));
}

function losesAFootnote(run: Run, before: ProseMirrorNode): boolean {
  const kept = new Set(footnotesOf(run, run.doc).map(labelKey));
  return footnotesOf(run, before).some((label) => !kept.has(labelKey(label)));
}

export function misreadSince(run: Run, before: ProseMirrorNode): string | undefined {
  if (!losesAFootnote(run, before) && changesReadAlike(run, before)) return undefined;
  if (!run.whole) throw new Lacking({ is: "document" });
  return newMisread(run, before);
}

export function refuseMisread(run: Run, before: ProseMirrorNode, field: string): void {
  const reason = misreadSince(run, before);
  if (reason === undefined) return;
  throw invalidOp(
    field,
    outsideSchema(`the markdown the document would be stored as reads back otherwise (${reason})`)
      .message
  );
}

export function readAtTheEnd(run: Run, field: string): void {
  run.deferred = () => refuseMisread(run, run.start, field);
}
