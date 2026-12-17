import { isLegionRole, type LegionStepRole, zodSchemaApi } from "@legion/contracts";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import {
  LEGION_PHASE_BACKWARD_TARGETS,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
  LegionInstant,
  type LegionIssue,
  legionPlanRatingLoneField,
  legionPlanRatingScale,
  legionPlanReasonRules,
} from "@legion/contracts/legion-api";
import { z } from "zod";
import {
  type DaemonRestartRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
} from "./daemon-client";
import {
  type HandoffRecordFields,
  type HandoffReporter,
  type StepCopy,
  stepCopy,
} from "./handoff-record";

/** The claim a session registered, as the phase ops need it, and as the claim boot
 * (`legion-claim-core`) records it: its own id, the daemon's answer for tree, issue and role (one
 * of Legion's six or a role of the deployment, as the registration's schema reads it), the secret
 * every grant is minted with, and the claim token and launch generation the routes that name the
 * claim itself rather than a grant — `claims/ready`, `claims/turn-outcome`,
 * `claims/ready-for-update` — carry. The token and the secret are the pair the claim routes
 * authenticate a pod by, and they stay in this process: nothing writes either to disk. */
export interface ClaimCapability {
  readonly sessionID: string;
  readonly tree: string;
  readonly issue: string;
  readonly role: LegionStepRole;
  readonly secret: string;
  readonly claimToken: string;
  readonly generation: number;
  /** The task agents the registration answered with (`LegionRegistration.promptAgents`), which
   * the session's own capability measurements check its discovered agents against long after the
   * boot returned. `bootLegionClaim` is this field's only producer, and every claim in production
   * carries the list: `packages/claude-envoy/src/legion-claim.ts`, the other host that records a
   * claim, records what that boot hands it. It is optional because a reader that finds no value
   * has a defined answer — it measures against no prompt agents — so a claim built without it,
   * which only a test does, is read rather than refused. */
  readonly promptAgents?: readonly string[];
}

/**
 * A phase worker's operations on the daemon's role-local workflow surface, which every host's
 * `legion` tool serves: pi-legion's (`packages/pi-legion/src/tools.ts`, beside the architect's and
 * the controller's operations) and claude-envoy's MCP tool (`packages/claude-envoy/src/legion-tool.ts`).
 */
export const PHASE_OPS = [
  "read_record",
  "read_release_records",
  "handoff_complete",
  "request_backward_move",
  "ready_for_update",
  "declare_wait",
  "read_build",
  "report_defect",
] as const;
export type PhaseOp = (typeof PHASE_OPS)[number];

export function isPhaseOp(op: string): op is PhaseOp {
  return (PHASE_OPS as readonly string[]).includes(op);
}

function namesCheck(args: Readonly<{ check_opened_at?: string | undefined }>): boolean {
  return args.check_opened_at !== undefined;
}

/** A string field `op` requires: present, and not blank. The value is passed on as it was sent. */
const requiredString = (op: PhaseOp, field: string) => {
  const message = `${op} requires ${field}`;
  return z.string({ error: message }).refine((value) => value.trim() !== "", { error: message });
};

/** A string field `op` requires in the RFC 3339 form the route takes, refused here by the op's
 * own name with message rather than as the request schema's parse failure; a blank one is
 * refused as missing alone (requiredString). The form is the contract's `LegionInstant`, read
 * here so that this tool refuses exactly the strings the daemon's decode refuses:
 * `z.iso.datetime({ offset: true })` is not it, since it takes `2026-11-06T10:00Z`, which Go's
 * `time.Time` refuses, and the agent would then get the daemon's generic invalid-body answer
 * instead of the message below. */
const rfc3339String = (op: PhaseOp, field: string, message: string) =>
  requiredString(op, field).refine(
    (value) => value.trim() === "" || LegionInstant.safeParse(value).success,
    { error: message }
  );

/** `read_release_records`' window: the instant it reads from (`LegionReleaseRecordsRequest`'s
 * `since`). */
const windowStart = rfc3339String(
  "read_release_records",
  "since",
  "read_release_records' since is an RFC 3339 time, as 2026-11-02T09:00:00Z is"
);

/** `handoff_complete`'s `wake_at`: when the checking agent asks to be woken for its next look
 * (`LegionHandoffCompleteRequest`'s `wakeAt`, which is what goes on the wire). */
const nextLook = rfc3339String(
  "handoff_complete",
  "wake_at",
  "handoff_complete's wake_at is an RFC 3339 time, as 2026-11-02T09:00:00Z is"
);

/** The named production check, exactly the instant the look task supplies. */
const checkOpening = rfc3339String(
  "handoff_complete",
  "check_opened_at",
  "handoff_complete's check_opened_at is the RFC 3339 time, with seconds, its look task names"
);

/** The refusal of a `head` that is not the 40 lower-case hex characters of a full commit. */
const DEFECT_HEAD_REFUSAL =
  "report_defect's head is the 40-character lower-case commit the pull request's head stood at when you saw the defect";

/** `report_defect`'s `head`: the head of the pull request when the role saw the defect, as the
 * daemon takes it (`DEFECT_HEAD_REQUIRED`): a full commit in lower-case hex. A blank one is
 * refused as missing alone (requiredString). */
const defectHead = requiredString("report_defect", "head").refine(
  (value) => value.trim() === "" || /^[0-9a-f]{40}$/.test(value),
  { error: DEFECT_HEAD_REFUSAL }
);

/** The refusal of a `check` that is blank or no string. */
const DEFECT_CHECK_REFUSAL = "report_defect's check is the block id of one of the issue's checks";

/** `handoff_complete`'s `look_id`: the secret id of the look a report is of, which only that look's
 * task gives (`LegionHandoffCompleteRequest`'s `lookId`, which goes on the wire). A blank one is
 * refused as missing (requiredString); any other value is the daemon's to compare. */
const lookID = requiredString("handoff_complete", "look_id");

/** The sentence each refusal of a step's completion that carries a production check's field gives:
 * what a report of a look sends instead. */
const LOOK_REPORT_RULE = "Send check_opened_at and look_id from the task of the look.";

/** The refusal of a `plan_rating` that is not one of the scale's whole numbers. */
const PLAN_RATING_REFUSAL = `handoff_complete's plan_rating is a whole number from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST}`;

/** `handoff_complete`'s `plan_rating`: the rating of the plan the issue ran, which the agent that
 * does the retro gives in the completion that ends the retro, from 1 (the plan cost the work) to 5
 * (the plan fit the work) (`LegionHandoffCompleteRequest`'s `planRating`, which goes on the wire).
 * The scale is the contract's own (`legionPlanRatingScale`), which the contract test holds to the
 * daemon's. */
const planRating = legionPlanRatingScale(
  z.number({ error: PLAN_RATING_REFUSAL }),
  PLAN_RATING_REFUSAL
);

/** The most characters of a `plan_reason` as this tool's sentences write it: 2,000, the contract's
 * `LEGION_PLAN_REASON_MAX`. */
const PLAN_REASON_MOST = LEGION_PLAN_REASON_MAX.toLocaleString("en-US");

/** The refusal of a `plan_reason` that is missing or blank. */
const PLAN_REASON_REQUIRED = "handoff_complete requires plan_reason";

/** `handoff_complete`'s `plan_reason`: why the plan earned its rating (`planReason` on the wire). A
 * blank one is refused as missing, blank as the daemon's strings.TrimSpace reads it rather than by
 * JavaScript's trim, which the tool's other fields read (requiredString), and that refusal is its
 * only one; a reason that is not blank holds at most `LEGION_PLAN_REASON_MAX` characters, counted
 * in code points as the daemon counts them. Both are the contract's rules
 * (`legionPlanReasonRules`), read here so that this tool refuses exactly the reasons the daemon
 * refuses, by the field's name rather than as the request schema's parse failure; the daemon's
 * case golden holds the two to each other. */
const planReason = legionPlanReasonRules(z.string({ error: PLAN_REASON_REQUIRED }), {
  blank: PLAN_REASON_REQUIRED,
  long: `handoff_complete's plan_reason holds at most ${PLAN_REASON_MOST} characters`,
});

/** `op`'s `return_to`: the step of the issue's running task that a step that failed, or a move
 * back, names for its task to return to, by its place in the task, 1 for its first (the
 * `returnTo` of `LegionHandoffCompleteRequest` and of `LegionPhaseBackwardRequest`, which goes on
 * the wire). Anything else is refused naming the operation. */
function returnTo(op: "handoff_complete" | "request_backward_move") {
  const error = `${op}'s return_to is a whole number of 1 or more: the place of a step of your task, 1 for its first`;
  return z.number({ error }).int({ error }).min(1, { error });
}

