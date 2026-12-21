/**
 * The shapes of a case the stage rebuilds (rebuild.ts `rebuild`) and of the bundle it stages for a
 * run (rebuild.ts `runStagedCase`): the case (`RebuildCase`), its world by its moment (`CaseWorld`,
 * and the commit Dispatch served that only a planning world names, `servedCommit`), and the staged
 * bundle (`StagedCase`).
 */
import { LEGION_PHASES } from "@legion/contracts/legion-api";
import { isCut } from "@legion/envoy-client/dispatch-config";
import { z } from "zod";
import { type DeploymentRole, DeploymentRoles } from "./deployment-roles";
import { CaseBase, CaseEvidence, namedCase, pullBaseProblem } from "./forward-world";
import { CapturedRead, ReadPath, rolesAndFactFaults } from "./owner-cases-contracts";
import { caseKeys, filedPlans } from "./planning-capture";
import { POD_WISH_KINDS, PodHeavyWork } from "./pod-wish-contracts";
import { commitId, issueKey, nonEmpty, taskId } from "./record-values";
import {
  GhRoute,
  PlanRequest,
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

/** Text that is one JSON value, as Dispatch's API answers. */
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
  "pod-wish",
] as const;

/** Issue keys, at least one, each named once, else refused with `message`. */
function eachOnce(message: string) {
  return z
    .array(issueKey)
    .nonempty()
    .refine((keys) => new Set(keys).size === keys.length, { message });
}

/** The members every moment's world takes (CaseWorld). */
const WORLD_MEMBERS = {
  role: z.enum(CASE_ROLES),
  steps: z.array(nonEmpty).nonempty(),
  /** `stored` hands the launcher the stored task text (rebuild.ts `runStagedCase`); absent hands
   * it none. A planning world may give `catch-up` in its place (PlanningWorld). */
  task: z
    .literal("stored", {
      error: (issue) =>
        issue.input === "catch-up"
          ? 'world.task "catch-up" is valid only at the planning moment'
          : undefined,
    })
    .optional(),
  /** The one fact a rebuilt case changed, in one sentence: data for the judge's input. */
  fact: nonEmpty.optional(),
  /** The issue whose architect the owner is, where that is not `issue.key`. */
  owner: issueKey.optional(),
  /** The planned issues; `[issue.key]` when absent. */
  plans: eachOnce("world.plans must name each issue once").optional(),
  /** `answered` has the Dispatch stand-in answer the agent's writes as Dispatch does, keep each in
   * the run's record and send none (replay-writes.ts); absent answers each 403. */
  writes: z.literal("answered").optional(),
  /** The keys the real turn's filings got, in order: the stand-in gives the n-th filing the n-th. */
  filed: z
    .array(issueKey)
    .refine((keys) => new Set(keys).size === keys.length, {
      message: "world.filed must name each key once",
    })
    .optional(),
  /** Keys no issue holds, which the stand-in gives each filing past `filed`. */
  spareKeys: eachOnce("world.spareKeys must name each key once").optional(),
  github: z.array(GhRoute),
  dispatch: z
    .array(z.strictObject({ path: ReadPath, body: JsonText }))
    .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
      message: "Dispatch override paths must be unique",
    })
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

/** A member a world requires at every moment but planning, refused naming it where it is absent. */
const requiredButAtPlanning = (member: string) => (issue: z.core.$ZodRawIssue) =>
  issue.code === "invalid_type" && issue.input === undefined
    ? `world.${member} is required at every moment but planning`
    : undefined;

/** The members a world requires at every moment but planning, whose world omits a pull request
 * and anchors. */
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

/** The refusal of a world's members its moment does not take, naming each and the moment, and
 *  the moments that take it (CaseWorld's variants). */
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

/** An act a catch-up case scores (PlanningWorld `acts`): the version `version` that the real turn
 * wrote of the plan document whose slug is `document` on the planned issue `issue`. */
export const CaseAct = z.strictObject({ issue: issueKey, document: nonEmpty, version: positive });
export type CaseAct = z.infer<typeof CaseAct>;

