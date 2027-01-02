import {
  DISPATCH_HANDOFF_BODY_MAX,
  DISPATCH_KEY_PATTERN,
  type LegionStepRole,
  roleToken,
  roleTopic,
  type SchemaApi,
  zodSchemaApi,
} from "@legion/contracts";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";
import { lazySchema } from "@legion/contracts/lazy-schema";
import {
  LEGION_PHASE_BACKWARD_TARGETS,
  LEGION_PHASES,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
  LegionInstant,
  type LegionIssue,
  legionHandoffReportRules,
  legionPlanRatingLoneField,
  legionPlanRatingScale,
  legionPlanReasonRules,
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
import {
  type EnvoyPublish,
  OWED_READ_BOUND_MS,
  type PhaseReminderDeps,
  readOwedWithin,
} from "./phase-reminder";
import {
  TASK_REPORT_CONFIRMATION_REQUIRED,
  type TaskReportIdentity,
  TaskReportStore,
  type TaskReportWaitPublisher,
} from "./task-report-store";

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
  "handoff_complete",
  "request_backward_move",
  "ready_for_update",
  "declare_wait",
  "acknowledge_wait",
  "read_build",
  "report_defect",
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

const reportPullRequest = /* @__PURE__ */ lazySchema("reportPullRequest", () =>
  z.object({
    pull_request: z
      .strictObject({
        repository: z.string().regex(/^[^/\s]+\/[^/\s]+$/),
        number: z.number().int().positive(),
        repository_id: z.number().int().positive().optional(),
        pull_id: z.number().int().positive().optional(),
        merge_commit: z.string().regex(COMMIT_ID_PATTERN).optional(),
      })
      .optional(),
  })
);

const PULL_REQUEST_FIELDS = `The report's pull_request is an object with repository (owner/name) and number. It may add GitHub's repository_id and pull_id. Give number and both IDs as positive integers, not as text. Only a merger adds merge_commit: ${COMMIT_ID_RULE_WORDS}.`;

const SHOWN_FIELD_NAME = /^[A-Za-z_]{1,24}$/;
const SHOWN_FIELD_NAMES_MAX = 5;

function pullRequestRefusal(issues: z.ZodError["issues"]): string {
  const unknown = issues.flatMap((issue) => (issue.code === "unrecognized_keys" ? issue.keys : []));
  const wrong = new Set(
    issues.flatMap((issue) =>
      issue.code === "unrecognized_keys" ? [] : [String(issue.path[1] ?? "pull_request")]
    )
  );
  const shown = unknown
    .filter((name) => SHOWN_FIELD_NAME.test(name))
    .slice(0, SHOWN_FIELD_NAMES_MAX);
  return [
    PULL_REQUEST_FIELDS,
    ...(unknown.length === 0
      ? []
      : [`Remove every other field${shown.length === 0 ? "" : `: ${shown.join(", ")}`}.`]),
    ...[...wrong].map((field) => {
      if (field === "pull_request") return "Correct pull_request, or omit it if you opened none.";
      if (field === "repository" || field === "number") return `Correct ${field}.`;
      if (field === "merge_commit") {
        return "Correct merge_commit, or omit it if you report no merge.";
      }
      return `Correct ${field}, or omit it.`;
    }),
  ].join(" ");
}

const reportedMerge = /* @__PURE__ */ lazySchema("reportedMerge", () =>
  z.object({ head: z.string().regex(COMMIT_ID_PATTERN) })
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
      plan_in_force: z
        .boolean({ error: "read_record's plan_in_force is true or false" })
        .optional()
        .describe(
          "For read_record, true answers with the plan Legion runs, as Dispatch selected it, and that plan's task states. Without it, the answer is the daemon's own record, which does not learn a natively registered plan version."
        ),
    }),
    operation("declare_wait", {
      waiting_on: requiredString("declare_wait", "waiting_on").optional(),
      wait_id: z.string().uuid().optional(),
      ask_id: z.string().uuid().optional(),
      ask_revision: z.number().int().positive().optional(),
      wake_at: rfc3339String(
        "declare_wait",
        "wake_at",
        "declare_wait's wake_at must be an RFC 3339 time with seconds"
      ),
    }),
    operation("acknowledge_wait", {
      wait_id: z.string().uuid(),
      answer_event_id: z.number().int().positive().optional(),
      deadline_event_id: z.number().int().positive().optional(),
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
            report_write_route: z.enum(["reports"]).optional(),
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
      const field = hostField(api, name, declared).optional();
      const description = declared instanceof z.ZodType ? declared.description : undefined;
      fields[name] = description === undefined ? field : field.describe(description);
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
    "For a held issue, `heldFrom` gives the previous phase if known. " +
    "`holdReason: task-stopped` means the owner stopped a task, or Legion stopped it because a role or model is no longer defined. " +
    "When a person sets a root held for a stopped task to `todo`, the task restarts at its first step. " +
    "If it never started, its gate and prerequisites still apply. A missing role or model keeps the task stopped.\n\n" +
    "Read a failed claim's `failure` for its cause, detail, time and attempt counts.\n\n",
  requestBackwardMove:
    "For a plan with ordered steps, use request_backward_move to return a task to an earlier phase. Set `to` to that phase. Give a `reason`. " +
    "Phase workers can move only their own issue. The owning architect specifies `issue` to move a task from `accepting`. " +
    "The architect must specify `task` if multiple tasks have started steps that have not ended, or if multiple tasks are in `accepting`. " +
    "If multiple earlier steps have phase `step`, set `return_to` to the target step's position, counting from 1. " +
    "A backward move does not count as a review round. " +
    "For a retained merge assignment, return only unmerged work with an irreconcilable conflict or a required check that fails on the change alone. " +
    "Give both conflicting intents or the failing check's evidence in `reason`. " +
    "For a bound merge task, send conflict evidence directly to the assigned worker who can act. " +
    "Return a required check that fails on the change alone with the bound task report that handoff_complete describes. Do not use this positional return.\n\n",
  reportDefect:
    "report_defect records a defect on an open issue under the daemon's phase or retro authority. It does not end your step. " +
    "A `Task report identity:` line does not grant that authority. If you have only a bound retro or merge task, send incidental defect evidence to the architect. " +
    "Specify `issue`. A phase worker can report only on its own issue. " +
    "The implementer can report in `retro`. The merger can report in `merging`, or in `verifying` until it completes the merge. " +
    "Other workers can report during an open retro the daemon's phase workflow assigns to them. " +
    "The owning architect can report in `retro`, `merging` or `verifying`. " +
    "The architect can also report on a stopped task held from `retro` or `merging`. " +
    "On the positional path, use `request_backward_move` before these stages to return work for a fix instead of filing a defect for a later change. " +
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
} as const;

export function legionToolDescription(host: {
  readonly envoyPublish: string;
  readonly before?: string;
  readonly after?: string;
}): string {
  return (
    "Report your assigned workflow work with `legion`. Legion starts workers and advances phases.\n\n" +
    (host.before ?? "") +
    "handoff_complete reports the work from your current task. Give `summary`: two sentences for the architect.\n\n" +
    "If your task has a `Task report identity:` line, copy its entire object into `task_report`. " +
    "Do not change `run`, `launch`, `binding_id` or `phase`. Keep optional fields as supplied. " +
    "If the identity includes a source `issue`, keep it inside `task_report`. Do not copy it to the top-level `issue` field. " +
    "Use the current task's identity only, even if your session received another task. " +
    "If the task has no identity line, omit `task_report`. The daemon then processes the handoff.\n\n" +
    "For a bound task, give `verdict: pass` or `verdict: fail` if the task requires a verdict. " +
    "Review and acceptance tasks require a verdict. " +
    "For a bound test task, the recorded checks decide the result and Dispatch does not use a verdict. " +
    "It reads the checks at the commit you report, or else at the head of the task's pull request when your report arrives. " +
    "For a failed task with multiple attested inputs, give each failed input's task slug in `failed_tasks`. " +
    "Do not use `return_to` in a task-form plan.\n\n" +
    "For a bound production task, send `summary`, the copied `task_report` and `verdict: pass` or `verdict: fail`. " +
    "Set `report` to JSON text with `head` equal to the recorded merge commit named in the brief. " +
    "Omit `check_opened_at`, `look_id`, `wake_at` and `failed_tasks`. Do not report a verdict without live evidence.\n\n" +
    "Dispatch verifies the reporting session against the saved launch. An `accepted` receipt records the report. " +
    "`applied` means the report took effect. `returned` gives the reason the report did not apply. " +
    "A `historical` receipt records old work without advancing the current task. " +
    "A `pending` answer means that Dispatch cannot confirm the saved report yet. The plugin sends it again by itself: end your turn. " +
    "If the pending report names the wrong repository or pull request number, correct it and call again with the same `task_report`. " +
    "If the response is lost, repeat the same call. For a returned report, copy the identity from the return notice, including `after_receipt`.\n\n" +
    "For a plan with ordered steps, Legion can record your first late completion without advancing the phase. " +
    "Architects use `sign_off` to accept these steps. A root architect can report the retro of a merging task without an implementation step.\n\n" +
    "On those steps, testers and roles defined by the plan give `verdict` as `pass` or `fail`. Other roles omit `verdict`. " +
    "Include `return_to` only with `verdict: fail`. Give the target step's position in the task, counting from 1. " +
    "Without `return_to`, an ordinary failure returns to the earliest implementation step before the failed step. If there is none, the failed step runs again.\n\n" +
    "A test or review task without implementation checks the implementation tasks that supplied its work. " +
    "Follow dependencies through tasks without implementation. Stop each path at its first implementation task. " +
    "List every failed implementation task ID once in `failed_tasks`. " +
    "Legion records passes for the other inputs except those already back for a fix at the commits you checked. " +
    "If the step checks only one input, you can omit `failed_tasks` on failure. Legion then uses that input's ID. " +
    "If only the combined work fails, name an input not on main whose work can carry the fix. " +
    "On these steps, the built-in reviewer requests changes before completing a failed review and omits `verdict`. " +
    "For a review role defined by the plan, use `verdict: fail`.\n\n" +
    "Legion can return a failed input to its last implementation step if its work is not on main. " +
    "Merging into a join branch or another issue's branch does not put the work on main. " +
    "Once the repaired inputs are ready, Legion asks the first testing or review step to check the updated inputs in its existing session. " +
    "On `FAILED_INPUTS_ON_MAIN`, tell the architect what failed on main and pass the step instead. " +
    "On this retained path, if you are the reviewer and the target is still open, approve it before you complete.\n\n" +
    "For a plan that uses ordered steps, use the following rules to place subordinate plan blocks. " +
    "Before completing as a planner, put your `plan_task` blocks in `plan.md` under the owner's task block. Keep that block unchanged. " +
    "See `dispatch doc-edit --help` for plan writes. " +
    "Set each block's `parent` to `dispatch://<issue>/artifact/plan-md#b-<task>`. Use the id in your Task: line, or `default` for the project's default task. " +
    "If your task is `default` and its `:::plan_task{#default}` block is missing, create it at the top level. Use the text of your start task and omit `steps`. " +
    "Do not set `steps`, `owner` or `merges` on your subordinate blocks.\n\n" +
    "When you complete `planning`, `implementing`, `testing` or `reviewing`, send `report` as a string containing one JSON object. " +
    `The limit is ${DISPATCH_HANDOFF_BODY_MAX.toLocaleString("en-US")} bytes. ` +
    `Put the full commit ID you worked against in \`head\` (${COMMIT_ID_RULE_WORDS}). Add the fields your role asks for. ` +
    "In a tester's report, use the head where you tested and recorded results. Do not use a newer head you did not assess. " +
    "For a bound review or test task, use the revision bound to your launch.\n" +
    "For a plan with ordered steps, you can use the cleanup head where you recorded valid reused results.\n" +
    "In an ordinary test handoff, give `implementerProof` with `verdict` (`verified` or `rejected`) and `how`. " +
    "A missing implementer pass rejects its proof, not your test result. Use `how` to explain missing or inadequate proof. " +
    "Give `failures` as entries with `check` and `evidence`. If there is no check, name the requirement or test in `check`. Give the count as `failed`. " +
    "Use the report for the phase you worked, even if the task has moved on. " +
    "A custom `step` normally omits `report`. Omit `report` for a retro that runs as a phase. The tool reads the working-copy commit. " +
    "If your custom check's brief says to use the issue's working copy for read-only inspection, give `report` as JSON text with `head` set to the commit you checked. The tool sends that commit without opening a task working copy or writing a handoff report.\n\n" +
    "If a bound implementation or merge requires no change, give `summary` and the assigned `task_report`. " +
    "Set `report` to the JSON text `{\"unchanged\":true}`. Omit `head`, `pull_request`, `verdict`, `return_to` and `failed_tasks`.\n\n" +
    "For implementation, push your working copy's `@-` to the task branch at `origin`. Set the report's `head` to that commit. " +
    "When the assignment calls for a pull request, use an open pull request at that head or your task's own pull request with a recorded merge at that head. " +
    "When you open a pull request for a bound task, include `pull_request` in the JSON `report`. Give its repository and number from GitHub. " +
    "Put no `head` in `pull_request`: the report's own `head` names the commit. `task_report.pull_request` does not carry your pull request. " +
    "When the assignment calls only for a push, report the exact head and omit `pull_request`. Leave `task_report` as supplied by the assignment.\n" +
    "A merge into a join branch or another issue's branch does not qualify. " +
    "After GitHub deletes a merged branch, a bound task uses the pull request in its task identity. An earlier task uses Dispatch's verified merge for the pull request assigned to its imported launch. " +
    "Stand on the recorded head and name it in `report`. If the branch has already merged and the earlier launch has no saved pull number, ask the architect to assign the remaining work with the exact pull request. " +
    "If `@-` differs, preserve your newer work before following the tool's recovery instructions. " +
    "An early eligible merge keeps the ordinary steps. The previous change's merge cannot complete a new change.\n\n" +
    "Only a retained merge assignment sends an ordinary summary with `handoff_complete`. " +
    "Send it before a direct merge or submission to another route, or when queued. This records no merge. " +
    "A bound merger reporting a confirmed protected merge sends `summary`, its copied `task_report` and `report` with `head` and `pull_request` containing `repository`, `number` and `merge_commit`. " +
    "Report only the assigned pull request's matching protected merge and finalization in Dispatch. " +
    "Omit `verdict`, `return_to` and `failed_tasks` from that merge report. " +
    "The bound report takes no `return_to`. It takes `verdict: fail` only to return the merged work for a required check that fails on the change alone. " +
    "For that return, send a `summary` that names the failed check and each distinct defect, a `report` whose `head` is the assigned head, and at most the merged task in `failed_tasks`. " +
    "Send other refusals directly to the assigned worker who can act. " +
    "If a tester must identify a failed input, the merger sends the protected merge refusal and its cause directly to that tester first. " +
    "Use Envoy. The message records no refusal in Dispatch's workflow. The tester's report determines the named return. " +
    "Notify the architect only if it has a decision or no assigned worker can act. " +
    "For a task with no `Task report identity:` line, report nothing of the merge to Legion: Dispatch records the delivery and Legion reads it from Dispatch. " +
    "If the response is lost, resend the same report. Do not repeat the merge.\n\n" +
    "Only for a retained `Production check of <KEY>` look task, copy its `check_opened_at` and `look_id`. " +
    "Keep the opening time's format (RFC 3339) and microseconds. `check_opened_at` selects the production check path. " +
    "Use `look_id` only with `check_opened_at`. " +
    "Use `summary` and a `verdict` of `pass`, `fail` or `pending`. Omit `task_report`, `report`, `return_to` and `failed_tasks`. " +
    "Report `pending` if production is not running the merge or a requirement still needs evidence from production. " +
    "Omit `wake_at`. Each report closes the check, a `pending` one as not run: no look follows it. These reports complete no phase.\n\n" +
    "The daemon first checks the opening time, then the assigned role, then whether `look_id` names the current look. " +
    "Use the current look task to correct the opening time or ID. Only the assigned role can report. " +
    "On `CHECK_LOOK_NOT_SERVED`, use the production-check fields if you serve a look in `verifying`. " +
    "In `done`, the daemon accepts a completion without `check_opened_at` only from the assigned retro agent.\n\n" +
    "For a retro after the close or beside the merge, the assigned agent sends `summary` without `verdict`, `report` or `failed_tasks`. " +
    `To rate the plan, send both \`plan_rating\` and \`plan_reason\`. Use an integer from ${LEGION_PLAN_RATING_LEAST} to ${LEGION_PLAN_RATING_MOST} and a nonblank reason of up to ${PLAN_REASON_MOST} characters. ` +
    "For a bound retro, include its copied `task_report`. The rating applies to the retro that holds the task. " +
    "On the unbound path, Legion ignores valid ratings on other steps and production checks. A merge report accepts no rating. " +
    "An unbound retro report may omit the rating. If you also have a phase to complete, include the rating to select the retro report. " +
    "A root architect's assigned unbound retro report takes priority with or without a rating. " +
    "If the root architect only has a `retro` phase, complete that phase instead.\n\n" +
    "If the daemon refuses a compatibility completion:\n" +
    "- `HANDOFF_RETRY_CHANGED`: resend the original report. Legion keeps an accepted report and answers a resend of the same completion as accepted.\n" +
    "- `HANDOFF_NOT_THE_STEPS_WORKER` or `HANDOFF_NOT_CURRENT_STEP`: end the turn without completing. Legion sends any next task.\n" +
    "- `HANDOFF_STALE_ENTRY`: your completion refers to a different step start than Legion's record. Follow the refusal and end the turn without completing. " +
    "Tell the architect if the refusal says your run is ahead of the record. If a new task arrives, do its work afresh and use its normal completion fields.\n" +
    "- `HANDOFF_RUN_SUPERSEDED`: end the turn without completing and tell the architect.\n" +
    "- `HANDOFF_NO_PULL_REQUEST`: open a pull request for repository work. If the existing one has another head, follow the refusal's commands. " +
    "Run them in the working copy named in your task. If the pull request contains your commit, complete at its head. " +
    "If your pushed commit is newer, push the empty commit the refusal asks for and complete at that new `@-`. " +
    "Ask the architect what to do if the pull request is closed.\n" +
    "- If a new change after a recorded merge only corrects an external record, follow the refusal's independent-check instructions. " +
    "Use that route only if the new change has no pull request. Send the architect the exact record, its version and your evidence. " +
    "Stop without an empty commit, an empty pull request or a completion claim.\n\n" +
    "ready_for_update answers the daemon's update message on this issue's pod: `round` is the round id that message names, and the " +
    "daemon takes your answer for that round alone. " +
    "Treat the time in the message as your deadline. Save work in this order.\n" +
    "1. Push existing commits you want to keep and deliverable work to your assigned branch if safe and permitted. If you are the merger, include your merge of the base. " +
    "If you cannot safely use the assigned branch, follow the pod's recovery procedure. Save only your own work on a new branch outside `legion/`. " +
    "Record the repository, full branch ref and exact commit on the Dispatch task. A recovery push does not deliver work, advance a review or complete a handoff.\n" +
    "2. Let each subagent and background job you started finish. Stop any that cannot finish by the deadline. " +
    "Commit and push the output you take into your own work as in step 1. Have each subagent commit and push its own work as in step 1 before you answer.\n" +
    "3. Answer with `ready_for_update`, then end your turn.\n\n" +
    "If a subagent or a background job finishes after you answer, save its output as in steps 1 and 2. " +
    "Answer again with `ready_for_update` and the same `round` before ending that turn. " +
    "The daemon replaces the pod and its disk when the round ends. What is not on origin then is lost with the disk, and nobody looks for it first. " +
    "A kept volume stays with its Sandbox through the round, but a reset or a change of its disk shape still deletes it, so push first there too. " +
    "The round ends at the moment the message names. It can end earlier, once every role has answered, no role is in a turn and each role's " +
    "last report names no running subagent or background job. No answer delays that moment, and the end of a turn is no answer. " +
    "The call ends no phase. The daemon holds your next task until your process comes back on the new pod, in this same session.\n\n" +
    "`declare_wait` does not complete a step. For a worker wait, give `waiting_on` and `wake_at`. " +
    "Use an RFC 3339 time with seconds. Give a time at most 24 hours ahead. A past time is due immediately.\n\n" +
    "Only the issue's architect can declare or acknowledge a wait on a person. " +
    "For `declare_wait`, give `wait_id`, `ask_id`, `ask_revision` and `wake_at`. " +
    "Make a new UUID for `wait_id`. Copy `ask_id` and `ask_revision` from the issue's workflow. Use `wake_at` for the deadline. " +
    "Use the same `wait_id` on retry. " +
    "When the wait wakes, call `acknowledge_wait` with `wait_id` and exactly one of `answer_event_id` or `deadline_event_id`. Copy the event ID from the task.\n\n" +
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
  readonly dispatch?: () => Promise<DispatchClient | undefined>;
  readonly tellAgent?: (message: string) => void | Promise<void>;
  readonly publishWait?: TaskReportWaitPublisher | undefined;
}

export function taskReportWaitPublisher(
  claim: (sessionID: string) => ClaimCapability | undefined,
  project: string | undefined,
  publisher: () => Promise<EnvoyPublish | undefined>,
  readOwed: PhaseReminderDeps["readOwed"]
): TaskReportWaitPublisher {
  return async ({ message, idempotencyKey, sourceSessionID }) => {
    const publish = await publisher();
    const active = claim(sourceSessionID);
    if (active?.sessionID !== sourceSessionID || publish === undefined) return undefined;
    const { architect } = await readOwedWithin(readOwed, active, OWED_READ_BOUND_MS);
    return publish({
      topic: roleTopic(architect ?? roleToken(project ?? "", active.tree, "architect")),
      message,
      idempotencyKey,
      sourceSessionID,
    });
  };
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
  options?: { readonly claim?: string; readonly view?: "goal" }
): Promise<LegionIssue> {
  const record = await daemon.record(issue, { reader, ...options });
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

async function architectDispatch(runtime: PhaseOpRuntime): Promise<DispatchClient> {
  if (runtime.claim.role !== "architect") {
    throw new Error("Only the architect of this issue can declare or acknowledge a person wait.");
  }
  const dispatch = await runtime.dispatch?.();
  if (!dispatch) throw new Error("Dispatch is not configured for this session.");
  return dispatch;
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
      const reading = args.plan_in_force === true ? { view: "goal" as const } : {};
      return { record: await recordFrom(daemon, claim, issue, reading) };
    }
    case "declare_wait": {
      const { ask_id, ask_revision, wait_id } = args;
      if (ask_id !== undefined || ask_revision !== undefined || wait_id !== undefined) {
        if (ask_id === undefined || ask_revision === undefined || wait_id === undefined) {
          throw new Error("A person wait requires ask_id, ask_revision and wait_id together.");
        }
        const dispatch = await architectDispatch(runtime);
        const wait = await dispatch.writePersonWait(
          claim.issue,
          wait_id,
          { ask_id, ask_revision, deadline: args.wake_at },
          runtime.restart?.signal
        );
        return { wait };
      }
      if (!args.waiting_on) throw new Error("declare_wait requires waiting_on for a worker wait");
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
    case "acknowledge_wait": {
      const { answer_event_id, deadline_event_id } = args;
      const eventId = answer_event_id ?? deadline_event_id;
      if (
        eventId === undefined ||
        (answer_event_id !== undefined && deadline_event_id !== undefined)
      ) {
        throw new Error("Send exactly one of answer_event_id or deadline_event_id with wait_id.");
      }
      const dispatch = await architectDispatch(runtime);
      const wait = await dispatch.writePersonWait(
        claim.issue,
        args.wait_id,
        {
          disposition: "received",
          ...(answer_event_id === undefined
            ? { deadline_event_id: eventId }
            : { answer_event_id: eventId }),
        },
        runtime.restart?.signal
      );
      return { wait };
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
  }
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
  readonly tellAgent?: PhaseOpRuntime["tellAgent"];
  readonly publishWait?: TaskReportWaitPublisher | undefined;
  readonly sleep?: DaemonRestartRetry["sleep"];
  readonly warn: (message: string) => void;
}): Promise<void> {
  try {
    const store = new TaskReportStore(options.env ?? process.env, options.session);
    await store.replay({ ...options, signal: options.signal, tellAgent: options.tellAgent });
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
  const given = args.report;
  const body: unknown = JSON.parse(given ?? "{}");
  const pull = reportPullRequest.safeParse(body);
  if (!pull.success) throw new Error(pullRequestRefusal(pull.error.issues));
  const suppliedPull = pull.data.pull_request;
  const pullRequest =
    suppliedPull === undefined
      ? undefined
      : {
          repository: suppliedPull.repository,
          number: suppliedPull.number,
          ...(suppliedPull.repository_id === undefined
            ? {}
            : { repository_id: suppliedPull.repository_id }),
          ...(suppliedPull.pull_id === undefined ? {} : { pull_id: suppliedPull.pull_id }),
          ...(suppliedPull.merge_commit === undefined
            ? {}
            : { merge_commit: suppliedPull.merge_commit }),
        };
  const hasMerge = pullRequest?.merge_commit !== undefined;
  const merger = role === "merger" && phase === "step";
  const unchanged =
    given !== undefined &&
    body !== null &&
    typeof body === "object" &&
    "unchanged" in body &&
    body.unchanged === true;
  if (
    unchanged &&
    ("head" in body ||
      pullRequest !== undefined ||
      args.verdict !== undefined ||
      args.return_to !== undefined ||
      args.failed_tasks !== undefined)
  ) {
    throw new Error("An unchanged task report cannot name a head, pull request, verdict or return.");
  }
  if (
    (phase !== "planning" &&
      phase !== "implementing" &&
      phase !== "testing" &&
      phase !== "reviewing" &&
      phase !== "step") ||
    namesCheck(args) ||
    args.verdict === "pending" ||
    args.wake_at !== undefined ||
    (!retro && args.plan_rating !== undefined)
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
  if (hasMerge && !merger) {
    throw new Error("Only a bound merger can report a pull request's merge commit.");
  }
  if (
    hasMerge &&
    (args.verdict !== undefined || args.return_to !== undefined || args.failed_tasks !== undefined)
  ) {
    throw new Error("A merger reports its protected merge with summary, task_report and report.");
  }
  const route = task.report_write_route;
  if (route !== "reports") throw new Error(TASK_REPORT_CONFIRMATION_REQUIRED);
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
  const callerInput = JSON.stringify({
    summary: args.summary,
    verdict: args.verdict,
    report: args.report,
    return_to: args.return_to,
    failed_tasks: args.failed_tasks,
    plan_rating: args.plan_rating,
    plan_reason: args.plan_reason,
  });
  let pending = store.find(identity, callerInput, pullRequest);
  const submission = {
    launch: task.launch,
    binding_id: task.binding_id,
    ...(task.after_receipt === undefined ? {} : { after_receipt: task.after_receipt }),
    summary: args.summary,
  };
  if (pending === undefined && hasMerge) {
    const merge = reportedMerge.safeParse(body);
    if (!merge.success || pullRequest?.merge_commit === undefined) {
      throw new Error(
        "A merger's report must name the pull request and the full head and merge commit IDs."
      );
    }
    pending = store.save(identity, route, callerInput, {
      ...submission,
      commit: merge.data.head,
      pull_request: pullRequest,
    });
  } else if (pending === undefined && retro) {
    const { plan_rating: rating, plan_reason: reason } = args;
    pending = store.save(identity, route, callerInput, {
      ...submission,
      ...(rating === undefined || reason === undefined ? {} : { rating, rating_reason: reason }),
    });
  } else if (pending === undefined && unchanged) {
    pending = store.save(identity, route, callerInput, { ...submission, body: given });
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
    pending = store.save(identity, route, callerInput, {
      ...submission,
      ...(args.verdict === undefined ? {} : { verdict: args.verdict }),
      ...(commit === undefined ? {} : { commit }),
      ...(report === undefined ? {} : { body: report }),
      ...(args.return_to === undefined ? {} : { return_to: args.return_to }),
      ...(args.failed_tasks === undefined ? {} : { failed_tasks: args.failed_tasks }),
      ...(pullRequest === undefined ? {} : { pull_request: pullRequest }),
    });
  }
  const sent = await store.send(pending, "agent", {
    dispatch: runtime.dispatch,
    signal: runtime.restart?.signal,
    tellAgent: runtime.tellAgent,
    publishWait: runtime.publishWait,
    now: runtime.restart?.now,
    sleep: runtime.restart?.sleep,
  });
  if ("unconfirmed" in sent) {
    const { commit, reason, hasPullRequest } = sent.unconfirmed;
    return {
      status: "pending",
      ...(commit === undefined ? {} : { commit }),
      note:
        `Your report is saved, but Dispatch has not confirmed it yet. The reason: ${reason}\n` +
        "The plugin sends the same report again by itself until Dispatch answers, also after a restart. " +
        (hasPullRequest
          ? "If the repository or pull request number is wrong, correct it and call again with the same task_report. Otherwise, end your turn."
          : "End your turn. Do not repeat this call unless a reminder asks for this report.") +
        (runtime.tellAgent === undefined
          ? ""
          : " If Dispatch refuses the report, you get a message."),
    };
  }
  if ("replaced" in sent || "conflict" in sent) throw new Error(sent.error);
  if (sent.receipt === undefined) {
    throw new Error(
      "Dispatch is not configured for this session. The task report is saved for replay."
    );
  }
  return sent.receipt;
}

async function completeHandoff(
  runtime: PhaseOpRuntime,
  args: Completion,
  rating: PlanRatingGiven | undefined
): Promise<Readonly<Record<string, unknown>>> {
  const { daemon, claim } = runtime;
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
  const record = await recordFrom(daemon, claim, claim.issue, { claim: claim.claimToken });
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
  const repository = record.repo;
  const mergedPullForBranch =
    runtime.dispatch === undefined || repository === undefined
      ? {}
      : {
          mergedPullForBranch: async (branch: string, head: string) =>
            (await runtime.dispatch?.())?.mergedWorkflowPull(claim.issue, {
              claim: claim.claimToken,
              launch: claim.generation,
              repository,
              branch,
              head,
            }),
        };
  const report = await runtime.handoffReport(
    {
      ...record,
      ...(record.tasks === undefined ? {} : { step: claimStep(runtime, record) }),
      ...mergedPullForBranch,
    },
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