/** The refusal of a `task` on `request_backward_move` that is no task id: not a string, or blank. */
const BACKWARD_TASK_REFUSAL =
  "request_backward_move's task must be the non-blank id of a task of the issue's plan";

/** The refusal of the fields `refused` that `op` does not take: each named, then once the fields
 * `op` takes (`takes`), so the agent's next call can be right. The one wording every `legion`
 * tool refuses an unknown field in, a phase op's and pi-legion's own operations' alike. */
export const unknownFieldsRefusal = (
  op: string,
  refused: readonly string[],
  takes: readonly string[]
): string =>
  [
    ...refused.map((field) => `${op} does not accept field "${field}"`),
    `it takes ${takes.length === 0 ? "none" : takes.join(", ")}`,
  ].join("; ");

/** One operation's arguments: `op` and `shape`, and nothing else. */
const operation = <Op extends PhaseOp, Shape extends z.ZodRawShape>(op: Op, shape: Shape) =>
  z.strictObject(
    { op: z.literal(op), ...shape },
    {
      error: (issue) =>
        issue.code === "unrecognized_keys"
          ? unknownFieldsRefusal(op, issue.keys, Object.keys(shape))
          : undefined,
    }
  );

/**
 * The phase ops' arguments, `op` choosing the operation: what `executePhaseOp` accepts on every
 * host, refusing a call whole before any daemon request, each problem named in the tool's error.
 */
export const PhaseOpArguments = z.discriminatedUnion(
  "op",
  [
    // The issue whose record it answers, the caller's own when the call names none: a worker
    // reads the issue it works far more often than another, and its own key is one the daemon
    // already told it (its claim), so making it say that key again only refused first calls.
    operation("read_record", {
      issue: z
        .string({ error: "read_record's issue is an issue key, as LEGION-208 is" })
        .optional(),
    }),
    operation("read_release_records", {
      since: windowStart,
    }),
    operation("declare_wait", {
      waiting_on: requiredString("declare_wait", "waiting_on"),
      wake_at: rfc3339String(
        "declare_wait",
        "wake_at",
        "declare_wait's wake_at must be an RFC 3339 time with seconds"
      ),
    }),
    operation("handoff_complete", {
      summary: requiredString("handoff_complete", "summary"),
      // A completion is always of the caller's own issue, which the claim names, so the call
      // need not name it. One that names it anyway is taken; one that names another issue is
      // refused in executePhaseOp, before any daemon request.
      issue: z
        .string({ error: "handoff_complete's issue is an issue key, as LEGION-208 is" })
        .optional(),
      verdict: z
        .enum(["pass", "pending", "fail"], {
          error: "handoff_complete's verdict is pass, pending or fail",
        })
        .optional(),
      wake_at: nextLook.optional(),
      check_opened_at: checkOpening.optional(),
      look_id: lookID.optional(),
      plan_rating: planRating.optional(),
      plan_reason: planReason.optional(),
      return_to: returnTo("handoff_complete").optional(),
      failed_tasks: z
        .array(requiredString("handoff_complete", "failed_tasks input"))
        .min(1)
        .refine((tasks) => new Set(tasks).size === tasks.length, {
          error: "failed_tasks must name distinct implementation inputs",
        })
        .optional(),
    })
      // A rating of the plan carries its reason, and the daemon takes neither alone
      // (PLAN_RATING_INPUT, the contract's `legionPlanRatingLoneField`): one without the other is
      // refused with the call's other problems, naming the one missing.
      .refine(
        (args) => legionPlanRatingLoneField(args.plan_rating, args.plan_reason) !== "rating",
        {
          error:
            "handoff_complete names plan_rating without plan_reason: send the rating of the plan with one sentence of why, the two together",
        }
      )
      .refine(
        (args) => legionPlanRatingLoneField(args.plan_rating, args.plan_reason) !== "reason",
        {
          error: `handoff_complete names plan_reason without plan_rating: send the reason with the rating of the plan, a whole number from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST}, the two together`,
        }
      ),
    operation("request_backward_move", {
      // The issue the move names: an architect's move names the issue it returns from accepting
      // (its grant serves its whole tree, and the daemon takes the move only on an issue that
      // architect owns); a phase worker's leaves it out, or names its own. Which is the
      // executor's to hold, by the claim's role.
      issue: z
        .string({ error: "request_backward_move's issue is an issue key, as LEGION-208 is" })
        .optional(),
      to: z.enum(LEGION_PHASE_BACKWARD_TARGETS, {
        error: (issue) =>
          typeof issue.input === "string" && issue.input.trim() !== ""
            ? `request_backward_move's to is one of ${LEGION_PHASE_BACKWARD_TARGETS.join(", ")}`
            : "request_backward_move requires to",
      }),
      reason: requiredString("request_backward_move", "reason"),
      // The step the move returns to, by its place in the task: the daemon takes the place and
      // refuses a `to` that is not the phase that step runs as.
      return_to: returnTo("request_backward_move").optional(),
      // The task of the issue's plan the move is of (entry 20261130093045, owner-acts-task): an
      // architect names the task it returns from accepting where two or more tasks of the issue
      // each have a step that started and has not ended (entry 20261214162916) or two or more stand
      // at accepting, and a phase worker may name the task of its own step. The daemon judges it
      // (TASK_REQUIRED, TASK_NOT_AT_PHASE, TASK_NOT_GRANTS); a blank one is refused here.
      task: z
        .string({ error: BACKWARD_TASK_REFUSAL })
        .refine((value) => value.trim() !== "", { error: BACKWARD_TASK_REFUSAL })
        .optional(),
    }),
    // The signal carries one field of the agent's: the round its update message named, which the
    // daemon takes the answer for and no other. The claim says who answers, and the plugin
    // resolves the branch head it reports.
    operation("ready_for_update", { round: requiredString("ready_for_update", "round") }),
    // `read_build` takes no field: it reports this process's own build and asks the daemon for
    // the contract it states, and names no issue.
    operation("read_build", {}),
    // A defect of the change of `issue`, found once its task's last step passed: what is wrong
    // with its evidence, the head the pull request stood at when the role saw it, and the check it
    // is about where it is about one. Which roles may report on which issue is the daemon's to
    // hold (DEFECT_CALLER_NOT_ALLOWED), so the issue is sent as named.
    operation("report_defect", {
      issue: requiredString("report_defect", "issue"),
      defect: requiredString("report_defect", "defect"),
      head: defectHead,
      check: z
        .string({ error: DEFECT_CHECK_REFUSAL })
        .refine((value) => value.trim() !== "", { error: DEFECT_CHECK_REFUSAL })
        .optional(),
    }),
  ],
  {
    error: (issue) =>
      issue.code === "invalid_union" ? `op is one of ${PHASE_OPS.join(", ")}` : undefined,
  }
);

/** Every key a member of a union has. */
type KeysOf<T> = T extends unknown ? keyof T : never;

/** The fields the phase ops take, every op's but `op` itself. */
export type PhaseOpField = Exclude<KeysOf<z.input<typeof PhaseOpArguments>>, "op">;

/**
 * The fields of `PhaseOpArguments` as a host declares them in its `legion` tool's one object
 * schema, where `op` chooses the operation: each field once, optional, built with the host's Zod
 * (`zod`: Oh My Pi's `pi.zod`, whose converter reads only schemas its own Zod built, or
 * claude-envoy's), keyed by name so a host lays them out in the order its schema lists them. A
 * field of a kind this does not map throws, so a new field is mapped on purpose.
 */
export function phaseOpParameters(zod: unknown): Record<PhaseOpField, z.ZodType> {
  const api = zodSchemaApi(zod);
  const fields: Record<string, z.ZodType> = {};
  for (const option of PhaseOpArguments.options) {
    for (const [name, declared] of Object.entries(option.shape)) {
      if (name === "op") continue;
      const field = declared instanceof z.ZodOptional ? declared.unwrap() : declared;
      if (field instanceof z.ZodString) fields[name] = api.string().optional();
      else if (field instanceof z.ZodNumber) {
        // zod's own readings of the field's checks: whole or not, and its bounds, a side no check
        // bounds read as an infinity, which the host's number is given no bound for.
        const { isInt, minValue, maxValue } = field;
        fields[name] = api
          .number({
            int: isInt,
            ...(minValue !== null && Number.isFinite(minValue) ? { min: minValue } : {}),
            ...(maxValue !== null && Number.isFinite(maxValue) ? { max: maxValue } : {}),
          })
          .optional();
      } else if (field instanceof z.ZodBoolean) fields[name] = api.boolean().optional();
      else if (field instanceof z.ZodArray && field.element instanceof z.ZodString) {
        fields[name] = api.array(api.string(), { min: 1 }).optional();
      } else if (field instanceof z.ZodEnum) {
        const [first, ...rest] = field.options.map(String);
        if (first === undefined) throw new Error(`phase op field ${name} has no values`);
        fields[name] = api.enum([first, ...rest]).optional();
      } else throw new Error(`phase op field ${name} has a kind phaseOpParameters does not map`);
    }
  }
  // Built from the options' shapes, whose keys are exactly `PhaseOpField`.
  const byField = fields as Record<PhaseOpField, z.ZodType>;
  return byField;
}

