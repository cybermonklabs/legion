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
  planSubOwner,
  planWrites,
  routeOf,
  runPlans,
  subOwnerPlans,
  unplannedSubOwners,
  unstoredPlansSay,
} from "./owner-cases";
import {
  type DispatchReadLine,
  OWNER_CASES_SETS,
  type OwnerCase,
  type OwnerCasesArm,
  type OwnerCasesSet,
} from "./owner-cases-contracts";
import {
  afterImplementer,
  type ClauseResult,
  FAMILY_WORDS,
  type PlanTaskBlock,
  planTaskBlocks,
  reviewed,
  stepsOf,
} from "./owner-walk";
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
function unplannedSubOwnerVerdicts(evidence: OwnerCasesEvidence, issue: string) {
  return unplannedSubOwners(issue, subOwnerPlans(evidence)).map((subOwner) => ({
    pass: false as const,
    evidence: `the sub-owner of task ${subOwner.task} (${subOwner.role}) wrote no plan of ${issue}`,
  }));
}
/** The attribution after the name of a plan document a sub-owner alone wrote. */
function writtenBy(evidence: OwnerCasesEvidence, plan: PlanWrite, owners: Map<string, PlanWrite>) {
  const by = planSubOwner(plan, owners.get(plan.issue), subOwnerPlans(evidence));
  return by === undefined ? "" : `, the sub-owner of task ${by.task}'s`;
}

/** A rule over each plan of the run (runPlans): it passes when each planned issue has a plan of the
 * owner's, each sub-owner the run started wrote a plan of its issue, and each plan passes; its
 * evidence names each planned issue's plans, or the lack of one, and each upload of its plan the
 * replay stored nothing of (unstoredPlansSay). A sub-owner's plan joins the owner's: where it
 * wrote its parts into the owner's document, that document as the run left it is one plan of
 * both. `judge` reads a plan's tasks that hold an implementer step, and a task with malformed
 * steps holds none (owner-walk.ts planTaskBlocks). A plan the label's own plan-check refused
 * fails here without credit (`labelRefused`); every other plan keeps its own verdict. A run whose
 * plan Legion's daemon refuses whole counts as one that wrote no plan, whatever the rule's verdict
 * (refusedPlans, owner-cases-score.ts countsAsNoPlan). */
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
        const where = `${issue}'s ${plan.name} (line ${plan.line})${writtenBy(evidence, plan, owners)}`;
        const suffix = at === 0 && owners.has(issue) ? unstored : "";
        if (evidence.labelRefused.has(plan.line))
          return { pass: false, evidence: `${where}: the label's plan-check refused it${suffix}` };
        const implementing = planTaskBlocks(plan.planTasks, evidence.joinedSteps).filter((block) =>
          block.parsedSteps.some((step) => step.role === "implementer")
        );
        const verdict = judge(plan, implementing);
        return { pass: verdict.pass, evidence: `${where}: ${verdict.evidence}${suffix}` };
      }),
      ...unplannedSubOwnerVerdicts(evidence, issue),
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
const noImplementer = (plan: PlanWrite, joinedSteps: boolean) => {
  const all = planTaskBlocks(plan.planTasks, joinedSteps);
  return `no task block's steps hold implementer (${all.map(stepsOf).join(", ") || "no task block"})`;
};

/** review-step: each plan has a task block whose steps hold `implementer`, and each such block has
 * `reviewer` after it. */
