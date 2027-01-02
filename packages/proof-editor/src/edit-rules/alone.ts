import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { isEmptyParagraph, reshaping, withoutUnwrittenMarks } from "../read-back.js";
import { refusedIn } from "./fragment.js";
import { readerRefusal, schemaRefusal } from "./reader-refusals.js";
import type { Run } from "./run.js";
import { DocumentWriter, footnotesOf } from "./writing.js";

export interface ReadAlone {
  readonly unreadable?: string;
  readonly pads?: boolean;
  readonly reshaped?: string;
}

type Judge = (read: ReadAlone) => string | undefined;

export function readAlone(run: Run, doc: ProseMirrorNode, block: ProseMirrorNode): ReadAlone {
  if (isEmptyParagraph(block)) return {};
  const writing = new DocumentWriter(run, doc).alone(block);
  if (writing.kind === "refused") {
    const unreadable = schemaRefusal(writing.reason).message;
    return { unreadable, reshaped: unreadable };
  }
  if ("unreadable" in writing) {
    const { markdown } = writing;
    const piece = { markdown, place: "inside", footnotes: footnotesOf(run, doc) } as const;
    const refused = refusedIn(run.text.readPieces([{ ...piece, source: "stored" }])[0]);
    const cause = refused ? readerRefusal(run, piece, refused) : schemaRefusal(writing.unreadable);
    const unreadable = cause.message;
    return { unreadable, pads: refused?.kind === "cells", reshaped: unreadable };
  }
  const { schema } = run;
  const lead = schema.nodes.paragraph.create(null, schema.text("Before."));
  const among = (blocks: readonly ProseMirrorNode[]) =>
    schema.topNodeType.create(null, [lead, ...blocks]);
  const reshaped = reshaping(among([withoutUnwrittenMarks(block)]), among(writing.read ?? [block]));
  return { ...(reshaped !== undefined && { reshaped }) };
}

export interface Broken {
  readonly at: number;
  readonly reason: string;
}

export function brokenBy(
  judge: Judge,
  before: readonly ReadAlone[],
  after: readonly ReadAlone[]
): Broken | undefined {
  const brokenIn = (blocks: readonly ReadAlone[]) => {
    const at = blocks.findIndex((read) => judge(read) !== undefined);
    return at === -1 ? undefined : { at, reason: judge(blocks[at]) as string };
  };
  const held = brokenIn(before);
  if (held === undefined) return brokenIn(after);
  return before[held.at].pads ? { at: 0, reason: held.reason } : undefined;
}