/** The `legion` tool's sentences on `read_record`, `read_release_records`,
 * `request_backward_move`, `report_defect` and `read_build`, which a host whose tool states them
 * passes as `before` and `after` (`legionToolDescription`). */
export const PHASE_OP_SENTENCES = {
  readRecord:
    "read_record returns the record of `issue` from the daemon's record route for that issue, your own issue when you leave `issue` out. " +
    "A held issue names in `heldFrom` the phase the hold took it out of, and in `holdReason` why it is held when its hold has a reason: " +
    "`escalated` (its architect sent it to the controller), `task-stopped` (its owner stopped its task with stop_task) or `children` (it " +
    "waits, after its last step passed, for the issues beneath it, the roots that rest on its approval or its open Dispatch children). " +
    "`holdReason` may also be `fix`: the issue waits for the fix of its task that runs now. " +
    "It is held from the phase of a step beside the fix that failed, or once its last step passed, and goes on when the fix ends. " +
    "Or it is `ci`: the issue waits, after its last step passed, until each check a CI job runs passes at its head. " +
    "While a fix runs, the record names it in `fix`: its task, step, failed check and head, and `dir`, its working copy. " +
    "A failed claim carries `failure`: the " +
    "`cause` word for what failed it, the `detail` sentence beside that word, `at`, when it failed, and " +
    "`attempts`, the four counts it failed with. A todo written on a held root releases the hold and starts " +
    "that phase again, as the architect's retry_or_escalate with retry does, but a root held `task-stopped` starts its task again at its " +
    "first step (a task that never started waits for its gate and its line, as any task does before its first step), and a root held " +
    "`children` stays held until none of those holds it any longer. Neither a todo on a held root nor retry_or_escalate ends a hold of `fix` or " +
    "`ci`: a retry or an escalation is refused FIX_RUNNING or CI_PENDING, and a todo keeps the hold. " +
    "To act on a `ci` hold before CI passes, send the issue back with request_backward_move. ",
  readReleaseRecords:
    "read_release_records returns this deployment's idle-release records from `since` (an RFC 3339 time) on, read with this session's own claim: " +
    "every release, resume and hold the daemon recorded, and over them the counts of releases, of the releases among them that suspended no " +
    "role, of resumes by wake kind and of holds by reason, the pod-hours released, the share of releases woken again within ten minutes, and " +
    "the median, 90th percentile and maximum seconds from a wake to the woken role's first turn. A wake that a project pause held is " +
    "counted as `heldByPause` and left out of those seconds, since its wait measures the pause. A release that suspended no role is woken by " +
    "nothing, so the pod-hours released and the woken share count the releases that suspended a role alone. ",
  requestBackwardMove:
    "request_backward_move returns an issue to an earlier phase (`to`, `reason`, `return_to`, `task`). A phase worker moves its own issue. " +
    "Beside a running fix, any other move back moves nothing now: the issue is held `fix` until the fix ends. " +
    "The implementer's move while it runs the fix is the fix's failure. " +
    "It ends the fix failed, and the task returns to `to`, a step before the fix's, once the step beside it ends. " +
    "The architect that owns an issue in accepting moves it, named by `issue`, back to the phase of an earlier step of its task; `task` names the task, and an architect's move that names none is refused TASK_REQUIRED, naming the tasks, where two or more tasks of the issue each have a step that started and has not ended, or two or more stand at accepting. " +
    "A move back counts no review round: only a review's request for changes or the fail of a step of the type review counts one. " +
    "A move to `step` goes to the one earlier step that runs as `step`. Where two do, `return_to` names the one, by its place in the task. ",
  reportDefect:
    "report_defect (`issue`, `defect`, `head`, and `check` where the defect is about a check) records a defect of the change of `issue`, found once its task's last step passed: " +
    "`defect` says what is wrong, with its evidence, `head` is the 40-character lower-case commit the pull request's head stood at when you saw it, " +
    "and `check` is the block id of the issue's check it is about; the answer is the defect's id, whether the daemon `recorded` it, found it the " +
    "`same` as one it holds or `joined` it to one, and `nextChange`, the change that will carry it, and the call moves no phase, so go on with your step. " +
    "The daemon refuses it before the issue's last step passed (DEFECT_BEFORE_LAST_STEP), from a role or an issue that may not report it " +
    "(DEFECT_CALLER_NOT_ALLOWED), with no text, one too long or one holding a decision block (DEFECT_TEXT_REQUIRED, DEFECT_TEXT_TOO_LONG, " +
    "DEFECT_TEXT_DECISION_BLOCK), with no head or one that is no full lower-case commit (DEFECT_HEAD_REQUIRED), with a check that is no block id " +
    "(DEFECT_CHECK_INVALID), on an issue that closed (DEFECT_ISSUE_CLOSED), in a tree that lingers after it left the workflow (TREE_LINGERING), " +
    "on an issue that already holds twenty open reported defects (DEFECT_LIMIT_REACHED: withdraw one or fold this into one that stands), " +
    "for a key that is no issue key (INVALID_ISSUE) and for an issue it has not recorded (ISSUE_NOT_FOUND); each refusal records nothing. ",
  readBuild:
    "read_build reports the build this process runs: the plugin package and version the process loaded, and the contract that build speaks. " +
    "It also reports the contract the daemon states on its answer to the health route. " +
    "That contract is null where the daemon stated none, where the daemon refused the health route and where no answer reached this process at all, and a note of its own says which. " +
    "The two numbers can differ, and the answer shows both. " +
    "Report the version this call answers, never the one at the plugin's path on the image. " +
    "In a pod, an Oh My Pi role relaunched onto the daemon's contract loads the build that relaunch installed under the role's own state home, " +
    "and a Claude Code role installs no plugin: it loads its pod image's own claude-envoy. " +
    "read_build reads no project state. ",
} as const;

/**
 * What a worker whose completion is refused HANDOFF_STALE_ENTRY does, word for word the text the
 * daemon ends that refusal with (`StaleEntryInstruction` in
 * `packages/daemon/internal/intake/facts.go`), so the worker reads one instruction in its tool and
 * in the refusal. The daemon's golden test writes its constant to
 * `packages/contracts/fixtures/daemon-api/stale-entry.json`, and `legion-phase-ops.test.ts` holds
 * the description below to that file.
 */
export const STALE_ENTRY_INSTRUCTION =
  "End this turn without completing. The task of the entry the phase is on is owed to this claim, and the daemon sends it by itself. " +
  "That task is work of its own: do what it asks at the head it names and complete it with a new handoff record, never this completion's " +
  "record. A commit you pushed that already does the new task's work stands: the new handoff names it, and you push no new commit for it";

/**
 * The `legion` tool's description on every host, one template: what the tool is, then `before`,
 * then `handoff_complete`'s contract, then `after`, then where a question for another role goes,
 * `envoyPublish` being the host's name for Envoy's publish tool. `before` and `after` are whole
 * sentences, each ending in a space: the host's sentences on its other operations, and on
 * `read_record`, `read_release_records` and `request_backward_move` when it states them
 * (`PHASE_OP_SENTENCES`).
 */
