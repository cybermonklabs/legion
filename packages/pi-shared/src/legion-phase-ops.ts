import {
  DISPATCH_HANDOFF_BODY_MAX,
  type LegionStepRole,
  type SchemaApi,
  zodSchemaApi,
} from "@legion/contracts";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";
import {
  LEGION_PHASE_BACKWARD_TARGETS,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
  LEGION_REVIEW_EVENTS,
  LegionInstant,
  type LegionIssue,
  legionHandoffReportRules,
  legionPlanRatingLoneField,
  legionPlanRatingScale,
  legionPlanReasonRules,
  legionReviewBodyMissing,
} from "@legion/contracts/legion-api";
import { z } from "zod";
import {
  type DaemonRestartRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
} from "./daemon-client";
import { type HandoffReporter, type StepCopy, stepCopy } from "./handoff-record";

/** The claim a session registered, as the phase ops need it, and as the claim boot
 * (`legion-claim-core`) records it: its own id, the daemon's answer for tree, issue and role (one
 * of Legion's six or a role of the issue's plan, as the registration's schema reads it), the secret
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
  "submit_review",
] as const;
export type PhaseOp = (typeof PHASE_OPS)[number];

export function isPhaseOp(op: string): op is PhaseOp {
  return (PHASE_OPS as readonly string[]).includes(op);
}

function namesCheck(args: Readonly<Record<string, unknown>>): boolean {
  return args["check_opened_at"] !== undefined;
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

/** The refusal of a `head` that is no whole commit id (COMMIT_ID_PATTERN, in its words). */
const DEFECT_HEAD_REFUSAL = `report_defect's head is the whole commit id the pull request's head stood at when you saw the defect: ${COMMIT_ID_RULE_WORDS}`;

/** `report_defect`'s `head`: the head of the pull request when the role saw the defect, as the
 * daemon takes it (`DEFECT_HEAD_REQUIRED`, from the sha256-defect-heads contract entry on): a
 * whole commit id, the one rule the contracts hold Dispatch and the daemon to (COMMIT_ID_PATTERN,
 * envoy's `commitid.Valid`). A blank one is refused as missing alone (requiredString). */
