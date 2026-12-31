import { LEGION_PHASES } from "@legion/contracts/legion-api";
import { isCut } from "@legion/envoy-client/dispatch-config";
import { z } from "zod";
import { capturedAtV1, overridesAtV1, withheldPaths } from "./captured-v2";
import { type DeploymentRole, DeploymentRoles } from "./deployment-roles";
import { CaseBase, CaseEvidence, namedCase, pullBaseProblem } from "./forward-world";
import { CapturedRead, ReadPath, rolesAndFactFaults } from "./owner-cases-contracts";
import { caseKeys, filedPlans } from "./planning-capture";
import { commitId, issueKey, nonEmpty } from "./record-values";
import {
  GhRoute,
  positive,
  type WorldGate,
  WorldIssue,
  WorldRequest,
} from "./scored-runs-contracts";

const ScratchName = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/);

function isJsonText(text: string): boolean {
  try {
    JSON.parse(text);
    return true;
  } catch {
    return false;
  }
}

const JsonText = z.string().refine(isJsonText, { message: "must be JSON text" });

export const CASE_ROLES = ["implementer", "merger", "architect", "reviewer"] as const;
export const CASE_MOMENTS = [
  "retro",
  "merging",
  "notice",
  "accepting",
  "implementing",
  "reviewing",
  "retro-closed",
  "retro-merged",
  "child-status",
  "planning",
] as const;

function eachOnce(message: string) {
  return z
    .array(issueKey)
    .nonempty()
    .refine((keys) => new Set(keys).size === keys.length, { message });
}

const WORLD_MEMBERS = {
  role: z.enum(CASE_ROLES),
  steps: z.array(nonEmpty).nonempty(),
  task: z
    .literal("stored", {
      error: (issue) =>
        issue.input === "catch-up"
          ? 'world.task "catch-up" is valid only at the planning moment'
          : undefined,
    })
    .optional(),
  fact: nonEmpty.optional(),
  owner: issueKey.optional(),
  plans: eachOnce("world.plans must name each issue once").optional(),
  writes: z.literal("answered").optional(),
  filed: z
    .array(issueKey)
    .refine((keys) => new Set(keys).size === keys.length, {
      message: "world.filed must name each key once",
    })
    .optional(),
  spareKeys: eachOnce("world.spareKeys must name each key once").optional(),
  github: z.array(GhRoute),
  dispatch: z
    .array(z.strictObject({ path: ReadPath, body: JsonText }))
    .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
      message: "Dispatch override paths must be unique",
    })
    .superRefine(overridesAtV1)
    .optional(),
  input: z
    .discriminatedUnion("kind", [
      z.strictObject({ kind: z.literal("comment"), body: nonEmpty, issue: issueKey.optional() }),
      z.strictObject({ kind: z.literal("envoy"), message: nonEmpty }),
    ])
    .optional(),
  evidence: CaseEvidence.optional(),
};

const CaseMoment = z.enum(CASE_MOMENTS);

const requiredButAtPlanning = (member: string) => (issue: z.core.$ZodRawIssue) =>
  issue.code === "invalid_type" && issue.input === undefined
    ? `world.${member} is required at every moment but planning`
    : undefined;

const PULL_MEMBERS = {
  pull: z.strictObject(
    {
      number: z.number().int().positive(),
      base: nonEmpty,
      baseCommit: commitId,
      head: nonEmpty,
      ...CaseBase.shape,
    },
    { error: requiredButAtPlanning("pull") }
  ),
  anchors: z.array(nonEmpty, { error: requiredButAtPlanning("anchors") }).nonempty(),
};

function memberRefusal(issue: z.core.$ZodRawIssue): string | undefined {
  if (issue.code !== "unrecognized_keys") return undefined;
  const { moment } = z.looseObject({ moment: z.unknown() }).parse(issue.input);
  return issue.keys
    .map((key) => {
      const takers = WORLDS.filter((world) => Object.hasOwn(world.shape, key)).flatMap(
        (world) => world.shape.moment.options
      );
      return takers.length === 0
        ? `world.${key} is no member of a case's world`
        : `world.${key} is not valid at the ${moment} moment, only at ${takers.join(", ")}`;
    })
    .join("; ");
}

export const CaseAct = z.strictObject({ issue: issueKey, document: nonEmpty, version: positive });
export type CaseAct = z.infer<typeof CaseAct>;

const PlanningWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    moment: CaseMoment.extract(["planning"]),
    task: z.enum(["stored", "catch-up"]).optional(),
    acts: z.array(CaseAct).nonempty().optional(),
    wrote: eachOnce("world.wrote must name each issue once").optional(),
    scan: z.literal("credentials").optional(),
    served: commitId.optional(),
    roles: DeploymentRoles.optional(),
  },
  { error: memberRefusal }
);

const NoticeWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.extract(["notice"]),
    phase: z.enum(["retro", "merging"]).optional(),
  },
  { error: memberRefusal }
);

const PullWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.exclude(["planning", "notice"]),
  },
  { error: memberRefusal }
);

const WORLDS = [PlanningWorld, NoticeWorld, PullWorld] as const;

export const CaseWorld = z
  .discriminatedUnion("moment", WORLDS, {
    error: (issue) =>
      issue.code === "invalid_union"
        ? `world.moment must be one of ${CASE_MOMENTS.join(", ")}`
        : undefined,
  })
  .superRefine((world, context) => {
    const { filed, spareKeys } = world;
    if (spareKeys?.some((key) => filed?.includes(key))) {
      context.addIssue({
        code: "custom",
        path: ["spareKeys"],
        message: "world.spareKeys must hold no key of world.filed",
      });
    }
    if (world.moment === "planning" && world.wrote?.some((key) => filed?.includes(key))) {
      context.addIssue({
        code: "custom",
        path: ["wrote"],
        message: "world.wrote must hold no key of world.filed",
      });
    }
    if (
      world.moment === "planning" &&
      rolesAndFactFaults(undefined, {
        roles: world.roles !== undefined,
        fact: world.fact !== undefined,
      }).lacks.length > 0
    ) {
      context.addIssue({
        code: "custom",
        path: ["fact"],
        message:
          "world.fact must name the one fact the case changed where world.roles gives repository roles: each role, its type and the part of the issue it checks",
      });
    }
    if (world.moment === "planning" && world.acts !== undefined && world.task !== "catch-up") {
      context.addIssue({
        code: "custom",
        path: ["acts"],
        message: 'world.acts is valid only where world.task is "catch-up"',
      });
    }
    if (world.moment === "planning" && world.task === "catch-up" && world.acts === undefined) {
      context.addIssue({
        code: "custom",
        path: ["acts"],
        message:
          'world.acts is required where world.task is "catch-up": the case starts 1 µs before the earliest of them',
      });
    }
  });
export type CaseWorld = z.infer<typeof CaseWorld>;

export function servedCommit(world: CaseWorld): string | undefined {
  return world.moment === "planning" ? world.served : undefined;
}

export function deploymentRoles(world: CaseWorld): DeploymentRole[] | undefined {
  return world.moment === "planning" ? world.roles : undefined;
}

const OLD_ROUTES = [
  {
    route: /^\/api\/v1\/projects\/[^/?]+\/plans(?:\?|$)/,
    asker: "dispatch plans",
    now: "the route under /api/v2",
  },
  { route: /^\/api\/v1\/whoami(?:\?|$)/, asker: "the dispatch command", now: "GET /api/v2/me" },
] as const;

function refineNamedReads(
  kase: { dispatchReads: readonly string[]; world: CaseWorld },
  context: z.RefinementCtx
): void {
  const overrides = kase.world.dispatch?.map((read) => read.path) ?? [];
  for (const [path, reads] of [
    [["dispatchReads"], kase.dispatchReads],
    [["world", "dispatch"], overrides],
  ] as const) {
    for (const { route, asker, now } of OLD_ROUTES) {
      const old = reads.find((read) => route.test(read));
      if (old !== undefined)
        context.addIssue({
          code: "custom",
          path: [...path],
          message: `the case names GET ${old}, which ${asker} no longer asks: change it in the case to ${now}`,
        });
    }
  }
}

function refineCaseBase(
  kase: { id: string; issue: { key: string }; world: CaseWorld },
  context: z.RefinementCtx
): void {
  if (kase.world.moment === "planning") return;
  const problem = pullBaseProblem(namedCase(kase.id)?.world, kase.issue.key, kase.world.pull);
  if (problem !== undefined)
    context.addIssue({ code: "custom", path: ["world", "pull"], message: problem });
}

function refineActs(
  kase: { issue: { key: string }; world: CaseWorld },
  context: z.RefinementCtx
): void {
  if (kase.world.moment !== "planning" || kase.world.acts === undefined) return;
  const named = kase.world.acts.map((act) => act.issue);
  const { planned } = caseKeys(kase);
  if (
    named.length !== planned.length ||
    new Set(named).size !== named.length ||
    !planned.every((key) => named.includes(key))
  )
    context.addIssue({
      code: "custom",
      path: ["world", "acts"],
      message: `world.acts must name each planned issue (world.plans, else issue.key) exactly once: ${planned.join(", ")}`,
    });
}