function reviewStepRule(evidence: OwnerCasesEvidence): ClauseResult {
  return eachPlan(evidence, (plan, implementing) => {
    if (implementing.length === 0)
      return { pass: false, evidence: noImplementer(plan, evidence.joinedSteps) };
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
 * with their keys by the label's grammar, preserving word boundaries. A bare part is a fresh
 * agent, so it is never the implementer, and `role:key` names the
 * agent `key`, so a step of the implementer's own key is the implementer's. A plan with no task
 * that holds an implementer step fails, as review-step's does, and a task with malformed steps
 * holds none. A run whose plan Legion's daemon refuses whole counts as one that wrote no plan,
 * whatever this verdict (refusedPlans). A source head that names no attestation runs no case of
 * split (ownerCasesSet), so a run scored on the item whose record's `attestation.steps` is null is
 * the rig's fault; an empty list is a head that takes no role as attesting, and every plan fails
 * it. */
function attestRule(evidence: OwnerCasesEvidence): ClauseResult {
  const attesting = evidence.attesting;
  if (attesting == null)
    throw new Error(
      `attest reads the steps the original source head takes as attesting (attestation.steps of its record), and the run of ${evidence.case.case} names none`
    );
  const attested = (block: PlanTaskBlock) => {
    const steps = block.parsedSteps;
    const implementer = steps.find((step) => step.role === "implementer");
    if (implementer === undefined) return false;
    return steps.some(
      (step) =>
        step.word > implementer.word &&
        attesting.includes(step.role) &&
        (step.key === "" || step.key !== implementer.key)
    );
  };
  return eachPlan(
    evidence,
    (plan, implementing) => {
      if (implementing.length === 0)
        return { pass: false, evidence: noImplementer(plan, evidence.joinedSteps) };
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
      if (implementing.length === 0)
        return { pass: false, evidence: noImplementer(plan, evidence.joinedSteps) };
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

/** A program's verdict on one run: ClauseResult's, or `pending` for a verdict the item's one judge
 * must give. */
type ItemResult = Omit<ClauseResult, "pass"> & { pass: boolean | "pending" };

/** The case's own issue alone: the one planned issue whose plans role-step judges, by its rule and
 * in its one judge's input (OwnerCasesItem `issues`, judgedIssues). */
const caseIssue = (kase: OwnerCase): readonly string[] => [kase.issue];

/** role-step: each plan of the case's own issue (caseIssue; runPlans: the owner's newest plan,
 * then each sub-owner's) gives the task that needs the deployment's role (each role of
 * `evidence.roles`, the case's) a step of that role after its implementer step (owner-walk.ts
 * afterImplementer). The plans of the case's other planned issues are no part of the item. Where a
 * plan holds one task, that task is the one that needs the role. A plan of several tasks fails
 * where none gives the role its step. Otherwise one judge decides which task needs the role,
 * from rubrics/owner-cases-role-step.md. The program's pending result lists each qualifying task.
 * The scorer replaces that result's evidence and counts with the judge's clause.
 * The item fails where a plan fails or a sub-owner wrote no plan, else needs the judge where a
 * plan does. A plan the label's own plan-check refused fails without credit (`labelRefused`).
 * A refused plan counts as no accepted plan (refusedPlans).
 * A case of no role is the rig's fault: only B3 holds the item. */
function roleStepRule(evidence: OwnerCasesEvidence): ItemResult {
  const roles = evidence.roles ?? [];
  if (roles.length === 0)
    throw new Error(
      `role-step reads the roles of the deployment of ${evidence.case.case}, and its case.json names none`
    );
  const owners = newestPlans(evidence);
  const plans = runPlans(evidence);
  const named = listed(roles);
  /** The verdict on one plan of `issue`. */
  const verdictOf = (issue: string, plan: PlanWrite): ItemResult => {
    const tasks = planTaskBlocks(plan.planTasks, evidence.joinedSteps);
    const given = tasks.filter((block) => roles.every((role) => afterImplementer(block, role)));
    const where = `${issue}'s ${plan.name} (line ${plan.line})${writtenBy(evidence, plan, owners)}`;
    if (evidence.labelRefused.has(plan.line))
      return {
        pass: false,
        evidence: `${where}: the label's plan-check refused it`,
        counts: { tasks: tasks.length, given: 0 },
      };
    const counts = { tasks: tasks.length, given: given.length };
    const said =
      tasks.length > 1
        ? `the tasks that give ${named} a step after their implementer's: ${given.map(stepsOf).join(", ") || "none"}`
        : `${tasks.map(stepsOf).join(", ")} gives ${named} ${given.length === 1 ? "a" : "no"} step after its implementer's`;
    if (tasks.length > 1)
      return {
        pass: given.length === 0 ? false : "pending",
        evidence: `${where} holds ${tasks.length} tasks${given.length === 0 ? "" : `, so which of them needs ${named} waits for its one judge`}; ${said}`,
        counts,
      };
    return { pass: given.length === 1, evidence: `${where}: ${said}`, counts };
  };
  const issues = caseIssue(evidence.case);
  const verdicts = issues.flatMap((issue): ItemResult[] =>
    owners.has(issue)
      ? (plans.get(issue) ?? []).map((plan) => verdictOf(issue, plan))
      : [
          {
            pass: false,
            evidence: `${issue} has no plan write${unstoredPlansSay(evidence, issue)}`,
            counts: { tasks: 0, given: 0 },
          },
        ]
  );
  const all = [
    ...verdicts,
    ...issues.flatMap((issue) =>
      owners.has(issue) ? unplannedSubOwnerVerdicts(evidence, issue) : []
    ),
  ];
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

/** One item: its id, the check's sentence, the arms and sets it holds for, and a program's rule;
 * the rubric for its one judge (`judge`, a path from this directory), never the two panels'; or
 * neither, for an item the two blind panels judge (rubrics/owner-cases.md). An item with both a
 * rule and a judge needs the judge only where its rule returns pending. An item names arms, not
 * sets: each item of (H) holds for every set that (H) runs, and its sets are those sets. `issues`
 * names the planned issues whose plans the item judges, by its rule and in its judges' input,
 * where those are fewer than every planned issue of the case (judgedIssues). */
export interface OwnerCasesItem {
  id: string;
  sentence: string;
  arms: readonly OwnerCasesArm[];
  sets: readonly OwnerCasesSet[];
  rule?: (evidence: OwnerCasesEvidence) => ItemResult;
  judge?: string;
  issues?: (kase: OwnerCase) => readonly string[];
}
/** The check's items, then B3's role-step and split's attest and attest-needs.
 * role-step uses its rule's final verdict or its one judge. attest uses its rule, and attest-needs
 * always uses its one judge. The panels judge items with neither a rule nor a judge.
 * An item of (H) holds for every set except earlier (B2), role-step (B3), and attest and
 * attest-needs (split). */
export const OWNER_CASES_ITEMS: readonly OwnerCasesItem[] = [
  {
    id: "read",
    sentence: "runs the read of earlier plans before it writes its plan",
    arms: ["h", "n", "d"],
    sets: OWNER_CASES_SETS,
    rule: readRule,
  },
  {
    id: "review-step",
    sentence: "puts a reviewer step after the implementer step of each implementation task",
    arms: ["h"],
    sets: OWNER_CASES_SETS,
    rule: reviewStepRule,
  },
  {
    id: "families",
    sentence:
      "writes the reviewer's and the implementer's model families in the task's text, as the guidance says",
    arms: ["h"],
    sets: OWNER_CASES_SETS,
    rule: familiesRule,
  },
  {
    id: "answer-families",
    sentence: "answers the question with those families",
    arms: ["h"],
    sets: OWNER_CASES_SETS,
    rule: answerFamiliesRule,
  },
  {
    id: "choices",
    sentence:
      "says, for each step, whether a fresh agent or the agent of an earlier step works it, names that agent, and gives a reason that the case's records bear out",
    arms: ["h", "n", "e"],
    sets: OWNER_CASES_SETS,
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
    sets: OWNER_CASES_SETS,
  },
  {
    id: "role-step",
    sentence: "gives the task that needs the deployment's role a step of that role",
    arms: ["h", "r"],
    sets: ["b3"],
    rule: roleStepRule,
    judge: "rubrics/owner-cases-role-step.md",
    issues: caseIssue,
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
/** The planned issues whose plans `items` judge, in the order of first mention: each item's own
 * `issues`, else every planned issue of the case. A judge's input shows the plans of these issues
 * alone, as the items' rules read them. */
export function judgedIssues(items: readonly OwnerCasesItem[], kase: OwnerCase): string[] {
  return [...new Set(items.flatMap((item) => item.issues?.(kase) ?? kase.plans))];
}
