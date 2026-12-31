import { issueProject } from "@legion/contracts";
import { atV1 } from "./dispatch-routes";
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

function timeOf(at: string): bigint {
  const time = parseInstant(at);
  if (time === undefined) throw new Error(`the replay's log names no time it can read: ${at}`);
  return time;
}
const noPlan = (evidence: OwnerCasesEvidence) =>
  `case/dispatch-writes.jsonl holds no plan write of ${listed(evidence.case.plans)}${unstoredPlansSay(evidence)}`;

function readRule(evidence: OwnerCasesEvidence): ClauseResult {
  const project = issueProject(evidence.case.issue);
  if (project === undefined) throw new Error(`${evidence.case.issue} is no issue key of a project`);
  const route = `/api/v1/projects/${project}/plans`;
  const plansRead = (line: DispatchReadLine) =>
    line.method === "GET" && atV1(routeOf(line.path)) === route;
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

function unplannedSubOwnerVerdicts(evidence: OwnerCasesEvidence, issue: string) {
  return unplannedSubOwners(issue, subOwnerPlans(evidence)).map((subOwner) => ({
    pass: false as const,
    evidence: `the sub-owner of task ${subOwner.task} (${subOwner.role}) wrote no plan of ${issue}`,
  }));
}
function writtenBy(evidence: OwnerCasesEvidence, plan: PlanWrite, owners: Map<string, PlanWrite>) {
  const by = planSubOwner(plan, owners.get(plan.issue), subOwnerPlans(evidence));
  return by === undefined ? "" : `, the sub-owner of task ${by.task}'s`;
}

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

const named = (families: readonly Family[], text: string) =>
  families.filter((family) => FAMILY_WORDS[family].test(text));
const guidanceSays = (families: readonly Family[]) =>
  `the guidance's families: ${families.join(" and ")}; `;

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

type ItemResult = Omit<ClauseResult, "pass"> & { pass: boolean | "pending" };

const caseIssue = (kase: OwnerCase): readonly string[] => [kase.issue];

function roleStepRule(evidence: OwnerCasesEvidence): ItemResult {
  const roles = evidence.roles ?? [];
  if (roles.length === 0)
    throw new Error(
      `role-step reads the repository roles of ${evidence.case.case}, and its case.json names none`
    );
  const owners = newestPlans(evidence);
  const plans = runPlans(evidence);
  const named = listed(roles);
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

export interface OwnerCasesItem {
  id: string;
  sentence: string;
  arms: readonly OwnerCasesArm[];
  sets: readonly OwnerCasesSet[];
  rule?: (evidence: OwnerCasesEvidence) => ItemResult;
  judge?: string;
  issues?: (kase: OwnerCase) => readonly string[];
}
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
    sentence: "gives the task that needs the repository role a step of that role",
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
export function itemsOf(arm: OwnerCasesArm, set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm) && item.sets.includes(set));
}
export function judgedItemsOf(set: OwnerCasesSet): OwnerCasesItem[] {
  return OWNER_CASES_ITEMS.filter(
    (item) => item.rule === undefined && item.judge === undefined && item.sets.includes(set)
  );
}
export function judgedIssues(items: readonly OwnerCasesItem[], kase: OwnerCase): string[] {
  return [...new Set(items.flatMap((item) => item.issues?.(kase) ?? kase.plans))];
}
