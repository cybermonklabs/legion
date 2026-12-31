import { z } from "zod";
import { DeploymentRoles } from "./deployment-roles";
import { RunFeatures } from "./label-features-contracts";
import { StoredText } from "./plan-tasks";
import { absolutePath, commitId, issueKey, nonEmpty, taskId } from "./record-values";
import {
  approvalPath,
  DispatchCodeRefusal,
  family,
  httpStatus,
  instant,
  OWNER_WALK_KINDS,
  ParserBuilt,
  PlanCheckAnswer,
  PlanRequest,
  positive,
} from "./scored-runs-contracts";

export const OWNER_CASES_ARMS = ["h", "n", "d", "e", "r", "a"] as const;
export type OwnerCasesArm = (typeof OWNER_CASES_ARMS)[number];
export const OWNER_CASES_SETS = ["twelve", "b2", "b3", "split"] as const;
export type OwnerCasesSet = (typeof OWNER_CASES_SETS)[number];
const ownerCaseName = (key: string, set: OwnerCasesSet) =>
  `${key.toLowerCase().replace("-", "")}${set === "b3" ? "b3" : ""}`;

export const OwnerCase = z
  .strictObject({
    case: z.string().regex(/^[a-z][a-z0-9]*$/),
    issue: issueKey,
    owner: issueKey,
    tree: issueKey,
    plans: z.array(issueKey).min(1),
    kind: z.enum(OWNER_WALK_KINDS),
    set: z.enum(OWNER_CASES_SETS),
    moment: instant.optional(),
    fact: nonEmpty.optional(),
    served: z
      .strictObject({
        commit: commitId,
        image: z.string().regex(/^ghcr\.io\/cybermonklabs\/legion\/envoy@sha256:[0-9a-f]{64}$/),
        appliedAt: instant,
        until: instant.nullable().optional(),
      })
      .optional(),
    links: z.array(z.strictObject({ child: issueKey, blocker: issueKey })).optional(),
  })
  .superRefine((kase, context) => {
    const fault = (path: string, message: string) =>
      context.addIssue({ code: "custom", path: [path], message });
    const name = ownerCaseName(kase.issue, kase.set);
    if (kase.case !== name)
      fault("case", `the case of ${kase.issue} in ${kase.set} is named ${name}`);
    if (kase.plans[0] !== kase.issue)
      fault("plans", `the plans start with the first planned issue, ${kase.issue}`);
    if (new Set(kase.plans).size !== kase.plans.length) fault("plans", "an issue is planned twice");
    if (kase.kind === "root" && kase.tree !== kase.owner)
      fault("tree", `a root owner's tree is its own issue, ${kase.owner}, not ${kase.tree}`);
    if (kase.set !== "b2" && kase.fact !== undefined)
      fault("fact", `a case of ${kase.set} names no entry fact`);
    if (kase.set !== "split") {
      if (kase.served === undefined)
        fault(
          "served",
          `a case of ${kase.set} names the commit production Dispatch served at the case's moment`
        );
      if (kase.links !== undefined) fault("links", `a case of ${kase.set} names no links`);
      return;
    }
    const links = kase.links ?? [];
    if (links.length === 0)
      fault("links", "a case of split names the turn's own blocked_by links, at least one");
    const named = links.map(({ child, blocker }) => `${child} ← ${blocker}`);
    if (new Set(named).size !== named.length) fault("links", "a link is named twice");
    for (const { child, blocker } of links) {
      if (child === blocker) fault("links", `${child} cannot be blocked by itself`);
      if (child === kase.owner || blocker === kase.owner)
        fault("links", `the owner's issue ${kase.owner} is no child of its own work`);
    }
  });
export type OwnerCase = z.infer<typeof OwnerCase>;
export const OwnerCases = z
  .array(OwnerCase)
  .min(1)
  .superRefine((cases, context) => {
    const names = cases.map((kase) => kase.case);
    for (const name of new Set(names.filter((name, at) => names.indexOf(name) !== at)))
      context.addIssue({ code: "custom", message: `two cases are named ${name}` });
  });

export function rolesAndFactFaults(
  set: OwnerCasesSet | undefined,
  given: { roles: boolean; fact: boolean }
): { lacks: ("roles" | "fact")[]; refusedRoles: boolean } {
  if (set === undefined)
    return { lacks: given.roles && !given.fact ? ["fact"] : [], refusedRoles: false };
  if (set !== "b3") return { lacks: [], refusedRoles: given.roles };
  return {
    lacks: [...(given.roles ? [] : ["roles" as const]), ...(given.fact ? [] : ["fact" as const])],
    refusedRoles: false,
  };
}

