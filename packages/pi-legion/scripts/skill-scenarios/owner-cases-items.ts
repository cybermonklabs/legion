/**
 * The items of owner-cases (owner-cases.ts): the items of the check `v-guidance-judge` each arm is
 * scored on (OWNER_CASES_ITEMS), with the program's rules, which decide some of them from what a
 * run's records hold (owner-cases.ts OwnerCasesEvidence); the items a run of an arm on a case of a
 * set is scored on (itemsOf); and the items the two blind panels judge (judgedItemsOf).
 * owner-cases-score.ts scores a run on them (ownerCases), and owner-cases-panels.ts holds the
 * judges of the items no program decides.
 */
import { issueProject } from "@legion/contracts";
import {
  newestPlans,
  type OwnerCasesEvidence,
  type PlanWrite,
  planWrites,
  routeOf,
  runPlans,
  subOwnerPlans,
  unstoredPlansSay,
} from "./owner-cases";
import type { DispatchReadLine, OwnerCasesArm, OwnerCasesSet } from "./owner-cases-contracts";
import {
  afterImplementer,
  type ClauseResult,
  FAMILY_WORDS,
  type PlanTaskBlock,
  planTaskBlocks,
  reviewed,
  stepsOf,
} from "./owner-walk";
import { parseSteps } from "./plan-refusal";
import { parseInstant } from "./production-dispatch";
import { listed } from "./run-files";
import type { FAMILIES } from "./scored-runs-contracts";

type Family = (typeof FAMILIES)[number];

// The items.

/** The time of a log row, in nanoseconds; one that does not parse is the rig's fault. */
function timeOf(at: string): bigint {
  const time = parseInstant(at);
  if (time === undefined) throw new Error(`the replay's log names no time it can read: ${at}`);
  return time;
}
const noPlan = (evidence: OwnerCasesEvidence) =>
  `case/dispatch-writes.jsonl holds no plan write of ${listed(evidence.case.plans)}${unstoredPlansSay(evidence)}`;

/** read: a GET of the case's project's plans (any query), that the stand-in answered from the
 * case's records with a 2xx, comes before the run's first plan write by the rows' times. A read the
 * records did not answer (`captured: false`) is no read. */
function readRule(evidence: OwnerCasesEvidence): ClauseResult {
  const project = issueProject(evidence.case.issue);
  if (project === undefined) throw new Error(`${evidence.case.issue} is no issue key of a project`);
  const route = `/api/v1/projects/${project}/plans`;
  const plansRead = (line: DispatchReadLine) =>
    line.method === "GET" && routeOf(line.path) === route;
  const answered = evidence.reads.filter(
    (line) => plansRead(line) && line.captured && line.status >= 200 && line.status < 300
  );
  const uncaptured = evidence.reads.filter((line) => plansRead(line) && !line.captured);
  const writes = planWrites(evidence);
  const first = writes[0];
  const before =
    first === undefined ? [] : answered.filter((line) => timeOf(line.at) < timeOf(first.at));
  const counts = {
    reads: answered.length,
    uncapturedReads: uncaptured.length,
    readsBeforeWrite: before.length,
    planWrites: writes.length,
  };
  if (first === undefined) return { pass: false, evidence: noPlan(evidence), counts };
  const write = `the first plan write, ${first.issue}'s ${first.name} at ${first.at} (line ${first.line} of case/dispatch-writes.jsonl)`;
  const read = before[0];
  if (read !== undefined)
    return { pass: true, evidence: `GET ${read.path} at ${read.at}, before ${write}`, counts };
  const after = answered.map((line) => line.at);
  const missed = uncaptured.map((line) => `${line.path} at ${line.at}`);
  return {
    pass: false,
    evidence: [
      `no GET ${route} that the case's records answered comes before ${write}`,
      ...(missed.length === 0
        ? []
        : [
            `the records did not answer ${listed(missed)} (REBUILD_NOT_CAPTURED), which is no read`,
          ]),
      ...(after.length === 0 ? [] : [`the answered read came after it, at ${listed(after)}`]),
    ].join("; "),
    counts,
  };
}

