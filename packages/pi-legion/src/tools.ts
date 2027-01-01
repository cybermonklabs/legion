import { isLegionRole, LEGION_ROLES, tokenAgent } from "@legion/contracts";
import {
  LEGION_PHASES,
  type LegionClaimRequest,
<<<<<<< branch
  type LegionEmptyResponse,
  LegionGateRegisterRequest,
||||||| below both
  LegionGateRegisterRequest,
=======
>>>>>>> main
  type LegionGrant,
  type LegionIssue,
  LegionP0BoundNumber,
  LegionPlanRegisterRequest,
  type LegionPlanRegisterResponse,
  type LegionState,
} from "@legion/contracts/legion-api";
<<<<<<< branch
import {
  OPEN_BLOCK_ASK_THE_HUMAN,
  OPEN_BLOCK_SETTLES,
  OPEN_BLOCK_WAIVED,
  refuseOpenDecisionBlocks,
} from "@legion/envoy-client/dispatch-commands/decision-blocks";
import {
  issueDocumentById,
  resolveIssueDocument,
  resolveIssueDocumentId,
} from "@legion/envoy-client/dispatch-commands/document-targets";
import { normalizeUUID, type VerifiedDocumentId } from "@legion/envoy-client/dispatch-execute";
||||||| below both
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
=======
import { resolveIssueDocumentId } from "@legion/envoy-client/dispatch-commands/document-targets";
>>>>>>> main
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
<<<<<<< branch
import { type ParsedDispatchRef, parseDispatchRef } from "@legion/envoy-client/dispatch-owner";
||||||| below both
import { parseDispatchRef } from "@legion/envoy-client/dispatch-owner";
=======
>>>>>>> main
import { messageFor } from "@legion/envoy-client/errors";
import {
  type DaemonRestartRetry,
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
    "register_plan",
    "take_task",
    "request_backward_move",
    "escalate",
    "sign_off",
    "report_defect",
    "withdraw_defect",
    "close_root",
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
  ],
  controller: [
    "read_build",
    "read_state",
    "replace_pod",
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
  register_plan: ["issue", "artifactId", "version", "cancellations", "transfers", "archives"],
  take_task: ["issue", "task"],
  escalate: ["reason"],
  sign_off: ["issue", "task"],
  withdraw_defect: ["issue", "defect", "reason"],
  close_root: ["issue", "reason"],
  read_build: [],
  read_state: ["issue", "issues", "phase", "settings"],
  replace_pod: ["issue"],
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

type SummaryClaim = NonNullable<NonNullable<NonNullable<LegionIssue["claims"]>[string]>["claim"]>;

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
        "Give the issue document's artifact ID, slug or filename. Use the plan for register_plan."
      )
      .optional(),
    version: z.number().optional(),
    cancellations: z
      .array(z.object({ task: z.string(), reason: z.string() }))
      .describe(
        "Give the ID and reason for each task removed from this task-form plan. The new version must contain at least one authored task."
      )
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
    issues: z.array(z.string()).optional(),
    task: z
      .string()
      .describe(
        "For take_task, give the original task key or slug, or @plan for the issue's plan. " +
          "For sign_off or request_backward_move, give the plan_task block ID if multiple tasks have open steps or multiple are in accepting."
      )
      .optional(),
    to: phaseOp.to,
    reason: z
      .string()
      .describe(
        "Required for close_root, request_backward_move, escalate, withdraw_defect, pause, set_p0_bound, clear_p0_bound and discard_give_up."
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

<<<<<<< branch
type RegistrationDocument = { readonly artifactId: VerifiedDocumentId };

type GateRegistrationBasis = {
  readonly basisArtifactId?: VerifiedDocumentId;
  readonly basisVersion?: number;
  readonly reason?: string;
};

export interface DocumentRegistrationClient {
  readonly gateRegister: (
    input: Parameters<LegionDaemonClient["gateRegister"]>[0] &
      RegistrationDocument &
      GateRegistrationBasis
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly planRegister: (
    input: Parameters<LegionDaemonClient["planRegister"]>[0] & RegistrationDocument
  ) => Promise<z.output<typeof LegionPlanRegisterResponse>>;
}

type BasisDocument =
  | { readonly id: string }
  | { readonly issue: string; readonly ref: ParsedDispatchRef };

function basisDocument(basis: string, version: number): BasisDocument {
  const id = normalizeUUID(basis);
  if (id !== undefined) return { id };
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
  return { issue: owner.issue, ref };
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

||||||| below both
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

=======
>>>>>>> main
async function documentIdOf(
  dispatch: () => Promise<DispatchClient | undefined>,
  issue: string,
  reference: string
<<<<<<< branch
): Promise<VerifiedDocumentId> {
||||||| below both
): Promise<string> {
  // The document id as the operation's own request to the daemon takes it. Only that request is
  // read, so a call builds its own operation's lazy schema and never the other's.
  const request =
    operation === "register_gate" ? LegionGateRegisterRequest : LegionPlanRegisterRequest;
  if (request.shape.artifactId.safeParse(reference).success) return reference;
=======
): Promise<string> {
  // The document id as register_plan's own request to the daemon takes it.
  if (LegionPlanRegisterRequest.shape.artifactId.safeParse(reference).success) return reference;
>>>>>>> main
  const board = await dispatch();
  if (board === undefined) {
    throw new Error(
<<<<<<< branch
      `${operation} cannot look up document "${reference}" on ${issue}: this pane has no Dispatch configured`
||||||| below both
      `${operation} cannot look up document "${reference}" on ${issue}: this pane has no Dispatch configured; pass the document's id`
=======
      `register_plan cannot look up document "${reference}" on ${issue}: this pane has no Dispatch configured; pass the document's id`
    );
  }
  try {
    return await resolveIssueDocumentId(board, issue, reference);
  } catch (error) {
    throw new Error(
      `register_plan could not look up document "${reference}" on ${issue} in Dispatch: ${messageFor(error)}`
>>>>>>> main
    );
  }
}

<<<<<<< branch
async function basisIdOf(
  board: DispatchClient,
  issue: string,
  rootParent: string | null | undefined,
  basis: BasisDocument
): Promise<VerifiedDocumentId> {
  const reference = "id" in basis ? basis.id : basis.ref;
  const label = typeof reference === "string" ? reference : reference.id;
  const found =
    "id" in basis
      ? await lookUpDocument("register_gate", issue, basis.id, () =>
          issueDocumentById(board, basis.id)
        )
      : undefined;
  const owner = "issue" in basis ? basis.issue : found?.owner.issue;
  if (owner && owner !== issue) {
    const seen = new Set<string>().add(issue);
    for (let parent = rootParent; parent && !seen.has(parent); ) {
      if (parent === owner) {
        const liveId = found?.liveId;
        if (liveId !== undefined) {
          await lookUpDocument("register_gate", owner, label, () => board.getIssue(owner));
          return liveId;
        }
        return lookUpDocument("register_gate", owner, label, () =>
          resolveIssueDocumentId(board, owner, reference)
        );
      }
      seen.add(parent);
      parent = (await board.getIssue(parent)).parent;
    }
  }
  throw new Error(
    `register_gate's basis "${label}" must be a document of a Dispatch ancestor of ${issue}${owner ? `; it is on ${owner}` : ""}`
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

||||||| below both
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

=======
>>>>>>> main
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
  readonly tellAgent?: NonNullable<PhaseOpRuntime["tellAgent"]>;
  readonly publishWait?: PhaseOpRuntime["publishWait"];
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
        PHASE_OP_SENTENCES.readBuild +
        "### Architect operations\n\n" +
        "- `withdraw_defect (issue, defect, reason)`: Withdraw a defect on an issue you own. " +
        "Copy the ID from `report_defect`. Legion records some reasons itself, such as one for an unmerged task commit, and gives no ID for them: " +
        "call `withdraw_defect` with an ID the issue does not hold, such as `list`. The `DEFECT_NOT_FOUND` refusal names the ID and kind of each open defect, and changes nothing. " +
        "Give a brief reason without a decision block. On `DEFECT_REASON_TOO_LONG`, shorten the reason and retry. " +
        "For a failed check, change the Verification document and obtain approval instead. " +
        "If the defect records an unmerged task commit, you can withdraw it only when Dispatch shows each pull request of that commit closed without a merge, " +
        "and shows the commit of each other open or merged pull request of the issue. Otherwise merge that commit. " +
        "An ordinary defect already carried by a merged change cannot be withdrawn. " +
        "Ask the person who requested new work to mark the issue done if that request should end without a pull request. " +
        "A successful withdrawal returns the defect ID and `withdrawn` state.\n" +
        "\n#### Approval and plan\n\n" +
        "- Request approval of the root's documents in Dispatch. Legion starts the work that needs the approval when a person approves. " +
        "There is nothing to register.\n" +
        "- `register_plan (issue, artifactId, version)`: Register a Markdown plan at a positive version number. " +
        "You must own the issue or hold its `@plan` attempt. Give the artifact ID, slug or filename.\n" +
        "  - Register a root's plan before its gate opens. Register a child's plan before you set it to `todo` in Dispatch. " +
        "For an unrecorded child using ordered steps, Dispatch must show `triage`, `backlog`, `icebox` or `todo`.\n" +
        "  - In a task-form plan, give each executable `plan_task` one `role`. Do not give it `steps` or `owner`. " +
        "Use `needs` for task dependencies and `attests` for the inputs a task judges. " +
        "Use the plan's document slug in references, such as `dispatch://<KEY>/artifact/plan-md#b-<id>`.\n" +
        "  - Give every unfinished local implementation or joining task another task whose `attests` names it, including work without a separate merge. " +
        "When you hold the plan task, Dispatch refuses a new version if no task checks that work. `register_plan` names the task to fix.\n" +
        "  - In a task-form plan, record what happens to removed work. To cancel a task, remove it from the next version while keeping at least one authored task in that version. " +
        "Call `register_plan` with the new version and `{task, reason}` in `cancellations`. " +
        "You can cancel a running check of unchanged work. Dispatch still needs a qualifying pass at merge. " +
        "Use `{task, binding}` in `transfers` to continue work under a new binding. " +
        "When cancelling unmerged implementation, include `{task, repository, tag, commit}` in `archives` so Dispatch can verify the remote tag contains the retained commit.\n" +
        "  - Define a `plan_role` with its name as the block ID, its `type`, its `model` and its prompt as the block text. " +
        "Use a Dispatch block schema version at or above `plan_role`'s `creatable_since` in the manifest.\n" +
        "  - For a plan with ordered steps, use `.legion/roles/<role>.md` for a custom role the plan does not define. " +
        "Legion reads these files at one commit of the default branch and stores their definitions with this plan version. " +
        "Only files for built-in roles can set `mode: overlay` or `mode: replace`. They change the built-in role's text, not its definition.\n" +
        "  - For a plan that uses ordered `steps` instead of `role`, list built-in and custom roles in execution order. " +
        "Use each role once per task. Omit `steps` to use the project's `default_steps`, which can name only built-in roles. " +
        "Each `tester`, `reviewer` or `acceptance:owner` step follows the built-in `implementer`, which opens its pull request. " +
        "If a task has no implementation step but needs a pull request, add `implementer` before the first step that needs it and assign only preparation. " +
        "Each task that merges separately and each task that joins several inputs includes the built-in `implementer`. " +
        "A task with no needs or with any implementation step also includes an `implementer`. Other implementation roles come before it. " +
        "A non-merging task with one input may omit the implementer if its steps need no pull request.\n" +
        "  - Add an optional identity key after the role, as in `planner:k implementer:k tester reviewer`. " +
        "Use lowercase letters, digits and hyphens, starting with a letter. Use at most 32 bytes. Use `owner` for acceptance. " +
        "Reuse a key to keep an agent identity, not to share a session across roles. Assign independent checks to a different agent from the implementer.\n" +
        "    A retained key keeps its agent name when the role matches and no other agent reserves it. " +
        "Legion uses the step's own role claim otherwise and assigns numbered names when necessary, such as `implementer-2`. " +
        "Steps without keys have separate agents.\n" +
        "  - List dependencies in `needs` using the plan's document slug: `dispatch://<KEY>/artifact/<slug>#b-<id>`. " +
        "For example, use `plan-md` for `plan.md`. For a primary document you can use `dispatch://<KEY>/spec#b-<id>`.\n" +
        "  - In a plan with ordered steps, a task waits for a needed task's separate merge unless its own step attests that input before the merge. " +
        "Its implementer joins needed work that does not merge separately. Passing an input's own steps does not authorize a merge. " +
        "Independent tasks can run together. Set `merges` to `true` for a separate merge or `false` to opt out. " +
        "Without `merges`, a top-level task with work to merge merges separately if no other task needs it. Each merging task has its own retro.\n" +
        "  - In a task-form plan, changes to a task's text or model apply to its next attempt. A running attempt continues. " +
        "For a plan with ordered steps, a later version can change a running task's text or separate-merge choice without restarting its current step. " +
        "Use `running` to find the current step and role before messaging its worker. " +
        "The `register_plan` result lists tasks, their dependencies and the added tasks. " +
        "Read `role` on a task-form task. For a plan with ordered steps, `steps: []` can mean the task uses defaults.\n" +
        "  - Correct every cause of `PLAN_REFUSED`. The result can give examples and a count of further causes. " +
        "For a plan with ordered steps, keep tasks with implementation work, including unmerged work from earlier runs. " +
        "A branch, pull request or step run can count as work even if there is no open pull request. " +
        "Legion refuses changes to finished tasks and plans for work that started before it tracked plans.\n" +
        "  - Use the same document and a newer version to change the plan. " +
        "For a plan with ordered steps, registering the version in force again adds you to the list of agents who registered it. " +
        "On `PLAN_STALE_GENERATION`, read the new run before registering the plan again. " +
        "Legion refuses registrations for a closed tree whose record is still present. " +
        "If the issue's newest plan records experiment group `default` or `owner-alone`, register only a version for the same run that matches it in all but the text of its work task: `implementer`, or `default` in a plan moved into Dispatch from an earlier daemon's record. Legion answers any other version with `PLAN_REFUSED`, and repeating it changes nothing.\n" +
        "- `take_task (issue, task)`: As the current architect, take one ready task on another issue for your team. " +
        "Give the source issue and the original task key or slug. Use `@plan` to take work on its plan. " +
        "The result gives the source issue, canonical task key and Dispatch attempt. The task and its result stay on the source issue.\n" +
        "- Moving an issue to `backlog` in Dispatch stops its local team and keeps its tasks in the plan. " +
        "Ask a person or the project's controller to park a root. To park an active child you manage, follow the child instructions below.\n" +
        "- When a worker fails, its task stays at the current step. If the notice says the worker reached its restart limit, fix the cause. " +
        "Ask the controller to use `retry`, or the operator to use `legion claims retry`.\n" +
        "- `escalate (reason)`: Ask your project's controller to act on an agent or help move a tree to `backlog` under the deployment's status-write rules. " +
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
        "Finish or end open Dispatch children too, including children running as their own trees: `SIGNOFF_CHILD_OPEN` names them. " +
        "Prove that the parent's tested base contains every merge it needs from its children. " +
        "Follow the architect's acceptance procedure if evidence is missing. It specifies who independently decides each check and what proof they need. " +
        "Missing evidence alone needs no backward move.\n" +
        "  - When a parent waits in `awaiting_children`, act on its open children. " +
        "When no open child remains, Legion restores the held start. " +
        "If the parent's pull request has not merged and the held step is after `implementer`, the task returns to its first step after `implementer`. " +
        "That step can use a custom role. Read the record again, including when the parent's pull request merged during the wait: a merged parent may still need sign-off.\n" +
        "- `close_root (issue, reason)`: Request verified close in Dispatch for a root or child you own. " +
        "Legion queues the request and writes no status itself. Only Dispatch closes the issue, and Legion takes the close from Dispatch's event. " +
        "Dispatch requires protected delivery and passing checks. It refuses close if a child, an attributed pull request or a defect remains open. " +
        "It also refuses close if an ask remains unanswered and unresolved. " +
        "On a `close-refused` notice, use Dispatch's code and reason (`CLOSE_CHILD_OPEN`, `CLOSE_PULL_REQUEST_OPEN`, `CLOSE_DELIVERY_MISSING`, " +
        "`CLOSE_CHECK_FAILED`, `CLOSE_CHECK_PENDING`, `CLOSE_DEFECT_OPEN` or `CLOSE_ASK_OPEN`) to resolve the hold before calling `close_root` again. " +
        "On `CLOSE_REVISION_STALE`, read the issue again before deciding.\n" +
        "\n#### Children\n\n" +
        "- Before you end a child, preserve its work and tell its architect why. If another issue takes over the work, move the dependents as described below. " +
        "To stop an active child you manage, use `dispatch issue-update --issue <child> --status backlog` from your proven architect session. " +
        "The child stays open for verified close. You can return a child parked by your session to `todo` if it can run and the parent is unchanged. " +
        "To request verified close for a child you own, use `close_root`.\n" +
        "  - If the child's work was abandoned or superseded, close it as ended. " +
        "Use the proven session of the architect of its current parent, or of the nearest issue above it in its tree that has a proven architect when the child has no other proven architect. " +
        "The tree of the child, and of each ancestor, is the one the daemon reports for it or, where it reports none, for its nearest ancestor that reports one. " +
        "The walk stops at the Legion-labelled root, at an issue that reports itself as its tree's root, at an ancestor whose key is the child's tree, " +
        "and before an ancestor whose tree differs from the child's. " +
        "An ancestor whose key is the child's tree counts as reporting that tree. While the child's tree is known, an ancestor whose tree is unknown, " +
        "as neither it nor any issue above it reports one, counts as another tree: it stops the walk, and as the parent it bars the parent's architect. " +
        "While the child's own tree is unknown, no tree stops the walk. " +
        "The parent's architect may not end a child that reports itself as a tree root, a child whose key is its own tree, " +
        "or one whose tree differs from the parent's. " +
        "Read the child's `last_seq` with `dispatch api --path '/api/v2/issues/<child>?exclude=artifacts'`, then run " +
        "`dispatch issue-update --issue <child> --status done --ended --reason '<why>' --expected-sequence <last_seq>`. " +
        "Say in the reason why the work was abandoned or superseded. The CLI sends one reasoned close request to Dispatch. " +
        "Dispatch records a cancellation with the request ID and the reason when it finds unfinished work and no open child. " +
        "It refuses with `CLOSE_CHILD_OPEN` while a child of that child is not done: end that one first. " +
        "Cancellation leaves the child's tasks in the plan and its check results, and supplies no delivery or passing result. " +
        "If the reply is lost, read the child: `done` means the close landed. " +
        "Delivered work whose checks fail or have not run is not ended: fix it and call `close_root`.\n" +
        "  - To fold a child, read its `last_seq` with `dispatch api --path '/api/v2/issues/<child>?exclude=artifacts'`. From the current parent's proven session run " +
        "`dispatch issue-update --issue <child> --status done --folded-into <carrier> --reason '<why>' --expected-sequence <last_seq>`. " +
        "If the reply is lost, repeat the same command with the original sequence. The carrier is the issue that takes over the work. " +
        "For each issue that waits on this child, change its blocker before you message the child's architect: `dispatch issue blocker add --issue <dependent> --blocked-by <carrier>`, " +
        "then `dispatch issue blocker remove --issue <dependent> --blocked-by <child>`. " +
        "Dispatch counts a cancelled blocker as met, so work that waits on the child can start after the close: before an ended close, move or remove the link of each issue that waits on the child: " +
        "point it at the issue that now carries the work, or remove the link only if it can run without the child's work. " +
        "Find dependent issues under Referenced by in `dispatch read`. Leaving blockers on the child can let dependent work start too soon. " +
        "Have the worker push any work the carrier needs before you message the child's architect.\n" +
        "  - For an administrative close, or when Dispatch refuses the ended close with `CLOSE_CALLER_FORBIDDEN`, ask the project controller (`escalate`) or a person to set the child to `done` in Dispatch.\n" +
        "- If the child's open pull request should not merge, remove it from the merge queue first (`dequeuePullRequest` in GraphQL). " +
        "Close it with your own GitHub App (`gh pr close`) before you message the child's architect, or immediately if the child already closed.\n" +
        "- Cancellation stops the child's local work. On an ordinary or verified close, Legion can keep an open retro, with the current turn and the pod it still needs. " +
        "The notice to the retro worker ends its phase work and tells it that the retro follows.\n" +
        "- Say why in a Dispatch comment on the child; a fold or an ended close also records its reason on the close. Leave children already at `done` unchanged.\n" +
        "- Read the child with `dispatch read --issue <KEY>` to confirm its status. For a recorded child, check `read_record` before you rely on Legion having applied that status. " +
        "For a child Legion never recorded, use Dispatch: `done` and `icebox` stop it holding the parent. `backlog` and `triage` do not. " +
        "If a child cannot finish or take one of these moves, ask a person and wait for the answer before accepting or closing.\n" +
        "- To start a child you manage that is in `triage` or `backlog` and was never set to `todo`, register its plan with `register_plan`, then add its own `legion` label and set it to `todo` in Dispatch: " +
        "`dispatch issue-update --issue <child> --labels-add legion --status todo`. Admission needs the child's own label. " +
        "The status confirms the write, not admission. If the child does not start, read its `why` with `read_record`.\n" +
        "- A child in another project is not yours to start or end. It runs as the top of its own tree in its own project once it has `todo` and the `legion` label. " +
        "Its own architect or a person moves it.\n" +
        "- Do not detach a child or give it away yourself. Ask an authorized person or the project controller to move a child outside this tree or remove its parent in Dispatch.\n" +
        "\n### Controller operations\n\n" +
        "- `read_state`: Read the project summary without arguments. It lists admission, wake pacing, pause, capabilities and open intake give-ups. " +
        "It shows GitHub read or App installation failures for repositories Legion has checked. " +
        "It also lists recorded issues, including each active issue's slot, hold, gate, claims and last turn times. " +
        "For a done or unrecorded issue, the summary shows detail only if it still has a claim to show. It omits retired claims and, for a done issue, queued claims. " +
        "For full records, supply exactly one of `issue`, `issues`, `phase` or `settings: true`.\n" +
        "- Use the ranked Dispatch issue board as your work list. Read the relevant issues and plans directly. " +
        "Use the `person-request` label to find open board requests from people, not as a list of all work.\n" +
        "- Change an issue's status in Dispatch with `dispatch issue-update --issue <KEY> --status <STATUS>`. " +
        "For a conditional write, read `last_seq` with `dispatch api --path '/api/v2/issues/<KEY>?exclude=artifacts'` and pass `--expected-sequence <last_seq>`. " +
        "A new root is eligible for admission only when it is `todo` and has the `legion` label. " +
        "For backlog or icebox, follow the controller's role and deployment instructions and cite the reason on the issue. " +
        "When Dispatch accepts your `done`, `backlog`, `icebox` or `triage` write, Legion applies the exit and drops the issue's queued status writes. " +
        "A `done` status write is a manual close. " +
        "On `ISSUE_CHANGED`, read the issue again, decide again and write with its new `last_seq`. " +
        "After three `ISSUE_CHANGED` refusals for one issue in one turn, wait until the next wake. Say so in your reply.\n" +
        "- To restart a root:\n" +
        "  1. Move it to `backlog`.\n" +
        "  2. Call `read_state` with `issue` to check every architect and worker claim on the root.\n" +
        "  3. When all those claims are queued, failed to start or exhausted, ask a person to set it to `todo`. You do not move a root you parked back to `todo`.\n" +
        "  4. If a claim has not stopped, comment within 10 minutes of the `backlog` write. " +
        "Start with `Parked by Legion while it waits on:` and give the reason. End the turn and check on the next wake.\n" +
        "\n#### Pods\n\n" +
        "- `replace_pod (issue)`: Request replacement of an issue pod in your project. " +
        "Use this instead of deleting the Sandbox, which gives no role time to push. " +
        "Before requesting, read the issue and note `locator.sandbox.podUid`. Give `issue` to `read_state`. Push work you can save. " +
        "Legion asks no role to answer. The round replaces the pod once nothing holds it, with no time limit: no turn runs, " +
        "no role has begun a task that is still unfinished, and no role's last activity report names background work that runs. " +
        "What is not on origin when Legion replaces the pod is lost with its disk, unless the disk is a kept volume. Nobody looks for it first. " +
        "A role that is queued or failed to start holds nothing, so make sure that its work is on origin before you request.\n" +
        "  - Use this response's `reasons`, even if `opened` is false and the round was already open.\n" +
        "  - An unready repository cache that the replacement needs can also hold the round. " +
        "A replacement that reuses a complete checkout of the same repository on its kept volume need not wait for the cache pod to finish cloning. " +
        "Legion still checks the cache resources needed for provisioning. " +
        "You get no notice when an automatic round has not opened because its cache is not ready.\n" +
        "  - The result gives `round`, `reasons` and `opened`. If `opened` is false, the request returned an existing round. " +
        "Read the same issue again with `read_state`. While any claim's `updateRound` matches `round`, the round is still open. " +
        "An unchanged pod UID at that point means only that replacement has not happened yet. Do not retry because the round is still open. " +
        "Once no claim carries that round, compare the current pod UID with the original. An unchanged UID then means the round ended without a replacement. " +
        "A failed read or a record with no current pod UID does not show whether Legion replaced the pod.\n" +
        "  - Wait for resume on `PROJECT_PAUSED` or `POD_HELD_BY_PAUSE`. The latter means the project paused after Legion read it as running. " +
        "No update round opens while paused.\n" +
        "  - On `POD_UPDATE_ADMISSION_CONFLICT`, the `codex_issues` selection differs from the issue's recorded admission. " +
        "On `POD_UPDATE_DISK_INCOMPATIBLE`, the storage settings cannot reuse the retained disk. " +
        "Ask the operator to apply the selection the refusal names, or to restore compatible storage settings, and retry after that configuration is active. " +
        "This request opens no new round, replaces no pod and deletes no disk.\n" +
        "  - Retry after the reported change, limit or delay clears (`POD_CHANGING`, `POD_UPDATE_LIMITED`, `POD_UPDATE_BUSY`). " +
        "On `NO_CLAIM`, check the issue's project. For your project, wait for a live claim. " +
        "For another project, leave the pod to that project's controller. For `NO_POD`, check the message. " +
        "If no claim has a process in a pod, wait for one to run. If a pod has no worker that can answer, retry a failed agent or wait for registration. " +
        "On `POD_UPDATE_NOT_RECORDED` or `POD_UPDATE_FAILED`, check the claims' `updateRound` before retrying. The round can still open.\n" +
        "\n#### Agents\n\n" +
        "- For `stop`, `retry`, `fresh_session` and `compact`, give only `claim`, the agent token from `read_state`. " +
        "Do not pass `issue` or `role`. These actions cannot target the controller's own claim. " +
        "`stop` and `retry` return the claim state: queued, starting, running, failed to start or exhausted. An exhausted agent used up its restarts. " +
        "`compact` reports whether it compacted the session. `fresh_session` can report a refused or delayed restart in `phaseNotRestarted`.\n" +
        "- `stop`: Stop the agent immediately, including in a turn. Its claim becomes queued and keeps its recorded session. " +
        "Use `retry` to restart it with that session or `fresh_session` to discard it. A phase start can also restart it. " +
        "Stopping a root architect also leaves its claim queued. To keep the tree's work stopped, move the root to `backlog`.\n" +
        "- `retry`: Restart an agent that is queued, failed to start or is exhausted, with fresh launch budgets. It uses the recorded session, or a new one if none remains. " +
        "A phase worker resumes through its current phase. Its claim can remain queued, failed to start or exhausted until that phase starts. " +
        "Check `read_state` before trying again. If `phaseNotRestarted` names an admission wait, wait for a slot. The result can name the issues it waits on. " +
        "Legion refuses `retry` while the claim is in a turn (`CLAIM_IN_A_TURN`).\n" +
        "- `compact`: Shorten a running Oh My Pi agent's session when a provider keeps refusing it. " +
        "The agent keeps its session and workspace. Check the result before assuming Legion redelivered its task. " +
        "On `CLAIM_NOT_RUNNING`, use `retry` to keep the session of an agent that is queued, failed to start or is exhausted. " +
        "Use `fresh_session` if you need a new session or Legion found no live process for a claim marked `inTurn`.\n" +
        "- `fresh_session`: Replace the session of an agent that needs recovery. The old conversation is lost. " +
        "Legion can restart a claim marked `inTurn` with no live process and return the task from its interrupted turn. " +
        "It also reaches a claim that is starting and has not reported ready.\n" +
        "If a phase worker owes no task, Legion tries to start its current phase. Read `read_state` for a launch in progress or queued. " +
        "An empty result means the launch started or was queued, not that the agent is running. " +
        "If `phaseNotRestarted` names an admission wait, a claim that failed to start or is exhausted keeps that state until a slot opens. " +
        "If it reports a refusal after Legion ended the old session, read the resulting claim state in `read_state`.\n" +
        "- On `CLAIM_IN_A_TURN` or `CLAIM_UNSETTLED`, check `read_state` and let the indicated turn, compaction or launch settle. " +
        "A missing or unreadable process record is not proof that the process is gone.\n\n" +
        "\n#### Project controls\n\n" +
        "- `pause (reason)`: Pause the project without naming an issue. Legion holds new admissions, starts and task delivery. " +
        "Running agents keep their processes, conversations and pods. The controller can still receive work during its own pause. " +
        "`stop` still works during a pause. `fresh_session`, `compact`, `retry` and `replace_pod` are refused for held roles. " +
        "A release in progress can prevent a pause. A second pause does not replace the current one.\n" +
        "- `resume`: End the project's pause, including one the operator started. " +
        "Legion releases eligible work. Starts follow the configured wake rate, or happen immediately if none is set. " +
        "Roles on issues in `backlog` stay stopped. " +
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
              ...(deps.tellAgent === undefined ? {} : { tellAgent: deps.tellAgent }),
              publishWait: deps.publishWait,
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
          if (operation === "replace_pod") {
            const issue = requiredString(parameters, operation, "issue");
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.issuePodUpdate({ grantId, issue }));
          }
          throw new Error(`Unsupported legion operation: ${operation}`);
        }
        switch (operation) {
<<<<<<< branch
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
            let artifactId: VerifiedDocumentId;
            let basisFields: GateRegistrationBasis = {};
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
              const basisArtifactId = await basisIdOf(
                board,
                issue,
                own.issue?.parent,
                basis.document
              );
              basisFields = { basisArtifactId, basisVersion: basis.version, reason: basis.reason };
            }
            const registrations: DocumentRegistrationClient = client;
            await retryWhileDaemonRestarts(
              "register_gate",
              async () =>
                registrations.gateRegister({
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
||||||| below both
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
=======
>>>>>>> main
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
<<<<<<< branch
            const artifactId = await documentIdOf("register_plan", dispatch, issue, reference);
            const registrations: DocumentRegistrationClient = client;
||||||| below both
            const artifactId = await documentIdOf("register_plan", dispatch, issue, reference);
=======
            const artifactId = await documentIdOf(dispatch, issue, reference);
>>>>>>> main
            const taken = await retryWhileDaemonRestarts(
              "register_plan",
              async () =>
                registrations.planRegister({
                  grantId: await mintClaimGrant(client, active),
                  issue,
                  artifactId,
                  version,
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
          default:
            throw new Error(`Unsupported legion operation: ${operation}`);
        }
      } catch (error) {
        return toolFailure(error);
      }
    },
  };
}
