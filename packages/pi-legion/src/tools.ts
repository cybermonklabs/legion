import {
  DESIGN_GATE_STEPS,
  isLegionRole,
  isStepRole,
  LEGION_ROLES,
  type LegionStepRole,
  STEP_ROLE_PATTERN,
  tokenAgent,
  zodSchemaApi,
} from "@legion/contracts";
import {
  LEGION_PHASES,
  type LegionClaimRequest,
  LegionGateRegisterRequest,
  type LegionGrant,
  type LegionIssue,
  LegionP0BoundNumber,
  LegionPlanRegisterRequest,
  type LegionState,
} from "@legion/contracts/legion-api";
import {
  OPEN_BLOCK_ASK_THE_HUMAN,
  OPEN_BLOCK_SETTLES,
  OPEN_BLOCK_WAIVED,
  parseDispatchRef,
  refuseOpenDecisionBlocks,
  resolveIssueDocument,
  resolveIssueDocumentId,
} from "@legion/envoy-client/dispatch-execute";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type DaemonRestartRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
  type StateReader,
} from "@legion/pi-shared/daemon-client";
import {
  type ClaimCapability,
  executePhaseOp,
  isPhaseOp,
  legionToolDescription,
  mintClaimGrant,
  PHASE_OP_SENTENCES,
  type PhaseOpRuntime,
  phaseOpParameters,
  pluginBuildOf,
  readBuild,
  unknownFieldsRefusal,
} from "@legion/pi-shared/legion-phase-ops";
import type { PiApi, RegisteredTool, SessionContext, ToolResult } from "@legion/pi-shared/pi-types";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
import type { z } from "zod";
import pkg from "../package.json";
import { REQUEST_LABEL } from "./controller-open-records";

const BUILD = pluginBuildOf(pkg, import.meta.dir);

export type LegionToolRole = "architect" | "phase-worker" | "controller";

export interface LegionClaimToolSession extends ClaimCapability {
  readonly kind: "architect" | "phase-worker";
}

export interface LegionControllerToolSession {
  readonly kind: "controller";
  readonly sessionID: string;
  readonly reader: StateReader;
}

export type LegionToolSession = LegionClaimToolSession | LegionControllerToolSession;

const AGENT_ACTIONS = [
  "fresh_session",
  "compact",
  "stop",
  "retry",
  "suspend",
  "resume_agent",
] as const;

type AgentAction = (typeof AGENT_ACTIONS)[number];

const isAgentAction = (operation: string): operation is AgentAction =>
  (AGENT_ACTIONS as readonly string[]).includes(operation);

const AGENT_FIELDS = ["claim"] as const;

const OPERATIONS: Readonly<Record<LegionToolRole, readonly string[]>> = {
  architect: [
    "register_gate",
    "register_plan",
    "stop_task",
    "release_children",
    "request_backward_move",
    "retry_or_escalate",
    "escalate",
    "sign_off",
    "report_defect",
    "submit_review",
    "withdraw_defect",
    "close_root",
    "rerun_child",
    "assign_review",
    "read_record",
    "read_release_records",
    "handoff_complete",
    "ready_for_update",
    "declare_wait",
    "read_build",
    "replace_pod",
    "confirm_pod_release",
    "resume_agent",
  ],
  "phase-worker": [
    "request_backward_move",
    "read_record",
    "read_release_records",
    "handoff_complete",
    "ready_for_update",
    "declare_wait",
    "read_build",
    "report_defect",
    "submit_review",
  ],
  controller: [
    "read_build",
    "read_state",
    "set_status",
    "replace_pod",
    "confirm_pod_release",
    ...AGENT_ACTIONS,
    "pause",
    "resume",
    "set_p0_bound",
    "clear_p0_bound",
    "replay_give_up",
    "discard_give_up",
  ],
};

const OPERATION_FIELDS: Readonly<Record<string, readonly string[]>> = {
  register_gate: ["issue", "artifactId", "version", "step", "basis", "basisVersion", "reason"],
  register_plan: ["issue", "artifactId", "version"],
  stop_task: ["issue", "task"],
  release_children: ["issues"],
  retry_or_escalate: ["issue", "decision", "reason", "task"],
  escalate: ["reason"],
  sign_off: ["issue", "task"],
  withdraw_defect: ["issue", "defect", "reason"],
  close_root: ["issue", "reason"],
  rerun_child: ["issue"],
  assign_review: ["issue", "repo", "pull_request", "head"],
  read_build: [],
  read_state: ["issue", "issues", "phase", "settings"],
  set_status: ["issue", "status", "sequence"],
  replace_pod: ["issue"],
  confirm_pod_release: ["issue", "pod_uid", "reason", "confirmed_by", "source"],
  ...Object.fromEntries(AGENT_ACTIONS.map((operation) => [operation, AGENT_FIELDS])),
  pause: ["reason"],
  resume: [],
  set_p0_bound: ["bound", "unbounded", "reason"],
  clear_p0_bound: ["reason"],
  replay_give_up: ["giveUp", "consumer", "throughSeq"],
  discard_give_up: ["giveUp", "consumer", "throughSeq", "reason"],
};

const ISSUE_STATUSES = ["todo", "backlog", "icebox"] as const;

const jsonSuccess = (details: Readonly<Record<string, unknown>>): ToolResult =>
  toolSuccess(JSON.stringify(details), details);

async function replacePod(
  client: LegionDaemonClient,
  parameters: Record<string, unknown>,
  mint: () => Promise<string>
): Promise<ToolResult> {
  const issue = requiredString(parameters, "replace_pod", "issue");
  return jsonSuccess(await client.issuePodUpdate({ grantId: await mint(), issue }));
}

async function confirmPodRelease(
  client: LegionDaemonClient,
  parameters: Record<string, unknown>,
  mint: () => Promise<string>
): Promise<ToolResult> {
  const operation = "confirm_pod_release";
  const request = {
    issue: requiredString(parameters, operation, "issue"),
    podUid: requiredString(parameters, operation, "pod_uid"),
    reason: requiredString(parameters, operation, "reason"),
    confirmedBy: requiredString(parameters, operation, "confirmed_by"),
    source: requiredString(parameters, operation, "source"),
  };
  const grantId = await mint();
  try {
    const { records, warning } = await client.podReleaseConfirmation({ grantId, ...request });
    return warning === undefined
      ? jsonSuccess(records)
      : toolSuccess(`Warning: ${warning}\n\n${JSON.stringify(records)}`, records);
  } catch (error) {
    if (error instanceof LegionDaemonApiError && error.status === 404 && error.code === undefined) {
      throw new Error(
        "confirm_pod_release: the daemon has no route for this operation, so it is older than this plugin. Nothing is recorded."
      );
    }
    throw error;
  }
}

function namedAgent(
  parameters: Record<string, unknown>,
  operation: AgentAction
): { readonly issue: string; readonly role: LegionStepRole; readonly claim?: string } {
  const issue = requiredString(parameters, operation, "issue");
  const role = parameters.role;
  if (typeof role !== "string" || !isStepRole(role)) {
    throw new Error(
      `${operation} requires role ${LEGION_ROLES.join(", ")} or a role of the issue's plan`
    );
  }
  if (parameters.claim === undefined) return { issue, role };
  return { issue, role, claim: requiredString(parameters, operation, "claim") };
}

async function agentAction(
  client: LegionDaemonClient,
  operation: AgentAction,
  request: Readonly<z.input<typeof LegionClaimRequest>>
): Promise<ToolResult> {
  switch (operation) {
    case "compact":
      return jsonSuccess(await client.compact(request));
    case "fresh_session":
      return jsonSuccess(await client.freshSession(request));
    case "stop":
      return jsonSuccess(await client.stopAgent(request));
    case "retry":
      return jsonSuccess(await client.retryAgent(request));
    case "suspend":
      return jsonSuccess(await client.suspendAgent(request));
    case "resume_agent":
      return jsonSuccess(await client.resumeAgent(request));
  }
}

const STATE_FILTERS = ["issue", "issues", "phase", "settings"] as const;

type SummaryClaim = NonNullable<LegionIssue["architect"]>;

const pauseActorWords = (session: string | undefined): string =>
  session === undefined ? "the operator" : `the controller (session ${session})`;

const pauseWords = (id: number, since: string, by: string, reason: string): string =>
  `pause ${id} since ${since} by ${by}: ${reason}`;

function pausedClaimName(issue: string, role: string, token: string): string {
  const agent = tokenAgent(token);
  return agent !== undefined && agent !== role
    ? `${issue} ${role} (claim ${token})`
    : `${issue} ${role}`;
}

function pauseSummary(state: LegionState): string | undefined {
  const paused = state.paused;
  if (paused !== undefined) {
    const claims = paused.waitsOn.map((stop) => pausedClaimName(stop.issue, stop.role, stop.claim));
    const waitsOn =
      claims.length === 0
        ? "no claim"
        : `${claims.length} ${claims.length === 1 ? "claim" : "claims"} — ${claims.join(", ")}`;
    const rows = paused.held.length;
    const holds = rows === 0 ? "no row" : `${rows} ${rows === 1 ? "row" : "rows"}`;
    const by = pauseActorWords(paused.by.kind === "controller" ? paused.by.session : undefined);
    const pause = pauseWords(paused.id, paused.since, by, paused.reason);
    return `paused: ${pause}; waits on ${waitsOn}; holds ${holds}`;
  }
  const lastPause = state.lastPause;
  if (lastPause !== undefined) {
    const by = pauseActorWords(
      lastPause.by.kind === "controller" ? lastPause.by.session : undefined
    );
    const endedBy = pauseActorWords(
      lastPause.endedBy.kind === "controller" ? lastPause.endedBy.session : undefined
    );
    const pause = pauseWords(lastPause.id, lastPause.since, by, lastPause.reason);
    return `last pause: ${pause}; ended ${lastPause.endedAt} by ${endedBy}`;
  }
  return undefined;
}