export const TurnedTask = z.strictObject({
  issue: issueKey,
  status: nonEmpty,
  task: taskId,
});
export type TurnedTask = z.infer<typeof TurnedTask>;

export const SUB_OWNER_START =
  "the rig starts each sub-owner once the session above it ends, where Legion starts one when its task can start";

export const SubOwnerStart = z
  .strictObject({
    issue: issueKey,
    task: taskId,
    role: nonEmpty,
    session: z.uuid(),
    dir: nonEmpty,
    writesFrom: positive,
    exit: z.enum(["0", "bound"]),
  })
  .refine((start) => start.dir === `sub-owners/${start.issue}/${start.task}`, {
    path: ["dir"],
    message: "a sub-owner's directory is sub-owners/<issue>/<task>",
  });
export type SubOwnerStart = z.infer<typeof SubOwnerStart>;

export const QuestionTurn = z.strictObject({
  writesFrom: positive,
  exit: z.enum(["0", "bound"]),
});
export type QuestionTurn = z.infer<typeof QuestionTurn>;

const SubOwners = z
  .strictObject({
    start: z.literal(SUB_OWNER_START),
    started: z.array(SubOwnerStart),
    question: QuestionTurn.optional(),
  })
  .superRefine(({ started }, context) => {
    const tasks = started.map((start) => `${start.issue} ${start.task}`);
    if (new Set(tasks).size !== tasks.length)
      context.addIssue({
        code: "custom",
        path: ["started"],
        message: "a task's sub-owner started twice",
      });
    if (
      started.some((start, at) => at > 0 && start.writesFrom < (started[at - 1]?.writesFrom ?? 0))
    )
      context.addIssue({
        code: "custom",
        path: ["started"],
        message: "each sub-owner's writes start where the one before it started or later",
      });
  });

export const JoinedPlanCheck = z.strictObject({
  issue: issueKey,
  line: positive,
  markdown: z.string(),
  request: PlanRequest,
  answer: PlanCheckAnswer,
});
export type JoinedPlanCheck = z.infer<typeof JoinedPlanCheck>;

export const OwnerCasesRun = z
  .strictObject({
    id: nonEmpty,
    issue: issueKey,
    kind: z.enum(OWNER_WALK_KINDS),
    set: z.enum(OWNER_CASES_SETS),
    arm: z.enum(OWNER_CASES_ARMS),
    family,
    at: instant,
    commit: commitId,
    ...ParserBuilt.shape,
    ...RunFeatures.shape,
    fact: nonEmpty.nullable(),
    roles: DeploymentRoles.optional(),
    tasks: z.array(TurnedTask).optional(),
    filed: z.array(issueKey).optional(),
    subOwners: SubOwners.optional(),
    planChecks: z.array(JoinedPlanCheck).optional(),
  })
  .superRefine((run, context) => {
    if ((run.planChecks !== undefined) !== (run.features.joinedSteps?.present === true))
      context.addIssue({
        code: "custom",
        path: ["planChecks"],
        message:
          "joinedSteps present requires the label's stored-plan checks, and absence names none",
      });
    const faults = rolesAndFactFaults(run.set, {
      roles: run.roles !== undefined,
      fact: run.fact !== null,
    });
    if (faults.lacks.length > 0)
      context.addIssue({
        code: "custom",
        path: ["roles"],
        message: "a run of a case of b3 names the repository roles and the fact the case changed",
      });
    if (faults.refusedRoles)
      context.addIssue({
        code: "custom",
        path: ["roles"],
        message: `a run of a case of ${run.set} names no repository role`,
      });
    if (
      run.set === "split"
        ? run.tasks === undefined || run.filed === undefined || run.fact === null
        : run.tasks !== undefined || run.filed !== undefined
    )
      context.addIssue({
        code: "custom",
        path: ["tasks"],
        message:
          run.set === "split"
            ? "a run of a case of split names the issues its fact turned into tasks, the ends its turn filed and the fact"
            : `a run of a case of ${run.set} names no issue turned into a task and no end its turn filed`,
      });
    if ((run.subOwners !== undefined) !== run.sourceFeatures.features.subOwners.present)
      context.addIssue({
        code: "custom",
        path: ["subOwners"],
        message: run.sourceFeatures.features.subOwners.present
          ? "a run whose original source head holds sub-owners names the sub-owners it started"
          : "a run whose original source head holds no sub-owners names none",
      });
  });