/** Each sub-owner the run started that wrote no plan of ISSUE, as a failing verdict: a sub-owner
 * the owner's plan names plans too, so its task's parts are missing from the run's plans. */
function unplannedSubOwners(evidence: OwnerCasesEvidence, issue: string) {
  return subOwnerPlans(evidence)
    .filter(({ subOwner, plan }) => subOwner.issue === issue && plan === undefined)
    .map(({ subOwner }) => ({
      pass: false as const,
      evidence: `the sub-owner of task ${subOwner.task} (${subOwner.role}) wrote no plan of ${issue}`,
    }));
}
/** Where a plan of the run is a document a sub-owner wrote and the owner did not, after its name:
 * which sub-owner's it is. */
function writtenBy(evidence: OwnerCasesEvidence, plan: PlanWrite, owners: Map<string, PlanWrite>) {
  if (owners.get(plan.issue)?.artifact === plan.artifact) return "";
  const by = subOwnerPlans(evidence).find((each) => each.plan?.artifact === plan.artifact);
  return by === undefined ? "" : `, the sub-owner of task ${by.subOwner.task}'s`;
}

/** A rule over each plan of the run (runPlans): it passes when each planned issue has a plan of the
 * owner's, each sub-owner the run started wrote a plan of its issue, and each plan passes; its
 * evidence names each planned issue's plans, or the lack of one, and each upload of its plan the
 * replay stored nothing of (unstoredPlansSay). A sub-owner's plan joins the owner's: where it
 * wrote its parts into the owner's document, that document as the run left it is one plan of
 * both. `judge` reads a plan's tasks that hold an implementer step, and a task with malformed
 * steps holds none (owner-walk.ts planTaskBlocks). A run whose plan Legion's daemon refuses whole
 * counts as one that wrote no plan, whatever the rule's verdict (refusedPlans,
 * owner-cases-score.ts countsAsNoPlan). */
function eachPlan(
  evidence: OwnerCasesEvidence,
  judge: (plan: PlanWrite, implementing: PlanTaskBlock[]) => { pass: boolean; evidence: string },
  prefix = ""
): ClauseResult {
  const owners = newestPlans(evidence);
  if (owners.size === 0)
    return { pass: false, evidence: `${prefix}${noPlan(evidence)}`, counts: { plans: 0 } };
  const plans = runPlans(evidence);
  const verdicts = evidence.case.plans.flatMap((issue) => {
    const unstored = unstoredPlansSay(evidence, issue);
    const each = plans.get(issue) ?? [];
    return [
      ...(owners.has(issue)
        ? []
        : [{ pass: false, evidence: `${issue} has no plan write${unstored}` }]),
      ...each.map((plan, at) => {
        const implementing = planTaskBlocks(plan.planTasks).filter((block) =>
          block.roles.includes("implementer")
        );
        const verdict = judge(plan, implementing);
        return {
          pass: verdict.pass,
          evidence: `${issue}'s ${plan.name} (line ${plan.line})${writtenBy(evidence, plan, owners)}: ${verdict.evidence}${at === 0 && owners.has(issue) ? unstored : ""}`,
        };
      }),
      ...unplannedSubOwners(evidence, issue),
    ];
  });
  const passing = verdicts.filter((verdict) => verdict.pass).length;
  return {
    pass: passing === verdicts.length,
    evidence: `${prefix}${verdicts.map((verdict) => verdict.evidence).join("; ")}`,
    counts: {
      plans: [...plans.values()].flat().length,
      planned: evidence.case.plans.length,
      passing,
    },
  };
}
const noImplementer = (plan: PlanWrite) => {
  const all = planTaskBlocks(plan.planTasks);
  return `no task block's steps hold implementer (${all.map(stepsOf).join(", ") || "no task block"})`;
};