export function legionToolDescription(host: {
  readonly envoyPublish: string;
  readonly before?: string;
  readonly after?: string;
}): string {
  return (
    "Perform the workflow operation the Legion daemon assigned this role. The daemon advances phases; this tool cannot spawn workers. " +
    (host.before ?? "") +
    "handoff_complete (phase workers alone: the daemon refuses an architect's completion, with ACCEPTANCE_IS_SIGN_OFF where nothing else refuses it first, since an architect accepts with sign_off, the architect's own operation, and no architect runs on Claude Code; " +
    "the daemon accepts a completion only from the role working the current step of its task, from the implementer of the task's running fix, " +
    "or a role's first completion of the phase it left, which it records and which moves nothing, " +
    "and the checking role's report that gives `check_opened_at` and `look_id`, or the report of the retro Legion runs after the close or beside the merge, which only the retro's agent makes) reports this phase complete: `summary` (two sentences for the " +
    "architect). Use `verdict` only on a production check report, pass, pending or fail, and on the completion of a step of a role of the deployment or of the issue's plan, pass|fail (STEP_VERDICT_REQUIRED). " +
    "The completion of a step of Legion's own roles carries no verdict (VERDICT_NOT_TAKEN), but for the tester's, which its `test` record decides. " +
    "Where that record carries the check states serial Dispatch stores on it, Dispatch's check states at the tested commit decide the testing move: send no verdict, and name the tested head, which the daemon requires while the issue stands in testing (TESTED_HEAD_REQUIRED). " +
    "Where it carries none, the Dispatch that wrote it publishes no check states, so your verdict decides: send pass or fail (TESTER_VERDICT_REQUIRED). " +
    "A completion the daemon recorded before it took serials, sent again naming the same record, is answered HANDOFF_ALREADY_RECORDED: that completion stands. " +
    "A tester may name `return_to`, the position of an earlier step of the task, starting at 1. " +
    "Where the check states decide, the daemon uses it only if the checks fail; where your verdict decides, name it only with the fail. A role of the deployment or of the issue's plan names it only with the verdict fail (RETURN_TO_NEEDS_FAIL). " +
    "Without it, the task returns to the first implementation step before the step that failed, and stops where there is none. " +
    "The daemon refuses a position below 1 (INVALID_RETURN_TO) or a step the task cannot return to (RETURN_REFUSED). " +
    "Beside a running fix, a failed step moves nothing now: the issue is held `fix`, and the fix's end decides where the task goes. " +
    "A testing or review step in a task with no implementer attests its implementation inputs. A failed report names every failed input " +
    "with `failed_tasks`, a list of task ids; all other inputs passed that read. A multi-input failure without identities is refused " +
    "(FAILED_TASKS_REQUIRED). Legion returns only those inputs to their last implementation step, then rejoins and asks this step to read again in its existing session. " +
    "A tester may name `failed_tasks` too, as it names `return_to`: with no verdict where the checks decide, and with the fail alone where its verdict decides (FAILED_TASKS_NEED_FAILURE). " +
    "Before completing a planning, implementing, testing or reviewing phase, write a handoff record on the " +
    "Dispatch issue with `dispatch handoff-write --issue <issue> --phase <plan|implement|test|review> --body-file <file>`. " +
    "This call reads from Dispatch the newest record your session wrote of the phase the daemon's record names for your claim's completion (`completionPhase`), the phase you work or, once the issue has moved on, the one your run left, " +
    "and reports it with `commit`, the head that record's body names " +
    "(`head`, the 40-character lower-case commit the work it reports was done against); in implementing, the implementer's must be the commit its " +
    "working copy stands on, `@-`, pushed to its task's branch at origin (`legion/<issue>@origin` for the task that holds the issue's own branch), so push the branch first. " +
    "The merger's completion and a step of a role of the deployment or of the issue's plan report the commit the working copy stands on. " +
    "A run that started before this release keeps the phase retro before the merge. Its completion also reports that commit. " +
    "A phase you left with no record of yours, or with an implement record naming no head, reports that commit too. " +
    "This call refuses, posting nothing, a record of the issue that names no `completionPhase` for your claim (upgrade the daemon where it is older than that key; a newer daemon names none where your claim runs no run of the issue), a planning, implementing, testing or reviewing phase you work with no record of yours, or a Dispatch that does not answer. " +
    "In implementing it refuses an implement record naming no head, an implementer's `@-` not yet on that branch at origin, or an implement record whose head is not that pushed `@-`. " +
    "Once the daemon records the task's pull request merged and GitHub deleted its branch, a completion whose `@-` is the merged head and whose record names it is not refused for that, and one whose `@-` is another commit is refused naming that head. " +
    "That deleted-branch exception permits completion of the merged work, not resolution of a next change without its own pull request. " +
    "While a fix runs, the implementer's completion is the fix's, taken at implementing whatever phase the issue stands in. " +
    "This call then reads `@-` and its task's branch at origin in `fix.dir`, its working copy, and refuses a fix with no `dir`. " +
    "This call sends a tester's `test` record as it stands, in testing too, and relays the daemon's answer. Each refusal names the remedy. " +
    "A production check report gives `check_opened_at` and `look_id`. " +
    "Copy both from the task of its look, the `Production check of <KEY>` task. " +
    "`check_opened_at` is the RFC 3339 opening time in that task. Keep its stored microseconds unchanged. " +
    "`look_id` is the look id in that task. Only that task gives the look id. " +
    "Only `check_opened_at` selects a check report. Without it, the tool prepares a phase completion unless it sends a retro report: a completion with `plan_rating` and no `verdict` whose record says your claim serves a retro (`completionRetroReport`). " +
    "In `done`, the daemon refuses a call without `check_opened_at` unless the claim serves a retro (CHECK_LOOK_NOT_SERVED). " +
    "In `verifying`, it refuses a call without `check_opened_at` from a claim that serves a look (CHECK_LOOK_NOT_SERVED). " +
    "A step's completion gives no `look_id`. This tool refuses a step's completion that gives one. " +
    "A report carries its verdict and its summary. It carries no handoff and no commit. This tool reads no record first. " +
    "A pending report gives `wake_at` when it asks for another look. " +
    "The daemon examines a report in this order and refuses it at the first problem: " +
    "1. CHECK_NOT_OPEN: no open check matches `check_opened_at`. " +
    "2. CHECK_ROLE_MISMATCH: the check is the check of another role. " +
    "3. CHECK_LOOK_ID_REQUIRED: the report gives no `look_id`. " +
    "4. CHECK_LOOK_NOT_OPEN: the `look_id` is not the id of the current look. " +
    "Then the daemon refuses a wake on a pass, a fail or the last look (CHECK_WAKE_UNEXPECTED). " +
    "It refuses a pending on any other look without a wake (CHECK_WAKE_REQUIRED). A report ends no phase. " +
    `The completion that ends the retro carries \`plan_rating\` (a whole number from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST}) and \`plan_reason\`. ` +
    "The daemon refuses missing or invalid ratings (PLAN_RATING_REQUIRED, PLAN_RATING_INPUT), and ratings outside retro (PLAN_RATING_UNEXPECTED). " +
    "The report of a retro that Legion runs after the issue's close, or beside the merge, carries `summary`, `plan_rating` and `plan_reason` and no `verdict`, and is sent as that retro's report only when the daemon's record says your claim serves that retro: " +
    "it needs no handoff and no commit, and the daemon refuses it when that retro is not open (RETRO_NOT_OPEN) or is another agent's (RETRO_AGENT_MISMATCH). " +
    "The daemon refuses " +
    "HANDOFF_SESSION_MISMATCH (another session wrote the record), HANDOFF_NOT_NEW (the record is the one you named for your previous phase: " +
    "write this phase's handoff), HANDOFF_NOT_THE_STEPS_WORKER (another claim of your role works the step: end this turn without " +
    "completing), " +
    "HANDOFF_STALE_ENTRY (this completion is of a phase entry behind the one your role's phases row names, because the phase was entered " +
    `again while your turn ran, and nothing was recorded. ${STALE_ENTRY_INSTRUCTION}), the implementer's completion of implementing with no open ` +
    "pull request on its task's branch (`legion/<issue>` for the task that holds the issue's own branch) and none recorded " +
    "merged, or with the open one at another head than its commit (HANDOFF_NO_PULL_REQUEST: for an open one at another head, which " +
    "the refusal names, with `<copy>` your task's working copy (the directory the `Working copy:` line of your task names, " +
    '`"$LEGION_WORKSPACE"` for the task that holds the issue\'s own branch) and `<branch>` its branch: when that head holds your ' +
    "commit, `jj -R <copy> git fetch`, then `jj -R <copy> new <branch>@origin`, write the handoff with `head` set to it and " +
    "complete again; when your commit is newer, GitHub did not move the pull request onto your push, so carry it with an empty " +
    "commit of your own (`jj -R <copy> new --no-edit --insert-after @- -m '<issue>: carry the pull request to the pushed commit'`), " +
    "push it and complete at that new `@-` with a handoff that names it; one naming a closed pull request is the architect's to " +
    "decide). " +
    "For repository work with no own open or eligible merged pull request, open a new one and complete there. " +
    "For a next change after a retained predecessor merge, with no own pull request and only an external record corrected, " +
    "send the architect the exact changed record, its version and evidence. Stop without an empty commit, empty pull request or completion claim. " +
    "The refusal's message names that route's steps, the independent results included. " +
    "The previous merge does not authorize this completion. " +
    "A change's own pull request merged before `merging` keeps the ordinary task steps. " +
    "A refused completion moves nothing. Follow its remedy. Complete again only when that remedy calls for completion. " +
    "HANDOFF_STALE_ENTRY also refuses a completion of a fix that runs no more: it changed nothing, and its words name the fix. " +
    "ready_for_update answers the daemon's update message on this issue's pod: `round` is the round id that message names, and the " +
    "daemon takes your answer for that round alone. " +
    "The merger pushes the merge of the base it made. " +
    "Push every commit you want kept to your task's branch " +
    "first; beside a running fix, push them to your own branch beside the fix, which your task names, and not to your task's branch. " +
    "Then let each subagent and each background job that you started finish, or stop it. Commit and push what it made " +
    "before you answer. The daemon replaces the pod and its disk when the round ends. A kept volume stays with its Sandbox " +
    "through the round, but a reset or a change of its disk shape still deletes it, so push first there too. If the daemon " +
    "finds work that origin does not hold, it keeps the pod and says so; push that work. A round over a drift that breaks the " +
    "pod replaces the pod anyway. The round ends at the moment the message " +
    "names. It can end earlier, once every role has answered, no role is in a turn and each role's last report names no running " +
    "subagent or background job. No answer delays that moment, and the end of a turn is no answer. If a subagent or a background " +
    "job finishes after you answer, commit and push what it made. Then call ready_for_update again with the same round. " +
    "The call ends no phase. The daemon holds your next task until your process comes back on the new pod, in this same session. " +
    (host.after ?? "") +
    `What a later phase needs goes in your handoff; a question for another live role goes to its role topic with ${host.envoyPublish}.`
  );
}

