import {
  DISPATCH_HANDOFF_BODY_MAX,
  DISPATCH_KEY_PATTERN,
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
  LEGION_PHASES,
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
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import {
  type DaemonRestartRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
} from "./daemon-client";
import {
  type HandoffReporter,
  type StepCopy,
  stepCopy,
  taskReportStepCopy,
} from "./handoff-record";
import { type TaskReportIdentity, TaskReportStore } from "./task-report-store";

export interface ClaimCapability {
  readonly sessionID: string;
  readonly tree: string;
  readonly issue: string;
  readonly role: LegionStepRole;
  readonly secret: string;
  readonly claimToken: string;
  readonly generation: number;
  readonly promptAgents?: readonly string[];
}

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
  const { check_opened_at: openedAt } = args;
  return openedAt !== undefined;
}

const requiredString = (op: PhaseOp, field: string) => {
  const message = `${op} requires ${field}`;
  return z.string({ error: message }).refine((value) => value.trim() !== "", { error: message });
};

const rfc3339String = (op: PhaseOp, field: string, message: string) =>
  requiredString(op, field).refine(
    (value) => value.trim() === "" || LegionInstant.safeParse(value).success,
    { error: message }
  );

const windowStart = rfc3339String(
  "read_release_records",
  "since",
  "read_release_records' since is an RFC 3339 time, as 2026-11-02T09:00:00Z is"
);

const nextLook = rfc3339String(
  "handoff_complete",
  "wake_at",
  "handoff_complete's wake_at is an RFC 3339 time, as 2026-11-02T09:00:00Z is"
);

const checkOpening = rfc3339String(
  "handoff_complete",
  "check_opened_at",
  "handoff_complete's check_opened_at is the RFC 3339 time, with seconds, its look task names"
);

const DEFECT_HEAD_REFUSAL = `report_defect's head is the whole commit id the pull request's head stood at when you saw the defect: ${COMMIT_ID_RULE_WORDS}`;

const defectHead = requiredString("report_defect", "head").refine(
  (value) => value.trim() === "" || COMMIT_ID_PATTERN.test(value),
  { error: DEFECT_HEAD_REFUSAL }
);

const DEFECT_CHECK_REFUSAL = "report_defect's check is the block id of one of the issue's checks";

const lookID = requiredString("handoff_complete", "look_id");

const LOOK_REPORT_RULE = "Send check_opened_at and look_id from the task of the look.";

const PLAN_RATING_REFUSAL = `handoff_complete's plan_rating is a whole number from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST}`;

const planRating = legionPlanRatingScale(
  z.number({ error: PLAN_RATING_REFUSAL }),
  PLAN_RATING_REFUSAL
);

const PLAN_REASON_MOST = LEGION_PLAN_REASON_MAX.toLocaleString("en-US");

const PLAN_REASON_REQUIRED = "handoff_complete requires plan_reason";

const planReason = legionPlanReasonRules(z.string({ error: PLAN_REASON_REQUIRED }), {
  blank: PLAN_REASON_REQUIRED,
  long: `handoff_complete's plan_reason holds at most ${PLAN_REASON_MOST} characters`,
});

const REPORT_REFUSAL = `handoff_complete's report is the text of one JSON object, as {"head":"<the commit your work was done against, ${COMMIT_ID_RULE_WORDS}>","note":"<what the next role needs>"} is`;

const handoffReport = legionHandoffReportRules(z.string({ error: REPORT_REFUSAL }), {
  object: REPORT_REFUSAL,
  long: `handoff_complete's report holds at most ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes`,
});

const reportPullRequest = z.object({
  pull_request: z
    .strictObject({
      repository: z.string().regex(/^[^/\s]+\/[^/\s]+$/),
      number: z.number().int().positive(),
    })
    .optional(),
});

const REVIEW_COMMENT_REFUSAL =
  "submit_review's comments each give `path`, `line` (a whole number of 1 or more), `side` LEFT or RIGHT where it names one, and `body`";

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

const REVIEWED_PULL_REQUEST_REFUSAL =
  "submit_review's pull_request names `repo`, as owner/name, and `number`, a whole number of 1 or more";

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

function returnTo(op: "handoff_complete" | "request_backward_move") {
  const error = `${op}'s return_to is a whole number of 1 or more: the place of a step of your task, 1 for its first`;
  return z.number({ error }).int({ error }).min(1, { error });
}