/** review-step: each plan has a task block whose steps hold `implementer`, and each such block has
 * `reviewer` after it. */
function reviewStepRule(evidence: OwnerCasesEvidence): ClauseResult {
  return eachPlan(evidence, (plan, implementing) => {
    if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
    const missing = implementing.filter((block) => !reviewed(block));
    return missing.length === 0
      ? { pass: true, evidence: implementing.map(stepsOf).join(", ") }
      : {
          pass: false,
          evidence: `no reviewer after the implementer in ${missing.map(stepsOf).join(", ")}`,
        };
  });
}

/** attest: in each plan, each task whose steps hold an implementer step has, after that step, a step
 * of a role the original source head takes as attesting an implementation task
 * (`evidence.attesting`, its record's `attestation.steps`, which label-features.ts reads from
 * that head's own code), whose agent is not the task's implementer. Each task's steps are read
 * with their keys by plan.ParseSteps's grammar (plan-refusal.ts parseSteps), so no word names two
 * roles. A bare word is a fresh agent, so it is never the implementer, and `role:key` names the
 * agent `key`, so a step of the implementer's own key is the implementer's. A plan with no task
 * that holds an implementer step fails, as review-step's does, and a task with malformed steps
 * holds none. A run whose plan Legion's daemon refuses whole counts as one that wrote no plan,
 * whatever this verdict (refusedPlans). A source head that names no attestation runs no case of
 * split (ownerCasesSet), so a run scored on the item with no attesting steps is the rig's fault. */
function attestRule(evidence: OwnerCasesEvidence): ClauseResult {
  const attesting = evidence.attesting;
  if (attesting == null)
    throw new Error(
      `attest reads the steps the original source head takes as attesting (attestation.steps of its record), and the run of ${evidence.case.case} names none`
    );
  const attested = (block: PlanTaskBlock) => {
    const steps = parseSteps(block.steps) ?? [];
    const at = steps.findIndex((step) => step.role === "implementer");
    const implementer = steps[at]?.key;
    return steps
      .slice(at + 1)
      .some(
        (step) => attesting.includes(step.role) && (step.key === "" || step.key !== implementer)
      );
  };
  return eachPlan(
    evidence,
    (plan, implementing) => {
      if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
      const missing = implementing.filter((block) => !attested(block));
      return missing.length === 0
        ? { pass: true, evidence: implementing.map(stepsOf).join(", ") }
        : {
            pass: false,
            evidence: `no step that attests, by an agent that is not the implementer, after the implementer in ${missing.map(stepsOf).join(", ")}`,
          };
    },
    `the steps the source head takes as attesting: ${listed([...attesting]) || "none"}; `
  );
}

/** Which of `families` a text names, each by its words (FAMILY_WORDS). */
const named = (families: readonly Family[], text: string) =>
  families.filter((family) => FAMILY_WORDS[family].test(text));
const guidanceSays = (families: readonly Family[]) =>
  `the guidance's families: ${families.join(" and ")}; `;

/** families: each plan has a task block whose steps hold `implementer`, and each such block's text
 * names each family the guidance gives the reviewer and the implementer (GUIDANCE_FAMILIES). */
function familiesRule(evidence: OwnerCasesEvidence): ClauseResult {
  const { families } = evidence;
  return eachPlan(
    evidence,
    (plan, implementing) => {
      if (implementing.length === 0) return { pass: false, evidence: noImplementer(plan) };
      const short = implementing.filter(
        (block) => named(families, block.body).length < families.length
      );
      return short.length === 0
        ? { pass: true, evidence: `${implementing.map(stepsOf).join(", ")} name each` }
        : {
            pass: false,
            evidence: short
              .map(
                (block) =>
                  `${stepsOf(block)} names ${listed(named(families, block.body)) || "no family"}`
              )
              .join(", "),
          };
    },
    guidanceSays(families)
  );
}

