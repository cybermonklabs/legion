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
import pkg from "../package.json";
import { REQUEST_LABEL } from "./controller-open-records";

/** This plugin's own build, which `read_build` answers with: the manifest of the module this
 * process loaded, never a path on the image. A relaunch installs the plugin pair fresh under
 * the role's state home and loads it with `--extension`, so `/opt/legion/pi-legion` is another
 * build on every pod made from an older image. Its contract is `daemonContract`'s, read as the
 * module loads. */
const BUILD = pluginBuildOf(pkg, import.meta.dir);

export type LegionToolRole = "architect" | "phase-worker" | "controller";

/** A root architect's, a sub-architect's or a phase worker's session: its claim, which mints its
 * grants on `/grants`' session form. `role` is the claim's Legion role (a sub-architect's is
 * `architect`); `kind` is what the tool's operation sets are keyed by. */
export interface LegionClaimToolSession extends ClaimCapability {
  readonly kind: "architect" | "phase-worker";
}

/** The controller's session: no tree, no issue; its grants are minted with its registration's
 * secret (`controllerGrant`, the `/grants` controller-session form), and its state reads present
 * `reader`, the controller's claim token and that secret (daemon API contract entry
 * 20261130025255). */
export interface LegionControllerToolSession {
  readonly kind: "controller";
  readonly sessionID: string;
  readonly reader: StateReader;
}

export type LegionToolSession = LegionClaimToolSession | LegionControllerToolSession;

/** The actions on one agent of a project, each naming the agent by `issue` and `role`: the two
 * recoveries and the four the operator runs as `legion claims` commands, which the daemon serves
 * the controller on routes of their own, and `resume_agent` also the architect that owns the
 * issue. Declared before every other list of the tool's operations, which take them from here: an
 * agent action added to this list is offered to the controller, takes the agent's two fields, and
 * reaches its own branch of `execute`, so none can fall through into another operation's. */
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

/** The issue and role identify an agent; claim selects one when the role is shared. */
const AGENT_FIELDS = ["issue", "role", "claim"] as const;

/** Each session kind's operations, in the order the tool's `op` enum lists them. The phase ops
 * (`@legion/pi-shared/legion-phase-ops`) are an architect's too, and `read_build` is every
 * session's: the controller holds a claim like any other role and reads its own build the same
 * way. An operation two kinds hold is one `op` value, listed once (`toolSchema`). `report_defect`
 * is a phase op, which the architect lists beside its `withdraw_defect`. `replace_pod`,
 * `confirm_pod_release` and `resume_agent` are the architect's and the controller's: the daemon
 * takes the architect's grant for the pod, and for an agent, of an issue that architect owns. */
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

/** The fields each operation beyond the phase ops takes; a phase op's are `PhaseOpArguments`'.
 * `read_build` is a phase op and has a line here too: a controller session runs it on this
 * file's own branch rather than through `executePhaseOp`, so this is where its one check that
 * it takes no field stands. */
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

/** replace_pod, the controller's or an architect's: the issue alone, validated before `mint` mints
 * the caller's grant. The daemon decides whose pod it opens a round over, and which issues an
 * architect owns, and answers the round whole. */
async function replacePod(
  client: LegionDaemonClient,
  parameters: Record<string, unknown>,
  mint: () => Promise<string>
): Promise<ToolResult> {
  const issue = requiredString(parameters, "replace_pod", "issue");
  return jsonSuccess(await client.issuePodUpdate({ grantId: await mint(), issue }));
}

/** confirm_pod_release, the controller's or an architect's: a person's confirmation that the
 * workspace of an issue pod may go, validated whole before `mint` mints the caller's grant. The
 * daemon records the person and the reference to their answer with the exact pod, so each is
 * required. A successful warning belongs in the tool's text, not in its records. A daemon older
 * than the operation answers 404 with no code, which the tool names as such. */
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

/** The issue, role and optional claim token are validated before a grant is minted. The
 * controller's own claim, which holds no issue, is no step role. */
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