function p0Summary({ admission }: LegionState): string | undefined {
  if (admission?.p0Holders === undefined || admission.p0Bound === undefined) return undefined;
  const p0Bound = admission.p0Bound;
  let line = `p0 holders ${admission.p0Holders} bound ${p0Bound.bound ?? "none"}`;
  const live = p0Bound.live;
  if (live !== undefined) {
    const by = pauseActorWords(live.setBy.kind === "controller" ? live.setBy.session : undefined);
    line += ` set ${live.bound ?? "none"} by ${by} at ${live.setAt}: ${live.reason}`;
  }
  return line;
}

function wakesWaitingSummary(state: LegionState): string {
  if (state.wakesWaiting === undefined) {
    return "wakes waiting unknown: the daemon left wakesWaiting off this state, as it does for a caller it reads as below contract 53";
  }
  let next: string | undefined;
  let nextAt = Number.POSITIVE_INFINITY;
  for (const wake of state.wakesWaiting) {
    const dueAt = Date.parse(wake.dueAt);
    if (dueAt < nextAt) {
      nextAt = dueAt;
      next = wake.dueAt;
    }
  }
  return `wakes waiting ${state.wakesWaiting.length}${next === undefined ? "" : ` next ${next}`}`;
}

function intakeGiveUpsSummary(state: LegionState): readonly string[] {
  const giveUps = state.intakeGiveUps;
  if (giveUps === undefined) {
    return [
      "intake give-ups unknown: the daemon left intakeGiveUps off this state, as it does for a caller it reads as below contract 228",
    ];
  }
  if (giveUps.consumers.length === 0) return ["intake give-ups (none)"];
  return giveUps.consumers.map(
    (consumer) =>
      `intake give-ups ${consumer.name} open ${consumer.open} newest seq ${consumer.newestSeq}`
  );
}

const SUMMARY_LEGEND =
  "legion state summary. Lines: project; paused: while the project is paused (the pause, since " +
  "when, by whom and why, the claims whose stop it still waits on, how many rows it holds) or " +
  "last pause: once a pause has ended (that pause, then when and by whom it was ended); " +
  "admission cap; slots: the daemon's slots line, what each slot in use is spent on (working, " +
  "stopped, person, issue, idle, each with its oldest time), the started work that waits without " +
  "a slot, and how many holders rank below the first issue that waits for one in the line's own " +
  "order, Dispatch's delivery rank: one board order across projects; " +
  "p0 holders <count> [bound <n|none> [set <n|none> by <who> at <time>: <reason>]], " +
  "the P0 issues holding a slot outside the cap and the P0 bound in force, with the value set " +
  "while the daemon runs that stands; active/waiting/trees/blocked/held, trees <root>... naming the root of every " +
  "live tree, blocked <issue> on <issue>... [cycle <issue>] one per issue a Dispatch link " +
  "or an open child holds, cycle naming the issue above it that its own blocked_by link " +
  "names while that issue waits for it, which no wait ends by itself: a person ends it by " +
  "removing that link, by closing, icing or moving the child, or by finishing the issue above, " +
  "and held <issue> <reason> [by <issue>...] one per issue the workflow holds that is " +
  "neither active nor waiting; wakes waiting <count> [next <earliest due time>], the " +
  "wakes the daemon's pacing holds until their turn, 0 outside a wave, or wakes waiting " +
  "unknown: where the daemon served no count; " +
  "intake give-ups <consumer> open <count> newest seq <stream sequence>, one line for each " +
  "consumer with messages the daemon's intake gave up on and no replay or discard has closed, " +
  "or intake give-ups (none), or intake give-ups unknown: where the daemon served none; " +
  "capability <name> <status> [detail] [config <legion.yaml line>]; " +
  "repository <repo> [(served as <name>)]: <why>, as `legion state` prints it, for each " +
  "repository the live records name that GitHub's last read did not name or a role App is not " +
  "installed on; issues <count>; then " +
  "<KEY> <phase> <status> for every issue the daemon records, with its slot, hold and gate " +
  "when present; done and unrecorded issues have detail only while a claim is not retired. " +
  "The gate line is gate <current> <spec step status>, approved version <version|none> (the " +
  "step's status word as the daemon last told it: approved with an approved version below the " +
  "current one is an approval Dispatch reports current for the current version; " +
  "gate <current> approved <version|none> where the state names no spec step; for a spec step on " +
  "an ancestor's basis, gate <current> open_on_basis|pending_on_basis <ancestor> <version>: open on " +
  "a person's approval of that ancestor version, or waiting on the request for one). Claim lines " +
  "are <role> <claim token> <claim state> <last turn start> <last turn end>; an older daemon " +
  "without a claim map omits the token. A dash means the daemon has no value for that field. " +
  "read_state with issue, issues, phase or settings returns the full records it names.";

function stateSummary(state: LegionState): string {
  const { admission, daemon } = state;
  const lines = [SUMMARY_LEGEND];
  if (daemon !== undefined) {
    lines.push(`project ${daemon.project} boots ${daemon.boots} started ${daemon.startedAt}`);
  }
  const pause = pauseSummary(state);
  if (pause !== undefined) lines.push(pause);
  if (admission !== undefined) {
    lines.push(`admission cap ${admission.cap}`);
    const slots = admission.slots;
    if (slots?.line !== undefined) lines.push(slots.line);
    const p0 = p0Summary(state);
    if (p0 !== undefined) lines.push(p0);
    lines.push(
      `active ${admission.active?.join(" ") || "(none)"}`,
      `waiting ${admission.waiting?.join(" ") || "(none)"}`
    );
    if (admission.trees !== undefined) {
      lines.push(`trees ${admission.trees.join(" ") || "(none)"}`);
    }
    for (const blocked of admission.blocked ?? []) {
      const cycle = blocked.cycle === undefined ? "" : ` cycle ${blocked.cycle}`;
      lines.push(`blocked ${blocked.issue} on ${blocked.blockedBy?.join(" ") ?? "(none)"}${cycle}`);
    }
    for (const held of admission.held ?? []) {
      const by = held.heldBy === undefined ? "" : ` by ${held.heldBy.join(" ")}`;
      lines.push(`held ${held.issue ?? "-"} ${held.reason ?? "-"}${by}`);
    }
  }
  lines.push(wakesWaitingSummary(state));
  lines.push(...intakeGiveUpsSummary(state));
  for (const capability of state.capabilities ?? []) {
    const detail = capability.status === "present" ? "" : ` ${capability.detail}`;
    const config = capability.configLine === undefined ? "" : ` config ${capability.configLine}`;
    lines.push(`capability ${capability.name} ${capability.status}${detail}${config}`);
  }
  for (const liveRepository of state.repositories?.live ?? []) {
    if (liveRepository.repo === undefined) continue;
    const served = liveRepository.servedAs ?? liveRepository.repo;
    const apps = liveRepository.apps;
    const why = [liveRepository.readError, appsNotInstalled(apps, served)].filter(
      (reason): reason is string => reason !== undefined && reason !== ""
    );
    if (why.length === 0) continue;
    const name =
      liveRepository.servedAs === undefined
        ? liveRepository.repo
        : `${liveRepository.repo} (served as ${liveRepository.servedAs})`;
    lines.push(`repository ${name}: ${why.join("; ")}`);
  }
  const keys = Object.keys(state.issues).sort();
  lines.push(`issues ${keys.length}`);
  for (const key of keys) {
    const issue = state.issues[key];
    if (issue === undefined) continue;
    lines.push(`${key} ${issue.phase} ${issue.status}`);
    const inactive = issue.phase === "done" || issue.phase === "unrecorded";
    if (
      inactive &&
      !Object.values(issue.claims ?? {}).some(
        (candidate) =>
          candidate?.role !== undefined &&
          candidate.claim !== undefined &&
          candidate.claim.state !== "retired"
      )
    )
      continue;
    if (issue.slot !== undefined) {
      lines.push(`  slot ${issue.slot.index} since ${issue.slot.admittedAt}`);
    }
    if (issue.holdReason !== undefined) lines.push(`  hold ${issue.holdReason}`);
    if (issue.designGate !== undefined) {
      const gate = issue.designGate;
      const approved = gate.approvedVersion ?? "none";
      let line = `  gate ${gate.currentVersion} approved ${approved}`;
      for (const gatedStep of issue.gatedSteps ?? []) {
        if (gatedStep.step !== "spec") continue;
        line =
          gatedStep.basis === undefined
            ? `  gate ${gate.currentVersion} ${gatedStep.status}, approved version ${approved}`
            : `  gate ${gate.currentVersion} ${gatedStep.status} ${gatedStep.basis.issue} ${gatedStep.basis.version}`;
        break;
      }
      lines.push(line);
    }
    const claims: Array<readonly [string, SummaryClaim]> = [];
    if (issue.claims !== undefined) {
      for (const token of Object.keys(issue.claims).sort()) {
        const entry = issue.claims[token];
        if (
          entry?.role !== undefined &&
          entry.claim !== undefined &&
          (!inactive || entry.claim.state !== "retired")
        ) {
          claims.push([`${entry.role} ${token}`, entry.claim]);
        }
      }
    } else {
      if (issue.architect !== undefined) claims.push(["architect", issue.architect]);
      const deployed = Object.keys(issue.workers ?? {}).filter((role) => !isLegionRole(role));
      for (const role of [...LEGION_ROLES, ...deployed]) {
        const claim = issue.workers?.[role]?.claim;
        if (claim !== undefined) claims.push([role, claim]);
      }
    }
    for (const [name, claim] of claims) {
      lines.push(
        `  ${name} ${claim.state} ${claim.lastTurnStart ?? "-"} ${claim.lastTurnEnd ?? "-"}`
      );
    }
  }
  return lines.join("\n");
}

