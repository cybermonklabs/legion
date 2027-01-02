import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { Mapping, Transform } from "@milkdown/prose/transform";
import { withoutText } from "./joining.js";
import type { Cause, RejectChange } from "./messages.js";
import { padTables } from "./padding.js";
import { type EditRefused, invalidOp, type Rule } from "./run.js";

const ADVICE = "accept the suggestion, or remove the text by editing the document";

function refused(problem: string): EditRefused {
  return invalidOp("anchor", `${problem}; ${ADVICE}`);
}

function misshapen({ message }: Cause): EditRefused {
  return refused(
    `removing the insert would leave a shape the document cannot hold (${message})`
  );
}

function tableAround(doc: ProseMirrorNode, pos: number): number | undefined {
  const $pos = doc.resolve(pos);
  for (let depth = $pos.depth; depth > 0; depth--) {
    if ($pos.node(depth).type.name === "table") return $pos.before(depth);
  }
  return undefined;
}

export const rejectInsertion: Rule<RejectChange> = (run, { at }) => {
  const padded = new Mapping();
  let { doc } = run;
  for (const span of [...run.rangesOf(at)].reverse()) {
    const [from, to] = [padded.map(span.from), padded.map(span.to)];
    const [table, another] = [tableAround(doc, from), tableAround(doc, to)];
    if (table !== undefined && another !== undefined && table !== another) {
      throw refused(
        "the insert runs from one table into the next, and removing it would join the two tables"
      );
    }
    const cut = withoutText(doc, from, to);
    if (cut.is === "misshapen") throw misshapen(cut.refusal);
    if (cut.is === "empties a typed block") {
      throw refused(
        "the insert runs into an ask or callout from the text before it, and removing it would join the two and leave the ask or callout empty"
      );
    }
    const first = doc.resolve(from).index(0);
    const last = doc.resolve(to).index(0) + cut.doc.childCount - doc.childCount;
    const padding = padTables(run, cut.doc, [first, Math.max(first, last)], cut.shortened);
    if (!(padding instanceof Transform)) throw misshapen(padding);
    padded.appendMapping(padding.mapping);
    doc = padding.doc;
  }
  return run.step(doc);
};