/** An owner's planning turn, with no pull request or anchors and the members only planning takes. */
const PlanningWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    moment: CaseMoment.extract(["planning"]),
    /** `catch-up` starts the run's owner on the catch-up the head's daemon writes for an owner of
     * its tree launched at the case's moment, composed from the bundle's record of it
     * (StagedCase `catchUp`), and hands the launcher no stored task; such a world names `acts`. */
    task: z.enum(["stored", "catch-up"]).optional(),
    /** The acts the case scores, which only a world whose `task` is `catch-up` names, and each
     * such world must: one for each planned issue (`plans`, else `[issue.key]`), the plan version
     * its real turn wrote (refineActs). The case starts 1 µs before the earliest of them was
     * written (catch-up-capture.ts caseMoment), which the stage checks `at` against. */
    acts: z.array(CaseAct).nonempty().optional(),
    /** The issues the real turn sent a write to, each once: an upload or an edit of a document, a
     * comment, a filing under it, an approval request, a change of its status or of a field. An
     * issue the turn filed is one of `filed`, never of these. The planning capture reads each at
     * the cut as it reads an issue of `plans` (planning-capture.ts planningReads). */
    wrote: eachOnce("world.wrote must name each issue once").optional(),
    /** `credentials` has the stage scan the case for credentials and private keys alone, by
     * gitleaks' default rules and the rule of Dispatch's agent token (credential-scans.ts
     * `scanForCredentials`); absent runs the public leak check, as for every other case. Every
     * case is held to the rule bet-992 first (bet-992.ts). */
    scan: z.literal("credentials").optional(),
    /** The cybermonklabs/legion commit production Dispatch served at the case's time: the stage
     * stages the case's block schema from it, and a run builds its Dispatch parser at it
     * (rebuild.ts runStagedCase), while the owner still works in a checkout of `commit`. Absent,
     * both come from `commit`. */
    served: commitId.optional(),
    /** The roles the deployment defines beyond Legion's own, each once by name: the one fact a
     * case of B3 changes (owner-cases.ts), which `fact` names. The stage stages them with the rest
     * of the world, and a run of owner-cases gives the owner's launch each role, its prompt in a
     * file of the run's own (owner-cases-run.ts). */
    roles: DeploymentRoles.optional(),
  },
  { error: memberRefusal }
);

/** An owner's turn at a notice: a pull request, its anchors, and the issue's phase. */
const NoticeWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.extract(["notice"]),
    phase: z.enum(["retro", "merging"]).optional(),
  },
  { error: memberRefusal }
);

/** An owner's turn at every other moment: a pull request and its anchors. */
const PullWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    ...PULL_MEMBERS,
    moment: CaseMoment.exclude(["planning", "notice", "pod-wish"]),
  },
  { error: memberRefusal }
);

const TaskPath = nonEmpty.refine(
  (value) =>
    !/[\\\p{Cc}]/u.test(value) &&
    value
      .replace(/\/$/, "")
      .split("/")
      .every((part) => part && part !== "." && part !== ".."),
  "task files must name paths relative to the case checkout"
);

const PodWishWorld = z.strictObject(
  {
    ...WORLD_MEMBERS,
    moment: CaseMoment.extract(["pod-wish"]),
    role: z.enum(["architect", "implementer", "tester", "sub-owner"]),
    task: z.literal("stored"),
    taskId,
    tree: issueKey,
    phase: nonEmpty,
    taskFiles: z.array(TaskPath).nonempty(),
    observation: z.strictObject({
      kind: z.enum(POD_WISH_KINDS),
      entry: nonEmpty,
      text: nonEmpty,
      replacement: nonEmpty.optional(),
    }),
    judgeObservation: nonEmpty.optional(),
    instructions: z.strictObject({ source: nonEmpty, text: nonEmpty }),
    heavyWork: PodHeavyWork.optional(),
    served: commitId.optional(),
    pull: PULL_MEMBERS.pull.optional(),
    subOwnerPlan: PlanRequest.optional(),
  },
  { error: memberRefusal }
);

const WORLDS = [PlanningWorld, NoticeWorld, PullWorld, PodWishWorld] as const;