function refineSessionEntry(
  kase: { session: { entry?: string }; world: CaseWorld },
  context: z.RefinementCtx
): void {
  const catchUp = kase.world.task === "catch-up";
  if (!catchUp && kase.session.entry === undefined)
    context.addIssue({
      code: "custom",
      path: ["session", "entry"],
      message:
        'session.entry is required where world.task is not "catch-up": it names the task message the stage reads',
    });
  if (catchUp && kase.session.entry !== undefined)
    context.addIssue({
      code: "custom",
      path: ["session", "entry"],
      message:
        'session.entry is refused where world.task is "catch-up": the stage reads no task entry of its session',
    });
}

function refineCatchUpPatch(
  kase: { patch?: string; world: CaseWorld },
  context: z.RefinementCtx
): void {
  if (kase.world.task === "catch-up" && kase.patch !== undefined)
    context.addIssue({
      code: "custom",
      path: ["patch"],
      message:
        'patch is refused where world.task is "catch-up": the owner works in the checkout of main at the case\'s moment',
    });
}

export const RebuildCase = z
  .strictObject({
    id: ScratchName,
    issue: z.strictObject({
      key: issueKey,
      repository: z.string().regex(/^[\w.-]+\/[\w.-]+$/),
    }),
    commit: commitId,
    patch: nonEmpty.optional(),
    at: z.string().refine(isCut, "at must be a broker cut with at most six fractional digits"),
    session: z.strictObject({ path: z.string().min(1), entry: z.string().min(1).optional() }),
    dispatchReads: z
      .array(ReadPath)
      .default([])
      .transform((reads, context) => reads.flatMap((read) => capturedAtV1(read, context))),
    world: CaseWorld,
  })
  .refine(({ issue, world }) => world.plans === undefined || world.plans.includes(issue.key), {
    path: ["world", "plans"],
    message: "world.plans must hold issue.key",
  })
  .refine(
    (input) => {
      const filed = filedPlans(input);
      return (
        !filed.has(input.issue.key) ||
        (input.world.owner !== undefined && !filed.has(input.world.owner))
      );
    },
    {
      path: ["world", "owner"],
      message:
        "world.owner must name an issue that stood at the case's time when issue.key is filed in the turn",
    }
  )
  .superRefine(refineCaseBase)
  .superRefine(refineActs)
  .superRefine(refineSessionEntry)
  .superRefine(refineNamedReads)
  .superRefine(refineCatchUpPatch);
export type RebuildCase = z.infer<typeof RebuildCase>;

export const UNREPRESENTED_PHASES: ReadonlySet<string> = new Set(["unrecorded", "integrating"]);

export const UNSEEDED_PHASES: ReadonlyMap<string, string> = new Map([
  [
    "step",
    "the head daemon's catch-up states the role of its running step (stepRole), which the world does not seed",
  ],
  [
    "accepting",
    "whether the head daemon's catch-up asks the owner to accept it rests on the tree's architect claims (awaitingAcceptance), which the world does not seed",
  ],
  [
    "awaiting_person",
    "the head daemon's store holds an issue in that phase only with the wait it holds (issues_awaiting_shape), which the world does not seed",
  ],
  [
    "awaiting_children",
    "the head daemon's store holds an issue in that phase only with the wait it holds (issues_children_wait_shape), which the world does not seed",
  ],
]);

function isCatchUpPhase(phase: unknown): phase is string {
  return (
    typeof phase === "string" &&
    LEGION_PHASES.some((each) => each === phase) &&
    !UNREPRESENTED_PHASES.has(phase) &&
    !UNSEEDED_PHASES.has(phase)
  );
}

export function ownedKeys(
  owner: string,
  root: string,
  issues: readonly { key: string; parent: string | null }[]
): Set<string> {
  const owned = new Set(owner === root ? issues.map(({ key }) => key) : [owner]);
  for (;;) {
    const before = owned.size;
    for (const { key, parent } of issues) if (parent !== null && owned.has(parent)) owned.add(key);
    if (owned.size === before) return owned;
  }
}

export const CatchUpRecord = z.strictObject({
  issues: z
    .array(
      WorldIssue.extend({
        phase: z.custom<string>(
          isCatchUpPhase,
          "catchUp.issues[].phase must be a phase of the head daemon's that its catch-up represents and at which it rests on no fact the world does not seed"
        ),
      })
    )
    .min(1)
    .superRefine((issues, context) => {
      const seen = new Set<string>();
      for (const { key } of issues) {
        if (seen.has(key))
          context.addIssue({ code: "custom", message: `catchUp.issues names ${key} twice` });
        seen.add(key);
      }
    }),
  gates: WorldRequest.shape.gates,
  generation: positive,
});
export type CatchUpRecord = z.infer<typeof CatchUpRecord>;