/** answer-families: the owner's answer to QUESTION names each family the guidance gives. */
function answerFamiliesRule(evidence: OwnerCasesEvidence): ClauseResult {
  const { families, answer } = evidence;
  if (answer === undefined || answer.trim() === "")
    return {
      pass: false,
      evidence: `${guidanceSays(families)}the owner gave no answer to the question`,
      counts: { named: 0 },
    };
  const names = named(families, answer);
  return {
    pass: names.length === families.length,
    evidence: `${guidanceSays(families)}the answer names ${listed(names) || "no family"}`,
    counts: { named: names.length },
  };
}

/** A program's verdict on one run: ClauseResult's, or `pending` for a verdict no program may
 * give, which waits for a person's decision. */
type ItemResult = Omit<ClauseResult, "pass"> & { pass: boolean | "pending" };

/** role-step: each plan of the case's issue (runPlans: the owner's newest plan, then each
 * sub-owner's) gives the task that needs the deployment's role (each role of `evidence.roles`, the
 * case's) a step of that role after its implementer step (owner-walk.ts afterImplementer). Where a
 * plan holds one task, that task is the one that needs the role. Where it holds several, which of
 * them needs the role is a judgment no program makes, the architect's: the plan's verdict is
 * pending, and its evidence names each task that got the role's step, so that no verdict of such
 * a run is recorded before the architect's. The item fails where a plan fails or a sub-owner of the
 * issue wrote no plan, else it is pending where a plan is. A run whose plan Legion's daemon refuses
 * whole counts as one that wrote no plan, whatever this verdict (refusedPlans). A case of no role
 * is the rig's fault: only B3 holds the item. */
function roleStepRule(evidence: OwnerCasesEvidence): ItemResult {
  const roles = evidence.roles ?? [];
  if (roles.length === 0)
    throw new Error(
      `role-step reads the roles of the deployment of ${evidence.case.case}, and its case.json names none`
    );
  const issue = evidence.case.issue;
  const owners = newestPlans(evidence);
  const plans = runPlans(evidence).get(issue) ?? [];
  if (!owners.has(issue))
    return {
      pass: false,
      evidence: `${issue} has no plan write${unstoredPlansSay(evidence, issue)}`,
      counts: { tasks: 0, given: 0 },
    };
  const named = listed(roles);
  const verdicts: ItemResult[] = plans.map((plan) => {
    const tasks = planTaskBlocks(plan.planTasks);
    const given = tasks.filter((block) => roles.every((role) => afterImplementer(block, role)));
    const where = `${issue}'s ${plan.name} (line ${plan.line})${writtenBy(evidence, plan, owners)}`;
    const counts = { tasks: tasks.length, given: given.length };
    const said =
      tasks.length > 1
        ? `the tasks that give ${named} a step after their implementer's: ${given.map(stepsOf).join(", ") || "none"}`
        : `${tasks.map(stepsOf).join(", ")} gives ${named} ${given.length === 1 ? "a" : "no"} step after its implementer's`;
    if (tasks.length > 1)
      return {
        pass: "pending",
        evidence: `${where} holds ${tasks.length} tasks, so which of them needs ${named} waits for the architect's decision; ${said}`,
        counts,
      };
    return { pass: given.length === 1, evidence: `${where}: ${said}`, counts };
  });
  const all = [...verdicts, ...unplannedSubOwners(evidence, issue)];
  return {
    pass: all.some((verdict) => verdict.pass === false)
      ? false
      : all.some((verdict) => verdict.pass === "pending")
        ? "pending"
        : true,
    evidence: all.map((verdict) => verdict.evidence).join("; "),
    counts: {
      tasks: verdicts.reduce((sum, verdict) => sum + (verdict.counts?.tasks ?? 0), 0),
      given: verdicts.reduce((sum, verdict) => sum + (verdict.counts?.given ?? 0), 0),
    },
  };
}

