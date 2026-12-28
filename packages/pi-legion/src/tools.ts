import path from "node:path";
import {
  type ArtifactBlock,
  DESIGN_GATE_STEPS,
  isLegionRole,
  LEGION_ROLES,
  tokenAgent,
} from "@legion/contracts";
import {
  ISSUE_KEY_PATTERN,
  parseBlockFragment,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
  STEP_TASK_PATTERN,
} from "@legion/contracts/dispatch-tools-constants";
import {
  LEGION_PHASES,
  LEGION_PLAN_WORKSPACES,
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
  refuseOpenDecisionBlocks,
} from "@legion/envoy-client/dispatch-commands/decision-blocks";
import {
  resolveIssueDocument,
  resolveIssueDocumentId,
} from "@legion/envoy-client/dispatch-commands/document-targets";
import type { ArtifactVersionBlocks, DispatchClient } from "@legion/envoy-client/dispatch-http";
import { parseDispatchRef } from "@legion/envoy-client/dispatch-owner";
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

const AGENT_ACTIONS = ["fresh_session", "compact", "stop", "retry"] as const;

type AgentAction = (typeof AGENT_ACTIONS)[number];

const isAgentAction = (operation: string): operation is AgentAction =>
  (AGENT_ACTIONS as readonly string[]).includes(operation);

const AGENT_FIELDS = ["claim"] as const;

const OPERATIONS: Readonly<Record<LegionToolRole, readonly string[]>> = {
  architect: [
    "register_gate",
    "register_plan",
    "take_task",
    "stop_task",
    "request_backward_move",
    "escalate",
    "sign_off",
    "report_defect",
    "submit_review",
    "withdraw_defect",
    "close_root",
    "assign_review",
    "read_record",
    "handoff_complete",
    "ready_for_update",
    "declare_wait",
    "acknowledge_wait",
    "read_build",
  ],
  "phase-worker": [
    "request_backward_move",
    "read_record",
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
  register_plan: ["issue", "artifactId", "version", "cancellations", "transfers", "archives"],
  take_task: ["issue", "task"],
  stop_task: ["issue", "task"],
  escalate: ["reason"],
  sign_off: ["issue", "task"],
  withdraw_defect: ["issue", "defect", "reason"],
  close_root: ["issue", "reason"],
  assign_review: ["issue", "repo", "pull_request", "head"],
  read_build: [],
  read_state: ["issue", "issues", "phase", "settings"],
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

const jsonSuccess = (details: Readonly<Record<string, unknown>>): ToolResult =>
  toolSuccess(JSON.stringify(details), details);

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
  }
}

const STATE_FILTERS = ["issue", "issues", "phase", "settings"] as const;

type SummaryClaim = NonNullable<LegionIssue["architect"]>;

const claimOver = (state: SummaryClaim["state"], phase: string): boolean =>
  state === "retired" || (state === "queued" && phase === "done");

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
  "when present; done and unrecorded issues have detail only while a claim is not over. " +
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
          !claimOver(candidate.claim.state, issue.phase)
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
          (!inactive || !claimOver(entry.claim.state, issue.phase))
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
    artifactId: z
      .string()
      .describe(
        "Give the issue document's artifact ID, slug or filename. Use the gate document for register_gate and the plan for register_plan."
      )
      .optional(),
    version: z.number().optional(),
    cancellations: z
      .array(z.object({ task: z.string(), reason: z.string() }))
      .describe("Give each cancelled task and its reason. Use only for task-form plans.")
      .optional(),
    transfers: z
      .array(z.object({ task: z.string(), binding: z.string() }))
      .describe("The removed tasks to continue under new bindings in this task-form plan.")
      .optional(),
    archives: z
      .array(
        z.object({ task: z.string(), repository: z.string(), tag: z.string(), commit: z.string() })
      )
      .describe(
        "The remote tags Dispatch verifies reach the retained commits in this task-form plan."
      )
      .optional(),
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
        "For take_task, give the original task key or slug, or @plan for the issue's plan. " +
          "For stop_task, give the selected plan's task ID, or default for the project's default steps. " +
          "For sign_off or request_backward_move, give the plan_task block ID if multiple tasks have open steps or multiple are in accepting."
      )
      .optional(),
    to: phaseOp.to,
    reason: z
      .string()
      .describe(
        "Required for close_root, request_backward_move, escalate, withdraw_defect, pause, set_p0_bound, clear_p0_bound, confirm_pod_release and discard_give_up. For register_gate, give reason with basis and basisVersion, or omit all three."
      )
      .optional(),
    summary: phaseOp.summary,
    verdict: phaseOp.verdict,
    wake_at: phaseOp.wake_at,
    waiting_on: phaseOp.waiting_on,
    wait_id: phaseOp.wait_id,
    ask_id: phaseOp.ask_id,
    ask_revision: phaseOp.ask_revision,
    answer_event_id: phaseOp.answer_event_id,
    deadline_event_id: phaseOp.deadline_event_id,
    check_opened_at: phaseOp.check_opened_at,
    look_id: phaseOp.look_id,
    plan_rating: phaseOp.plan_rating,
    plan_reason: phaseOp.plan_reason,
    return_to: phaseOp.return_to,
    failed_tasks: phaseOp.failed_tasks,
    report: phaseOp.report,
    task_report: phaseOp.task_report,
    merged_pull_request: phaseOp.merged_pull_request,
    event: phaseOp.event,
    body: phaseOp.body,
    comments: phaseOp.comments,
    pull_request: z
      .unknown()
      .describe(
        'For submit_review, name a pull request with {"repo":"owner/name","number":42}. ' +
          "For assign_review, give only its number. The number must be a positive integer. " +
          `Use \`head\` for the full commit ID (${COMMIT_ID_RULE_WORDS}).`
      )
      .optional(),
    round: phaseOp.round,
    defect: phaseOp.defect,
    head: phaseOp.head,
    check: phaseOp.check,
    phase: z.enum([...LEGION_PHASES]).optional(),
    settings: z.boolean().optional(),
    claim: z
      .string()
      .describe("The agent token from `read_state`, required for an agent action")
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