function appsNotInstalled(
  apps: { readonly implement?: boolean; readonly review?: boolean } | undefined,
  repo: string
): string | undefined {
  if (apps === undefined) return undefined;
  const missing = [
    ...(apps.implement === true ? [] : ["implement"]),
    ...(apps.review === true ? [] : ["review"]),
  ];
  if (missing.length === 0) return undefined;
  const subject = missing.length === 1 ? "App is" : "Apps are";
  return `the ${missing.join(" and ")} ${subject} not installed on ${repo}`;
}

function readState(state: LegionState, parameters: Record<string, unknown>): ToolResult {
  const named = STATE_FILTERS.filter((filter) => parameters[filter] !== undefined);
  if (named.length === 0) return toolSuccess(stateSummary(state));
  if (named.length > 1) {
    throw new Error(
      `read_state takes one of ${STATE_FILTERS.join(", ")}, not ${named.join(" and ")}`
    );
  }
  if (named[0] === "settings") {
    if (parameters.settings !== true) throw new Error("read_state's settings is true");
    return jsonSuccess({ settings: state.settings });
  }
  if (named[0] === "phase") {
    const phase = LEGION_PHASES.find((candidate) => candidate === parameters.phase);
    if (phase === undefined) {
      throw new Error(`read_state's phase is one of ${LEGION_PHASES.join(", ")}`);
    }
    const selected = Object.entries(state.issues).filter(([, issue]) => issue.phase === phase);
    return jsonSuccess({ issues: Object.fromEntries(selected) });
  }
  let keys: readonly string[];
  if (named[0] === "issue") keys = [requiredString(parameters, "read_state", "issue")];
  else {
    const issues = parameters.issues;
    if (!Array.isArray(issues) || !issues.every((issue) => typeof issue === "string")) {
      throw new Error("read_state's issues is a list of issue keys");
    }
    keys = issues;
  }
  const missing = keys.filter((key) => state.issues[key] === undefined);
  if (missing.length > 0) throw new Error(`The daemon has no record for ${missing.join(", ")}`);
  const records = keys.map((key) => [key, state.issues[key]] as const);
  return jsonSuccess({ issues: Object.fromEntries(records) });
}

function toolSchema(pi: PiApi): unknown {
  const z = pi.zod;
  const phaseOp = phaseOpParameters(z);
  return z.object({
    op: z.enum([...new Set([...OPERATIONS.architect, ...OPERATIONS.controller])]),
    issue: phaseOp.issue,
    since: phaseOp.since,
    artifactId: z
      .string()
      .describe(
        "Give the issue document's artifact ID, slug or filename. Use the gate document for register_gate and the plan for register_plan."
      )
      .optional(),
    version: z.number().optional(),
    step: z
      .enum(DESIGN_GATE_STEPS)
      .describe(
        "For register_gate, use criteria for Verification or spec for the primary document. If you omit step, Legion uses the only gated step, or spec when there is no gate. A spec-only deployment also accepts an explicit criteria registration."
      )
      .optional(),
    basis: z
      .string()
      .describe(
        "For register_gate, give the ancestor's document for the same step: dispatch://<KEY>/spec, dispatch://<KEY>/artifact/<slug> or its artifact ID."
      )
      .optional(),
    basisVersion: z
      .number()
      .describe(
        "For register_gate, give the ancestor document's latest version, even if Dispatch carries approval forward from an earlier version. The latest version must have current personal approval or an open request waiting for a person."
      )
      .optional(),
    issues: z.array(z.string()).optional(),
    task: z
      .string()
      .describe(
        "Give the plan_task block ID or default for the project's default steps. stop_task always requires task. For retry_or_escalate, give task if several tasks are held. For sign_off or request_backward_move, give task if several tasks have open steps or several are in accepting."
      )
      .optional(),
    to: phaseOp.to,
    reason: z
      .string()
      .describe(
        "Required for close_root, request_backward_move, escalate, withdraw_defect, pause, set_p0_bound, clear_p0_bound, confirm_pod_release and discard_give_up. Optional for retry_or_escalate. For register_gate, give reason with basis and basisVersion, or omit all three. For rerun_child, put the reason in a Dispatch comment on the child."
      )
      .optional(),
    decision: z.enum(["retry", "escalate"]).optional(),
    summary: phaseOp.summary,
    verdict: phaseOp.verdict,
    wake_at: phaseOp.wake_at,
    waiting_on: phaseOp.waiting_on,
    check_opened_at: phaseOp.check_opened_at,
    look_id: phaseOp.look_id,
    plan_rating: phaseOp.plan_rating,
    plan_reason: phaseOp.plan_reason,
    return_to: phaseOp.return_to,
    failed_tasks: phaseOp.failed_tasks,
    report: phaseOp.report,
    merged_pull_request: phaseOp.merged_pull_request,
    event: phaseOp.event,
    body: phaseOp.body,
    comments: phaseOp.comments,
    pull_request: z
      .unknown()
      .describe(
        'For submit_review, name a pull request with {"repo":"owner/name","number":42}. For assign_review, give only its number. The number must be a positive integer.'
      )
      .optional(),
    round: phaseOp.round,
    defect: phaseOp.defect,
    head: phaseOp.head,
    check: phaseOp.check,
    status: z.enum(ISSUE_STATUSES).optional(),
    sequence: zodSchemaApi(z)
      .number({ int: true, min: 1 })
      .describe(
        "For set_status, copy last_seq after your last write on the issue, including a label, comment or message. Read it immediately before the call with dispatch api --path /api/v1/issues/<KEY>. If that read fails, find the issue's last_seq with dispatch api --path '/api/v1/issues?project=<PROJECT>'."
      )
      .optional(),
    phase: z.enum([...LEGION_PHASES]).optional(),
    settings: z.boolean().optional(),
    role: z
      .string()
      .regex(STEP_ROLE_PATTERN)
      .describe("For an owning architect's resume_agent, give the agent's role and issue.")
      .optional(),
    claim: z
      .string()
      .describe(
        "For controller agent actions, give only this claim token from read_state. For an owning architect's resume_agent, give the claim token too if the role has multiple claims."
      )
      .optional(),
    giveUp: z
      .number()
      .describe(
        "Select one give-up by its positive integer ID from the intake-gave-up notice. Use this instead of consumer and throughSeq."
      )
      .optional(),
    consumer: z
      .string()
      .describe(
        "Select open give-ups for this intake consumer through throughSeq. Copy the consumer name from the read_state summary."
      )
      .optional(),
    throughSeq: z
      .number()
      .describe(
        "With consumer, give the highest stream sequence to include. Use that consumer's newest seq from read_state to select all its open give-ups."
      )
      .optional(),
    bound: z
      .number()
      .describe("For set_p0_bound, give a whole number from 1 to 2147483647 instead of unbounded.")
      .optional(),
    unbounded: z
      .boolean()
      .describe(
        "For set_p0_bound, use true instead of bound to remove the limit on P0 slots, even if legion.yaml sets one."
      )
      .optional(),
    pod_uid: z
      .string()
      .describe(
        "For confirm_pod_release, copy the exact pod UID from the workspace-no-reader notice and the person's answer."
      )
      .optional(),
    confirmed_by: z
      .string()
      .describe(
        "For confirm_pod_release, name the person who answered Done on the Dispatch ask for that pod UID."
      )
      .optional(),
    source: z
      .string()
      .describe(
        "For confirm_pod_release, give the reference to the person's answer, such as dispatch://<KEY>/ask/<id>."
      )
      .optional(),
    repo: z
      .string()
      .describe(
        "For assign_review, give the reviewer's issue repository as owner/name. It must contain the pull request."
      )
      .optional(),
  });
}

function requiredString(
  parameters: Record<string, unknown>,
  operation: string,
  name: string
): string {
  const value = parameters[name];
  if (typeof value !== "string" || value.trim() === "")
    throw new Error(`${operation} requires ${name}`);
  return value;
}

const isWholeFromOne = (value: unknown): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 1;

function giveUpSelection(
  parameters: Record<string, unknown>,
  operation: string
): { readonly giveUp: number } | { readonly consumer: string; readonly throughSeq: number } {
  const { giveUp, throughSeq } = parameters;
  const bulk = parameters.consumer !== undefined || throughSeq !== undefined;
  if (giveUp !== undefined && bulk) {
    throw new Error(`${operation} takes giveUp, or consumer and throughSeq, not both`);
  }
  if (giveUp !== undefined) {
    if (!isWholeFromOne(giveUp)) {
      throw new Error(`${operation}'s giveUp is a give-up's record id, a whole number from 1`);
    }
    return { giveUp };
  }
  if (!bulk) throw new Error(`${operation} requires giveUp, or consumer and throughSeq`);
  const consumer = requiredString(parameters, operation, "consumer");
  if (!isWholeFromOne(throughSeq)) {
    throw new Error(`${operation} requires throughSeq with consumer, a stream sequence from 1`);
  }
  return { consumer, throughSeq };
}