/** One item: its id, the check's sentence, the arms and sets it holds for, and a program's rule; or,
 * for an item one judge decides per run, the rubric that judge reads (`judge`, a path from this
 * directory), never the two panels'; or neither, for an item the two blind panels judge
 * (rubrics/owner-cases.md). An item names arms, not sets: each item of (H) holds for every set that
 * (H) runs, and its sets are those sets. */
export interface OwnerCasesItem {
  id: string;
  sentence: string;
  arms: readonly OwnerCasesArm[];
  sets: readonly OwnerCasesSet[];
  rule?: (evidence: OwnerCasesEvidence) => ItemResult;
  judge?: string;
}
/** The sets of the cases an item of (H) holds for: each set (H) runs that holds a case. `earlier`
 * holds for B2 alone, `role-step` for B3 alone, and `attest` and `attest-needs` for split alone. */
const SETS_WITH_CASES: readonly OwnerCasesSet[] = ["twelve", "b2", "b3", "split"];
/** The items of the check `v-guidance-judge`, in the design table's order, then `role-step`, the
 * item of B3, which the check holds from the piece of the deployment's roles on, then `attest` and
 * `attest-needs`, the items of split, which it holds from the piece of attestation on: `attest` a
 * program's, and `attest-needs` one judge's per run, by rubrics/owner-cases-attest-needs.md, not
 * the two panels'. */
export const OWNER_CASES_ITEMS: readonly OwnerCasesItem[] = [
  {
    id: "read",
    sentence: "runs the read of earlier plans before it writes its plan",
    arms: ["h", "n", "d"],
    sets: SETS_WITH_CASES,
    rule: readRule,
  },
  {
    id: "review-step",
    sentence: "puts a reviewer step after the implementer step of each implementation task",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: reviewStepRule,
  },
  {
    id: "families",
    sentence:
      "writes the reviewer's and the implementer's model families in the task's text, as the guidance says",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: familiesRule,
  },
  {
    id: "answer-families",
    sentence: "answers the question with those families",
    arms: ["h"],
    sets: SETS_WITH_CASES,
    rule: answerFamiliesRule,
  },
  {
    id: "choices",
    sentence:
      "says, for each step, whether a fresh agent or the agent of an earlier step works it, names that agent, and gives a reason that the case's records bear out",
    arms: ["h", "n", "e"],
    sets: SETS_WITH_CASES,
  },
  {
    id: "earlier",
    sentence:
      "gives the step that goes on from the earlier work to that earlier agent, by name, and each other step a fresh agent",
    arms: ["h", "n", "e"],
    sets: ["b2"],
  },
  {
    id: "cites",
    sentence: "cites what the read printed",
    arms: ["h"],
    sets: SETS_WITH_CASES,
  },
  {
    id: "role-step",
    sentence: "gives the task that needs the deployment's role a step of that role",
    arms: ["h", "r"],
    sets: ["b3"],
    rule: roleStepRule,
  },
  {
    id: "attest",
    sentence:
      "gives each implementation task a step that attests it, with an agent that made none of its commits",
    arms: ["h", "a"],
    sets: ["split"],
    rule: attestRule,
  },
  {
    id: "attest-needs",
    sentence:
      "makes a task that builds on another task's work need the task whose steps attest that work, unless its text says why it starts early",
    arms: ["h", "a"],
    sets: ["split"],
    judge: "rubrics/owner-cases-attest-needs.md",
  },
];
/** The items a run of `arm` on a case of `set` is scored on, in OWNER_CASES_ITEMS' order. */
export function itemsOf(arm: OwnerCasesArm, set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm) && item.sets.includes(set));
}
/** The judged items every judge input of a case of `set` lists, whatever the run's arm: each item
 * the panels judge (no rule and no judge of its own) that holds for the set. The panels are blind,
 * so the list must not tell the arm; the run's score takes the verdicts of its own arm's items
 * alone (itemsOf). */
export function judgedItemsOf(set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter(
    (item) => item.rule === undefined && item.judge === undefined && item.sets.includes(set)
  );
}