function assertOperationInput(parameters: Record<string, unknown>, operation: string): void {
  const fields = OPERATION_FIELDS[operation];
  if (fields === undefined) throw new Error(`Unsupported legion operation: ${operation}`);
  const refused = Object.keys(parameters).filter((name) => name !== "op" && !fields.includes(name));
  if (refused.length === 0) return;
  throw new Error(unknownFieldsRefusal(operation, refused, fields));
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

async function documentIdOf(
  operation: "register_gate" | "register_plan",
  dispatch: () => Promise<DispatchClient | undefined>,
  issue: string,
  reference: string
): Promise<string> {
  // The document id as the operation's own request to the daemon takes it. Only that request is
  // read, so a call builds its own operation's lazy schema and never the other's.
  const request =
    operation === "register_gate" ? LegionGateRegisterRequest : LegionPlanRegisterRequest;
  if (request.shape.artifactId.safeParse(reference).success) return reference;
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

type PlanRegistration = z.input<typeof LegionPlanRegisterRequest>;
type PlanTask = PlanRegistration["tasks"][number];
type PlanRole = NonNullable<PlanRegistration["roles"]>[number];
type PlanWorkspace = (typeof LEGION_PLAN_WORKSPACES)[number];
type PlanField = "needs" | "attests";

interface PlanTaskIds {
  readonly tasks: ReadonlySet<string>;
  readonly details: ReadonlySet<string>;
}

interface AuthoredTask {
  readonly id: string;
  readonly role: string;
  readonly attributes: ReadonlyMap<string, string>;
}

interface TaskFormPlan {
  readonly tasks: PlanTask[];
  readonly roles: PlanRole[];
}

const isPlanWorkspace = (value: string): value is PlanWorkspace =>
  (LEGION_PLAN_WORKSPACES as readonly string[]).includes(value);

function blockAttribute(attributes: ReadonlyMap<string, string>, name: string): string | undefined {
  const value = attributes.get(name);
  return value === "" ? undefined : value;
}

const names = (attributes: ReadonlyMap<string, string>, name: string): boolean =>
  (attributes.get(name) ?? "").trim() !== "";

function blockText(markdown: Uint8Array, block: ArtifactBlock): string {
  const rendered = markdown.subarray(block.from, block.to);
  const start = rendered.indexOf(0x0a);
  const end = rendered.lastIndexOf(0x0a);
  return start >= end ? "" : new TextDecoder().decode(rendered.subarray(start + 1, end));
}

function namedTaskId(task: string, field: PlanField, word: string, issue: string): string {
  if (!word.startsWith("dispatch://")) return word;
  const key = word.slice("dispatch://".length).split(/[/#]/, 1)[0] ?? "";
  if (ISSUE_KEY_PATTERN.test(key) && key !== issue) {
    throw new Error(`task ${task} ${field} a task of another issue: ${word}`);
  }
  const at = word.lastIndexOf("#b-");
  return at === -1 ? word : (parseBlockFragment(word.slice(at + "#b-".length))?.block ?? word);
}

function namedTaskIds(
  task: string,
  field: PlanField,
  words: string,
  issue: string,
  plan: PlanTaskIds
): string[] {
  const ids: string[] = [];
  for (const word of words.split(/\s+/).filter((part) => part !== "")) {
    const [target = "", ...path] = word.startsWith("dispatch://")
      ? word.slice("dispatch://".length).split("/")
      : [];
    const issueOrDefaultTask =
      ISSUE_KEY_PATTERN.test(target) &&
      (path.length === 0 ||
        (path.length === 3 &&
          path[0] === "tasks" &&
          path[1] === "default" &&
          STEP_TASK_PATTERN.test(path[2] ?? "")));
    const remoteIssue = parseCanonicalBlockReference(word)?.issue;
    const qualifiedNeed =
      field === "needs" &&
      (issueOrDefaultTask || (remoteIssue !== undefined && remoteIssue !== issue));
    const id = qualifiedNeed ? word : namedTaskId(task, field, word, issue);
    if (plan.details.has(id)) continue;
    if (!qualifiedNeed && !plan.tasks.has(id)) {
      throw new Error(`task ${task} ${field} "${word}", which names no task of this plan`);
    }
    if (!ids.includes(id)) ids.push(id);
  }
  return ids;
}

function frontMatter(file: string): string | undefined {
  const lines = file.split(/\r?\n/);
  if (lines[0] !== "---") return undefined;
  const end = lines.indexOf("---", 1);
  return end === -1 ? undefined : lines.slice(1, end).join("\n");
}

async function roleFileType(cwd: string, role: string): Promise<string | undefined> {
  const file = Bun.file(path.join(cwd, ".legion", "roles", `${role}.md`));
  if (!(await file.exists())) return undefined;
  const front = frontMatter(await file.text());
  if (front === undefined) return undefined;
  let fields: unknown;
  try {
    fields = Bun.YAML.parse(front);
  } catch {
    return undefined;
  }
  const type =
    typeof fields === "object" && fields !== null ? Reflect.get(fields, "type") : undefined;
  return typeof type === "string" && type !== "" ? type : undefined;
}

async function taskForm(
  version: ArtifactVersionBlocks,
  issue: string,
  cwd: string
): Promise<TaskFormPlan> {
  if (!Array.isArray(version.blocks)) throw new Error("Dispatch answered it without its blocks");
  const markdown = new TextEncoder().encode(version.markdown);
  const roles: PlanRole[] = [];
  const authored: AuthoredTask[] = [];
  const details = new Set<string>();
  const blockIds = new Set(version.blocks.map(({ id }) => id));
  for (const block of version.blocks) {
    const attributes = new Map(
      (block.attributes ?? []).map(({ name, value }) => [name, String(value)] as const)
    );
    if (block.type === "plan_role") {
      const model = blockAttribute(attributes, "model");
      roles.push({
        name: block.id,
        type: attributes.get("type") ?? "",
        ...(model === undefined ? {} : { model }),
        prompt: blockText(markdown, block),
      });
      continue;
    }
    if (block.type !== "plan_task") continue;
    const role = blockAttribute(attributes, "role");
    if (role === undefined) {
      const parent = attributes.get("parent")?.trim();
      if (!parent) throw new Error(`task ${block.id} needs one role`);
      const reference = parseCanonicalBlockReference(parent);
      const local = reference === undefined ? parent : reference.issue === issue ? reference.block : "";
      if (!blockIds.has(local)) {
        throw new Error(`task ${block.id} names parent "${parent}", which names no block of this plan`);
      }
      details.add(block.id);
    } else if (names(attributes, "steps") || names(attributes, "owner")) {
      throw new Error(`task ${block.id} needs one role without steps or an owner attribute`);
    } else {
      authored.push({ id: block.id, role, attributes });
    }
  }
  if (authored.length === 0) {
    throw new Error("no plan_task block of it names a role, so it gives Legion no task");
  }
  const plan: PlanTaskIds = { tasks: new Set(authored.map(({ id }) => id)), details };
  const roleTypes = new Map(roles.map(({ name, type }) => [name, type] as const));
  const tasks: PlanTask[] = [];
  for (const { id, role, attributes } of authored) {
    const merges = attributes.get("merges");
    if (merges !== undefined && merges !== "true" && merges !== "false") {
      throw new Error(`task ${id} needs merges to be true or false`);
    }
    const workspace = attributes.get("workspace");
    if (workspace !== undefined && !isPlanWorkspace(workspace)) {
      throw new Error(
        `task ${id}'s workspace is "${workspace}", and a task's workspace is ${LEGION_PLAN_WORKSPACES.join(", ")}`
      );
    }
    if (!roleTypes.has(role)) roleTypes.set(role, (await roleFileType(cwd, role)) ?? "");
    const type = roleTypes.get(role) || undefined;
    const agent = blockAttribute(attributes, "agent");
    const model = blockAttribute(attributes, "model");
    const attests = attributes.get("attests");
    const pullRequest = blockAttribute(attributes, "pull_request");
    const childIssue = blockAttribute(attributes, "issue");
    tasks.push({
      id,
      role,
      ...(type === undefined ? {} : { type }),
      ...(agent === undefined ? {} : { agent }),
      ...(model === undefined ? {} : { model }),
      needs: namedTaskIds(id, "needs", attributes.get("needs") ?? "", issue, plan),
      ...(attests === undefined
        ? {}
        : { attests: namedTaskIds(id, "attests", attests, issue, plan) }),
      ...(workspace === undefined ? {} : { workspace }),
      ...(merges === undefined ? {} : { merges: merges === "true" }),
      ...(pullRequest === undefined ? {} : { pullRequest }),
      ...(childIssue === undefined ? {} : { issue: childIssue }),
    });
  }
  return { tasks, roles };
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
  readonly dispatch: (sessionID?: string) => Promise<DispatchClient | undefined>;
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
        "Architects use the Architect operations section.\n\n" +
        PHASE_OP_SENTENCES.readRecord,
      after:
        PHASE_OP_SENTENCES.requestBackwardMove +
        PHASE_OP_SENTENCES.reportDefect +
        PHASE_OP_SENTENCES.submitReview +
        PHASE_OP_SENTENCES.readBuild +
        "### Architect operations\n\n" +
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
        "  - For a basis, give `basis`, `basisVersion` and `reason` together. Give the latest versions of both documents. " +
        "Use the nearest ancestor with a review or open approval request for the same step. " +
        "That ancestor needs the `legion` label and must not be accepted yet. Resolve open ask blocks in the gate document. " +
        "Put all the root's checks in its Verification document. Each must serve a requirement of that ancestor. The root defines no requirements of its own.\n" +
        "  - Current personal approval of the root's document takes precedence over the basis. " +
        "Otherwise the step opens on the ancestor's current personal approval or waits for its open request to a person. " +
        "Read the recorded gate after registration to see which approval applies.\n" +
        "- `register_plan (issue, artifactId, version)`: Register a Markdown plan at a positive version number. " +
        "You must own the issue or hold its `@plan` attempt. Give the artifact ID, slug or filename. " +
        "The tool reads that version's blocks from Dispatch, so it needs this pane's Dispatch, and sends Legion the plan's tasks and roles.\n" +
        "  - Register a root's plan before its gate opens. Register a child's plan before you set it to `todo` in Dispatch.\n" +
        "  - Each `plan_task` block with a `role` is a task whose id is the block's id. The task takes the block's `role`, `agent`, " +
        "`model`, `needs`, `attests`, `workspace` (`issue`, `worktree` or `pod`), `merges` (`true` or `false`), `pull_request` and `issue`, " +
        "the issue the task's own work is recorded on, as `dispatch://<KEY>`. Do not give it `steps` or `owner`. " +
        "A `plan_task` block with no role and a `parent` adds no task.\n" +
        "  - Leave `agent` unset for a fresh agent, or name the reusable agent. Do not assign an implementation agent to pass its own work.\n" +
        "  - Each word of `needs` names a task of the plan, a qualified task of another issue, or an issue as `dispatch://<KEY>`. " +
        "Each word of `attests` names a task of this plan. Name a local task by its block reference, such as " +
        "`dispatch://<KEY>/artifact/plan-md#b-<id>`, or by its id. A word that names a local `plan_task` block with no role is dropped.\n" +
        "  - Record removed work's disposition. Use `{task, reason}` in `cancellations` for a cancellation. " +
        "Use `{task, binding}` in `transfers` to continue work under a new binding. " +
        "Use `{task, repository, tag, commit}` in `archives` so Dispatch can verify the remote tag contains the retained commit.\n" +
        "  - Define a `plan_role` with its name as the block ID, its `type`, its `model` and its prompt as the block text. " +
        "Use a Dispatch block schema version at or above `plan_role`'s `creatable_since` in the manifest. " +
        "For a task whose role no `plan_role` block defines, the tool sends the `type` that the front matter of " +
        "`.legion/roles/<role>.md` in your working copy names, where that file names one.\n" +
        "  - The tool sends Legion nothing for a version with no task, a roleless `plan_task` block without a parent in the plan, " +
        "a task that names `steps` or `owner` beside its role, a local word that names no task, or an invalid `merges` or `workspace`. " +
        "It refuses, with Dispatch's answer, a version Dispatch does not have or serves as a stored file's bytes rather than Markdown: " +
        "give a version of the plan written as Markdown.\n" +
        "  - A task waits for a needed task's separate merge, unless the needed task implements and the task attests it before the merge. " +
        "Independent tasks can run together. Set `merges` to `true` for a separate merge or `false` to opt out. " +
        "Without `merges`, a top-level task with work to merge merges separately if no other task needs it. Each merging task has its own retro.\n" +
        "  - A later version can change a running task's text or separate-merge choice without restarting it. " +
        "Stop the task with `stop_task` before changing its role. The agent of a running task reads no new start, " +
        "so send it a message for a decision that is for it now. " +
        "The `register_plan` result lists each task with its role, agent, model and needs, and the tasks the version added.\n" +
        "  - Correct every cause of `PLAN_REFUSED`, including a task whose fields differ from its block in Dispatch's copy of that version, " +
        "named with the field and both values. The result can give examples and a count of further causes. " +
        "Keep tasks with implementation work, including unmerged work from earlier runs, or record their disposition. " +
        "A branch, pull request or step run can count as work even if there is no open pull request. " +
        "Legion refuses changes to finished tasks and plans for work that started before it tracked plans.\n" +
        "  - Use the same document and a newer version to change the plan. " +
        "On `PLAN_STALE_GENERATION`, read the new run before registering the plan again. " +
        "Legion refuses registrations for a closed tree whose record is still present. " +
        "If the issue's experiment group uses default steps, change only the text of the running `default` task. Repeating `PLAN_NOT_TAKEN` changes nothing.\n" +
        "- `take_task (issue, task)`: As the current architect, take one ready task on another issue for your team. " +
        "Give the source issue and the original task key or slug. Use `@plan` to take work on its plan. " +
        "The result gives the source issue, canonical task key and Dispatch attempt. The task and its result stay on the source issue.\n" +
        "- `stop_task (issue, task)`: Stop a task on a recorded issue in your tree. Give the selected plan's task ID. " +
        "For a task-form plan, Legion asks Dispatch to close the release for that task's recorded attempt and team run.\n" +
        "  - For a plan with ordered steps, tasks that need a stopped task wait. Other tasks continue. " +
        "Legion holds the issue only if no other task runs. If the first step has not run, Legion first selects the plan that would run. " +
        "For a next change after a merge, use the plan registered for that change or the default steps. Earlier plans do not carry over. " +
        "On an ordinary restart, Legion can retain an earlier plan instead of the newest or default plan to preserve recorded implementation work. " +
        "To restart a stopped task, register a new plan version that changes it. You can replace the task only if it has no implementation work. " +
        "A person can also set a root held for the stop to `todo`. Neither action restarts the task while any task on the issue is in `verifying`. " +
        "When the task restarts, it returns to its first step. " +
        "If the task never started, it still waits for its gate and admission.\n" +
        "A task whose plan role uses a model the deployment no longer lists stays stopped.\n" +
        "  - Use a new plan version instead on a root awaiting its first human decision. You can stop the task after that answer. " +
        "Act on the children instead for a parent in `awaiting_children`. An experiment group that runs default steps refuses stops. " +
        "On `TASK_STALE_GENERATION`, read the issue again before deciding whether to stop a task.\n" +
        "  - Stopping a task does not free its step's admission slot. To pause work, ask the controller to move the issue to backlog under the deployment's status-write rules.\n" +
        "- When a worker fails, its task stays at the current step. If the notice says the worker reached its restart limit, fix the cause. " +
        "Ask the controller to use `retry`, or the operator to use `legion claims retry`.\n" +
        "- `escalate (reason)`: Ask your project's controller to act on an agent or move a tree to backlog. " +
        "Name the agent or tree, the action and the evidence. Legion queues a notice on your issue but takes no action directly. " +
        "An automatic retry after a daemon restart does not send a second notice.\n" +
        "\n#### Acceptance and close\n\n" +
        "- `sign_off (issue, task?)`: For a plan with ordered steps, accept a task in `accepting` on an issue you own. " +
        "Wait for the task's first step to start before accepting (`SIGNOFF_JOIN_WAITING`). " +
        "Legion requires `task` when multiple tasks have open steps or multiple are in `accepting` (`TASK_REQUIRED`). " +
        "Acceptance advances the task but writes no Dispatch status. A non-merging task can finish its steps as `passed` and can still be sent back. " +
        "A merging task can wait for proof about its joined commits before entering `merging`. " +
        "New runs open the retro on first entering `merging`. Runs that kept a separate `retro` phase can complete it before merging. " +
        "A pull request that already merged with no remaining hold needs no merger. " +
        "A return from `merging` ends the open retro. A later acceptance does not open it again. Check the task record after signing off. " +
        "On `SIGNOFF_STALE_GENERATION` or `SIGNOFF_STALE_ENTRY`, read the issue and its evidence again before deciding.\n" +
        "  - Finish issues below yours that are still in the workflow, except those in `verifying`. " +
        "Prove that the parent's tested base contains every merge it needs from its children. " +
        "Follow the architect's acceptance procedure if evidence is missing. It specifies who independently decides each check and what proof they need. " +
        "Missing evidence alone needs no backward move.\n" +
        "  - When a parent waits in `awaiting_children`, act on its open children. " +
        "When no open child remains, Legion restores the held start. " +
        "If the parent's pull request has not merged and the held step is after `implementer`, the task returns to its first step after `implementer`. " +
        "That step can use a custom role. Read the record again, including when the parent's pull request merged during the wait.\n" +
        "- `close_root (issue, reason)`: Request verified close in Dispatch for a root or child you own. " +
        "Legion queues the request and writes no status itself. Only Dispatch closes the issue. " +
        "Dispatch requires protected delivery and passing checks. It refuses close if a child, pull request or defect remains open. " +
        "It also refuses close if an ask remains unanswered and unresolved. " +
        "On a `close-refused` notice, use Dispatch's code and reason to resolve the hold before calling `close_root` again. " +
        "On `CLOSE_REVISION_STALE`, read the issue again before deciding.\n" +
        "\n#### Children\n\n" +
        "- To end a child whose work is done, folded into another issue or no longer needed, do not write its status yourself. " +
        "First preserve its work and move its dependents as below. Then message the child's own architect with the reason. " +
        "That architect stops the child's remaining tasks with `stop_task`, which holds the child. " +
        "To close the child, ask the project controller (`escalate`) or a person to set it to `done` in Dispatch. " +
        "For a fold, name the issue that takes the work. " +
        "For each issue that waits on this child, change its blocker before you message the child's architect: `dispatch issue blocker add --issue <dependent> --blocked-by <carrier>`, " +
        "then `dispatch issue blocker remove --issue <dependent> --blocked-by <child>`. " +
        "Find dependent issues under Referenced by in `dispatch read`. Leaving blockers on the child can let dependent work start too soon. " +
        "Have the worker push any work the carrier needs before you message the child's architect.\n" +
        "- If the child's open pull request should not merge, remove it from the merge queue first (`dequeuePullRequest` in GraphQL). " +
        "Close it with your own GitHub App (`gh pr close`) before you message the child's architect, or immediately if the child already closed.\n" +
        "- When the child leaves the workflow, Legion stops other workers but keeps any open retro and the merged child's production check. " +
        "Legion keeps their current turns and pods they still need. The notice to a kept worker ends its phase work and tells a retro worker that the retro follows.\n" +
        "- Say why in a Dispatch comment on the child. Leave children already at `done` unchanged, because a move out of `done` ends an open production check.\n" +
        "- Read the child with `dispatch read --issue <KEY>` to check that it closed. For a recorded child, check `read_record` before you rely on Legion having applied that status. " +
        "For a child Legion never recorded, use Dispatch: `done` and `icebox` stop it holding the parent. `backlog` and `triage` do not. " +
        "If a child cannot finish or take one of these moves, ask a person and wait for the answer before accepting or closing.\n" +
        "- To start a child you manage that is in `triage` or `backlog` and was never set to `todo`, register its plan with `register_plan`, then set it to `todo` in Dispatch. " +
        "The status confirms the write, not admission. If the child does not start, read its `why` with `read_record`.\n" +
        "- A child in another project is not yours to start or end. It runs as the top of its own tree in its own project once it has `todo` and the `legion` label. " +
        "Its own architect or a person moves it.\n" +
        "- Do not detach a child or give it away yourself. Ask an authorized person or the project controller to move a child outside this tree or remove its parent in Dispatch.\n" +
        "\n#### Review assignment\n\n" +
        "- `assign_review (issue, repo, pull_request, head)`: Assign a pull request to the reviewer of an issue in your tree. " +
        `Give the current full head commit ID from GitHub (${COMMIT_ID_RULE_WORDS}). Assign it before asking for the review. ` +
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
        "\n### Controller operations\n\n" +
        "- `read_state`: Read the project summary without arguments. It lists admission, wake pacing, pause, capabilities and open intake give-ups. " +
        "It shows GitHub read or App installation failures for repositories Legion has checked. " +
        "It also lists recorded issues, including each active issue's slot, hold, gate, claims and last turn times. " +
        "For a done or unrecorded issue, the summary shows detail only if it still has a claim to show. It omits retired claims and, for a done issue, queued claims. " +
        "For full records, supply exactly one of `issue`, `issues`, `phase` or `settings: true`.\n" +
        "- Use the ranked Dispatch issue board as your work list. Read the relevant issues and plans directly. " +
        "Use the `person-request` label to find open board requests from people, not as a list of all work.\n" +
        "- Change an issue's status in Dispatch with `dispatch issue-update --issue <KEY> --status <STATUS>`. " +
        "For a conditional write, read `last_seq` with `dispatch api --path /api/v1/issues/<KEY>` and pass `--expected-sequence <last_seq>`. " +
        "A new root is eligible for admission only when it is `todo` and has the `legion` label. " +
        "For backlog or icebox, follow the controller's role and deployment instructions and cite the reason on the issue. " +
        "On `ISSUE_CHANGED`, read the issue again, decide again and write with its new `last_seq`. " +
        "After three `ISSUE_CHANGED` refusals for one issue in one turn, wait until the next wake. Say so in your reply.\n" +
        "- To restart a root:\n" +
        "  1. Move it to `backlog`.\n" +
        "  2. Call `read_state` with `issue` to check every architect and worker claim on the root.\n" +
        "  3. When all those claims are queued or failed to start, ask a person to set it to `todo`. You do not move a root you parked back to `todo`.\n" +
        "  4. If a claim has not stopped, comment within 10 minutes of the `backlog` write. " +
        "Start with `Parked by Legion while it waits on:` and give the reason. End the turn and check on the next wake.\n" +
        "\n#### Pods\n\n" +
        "- `replace_pod (issue)`: Request replacement of an issue pod in your project. " +
        "Use this instead of deleting the Sandbox and risking unpushed work. " +
        "Before requesting, read the issue and note `locator.sandbox.podUid`. Give `issue` to `read_state`. Push work you can save. " +
        "Legion asks affected roles to push and answer `ready_for_update`. " +
        "The round can proceed early if every role it asks answers, no turn runs and activity reports since the last turns show no running background work. " +
        "At the bound Legion stops waiting for these conditions. It still checks the workspace before replacement.\n" +
        "  - Use this response's `reasons`, even if `opened` is false and the round was already open. " +
        "The round normally keeps the pod if the read fails or finds work that no branch or tag on origin holds. " +
        "If the reasons start with `[breaks the pod]`, an ordinary read can fail or find work and the round can still replace the pod. " +
        "A valid `confirm_pod_release` can also allow replacement when no reader can read the pod. Preserve work rather than relying on a failed read.\n" +
        "  - An unready repository cache that the replacement needs can hold the round past its bound. " +
        "A replacement that reuses a complete checkout of the same repository on its kept volume need not wait for the cache pod to finish cloning. " +
        "Legion still checks the cache resources needed for provisioning. " +
        "Legion sends the issue's architect one `update-stalled` notice if an open round remains blocked past its bound. " +
        "A `pod-wait-held` notice can instead report that an automatic round has not opened because its cache is not ready.\n" +
        "  - The result gives `round`, `reasons` and `opened`. If `opened` is false, the request returned an existing round. " +
        "Read the same issue again with `read_state`. While any claim's `updateRound` matches `round`, the round is still open. " +
        "An unchanged pod UID at that point means only that replacement has not happened yet. Do not retry just because the bound passed. " +
        "Once no claim carries that round, compare the current pod UID with the original. An unchanged UID then means Legion kept the pod. " +
        "A failed read or a record with no current pod UID does not show whether Legion kept the pod.\n" +
        "  - Wait for resume on `PROJECT_PAUSED` or `POD_HELD_BY_PAUSE`. The latter means the project paused after Legion read it as running. " +
        "No update round opens while paused. If no reader can read the pod, the `workspace-no-reader` notice tells the issue's architect what to do.\n" +
        "  - Retry after the reported change, limit or delay clears (`POD_CHANGING`, `POD_UPDATE_LIMITED`, `POD_UPDATE_BUSY`). " +
        "On `NO_CLAIM`, check the issue's project. For your project, wait for a live claim. " +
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
        "  - A repeat for the same pod returns the original confirmation if the checks still pass and no role has since started or begun a turn. " +
        "After a role start or turn, confirm again only on a person's Done that covers the new work.\n" +
        "\n#### Agents\n\n" +
        "- For `stop`, `retry`, `fresh_session` and `compact`, give only `claim`, the agent token from `read_state`. " +
        "Do not pass `issue` or `role`. These actions cannot target the controller's own claim. " +
        "`stop` and `retry` return the claim state: queued, starting, running or failed to start. " +
        "`compact` reports whether it compacted the session. `fresh_session` can report a refused or delayed restart in `phaseNotRestarted`.\n" +
        "- `stop`: Stop the agent immediately, including in a turn. Its claim becomes queued and keeps its recorded session. " +
        "Use `retry` to restart it with that session or `fresh_session` to discard it. A phase start can also restart it. " +
        "Stopping a root architect also leaves its claim queued. To keep the tree's work stopped, move the root to `backlog`.\n" +
        "- `retry`: Restart a queued agent or one that failed to start with fresh launch budgets. It uses the recorded session, or a new one if none remains. " +
        "A phase worker resumes through its current phase. Its claim can remain queued or failed to start until that phase starts. " +
        "Check `read_state` before trying again. If `phaseNotRestarted` names an admission wait, wait for a slot. The result can name the issues it waits on. " +
        "Legion refuses `retry` while the claim is in a turn (`CLAIM_IN_A_TURN`).\n" +
        "- `compact`: Shorten a running Oh My Pi agent's session when a provider keeps refusing it. " +
        "The agent keeps its session and workspace. Check the result before assuming Legion redelivered its task. " +
        "On `CLAIM_NOT_RUNNING`, use `retry` to keep the session of a queued agent or one that failed to start. " +
        "Use `fresh_session` if you need a new session or Legion found no live process for a claim marked `inTurn`.\n" +
        "- `fresh_session`: Replace the session of an agent that needs recovery. The old conversation is lost. " +
        "Legion can restart a claim marked `inTurn` with no live process and return the task from its interrupted turn. " +
        "It also reaches a claim that is starting and has not reported ready.\n" +
        "If a phase worker owes no task, Legion tries to start its current phase. Read `read_state` for a launch in progress or queued. " +
        "An empty result means the launch started or was queued, not that the agent is running. " +
        "If `phaseNotRestarted` names an admission wait, a claim that failed to start keeps that state until a slot opens. " +
        "If it reports a refusal after Legion ended the old session, read the resulting claim state in `read_state`.\n" +
        "- On `CLAIM_IN_A_TURN` or `CLAIM_UNSETTLED`, check `read_state` and let the indicated turn, compaction or launch settle. " +
        "A missing or unreadable process record is not proof that the process is gone.\n\n" +
        "\n#### Project controls\n\n" +
        "- `pause (reason)`: Pause the project without naming an issue. Legion stops admitting issues and retains agents' conversations and pods. " +
        "Roles other than the controller stop at turn end, or immediately if idle. Their queued tasks, wakes and notices wait for `resume`. " +
        "`stop` still works during a pause. `fresh_session`, `compact`, `retry` and `replace_pod` are refused. " +
        "A release in progress can prevent a pause. A second pause does not replace the current one.\n" +
        "- `resume`: End the project's pause, including one the operator started. " +
        "Legion starts the roles the pause stopped whose issues are still in the workflow and outside `backlog`. " +
        "Starts follow the configured wake rate, or happen immediately if none is set. Roles on issues in `backlog` stay stopped. " +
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
              dispatch: () => dispatch(active.sessionID),
              restart,
              onWaitDeclared: (id) => deps.onWaitDeclared?.(context, id),
              ...(deps.env === undefined ? {} : { env: deps.env }),
            },
            parameters
          );
          if (operation === "ready_for_update") onUpdateAnswered(context);
          return jsonSuccess(answer);
        }
        assertOperationInput(parameters, operation);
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
            const request = {
              issue: requiredString(parameters, operation, "issue"),
              podUid: requiredString(parameters, operation, "pod_uid"),
              reason: requiredString(parameters, operation, "reason"),
              confirmedBy: requiredString(parameters, operation, "confirmed_by"),
              source: requiredString(parameters, operation, "source"),
            };
            const { grantId } = await controllerGrant(active.sessionID);
            try {
              return jsonSuccess(await client.podReleaseConfirmation({ grantId, ...request }));
            } catch (error) {
              if (
                error instanceof LegionDaemonApiError &&
                error.status === 404 &&
                error.code === undefined
              ) {
                throw new Error(
                  "confirm_pod_release: the daemon has no route for this operation, so it is older than this plugin. Nothing is recorded."
                );
              }
              throw error;
            }
          }
          if (operation === "replace_pod") {
            const issue = requiredString(parameters, operation, "issue");
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.issuePodUpdate({ grantId, issue }));
          }
          throw new Error(`Unsupported legion operation: ${operation}`);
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
            const cancellations = LegionPlanRegisterRequest.shape.cancellations.parse(
              parameters.cancellations
            );
            const transfers = LegionPlanRegisterRequest.shape.transfers.parse(parameters.transfers);
            const archives = LegionPlanRegisterRequest.shape.archives.parse(parameters.archives);
            const board = await dispatch();
            if (board === undefined) {
              throw new Error(
                `register_plan cannot give Legion the plan of ${issue}: this pane has no Dispatch configured, where the tool reads the plan's blocks`
              );
            }
            const artifactId = await documentIdOf("register_plan", async () => board, issue, reference);
            let read: ArtifactVersionBlocks;
            try {
              read = await board.docVersionBlocks(artifactId, version);
            } catch (error) {
              throw new Error(
                `register_plan could not read version ${version} of document "${reference}" on ${issue} in Dispatch: ${messageFor(error)}`
              );
            }
            let plan: TaskFormPlan;
            try {
              plan = await taskForm(read, issue, context.cwd);
            } catch (error) {
              throw new Error(
                `register_plan refused version ${version} of document "${reference}" on ${issue} and sent Legion nothing: ${messageFor(error)}`
              );
            }
            const taken = await retryWhileDaemonRestarts(
              "register_plan",
              async () =>
                client.planRegister({
                  grantId: await mintClaimGrant(client, active),
                  issue,
                  artifactId,
                  version,
                  tasks: plan.tasks,
                  ...(plan.roles.length === 0 ? {} : { roles: plan.roles }),
                  ...(cancellations === undefined ? {} : { cancellations }),
                  ...(transfers === undefined ? {} : { transfers }),
                  ...(archives === undefined ? {} : { archives }),
                }),
              restart
            );
            return jsonSuccess(taken);
          }
          case "take_task": {
            const issue = requiredString(parameters, operation, "issue");
            const task = requiredString(parameters, operation, "task");
            return jsonSuccess(
              await retryWhileDaemonRestarts(
                "take_task",
                async () =>
                  client.taskTake({ grantId: await mintClaimGrant(client, active), issue, task }),
                restart
              )
            );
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
            if (!COMMIT_ID_PATTERN.test(head)) {
              throw new Error(
                `${operation}'s head is the pull request's whole head commit: ${COMMIT_ID_RULE_WORDS}`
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
          default:
            throw new Error(`Unsupported legion operation: ${operation}`);
        }
      } catch (error) {
        return toolFailure(error);
      }
    },
  };
}