/** A case's world, by its moment: each moment's world holds the members that moment takes and no
 * other, so a planning world holds no pull request and every other world holds one, and a member
 * its moment does not take is refused naming it and the moment (memberRefusal). */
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
    // A world names no set, so the rule of B3's roles and fact asks of it only that it give the
    // fact wherever it gives roles (owner-cases-contracts.ts rolesAndFactFaults).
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
          "world.fact must name the one fact the case changed where world.roles gives the deployment's roles: each role, its type and the part of the issue it checks",
      });
    }
    // Acts go with a catch-up world alone, and every catch-up world names them, since its case
    // starts just before the earliest of them (refineActs holds them to the planned issues).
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
    if (
      world.moment === "pod-wish" &&
      (world.role === "sub-owner"
        ? !world.subOwnerPlan?.blocks.some(
            (block) =>
              block.type === "plan_task" &&
              block.id === world.taskId &&
              Boolean(block.attributes.owner)
          )
        : world.subOwnerPlan !== undefined)
    )
      context.addIssue({
        code: "custom",
        path: ["subOwnerPlan"],
        message: "only a sub-owner needs its recorded plan, with an owner on the replayed task",
      });
    if (world.moment === "pod-wish" && world.observation.replacement !== undefined && !world.fact)
      context.addIssue({
        code: "custom",
        path: ["fact"],
        message: "a rebuilt observation must name the one changed fact",
      });
    if (
      world.moment === "pod-wish" &&
      world.observation.kind !== "fits" &&
      world.judgeObservation === undefined
    )
      context.addIssue({
        code: "custom",
        path: ["judgeObservation"],
        message: "a memory case needs an observation for the blind judge",
      });
  });
export type CaseWorld = z.infer<typeof CaseWorld>;

/** The commit production Dispatch served at the case's time, which only a planning world names
 * (`served`): the one the stage stages the case's block schema from and a run builds its Dispatch
 * parser at; undefined where the world names none, and both come from the case's commit. */
export function servedCommit(world: CaseWorld): string | undefined {
  return world.moment === "planning" || world.moment === "pod-wish" ? world.served : undefined;
}

/** The roles the deployment defines beyond Legion's own, which only a planning world gives
 * (`roles`), or undefined where the world gives none. */
export function deploymentRoles(world: CaseWorld): DeploymentRole[] | undefined {
  return world.moment === "planning" ? world.roles : undefined;
}

/** Why a case refuses its record of its base pull request (forward-world.ts, caseBaseProblem), as
 * the world its id names reads it; planning worlds have no pull request. A merge-stacked case
 * neither stages nor runs without that record. */
function refineCaseBase(
  kase: { id: string; issue: { key: string }; world: CaseWorld },
  context: z.RefinementCtx
): void {
  if (kase.world.moment === "planning" || kase.world.moment === "pod-wish") return;
  const problem = pullBaseProblem(namedCase(kase.id)?.world, kase.issue.key, kase.world.pull);
  if (problem !== undefined)
    context.addIssue({ code: "custom", path: ["world", "pull"], message: problem });
}

/** Why a case refuses its world's `acts`: they name each planned issue (`world.plans`, else
 * `issue.key`, planning-capture.ts caseKeys) once and no other issue, since the plan of each
 * planned issue is scored and the case starts just before the earliest of their acts. */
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

/** Why a case refuses its session's `entry`, naming the member: the stage reads the task message
 * it names for every case whose `world.task` is not `catch-up` (rebuild.ts readTask), so such a
 * case names one; a catch-up case starts on the catch-up composed from its record and reads no
 * task entry of its session, so it names none. */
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

/** Why a case or a bundle refuses its `patch`: a catch-up case's owner works in the checkout of
 * main at the case's moment, which the stage checks `commit` against (rebuild.ts), and a patch
 * would move that checkout off it. */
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
    /** `entry` names the task message of a case whose `world.task` is not `catch-up`, and a
     * catch-up case names none (refineSessionEntry). */
    session: z.strictObject({ path: z.string().min(1), entry: z.string().min(1).optional() }),
    dispatchReads: z.array(ReadPath).default([]),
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
  .superRefine(refineCatchUpPatch);
export type RebuildCase = z.infer<typeof RebuildCase>;

/** The phases the head daemon's API names that its store holds no issue at (issues_phase_check),
 * so its catch-up states none. */
export const UNREPRESENTED_PHASES: ReadonlySet<string> = new Set(["unrecorded", "integrating"]);