function namedTask(
  parameters: Record<string, unknown>,
  operation: string
): { readonly task?: string } {
  return parameters.task === undefined
    ? {}
    : { task: requiredString(parameters, operation, "task") };
}

function assertOperationInput(
  parameters: Record<string, unknown>,
  operation: string,
  role: LegionToolRole
): void {
  const fields =
    role === "architect" && operation === "resume_agent"
      ? ["issue", "role", "claim"]
      : OPERATION_FIELDS[operation];
  if (fields === undefined) throw new Error(`Unsupported legion operation: ${operation}`);
  const refused = Object.keys(parameters).filter((name) => name !== "op" && !fields.includes(name));
  if (refused.length === 0) return;
  const refusal = unknownFieldsRefusal(operation, refused, fields);
  throw new Error(
    operation === "rerun_child" && refused.includes("reason")
      ? `${refusal}. Say why in a dispatch comment on the child`
      : refusal
  );
}

type BasisDocument =
  | { readonly id: string }
  | { readonly issue: string; readonly document: string };

function basisDocument(basis: string, version: number): BasisDocument {
  if (LegionGateRegisterRequest.shape.basisArtifactId.safeParse(basis).success)
    return { id: basis };
  const ref = parseDispatchRef(basis);
  const owner = ref?.owner;
  if (ref === null || owner?.kind !== "issue" || (ref.kind !== "spec" && ref.kind !== "artifact")) {
    throw new Error(
      `register_gate's basis is the ancestor's document as dispatch://<KEY>/spec, dispatch://<KEY>/artifact/<slug> or its artifact id, not "${basis}"`
    );
  }
  if (ref.version !== undefined && ref.version !== version) {
    throw new Error(
      `register_gate's basis ${basis} names version ${ref.version}, not basisVersion ${version}`
    );
  }
  return { issue: owner.issue, document: ref.id };
}

function registrationBasis(
  parameters: Record<string, unknown>
):
  | { readonly document: BasisDocument; readonly version: number; readonly reason: string }
  | undefined {
  const fields = ["basis", "basisVersion", "reason"] as const;
  const given = fields.filter((name) => parameters[name] !== undefined);
  if (given.length === 0) return undefined;
  if (given.length < fields.length) {
    const missing = fields.filter((name) => !given.includes(name));
    throw new Error(
      `register_gate takes basis, basisVersion and reason together or not at all; this call names ${given.join(" and ")} without ${missing.join(" and ")}`
    );
  }
  const version = LegionGateRegisterRequest.shape.basisVersion
    .unwrap()
    .safeParse(parameters.basisVersion);
  if (!version.success) {
    throw new Error("register_gate's basisVersion is a positive integer");
  }
  return {
    document: basisDocument(requiredString(parameters, "register_gate", "basis"), version.data),
    version: version.data,
    reason: requiredString(parameters, "register_gate", "reason"),
  };
}

async function lookUpDocument<T>(
  operation: "register_gate" | "register_plan",
  issue: string,
  reference: string,
  read: () => Promise<T>
): Promise<T> {
  try {
    return await read();
  } catch (error) {
    throw new Error(
      `${operation} could not look up document "${reference}" on ${issue} in Dispatch: ${messageFor(error)}`
    );
  }
}

const DOCUMENT_ID = {
  register_gate: LegionGateRegisterRequest.shape.artifactId,
  register_plan: LegionPlanRegisterRequest.shape.artifactId,
} as const;

async function documentIdOf(
  operation: keyof typeof DOCUMENT_ID,
  dispatch: () => Promise<DispatchClient | undefined>,
  issue: string,
  reference: string
): Promise<string> {
  if (DOCUMENT_ID[operation].safeParse(reference).success) return reference;
  const board = await dispatch();
  if (board === undefined) {
    throw new Error(
      `${operation} cannot look up document "${reference}" on ${issue}: this pane has no Dispatch configured; pass the document's id`
    );
  }
  return lookUpDocument(operation, issue, reference, () =>
    resolveIssueDocumentId(board, issue, reference)
  );
}

const OPEN_BLOCKS_UNDER_A_BASIS = {
  call: "legion register_gate",
  // kept for one release: stored-ask-state
  decidedBy: "version",
  effect:
    "A basis opens the step with no person's review of this document, so its open question would go unanswered, and answering one writes a new version, which this registration does not name.",
  remedy:
    "Do not register on a basis over an open block. " +
    OPEN_BLOCK_ASK_THE_HUMAN +
    " " +
    OPEN_BLOCK_SETTLES +
    " " +
    OPEN_BLOCK_WAIVED +
    " and write their decision into the text with dispatch doc-edit. Then register the new version.",
} as const;