/** The plugin build one process loaded, as its host's own `package.json` names it: the package
 * `name`, its `version`, and the daemon API contract that build speaks (`daemonContract`: the
 * `legion.daemonApiVersion` a pack writes, which the client states on every request as
 * `pluginContract` and `read_build` answers beside the daemon's own). It is the host's manifest
 * and never a path on the image: an Oh My Pi role's relaunch onto the daemon's contract installs
 * the plugin pair fresh under the role's state home, so the build at `/opt/legion/pi-legion` is
 * another one. A Claude Code role in a pod installs no plugin, and its build is its image's own
 * claude-envoy. */
export interface PluginBuild {
  readonly name: string;
  readonly version: string;
  readonly pluginContract: number;
}

/** The three values of `PluginBuild` read off one host's manifest. `pi-shared` imports no
 * manifest and is bundled into both plugins, so each host calls this with the `package.json` it
 * imported and its own directory, the `from` of `daemonContract`
 * (`packages/pi-legion/src/tools.ts`, `packages/claude-envoy/src/legion-tool.ts`). It throws
 * where `daemonContract` does: a manifest that names no contract outside a checkout. */
export function pluginBuildOf(
  manifest: PluginManifest & { readonly name: string; readonly version: string },
  from: string
): PluginBuild {
  return {
    name: manifest.name,
    version: manifest.version,
    pluginContract: daemonContract(manifest, from),
  };
}

export interface PhaseOpRuntime {
  readonly daemon: LegionDaemonClient;
  readonly claim: ClaimCapability;
  /** The build this process loaded, which `read_build` answers with (`pluginBuildOf`). */
  readonly build: PluginBuild;
  /** The pane's own issue and working-copy environment. */
  readonly env?: NodeJS.ProcessEnv;
  /** What a completion by `role` reports beside its summary, read from the daemon's record of the
   * issue (`findHandoffReport` with the pane's environment and Dispatch): the newest record the
   * session wrote of the phase the daemon names for the claim's completion (`completionPhase`),
   * or `@-` alone where that phase writes none (a role of the deployment or the issue's plan
   * included), where the claim's run has left it and Dispatch holds none of it, or where the
   * implementer's record of a phase it left names no head. A record that names the plan's tasks
   * hands it the claim's step (`claimStep`), whose working copy and branch it reads. Throws naming
   * the remedy when the record names no `completionPhase` (a
   * daemon before that key, a claim other than an architect's that runs no run, or a claim of no
   * task of the plan), when the issue still stands in the completion's phase and its claim's run
   * has no handoff record, or when Dispatch does not answer. While the issue stands in
   * implementing, it also throws when the implementer's record names no head, the commit its
   * working copy stands on is not pushed to its task's branch (save at the merged head of a branch
   * GitHub deleted, `HandoffReporter`), or its record's head is not that commit. A tester's `test`
   * record goes as it stands in testing too; `handoff-record.ts` documents the daemon's refusals
   * of such a completion. The record's `dir`, where given, is the directory the report is found
   * in, in place of the pane's workspace and the step's working copy: a running fix's working
   * copy (the issue record's `fix.dir`). */
  readonly handoffReport: HandoffReporter;
  /** The head of the step's branch at origin the `ready_for_update` signal reports
   * (`findPushedBranchHead` with the pane's environment): `""` when the branch is not there. A
   * throw, like a failure to read the issue's record or to find the step's working copy before it
   * (`claimStep`), leaves the head out of the signal, which is still sent, and the message goes to
   * the agent in the answer's `note`. */
  readonly branchHead: (step: StepCopy) => Promise<string>;
  readonly onWaitDeclared?: (id: string) => void | Promise<void>;
  /** How `handoff_complete` waits out a daemon restart (`retryWhileDaemonRestarts`): the host's
   * sentence to the agent, and a test's clock. */
  readonly restart?: DaemonRestartRetry;
  /** The clock `read_release_records` measures a release the daemon has not resumed yet against,
   * `Date` itself unless a test hands it another. */
  readonly now?: () => Date;
}

/** A grant for one write of the claim's session, minted on `/grants`' session form with the
 * claim's secret: every write of the `legion` tool posts a fresh one with its request. */
export async function mintClaimGrant(
  daemon: LegionDaemonClient,
  claim: ClaimCapability
): Promise<string> {
  const { grantId } = await daemon.grant({
    sessionId: claim.sessionID,
    secret: claim.secret,
    tree: claim.tree,
    issue: claim.issue,
  });
  return grantId;
}

/** One issue's record, read from the record route (`LegionDaemonClient.record`), which answers
 * about two kilobytes where the whole-project body answers megabytes, with the claim's own
 * credential, its token and secret, which every state read presents (daemon API contract entry
 * 20261130025255). The words for an issue the daemon records nothing of are the ones
 * `read_record` answered while it read the project. `claim`, a claim token, asks the record for
 * the completion metadata of that claim: the phase its completion is of (`completionPhase`) and
 * whether it serves a retro of no phase (`completionRetroReport`). Every other refusal of the
 * route throws as it came. */
async function recordFrom(
  daemon: LegionDaemonClient,
  reader: ClaimCapability,
  issue: string,
  claim?: string
): Promise<LegionIssue> {
  const record = await daemon.record(issue, claim === undefined ? { reader } : { reader, claim });
  if (record === undefined) throw new Error(`The daemon has no record for ${issue}`);
  return record;
}

function claimStep(runtime: PhaseOpRuntime, record: LegionIssue): StepCopy {
  return stepCopy(
    runtime.env ?? { LEGION_ISSUE: runtime.claim.issue },
    record,
    runtime.claim.claimToken
  );
}

/** `fields` as the implementer's completion of a running fix reports them: at implementing, the
 * step the fix runs again, whatever phase the issue or the claim's step stands at, and read in the
 * fix's own working copy `dir` (`HandoffReportInput.dir`), on the step's branch. The phase of the
 * claim's completion stays the daemon's (`completionPhase`). */
function fixFields(fields: HandoffRecordFields, dir: string): HandoffRecordFields {
  return {
    ...fields,
    phase: "implementing",
    ...(fields.step === undefined ? {} : { step: { ...fields.step, phase: "implementing" } }),
    dir,
  };
}

/** What a root architect's `handoff_complete` is refused with, unless it carries `plan_rating`
 * and `plan_reason`: the report of the retro it does as the owner of a task that merges with no
 * step of the type implementation, which the daemon takes as that retro's completion and judges
 * (its every other completion of an architect is ACCEPTANCE_IS_SIGN_OFF there). */
const ROOT_COMPLETION_REFUSAL =
  "handoff_complete is not available to a root architect session, which runs no phase, but for the report of the retro it does as the owner of a task that merges with no implementation step, which carries plan_rating and plan_reason";