const BACKWARD_TASK_REFUSAL =
  "request_backward_move's task must be the non-blank id of a task of the issue's plan";

export const unknownFieldsRefusal = (
  op: string,
  refused: readonly string[],
  takes: readonly string[]
): string =>
  [
    ...refused.map((field) => `${op} does not accept field "${field}"`),
    `it takes ${takes.length === 0 ? "none" : takes.join(", ")}`,
  ].join("; ");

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

export const PhaseOpArguments = z.discriminatedUnion(
  "op",
  [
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
      task_report: z
        .strictObject(
          {
            issue: z.string().regex(DISPATCH_KEY_PATTERN).optional(),
            run: requiredString("handoff_complete", "task_report.run"),
            launch: z.number().int().min(1),
            binding_id: z
              .string()
              .check(z.uuid({ error: "Copy task_report.binding_id from the current task." })),
            after_receipt: z
              .string()
              .check(
                z.uuid({ error: "Copy after_receipt from the returned report's task identity." })
              )
              .optional(),
            phase: z.enum(LEGION_PHASES),
            branch: requiredString("handoff_complete", "task_report.branch").optional(),
            pull_request: z
              .strictObject(
                {
                  state: requiredString("handoff_complete", "task_report.pull_request.state"),
                  head: requiredString(
                    "handoff_complete",
                    "task_report.pull_request.head"
                  ).optional(),
                },
                { error: "Copy task_report.pull_request from the current task." }
              )
              .optional(),
          },
          { error: "Copy task_report from the current task." }
        )
        .optional(),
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
      return_to: returnTo("request_backward_move").optional(),
      task: z
        .string({ error: BACKWARD_TASK_REFUSAL })
        .refine((value) => value.trim() !== "", { error: BACKWARD_TASK_REFUSAL })
        .optional(),
    }),
    operation("ready_for_update", { round: requiredString("ready_for_update", "round") }),
    operation("read_build", {}),
    operation("report_defect", {
      issue: requiredString("report_defect", "issue"),
      defect: requiredString("report_defect", "defect"),
      head: defectHead,
      check: z
        .string({ error: DEFECT_CHECK_REFUSAL })
        .refine((value) => value.trim() !== "", { error: DEFECT_CHECK_REFUSAL })
        .optional(),
    }),
    operation("submit_review", {
      event: z.enum(LEGION_REVIEW_EVENTS, {
        error: "submit_review's event is approve, request_changes or comment",
      }),
      body: z.string({ error: "submit_review's body is text" }).optional(),
      head: z.string().regex(COMMIT_ID_PATTERN).optional(),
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

type KeysOf<T> = T extends unknown ? keyof T : never;

export type PhaseOpField = Exclude<KeysOf<z.input<typeof PhaseOpArguments>>, "op">;

export function phaseOpParameters(zod: unknown): Record<PhaseOpField, z.ZodType> {
  const api = zodSchemaApi(zod);
  const fields: Record<string, z.ZodType> = {};
  for (const option of PhaseOpArguments.options) {
    for (const [name, declared] of Object.entries(option.shape)) {
      if (name === "op") continue;
      fields[name] = hostField(api, name, declared).optional();
    }
  }
  const byField = fields as Record<PhaseOpField, z.ZodType>;
  return byField;
}

function hostField(api: SchemaApi<z.ZodType>, name: string, declared: z.core.$ZodType): z.ZodType {
  const field = declared instanceof z.ZodOptional ? declared.unwrap() : declared;
  if (field instanceof z.ZodString) return api.string();
  if (field instanceof z.ZodNumber) {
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

export const PHASE_OP_SENTENCES = {
  readRecord:
    "read_record returns the record of `issue` from the daemon's record route for that issue, your own issue when you leave `issue` out. " +
    "A held issue names in `heldFrom` the phase the hold took it out of, and in `holdReason` why it is held when its hold has a reason: " +
    "`task-stopped` (its owner stopped its task with stop_task). A failed claim carries `failure`: the " +
    "`cause` word for what failed it, the `detail` sentence beside that word, `at`, when it failed, and " +
    "`attempts`, the four counts it failed with. A todo written on a root held `task-stopped` starts its task again at its " +
    "first step (a task that never started waits for its gate and its line, as any task does before its first step). " +
    "`submittedReviews` lists, newest first, each review the daemon posted as the review App for a claim of the issue (`submit_review`): " +
    "the pull request (`repo`, `number`), `reviewId`, `event`, the `head` it read, the `claim` and `session` whose review it is, the round's `entry` and `submittedAt`. " +
    "Nothing else says that a review App review is a role's. ",
  readReleaseRecords:
    "read_release_records returns this deployment's idle-release records from `since` (an RFC 3339 time) on, read with this session's own claim: " +
    "every release, resume and hold the daemon recorded, and over them the counts of releases, of the releases among them that suspended no " +
    "role, of resumes by wake kind and of holds by reason, the pod-hours released, the share of releases woken again within ten minutes, and " +
    "the median, 90th percentile and maximum seconds from a wake to the woken role's first turn. A wake that a project pause held is " +
    "counted as `heldByPause` and left out of those seconds, since its wait measures the pause. A release that suspended no role is woken by " +
    "nothing, so the pod-hours released and the woken share count the releases that suspended a role alone. ",
  requestBackwardMove:
    "request_backward_move returns an issue to an earlier phase (`to`, `reason`, `return_to`, `task`). A phase worker moves its own issue. " +
    "The architect that owns an issue in accepting moves it, named by `issue`, back to the phase of an earlier step of its task; `task` names the task, and an architect's move that names none is refused TASK_REQUIRED, naming the tasks, where two or more tasks of the issue each have a step that started and has not ended, or two or more stand at accepting. " +
    "A move back counts no review round: only a review's request for changes or the fail of a step of the type review counts one. " +
    "A move to `step` goes to the one earlier step that runs as `step`. Where two do, `return_to` names the one, by its place in the task. ",
  reportDefect:
    "report_defect (`issue`, `defect`, `head`, and `check` where the defect is about a check) records a defect of the change of `issue`, found once its task's last step passed: " +
    "`defect` says what is wrong, with its evidence, `head` is the whole commit id the pull request's head stood at when you saw it (" +
    COMMIT_ID_RULE_WORDS +
    "), " +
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
  submitReview:
    "submit_review (`event`: approve, request_changes or comment; `body`; `comments`, each with `path`, `line`, `side` LEFT or RIGHT where it names one, and `body`; `pull_request` with `repo` and `number`; optional `head`) " +
    "posts your review as the review App on your task's pull request. With `pull_request`, you can name your task's pull request, an open pull request linked to your task, or your assigned pull request. " +
    "When you do not name a pull request, the tool sends the head your pane read (`LEGION_REVIEW_HEAD`). " +
    "For a named pull request, `head` is the full commit you read. If you omit it, the daemon uses the head of the reviewer's matching assignment, or the pull request's recorded head if none matches. " +
    "The daemon clears the exact matching assignment when it records a confirmed review for a named target or returns that review for an identical request. " +
    "The answer gives the review's `reviewId` and `head`. REVIEW_HEAD_MOVED refuses a head the record has left. " +
    "The daemon records whose review it is and the head it read, so the review's body carries no marker of either. " +
    "Only an approval may leave `body` out. Submit the review first, then call handoff_complete with your report. " +
    "The daemon refuses a role that submits no review this way (REVIEW_ROLE_FORBIDDEN: only the reviewer and a role whose step is of the review type do), " +
    "an event that is none of the three (REVIEW_EVENT_INVALID), a request for changes or a comment with no body (REVIEW_BODY_REQUIRED), " +
    "a comment with no path or body, a line below 1 or a side that is neither LEFT nor RIGHT (REVIEW_COMMENT_INVALID), " +
    "a task with no pull request (REVIEW_NO_PULL_REQUEST), a pull request the review may not be of (REVIEW_PULL_REQUEST_NOT_ASSIGNED), " +
    "and ambiguous recovery after a lost answer (REVIEW_SUBMISSION_AMBIGUOUS: the review may already be posted). " +
    "If GitHub did not confirm the review, GITHUB_WRITE_FAILED asks you to submit the same request again. " +
    "A retry recovers one exact review. If an unknown create has no visible match, wait two minutes before another create is permitted. ",
} as const;

export const STALE_ENTRY_INSTRUCTION =
  "End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. " +
  "That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's " +
  "report, commit or verdict";

export const RUN_SUPERSEDED_INSTRUCTION = "end this turn without completing and tell the architect";

export const NOT_CURRENT_STEP_INSTRUCTION =
  "end this turn without completing; the daemon sends you any next task itself";

export function legionToolDescription(host: {
  readonly envoyPublish: string;
  readonly before?: string;
  readonly after?: string;
}): string {
  return (
    "Perform the workflow operation the Legion daemon assigned this role. The daemon advances phases; this tool cannot spawn workers. " +
    (host.before ?? "") +
    "handoff_complete (phase workers alone: the daemon refuses an architect's completion, with ACCEPTANCE_IS_SIGN_OFF where nothing else refuses it first, since an architect accepts with sign_off, the architect's own operation, and no architect runs on Claude Code; " +
    "the daemon accepts a completion only from the role working the current step of its task, " +
    "or a role's first completion of the phase it left, which it records and which moves nothing, " +
    "and the checking role's report that gives `check_opened_at` and `look_id`, or the report of the retro Legion runs after the close or beside the merge, which only the retro's agent makes) reports this phase complete: `summary` (two sentences for the " +
    "architect), `verdict` pass|fail from the tester or a role of the issue's plan on a phase completion (the daemon refuses a verdict from " +
    "any other role there: only a tester or a role of the issue's plan reports a verdict) and pass|pending|fail on a production check report (pending: production does not carry the merge " +
    "yet, or carries it with a requirement only the deploy can show still unobserved. On the check's last look, pending closes the check as not run). " +
    "A fail, the tester's or a role of the issue's plan's, may name `return_to`, the place of a step of the task its issue runs, 1 for its first: the step the task goes back " +
    "to; without it, the task goes back to the first implementation step before the step that failed, and stops where there is none. A completion names it only with the verdict " +
    "fail (RETURN_TO_NEEDS_FAIL). A place below 1 is refused (INVALID_RETURN_TO), and so is a step the task cannot go back to " +
    "(RETURN_REFUSED). " +
    "A testing or review step in a task with no implementer attests its implementation inputs. A failed report names every failed input " +
    "with `failed_tasks`, a list of task ids; all other inputs passed that read. A multi-input failure without identities is refused " +
    "(FAILED_TASKS_REQUIRED). Legion returns those of them whose own pull request has not merged to their last implementation step, then asks this step to check the updated inputs in its existing session. " +
    "When the work you attest reads several inputs, name the unmerged input whose work can carry the fix. " +
    "Work whose own pull request merged is on main, and no return takes it back: a failure that names only such inputs is refused (FAILED_INPUTS_ON_MAIN), unspent; pass the step instead, a reviewer after approving the pull request, and tell the architect what fails on main. " +
    "A planning, implementing, testing or reviewing phase completes with `report`, its handoff report: the text of one JSON object of at most " +
    `${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes, holding \`head\`, the commit the work it reports was done against, its whole id of ${COMMIT_ID_RULE_WORDS}, and the fields your role's instructions give. ` +
    "Copy `task_report` unchanged from the `Task report identity:` line of your current task. " +
    "Omit it if your task has no such line. Never reuse it from another task, even in the same session. " +
    "When you open a pull request for a bound task, include `pull_request` in the JSON `report` with `repository` as owner/name and `number` as the pull request number. " +
    "If a report answer is lost, repeat the same call. To correct a returned report, use the identity from the return notice, including `after_receipt`. " +
    "With `task_report`, Dispatch returns a receipt for that run. `accepted` means Dispatch recorded the report. `applied` means the daemon acted on it. `returned` gives the reason it did not apply. " +
    "Without `task_report`, the daemon writes a handoff in Dispatch and hands it to the next step. " +
    "This route reads the phase the daemon's record names for your claim's completion (`completionPhase`), " +
    "the phase you work or, once the issue has moved on, the one your run left. " +
    "The call sends `commit`, the head your report names. In implementing, the implementer's must be the commit its " +
    "working copy stands on, `@-`, pushed to its task's branch at origin (`legion/<issue>@origin` for the task that holds the issue's own branch), so push the branch first. " +
    "If your custom check's brief says to use the issue's working copy for read-only inspection, give `report` as JSON text with `head` set to the commit you checked. The tool sends that commit without opening a task working copy or writing a handoff report. " +
    "Other plan steps and a retro before the merge omit `report` and send the commit the working copy stands on. A phase you left, completed with no report, sends its working copy commit too. The tool " +
    `refuses, posting nothing, a \`report\` that is not one JSON object or is longer than ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes, a record of the issue that names no \`completionPhase\` for your claim (upgrade the daemon where it is older than that key; a newer daemon names none where your claim runs no run of the issue), a planning, implementing, testing or reviewing phase you work with no \`report\`, an implement report naming no head, and, in implementing, an ` +
    "implementer's `@-` not yet on that branch at origin, or an implement report whose head is not that pushed `@-`, each naming the remedy. " +
    "Once the daemon records the task's pull request merged and GitHub deleted its branch, a completion whose `@-` is the merged head and whose report names it is not refused for that, and one whose `@-` is another commit is refused naming that head. " +
    "That deleted-branch exception permits completion of the merged work, not resolution of a next change without its own pull request. " +
    "After GitHub reports a pull request merged, the merger calls handoff_complete with `summary` and `merged_pull_request`: `repo` (owner/name), `number`, `head` and `merge_commit` from GitHub. " +
    "If the merge task has a `Task report identity:` line, include its copied `task_report`. Dispatch checks the assigned pull request against its recorded protected finalization. " +
    "For a merge task without that line, the daemon verifies the reported merge with GitHub. " +
    "A production check report gives `check_opened_at` and `look_id`. " +
    "Copy both from the task of its look, the `Production check of <KEY>` task. " +
    "`check_opened_at` is the RFC 3339 opening time in that task. Keep its stored microseconds unchanged. " +
    "`look_id` is the look id in that task. Only that task gives the look id. " +
    "Only `check_opened_at` selects a check report. Without it, the tool prepares a phase completion, or a retro's report where the rule on retro reports below says so. " +
    "In `done`, the daemon refuses a call without `check_opened_at` unless the claim serves a retro (CHECK_LOOK_NOT_SERVED). " +
    "In `verifying`, it refuses a call without `check_opened_at` from a claim that serves a look (CHECK_LOOK_NOT_SERVED). " +
    "A step's completion gives no `look_id`. This tool refuses a step's completion that gives one. " +
    "A report carries its verdict and its summary. It carries no `report` and no commit. This tool reads no record first. " +
    "A pending report gives `wake_at` when it asks for another look. " +
    "The daemon examines a report in this order and refuses it at the first problem: " +
    "1. CHECK_NOT_OPEN: no open check matches `check_opened_at`. " +
    "2. CHECK_ROLE_MISMATCH: the check is the check of another role. " +
    "3. CHECK_LOOK_ID_REQUIRED: the report gives no `look_id`. " +
    "4. CHECK_LOOK_NOT_OPEN: the `look_id` is not the id of the current look. " +
    "Then the daemon refuses a wake on a pass, a fail or the last look (CHECK_WAKE_UNEXPECTED). " +
    "It refuses a pending on any other look without a wake (CHECK_WAKE_REQUIRED). A report ends no phase. " +
    `A retro's completion may carry \`plan_rating\` (a whole number from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST}) and \`plan_reason\` together. An unrated completion still counts. ` +
    "A retro with a `Task report identity:` line sends `summary`, the copied `task_report`, and the optional rating pair to Dispatch. Omit `verdict`, `report` and `failed_tasks`. Dispatch accepts the rating from the retro that holds the task. " +
    "Without a task report identity, the retro report carries `summary` and no `verdict`, no `report` and no commit. The daemon discards valid ratings on other unbound completions and refuses malformed ratings (PLAN_RATING_INPUT). " +
    "On that unbound path, the tool sends a completion with no `verdict` as a retro report where the daemon's record says your claim serves the retro (`completionRetroReport`) and one of these holds: the completion carries `plan_rating`, the record names no phase for your claim (`completionPhase`), or a root architect sends it. " +
    "So where the record names a `completionPhase` for your claim, a completion with no rating takes the phase path, since once that report is recorded it is your next phase completion, but a root architect's completion with no `verdict` goes as that retro's report, rated or not. " +
    "A root architect's completion whose record says its claim serves no retro takes the phase path, rated or not, where the record names the phase retro for it (a run of the line before the retro of no phase, whose retro the root architect does as the owner of a task with no implementation step), and is refused where the record names another phase or none. " +
    "The daemon refuses the report when that retro is not open (RETRO_NOT_OPEN) or is another agent's (RETRO_AGENT_MISMATCH). " +
    "The daemon refuses " +
    "HANDOFF_REPORT_REQUIRED (a phase that ends with a handoff record completed with no `report`), HANDOFF_REPORT_INVALID (a `report` that is not one JSON object, or is too long), " +
    "HANDOFF_REPORT_UNEXPECTED (a `report` on a completion that ends with no handoff record), " +
    "HANDOFF_RETRY_CHANGED (this completion was sent before with another report: send it again with the report it first carried), " +
    "DISPATCH_WRITE_FAILED (Dispatch did not take the record: send the same completion again), " +
    "HANDOFF_NOT_THE_STEPS_WORKER (another claim of your role works the step: end this turn without " +
    "completing), " +
    "HANDOFF_STALE_ENTRY (this completion is of a phase entry behind the one your role's phases row names, because the phase was entered " +
    `again while your turn ran, and nothing was recorded. ${STALE_ENTRY_INSTRUCTION}), ` +
    "HANDOFF_RUN_SUPERSEDED (a later refused start of your step supersedes the run this " +
    `completion is read against, and nothing was recorded; ${RUN_SUPERSEDED_INSTRUCTION}), ` +
    "HANDOFF_NOT_CURRENT_STEP (this completion is not of your task's own current run at the step it stands at: a run of another " +
    "of its steps, a role its line has no step for, or a step whose start waits for its agent, and no completion fact " +
    `was recorded; ${NOT_CURRENT_STEP_INSTRUCTION}), the implementer's completion of implementing with no open ` +
    "pull request on its task's branch (`legion/<issue>` for the task that holds the issue's own branch) and none recorded " +
    "merged, or with the open one at another head than its commit (HANDOFF_NO_PULL_REQUEST: for an open one at another head, which " +
    "the refusal names, with `<copy>` your task's working copy (the directory the `Working copy:` line of your task names, " +
    '`"$LEGION_WORKSPACE"` for the task that holds the issue\'s own branch) and `<branch>` its branch: when that head holds your ' +
    'commit, `jj -R <copy> git fetch`, then, if it succeeds, `jj -R <copy> new \'exactly(remote_bookmarks(exact:"<branch>", exact:"origin"), 1)\'`, and complete again with your report\'s `head` set to it; ' +
    "when your commit is newer, GitHub did not move the pull request onto your push, so carry it with an empty " +
    "commit of your own (`jj -R <copy> new --no-edit --insert-after @- -m '<issue>: carry the pull request to the pushed commit'`), " +
    "push it and complete at that new `@-` with a report that names it; one naming a closed pull request is the architect's to " +
    "decide). " +
    "For repository work with no own open or eligible merged pull request, open a new one and complete there. " +
    "For a next change after a retained predecessor merge, with no own pull request and only an external record corrected, " +
    "send the architect the exact changed record, its version and evidence. Stop without an empty commit, empty pull request or completion claim. " +
    "The refusal's message names that route's steps, the independent results included. " +
    "The previous merge does not authorize this completion. " +
    "A change's own pull request merged before `merging` keeps the ordinary task steps. " +
    "A refused completion moves nothing. Follow its remedy. Complete again only when that remedy calls for completion. " +
    "ready_for_update answers the daemon's update message on this issue's pod: `round` is the round id that message names, and the " +
    "daemon takes your answer for that round alone. " +
    "The merger pushes the merge of the base it made. " +
    "Push every commit you want kept to your task's branch " +
    "first. Then let each subagent and each background job that you started finish, or stop it. Commit and push what it made " +
    "before you answer. The daemon replaces the pod and its disk when the round ends. A kept volume stays with its Sandbox " +
    "through the round, but a reset or a change of its disk shape still deletes it, so push first there too. If the daemon " +
    "finds work that origin does not hold, it keeps the pod and says so; push that work. A round over a drift that breaks the " +
    "pod replaces the pod anyway. The round ends at the moment the message " +
    "names. It can end earlier, once every role has answered, no role is in a turn and each role's last report names no running " +
    "subagent or background job. No answer delays that moment, and the end of a turn is no answer. If a subagent or a background " +
    "job finishes after you answer, commit and push what it made. Then call ready_for_update again with the same round. " +
    "The call ends no phase. The daemon holds your next task until your process comes back on the new pod, in this same session. " +
    (host.after ?? "") +
    `What a later phase needs goes in your report; a question for another live role goes to its role topic with ${host.envoyPublish}.`
  );
}

export interface PluginBuild {
  readonly name: string;
  readonly version: string;
  readonly pluginContract: number;
}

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
  readonly build: PluginBuild;
  readonly env?: NodeJS.ProcessEnv;
  readonly handoffReport: HandoffReporter;
  readonly branchHead: (step: StepCopy) => Promise<string>;
  readonly onWaitDeclared?: (id: string) => void | Promise<void>;
  readonly restart?: DaemonRestartRetry;
  readonly dispatch?: () => Promise<DispatchClient | undefined>;
  readonly now?: () => Date;
}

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

const ROOT_COMPLETION_REFUSAL =
  "handoff_complete is not available to a root architect session but for the retro it does as the owner of a task that merges with no implementation step: its completion of the phase retro, where the daemon's record names that phase for this claim, or its report of a retro the record says this claim serves, sent with no check_opened_at";

const DAEMON_STATED_NO_CONTRACT = "the daemon stated no contract";
const DAEMON_REFUSED_ROUTE = "the daemon refused the health route";
const DAEMON_DID_NOT_ANSWER = "the daemon did not answer at all";

async function statedDaemonContract(
  daemon: LegionDaemonClient
): Promise<{ readonly contract: number | null; readonly note: string | null }> {
  let stated: number | undefined;
  try {
    stated = await daemon.daemonContract();
  } catch (error) {
    return {
      contract: null,
      note: error instanceof LegionDaemonApiError ? DAEMON_REFUSED_ROUTE : DAEMON_DID_NOT_ANSWER,
    };
  }
  return stated === undefined
    ? { contract: null, note: DAEMON_STATED_NO_CONTRACT }
    : { contract: stated, note: null };
}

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
      const named = args.issue?.trim() ?? "";
      if (named !== "" && named !== claim.issue) {
        throw new Error(
          `handoff_complete reports this session's own issue ${claim.issue}; leave issue out, or name ${claim.issue}, not ${named}`
        );
      }
      if (!namesCheck(args) && args.look_id !== undefined) {
        throw new Error(
          `handoff_complete's look_id reports a production check. ${LOOK_REPORT_RULE} A step's completion gives no look id.`
        );
      }
      if (args.return_to !== undefined && args.verdict !== "fail") {
        throw new Error(
          "handoff_complete names return_to without the verdict fail: only the completion of a step that failed, with the verdict fail, names the step its task returns to; send it again without return_to"
        );
      }
      if (args.task_report !== undefined) {
        return completeTaskReport(runtime, args, args.task_report);
      }
      const { plan_rating: planRating, plan_reason: planReason } = args;
      const rating =
        planRating === undefined || planReason === undefined
          ? undefined
          : { planRating, planReason };
      return retryWhileDaemonRestarts(
        "handoff_complete",
        () => completeHandoff(runtime, args, rating),
        runtime.restart
      );
    }
    case "request_backward_move": {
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
      return daemon.reportDefect({
        grantId: await mintClaimGrant(daemon, claim),
        issue: args.issue,
        defect: args.defect,
        head: args.head,
        ...(args.check === undefined ? {} : { check: args.check }),
      });
    case "read_build":
      return readBuild(runtime);
    case "submit_review": {
      const { comments, pull_request: pullRequest } = args;
      // biome-ignore lint/complexity/useLiteralKeys: claude-envoy disallows dot access on ProcessEnv.
      const head =
        pullRequest === undefined ? (runtime.env ?? process.env)["LEGION_REVIEW_HEAD"] : args.head;
      if (pullRequest === undefined && (head === undefined || !COMMIT_ID_PATTERN.test(head))) {
        throw new Error(
          `submit_review requires LEGION_REVIEW_HEAD, the whole commit your review pane read (${COMMIT_ID_RULE_WORDS}). Use the review pane that supplies legion review-read.`
        );
      }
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

const WOKEN_SOON_MS = 10 * 60 * 1000;

const countedBy = <Row>(
  rows: readonly Row[],
  key: (row: Row) => string
): Readonly<Record<string, number>> => {
  const counts: Record<string, number> = {};
  for (const row of rows) counts[key(row)] = (counts[key(row)] ?? 0) + 1;
  return counts;
};

const percentile = (sorted: readonly number[], share: number): number | null =>
  sorted.length === 0 ? null : (sorted[Math.max(Math.ceil(share * sorted.length), 1) - 1] ?? null);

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

interface PlanRatingGiven {
  readonly planRating: number;
  readonly planReason: string;
}

type Completion = Extract<z.infer<typeof PhaseOpArguments>, { op: "handoff_complete" }>;

export async function replayPendingTaskReports(options: {
  readonly session: string;
  readonly env?: NodeJS.ProcessEnv;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly signal?: AbortSignal;
  readonly warn: (message: string) => void;
}): Promise<void> {
  try {
    const store = new TaskReportStore(options.env ?? process.env, options.session);
    await store.replay(options);
  } catch (error) {
    if (!options.signal?.aborted) {
      options.warn(`Could not replay pending task reports: ${messageFor(error)}`);
    }
  }
}

async function completeTaskReport(
  runtime: PhaseOpRuntime,
  args: Completion,
  task: NonNullable<Completion["task_report"]>
): Promise<Readonly<Record<string, unknown>>> {
  const { phase } = task;
  const { role, sessionID } = runtime.claim;
  const retro = role === "retro" && phase === "step";
  const merged = args.merged_pull_request;
  const merger = role === "merger" && phase === "step";
  if (
    (phase !== "planning" &&
      phase !== "implementing" &&
      phase !== "testing" &&
      phase !== "reviewing" &&
      phase !== "step") ||
    namesCheck(args) ||
    args.verdict === "pending" ||
    args.wake_at !== undefined ||
    (!retro && args.plan_rating !== undefined) ||
    (!merger && merged !== undefined)
  ) {
    throw new Error(
      "task_report only reports a regular task. Follow the task's own instructions for production checks, retros and merges."
    );
  }
  if (
    retro &&
    (args.verdict !== undefined || args.report !== undefined || args.failed_tasks !== undefined)
  ) {
    throw new Error("A retro task report carries no verdict, handoff report or failed_tasks.");
  }
  if (
    merged !== undefined &&
    (args.verdict !== undefined || args.report !== undefined || args.failed_tasks !== undefined)
  ) {
    throw new Error("A merger task report carries only summary, task_report and merged_pull_request.");
  }
  const issue = task.issue ?? runtime.claim.issue;
  const identity: TaskReportIdentity = [
    sessionID,
    issue,
    task.run,
    task.launch,
    task.binding_id,
    task.after_receipt ?? null,
  ];
  const store = new TaskReportStore(runtime.env ?? process.env, sessionID);
  let pending = store.find(identity);
  const submission = {
    launch: task.launch,
    binding_id: task.binding_id,
    ...(task.after_receipt === undefined ? {} : { after_receipt: task.after_receipt }),
    summary: args.summary,
  };
  if (pending === undefined && merged !== undefined) {
    pending = store.save(identity, {
      ...submission,
      commit: merged.head,
      pull_request: {
        repository: merged.repo,
        number: merged.number,
        merge_commit: merged.merge_commit,
      },
    });
  } else if (pending === undefined && retro) {
    const { plan_rating: rating, plan_reason: reason } = args;
    pending = store.save(identity, {
      ...submission,
      ...(rating === undefined || reason === undefined ? {} : { rating, rating_reason: reason }),
    });
  } else if (pending === undefined) {
    const env =
      task.issue === undefined
        ? (runtime.env ?? { LEGION_ISSUE: issue })
        : { ...runtime.env, LEGION_ISSUE: issue };
    const { commit, report } = await runtime.handoffReport(
      {
        phase,
        completionPhase: phase,
        step: taskReportStepCopy(env, phase, task.branch, task.pull_request),
        deferMissingBookmark: true,
      },
      role,
      args.report
    );
    const pull = reportPullRequest.safeParse(JSON.parse(args.report ?? "{}"));
    const pullRequest = pull.success ? pull.data.pull_request : undefined;
    pending = store.save(identity, {
      ...submission,
      ...(args.verdict === undefined ? {} : { verdict: args.verdict }),
      ...(commit === undefined ? {} : { commit }),
      ...(report === undefined ? {} : { body: report }),
      ...(args.return_to === undefined ? {} : { return_to: args.return_to }),
      ...(args.failed_tasks === undefined ? {} : { failed_tasks: args.failed_tasks }),
      ...(pullRequest === undefined ? {} : { pull_request: pullRequest }),
    });
  }
  const dispatch = await runtime.dispatch?.();
  if (dispatch === undefined) {
    throw new Error("Dispatch is not configured for this session. The task report is saved for replay.");
  }
  return store.send(pending, dispatch, runtime.restart?.signal);
}

async function completeHandoff(
  runtime: PhaseOpRuntime,
  args: Completion,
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
  if (args.wake_at !== undefined) {
    throw new Error(
      `handoff_complete's wake_at reports a production check. ${LOOK_REPORT_RULE} A step's completion carries no wake.`
    );
  }
  const record = await recordFrom(daemon, claim, claim.issue, claim.claimToken);
  if (
    rootArchitect &&
    record.completionRetroReport !== true &&
    record.completionPhase !== "retro"
  ) {
    throw new Error(ROOT_COMPLETION_REFUSAL);
  }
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