export function createLegionTool(deps: {
  readonly pi: PiApi;
  readonly daemon: () => LegionDaemonClient;
  readonly session: (context: SessionContext) => LegionToolSession;
  readonly controllerGrant: (sessionId: string) => Promise<LegionGrant>;

  readonly onUpdateAnswered: (context: SessionContext) => void;
  readonly onWaitDeclared?: (context: SessionContext, id: string) => void;
  readonly env?: PhaseOpRuntime["env"];
  readonly handoffReport: PhaseOpRuntime["handoffReport"];
  readonly branchHead: PhaseOpRuntime["branchHead"];
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  readonly restartClock?: Pick<DaemonRestartRetry, "now" | "sleep">;
}): RegisteredTool {
  const {
    pi,
    daemon,
    session,
    controllerGrant,
    onUpdateAnswered,
    handoffReport,
    branchHead,
    dispatch,
    restartClock,
  } = deps;
  return {
    name: "legion",
    label: "legion",
    description: legionToolDescription({
      envoyPublish: "envoy_publish",
      before:
        "Every role can call `read_build`. Controllers use the Controller operations section. " +
        "Architects and phase workers use the shared operations for their assigned roles. " +
        "Architects use the Architect operations section, which links to the recovery operations they share with controllers.\n\n" +
        PHASE_OP_SENTENCES.readRecord +
        PHASE_OP_SENTENCES.readReleaseRecords,
      after:
        PHASE_OP_SENTENCES.requestBackwardMove +
        PHASE_OP_SENTENCES.reportDefect +
        PHASE_OP_SENTENCES.submitReview +
        PHASE_OP_SENTENCES.readBuild +
        "\n\n### Architect operations\n\n" +
        "- `withdraw_defect (issue, defect, reason)`: Withdraw a defect on an issue you own. Copy the ID from `report_defect`. " +
        "Give a brief reason without a decision block. On `DEFECT_REASON_TOO_LONG`, shorten the reason and retry. " +
        "For a failed check, change the Verification document and obtain approval instead. " +
        "If the defect records an unmerged task commit, it needs proof that a merge contains that commit. " +
        "An ordinary defect already carried by a merged change cannot be withdrawn. " +
        "Ask the person who requested new work to mark the issue done if that request should end without a pull request. " +
        "A successful withdrawal returns the defect ID and `withdrawn` state.\n" +
        "\n#### Design gate and plan\n\n" +
        "- `register_gate (issue, artifactId, version, step)`: Register a gate document for your own tree root. " +
        "Use a positive version number. If no step is gated, register the current spec without requesting approval.\n" +
        "  - If a gated step needs a person's approval of the root document, request it separately in Dispatch. `register_gate` reads approval but does not request it.\n" +
        "  - For a basis, give `basis`, `basisVersion` and `reason`. Give the latest versions of both documents. " +
        "Use the nearest ancestor with a review or open approval request for the same step. " +
        "That ancestor needs the `legion` label and must not be accepted yet. Resolve open ask blocks in the gate document. " +
        "Put all the root's checks in its Verification document. Each must serve a requirement of that ancestor. The root defines no requirements of its own.\n" +
        "  - If a person's approval still counts for the root's document, it takes precedence over the basis. " +
        "Otherwise the step opens on the ancestor's current personal approval or waits for its open request to a person. " +
        "Read the recorded gate after registration to see which approval applies.\n" +
        "- `register_plan (issue, artifactId, version)`: Register a Markdown plan on an issue you own, at a positive version number. " +
        "Register a root's plan before its gate opens. Register a child's plan before `release_children`. " +
        "If Legion has no record of the child, Dispatch must show `triage`, `backlog`, `icebox` or `todo`.\n" +
        "  - Define each task with a `plan_task` block. List built-in and custom roles in `steps`, in execution order. Use each role once per task. " +
        "Omit `steps` to use the project's `default_steps`, which can name only built-in roles.\n" +
        "  - Define a `plan_role` with its name as the block ID, its `type`, its `model` and its prompt as the block text. " +
        "Use a Dispatch block schema version at or above `plan_role`'s `creatable_since` in the manifest.\n" +
        "  - For a custom role the plan does not define, use `.legion/roles/<role>.md` in the issue repository. " +
        "Legion reads these files at one commit of the default branch and stores their definitions with this plan version. " +
        "Only files for built-in roles can set `mode: overlay` or `mode: replace`. They change the built-in role's text, not its definition.\n" +
        "  - Include `implementer` in a task with no `needs` or with an implementation step. " +
        "Place other implementation steps before `implementer`. Place `tester`, `reviewer` and `acceptance:owner` after it. " +
        "A task with dependencies and no implementation can omit `implementer`. A test or review task reads the pull request from those dependencies' combined work.\n" +
        "  - Add an optional identity key after the role, as in `planner:k implementer:k tester reviewer`. " +
        "Use lowercase letters, digits and hyphens, starting with a letter. Use at most 32 bytes. Use `owner` for acceptance. " +
        "Reuse a key to keep an agent identity, not to share a session across roles. Assign independent checks to a different agent from the implementer.\n" +
        "    A retained key keeps its agent name when the role matches and no other agent reserves it. " +
        "Legion uses the step's own role claim otherwise and assigns numbered names when necessary, such as `implementer-2`. " +
        "Steps without keys have separate agents.\n" +
        "  - List dependencies in `needs` using the plan's document slug: `dispatch://<KEY>/artifact/<slug>#b-<id>`. " +
        "For example, use `plan-md` for `plan.md`. For a primary document you can use `dispatch://<KEY>/spec#b-<id>`.\n" +
        "A task starts from the combined work after its dependencies pass their steps. Their pass does not permit a merge by itself. " +
        "Independent tasks can run together. Leave one task that no other task needs. Only that task merges the issue's work and runs its retro. " +
        "If it has no implementation step, its owner reports the retro with `handoff_complete`, `plan_rating` and `plan_reason`.\n" +
        "  - Change only the text of a running task, or stop it first to change its steps, dependencies or roles. " +
        "New starts read the new text. Use `running` to find the current step and its role when you need to message its worker. " +
        "The `register_plan` result lists tasks, their dependencies, which tasks the version added, and their declared `steps`. A task using the defaults shows `[]`.\n" +
        "  - Correct every cause of `PLAN_REFUSED`. The result can give examples and a count of further causes. " +
        "Keep tasks with recorded implementation work, including unmerged work from earlier runs. " +
        "A branch, pull request or step run can count as work even if there is no open pull request. " +
        "Legion refuses changes to finished tasks and plans for work that started before it tracked plans.\n" +
        "  - Use the same document and a newer version to change the plan. Registering the version in force again adds you to the list of agents who registered it. " +
        "On `PLAN_STALE_GENERATION`, read the new run before registering the plan again. " +
        "Legion refuses registrations for a closed tree whose record is still present. " +
        "If the issue's experiment group uses default steps, change only the text of the running `default` task. Repeating `PLAN_NOT_TAKEN` changes nothing.\n" +
        "- `stop_task (issue, task)`: Stop a task on a recorded issue in your tree. Tasks that need it wait. Other tasks continue. " +
        "Legion holds the issue only if no other task runs. If its first step has not run, Legion first selects the plan that would run. " +
        "For a next change after a merge, use the plan registered for that change or the default steps. Earlier plans do not carry over. " +
        "On an ordinary restart, Legion can retain an earlier plan instead of the newest or default plan to preserve recorded implementation work. " +
        "To restart a stopped task, register a new plan version that changes it. You can replace the task only if it has no implementation work. " +
        "A person can also set a root held for the stop to `todo`. The task restarts at its first step. " +
        "If the task never started, it still waits for its gate and admission.\n" +
        "A task whose plan role uses a model the deployment no longer lists stays stopped. `retry_or_escalate` does not restart stopped tasks.\n" +
        "  - Use a new plan version instead on a root awaiting its first human decision. You can stop the task after that answer. " +
        "Act on the children instead for a parent in `awaiting_children`. An experiment group that runs default steps refuses stops. " +
        "On `TASK_STALE_GENERATION`, read the issue again before deciding whether to stop a task.\n" +
        "  - Stopping a task does not free its step's admission slot. To pause work, ask the controller to move the issue to backlog under the deployment's status-write rules.\n" +
        "- `retry_or_escalate (issue, decision, task?, reason?)`: Decide what to do with a task held after its worker failed. " +
        "Use `retry` to restart its worker in the phase where it failed. Use `escalate` to keep it held and notify the controller. " +
        "Legion includes an optional reason in the restarted worker's task or the controller's notice. " +
        "The issue stays held with the task only if no other task runs.\n" +
        "- `escalate (reason)`: Ask your project's controller to act on an agent or move a tree to backlog. " +
        "Use `resume_agent` yourself for a suspension Legion placed on an agent of an issue you own. " +
        "Name the agent or tree, the action and the evidence. Legion queues a notice on your issue but takes no action directly. " +
        "An automatic retry after a daemon restart does not send a second notice.\n" +
        "\n#### Acceptance and close\n\n" +
        "- `sign_off (issue, task?)`: Accept a task in `accepting` on an issue you own. " +
        "Wait for the work of its dependencies to join before accepting (`SIGNOFF_JOIN_WAITING`). " +
        "Acceptance advances the task. A non-merging task can finish its steps as `passed`, not `done`, and can still be sent back. " +
        "The merging task can wait for proof about its joined commits before entering `merging`. " +
        "New runs open the retro on first entering `merging`. Runs that kept a separate `retro` phase can complete it before merging. " +
        "A pull request that already merged with no remaining hold needs no merger. " +
        "A return from `merging` ends the open retro. A later acceptance does not open it again. Check the task record after signing off. " +
        "On `SIGNOFF_STALE_GENERATION` or `SIGNOFF_STALE_ENTRY`, read the issue and its evidence again before deciding.\n" +
        "- `close_root (issue, reason)`: Close your tree root before it starts work, while admitted or waiting for a person. " +
        "A held root also qualifies if no worker began a turn, no branch contains unmerged work and no pull request is open. " +
        "On `CLOSE_BRANCHES_UNREAD`, retry after GitHub can show whether the branches have work. " +
        "If the root's work already merged, finish its checks instead of calling `close_root`. " +
        "On `CLOSE_CHECKS_NOT_PASSING`, record each named check's pass or change the Verification document before retrying.\n" +
        "- Resolve holds in order before accepting or closing:\n" +
        "  1. Finish issues below yours that are still in the workflow.\n" +
        "  2. Wait for roots that rely on your approval to finish or leave the workflow.\n" +
        "  3. Finish or end open Dispatch children, including children running as their own trees.\n" +
        "  For `sign_off`, issues in `verifying` do not count in the first check. " +
        "Prove that the parent's tested base contains every merge it needs from its children. " +
        "If evidence is missing, use the architect's acceptance procedure to identify the proof and who independently decides each check. " +
        "Missing evidence alone needs no backward move.\n" +
        "Only the architect of a root that relies on your approval, or a person, can move that root. " +
        "If a child belongs to another project, its architect or a person acts instead. " +
        "To start that child, its project's daemon needs Dispatch status `todo` and the `legion` label. Its architect comes from that project. " +
        "Leave that child out of your release.\n" +
        "- When a parent waits in `awaiting_children`, act on its open children. " +
        "When no open child remains, Legion restores the held start, even if the parent's pull request merged during the wait. " +
        "If the pull request has not merged and the held step is after `implementer`, the task returns to its first step after `implementer`. " +
        "That step can use a custom role. Otherwise, the task goes back to the held start. " +
        "Read the parent's record again. A merged parent may still need sign-off. Follow the architect's acceptance procedure.\n\n" +
        "- `close_root` writes `done`. When acceptance writes `retro`, or a root close writes `done`, Legion records the operation after Dispatch takes the status. " +
        "On `SIGNOFF_CHILD_OPEN`, resolve the named children. On `ISSUE_CHANGED`, read the issue again before deciding whether to retry. " +
        "If Dispatch does not take the status, Legion does not record the operation.\n" +
        "\n#### Children\n\n" +
        "- To end a child you own before its work merges, write the status in Dispatch. " +
        "Use `dispatch issue-update --issue <KEY> --status done --reason '<why>'` for finished work, a fold or work no longer needed. " +
        "For a fold, name the issue that takes the work. " +
        "For each issue that waits on this child, change its blocker first: `dispatch issue blocker add --issue <dependent> --blocked-by <carrier>`, " +
        "then `dispatch issue blocker remove --issue <dependent> --blocked-by <child>`. " +
        "Find dependent issues under Referenced by in `dispatch read`. Leaving blockers on the child can let dependent work start too soon. " +
        "Have the worker push any work the carrier needs before writing `done`.\n" +
        "- If the child's open pull request should not merge, remove it from the merge queue first (`dequeuePullRequest` in GraphQL). " +
        "Close it with your own GitHub App (`gh pr close`) before writing `done`, or immediately after if you already wrote `done`.\n" +
        "- When the child leaves the workflow, Legion stops other workers but keeps any open retro and the merged child's production check. " +
        "Legion keeps their current turns and pods they still need. The notice to a kept worker ends its phase work and tells a retro worker that the retro follows.\n" +
        "- Legion sets back an agent's exit write (`done`, `backlog`, `icebox` or `triage`) during `verifying` or an active next change. " +
        "It also intercepts an agent's `done` after the child's work merged in this run. " +
        "The owning architect's `done` can move a stopped, merged child to `verifying` instead of closing it. " +
        "Follow `close-waits` and read `close-wait.md`. Finish the checks or involve a person. " +
        "Repeat a reversed write only after the stated cause clears and you decide that the move still fits.\n" +
        "- Write `backlog` or `icebox` on a person's instruction, or start a restart with `backlog` then `rerun_child`. " +
        "Comment on the child with the reason. Leave children already at `done` unchanged.\n" +
        "- After a write, read the child with `dispatch read --issue <KEY>`. For a recorded child, also wait until `read_record` shows the move. " +
        "For a child Legion never recorded, use Dispatch: `done` and `icebox` stop it holding the parent. `backlog` and `triage` do not. " +
        "If a child cannot finish or take one of these moves, ask a person and wait for the answer before accepting or closing.\n" +
        "- `release_children (issues)`: Release a list of children under you to `todo`. Legion can also release a child already at `todo`. " +
        "Omit children from other projects or the whole call fails. " +
        "If another Dispatch write changes a child during release, `ISSUE_CHANGED` names that child and the ones already written. " +
        "Earlier writes stand. Read the changed child again and decide whether to call `release_children` with the same list.\n" +
        "  - `released` lists children Legion accepted. `started` lists those that started during the call. `held` lists only those waiting on blockers. " +
        "Read the record if `released` names a child that neither `started` nor `held` lists.\n" +
        "- `rerun_child (issue)`: Return a child below you in your tree to `todo` after it leaves the workflow. " +
        "A merged child starts a next change if Legion has its merge base and head. Register a plan for that change or let it use default steps. " +
        "An unclosed child removed from the workflow, or one a person confirmed never merged, restarts with its newest plan or default steps. " +
        "Legion can retain an earlier plan if the restart would otherwise omit recorded work. " +
        "Otherwise, Legion waits for the merge read before starting work. A child in another project or one still in the workflow cannot be rerun. " +
        "On `ISSUE_CHANGED`, read the child and decide again if a different write changed it or is still in progress. " +
        "If Legion has not taken a Dispatch status change, wait until it does before deciding again.\n" +
        "- If a release or rerun reports that a write may have landed, read the child's status and decide again. It may already be `todo`.\n" +
        "\n#### Review assignment\n\n" +
        "- `assign_review (issue, repo, pull_request, head)`: Assign a pull request to the reviewer of an issue in your tree. " +
        "Give the current full 40-character lowercase head from GitHub. Assign it before asking for the review. " +
        "The assigned target takes precedence even when the reviewer's task has an open pull request. " +
        "You can assign a pull request an issue already records or links. Recording or linking it later does not clear the assignment. " +
        "Use the named issue's repository. `REVIEW_REPOSITORY_MISMATCH` means a different repository. `ISSUE_OUTSIDE_TREE` means the issue is outside your tree. " +
        "`PULL_REQUEST_NOT_FOUND` means GitHub could not find the pull request. `PULL_REQUEST_FROM_FORK` means its head is in a fork. These refusals record no assignment. " +
        "A reviewer already running at another head restarts at the assigned head after its turn or before its next task. " +
        "Assign the new head if a push arrives before the review. An approval GitHub still counts needs no new assignment. " +
        "If GitHub reports a different head at launch, Legion waits up to 3 hours 5 minutes for a new assignment. It then fails that launch. " +
        "A new assignment retries a reviewer that failed with `assigned_head_moved`, not one that failed otherwise. " +
        "On `DAEMON_STOPPING`, the assignment is recorded but the retry did not start. Assign again after the daemon returns. " +
        "On `HEAD_NOT_CURRENT`, assign the head GitHub reports. On `GITHUB_UNREAD` or `REVIEW_ASSIGNMENT_STALE`, read the pull request and issue again before assigning. " +
        "A new assignment replaces the previous one. To replace an unfinished side review, assign the reviewer's task pull request at the head GitHub reports. " +
        "A confirmed review at the assigned target and head clears the matching assignment. An identical request that returns the recorded review counts too. " +
        "After the replacement review, the next launch reads the task's pull request at its current head. Starting the issue's next change clears any unfinished assignment.\n" +
        "\n#### Recover a pod or agent you own\n\n" +
        "You can use `replace_pod`, `confirm_pod_release` and `resume_agent` for your own issue and for descendants whose architects do not hold their roles. " +
        "`ISSUE_NOT_OWNED` names the current owner. `ISSUE_NOT_FOUND` means Legion has no record of the issue.\n" +
        "- Use `replace_pod` when a notice asks for another update round. Follow Pods below.\n" +
        "- Use `confirm_pod_release` only after a person answers Done in Dispatch on an ask for the exact pod UID. Follow the conditions in Pods below.\n" +
        "- Use `resume_agent` when no role runs in the pod or you need a suspended agent. Give `issue` and `role`. If the issue has multiple claims for that role, give `claim` too. " +
        "An architect can lift only a suspension Legion placed. On `SUSPENDED_BY_CONTROLLER` or `SUSPENDED_BY_OPERATOR`, ask the named party to lift its suspension.\n" +
        "\n### Controller operations\n\n" +
        "- `read_state`: Read the project summary without arguments. It lists admission, wake pacing, pause, capabilities and open intake give-ups. " +
        "It shows GitHub read or App installation failures for repositories Legion has checked. " +
        "It also lists recorded issues, including each active issue's slot, hold, gate, claims and last turn times. " +
        "For full records, supply exactly one of `issue`, `issues`, `phase` or `settings: true`.\n" +
        "- `set_status (issue, status, sequence)`: Move an issue in your project to `todo`, `backlog` or `icebox`. " +
        `For each open request from a person, put the \`${REQUEST_LABEL}\` label on the issue that records it. The controller's re-read uses this label to find the request after a restart or compaction. ` +
        "A new root is eligible for admission only when it is `todo` and has the `legion` label. " +
        "For backlog or icebox, follow the controller's role and deployment instructions and cite the reason on the issue. " +
        "On `ISSUE_CHANGED`, read the issue again, decide again and use its new `last_seq`. " +
        "Read the status first if a 409 `ISSUE_CHANGED` or a 502 says the write may have landed. " +
        "After three `ISSUE_CHANGED` refusals for one issue in one turn, wait until the next wake. Say so in your reply.\n" +
        "- To restart a root:\n" +
        "  1. Move it to `backlog`.\n" +
        "  2. Call `read_state` with `issue` to check every architect and worker claim on the root.\n" +
        "  3. Read `last_seq` again. Set `todo` only when all those claims are suspended, failed or retired.\n" +
        "  4. If a claim has not stopped or three `ISSUE_CHANGED` refusals prevent `todo`, comment within 10 minutes of the `backlog` write. " +
        "Start with `Parked by Legion while it waits on:` and give the reason. End the turn and check on the next wake.\n" +
        "\n#### Pods\n\n" +
        "- `replace_pod (issue)`: Request replacement of a pod in your project as controller, or on an issue you own as architect. " +
        "Use this instead of deleting the Sandbox and risking unpushed work. " +
        "Before requesting, read the issue and note `locator.sandbox.podUid`. Give `issue` to `read_state` as controller or to `read_record` as architect. Push work you can save. " +
        "Legion asks affected roles to push and answer `ready_for_update`. " +
        "The round can proceed early if every role it asks answers, no turn runs and activity reports since the last turns show no running background work. " +
        "At the bound Legion stops waiting for these conditions. It still checks the workspace before replacement.\n" +
        "  - Use this response's `reasons`, even if `opened` is false and the round was already open. " +
        "The round normally keeps the pod if the read fails or finds work that no branch or tag on origin holds. " +
        "If the reasons start with `[breaks the pod]`, an ordinary read can fail or find work and the round can still replace the pod. " +
        "A valid `confirm_pod_release` can also allow replacement when no reader can read the pod. Preserve work rather than relying on a failed read.\n" +
        "  - If a project pause stopped a role in the pod, replacement needs a clean read of every head on its disk. " +
        "Neither `[breaks the pod]` nor release confirmation bypasses that check. " +
        "An unused post-pause pod also needs a read of every head. If that read finds no reader, valid confirmation can permit release if no pause stop covers the pod. " +
        "If an all-head read keeps the pod and a launch waits for the round, Legion sends `update-stalled` to the issue's architect. " +
        "The notice says the round ended without replacement.\n" +
        "  - A suspension or an unready repository cache that the replacement needs can hold the round past its bound. " +
        "Lift a suspension you can lift, or ask the controller or operator to lift theirs. " +
        "A replacement that reuses a complete checkout of the same repository on its kept volume need not wait for the cache pod to finish cloning. " +
        "Legion still checks the cache resources needed for provisioning. " +
        "Legion sends the issue's architect one `update-stalled` notice if an open round remains blocked past its bound. " +
        "A `pod-wait-held` notice can instead report that an automatic round has not opened because its cache is not ready.\n" +
        "  - The result gives `round`, `reasons` and `opened`. If `opened` is false, the request returned an existing round. " +
        "Read the same issue again with your role's read operation. While any claim's `updateRound` matches `round`, the round is still open. " +
        "An unchanged pod UID at that point means only that replacement has not happened yet. Do not retry just because the bound passed. " +
        "Once no claim carries that round, compare the current pod UID with the original. An unchanged UID then means Legion kept the pod. " +
        "A failed read or a record with no current pod UID does not show whether Legion kept the pod.\n" +
        "  - Wait for resume if the project is paused. On `POD_HELD_BY_PAUSE`, check again at a later wake. " +
        "After resume, a pod a role still needs can stay held until a role is ready. " +
        "Legion can run a round without waking roles when no role needs the held pod, including launches waiting only for its replacement. " +
        "Wait an hour before retrying a failed read. If no reader can read the pod, the `workspace-no-reader` notice tells the issue's architect what to do. " +
        "Legion can also release an unused held pod after its idle period, with the same workspace check for a pod-owned disk.\n" +
        "  - Retry after the reported change, limit or delay clears (`POD_CHANGING`, `POD_UPDATE_LIMITED`, `POD_UPDATE_BUSY`). " +
        "On `NO_CLAIM`, check the issue's project. For your project, wait for a non-retired claim. " +
        "For another project, leave the pod to that project's controller. For `NO_POD`, check the message. " +
        "If no claim has a process in a pod, wait for one to run. If a pod has no worker that can answer, retry a failed agent or wait for registration. " +
        "On `POD_UPDATE_NOT_RECORDED` or `POD_UPDATE_FAILED`, check the claims' `updateRound` before retrying. The round can still open.\n" +
        "- `confirm_pod_release (issue, pod_uid, reason, confirmed_by, source)`: Record a person's Done on a Dispatch ask for the exact pod UID. " +
        "Use all five fields after Legion keeps the current pod because no reader can read it. " +
        "If an earlier read found work, have a role push it and wait for a later read that finds it gone. " +
        "To preserve work, use `docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md`. " +
        "Confirm once no role of the issue is in a turn. On `POD_UNREAD`, check again later. " +
        "The result lists the failed reads and confirmations, not whether the pod was deleted. Read the issue's pod UID to check.\n" +
        "  - This records permission to delete a disk no reader can read. It does not stop a role or delete the disk itself.\n" +
        "  - Idle release, replacement and launch cannot use the confirmation if a project pause stopped a role or still needs to stop it. " +
        "For that pod, only cleanup after the issue leaves and no retro needs the pod may use it. " +
        "A recorded pause stop produces a warning while the issue or retro still needs the pod. A pending stop does not produce that warning.\n" +
        "  - A repeat for the same pod returns the original confirmation if the checks still pass and no role has since started or begun a turn. " +
        "After a role start or turn, confirm again only on a person's Done that covers the new work.\n" +
        "\n#### Agents\n\n" +
        "- For `stop`, `retry`, `suspend`, `resume_agent`, `fresh_session` and `compact`, give only `claim`, the agent token from `read_state`. " +
        "Do not pass `issue` or `role`. These actions cannot target the controller's own claim. " +
        "`stop`, `retry`, `suspend` and `resume_agent` return the claim state and any suspension (`suspendedBy`, `suspensionHeld`, `suspensionHeldBy`). " +
        "`compact` reports whether it compacted the session. `fresh_session` can report a refused or delayed restart in `phaseNotRestarted`.\n" +
        "- `stop`: Retire the agent and keep its recorded session. An active turn ends immediately without finishing. " +
        "Use `retry` to restart it with that session or `fresh_session` to discard it. A phase start can also restart it. Suspend a root architect instead.\n" +
        "- `suspend`: Stop the agent but retain its session and task. Let its current turn end, up to the stop timeout. " +
        "Until then, the result shows `suspensionHeld`. Use `resume_agent` or the operator's `legion claims resume` to lift the suspension.\n" +
        "- `resume_agent`: Restart a suspended agent and deliver the task it owes. It uses the recorded session, or a new one if none remains. " +
        "The result can show `launching`. Check `read_state` for the result of the launch.\n" +
        "- `retry`: Restart a failed or retired agent with fresh launch budgets. It uses the recorded session, or a new one if none remains. " +
        "A phase worker resumes through its current phase. A queued phase start can still show `failed` or `retired` before it runs. " +
        "Check `read_state` rather than retrying again. If `phaseNotRestarted` names an admission wait, wait for a slot. The result can name the issues it waits on. " +
        "Use `resume_agent` on a suspended agent instead.\n" +
        "- `compact`: Shorten a running Oh My Pi agent's session when a provider keeps refusing it. " +
        "The agent keeps its session and workspace. Check the result before assuming Legion redelivered its task. " +
        "On `CLAIM_NOT_RUNNING`, read the claim state. Use `retry` or `resume_agent` to keep a failed, retired or suspended agent's session. " +
        "Use `fresh_session` if you need a new session or Legion found no live process for a claim marked working.\n" +
        "- `fresh_session`: Replace the session of an agent that needs recovery. The old conversation is lost. " +
        "Legion can restart a claim marked working with no live process and return the task from its interrupted turn. " +
        "It also reaches a claim that registered but is not ready.\n" +
        "If a phase worker owes no task, Legion tries to start its current phase. Read `read_state` for a launch in progress or queued. " +
        "An empty result means the launch started or was queued, not that the agent is running. " +
        "If `phaseNotRestarted` names an admission wait, a suspended agent resumes immediately and its phase task waits for a slot. " +
        "Failed or retired claims stay that way until a slot opens, with the old session gone. " +
        "For other `phaseNotRestarted` results, read the claim. If an operator suspension holds it, ask the operator to lift it. " +
        "Otherwise retry `fresh_session` after a refused restart only if the claim is suspended.\n" +
        "- On `CLAIM_IN_A_TURN` or `CLAIM_UNSETTLED`, check `read_state` and let the indicated turn, compaction, launch or suspension settle. " +
        "A missing or unreadable process record is not proof that the process is gone.\n\n" +
        "- Only the operator can lift an operator suspension, including one waiting for a turn to end. Ask the operator on `SUSPENDED_BY_OPERATOR`. " +
        "This applies to `stop`, `retry`, `suspend`, `resume_agent` and `fresh_session`. `compact` reports its own claim refusal instead. " +
        "If the operator's suspension takes over before `fresh_session` drops the session, Legion keeps it and refuses the request. " +
        "If Legion already dropped it, a successful response can still report a refused restart in `phaseNotRestarted`. " +
        "For a claim already suspended before the call, that refusal names how the operator lifts the hold. " +
        "If this call stopped the agent, the refusal can instead report its state. Ask the operator to lift the hold in either case.\n" +
        "\n#### Project controls\n\n" +
        "- `pause (reason)`: Pause the project without naming an issue. Legion stops admitting issues and retains agents' conversations and pods. " +
        "Roles other than the controller stop at turn end, or immediately if idle. Their queued tasks, wakes and notices wait for `resume`. " +
        "Among agent actions, `stop` and `suspend` still work during a pause. `fresh_session`, `compact`, `retry`, `resume_agent` and `replace_pod` are refused. " +
        "A project release in progress or missing pause configuration can prevent a pause. A second pause does not replace the current one.\n" +
        "- `resume`: End the project's pause, including one the operator started. Legion starts each role with pending work once, paced only if the operator set a positive wake rate. " +
        "Other roles wait for a wake. Individually suspended agents still need an authorized resume. " +
        "The result shows the ended pause and how many items it released. A project without an active pause does not resume.\n" +
        "- `set_p0_bound (bound or unbounded, reason)` and `clear_p0_bound (reason)`: Override or restore the configured limit on P0 slots. Neither takes an issue. " +
        "Change it only on a person's instruction and cite it in `reason`. P0 priority comes from the issue or its nearest ancestor with a priority. " +
        "P0 issues start outside the regular admission cap. The new limit applies on the change's admission pass without a restart. " +
        "A lower limit stops no running issue. At the limit, P0 issues wait in delivery-rank order. " +
        "The `p0 holders` line in `read_state` shows the effective limit and any live override. Read `configured` in the set or clear result for the configured limit.\n" +
        "\n#### Intake give-ups\n\n" +
        "- `replay_give_up`: Retry messages that Legion could not decode, or that failed too many times when it tried to apply them. " +
        "Replay after a fix for the recorded error is running. Legion processes the messages as live deliveries without publishing them again. " +
        "Select one ID with `giveUp`, or select open records with `consumer` and `throughSeq`. Replaying by ID can undo a discard. " +
        "Legion tries at most 100 records in stream order and continues past failures. " +
        "The result lists each outcome and the number of open records left in the selection. " +
        "`applied`, `already applied` and `no fact` close a record. `failed` returns the new error and Legion tries to store it. " +
        "An open record stays open. A discarded record stays discarded.\n" +
        "- `discard_give_up`: Close records that can never apply without applying them. Use the same selection as replay. " +
        "Give a nonblank reason of at most 2,048 characters. The result lists the IDs it closed. " +
        "Replay refuses a record that an earlier replay closed. Discard refuses any closed record. " +
        "If a replay holds the record, wait for its result before trying again. These operations require a daemon that runs intake.\n\n",
    }),
    defaultInactive: true,
    parameters: toolSchema(pi),
    execute: async (_id, parameters, signal, onUpdate, context) => {
      const restart: DaemonRestartRetry = {
        ...restartClock,
        ...(signal === undefined ? {} : { signal }),
        onRetrying: (message) => {
          if (typeof onUpdate === "function") {
            onUpdate({ content: [{ type: "text", text: message }], details: {} });
          }
        },
      };
      try {
        const active = session(context);
        const operation = requiredString(parameters, "legion", "op");
        if (!OPERATIONS[active.kind].includes(operation)) {
          throw new Error(
            `${operation} is not available to ${active.kind === "architect" ? "an" : "a"} ${active.kind} session`
          );
        }
        if (active.kind !== "controller" && isPhaseOp(operation)) {
          const answer = await executePhaseOp(
            {
              daemon: daemon(),
              claim: active,
              build: BUILD,
              handoffReport,
              branchHead,
              restart,
              onWaitDeclared: (id) => deps.onWaitDeclared?.(context, id),
              ...(deps.env === undefined ? {} : { env: deps.env }),
            },
            parameters
          );
          if (operation === "ready_for_update") onUpdateAnswered(context);
          return jsonSuccess(answer);
        }
        assertOperationInput(parameters, operation, active.kind);
        const client = daemon();
        if (active.kind === "controller") {
          if (operation === "read_build") {
            return jsonSuccess(await readBuild({ daemon: client, build: BUILD }));
          }
          if (operation === "read_state")
            return readState(await client.state(active.reader), parameters);
          if (isAgentAction(operation)) {
            const claim = requiredString(parameters, operation, "claim");
            const { grantId } = await controllerGrant(active.sessionID);
            return await agentAction(client, operation, { grantId, claim });
          }
          if (operation === "pause") {
            const reason = requiredString(parameters, operation, "reason");
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.projectPause({ grantId, reason }));
          }
          if (operation === "resume") {
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.projectResume({ grantId }));
          }
          if (operation === "set_p0_bound" || operation === "clear_p0_bound") {
            const reason = requiredString(parameters, operation, "reason");
            if (operation === "clear_p0_bound") {
              const { grantId } = await controllerGrant(active.sessionID);
              return jsonSuccess(await client.p0BoundClear({ grantId, reason }));
            }
            const { bound, unbounded } = parameters;
            if ((bound === undefined) === (unbounded !== true)) {
              throw new Error(
                "set_p0_bound requires bound, a whole number from 1 to 2147483647, or unbounded true, not both"
              );
            }
            const checked = bound === undefined ? undefined : LegionP0BoundNumber.safeParse(bound);
            if (checked !== undefined && !checked.success) {
              throw new Error("set_p0_bound's bound is a whole number from 1 to 2147483647");
            }
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(
              await client.p0Bound(
                checked === undefined
                  ? { grantId, unbounded: true, reason }
                  : { grantId, bound: checked.data, reason }
              )
            );
          }
          if (operation === "replay_give_up") {
            const selection = giveUpSelection(parameters, operation);
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.intakeReplay({ grantId, ...selection }));
          }
          if (operation === "discard_give_up") {
            const selection = giveUpSelection(parameters, operation);
            const reason = requiredString(parameters, operation, "reason");
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.intakeDiscard({ grantId, ...selection, reason }));
          }
          if (operation === "confirm_pod_release") {
            return await confirmPodRelease(
              client,
              parameters,
              async () => (await controllerGrant(active.sessionID)).grantId
            );
          }
          if (operation === "replace_pod") {
            return await replacePod(
              client,
              parameters,
              async () => (await controllerGrant(active.sessionID)).grantId
            );
          }
          if (operation !== "set_status")
            throw new Error(`Unsupported legion operation: ${operation}`);
          const issue = requiredString(parameters, operation, "issue");
          const status = ISSUE_STATUSES.find((candidate) => candidate === parameters.status);
          if (status === undefined) {
            throw new Error(`set_status requires status ${ISSUE_STATUSES.join(", ")}`);
          }
          const sequence = parameters.sequence;
          if (!isWholeFromOne(sequence)) {
            throw new Error(
              "set_status requires sequence, the last_seq of your newest reading of the issue"
            );
          }
          const { grantId } = await controllerGrant(active.sessionID);
          await client.issueStatus({ grantId, issue, status, expectedSequence: sequence });
          return jsonSuccess({});
        }
        switch (operation) {
          case "register_gate": {
            const parsedVersion = LegionGateRegisterRequest.shape.version.safeParse(
              parameters.version
            );
            if (!parsedVersion.success) {
              throw new Error("register_gate requires a positive integer version");
            }
            const version = parsedVersion.data;
            const issue = requiredString(parameters, operation, "issue");
            if (active.issue !== active.tree) {
              throw new Error(
                `the design gate belongs to the tree root ${active.tree}; its root architect registers it`
              );
            }
            if (issue !== active.issue) {
              throw new Error(
                `the design gate belongs to the tree root ${active.tree}; register it there`
              );
            }
            const reference = requiredString(parameters, operation, "artifactId");
            const named = LegionGateRegisterRequest.shape.step.safeParse(parameters.step);
            if (!named.success) {
              throw new Error(`register_gate's step is one of ${DESIGN_GATE_STEPS.join(", ")}`);
            }
            const step = named.data;
            const basis = registrationBasis(parameters);
            let artifactId: string;
            let basisFields: { basisArtifactId?: string; basisVersion?: number; reason?: string } =
              {};
            if (basis === undefined) {
              artifactId = await documentIdOf("register_gate", dispatch, issue, reference);
            } else {
              const board = await dispatch();
              if (board === undefined) {
                throw new Error(
                  `register_gate cannot register ${issue} on a basis: this pane has no Dispatch configured, where the tool reads the root's document for an open ask block`
                );
              }
              const own = await lookUpDocument("register_gate", issue, reference, () =>
                resolveIssueDocument(board, issue, reference)
              );
              await refuseOpenDecisionBlocks(board, own, OPEN_BLOCKS_UNDER_A_BASIS);
              artifactId = own.artifact.id;
              const ancestor = basis.document;
              const basisArtifactId =
                "id" in ancestor
                  ? ancestor.id
                  : await lookUpDocument("register_gate", ancestor.issue, ancestor.document, () =>
                      resolveIssueDocumentId(board, ancestor.issue, ancestor.document)
                    );
              basisFields = { basisArtifactId, basisVersion: basis.version, reason: basis.reason };
            }
            await retryWhileDaemonRestarts(
              "register_gate",
              async () =>
                client.gateRegister({
                  grantId: await mintClaimGrant(client, active),
                  issue,
                  artifactId,
                  version,
                  ...(step === undefined ? {} : { step }),
                  ...basisFields,
                }),
              restart
            );
            return jsonSuccess({});
          }
          case "register_plan": {
            const issue = requiredString(parameters, operation, "issue");
            const reference = requiredString(parameters, operation, "artifactId");
            const version = parameters.version;
            if (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1) {
              throw new Error("register_plan requires a positive integer version");
            }
            const artifactId = await documentIdOf("register_plan", dispatch, issue, reference);
            const taken = await retryWhileDaemonRestarts(
              "register_plan",
              async () =>
                client.planRegister({
                  grantId: await mintClaimGrant(client, active),
                  issue,
                  artifactId,
                  version,
                }),
              restart
            );
            return jsonSuccess(taken);
          }
          case "stop_task": {
            const issue = requiredString(parameters, operation, "issue");
            const task = requiredString(parameters, operation, "task");
            await retryWhileDaemonRestarts(
              "stop_task",
              async () =>
                client.taskStop({ grantId: await mintClaimGrant(client, active), issue, task }),
              restart
            );
            return jsonSuccess({});
          }
          case "release_children": {
            const issues = parameters.issues;
            if (!Array.isArray(issues) || !issues.every((issue) => typeof issue === "string")) {
              throw new Error("release_children requires issues");
            }
            const grantId = await mintClaimGrant(client, active);
            return jsonSuccess(await client.waveRelease({ grantId, issues }));
          }
          case "retry_or_escalate": {
            const decision = parameters.decision;
            if (decision !== "retry" && decision !== "escalate") {
              throw new Error("retry_or_escalate requires decision retry or escalate");
            }
            const reason =
              parameters.reason === undefined
                ? {}
                : { reason: requiredString(parameters, operation, "reason") };
            const task = namedTask(parameters, operation);
            const grantId = await mintClaimGrant(client, active);
            await client.phaseRetry({
              grantId,
              issue: requiredString(parameters, operation, "issue"),
              decision,
              ...reason,
              ...task,
            });
            return jsonSuccess({});
          }
          case "escalate": {
            const reason = requiredString(parameters, operation, "reason");
            const requestId = crypto.randomUUID();
            await retryWhileDaemonRestarts(
              "escalate",
              async () =>
                client.escalate({
                  grantId: await mintClaimGrant(client, active),
                  requestId,
                  reason,
                }),
              restart
            );
            return jsonSuccess({});
          }
          case "sign_off": {
            const issue = requiredString(parameters, operation, "issue");
            const task = namedTask(parameters, operation);
            await retryWhileDaemonRestarts(
              "sign_off",
              async () =>
                client.signOff({ grantId: await mintClaimGrant(client, active), issue, ...task }),
              restart
            );
            return jsonSuccess({});
          }
          case "withdraw_defect": {
            const issue = requiredString(parameters, operation, "issue");
            const defect = requiredString(parameters, operation, "defect");
            const reason = requiredString(parameters, operation, "reason");
            const grantId = await mintClaimGrant(client, active);
            return jsonSuccess(await client.withdrawDefect({ grantId, issue, defect, reason }));
          }
          case "close_root": {
            const grantId = await mintClaimGrant(client, active);
            await client.rootClose({
              grantId,
              issue: requiredString(parameters, operation, "issue"),
              reason: requiredString(parameters, operation, "reason"),
            });
            return jsonSuccess({});
          }
          case "rerun_child": {
            const grantId = await mintClaimGrant(client, active);
            await client.childRerun({
              grantId,
              issue: requiredString(parameters, operation, "issue"),
            });
            return jsonSuccess({});
          }
          case "assign_review": {
            const issue = requiredString(parameters, operation, "issue");
            const repo = requiredString(parameters, operation, "repo");
            const pullRequest = parameters.pull_request;
            if (!isWholeFromOne(pullRequest)) {
              throw new Error(
                `${operation}'s pull_request is the pull request's number, a whole number from 1`
              );
            }
            const head = requiredString(parameters, operation, "head");
            if (!/^[0-9a-f]{40}$/.test(head)) {
              throw new Error(
                `${operation}'s head is the pull request's full 40-character lower-case head commit`
              );
            }
            await client.reviewAssign({
              grantId: await mintClaimGrant(client, active),
              issue,
              repo,
              pullRequest,
              head,
            });
            return jsonSuccess({});
          }
          case "replace_pod":
            return await replacePod(client, parameters, () => mintClaimGrant(client, active));
          case "confirm_pod_release":
            return await confirmPodRelease(client, parameters, () =>
              mintClaimGrant(client, active)
            );
          case "resume_agent": {
            const agent = namedAgent(parameters, operation);
            const grantId = await mintClaimGrant(client, active);
            return jsonSuccess(await client.resumeAgent({ grantId, ...agent }));
          }
          default:
            throw new Error(`Unsupported legion operation: ${operation}`);
        }
      } catch (error) {
        return toolFailure(error);
      }
    },
  };
}
