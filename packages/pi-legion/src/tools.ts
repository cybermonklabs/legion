import { isLegionRole, LEGION_ROLES, tokenAgent } from "@legion/contracts";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import {
  LEGION_PHASES,
  type LegionClaimRequest,
  type LegionGrant,
  type LegionIssue,
  LegionP0BoundNumber,
  type LegionState,
} from "@legion/contracts/legion-api";
import {
  LegionDaemonApiError,
  type LegionDaemonClient,
  type StateReader,
} from "@legion/pi-shared/daemon-client";
import type { PiApi, RegisteredTool, SessionContext, ToolResult } from "@legion/pi-shared/pi-types";
import { toolFailure, toolSuccess } from "@legion/pi-shared/tool-result";
import type { z } from "zod";
import pkg from "../package.json";

interface PluginBuild {
  readonly name: string;
  readonly version: string;
  readonly pluginContract: number;
}

function pluginBuildOf(
  manifest: PluginManifest & { readonly name: string; readonly version: string },
  from: string
): PluginBuild {
  return {
    name: manifest.name,
    version: manifest.version,
    pluginContract: daemonContract(manifest, from),
  };
}

const BUILD = pluginBuildOf(pkg, import.meta.dir);

export interface LegionControllerToolSession {
  readonly sessionID: string;
  readonly reader: StateReader;
}

const AGENT_ACTIONS = ["fresh_session", "compact", "stop", "retry"] as const;

type AgentAction = (typeof AGENT_ACTIONS)[number];

const isAgentAction = (operation: string): operation is AgentAction =>
  (AGENT_ACTIONS as readonly string[]).includes(operation);

const AGENT_FIELDS = ["claim"] as const;

const OPERATIONS: readonly string[] = [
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
];

const OPERATION_FIELDS: Readonly<Record<string, readonly string[]>> = {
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

const unknownFieldsRefusal = (
  op: string,
  refused: readonly string[],
  takes: readonly string[]
): string =>
  [
    ...refused.map((field) => `${op} does not accept field "${field}"`),
    `it takes ${takes.length === 0 ? "none" : takes.join(", ")}`,
  ].join("; ");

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

async function readBuild(runtime: {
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
  return z.object({
    op: z.enum([...OPERATIONS]),
    issue: z.string().optional(),
    issues: z.array(z.string()).optional(),
    reason: z
      .string()
      .describe("Required for pause, set_p0_bound, clear_p0_bound and discard_give_up.")
      .optional(),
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

function assertOperationInput(parameters: Record<string, unknown>, operation: string): void {
  const fields = OPERATION_FIELDS[operation];
  if (fields === undefined) throw new Error(`Unsupported legion operation: ${operation}`);
  const refused = Object.keys(parameters).filter((name) => name !== "op" && !fields.includes(name));
  if (refused.length === 0) return;
  throw new Error(unknownFieldsRefusal(operation, refused, fields));
}

export function createLegionTool(deps: {
  readonly pi: PiApi;
  readonly daemon: () => LegionDaemonClient;
  readonly session: (context: SessionContext) => LegionControllerToolSession;
  readonly controllerGrant: (sessionId: string) => Promise<LegionGrant>;
}): RegisteredTool {
  const { pi, daemon, session, controllerGrant } = deps;
  return {
    name: "legion",
    label: "legion",
    description:
      "### Controller operations\n\n" +
      "read_build reports the package and version this process loaded and the API contract it supports. " +
      "Cite that version instead of the version at a path on disk. " +
      "If Legion cannot read the daemon's contract, `daemonContract` is null and `daemonContractNote` explains why.\n\n" +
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
    defaultInactive: true,
    parameters: toolSchema(pi),
    execute: async (_id, parameters, _signal, _onUpdate, context) => {
      try {
        const active = session(context);
        const operation = requiredString(parameters, "legion", "op");
        if (!OPERATIONS.includes(operation)) {
          throw new Error(`${operation} is not available to a controller session`);
        }
        assertOperationInput(parameters, operation);
        const client = daemon();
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
      } catch (error) {
        return toolFailure(error);
      }
    },
  };
}
