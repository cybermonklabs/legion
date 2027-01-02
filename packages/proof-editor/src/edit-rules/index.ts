import type { ServerText } from "../server-text.js";
import type { AgentChange, Change, EditAnswer, EditRequest, Step } from "./messages.js";
import { deleteChange } from "./delete.js";
import { quoted } from "./quoted.js";
import { findBlocks } from "./quotes.js";
import { retypeBlock } from "./retype.js";
import { EditRefused, invalidOp, Lacking, NoRuleYet, type Rule, Run } from "./run.js";
import { settle } from "./settle.js";
import { deleteColumn, deleteRow } from "./tables.js";

const RULES: Readonly<Record<string, Rule<AgentChange>>> = {
  delete: deleteChange,
  delete_column: deleteColumn,
  delete_row: deleteRow,
  retype: retypeBlock,
};

const WITHOUT_A_RULE = new Set([
  "accept",
  "insert",
  "move",
  "reject",
  "replace",
]);

function refuseInto({ op, after, before, into }: AgentChange): void {
  if (!into) return;
  if (op !== "insert") {
    throw invalidOp(
      "into",
      "into is an insert's alone: it names the block the insert's markdown goes inside"
    );
  }
  if (after || before) {
    throw invalidOp(
      "into",
      "an insert names exactly one of after, before and into: into writes inside a block, after and before beside one"
    );
  }
  if (!/^block:./s.test(into)) {
    throw invalidOp(
      "into",
      `${quoted(into)} names no block: into takes "block:<id>" alone, the block the markdown goes inside; a quote, a heading: anchor, start and end name places beside blocks, which after and before take`
    );
  }
}

function applied(run: Run, change: Change): Step {
  if (change.op === "accept" || change.op === "reject") throw new NoRuleYet(change.op);
  refuseInto(change);
  if (Object.hasOwn(RULES, change.op)) return RULES[change.op](run, change);
  if (WITHOUT_A_RULE.has(change.op)) throw new NoRuleYet(change.op);
  throw invalidOp("op");
}

function answered(run: Run): EditAnswer {
  const steps: Step[] = [];
  try {
    for (const change of run.request.changes) {
      run.begin();
      steps.push(applied(run, change));
    }
    return { is: "settled", steps, settled: settle(run) };
  } catch (error) {
    if (!(error instanceof EditRefused)) throw error;
    const { guard } = run;
    const read = run.read?.map((node) => node.toJSON());
    const refused = { change: steps.length, guard, ...(read && { read }), refusal: error.refusal };
    return { is: "refused", steps, refused };
  }
}

export function createEditRules(text: ServerText): (request: EditRequest) => EditAnswer {
  return (request) => {
    try {
      const run = new Run(text, request);
      if (request.op === "find blocks") {
        return { is: "found", blocks: findBlocks(run, request.changes) };
      }
      const answer = answered(run);
      const count = run.idsLacking;
      return count === undefined ? answer : { is: "missing", needs: [{ is: "fresh ids", count }] };
    } catch (error) {
      if (error instanceof Lacking) return { is: "missing", needs: error.needs };
      throw error;
    }
  };
}