/** The phases at which the head daemon's catch-up of an owned issue rests on a fact the world
 * does not seed, each with that fact. */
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

/** Whether `phase` is one a catch-up record holds an issue at: a phase of the head daemon's that
 * its catch-up represents and at which it rests on no fact the world does not seed. The stage
 * refuses an owned issue at any other, or at none (catch-up-capture.ts catchUpRecord). */
function isCatchUpPhase(phase: unknown): phase is string {
  return (
    typeof phase === "string" &&
    LEGION_PHASES.some((each) => each === phase) &&
    !UNREPRESENTED_PHASES.has(phase) &&
    !UNSEEDED_PHASES.has(phase)
  );
}

/** The keys among `issues` that `owner`, an issue of the tree of `root`, owns, as the head daemon's
 * TreeCatchUp lists them: the owner and record.Beneath(owner), which is every other member of a
 * root's tree, whatever each one hangs under, and the members of a child's whose parent chain
 * reaches it. */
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

/** The record of the catch-up the head's daemon writes for an owner launched at a case's moment:
 * the issues the owner owns as the daemon recorded them then, each once, with its key, title,
 * parent, tree, status and phase (WorldIssue), at a phase its catch-up states (isCatchUpPhase), the
 * root's design gates (WorldRequest's gates), and the owner issue's generation as the daemon
 * recorded it. The stage captures it (catch-up-capture.ts catchUpRecord). The owner's session
 * hands it to the label's world entry, whose catch-up of the owner is the run's task
 * (owner-cases.sh owner_cases_session). A staged bundle holds what of it the schema cannot state
 * alone as the stage writes it too (refineCatchUpRecord). */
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

/** Why a catch-up record cannot hold `entry`, a gate entry of its card, or undefined where it can:
 * the world seeds a stored row from each registered entry, which record.Store.PutGate refuses
 * without its document and version, or pending on a basis that names no approval request. */
export function gateFault(entry: WorldGate): string | undefined {
  if (!entry.unregistered && (entry.artifact === undefined || entry.version === undefined))
    return `the catch-up's ${entry.step} gate is registered and names no document or no version`;
  if (entry.pending && entry.basis?.ask === undefined)
    return `the catch-up's ${entry.step} gate is pending but names no basis approval request`;
  return undefined;
}

/** Why a staged bundle refuses its `catchUp` beyond its shape, naming the member, as
 * catch-up-capture.ts catchUpRecord refuses to write it: a gate entry no stored row can hold
 * (gateFault); an issue its owner (`world.owner`, else `issue.key`) does not own, or of another
 * tree (ownedKeys); or gates on a child owner's record. A record without the owner's issue is
 * refused by refineStagedTask. */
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

/** Why a staged bundle refuses its `task` or its `catchUp`, each naming the member: `world.task`
 * `stored` needs the stored task, and `catch-up` the record of the catch-up and no stored task,
 * since a catch-up bundle holds no text of the real session; a record goes with `catch-up`
 * alone, and holds the owner's issue (`world.owner`, else `issue.key`). */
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

/** The Job's trusted step reads `task` to check the case's role and moment against its row;
 * rebuild.ts `runStagedCase` hands it to the launcher only when `world.task` is `stored`. A bundle
 * whose `world.task` is `catch-up` holds `catchUp` in its place (refineStagedTask).
 * `withheld` names each read the stage held out of `dispatch` under the rule bet-992 (bet-992.ts
 * withheldRead), which the replay answers as uncaptured and logs as withheld. `dispatch` holds the
 * case's block schema as the answer of `GET /api/v1/schema/blocks` (block-schema.ts): the case's
 * own read of that route, else the schema file at `world.served` where the world names it, the
 * commit the run builds its parser at, else at `commit`. */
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
    withheld: z.array(ReadPath).default([]),
    dispatchReadCounts: z.boolean().optional(),
    world: CaseWorld,
  })
  .superRefine(refineCaseBase)
  .superRefine(refineActs)
  .superRefine(refineStagedTask)
  .superRefine(refineCatchUpRecord)
  .superRefine(refineCatchUpPatch);
export type StagedCase = z.infer<typeof StagedCase>;
