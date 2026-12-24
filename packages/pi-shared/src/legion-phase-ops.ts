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
  return args["check_opened_at"] !== undefined;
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

const REPORT_REFUSAL =
  'handoff_complete\'s report is the text of one JSON object, as {"head":"<the 40-character commit your work was done against>","note":"<what the next role needs>"} is';

const handoffReport = legionHandoffReportRules(z.string({ error: REPORT_REFUSAL }), {
  object: REPORT_REFUSAL,
  long: `handoff_complete's report holds at most ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes`,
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
    "To name a pull request, give `repo` (owner/name) and `number`. You can name your task's pull request, an open linked pull request your task works on, or an assigned pull request. " +
    "If you supply `head`, give the full 40-character lowercase commit you read. If you omit it, Legion uses the recorded head. For the reviewer, a matching assignment's head takes precedence. " +
    "For the reviewer, a confirmed review at the exact assigned target and head clears the assignment, including when an identical named request returns the already recorded review. " +
    "The result gives `reviewId` and `head`. A `comment` alone does not decide a review. " +
    "When deciding a review step, submit one review per named pull request. After Legion confirms them all, call `handoff_complete` once. " +
    "If the merger only asks for a fresh approval after a base merge, submit the review without completing. " +
    "Send its link to the architect and the current worker.\n\n" +
    "On `REVIEW_HEAD_MOVED`, review the new head before submitting a new decision. For your task's default target, wait for a pane with that head. " +
    "On `GITHUB_WRITE_FAILED`, resend the same review at the same head. Legion first checks whether GitHub already posted it. " +
    "On `REVIEW_SUBMISSION_AMBIGUOUS`, check the refusal. If the review is not visible yet, retry the same review at the same head after the two-minute wait. " +
    "For different inline findings or several matches, inspect the pull request. If either remains unresolved, tell the architect and end the turn without completing.\n\n",
} as const;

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
    "1. Push deliverable work to your task branch only if safe and permitted. If you are the merger, include your merge of the base. " +
    "If you cannot use the task branch, follow the pod recovery procedure. Save only your own work on a new branch outside `legion/`. " +
    "A recovery push does not move the task branch, advance a review, or complete a handoff. " +
    "Push even on a kept volume: a reset or disk change can delete it.\n" +
    "2. Let your subagents and background jobs finish. Stop any that cannot finish by the deadline. Commit and save their output as in step 1.\n" +
    "3. Answer with `ready_for_update`, then end your turn.\n\n" +
    "If a subagent or job finishes after your answer, commit and save its output as in step 1. Answer again with the same `round` before ending that turn. " +
    "The round can end before the deadline if all roles answer, end their turns and report no running work. " +
    "If Legion keeps the pod because it finds unpushed work, save your work as in step 1. An update that fixes a broken pod can replace it anyway. " +
    "The call completes no phase. Legion holds your next task until the round ends. If it replaces the pod, your session resumes there.\n\n" +
    "declare_wait names the blocker in `waiting_on` and the next wake time in `wake_at` (RFC 3339 with seconds, up to 24 hours ahead). A past time is due immediately. It does not complete the step.\n\n" +
    (host.after ?? "") +
    `Put information for the next step in your report. Ask another live role on its role topic with ${host.envoyPublish}.`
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
      if (pullRequest === undefined && (head === undefined || !/^[0-9a-f]{40}$/.test(head))) {
        throw new Error(
          "submit_review requires LEGION_REVIEW_HEAD, the full 40-character lower-case commit your review pane read. Use the review pane that supplies legion review-read."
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