/** Posts one agent action, its grant minted, and answers the daemon's answer whole. */
async function agentAction(
  client: LegionDaemonClient,
  operation: AgentAction,
  request: {
    readonly grantId: string;
    readonly issue: string;
    readonly role: LegionStepRole;
    readonly claim?: string;
  }
): Promise<ToolResult> {
  switch (operation) {
    case "compact":
      // The answer is the daemon's own: a compaction Oh My Pi refused or skipped says so and
      // names why, and the agent is back whatever it says.
      return jsonSuccess(await client.compact(request));
    case "fresh_session":
      // The daemon's answer again: empty for an agent whose phase was restarted or needed no
      // restart, and naming the refusal where the agent came back owing no task and the workflow
      // refused the restart that would have handed it one.
      return jsonSuccess(await client.freshSession(request));
    // Four of the six agent actions (stop, retry, suspend, resume_agent) answer the claim's state
    // after the action, with who holds a suspension over the agent, so the caller reads whether its
    // own resume_agent lifts it.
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

/** `read_state`'s filters, each naming the full records it answers with, in the order the schema
 * declares them. Naming none answers the summary. */
const STATE_FILTERS = ["issue", "issues", "phase", "settings"] as const;

/** One claim as the summary shows it, the architect's or a phase worker's. */
type SummaryClaim = NonNullable<LegionIssue["architect"]>;

/** Who acted on a pause, in the summary's words: the controller with `session`, the session it
 * acted from, or the operator where the entry names none. */
const pauseActorWords = (session: string | undefined): string =>
  session === undefined ? "the operator" : `the controller (session ${session})`;

/** A pause as the summary's line names it: its id, since when, who paused and why (`pauseWords`
 * in `packages/daemon/cmd/legion/project.go`). */
const pauseWords = (id: number, since: string, by: string, reason: string): string =>
  `pause ${id} since ${since} by ${by}: ${reason}`;

/** The pause line's name of a claim of `issue` on `role` whose token is `token`, by the rule `legion
 * state`'s pause line and the `why` name a claim (the daemon's `api.ClaimNameInIssue`): its issue and
 * role, and `(claim <token>)` beside them where the token's agent is not the role, so a second agent of
 * one role such as `implementer-2` reads apart from the role's own claim. `tokenAgent`, the twin of the
 * daemon's `claim.Token.Cut`, reads the agent with no project needed; a token that names no agent (the
 * controller's among them) is named by its issue and role. */
function pausedClaimName(issue: string, role: string, token: string): string {
  const agent = tokenAgent(token);
  return agent !== undefined && agent !== role
    ? `${issue} ${role} (claim ${token})`
    : `${issue} ${role}`;
}

/**
 * The summary's line on the project's pause, in the words `legion state` prints for an operator
 * (`pausedSummary` and `lastPauseSummary` in `packages/daemon/cmd/legion/project.go`), so the
 * controller and an operator read the same words: `legion state` and this line name a claim by the
 * same agent-vs-role rule (`pausedClaimName`), its token beside its issue and role where the token's
 * agent is not the role. The times are not the same text: `legion state` prints each at whole seconds,
 * and this line prints the daemon's own string. While the project is paused: the pause, since when, by
 * whom and why, the claims whose stop it still waits on, each by its issue and role and,
 * where the token's agent is not the role, its token, and how many rows it holds, which `legion state` leaves to its JSON. While the project runs after a pause has ended: that pause, then when and by whom it was
 * ended. The state carries one of the two at most, and neither before the project's first pause,
 * when the summary has no such line.
 *
 * Each field is taken off the pause it belongs to, under the state's own names, which
 * `LEGION_ANSWER_READS` declares as `paused.id`, `paused.by|0.kind` and
 * `lastPause.endedBy|0.session` among others.
 */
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

/**
 * The summary's `p0` line (C3 and C4 of dispatch://INFRA-5636): how many of the issues holding a
 * slot admission treats as P0 (Dispatch's resolved P0, or own P0 with an older Dispatch release),
 * which hold it outside the cap, the P0 bound in force (`none` for no bound), and the live value
 * that stands with who set it, when and why. The daemon writes `p0Holders` and `p0Bound` together,
 * and a body served below the P0 start's contract entry carries neither (`withoutP0Start`), so the
 * summary has the line only for a body that carries both.
 */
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

/**
 * The summary's line on the wakes the daemon's pacing holds until their turn
 * (`wakesWaiting`): how many, and after `next` the earliest moment any of them is due, which is
 * when the pacing lets the next one out. The state lists them in claim order, so the earliest is
 * searched for; it is compared as a time and printed as the daemon wrote it. `wakes waiting 0` is
 * a state outside every wave. A state that carries no such key says nothing of what waits, where
 * a 0 would say that nothing does: the daemon leaves the key off the state it serves a caller it
 * reads as below contract 53, the contract that added the key (`api.stateFor`,
 * `withoutWakesWaiting`; `LegionStateResponse` says which callers those are). Its line says so
 * and carries no count, because a summary with no such line reads as one in which no wave holds
 * the starts.
 * The loop runs over the state's own list, so each `dueAt` is read under `wakesWaiting`, the name
 * `LEGION_ANSWER_READS` declares.
 */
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

/**
 * The summary's lines on the intake's open give-ups (`intakeGiveUps`): the messages the daemon's
 * intake gave up on that no replay or discard has closed. One line for each consumer with any
 * open, with how many and the newest stream sequence among them, which is the `throughSeq` of a
 * replay_give_up or discard_give_up of all of them; `intake give-ups (none)` while none is open.
 * A state that carries no such key says nothing of what is open, where `(none)` would say that
 * nothing is: the daemon leaves the key off the state it serves a caller it reads as below
 * contract 228, the contract that added it (`api.stateFor`, `withoutIntakeGiveUps`). Its line
 * says so and names no consumer, as the wakes line does for `wakesWaiting`
 * (wakesWaitingSummary). Each field is taken off the state's own `intakeGiveUps` and the
 * `consumers` under it, the names `LEGION_ANSWER_READS` declares.
 */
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

/** The first line of every summary: what the lines below it are, since they are not JSON. */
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

/**
 * The whole state as the controller reads it between its filtered reads: the project, its pause
 * or its last pause, the admission lists, the wakes the pacing holds, each consumer's open
 * give-ups, each capability's status, each repository the live records name that GitHub's last
 * read did not name or a role App is not installed on, and why, one line per recorded issue, and
 * under each issue its slot, hold, gate and claims, when present.
 *
 * Line-oriented, not JSON: the INFRA deployment's state is about 160 KB of JSON for the 92 issues
 * it records, and the tool's output reaches the controller cut at about 41 KB
 * (dispatch://INFRA-329), so the controller acted on a read whose middle it never saw. Every
 * recorded key is named, whatever the size: a summary that drops issues to fit is the bug this
 * replaces. A `done` or `unrecorded` issue has detail only when its claim map names a
 * non-retired claim, and only those claims are listed.
 */
function stateSummary(state: LegionState): string {
  const { admission, daemon } = state;
  const lines = [SUMMARY_LEGEND];
  // Every field but the issues is optional on the reader, because the daemon serves a caller
  // below the contract that added one the body without it (dispatch://INFRA-2694). A line
  // whose fact the body does not carry is left out rather than printed empty.
  if (daemon !== undefined) {
    lines.push(`project ${daemon.project} boots ${daemon.boots} started ${daemon.startedAt}`);
  }
  const pause = pauseSummary(state);
  if (pause !== undefined) lines.push(pause);
  if (admission !== undefined) {
    lines.push(`admission cap ${admission.cap}`);
    // The daemon's own slots line, printed as it wrote it, so the controller reads the sentence
    // `legion state` prints and the tick notice carries. A daemon that serves a caller below the
    // contract that added it writes none, and the line is left out.
    const slots = admission.slots;
    if (slots?.line !== undefined) lines.push(slots.line);
    const p0 = p0Summary(state);
    if (p0 !== undefined) lines.push(p0);
    lines.push(
      `active ${admission.active?.join(" ") || "(none)"}`,
      `waiting ${admission.waiting?.join(" ") || "(none)"}`
    );
    // The daemon leaves `trees` out of a body it strips for a caller below the contract that
    // added it, and an absent list says nothing of which trees run, where `trees (none)` would
    // say that none does.
    if (admission.trees !== undefined) {
      lines.push(`trees ${admission.trees.join(" ") || "(none)"}`);
    }
    for (const blocked of admission.blocked ?? []) {
      // A cycle is named after the blockers: no wait of the two ends it by itself, only a person's
      // act (the daemon's `cycle`, which a body below its contract leaves out).
      const cycle = blocked.cycle === undefined ? "" : ` cycle ${blocked.cycle}`;
      lines.push(`blocked ${blocked.issue} on ${blocked.blockedBy?.join(" ") ?? "(none)"}${cycle}`);
    }
    for (const held of admission.held ?? []) {
      const by = held.heldBy === undefined ? "" : ` by ${held.heldBy.join(" ")}`;
      lines.push(`held ${held.issue ?? "-"} ${held.reason ?? "-"}${by}`);
    }
  }
  // Printed for every body, one without `wakesWaiting` or `intakeGiveUps` too, unlike the lines
  // above: a summary with no wakes line reads as one in which no wave holds the starts
  // (wakesWaitingSummary), and one with no give-ups line reads as none open.
  lines.push(wakesWaitingSummary(state));
  lines.push(...intakeGiveUpsSummary(state));
  for (const capability of state.capabilities ?? []) {
    // A row that is not `present` is one someone acts on, so it keeps the fact its check found
    // and the legion.yaml line that would record a decision; no filter answers for capabilities.
    const detail = capability.status === "present" ? "" : ` ${capability.detail}`;
    const config = capability.configLine === undefined ? "" : ` config ${capability.configLine}`;
    lines.push(`capability ${capability.name} ${capability.status}${detail}${config}`);
  }
  for (const liveRepository of state.repositories?.live ?? []) {
    // The controller files a clear defect only on a repository both role Apps are installed on
    // (finding-asks.md), and no filter answers for repositories, so the summary prints the lines
    // an operator's `legion state` prints for them, in the same words (cmd/legion's
    // repositoryLines, main.go:1431): one line for each repository GitHub's last read did not name
    // (`readError`) or GitHub answered a role App is not installed on, with both reasons where
    // both hold, and none for a repository GitHub has not answered both reads of yet. A live
    // entry carries no verdict word of the daemon's (api's LiveRepositoryView, state.go:237, holds
    // only `repo`, `servedAs`, `apps`, `readError` and `cache`), so the reason is built here from
    // `apps` as the daemon's own NotInstalled (state.go:250) builds it. Every field of an entry is
    // optional (LEGION_ANSWER_READS), so an entry with no repository is left out.
    if (liveRepository.repo === undefined) continue;
    const served = liveRepository.servedAs ?? liveRepository.repo;
    // A local name for the entry's `apps`, so a reader of the consumer sources ties
    // `apps.implement` and `apps.review` in appsNotInstalled to `repositories.live[].apps`
    // (pi-shared's declared-read test binds a name one `const` deep).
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
      // The spec step's line names its status word, its entry's in `gatedSteps`: with a Dispatch
      // that sends a digest verdict, a gate stands open with `approvedVersion` below
      // `currentVersion` (entry 20261128003114 (hash-gate-verdict)), so the two numbers alone would
      // read an open gate as stale. A spec step open on an ancestor's approval holds in
      // `approvedVersion` the version its root registered, which no person approved (entry
      // 20261125161152 (gate-basis)), so a step on a basis names the ancestor and version it opened
      // on or waits on instead. A state that names no spec step gives the two numbers alone.
      // The loop binds each entry of `gatedSteps`, so the read census sees every field read off
      // one, under the list's name (`LEGION_ANSWER_READS`).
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

/** The sentence naming each role App GitHub answered is not installed on `repo`, in the words the
 * daemon refuses an admission with (`appauth.NotInstalledOn`): "the review App is not installed on
 * acme/gadgets", or "the implement and review Apps are not installed on acme/gadgets" for both.
 * Undefined while GitHub has not answered both reads (no `apps`), and where it answered both
 * installed. */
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

/** `read_state`'s answer: the summary when the call names no filter, and the full records the one
 * filter it names selects. Two filters are refused: each answers a different shape. */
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

/** The tool's one object schema, `op` choosing the operation; its fields and the `op` values are
 * in the order `tools.test.ts` pins. */
function toolSchema(pi: PiApi): unknown {
  const z = pi.zod;
  const phaseOp = phaseOpParameters(z);
  return z.object({
    // `read_build` belongs to the architect's roster and the controller's, and the enum names
    // every value once, so the two rosters are joined through a set.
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
    // The steps are `DESIGN_GATE_STEPS`, the one tuple the contracts package holds them in, so
    // this schema and the daemon's own (`LegionGateRegisterRequest.shape.step`) admit the same
    // words and a step added to the contract reaches both. The tuple is what crosses, not a zod
    // schema: this schema is built with the host's own zod instance (`pi.zod`).
    step: z
      .enum(DESIGN_GATE_STEPS)
      .describe(
        "For register_gate, use criteria for Verification or spec for the primary document. If you omit step, Legion uses the only gated step, or spec when there is no gate. A spec-only deployment also accepts an explicit criteria registration."
      )
      .optional(),
    // A basis (dispatch://INFRA-3320, R1): the ancestor's document for the same step, which the
    // tool resolves to the id the daemon takes (`basisArtifactId`), with its version and the
    // architect's reason.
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
    // The why of the operations that take one, a string as the phase op's own `reason` is, and
    // register_gate's reason for its basis. Agents sent it to rerun_child too, whose daemon route
    // keeps no why, so the field says where that why goes.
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
    // submit_review's pull request is an object naming repo and number, assign_review's a number.
    // Oh My Pi's pi.zod builds no union of the two, so the field takes any value here and each
    // operation holds it to its own form: the phase ops' parse, and assign_review's check below.
    pull_request: z
      .unknown()
      .describe(
        'For submit_review, name another pull request with {"repo":"owner/name","number":42}. For assign_review, give only its number. The number must be a positive integer.'
      )
      .optional(),
    round: phaseOp.round,
    defect: phaseOp.defect,
    head: phaseOp.head,
    check: phaseOp.check,
    status: z.enum(ISSUE_STATUSES).optional(),
    // set_status's fence: the Dispatch last_seq of the reading the status was decided on, a whole
    // number from 1 as the daemon's expectedSequence is, checked again before a grant is minted.
    sequence: zodSchemaApi(z)
      .number({ int: true, min: 1 })
      .describe(
        "For set_status, copy last_seq after your last write on the issue, including a label, comment or message. Read it immediately before the call with dispatch api --path /api/v1/issues/<KEY>. If that read fails, find the issue's last_seq with dispatch api --path '/api/v1/issues?project=<PROJECT>'."
      )
      .optional(),
    phase: z.enum([...LEGION_PHASES]).optional(),
    settings: z.boolean().optional(),
    // A claim's role, one of Legion's six or a role of the issue's plan: the role grammar of
    // Dispatch's step record. The operation's own check
    // (`isStepRole`) also refuses the controller, whose claim holds no issue.
    role: z.string().regex(STEP_ROLE_PATTERN).optional(),
    claim: z
      .string()
      .describe("The claim token selecting one agent when an issue has multiple claims for a role")
      .optional(),
    // The give-ups replay_give_up and discard_give_up take: one record by its id, or a consumer's
    // open records through a stream sequence, checked whole before a grant is minted
    // (`giveUpSelection`), as `version` is.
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
    // confirm_pod_release's pod, person and reference, each required and checked before its grant
    // is minted.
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
    // assign_review's repository, required and checked before its grant is minted.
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

/** A whole number from 1: a give-up's record id, a stream sequence, or an issue's Dispatch sequence
 * (`set_status`'s `sequence`). */
const isWholeFromOne = (value: unknown): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 1;

/** The give-ups `operation` (replay_give_up or discard_give_up) names: `giveUp`, one record by its
 * id, or `consumer` with `throughSeq`, every open record of that consumer at or below that stream
 * sequence. Exactly one form, as the daemon takes it (`GIVE_UP_REQUEST_INVALID` otherwise), so a
 * call that names both, or neither, is refused here, before a grant is minted. */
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

/** The task of the issue's plan an owner's call names (entry 20261130093045, owner-acts-task),
 * `{}` where it names none: the daemon reads the one task at the act the call answers, and
 * answers TASK_REQUIRED where two or more stand there, and for sign_off and request_backward_move
 * also where two or more tasks of the issue each have a step that started and has not ended
 * (entry 20261214162916). One named is passed on as given; a blank one is refused before any
 * grant. */
function namedTask(
  parameters: Record<string, unknown>,
  operation: string
): { readonly task?: string } {
  return parameters.task === undefined
    ? {}
    : { task: requiredString(parameters, operation, "task") };
}

/** Refuses every field `operation` does not take, in the phase ops' wording
 * (`unknownFieldsRefusal`). A `reason` refused on rerun_child also says where its why goes:
 * agents send one there, and the daemon keeps no why for it. */
function assertOperationInput(parameters: Record<string, unknown>, operation: string): void {
  const fields = OPERATION_FIELDS[operation];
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

/** The ancestor's document a register_gate basis names: its artifact id, which the daemon takes as
 * it is, or the issue and the document a dispatch:// reference names. */
type BasisDocument =
  | { readonly id: string }
  | { readonly issue: string; readonly document: string };

/** The ancestor's document `basis` names: an artifact id, or a dispatch:// reference to an issue's
 * document, which names its issue (`dispatch://<KEY>/spec` for its primary document,
 * `dispatch://<KEY>/artifact/<slug>` for another). A reference pinned to a version names
 * basisVersion's, else the call contradicts itself. */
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
  // The id of a `/spec` reference is `spec`, which names the issue's primary document.
  return { issue: owner.issue, document: ref.id };
}

/** register_gate's basis as the call names it: the ancestor's document, its version and the
 * architect's reason, which come together or not at all (the daemon's BASIS_INCOMPLETE), so a
 * call that names some is refused before anything is read; undefined for a call that names none. */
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

/** `read`'s answer, a failure named as `operation`'s lookup of `reference` on `issue`. */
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

/** Each operation's document id, as its request to the daemon takes it. */
const DOCUMENT_ID = {
  register_gate: LegionGateRegisterRequest.shape.artifactId,
  register_plan: LegionPlanRegisterRequest.shape.artifactId,
} as const;

/** The id of the document `reference` names on `issue`, as `operation` sends it to the daemon:
 * `reference` itself where it is an id, and otherwise the id the pane's Dispatch looks it up as.
 * `spec`, a slug or a filename, the references a `dispatch` command's --artifact accepts, is looked
 * up there, so the architect's first call names the document however it knows it. A pane with no
 * Dispatch, and a lookup that fails, refuse the call in `operation`'s words. */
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

/** register_gate's words around the open ask blocks of the root's own document, which it refuses
 * a basis over as `dispatch request-approval` refuses an approval request
 * (`refuseOpenDecisionBlocks`). */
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

/** The daemon's role-local workflow surface: no operation can schedule a worker. Every operation
 * that writes mints its own grant in-process and posts it with the request; nothing is written
 * to the pane. The phase ops run on the executor every harness shares (`executePhaseOp`):
 * `handoff_complete` is refused here only for the root architect's session that carries no plan
 * rating, and finds what it reports in the pane first (`handoffReport`); the daemon takes an
 * architect's completion only at the retro it does as the owner of a task that merges with no
 * implementation step, and refuses every other (ACCEPTANCE_IS_SIGN_OFF where nothing else refuses
 * it first), so it is a phase worker's operation. The operations of `OPERATIONS.controller`
 * belong to the controller. */
export function createLegionTool(deps: {
  readonly pi: PiApi;
  readonly daemon: () => LegionDaemonClient;
  readonly session: (context: SessionContext) => LegionToolSession;
  /** Mints the controller's grant, authenticated by its registration's secret. */
  readonly controllerGrant: (sessionId: string) => Promise<LegionGrant>;

  /** Told of each `ready_for_update` that succeeded: the session has answered the daemon's
   * update message on its pod, and the turn it answered in is to be continued by no reminder. */
  readonly onUpdateAnswered: (context: SessionContext) => void;
  readonly onWaitDeclared?: (context: SessionContext, id: string) => void;
  readonly env?: PhaseOpRuntime["env"];
  /** The daemon supplies the completion phase (`completionPhase`), and a record that names none is
   * refused; the delivered task supplies its working copy. A completion that `handoff_complete`
   * sends as a retro's report (`@legion/pi-shared/legion-phase-ops`'s rule on retro reports) asks
   * it nothing. */
  readonly handoffReport: PhaseOpRuntime["handoffReport"];
  readonly branchHead: PhaseOpRuntime["branchHead"];
  /** Resolves to the pane's Dispatch, the one its `dispatch` commands reach, or to undefined where
   * the pane has none configured. register_gate looks a document reference up there
   * (`resolveIssueDocumentId`, as a `dispatch` command's `--artifact` is) and, for a registration
   * on a basis, reads the root's own document for an open ask block
   * (`refuseOpenDecisionBlocks`). */
  readonly dispatch: () => Promise<DispatchClient | undefined>;
  /** The clock `handoff_complete` and `sign_off` wait out a daemon restart on; a test's own. */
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
    // Keep the shared phase operations in the same description as the role-specific operations.
    // Keep the child termination guidance consistent with EndChildRule and StatusNotTakenYet
    // in packages/daemon/internal/record/project.go.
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
        "Test or review each implementation task after its last implementation step. " +
        "The check can be in that task or in a task that depends on it and does no implementation. " +
        "For tasks with explicit steps, Legion refuses new or changed implementation tasks without a check, or removal of their last check. " +
        "When `steps` is omitted, the project runs its default steps. Missing checks there produce a configuration warning, not this registration refusal. " +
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
        "Legion refuses `assign_review` if the issue has an open pull request of its own. Its reviewer reviews that one instead. " +
        "On `OWN_PULL_REQUEST_OPEN`, put the change in the issue's own pull request for its Legion reviewer. " +
        "Assign only a pull request with no fork as its source. " +
        "It must not be any issue's own or linked pull request. " +
        "A reviewer already running at another head restarts at the assigned head after its turn or before its next task. " +
        "Assign the new head if a push arrives before the review. An approval GitHub still counts needs no new assignment. " +
        "If GitHub reports a different head at launch, Legion waits up to 3 hours 5 minutes for a new assignment. It then fails that launch. " +
        "A new assignment retries a reviewer that failed with `assigned_head_moved`, not one that failed otherwise. " +
        "On `DAEMON_STOPPING`, the assignment is recorded but the retry did not start. Assign again after the daemon returns. " +
        "On `HEAD_NOT_CURRENT`, assign the head GitHub reports. On `GITHUB_UNREAD` or `REVIEW_ASSIGNMENT_STALE`, read the pull request and issue again before assigning. " +
        "The next assignment replaces the old one. A next change of the issue clears it.\n" +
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
        "Before requesting, read the issue and note `locator.sandbox.podUid`. Use `read_state` as controller or `read_record` as architect. Push work you can save. " +
        "Legion asks affected roles to push and answer `ready_for_update`. " +
        "The round can end early if all roles answer, no turn runs and their latest reports show no background work. " +
        "Legion checks the workspace at the end of the round, even if some roles did not answer.\n" +
        "  - Use this response's `reasons`, even if `opened` is false and the round was already open. " +
        "A failed read or work missing from origin normally keeps the pod. " +
        "If the reasons start with `[breaks the pod]`, an ordinary read can fail or find work and the round can still replace the pod. " +
        "A valid `confirm_pod_release` can also allow replacement when no reader can read the pod. Preserve work rather than relying on a failed read.\n" +
        "  - If a project pause stopped a role in the pod, replacement needs a clean read of every head on its disk. " +
        "Neither `[breaks the pod]` nor release confirmation bypasses that check. " +
        "An unused post-pause pod also needs a read of every head. If that read finds no reader, valid confirmation can permit release if no pause stop covers the pod. " +
        "The all-head check can keep the pod without notifying a worker. A notice to the controller can instead name launches waiting for the round.\n" +
        "  - Lift a suspension that you can lift, or ask the controller or operator to lift theirs. A suspension can hold the round beyond the deadline. " +
        "Legion sends `update-stalled` to the issue's architect. The round may still be waiting. " +
        "After it ends, read the full issue record again and compare the pod UID. " +
        "An unchanged UID means Legion kept the pod. The request result alone does not prove replacement.\n" +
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
        "- stop, retry, suspend and resume_agent, with fresh_session and compact, name an agent by issue and role. " +
        "When a role has multiple claims, add its claim token from read_state; the daemon refuses an ambiguous role. " +
        "These operations act on issue roles, not the controller. " +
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
        "- `resume`: End the project's pause, including one the operator started. Legion starts roles with pending work at its wake pace. " +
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
      // The writes the daemon applies at most once however often they arrive (handoff_complete,
      // sign_off, register_gate, register_plan, stop_task, escalate) wait out its restart until
      // the agent's abort.
      // The retry notice goes out once as a partial result, which Oh My Pi shows in its TUI and
      // RPC event stream; the model sees only the final result.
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
          // `ready_for_update` answers the pod's update message, and the worker then waits for its
          // process to be replaced rather than working, so the turn it ends after answering earns
          // no reminder (the `update-answered` input of `@legion/pi-shared/phase-stall`).
          if (operation === "ready_for_update") onUpdateAnswered(context);
          return jsonSuccess(answer);
        }
        assertOperationInput(parameters, operation);
        const client = daemon();
        if (active.kind === "controller") {
          // A controller session holds no claim, so it cannot reach `executePhaseOp`, which
          // mints from one. It answers the same values here: this build's package, version and
          // contract, and the contract the daemon states on the health route.
          if (operation === "read_build") {
            return jsonSuccess(await readBuild({ daemon: client, build: BUILD }));
          }
          if (operation === "read_state")
            return readState(await client.state(active.reader), parameters);
          if (isAgentAction(operation)) {
            // Validated whole before its grant is minted with the registration's secret. The
            // daemon decides which agents it reaches.
            const agent = namedAgent(parameters, operation);
            const { grantId } = await controllerGrant(active.sessionID);
            return await agentAction(client, operation, { grantId, ...agent });
          }
          // The project's pause and its resume name no issue: the daemon acts on its own project.
          // Each is validated whole before its grant is minted, and each answer is the daemon's
          // own: the pause it began, or the pause it ended with how many held rows it let out.
          if (operation === "pause") {
            const reason = requiredString(parameters, operation, "reason");
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.projectPause({ grantId, reason }));
          }
          if (operation === "resume") {
            const { grantId } = await controllerGrant(active.sessionID);
            return jsonSuccess(await client.projectResume({ grantId }));
          }
          // The P0 bound's set and clear name no issue either, and are validated whole before the
          // grant is minted; each answer is the daemon's own: the bound in force after the change.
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
          // The replay and the discard of the intake's give-ups name no issue either. Each is
          // validated whole, its selection and the discard's reason, before its grant is minted,
          // and each answer is the daemon's own: each record the replay took with how it ended and
          // how many are left, or the ids the discard closed.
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
          // A person's confirmation that the workspace of an issue pod may go, and the request for
          // the replacement of an issue's pod, each validated whole before the controller's grant
          // is minted.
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
          // set_status, validated whole before its grant is minted. Every other operation of the
          // controller's is answered above, so one that reaches here is named, never run as it.
          if (operation !== "set_status")
            throw new Error(`Unsupported legion operation: ${operation}`);
          const issue = requiredString(parameters, operation, "issue");
          const status = ISSUE_STATUSES.find((candidate) => candidate === parameters.status);
          if (status === undefined) {
            throw new Error(`set_status requires status ${ISSUE_STATUSES.join(", ")}`);
          }
          // The daemon writes the status at this sequence and refuses one that is missing or
          // below 1 (MISSING_FIELD), so such a call is refused here, before a grant is minted.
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
            // The gate is the tree root's, registered by the root's own architect, as the daemon
            // requires: anyone else is refused before a lookup could answer for the wrong issue.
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
            // The step the document is for; a deployment that gates one step takes the
            // registration without it, and one that gates several refuses it.
            const named = LegionGateRegisterRequest.shape.step.safeParse(parameters.step);
            if (!named.success) {
              throw new Error(`register_gate's step is one of ${DESIGN_GATE_STEPS.join(", ")}`);
            }
            const step = named.data;
            // A basis is checked whole before anything is read, Dispatch or the daemon.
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
              // A basis opens the step with no person's review of the root's own document, so a
              // question that document still puts to a person refuses the call here, with the
              // test `dispatch request-approval` makes, and the daemon is asked nothing.
              const own = await lookUpDocument("register_gate", issue, reference, () =>
                resolveIssueDocument(board, issue, reference)
              );
              await refuseOpenDecisionBlocks(board, own, OPEN_BLOCKS_UNDER_A_BASIS);
              artifactId = own.artifact.id;
              // A reference names its own issue, the ancestor's, which is where it is looked up, an
              // artifact id it carries as well as a slug: a document of another issue is refused,
              // naming the reference and the issue. A bare artifact id names no issue, and goes to
              // the daemon as it is.
              const ancestor = basis.document;
              const basisArtifactId =
                "id" in ancestor
                  ? ancestor.id
                  : await lookUpDocument("register_gate", ancestor.issue, ancestor.document, () =>
                      resolveIssueDocumentId(board, ancestor.issue, ancestor.document)
                    );
              basisFields = { basisArtifactId, basisVersion: basis.version, reason: basis.reason };
            }
            // The fact is keyed by the gate's issue, generation, step, document, version and
            // Dispatch sequence, and by its basis document, version and pending state; a repeat
            // after the sequence moved is a re-registration the gate absorbs.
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
            // The owner gives the plan of any issue of its tree, a child the daemon has not
            // recorded yet included; which issues those are is the daemon's to hold
            // (ISSUE_OUTSIDE_TREE), so the call is checked whole here and nothing more.
            const issue = requiredString(parameters, operation, "issue");
            const reference = requiredString(parameters, operation, "artifactId");
            const version = parameters.version;
            if (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1) {
              throw new Error("register_plan requires a positive integer version");
            }
            const artifactId = await documentIdOf("register_plan", dispatch, issue, reference);
            // The daemon judges every give against its store: a repeat of a registration it
            // applied is answered as taken while that version is in force, and writes nothing.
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
            // A repeat after a stop that landed finds the task stopped and changes nothing.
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
            // The reason is optional: one given is written into the task the restarted role is
            // given and into the daemon's own log line for the release, and a call that names
            // none is unchanged.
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
            // One id for every attempt of this call: the daemon queues one notice per architect
            // and id, so a retry across its restart sends the controller no second escalation.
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
            // A repeat after a sign-off that landed finds the issue out of accepting, at its task's next
            // step, in merging, or in retro on a run that started before this release, and changes nothing.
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
            // Checked whole before the grant is minted; the daemon holds who may take a report
            // back, and answers the withdrawal whole.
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
            // Validated whole before the architect's grant is minted. The daemon decides which
            // issue the architect owns, as for replace_pod.
            const agent = namedAgent(parameters, operation);
            const grantId = await mintClaimGrant(client, active);
            return await agentAction(client, operation, { grantId, ...agent });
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