/** The three words `read_build` answers under `daemonContractNote`, where `daemonContract` is
 * null: the daemon answered the health route and stated no contract, which a daemon older than
 * the header does; the daemon answered the route and refused it; or no answer reached this
 * process at all, which is what a daemon that is down or unreachable leaves. */
const DAEMON_STATED_NO_CONTRACT = "the daemon stated no contract";
const DAEMON_REFUSED_ROUTE = "the daemon refused the health route";
const DAEMON_DID_NOT_ANSWER = "the daemon did not answer at all";

/** The contract the daemon states on its answer to the health route, with the word for an
 * answer that carries no number. `daemonContract` throws on a refusal and on the transport
 * failure of a daemon that is down, which is the moment a role most needs to know which build
 * it runs, so both are answered as the note, and the note says which of the two happened: the
 * package name, the version and this build's own contract need no request and are reported
 * whatever the daemon does. */
async function statedDaemonContract(
  daemon: LegionDaemonClient
): Promise<{ readonly contract: number | null; readonly note: string | null }> {
  let stated: number | undefined;
  try {
    stated = await daemon.daemonContract();
  } catch (error) {
    // The route is read without a schema, so the client raises no contract error for it: the
    // daemon answered and refused (`LegionDaemonApiError`, which carries the status), or the
    // request reached no answer at all and the transport threw.
    return {
      contract: null,
      note: error instanceof LegionDaemonApiError ? DAEMON_REFUSED_ROUTE : DAEMON_DID_NOT_ANSWER,
    };
  }
  return stated === undefined
    ? { contract: null, note: DAEMON_STATED_NO_CONTRACT }
    : { contract: stated, note: null };
}

/** `read_build`: the package name, the version and the contract of the build this process
 * loaded, and the contract the daemon states on its answer to the health route, null where it
 * states none or does not answer, with `daemonContractNote` saying which. The three local
 * values need no request. Every claim session reaches it through `executePhaseOp`, and the
 * controller's session, which holds no claim, calls it here
 * (`packages/pi-legion/src/tools.ts`). */
export async function readBuild(runtime: {
  readonly daemon: LegionDaemonClient;
  readonly build: PluginBuild;
}): Promise<Readonly<Record<string, unknown>>> {
  const stated = await statedDaemonContract(runtime.daemon);
  return {
    plugin: runtime.build.name,
    version: runtime.build.version,
    pluginContract: runtime.build.pluginContract,
    daemonContract: stated.contract,
    daemonContractNote: stated.note,
  };
}

/**
 * Runs one phase op and answers its JSON result: `{ record }` for `read_record`, of the issue it
 * names or of the claim's own when it names none, the window's records and their counts for
 * `read_release_records`, the daemon's answer for `handoff_complete` and for `report_defect`,
 * `{}` for `request_backward_move`, this process's build and the daemon's stated contract for
 * `read_build`, and `{}` for `ready_for_update`, or `{ note }` when its branch-head lookup
 * failed. A refusal throws before any write, minting nothing and posting nothing: each problem
 * `PhaseOpArguments` finds, joined by `; `, a field the operation does not take named first,
 * then a root architect's completion that carries no plan_rating and plan_reason (one that
 * carries both is the report of the retro it does as an owner, which goes on to the daemon),
 * then each problem with the operation's own fields, a lone plan rating or reason, an invalid
 * verdict, the issue a completion or move names, a phase completion's look_id or wake_at, a verdict
 * on a phase completion of one of Legion's own roles, a return_to from neither a tester nor a role
 * of the deployment's fail, a named report's return_to, or a refused handoff report.
 * A daemon refusal throws its code and sentence. Only check_opened_at selects a look report:
 * it goes straight to the daemon with no record or commit lookup, with the look_id it gives or
 * none. Without it, the tool reads the issue's record for its claim: a completion carrying a plan
 * rating and no verdict whose record says the claim serves a retro of no phase
 * (`completionRetroReport`), after the close or beside the merge (in `merging`, or in `verifying`
 * while the merged issue waits for its close), is posted as that retro's report with no handoff or
 * commit lookup, and refuses return_to and failed_tasks before posting; every other call without
 * check_opened_at follows the step completion path and reads the phase the record names for the
 * claim's completion (`completionPhase`) to find its handoff, refusing a record that names none.
 * Neither the role nor the issue's phase decides the call's meaning. The daemon selects the call
 * again from its own snapshot, and decides the check's state, its role, whether the look id is the
 * current look's and the last-look wake rules; a plan rating is sent as given.
 */
