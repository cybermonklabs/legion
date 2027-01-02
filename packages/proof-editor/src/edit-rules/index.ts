import { lineFeedText } from "../line-feeds.js";
import type { ServerText } from "../server-text.js";
import { deleteChange } from "./delete.js";
import { insertBlocks } from "./insert.js";
import type {
  AgentChange,
  Change,
  EditAnswer,
  EditRequest,
  RefusedAnswer,
  SettledAnswer,
  Step,
} from "./messages.js";
import { moveBlock } from "./move.js";
import { quoted } from "./quoted.js";
import { findBlocks } from "./quotes.js";
import { refuseMisread } from "./read-back.js";
import { replaceText } from "./replace.js";
import { retypeBlock } from "./retype.js";
import { EditRefused, invalidOp, Lacking, NoRuleYet, type Rule, Run } from "./run.js";
import { readSentTexts } from "./sent-texts.js";
import { settle } from "./settle.js";
import { rejectInsertion } from "./suggestion.js";
import { deleteColumn, deleteRow } from "./tables.js";

const RULES: Readonly<Record<string, Rule<AgentChange>>> = {
  delete: deleteChange,
  delete_column: deleteColumn,
  delete_row: deleteRow,
  insert: insertBlocks,
  move: moveBlock,
  replace: replaceText,
  retype: retypeBlock,
};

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
  if ("at" in change) {
    if (change.op === "reject") return rejectInsertion(run, change);
    throw new NoRuleYet(change.op);
  }
  refuseInto(change);
  if (Object.hasOwn(RULES, change.op)) return RULES[change.op](run, change);
  throw invalidOp("op");
}

function answeredOnce(run: Run): SettledAnswer | RefusedAnswer {
  const steps: Step[] = [];
  let deferred: { readonly change: number; readonly field: string } | undefined;
  try {
    readSentTexts(run);
    for (const change of run.request.changes) {
      run.begin();
      steps.push(applied(run, change));
      if (run.deferred !== undefined) {
        deferred ??= { change: steps.length - 1, field: run.deferred };
      }
    }
  } catch (error) {
    if (!(error instanceof EditRefused)) throw error;
    const { guard } = run;
    const read = run.read?.map((node) => node.toJSON());
    const refused = { change: steps.length, guard, ...(read && { read }), refusal: error.refusal };
    return { is: "refused", steps, refused };
  }
  if (deferred !== undefined) {
    try {
      refuseMisread(run, run.start, { field: deferred.field, inAnItem: true });
    } catch (error) {
      if (!(error instanceof EditRefused)) throw error;
      return { is: "refused", steps, refused: { change: deferred.change, refusal: error.refusal } };
    }
  }
  return { is: "settled", steps, settled: settle(run) };
}

function answered(text: ServerText, request: EditRequest): EditAnswer {
  let count = 0;
  const answerTo = (changes: readonly Change[]) => {
    const run = new Run(text, { ...request, changes: changes as EditRequest["changes"] });
    const answer = answeredOnce(run);
    count = Math.max(count, run.idsLacking ?? 0);
    return answer;
  };
  let answer = answerTo(request.changes);
  if (answer.is === "refused" && answer.refused.refusal.kind === "insert does not fit") {
    const { change: at, refusal } = answer.refused;
    const { field, holder, reading, outer, standsInside } = refusal;
    const beside = (side: string, id: string | undefined) => {
      if (!id) return undefined;
      const placed = { after: "", before: "", [side]: `block:${id}` };
      return answerTo(
        request.changes.map((change, index) => (index === at ? { ...change, ...placed } : change))
      );
    };
    const ahead = beside("before", reading?.id);
    const outside = beside(
      field,
      reading === undefined && outer !== undefined
        ? outer.id
        : standsInside === undefined
          ? holder.id
          : undefined
    );
    const placed = { ...refusal, ...(ahead && { ahead }), ...(outside && { outside }) };
    answer = { ...answer, refused: { ...answer.refused, refusal: placed } };
  }
  return count === 0 ? answer : { is: "missing", needs: [{ is: "fresh ids", count }] };
}

function withLineFeeds(change: Change): Change {
  if (change.op === "accept" || change.op === "reject") return change;
  const { markdown, with: words } = change as AgentChange;
  return {
    ...change,
    ...(markdown && { markdown: lineFeedText(markdown).text }),
    ...(words && { with: lineFeedText(words).text }),
  };
}

export function createEditRules(text: ServerText): (request: EditRequest) => EditAnswer {
  return (sent) => {
    const changes = sent.changes.map(withLineFeeds) as unknown as EditRequest["changes"];
    const request = { ...sent, changes };
    try {
      if (request.op === "edit document") return answered(text, request);
      return { is: "found", blocks: findBlocks(new Run(text, request), changes) };
    } catch (error) {
      if (error instanceof Lacking) return { is: "missing", needs: error.needs };
      throw error;
    }
  };
}