const defectHead = requiredString("report_defect", "head").refine(
  (value) => value.trim() === "" || COMMIT_ID_PATTERN.test(value),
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

/** The refusal of a `report` that is no text of one JSON object. */
const REPORT_REFUSAL =
  'handoff_complete\'s report is the text of one JSON object, as {"head":"<the 40-character commit your work was done against>","note":"<what the next role needs>"} is';

/** `handoff_complete`'s `report`: the step's handoff report, which the daemon writes as the
 * phase's handoff record (`LegionHandoffCompleteRequest`'s `report`, which goes on the wire as
 * given). Its two rules are the contract's (`legionHandoffReportRules`), read here so that this
 * tool refuses exactly the reports the daemon refuses, by the field's name and before anything is
 * read or minted. */
const handoffReport = legionHandoffReportRules(z.string({ error: REPORT_REFUSAL }), {
  object: REPORT_REFUSAL,
  long: `handoff_complete's report holds at most ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes`,
});

/** The refusal of a `comments` entry the review route would refuse (`REVIEW_COMMENT_INVALID`). */
const REVIEW_COMMENT_REFUSAL =
  "submit_review's comments each give `path`, `line` (a whole number of 1 or more), `side` LEFT or RIGHT where it names one, and `body`";

/** One inline finding of `submit_review` (`LegionReviewSubmitRequest`'s `comments`), sent as
 * given. */
const reviewComment = z.strictObject(
  {
    path: z.string({ error: REVIEW_COMMENT_REFUSAL }).min(1, { error: REVIEW_COMMENT_REFUSAL }),
    line: z
      .number({ error: REVIEW_COMMENT_REFUSAL })
      .int({ error: REVIEW_COMMENT_REFUSAL })
      .min(1, { error: REVIEW_COMMENT_REFUSAL }),
    side: z.enum(["LEFT", "RIGHT"], { error: REVIEW_COMMENT_REFUSAL }).optional(),
    body: z.string({ error: REVIEW_COMMENT_REFUSAL }).min(1, { error: REVIEW_COMMENT_REFUSAL }),
  },
  { error: REVIEW_COMMENT_REFUSAL }
);

/** The refusal of a `pull_request` that names no pull request. */
const REVIEWED_PULL_REQUEST_REFUSAL =
  "submit_review's pull_request names `repo`, as owner/name, and `number`, a whole number of 1 or more";

/** `submit_review`'s `pull_request`: the pull request the review is of where it is not the grant's
 * task's own (`LegionReviewSubmitRequest`'s `pullRequest`). Which one the review may be of is the
 * daemon's to hold (`REVIEW_PULL_REQUEST_NOT_ASSIGNED`). */
const reviewedPullRequest = z.strictObject(
  {
    repo: z
      .string({ error: REVIEWED_PULL_REQUEST_REFUSAL })
      .regex(/^[^/\s]+\/[^/\s]+$/, { error: REVIEWED_PULL_REQUEST_REFUSAL }),
    number: z
      .number({ error: REVIEWED_PULL_REQUEST_REFUSAL })
      .int({ error: REVIEWED_PULL_REQUEST_REFUSAL })
      .min(1, { error: REVIEWED_PULL_REQUEST_REFUSAL }),
  },
  { error: REVIEWED_PULL_REQUEST_REFUSAL }
);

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
      report: handoffReport.optional(),
      failed_tasks: z
        .array(requiredString("handoff_complete", "failed_tasks input"))
        .min(1)
        .refine((tasks) => new Set(tasks).size === tasks.length, {
          error: "failed_tasks must name distinct implementation inputs",
        })
        .optional(),
      merged_pull_request: z
        .strictObject({
          repo: z.string().regex(/^[^/\s]+\/[^/\s]+$/),
          number: z.number().int().positive(),
          head: z.string().regex(COMMIT_ID_PATTERN),
          merge_commit: z.string().regex(COMMIT_ID_PATTERN),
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
    // A review the daemon posts as the review App and records as the claim's, which says whose it
    // is and the head it read; only an approval may say nothing (REVIEW_BODY_REQUIRED, the
    // contract's `legionReviewBodyMissing`).
    operation("submit_review", {
      event: z.enum(LEGION_REVIEW_EVENTS, {
        error: "submit_review's event is approve, request_changes or comment",
      }),
      body: z.string({ error: "submit_review's body is text" }).optional(),
      head: z
        .string()
        .regex(/^[0-9a-f]{40}$/)
        .optional(),
      comments: z.array(reviewComment, { error: REVIEW_COMMENT_REFUSAL }).optional(),
      pull_request: reviewedPullRequest.optional(),
    }).refine((args) => !legionReviewBodyMissing(args.event, args.body), {
      error: "submit_review's body is required for request_changes and comment",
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
      fields[name] = hostField(api, name, declared).optional();
    }
  }
  // Built from the options' shapes, whose keys are exactly `PhaseOpField`.
  const byField = fields as Record<PhaseOpField, z.ZodType>;
  return byField;
}

/** One field of `PhaseOpArguments`, an object's member among them, built with the host's Zod:
 * optional only where it is declared optional inside an object, since every field of the tool's
 * own object is made optional by `phaseOpParameters`. */
function hostField(api: SchemaApi<z.ZodType>, name: string, declared: z.core.$ZodType): z.ZodType {
  const field = declared instanceof z.ZodOptional ? declared.unwrap() : declared;
  if (field instanceof z.ZodString) return api.string();
  if (field instanceof z.ZodNumber) {
    // zod's own readings of the field's checks: whole or not, and its bounds, a side no check
    // bounds read as an infinity, which the host's number is given no bound for.
    const { isInt, minValue, maxValue } = field;
    return api.number({
      int: isInt,
      ...(minValue !== null && Number.isFinite(minValue) ? { min: minValue } : {}),
      ...(maxValue !== null && Number.isFinite(maxValue) ? { max: maxValue } : {}),
    });
  }
  if (field instanceof z.ZodBoolean) return api.boolean();
  if (field instanceof z.ZodArray && field.element instanceof z.ZodString) {
    return api.array(api.string(), { min: 1 });
  }
  if (field instanceof z.ZodArray) return api.array(hostField(api, name, field.element));
  if (field instanceof z.ZodObject) {
    const shape: Record<string, z.ZodType> = {};
    for (const [member, inner] of Object.entries(field.shape)) {
      const built = hostField(api, `${name}.${member}`, inner);
      shape[member] = inner instanceof z.ZodOptional ? built.optional() : built;
    }
    return api.object(shape);
  }
  if (field instanceof z.ZodEnum) {
    const [first, ...rest] = field.options.map(String);
    if (first === undefined) throw new Error(`phase op field ${name} has no values`);
    return api.enum([first, ...rest]);
  }
  throw new Error(`phase op field ${name} has a kind phaseOpParameters does not map`);
}

/** The `legion` tool's sentences on `read_record`, `read_release_records`,
 * `request_backward_move`, `report_defect`, `read_build` and `submit_review`, which a host whose
 * tool states them passes as `before` and `after` (`legionToolDescription`). */
export const PHASE_OP_SENTENCES = {
  readRecord:
    "read_record reads your issue unless you specify `issue`. " +
    "For a held issue, `heldFrom` gives the previous phase if known. `holdReason`, when present, explains the hold:\n" +
    "- `escalated`: the architect sent the issue to the controller.\n" +
    "- `task-stopped`: the owner stopped a task, or Legion stopped it because a role or model is no longer defined.\n" +
    "- `children`: the last step passed. The issue still waits for child issues or roots that depend on its approval.\n" +
    "- `plan-sinks`: Legion records several tasks with no dependencies. No task is at its merge with all the others done.\n\n" +
    "Setting a held root to `todo` restarts the held phase, with these exceptions:\n" +
    "- `task-stopped`: a missing role or model keeps the task stopped until its definition returns or the plan changes. " +
    "Otherwise `todo` restarts the task at its first step. If it never started, its gate and prerequisites still apply.\n" +
    "- `children`: setting `todo` does not lift this hold. Wait for child issues and dependent roots to finish blocking it.\n" +
    "- `plan-sinks`: the architect must register a new plan version.\n\n" +
    "Read a failed claim's `failure` for its cause, detail, time and attempt counts. " +
    "Use `submittedReviews` to tell which claim and session posted a review through the review app. " +
    "It lists reviews newest first, with each pull request, review ID, event, head and submission time. `entry` identifies the phase start the claim served.\n\n",
  readReleaseRecords:
    "read_release_records reads the deployment's pod releases, resumes and holds from `since` onward. Use an RFC 3339 timestamp. " +
    "It counts releases that suspended no role, resumes by wake kind and holds by reason. " +
    "Read `podHoursReleased` and `wokenWithinTenMinutes` for releases that suspended a role. " +
    "`wakeToFirstTurnSeconds` gives the median, 90th percentile and maximum for resumes that reached a first turn. " +
    "`heldByPause` counts wakes delayed by a project pause. Those wakes do not enter the wake-to-turn times.\n\n",
  requestBackwardMove:
    "request_backward_move returns a task to an earlier step. Set `to` to its phase and give a `reason`. " +
    "Phase workers can move only their own issue. The owning architect specifies `issue` to move a task from `accepting`. " +
    "The architect must specify `task` if multiple tasks have started steps that have not ended, or if multiple tasks are in `accepting`. " +
    "If several earlier steps have phase `step`, set `return_to` to the target step's position in the task, counting from 1. " +
    "A merger returns a failed merge only for an irreconcilable conflict or a required check that fails on the change alone. " +
    "Give both conflicting intents or the failing check's evidence in `reason`. " +
    "Use `report_defect` for other defects and continue.\n\n",
  reportDefect:
    "report_defect reports a defect on an open issue without ending your step. " +
    "Specify `issue`. A phase worker can report only on its own issue. " +
    "The implementer can report in `retro`. The merger can report in `merging`, or in `verifying` until it completes the merge. " +
    "Other workers can report during an open retro assigned to them. " +
    "The owning architect can report in `retro`, `merging` or `verifying`. " +
    "The architect can also report on a hold from `retro` or `merging`, or a hold for children before `retro`. " +
    "Before these stages, use `request_backward_move` to return work for a fix instead of filing a defect for a later change. " +
    "Put the problem and evidence in `defect` without a Dispatch decision block. " +
    "Set `head` to the pull request head where you found the defect (" +
    COMMIT_ID_RULE_WORDS +
    "). If the defect concerns a check, set `check` to its block ID. " +
    "The result gives the defect ID. Read `nextChange` to see which change carries it. " +
    "`state` is `recorded` for a new defect, `same` for a matching defect, or `joined` if a check already tracks it. " +
    "In a retro after a merge into another issue's branch or a join branch, leave requirements covered by an open sibling issue pending. " +
    "Send only the other unmet requirements to the root architect. " +
    "On `DEFECT_LIMIT_REACHED`, 20 reported defects are open. Tell the architect if one already covers this defect or can be withdrawn.\n\n",
  readBuild:
    "read_build reports the package and version this process loaded and the API contract it supports. " +
    "Cite that version instead of the version at a path on disk. " +
    "If Legion cannot read the daemon's contract, `daemonContract` is null and `daemonContractNote` explains why.\n\n",
  submitReview:
    "submit_review posts a GitHub review as the review app. Use it as the reviewer or when your step is of type review. " +
    "Set `event` to `approve`, `request_changes` or `comment`. Only `approve` may omit `body`. " +
    "For inline `comments`, give `path`, `line` starting at 1, and `body`. Set `side` to `LEFT` or `RIGHT` if needed. " +
    "Omit `pull_request` to review your task's own pull request at `LEGION_REVIEW_HEAD`, the head set when your review pane started. " +
    "When naming a pull request, give `repo` (owner/name), `number` and `head`, the full commit you read. " +
    "You can name your task's pull request, a linked pull request your task works on, or an assigned pull request. " +
    "The result gives `reviewId` and `head`. A `comment` alone does not decide a review. " +
    "When deciding a review step, submit one review per named pull request. After Legion confirms them all, call `handoff_complete` once. " +
    "If the merger only asks for a fresh approval after a base merge, submit the review without completing. " +
    "Send its link to the architect and the current worker.\n\n" +
    "On `REVIEW_HEAD_MOVED`, review the new head before submitting a new decision. For your task's default target, wait for a pane with that head. " +
    "On `GITHUB_WRITE_FAILED`, resend the same review at the same head. Legion first checks whether GitHub already posted it. " +
    "On `REVIEW_SUBMISSION_AMBIGUOUS`, check the refusal. If the review is not visible yet, retry the same review at the same head after the two-minute wait. " +
    "For different inline findings or several matches, inspect the pull request. If either remains unresolved, tell the architect and end the turn without completing.\n\n",
} as const;

/**
 * The `legion` tool's description on every host, one template: what the tool is, then `before`,
 * then `handoff_complete`'s contract, then `after`, then where a question for another role goes,
 * `envoyPublish` being the host's name for Envoy's publish tool. `before` and `after` end
 * with whitespace: the host's text for its other operations, and on
 * `read_record`, `read_release_records` and `request_backward_move` when it states them
 * (`PHASE_OP_SENTENCES`).
 */
export function legionToolDescription(host: {
  readonly envoyPublish: string;
  readonly before?: string;
  readonly after?: string;
}): string {
  return (
    "Report your assigned workflow work with `legion`. Legion starts workers and advances phases.\n\n" +
    (host.before ?? "") +
    "handoff_complete reports work on your own issue. Give `summary`: two sentences for the architect. " +
    "Legion can record your first late completion without advancing the phase. " +
    "Architects use `sign_off` for acceptance. A root architect can complete the merging task's retro if that task has no implementation step.\n\n" +
    "For step completion, testers and custom roles defined by the plan give `verdict` as `pass` or `fail`. Other roles omit `verdict`. " +
    "Include `return_to` only with `verdict: fail`. Give the target step's position in the task, counting from 1. " +
    "Without `return_to`, an ordinary failure returns to the earliest implementation step before the failed step. If there is none, the failed step runs again.\n\n" +
    "A test or review task without implementation checks the implementation tasks that supplied its work. " +
    "Follow dependencies through tasks without implementation. Stop each path at its first implementation task. " +
    "List every failed implementation task ID once in `failed_tasks`. " +
    "Legion records passes for the other inputs except those already back for a fix at the commits you checked. " +
    "If the step checks only one input, you can omit `failed_tasks` on failure. Legion then uses that input's ID. " +
    "If only the combined work fails, name an input not on main whose work can carry the fix. " +
    "The built-in `reviewer` requests changes before completing a failed review and omits `verdict`. " +
    "A review role defined by the plan uses `verdict: fail`.\n\n" +
    "Legion can return a failed input to its last implementation step if its work is not on main. " +
    "Merging into a join branch or another issue's branch does not put the work on main. " +
    "Once the repaired inputs are ready, Legion joins them and resumes the first testing or review step in that step's session. " +
    "On `FAILED_INPUTS_ON_MAIN`, tell the architect what failed on main and pass the step instead. " +
    "If you are the reviewer and the target is still open, approve it before you complete.\n\n" +
    "Before completing as a planner, put your `plan_task` blocks in `plan.md` under the owner's task block. Keep that block unchanged. " +
    "See `dispatch doc-edit --help` for plan writes. " +
    "Set each block's `parent` to `dispatch://<issue>/artifact/plan-md#b-<task>`. Use the id in your Task: line, or `default` for the project's default task. " +
    "If your task is `default` and its `:::plan_task{#default}` block is missing, create it at the top level. Use the text of your start task and omit `steps`. " +
    "Do not set `steps`, `owner` or `merges` on your subordinate blocks.\n\n" +
    "When you complete `planning`, `implementing`, `testing` or `reviewing`, send `report` as a string containing one JSON object. " +
    `The limit is ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes. ` +
    "Put the 40-character lowercase commit you worked against in `head` and add the fields your role asks for. " +
    "In a tester's report, use the head where you tested and recorded results, or the cleanup head where you recorded reused results. Do not use a newer head you did not assess. " +
    "In that report's `implementerProof`, give `verdict` (`verified` or `rejected`) and `how`. A missing implementer pass rejects its proof, not your test result. " +
    "Use `how` to explain missing or inadequate proof. " +
    "Give `failures` as entries with `check` and `evidence`; for a finding about no check, name the requirement or test in `check`. Give their count as `failed`. " +
    "Legion saves the report on the Dispatch issue and gives it to the next step. " +
    "Use the report for the phase you worked, even if the task has moved on. " +
    "A custom role defined by the plan omits `report`. The built-in planner is not a custom role. Omit `report` for a retro that runs as a phase. The tool reads the working-copy commit.\n\n" +
    "For implementation, push your working copy's `@-` to the task branch at `origin`. Set the report's `head` to that commit. " +
    "Use an open pull request at that head, or your task's own pull request with a recorded merge at that head. " +
    "A merge into a join branch or another issue's branch does not qualify. " +
    "If GitHub deleted the branch after an eligible merge, match `@-` and the report's `head` to the recorded pull request head. " +
    "If `@-` differs, preserve your newer work before following the tool's recovery instructions. " +
    "An early eligible merge keeps the ordinary steps. The previous change's merge cannot complete a new change.\n\n" +
    "If the merge task asks for a summary before submission, send it with `handoff_complete`. This records no merge. " +
    "After GitHub confirms the merge, call `handoff_complete` with only `summary` and `merged_pull_request`. " +
    "Include `repo` (owner/name), `number`, the pull request's full `head` commit and its full `merge_commit`. " +
    "Copy those values from GitHub. Legion checks the merge in GitHub before recording it. " +
    "If the answer is lost, resend the same report, not the merge. " +
    "If GitHub does not confirm the report, read the pull request again before reporting.\n\n" +
    "For a production check, copy `check_opened_at` and `look_id` from the current `Production check of <KEY>` task. " +
    "Keep the opening time's format (RFC 3339) and microseconds. `check_opened_at` selects the production check path. " +
    "Use `look_id` only with `check_opened_at`. " +
    "Use `summary` and a `verdict` of `pass`, `fail` or `pending`. Omit the step fields `report`, `return_to` and `failed_tasks`. " +
    "Report `pending` if production is not running the merge or a requirement still needs evidence from production. " +
    "Give `wake_at` as an RFC 3339 time with seconds for `pending` before the last look. " +
    "Omit `wake_at` for `pass` or `fail`, or if the task says this is the last look. " +
    "A last-look `pending` closes the check as not run. " +
    "A `pass` or `fail` closes the check. These reports complete no phase.\n\n" +
    "The daemon first checks the opening time, then the assigned role, then whether `look_id` names the current look. " +
    "Use the current look task to correct the opening time or ID. Only the assigned role can report. " +
    "On `CHECK_LOOK_NOT_SERVED`, use the production-check fields if you serve a look in `verifying`. " +
    "In `done`, the daemon accepts a completion without `check_opened_at` only from the assigned retro agent.\n\n" +
    "For a retro after the close or beside the merge, the assigned agent sends `summary` without `verdict` or `report`. " +
    `To rate the plan, send both \`plan_rating\` and \`plan_reason\`. Use an integer from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST} and a nonblank reason of up to ${PLAN_REASON_MOST} characters. ` +
    "Legion records the rating on retro completion. It ignores valid ratings on other steps and production checks. A merge report accepts no rating. " +
    "A retro report may omit the rating. If you also have a phase to complete, include the rating to select the retro report. " +
    "A root architect's assigned retro report takes priority with or without a rating. " +
    "If the root architect only has a `retro` phase, complete that phase instead.\n\n" +
    "If Legion refuses completion:\n" +
    "- `DISPATCH_WRITE_FAILED`: resend the same completion. `HANDOFF_RETRY_CHANGED`: resend the original report.\n" +
    "- `HANDOFF_NOT_THE_STEPS_WORKER` or `HANDOFF_NOT_CURRENT_STEP`: end the turn without completing. Legion sends any next task.\n" +
    "- `HANDOFF_STALE_ENTRY`: your completion refers to a different step start than Legion's record. Follow the refusal and end the turn without completing. " +
    "Tell the architect if the refusal says your run is ahead of the record. If a new task arrives, do its work afresh and use its normal completion fields.\n" +
    "- `HANDOFF_RUN_SUPERSEDED`: end the turn without completing and tell the architect.\n" +
    "- `PLAN_SINKS_HELD`: keep your work and end the turn. Resend the same completion after the architect registers a new plan version.\n" +
    "- `HANDOFF_NO_PULL_REQUEST`: open a pull request for repository work. If the existing one has another head, follow the refusal's commands. " +
    "Run them in the working copy named in your task. If the pull request contains your commit, complete at its head. " +
    "If your pushed commit is newer, push the empty commit the refusal asks for and complete at that new `@-`. " +
    "Ask the architect what to do if the pull request is closed.\n" +
    "- If a new change after a recorded merge only corrects an external record, follow the refusal's independent-check instructions. " +
    "Use that route only if the new change has no pull request. Send the architect the exact record, its version and your evidence. " +
    "Stop without an empty commit, an empty pull request or a completion claim.\n\n" +
    "ready_for_update answers a pod update message. Copy `round` from the message. " +
    "Treat the time in the message as your deadline. Save work in this order:\n" +
    "1. Push existing commits you want to keep to your task branch. If you are the merger, push your merge of the base too. " +
    "Push even on a kept volume: a reset or disk change can delete it.\n" +
    "2. Let your subagents and background jobs finish. Stop any that cannot finish by the deadline. Commit and push their output.\n" +
    "3. Answer with `ready_for_update`, then end your turn.\n\n" +
    "If a subagent or job finishes after your answer, commit and push its output. Answer again with the same `round` before ending that turn. " +
    "The round can end before the deadline if all roles answer, end their turns and report no running work. " +
    "If Legion keeps the pod because it finds unpushed work, push that work. An update that fixes a broken pod can replace it anyway. " +
    "The call completes no phase. Legion holds your next task until the round ends. If it replaces the pod, your session resumes there.\n\n" +
    "declare_wait names the blocker in `waiting_on` and the next wake time in `wake_at` (RFC 3339 with seconds, up to 24 hours ahead). A past time is due immediately. It does not complete the step.\n\n" +
    (host.after ?? "") +
    `Put information for the next step in your report. Ask another live role on its role topic with ${host.envoyPublish}.`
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
  /** What a completion by `role` sends beside its summary, worked out from the daemon's record of
   * the issue and the report the call gave (`findHandoffReport` with the pane's environment): the
   * report with the head it names as the commit, for the phase the daemon names for the claim's
   * completion (`completionPhase`), or `@-` and any report given where that phase writes none (a
   * role of the issue's plan included), and `@-` alone where the claim's run has left it and the
   * call gave no report. A record that names the plan's tasks hands it the claim's step
   * (`claimStep`), whose working copy and branch it reads. Throws naming the remedy when the
   * record names no `completionPhase` (a daemon before that key, a claim other than an architect's
   * that runs no run, or a claim of no task of the plan), when the issue still stands in the
   * completion's phase and the call gave no report, and when the implementer's report names no
   * head. While the issue stands in implementing, it also throws when the commit the implementer's
   * working copy stands on is not pushed to its task's branch (save at the merged head of a branch
   * GitHub deleted, `HandoffReporter`), or its report's head is not that commit. */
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

/** What a root architect's `handoff_complete` is refused with. A root architect serves no
 * production check and runs no phase but the phase retro of a run of the line before the retro of
 * no phase, which it does as the owner of a task that merges with no step of the type
 * implementation. So its completion is that phase's, where the daemon's record of the issue, read
 * for the claim, names the phase retro for it, or else the report of the retro of no phase it does
 * as that owner, which the daemon takes rated or not (its every other completion of an architect
 * is ACCEPTANCE_IS_SIGN_OFF there), and which the tool sends only while the record says the claim
 * serves that retro (`completionRetroReport`). The tool refuses a root architect's report on a
 * production check before any request (`completeHandoff`). */
const ROOT_COMPLETION_REFUSAL =
  "handoff_complete is not available to a root architect session but for the retro it does as the owner of a task that merges with no implementation step: its completion of the phase retro, where the daemon's record names that phase for this claim, or its report of a retro the record says this claim serves, sent with no check_opened_at";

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
 * `read_release_records`, the daemon's answer for `handoff_complete`, `report_defect` and
 * `submit_review`, `{}` for `request_backward_move`, this process's build and the daemon's stated
 * contract for `read_build`, and `{}` for `ready_for_update`, or `{ note }` when its branch-head
 * lookup failed. A refusal throws before any write, minting nothing and posting nothing: each
 * problem `PhaseOpArguments` finds, joined by `; `, a field the operation does not take named
 * first, then each problem with the operation's own fields, a lone plan rating or reason, a report
 * that is no JSON object or is too long, an invalid verdict, a phase call's pending, wake_at or
 * look_id without check_opened_at, a named report's return_to or handoff report, the issue a
 * completion or move names, a root architect's completion (ROOT_COMPLETION_REFUSAL: its report on
 * a production check before any request, its every other completion once its record says its
 * claim serves no retro and names no phase retro for it), or a handoff report the pane refuses.
 * A daemon refusal throws its code and sentence. Only check_opened_at selects a look report:
 * it goes straight to the daemon with no record read or commit lookup, with the look_id it gives
 * or none. Without it, the tool reads the issue's record for its claim: a completion with no
 * verdict whose record says the claim serves a retro of no phase (`completionRetroReport`), after
 * the close or beside the merge (in `merging`, or in `verifying` while the merged issue waits for
 * its close), is posted as that retro's report with no commit lookup where it carries a plan
 * rating, where the record names no phase for the claim's completion, or where a root architect
 * sends it; every other call without check_opened_at follows the step completion path and reads
 * the phase the record names for the claim's completion (`completionPhase`) to work out its
 * commit, refusing a record that names none. Neither the role, but for the root architect's, nor
 * the issue's phase decides the call's meaning. The daemon selects the call again from its own
 * snapshot, and decides the check's state, its role, whether the look id is the current look's and
 * the last-look wake rules; a plan rating is sent as given.
 */
export async function executePhaseOp(
  runtime: PhaseOpRuntime,
  input: unknown
): Promise<Readonly<Record<string, unknown>>> {
  const { daemon, claim } = runtime;
  const parsed = PhaseOpArguments.safeParse(input);
  if (!parsed.success) {
    const issues = parsed.error.issues;
    const unknownFields = issues.filter((issue) => issue.code === "unrecognized_keys");
    const fieldProblems = issues.filter((issue) => issue.code !== "unrecognized_keys");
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
      // The daemon refuses a phase completion that gives a look id (CHECK_LOOK_ID_UNEXPECTED)
      // before it refuses a return_to without the verdict fail, a pending verdict or a wake
      // (answerCompletion in the daemon's internal/api/handoff.go). So this refuses it before each
      // of those here too, the return_to just below and completeHandoff's pending verdict and wake,
      // and a call that gives a look id beside any of them is told of its look id, as the daemon
      // would tell it, without the round trip. Two checks of the tool's still come before it: the
      // form of each field (PhaseOpArguments, a return_to below 1 among them), and the issue
      // above, which is never sent.
      if (!namesCheck(args) && args.look_id !== undefined) {
        throw new Error(
          `handoff_complete's look_id reports a production check. ${LOOK_REPORT_RULE} A step's completion gives no look id.`
        );
      }
      // Only a step that failed names the step its task returns to, and the daemon refuses one on
      // any other completion (RETURN_TO_NEEDS_FAIL), so it is refused here in the same words.
      if (args.return_to !== undefined && args.verdict !== "fail") {
        throw new Error(
          "handoff_complete names return_to without the verdict fail: only the completion of a step that failed, with the verdict fail, names the step its task returns to; send it again without return_to"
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
      // The target `step` and `return_to` require custom-step support (deploymentRoleStepsContract).
      // An older daemon refuses either with a 400 and moves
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
    case "submit_review": {
      const { comments, pull_request: pullRequest } = args;
      // biome-ignore lint/complexity/useLiteralKeys: claude-envoy disallows dot access on ProcessEnv.
      const head =
        pullRequest === undefined ? (runtime.env ?? process.env)["LEGION_REVIEW_HEAD"] : args.head;
      if (pullRequest === undefined && (head === undefined || !/^[0-9a-f]{40}$/.test(head))) {
        throw new Error(
          "submit_review requires LEGION_REVIEW_HEAD, the full 40-character lower-case commit your review pane read. Use the review pane that supplies legion review-read."
        );
      }
      // The daemon posts no second review for a submission it already took, so the call is
      // retried whole while the daemon restarts, a fresh grant with each attempt.
      return retryWhileDaemonRestarts(
        "submit_review",
        async () =>
          daemon.reviewSubmit({
            grantId: await mintClaimGrant(daemon, claim),
            event: args.event,
            ...(head === undefined ? {} : { head }),
            body: args.body ?? "",
            ...(comments === undefined ? {} : { comments }),
            ...(pullRequest === undefined ? {} : { pullRequest }),
          }),
        runtime.restart
      );
    }
  }
}

/** A release woken again within this of its release is churn: the pod was given up and paid for
 * again at once (`docs/kubernetes/idle-release.md`, "Idle release"). */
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
  if (args.merged_pull_request !== undefined) {
    if (
      claim.role !== "merger" ||
      namesCheck(args) ||
      args.verdict !== undefined ||
      args.report !== undefined ||
      args.wake_at !== undefined ||
      args.failed_tasks !== undefined ||
      rating !== undefined
    ) {
      throw new Error(
        "Only the merger may report a merged_pull_request. Send only summary and merged_pull_request."
      );
    }
    const { repo, number, head, merge_commit: mergeCommit } = args.merged_pull_request;
    return daemon.handoffComplete({
      grantId: await mintClaimGrant(daemon, claim),
      summary: args.summary,
      verdict: "",
      commit: head,
      mergedPullRequest: { repo, number, mergeCommit },
    });
  }
  const rootArchitect = claim.role === "architect" && claim.issue === claim.tree;
  // Only the explicit field selects a look report. No record read chooses the call or adds a
  // handoff to it; the daemon checks the named check, its role, the look id and its last-look
  // state. A report that gives no look_id is sent as it is, so the daemon's own answer
  // (CHECK_LOOK_ID_REQUIRED, which names the current look) reaches the agent.
  if (namesCheck(args)) {
    if (rootArchitect) throw new Error(ROOT_COMPLETION_REFUSAL);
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
    if (args.report !== undefined) {
      throw new Error(
        "handoff_complete's report is a step's handoff report; a report with check_opened_at carries none"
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
  if (args.verdict === "pending") {
    throw new Error(
      `handoff_complete's pending verdict reports a production check. ${LOOK_REPORT_RULE} To complete a step, send pass or fail.`
    );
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
  // A root architect's completion is the phase retro's where the record names that phase for its
  // claim, and otherwise the report of a retro the record must say its claim serves
  // (ROOT_COMPLETION_REFUSAL).
  if (
    rootArchitect &&
    record.completionRetroReport !== true &&
    record.completionPhase !== "retro"
  ) {
    throw new Error(ROOT_COMPLETION_REFUSAL);
  }
  // A completion with no verdict, from a claim the daemon's record says serves a retro Legion runs
  // as a task of no phase (the retro after a close, or the retro beside the merge, which goes on
  // while a failed merger's claim holds the issue in merging and after the merge while the issue
  // waits in verifying for its close, as the daemon gives its task: record.RetroTaskHolds), is
  // that retro's report where it carries a rating of the plan, where the record names no phase for
  // the claim's completion, or where a root architect sends it. Neither retro writes a handoff or
  // pushes anything, so it carries no report and no commit is looked up. An unrated completion
  // from a claim whose record names a phase takes the step path below, since once the retro's
  // report is recorded that call is the agent's next phase completion, which needs the commit the
  // step path attaches (the daemon takes and ignores that commit on a retro's report).
  // Where the record names no phase, the step path could only refuse the call
  // (handoff-record's completionPhaseOf), and a root architect's claim that serves a retro of no
  // phase has no phase of its own to complete. A record that says
  // false, or says nothing, sends the call down the step path, which reads `completionPhase`
  // alone. The daemon selects the call again from its own snapshot when it arrives.
  if (
    record.completionRetroReport === true &&
    args.verdict === undefined &&
    (rating !== undefined || record.completionPhase === undefined || rootArchitect)
  ) {
    if (args.failed_tasks !== undefined) {
      throw new Error("a retro report names no failed_tasks");
    }
    if (args.report !== undefined) {
      throw new Error("a retro report carries no handoff report: send it again without report");
    }
    return daemon.handoffComplete({
      grantId: await mintClaimGrant(daemon, claim),
      summary: args.summary,
      verdict: "",
      ...rating,
    });
  }
  const report = await runtime.handoffReport(
    record.tasks === undefined ? record : { ...record, step: claimStep(runtime, record) },
    claim.role,
    args.report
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
