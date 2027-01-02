import { Mapping, Transform } from "@milkdown/prose/transform";
import { joined } from "./joining.js";
import type { Cause, RejectChange } from "./messages.js";
import { joinsTwo, padTables } from "./padding.js";
import { type EditRefused, invalidOp, type Rule } from "./run.js";
import { outsideSchema } from "./shape.js";

const ADVICE = "accept the suggestion, or remove the text by editing the document";

function refused(problem: string): EditRefused {
  return invalidOp("anchor", `${problem}; ${ADVICE}`);
}

function misshapen({ message }: Cause): EditRefused {
  return refused(`removing the insert would leave a shape the document cannot hold (${message})`);
}

export const rejectInsertion: Rule<RejectChange> = (run, { at }) => {
  const padded = new Mapping();
  let { doc } = run;
  for (const span of [...run.rangesOf(at)].reverse()) {
    const cut = { from: padded.map(span.from), to: padded.map(span.to) };
    if (joinsTwo(doc, cut, "table")) {
      throw refused(
        "the insert runs from one table into the next, and removing it would join the two tables"
      );
    }
    const left = joined(run, doc, cut);
    if (left.is === "misshapen") throw misshapen(left.refusal);
    if (left.is === "no room") throw misshapen(outsideSchema("replacement does not fit document"));
    if (left.is === "empties a typed block") {
      throw refused(
        "the insert runs into an ask or callout from the text before it, and removing it would join the two and leave the ask or callout empty"
      );
    }
    const first = doc.resolve(cut.from).index(0);
    const last = doc.resolve(cut.to).index(0) + left.next.childCount - doc.childCount;
    const padding = padTables(run, left.next, [first, Math.max(first, last)], left.shortened);
    if (!(padding instanceof Transform)) throw misshapen(padding);
    padded.appendMapping(padding.mapping);
    doc = padding.doc;
  }
  return run.step(doc);
};