export async function executePhaseOp(
  runtime: PhaseOpRuntime,
  input: unknown
): Promise<Readonly<Record<string, unknown>>> {
  const { daemon, claim } = runtime;
  const parsed = PhaseOpArguments.safeParse(input);
  const issues = parsed.success ? [] : parsed.error.issues;
  const unknownFields = issues.filter((issue) => issue.code === "unrecognized_keys");
  const fieldProblems = issues.filter((issue) => issue.code !== "unrecognized_keys");
  const rootCompletion =
    typeof input === "object" &&
    input !== null &&
    "op" in input &&
    input.op === "handoff_complete" &&
    claim.role === "architect" &&
    claim.issue === claim.tree &&
    !(
      "plan_rating" in input &&
      input.plan_rating !== undefined &&
      "plan_reason" in input &&
      input.plan_reason !== undefined
    );
  if (rootCompletion) {
    throw new Error(
      [...unknownFields.map((issue) => issue.message), ROOT_COMPLETION_REFUSAL].join("; ")
    );
  }
  if (!parsed.success) {
    throw new Error([...unknownFields, ...fieldProblems].map((issue) => issue.message).join("; "));
  }
  const args = parsed.data;
  switch (args.op) {
    case "read_record": {
      const named = args.issue?.trim() ?? "";
      const issue = named !== "" ? named : claim.issue;
      return { record: await recordFrom(daemon, claim, issue) };
    }
    case "read_release_records":
      return releaseRecords(runtime, args.since);
    case "declare_wait": {
      const answer = await daemon.declareWait({
        claimToken: claim.claimToken,
        sessionId: claim.sessionID,
        secret: claim.secret,
        waitingOn: args.waiting_on,
        wakeAt: args.wake_at,
      });
      await runtime.onWaitDeclared?.(answer.wait.id);
      return answer;
    }
    case "handoff_complete": {
      // The claim names the one issue a completion reports, so an `issue` in the call is only
      // checked against it and never sent: one naming another issue is refused here, before the
      // record is read or a grant minted.
      const named = args.issue?.trim() ?? "";
      if (named !== "" && named !== claim.issue) {
        throw new Error(
          `handoff_complete reports this session's own issue ${claim.issue}; leave issue out, or name ${claim.issue}, not ${named}`
        );
      }
      // A phase completion gives no look id. Refuse it before other phase fields, as the daemon does.
      if (!namesCheck(args) && args.look_id !== undefined) {
        throw new Error(
          `handoff_complete's look_id reports a production check. ${LOOK_REPORT_RULE} A step's completion gives no look id.`
        );
      }
      // A role of the deployment or of the issue's plan reports its step pass or fail, which the
      // daemon holds to those two (STEP_VERDICT_REQUIRED). A tester reports one where its `test`
      // record carries no check states serial, which only the daemon's read of that record tells,
      // so its verdict goes to the daemon to judge (TESTER_VERDICT_REQUIRED, VERDICT_NOT_TAKEN).
      // No other phase completion carries a verdict.
      const deploymentRole = !isLegionRole(claim.role);
      if (
        !namesCheck(args) &&
        args.verdict !== undefined &&
        !deploymentRole &&
        claim.role !== "tester"
      ) {
        throw new Error(
          `VERDICT_NOT_TAKEN: A step of Legion's own roles completes with no verdict. For a production check report: ${LOOK_REPORT_RULE}`
        );
      }
      // A tester's pass or fail goes to the daemon, which reads its `test` record and takes it
      // where that record carries no check states serial (TESTER_VERDICT_REQUIRED) and refuses it
      // where it does (VERDICT_NOT_TAKEN). A pending is neither, so no record can take it.
      if (!namesCheck(args) && claim.role === "tester" && args.verdict === "pending") {
        throw new Error(
          `TESTER_VERDICT_REQUIRED: A tester's phase completion takes no pending: where its test record carries a check states serial, send no verdict; where it carries none, send pass or fail. For a production check report: ${LOOK_REPORT_RULE}`
        );
      }
      if (
        !namesCheck(args) &&
        args.return_to !== undefined &&
        claim.role !== "tester" &&
        !(deploymentRole && args.verdict === "fail")
      ) {
        throw new Error(
          "RETURN_TO_NEEDS_FAIL: Only a tester's phase completion, or the fail of a role of the deployment or of the issue's plan, can name return_to."
        );
      }
      // The rating of the plan is built here, where the call was parsed: `PhaseOpArguments`' pair
      // refines hold the two fields together, so this is where the two become the one value the
      // completion carries, under the daemon's names, or nothing.
      const { plan_rating: planRating, plan_reason: planReason } = args;
      const rating =
        planRating === undefined || planReason === undefined
          ? undefined
          : { planRating, planReason };
      // Retried whole while the daemon restarts: the record, the handoff report and a fresh grant
      // are read again on each attempt. A repeat never applies twice, but it cannot tell a landed
      // attempt from a refused one (the daemon records both under the completion's key), so its
      // refusal is passed on, marked as possibly following an applied attempt.
      return retryWhileDaemonRestarts(
        "handoff_complete",
        () => completeHandoff(runtime, args, rating),
        runtime.restart
      );
    }
    case "request_backward_move": {
      // An architect's grant serves its whole tree, so its move names the issue it returns from
      // accepting. A phase worker's grant names its own issue, the only one it may move, so its
      // request leaves `issue` out; one naming another issue is refused here, as the daemon would
      // (ISSUE_NOT_GRANTS).
      let issue: string | undefined;
      if (claim.role === "architect") {
        const named = args.issue?.trim() ?? "";
        if (named === "") {
          throw new Error("request_backward_move requires issue");
        }
        issue = named;
      } else {
        const named = args.issue?.trim() ?? "";
        if (named !== "" && named !== claim.issue) {
          throw new Error(`a phase worker moves only its own issue ${claim.issue}, not ${named}`);
        }
      }
      // The target `step` and `return_to` arrived with the daemon's steps of a deployment's roles
      // (deploymentRoleStepsContract's entry). An older daemon refuses either with a 400 and moves
      // nothing: `step` as `INVALID_PHASE`, and `returnTo` as a body with an unknown field. So the
      // move is sent as asked, and that refusal is the answer the caller reads.
      await daemon.phaseBackward({
        grantId: await mintClaimGrant(daemon, claim),
        to: args.to,
        reason: args.reason,
        ...(issue === undefined ? {} : { issue }),
        ...(args.return_to === undefined ? {} : { returnTo: args.return_to }),
        ...(args.task === undefined ? {} : { task: args.task.trim() }),
      });
      return {};
    }
    case "ready_for_update": {
      // The claim authenticates the signal, as it does `claims/ready`: no grant is minted. The
      // round is the agent's own word, read from the update message it answers, and the daemon
      // takes the answer for that round alone — an answer for a round its claim has left is
      // refused naming both. The head is the plugin's to resolve: the head at origin of the branch
      // of the claim's step, which the issue's record names (`claimStep`), and a branch not yet on
      // the remote is left out. A record the daemon does not answer, a step whose working copy
      // cannot be found, and a workspace whose jj cannot answer leave it out too, and the worker
      // is told so: the round ends before its bound only once every claim of the pod has answered,
      // no turn runs and no claim's activity report holds it (the daemon's `roundEnd.holding`), so
      // a worker whose lookup fails must still be able to answer. The daemon verifies no head, so
      // the missing one costs the record a line and the round nothing.
      let head = "";
      let failure: string | undefined;
      try {
        const record = await recordFrom(daemon, claim, claim.issue);
        head = await runtime.branchHead(claimStep(runtime, record));
      } catch (error) {
        failure = error instanceof Error ? error.message : String(error);
      }
      await daemon.readyForUpdate({
        claimToken: claim.claimToken,
        sessionId: claim.sessionID,
        secret: claim.secret,
        generation: claim.generation,
        round: args.round,
        ...(head === "" ? {} : { head }),
      });
      // The answer names the signal the daemon has and the head it misses, and carries the
      // lookup's own message, so the worker can repair what it names.
      return failure === undefined
        ? {}
        : {
            note:
              "The daemon has your ready_for_update signal. The signal reports no branch head, " +
              "because the branch-head lookup (the issue's record, your step's working copy and " +
              "branch, then jj) failed. The daemon checks no head, so your signal " +
              "counts without one. Repair what the lookup's message names before your next jj " +
              `command. The lookup said: ${failure}`,
          };
    }
    case "report_defect":
      // A report moves no phase, so it answers the daemon's answer and nothing closes the
      // session's phase input. The claim's grant serves its own issue, an architect's its whole
      // tree; which issue a role may report on is the daemon's to hold.
      return daemon.reportDefect({
        grantId: await mintClaimGrant(daemon, claim),
        issue: args.issue,
        defect: args.defect,
        head: args.head,
        ...(args.check === undefined ? {} : { check: args.check }),
      });
    case "read_build":
      // The one read of this operation, and it asks for no project state: the health route,
      // read for its `Legion-Daemon-Contract` header alone (`LegionDaemonClient.daemonContract`
      // parses no body, so a daemon whose health body this build cannot read still answers the
      // number). The build is the host's own manifest, passed in at the tool.
      return readBuild(runtime);
  }
}

/** A release woken again within this of its release is churn: the pod was given up and paid for
 * again at once (`docs/kubernetes.md`, "Idle release"). */
const WOKEN_SOON_MS = 10 * 60 * 1000;

/** How many rows of each `key`, the key's own order kept. */
const countedBy = <Row>(
  rows: readonly Row[],
  key: (row: Row) => string
): Readonly<Record<string, number>> => {
  const counts: Record<string, number> = {};
  for (const row of rows) counts[key(row)] = (counts[key(row)] ?? 0) + 1;
  return counts;
};

/** The nearest-rank percentile of `sorted`, ascending: the smallest value `share` of the rows
 * are at or below. Null for no rows, which is a window nothing was measured in rather than a
 * zero. */
const percentile = (sorted: readonly number[], share: number): number | null =>
  sorted.length === 0 ? null : (sorted[Math.max(Math.ceil(share * sorted.length), 1) - 1] ?? null);

/**
 * `read_release_records`: the window's records from the daemon, with the numbers a report of the
 * deployment's idle release is written from, so an agent counts nothing itself. The claim's own
 * token and secret authenticate the read, as every other claim route is authenticated, and they
 * never leave this process.
 *
 * A release that suspended no role is known by the empty `roles` list the record already carries:
 * every release of the rule that reclaims an issue pod no claim can use is one, and so is the
 * rare idle release whose stops suspended nobody. No role of it is ever woken, so nothing records
 * when its issue's pod came back, and the three measurements of a release's life leave it out.
 * `counts.releases` counts every release and `counts.releasesSuspendingNoRole` counts these.
 *
 * `podHoursReleased` is how long the released pods were gone: from each release that suspended a
 * role to the first wake of its pod, and to `asOf` for one nothing has woken yet, since that pod
 * is gone now. A pod's roles wake one resume each, so the first of them ends the release. A
 * resume names the release it ended, except a wake a project pause held, which names none
 * (`release` 0, `PodRecords.TakePodWake` in `packages/daemon/internal/store/wake_take.go`). A held
 * wake therefore ends every release of its issue that came before it, where no resume that names the
 * release came sooner: a pod released before a pause and woken during it would otherwise be
 * charged to `asOf` at every read, for ever. The release ends at the wake's own moment, which is
 * when the pod was wanted again. The pod stays gone from there until the project runs again, and
 * that time is the pause's, as the wake's seconds to its first turn are. A release that
 * suspended no role is charged nothing, because charging it that way would bill the fleet from
 * its moment to the moment of every later read, for ever, though an operator's retry may have
 * rebuilt the pod a minute later.
 * `wokenWithinTenMinutes` counts the releases a wake followed that soon, a held wake as any
 * other, the churn of releasing a pod that was wanted again at once, over the releases that
 * suspended a role alone: a release no wake can reach belongs in neither half of that share,
 * which it would otherwise lower for ever. `wakeToFirstTurnSeconds` measures each resume no pause
 * held that the daemon has seen a first turn for, `withoutFirstTurn` counting the rest of the
 * resumes no pause held, and reports the nearest-rank median and 90th percentile and the
 * maximum; it reads the resume rows, of which a release that suspended no role has none, so it
 * leaves those releases out by its own shape. A resume that carries `pause` is a wake a project
 * pause held (`api.ResumeRecord`): it waited until the project ran again, so its seconds to the
 * first turn would measure the pause and not the pod's return. `heldByPause` counts those
 * resumes, and they are in neither `measured` nor `withoutFirstTurn`.
 */