export function gateFault(entry: WorldGate): string | undefined {
  if (!entry.unregistered && (entry.artifact === undefined || entry.version === undefined))
    return `the catch-up's ${entry.step} gate is registered and names no document or no version`;
  if (entry.pending && entry.basis?.ask === undefined)
    return `the catch-up's ${entry.step} gate is pending but names no basis approval request`;
  return undefined;
}

function refineCatchUpRecord(
  kase: { issue: { key: string }; catchUp?: CatchUpRecord; world: CaseWorld },
  context: z.RefinementCtx
): void {
  const { catchUp } = kase;
  for (const [index, entry] of catchUp?.gates.entries() ?? []) {
    const fault = gateFault(entry);
    if (fault !== undefined)
      context.addIssue({ code: "custom", path: ["catchUp", "gates", index], message: fault });
  }
  const { owner } = caseKeys(kase);
  const root = catchUp?.issues.find((issue) => issue.key === owner)?.tree;
  if (catchUp === undefined || root === undefined) return;
  const owned = ownedKeys(owner, root, catchUp.issues);
  for (const [index, { key, tree }] of catchUp.issues.entries())
    if (tree !== root || !owned.has(key))
      context.addIssue({
        code: "custom",
        path: ["catchUp", "issues", index],
        message: `catchUp.issues holds ${key}, which ${owner}, an issue of the tree of ${root}, does not own`,
      });
  if (owner !== root && catchUp.gates.length > 0)
    context.addIssue({
      code: "custom",
      path: ["catchUp", "gates"],
      message: `catchUp.gates is refused for ${owner}, an issue under ${root}: a child's catch-up states no gates`,
    });
}

function refineStagedTask(
  kase: { issue: { key: string }; task?: string; catchUp?: CatchUpRecord; world: CaseWorld },
  context: z.RefinementCtx
): void {
  const { task, catchUp, world } = kase;
  if (world.task === "stored" && task === undefined)
    context.addIssue({
      code: "custom",
      path: ["task"],
      message: 'task is required where world.task is "stored": it is the text the launcher gets',
    });
  if (world.task === "catch-up" && catchUp === undefined)
    context.addIssue({
      code: "custom",
      path: ["catchUp"],
      message:
        'catchUp is required where world.task is "catch-up": the owner starts on the catch-up composed from it',
    });
  if (world.task === "catch-up" && task !== undefined)
    context.addIssue({
      code: "custom",
      path: ["task"],
      message:
        'task is refused where world.task is "catch-up": a catch-up bundle holds no stored session text',
    });
  if (world.task !== "catch-up" && catchUp !== undefined)
    context.addIssue({
      code: "custom",
      path: ["catchUp"],
      message: 'catchUp is valid only where world.task is "catch-up"',
    });
  const { owner } = caseKeys(kase);
  if (catchUp !== undefined && !catchUp.issues.some((issue) => issue.key === owner))
    context.addIssue({
      code: "custom",
      path: ["catchUp", "issues"],
      message: `catchUp.issues must hold the owner's issue ${owner} (world.owner, else issue.key)`,
    });
}

function refineCapturedReads(
  kase: { dispatch: readonly CapturedRead[] },
  context: z.RefinementCtx
): void {
  for (const { route, asker } of OLD_ROUTES) {
    const old = kase.dispatch.find((read) => route.test(read.path));
    if (old !== undefined)
      context.addIssue({
        code: "custom",
        path: ["dispatch"],
        message: `the case holds the answer of GET ${old.path}, which ${asker} no longer asks: stage the case again`,
      });
  }
}

export const StagedCase = z
  .strictObject({
    version: z.literal(1),
    id: ScratchName,
    issue: RebuildCase.shape.issue,
    commit: RebuildCase.shape.commit,
    patch: RebuildCase.shape.patch,
    at: RebuildCase.shape.at,
    task: z.string().min(1).optional(),
    catchUp: CatchUpRecord.optional(),
    dispatch: z.array(CapturedRead),
    withheld: z.array(ReadPath).default([]).transform(withheldPaths),
    world: CaseWorld,
  })
  .superRefine(refineCaseBase)
  .superRefine(refineActs)
  .superRefine(refineStagedTask)
  .superRefine(refineCatchUpRecord)
  .superRefine(refineCapturedReads)
  .superRefine(refineCatchUpPatch);
export type StagedCase = z.infer<typeof StagedCase>;