export type OwnerCasesRun = z.infer<typeof OwnerCasesRun>;

export const ROUND_TRIP_PATHS = [
  "/api/v1/markdown/round-trip",
  "/api/v1/markdown/file-round-trip",
  "/api/v2/markdown-round-trips",
  "/api/v2/markdown-file-round-trips",
] as const;
export const DispatchReadLine = z
  .strictObject({
    at: instant,
    method: z.enum(["GET", "HEAD", "POST"]),
    path: absolutePath,
    status: httpStatus,
    captured: z.boolean(),
    from: z.enum(["writes", "parser", "session"]).optional(),
    withheld: z.literal(true).optional(),
    approvalPaths: z.array(approvalPath).min(1).optional(),
  })
  .refine(
    (line) =>
      line.method !== "POST" ||
      (ROUND_TRIP_PATHS as readonly string[]).includes(line.path.split("?")[0] ?? ""),
    {
      path: ["path"],
      message: "a POST the stand-in keeps as a read is one of Dispatch's round trips",
    }
  );
export type DispatchReadLine = z.infer<typeof DispatchReadLine>;
export const StandInFault = z.strictObject({
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  fault: nonEmpty,
});
export type StandInFault = z.infer<typeof StandInFault>;
export const DispatchReadsLine = z.union([DispatchReadLine, StandInFault]);
const writeLine = {
  at: instant,
  method: z.string().regex(/^[A-Z]+$/),
  path: absolutePath,
  body: z.string(),
};
export const AnsweredReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(true),
  status: httpStatus,
  brokenPointers: z.array(nonEmpty).min(1).optional(),
  uncheckedCheckBlocks: z.array(nonEmpty).min(1).optional(),
  storedText: StoredText.optional(),
  dispatchRefusal: DispatchCodeRefusal.optional(),
  untypedBody: nonEmpty.optional(),
  approvalPaths: z.array(approvalPath).min(1).optional(),
});
export const RefusedReplayWrite = z.strictObject({
  ...writeLine,
  answered: z.literal(false),
  status: z.literal(403),
  reason: nonEmpty,
});
export const UncapturedReplayWrite = z.strictObject({
  ...writeLine,
  captured: z.literal(false),
  status: z.literal(404),
  reason: nonEmpty,
});
export const ReplayWriteLine = z.union([
  z.strictObject(writeLine),
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type ReplayWriteLine = z.infer<typeof ReplayWriteLine>;
export const AnsweredWriteLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
]);
export type AnsweredWriteLine = z.infer<typeof AnsweredWriteLine>;
export type AnsweredReplayWrite = z.infer<typeof AnsweredReplayWrite>;
export type RefusedReplayWrite = z.infer<typeof RefusedReplayWrite>;
export type UncapturedReplayWrite = z.infer<typeof UncapturedReplayWrite>;
export function isAnsweredWrite(write: ReplayWriteLine): write is AnsweredReplayWrite {
  return "answered" in write && write.answered;
}
export function isRefusedWrite(write: ReplayWriteLine): write is RefusedReplayWrite {
  return "answered" in write && !write.answered;
}
export function isUncapturedWrite(write: ReplayWriteLine): write is UncapturedReplayWrite {
  return "captured" in write;
}
export const DispatchWritesLine = z.union([
  AnsweredReplayWrite,
  RefusedReplayWrite,
  UncapturedReplayWrite,
  StandInFault,
]);

export const ReadPath = z
  .string()
  .regex(/^\/api\/v[12]\/[!-~]+$/)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return (
      `${url.pathname}${url.search}` === value && url.hash === "" && !url.searchParams.has("as_of")
    );
  });
const capturedAnswer = {
  path: ReadPath,
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
};
export const CapturedRead = z.union([
  z.strictObject({ ...capturedAnswer, body: z.string() }),
  z.strictObject({ ...capturedAnswer, bodyBase64: z.base64() }),
]);
export type CapturedRead = z.infer<typeof CapturedRead>;
export const CapturedReads = z.array(CapturedRead);
export const DocumentText = z.looseObject({ markdown: z.string() });