async function releaseRecords(
  runtime: PhaseOpRuntime,
  since: string
): Promise<Readonly<Record<string, unknown>>> {
  const { claim } = runtime;
  const records = await runtime.daemon.releaseRecords({
    claimToken: claim.claimToken,
    secret: claim.secret,
    since,
  });
  const asOf = runtime.now?.() ?? new Date();
  const wokenAt = new Map<number, number>();
  const heldWakes = new Map<string, number[]>();
  for (const resume of records.resumes) {
    const at = Date.parse(resume.at);
    // A wake a pause held names no release, so it is kept under its issue for the releases of
    // that issue below.
    if (resume.pause !== undefined) {
      const held = heldWakes.get(resume.issue);
      if (held === undefined) heldWakes.set(resume.issue, [at]);
      else held.push(at);
      continue;
    }
    if (resume.release === 0) continue;
    const first = wokenAt.get(resume.release);
    if (first === undefined || at < first) wokenAt.set(resume.release, at);
  }
  let releasedMs = 0;
  let wokenSoon = 0;
  let suspendedNoRole = 0;
  for (const release of records.releases) {
    // The empty role list is the whole mark of a release no wake can reach, so it is counted
    // here and measured nowhere.
    if (release.roles.length === 0) {
      suspendedNoRole += 1;
      continue;
    }
    const from = Date.parse(release.at);
    let woken = wokenAt.get(release.id);
    for (const at of heldWakes.get(release.issue) ?? []) {
      if (at >= from && (woken === undefined || at < woken)) woken = at;
    }
    releasedMs += Math.max((woken ?? asOf.getTime()) - from, 0);
    if (woken !== undefined && woken - from <= WOKEN_SOON_MS) wokenSoon += 1;
  }
  const wakeable = records.releases.length - suspendedNoRole;
  let heldByPause = 0;
  let withoutFirstTurn = 0;
  const waits: number[] = [];
  for (const resume of records.resumes) {
    // A wake a project pause held is counted here and measured nowhere, whether or not its
    // first turn has come: its wait is the pause's.
    if (resume.pause !== undefined) heldByPause += 1;
    else if (resume.firstTurnAt === undefined) withoutFirstTurn += 1;
    else waits.push((Date.parse(resume.firstTurnAt) - Date.parse(resume.at)) / 1000);
  }
  waits.sort((one, other) => one - other);
  const whole = (value: number | null) => (value === null ? null : Math.round(value));
  return {
    since,
    asOf: asOf.toISOString(),
    releases: records.releases,
    resumes: records.resumes,
    holds: records.holds,
    counts: {
      releases: records.releases.length,
      releasesSuspendingNoRole: suspendedNoRole,
      resumes: records.resumes.length,
      resumesByKind: countedBy(records.resumes, (resume) => resume.kind),
      holds: records.holds.length,
      holdsByReason: countedBy(records.holds, (hold) => hold.reason),
    },
    podHoursReleased: Math.round((releasedMs / 3_600_000) * 100) / 100,
    wokenWithinTenMinutes: {
      releases: wokenSoon,
      share: wakeable === 0 ? 0 : Math.round((wokenSoon / wakeable) * 1000) / 1000,
    },
    wakeToFirstTurnSeconds: {
      measured: waits.length,
      withoutFirstTurn,
      heldByPause,
      median: whole(percentile(waits, 0.5)),
      p90: whole(percentile(waits, 0.9)),
      max: whole(waits.at(-1) ?? null),
    },
  };
}

/** The rating of the plan a completion carries, under the daemon's names: the two together, which
 * `PhaseOpArguments` takes only together. */
interface PlanRatingGiven {
  readonly planRating: number;
  readonly planReason: string;
}

/** One attempt of `handoff_complete` (`executePhaseOp`'s doc comment), with the rating of the plan
 * the call gave, or none. */
async function completeHandoff(
  runtime: PhaseOpRuntime,
  args: Extract<z.infer<typeof PhaseOpArguments>, { op: "handoff_complete" }>,
  rating: PlanRatingGiven | undefined
): Promise<Readonly<Record<string, unknown>>> {
  const { daemon, claim } = runtime;
  // Only the explicit field selects a look report. No record read chooses the call or adds a
  // handoff to it; the daemon checks the named check, its role, the look id and its last-look
  // state. A report that gives no look_id is sent as it is, so the daemon's own answer
  // (CHECK_LOOK_ID_REQUIRED, which names the current look) reaches the agent.
  if (namesCheck(args)) {
    if (args.verdict === undefined) {
      throw new Error(
        "handoff_complete with check_opened_at names a verdict of pass, pending or fail"
      );
    }
    if (args.return_to !== undefined) {
      throw new Error(
        "handoff_complete's return_to names the step a failed step's task returns to; a report with check_opened_at names none"
      );
    }
    if (args.failed_tasks !== undefined) {
      throw new Error(
        "failed_tasks identifies failed implementation inputs of a step, not a production check"
      );
    }
    if (args.wake_at !== undefined && args.verdict !== "pending") {
      throw new Error(
        "handoff_complete names wake_at and no look follows a pass or fail; send it again without a time"
      );
    }
    return daemon.handoffComplete({
      grantId: await mintClaimGrant(daemon, claim),
      summary: args.summary,
      verdict: args.verdict,
      checkOpenedAt: args.check_opened_at,
      ...(args.look_id === undefined ? {} : { lookId: args.look_id }),
      ...(args.wake_at === undefined ? {} : { wakeAt: args.wake_at }),
      ...rating,
    });
  }
  // The daemon refuses a phase completion that carries a wake (CHECK_WAKE_UNEXPECTED); this says
  // so without the round trip.
  if (args.wake_at !== undefined) {
    throw new Error(
      `handoff_complete's wake_at reports a production check. ${LOOK_REPORT_RULE} A step's completion carries no wake.`
    );
  }
  // The record is read for the claim, so it carries that claim's completion metadata: whether the
  // claim serves a retro of no phase (`completionRetroReport`) and the phase its completion is of
  // (`completionPhase`), which the report below reads.
  const record = await recordFrom(daemon, claim, claim.issue, claim.claimToken);
  // A completion carrying a rating of the plan and no verdict, from a claim the daemon's record
  // says serves a retro Legion runs as a task of no phase (the retro after a close, or the retro
  // beside the merge, which goes on while a failed merger's claim holds the issue in merging and
  // after the merge while the issue waits in verifying for its close, as the daemon gives its task:
  // record.RetroTaskHolds), is that retro's report. Neither retro writes a handoff or pushes
  // anything, so no record or commit is looked up. The descriptor is read before any phase is asked
  // for and names no phase: a record that says false, or says nothing, sends the call down the step
  // path below, which reads `completionPhase` alone. The daemon selects the call again from its own
  // snapshot when it arrives.
  if (record.completionRetroReport === true && rating !== undefined && args.verdict === undefined) {
    if (args.return_to !== undefined) {
      throw new Error("RETURN_TO_NEEDS_FAIL: A retro report names no return step.");
    }
    if (args.failed_tasks !== undefined) {
      throw new Error("a retro report names no failed_tasks");
    }
    return daemon.handoffComplete({
      grantId: await mintClaimGrant(daemon, claim),
      summary: args.summary,
      verdict: "",
      ...rating,
    });
  }
  // The record and the commit are found before the grant is minted. A fix runs the task's first
  // implementation step again beside the step the task stands at, in a working copy of its own (the
  // record's `fix`): while one runs, the implementer's completion is the fix's, so its report is
  // the implementing step's, found in the fix's directory and never in the pane's workspace or the
  // step's working copy, where `@-` is another step's. A fix the daemon names no directory for
  // cannot be reported, and is refused before anything is minted or posted.
  const fields: HandoffRecordFields =
    record.tasks === undefined ? record : { ...record, step: claimStep(runtime, record) };
  const fix = record.fix;
  const fixes = claim.role === "implementer" && fix !== undefined;
  if (fixes && fix.dir === undefined) {
    throw new Error(
      `${claim.issue} runs a fix, and the daemon names no directory of its working copy, so handoff_complete cannot find the fix's report; nothing was posted; tell the architect`
    );
  }
  const report = await runtime.handoffReport(
    fixes && fix.dir !== undefined ? fixFields(fields, fix.dir) : fields,
    claim.role
  );
  return daemon.handoffComplete({
    grantId: await mintClaimGrant(daemon, claim),
    summary: args.summary,
    verdict: args.verdict ?? "",
    ...report,
    ...rating,
    ...(args.return_to === undefined ? {} : { returnTo: args.return_to }),
    ...(args.failed_tasks === undefined ? {} : { failedTasks: args.failed_tasks }),
  });
}
