import { DESIGN_GATE_STEPS, zodSchemaApi } from "@legion/contracts";
import {
  COMMIT_ID_PATTERN,
  COMMIT_ID_RULE_WORDS,
} from "@legion/contracts/dispatch-tools-constants";
import {
  LEGION_PHASES,
  LegionGateRegisterRequest,
  type LegionGrant,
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
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { parseDispatchRef } from "@legion/envoy-client/dispatch-owner";
import { messageFor } from "@legion/envoy-client/errors";
import type { z } from "zod";
import {
  LegionDaemonApiError,
  type LegionDaemonClient,
  retryWhileDaemonRestarts,
  type StateReader,
} from "./daemon-client";
import {
  type ClaimCapability,
  executePhaseOp,
  isPhaseOp,
  mintClaimGrant,
  PHASE_OPS,
  type PhaseOpField,
  type PhaseOpRuntime,
  phaseOpParameters,
  type RoleClaimCapability,
  readBuild,
  unknownFieldsRefusal,
} from "./legion-phase-ops";
import { stateSummary } from "./legion-state-summary";

/** The three sets of operations: every role is one of these to the `legion` tool. */
export type LegionToolRole = "architect" | "phase-worker" | "controller";

/** The set of operations of the role that a launch names in `LEGION_ROLE`. */
export const legionToolRole = (role: string): LegionToolRole =>
  role === "architect" || role === "controller" ? role : "phase-worker";

/** The operations each role has, on every agent program. */
export const ROLE_OPERATIONS: Readonly<Record<LegionToolRole, readonly string[]>> = {
  architect: [
    "register_gate",
    "register_plan",
    "stop_task",
    "release_children",
    "request_backward_move",
    "escalate",
    "sign_off",
    "report_defect",
    "submit_review",
    "withdraw_defect",
    "close_root",
    "rerun_child",
    "assign_review",
    "read_record",
    "handoff_complete",
    "ready_for_update",
    "declare_wait",
    "read_build",
  ],
  "phase-worker": PHASE_OPS,
  controller: [
    "read_build",
    "read_state",
    "set_status",
    "replace_pod",
    "confirm_pod_release",
    "fresh_session",
    "compact",
    "stop",
    "retry",
    "pause",
    "resume",
    "set_p0_bound",
    "clear_p0_bound",
    "replay_give_up",
    "discard_give_up",
  ],
};

type RoleOpField =
  | PhaseOpField
  | "artifactId"
  | "version"
  | "step"
  | "basis"
  | "basisVersion"
  | "issues"
  | "repo"
  | "status"
  | "sequence"
  | "phase"
  | "settings"
  | "claim"
  | "giveUp"
  | "consumer"
  | "throughSeq"
  | "bound"
  | "unbounded"
  | "pod_uid"
  | "confirmed_by"
  | "source";

/** The arguments of one call of the `legion` tool, before its operation checks them. */
export type RoleOpParameters = Readonly<Partial<Record<"op" | RoleOpField, unknown>>>;

const OPERATION_FIELDS: Readonly<Record<string, readonly RoleOpField[]>> = {
  register_gate: ["issue", "artifactId", "version", "step", "basis", "basisVersion", "reason"],
  register_plan: ["issue", "artifactId", "version"],
  stop_task: ["issue", "task"],
  release_children: ["issues"],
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
  fresh_session: ["claim"],
  compact: ["claim"],
  stop: ["claim"],
  retry: ["claim"],
  pause: ["reason"],
  resume: [],
  set_p0_bound: ["bound", "unbounded", "reason"],
  clear_p0_bound: ["reason"],
  replay_give_up: ["giveUp", "consumer", "throughSeq"],
  discard_give_up: ["giveUp", "consumer", "throughSeq", "reason"],
};

const REASON_REQUIRED = [
  "close_root",
  "request_backward_move",
  "escalate",
  "withdraw_defect",
  "pause",
  "set_p0_bound",
  "clear_p0_bound",
  "confirm_pod_release",
  "discard_give_up",
];

const ISSUE_STATUSES = ["todo", "backlog", "icebox"] as const;

const STATE_FILTERS = ["issue", "issues", "phase", "settings"] as const;

function reasonDescription(operations: ReadonlySet<string>): string {
  const required = REASON_REQUIRED.filter((operation) => operations.has(operation));
  return [
    `Required for ${required.slice(0, -1).join(", ")} and ${required.at(-1)}.`,
    ...(operations.has("register_gate")
      ? [
          "For register_gate, give reason with basis and basisVersion, or omit all three. For rerun_child, put the reason in a Dispatch comment on the child.",
        ]
      : []),
  ].join(" ");
}

function roleOpFields(
  zod: unknown,
  operations: ReadonlySet<string>
): Readonly<Record<RoleOpField, z.ZodType>> {
  const api = zodSchemaApi(zod);
  const phaseOp = phaseOpParameters(zod);
  return {
    issue: phaseOp.issue,
    artifactId: api
      .string()
      .describe(
        "Give the issue document's artifact ID, slug or filename. Use the gate document for register_gate and the plan for register_plan."
      )
      .optional(),
    version: api.number().optional(),
    step: api
      .enum(DESIGN_GATE_STEPS)
      .describe(
        "For register_gate, use criteria for Verification or spec for the primary document. If you omit step, Legion uses the only gated step, or spec when there is no gate. A spec-only deployment also accepts an explicit criteria registration."
      )
      .optional(),
    basis: api
      .string()
      .describe(
        "For register_gate, give the ancestor's document for the same step: dispatch://<KEY>/spec, dispatch://<KEY>/artifact/<slug> or its artifact ID."
      )
      .optional(),
    basisVersion: api
      .number()
      .describe(
        "For register_gate, give the ancestor document's latest version, even if Dispatch carries approval forward from an earlier version. The latest version must have current personal approval or an open request waiting for a person."
      )
      .optional(),
    issues: api.array(api.string()).optional(),
    task: api
      .string()
      .describe(
        "Give the plan_task block ID or default for the project's default steps. stop_task always requires task. For sign_off or request_backward_move, give task if several tasks have open steps or several are in accepting."
      )
      .optional(),
    to: phaseOp.to,
    reason: api.string().describe(reasonDescription(operations)).optional(),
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
    pull_request: api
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
    status: api.enum(ISSUE_STATUSES).optional(),
    sequence: api
      .number({ int: true, min: 1 })
      .describe(
        "For set_status, copy last_seq after your last write on the issue, including a label, comment or message. Read it immediately before the call with dispatch api --path /api/v1/issues/<KEY>. If that read fails, find the issue's last_seq with dispatch api --path '/api/v1/issues?project=<PROJECT>'."
      )
      .optional(),
    phase: api.enum(LEGION_PHASES).optional(),
    settings: api.boolean().optional(),
    claim: api
      .string()
      .describe("The agent token from `read_state`, required for an agent action")
      .optional(),
    giveUp: api
      .number()
      .describe(
        "Select one give-up by its positive integer ID from the intake-gave-up notice. Use this instead of consumer and throughSeq."
      )
      .optional(),
    consumer: api
      .string()
      .describe(
        "Select open give-ups for this intake consumer through throughSeq. Copy the consumer name from the read_state summary."
      )
      .optional(),
    throughSeq: api
      .number()
      .describe(
        "With consumer, give the highest stream sequence to include. Use that consumer's newest seq from read_state to select all its open give-ups."
      )
      .optional(),
    bound: api
      .number()
      .describe("For set_p0_bound, give a whole number from 1 to 2147483647 instead of unbounded.")
      .optional(),
    unbounded: api
      .boolean()
      .describe(
        "For set_p0_bound, use true instead of bound to remove the limit on P0 slots, even if legion.yaml sets one."
      )
      .optional(),
    pod_uid: api
      .string()
      .describe(
        "For confirm_pod_release, copy the exact pod UID from the workspace-no-reader notice and the person's answer."
      )
      .optional(),
    confirmed_by: api
      .string()
      .describe(
        "For confirm_pod_release, name the person who answered Done on the Dispatch ask for that pod UID."
      )
      .optional(),
    source: api
      .string()
      .describe(
        "For confirm_pod_release, give the reference to the person's answer, such as dispatch://<KEY>/ask/<id>."
      )
      .optional(),
    repo: api
      .string()
      .describe(
        "For assign_review, give the reviewer's issue repository as owner/name. It must contain the pull request."
      )
      .optional(),
  };
}

/** Each field the operations of `roles` take, built with the host's own Zod. */
export function roleToolFields(
  zod: unknown,
  roles: readonly LegionToolRole[]
): Readonly<Record<string, z.ZodType>> {
  const operations = new Set(roles.flatMap((role) => ROLE_OPERATIONS[role]));
  const own = new Set<string>(
    [...operations].flatMap((operation) => OPERATION_FIELDS[operation] ?? [])
  );
  const phase: Readonly<Record<string, z.ZodType>> = roles.every((role) => role === "controller")
    ? {}
    : phaseOpParameters(zod);
  const fields: Record<string, z.ZodType> = {};
  for (const [name, described] of Object.entries(roleOpFields(zod, operations))) {
    const field = own.has(name) ? described : phase[name];
    if (field !== undefined) fields[name] = field;
  }
  return fields;
}

function requiredString(
  parameters: RoleOpParameters,
  operation: string,
  name: "op" | RoleOpField
): string {
  const value = parameters[name];
  if (typeof value !== "string" || value.trim() === "")
    throw new Error(`${operation} requires ${name}`);
  return value;
}

const isWholeFromOne = (value: unknown): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 1;

function giveUpSelection(
  parameters: RoleOpParameters,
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

function namedTask(parameters: RoleOpParameters, operation: string): { readonly task?: string } {
  return parameters.task === undefined
    ? {}
    : { task: requiredString(parameters, operation, "task") };
}

function assertOperationInput(parameters: RoleOpParameters, operation: string): void {
  const fields = OPERATION_FIELDS[operation];
  if (fields === undefined) throw new Error(`Unsupported legion operation: ${operation}`);
  const refused = Object.keys(parameters).filter(
    (name) => name !== "op" && !(fields as readonly string[]).includes(name)
  );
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
  parameters: RoleOpParameters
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

/** What a call acts as: a claim on an issue, or the project's controller. */
export type RoleOpSession =
  | { readonly kind: "architect" | "phase-worker"; readonly claim: ClaimCapability }
  | {
      readonly kind: "controller";
      readonly reader: StateReader;
      readonly grant: () => Promise<LegionGrant>;
    };

/** The session that a role's registered claim acts as. */
export function roleOpSession(
  daemon: LegionDaemonClient,
  claim: RoleClaimCapability
): RoleOpSession {
  if (claim.issue !== undefined) {
    return { kind: claim.role === "architect" ? "architect" : "phase-worker", claim };
  }
  const { sessionID: sessionId, secret, claimToken } = claim;
  return {
    kind: "controller",
    reader: { claimToken, secret },
    grant: () => daemon.controllerGrant({ sessionId, secret }),
  };
}

export interface RoleOpRuntime extends Omit<PhaseOpRuntime, "claim"> {
  readonly session: RoleOpSession;
  readonly dispatch: () => Promise<DispatchClient | undefined>;
}

/** An operation's answer: the daemon's fields, or the text of a summary. */
export type RoleOpAnswer = string | Readonly<Record<string, unknown>>;

/** Run one operation of the `legion` tool as the session's role. */
export async function executeRoleOp(
  runtime: RoleOpRuntime,
  parameters: RoleOpParameters
): Promise<RoleOpAnswer> {
  const { session } = runtime;
  const operation = requiredString(parameters, "legion", "op");
  if (!ROLE_OPERATIONS[session.kind].includes(operation)) {
    throw new Error(
      `${operation} is not available to ${session.kind === "architect" ? "an" : "a"} ${session.kind} session`
    );
  }
  if (session.kind !== "controller" && isPhaseOp(operation)) {
    return executePhaseOp({ ...runtime, claim: session.claim }, parameters);
  }
  assertOperationInput(parameters, operation);
  return session.kind === "controller"
    ? executeControllerOp(runtime, session, operation, parameters)
    : executeArchitectOp(runtime, session.claim, operation, parameters);
}

function readState(state: LegionState, parameters: RoleOpParameters): RoleOpAnswer {
  const named = STATE_FILTERS.filter((filter) => parameters[filter] !== undefined);
  if (named.length === 0) return stateSummary(state);
  if (named.length > 1) {
    throw new Error(
      `read_state takes one of ${STATE_FILTERS.join(", ")}, not ${named.join(" and ")}`
    );
  }
  if (named[0] === "settings") {
    if (parameters.settings !== true) throw new Error("read_state's settings is true");
    return { settings: state.settings };
  }
  if (named[0] === "phase") {
    const phase = LEGION_PHASES.find((candidate) => candidate === parameters.phase);
    if (phase === undefined) {
      throw new Error(`read_state's phase is one of ${LEGION_PHASES.join(", ")}`);
    }
    const selected = Object.entries(state.issues).filter(([, issue]) => issue.phase === phase);
    return { issues: Object.fromEntries(selected) };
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
  return { issues: Object.fromEntries(records) };
}

async function executeControllerOp(
  { daemon, build }: RoleOpRuntime,
  { reader, grant }: Extract<RoleOpSession, { kind: "controller" }>,
  operation: string,
  parameters: RoleOpParameters
): Promise<RoleOpAnswer> {
  switch (operation) {
    case "read_build":
      return readBuild({ daemon, build });
    case "read_state":
      return readState(await daemon.state(reader), parameters);
    case "compact":
    case "fresh_session":
    case "stop":
    case "retry": {
      const claim = requiredString(parameters, operation, "claim");
      const { grantId } = await grant();
      const act = {
        compact: daemon.compact,
        fresh_session: daemon.freshSession,
        stop: daemon.stopAgent,
        retry: daemon.retryAgent,
      }[operation];
      return act({ grantId, claim });
    }
    case "pause": {
      const reason = requiredString(parameters, operation, "reason");
      const { grantId } = await grant();
      return daemon.projectPause({ grantId, reason });
    }
    case "resume": {
      const { grantId } = await grant();
      return daemon.projectResume({ grantId });
    }
    case "clear_p0_bound": {
      const reason = requiredString(parameters, operation, "reason");
      const { grantId } = await grant();
      return daemon.p0BoundClear({ grantId, reason });
    }
    case "set_p0_bound": {
      const reason = requiredString(parameters, operation, "reason");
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
      const { grantId } = await grant();
      return daemon.p0Bound(
        checked === undefined
          ? { grantId, unbounded: true, reason }
          : { grantId, bound: checked.data, reason }
      );
    }
    case "replay_give_up": {
      const selection = giveUpSelection(parameters, operation);
      const { grantId } = await grant();
      return daemon.intakeReplay({ grantId, ...selection });
    }
    case "discard_give_up": {
      const selection = giveUpSelection(parameters, operation);
      const reason = requiredString(parameters, operation, "reason");
      const { grantId } = await grant();
      return daemon.intakeDiscard({ grantId, ...selection, reason });
    }
    case "confirm_pod_release": {
      const request = {
        issue: requiredString(parameters, operation, "issue"),
        podUid: requiredString(parameters, operation, "pod_uid"),
        reason: requiredString(parameters, operation, "reason"),
        confirmedBy: requiredString(parameters, operation, "confirmed_by"),
        source: requiredString(parameters, operation, "source"),
      };
      const { grantId } = await grant();
      try {
        return await daemon.podReleaseConfirmation({ grantId, ...request });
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
    case "replace_pod": {
      const issue = requiredString(parameters, operation, "issue");
      const { grantId } = await grant();
      return daemon.issuePodUpdate({ grantId, issue });
    }
    case "set_status": {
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
      const { grantId } = await grant();
      await daemon.issueStatus({ grantId, issue, status, expectedSequence: sequence });
      return {};
    }
    default:
      throw new Error(`Unsupported legion operation: ${operation}`);
  }
}

async function executeArchitectOp(
  { daemon, dispatch, restart }: RoleOpRuntime,
  claim: ClaimCapability,
  operation: string,
  parameters: RoleOpParameters
): Promise<RoleOpAnswer> {
  switch (operation) {
    case "register_gate": {
      const parsedVersion = LegionGateRegisterRequest.shape.version.safeParse(parameters.version);
      if (!parsedVersion.success) {
        throw new Error("register_gate requires a positive integer version");
      }
      const version = parsedVersion.data;
      const issue = requiredString(parameters, operation, "issue");
      if (claim.issue !== claim.tree) {
        throw new Error(
          `the design gate belongs to the tree root ${claim.tree}; its root architect registers it`
        );
      }
      if (issue !== claim.issue) {
        throw new Error(
          `the design gate belongs to the tree root ${claim.tree}; register it there`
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
      let basisFields: { basisArtifactId?: string; basisVersion?: number; reason?: string } = {};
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
          daemon.gateRegister({
            grantId: await mintClaimGrant(daemon, claim),
            issue,
            artifactId,
            version,
            ...(step === undefined ? {} : { step }),
            ...basisFields,
          }),
        restart
      );
      return {};
    }
    case "register_plan": {
      const issue = requiredString(parameters, operation, "issue");
      const reference = requiredString(parameters, operation, "artifactId");
      const version = parameters.version;
      if (!isWholeFromOne(version)) {
        throw new Error("register_plan requires a positive integer version");
      }
      const artifactId = await documentIdOf("register_plan", dispatch, issue, reference);
      return retryWhileDaemonRestarts(
        "register_plan",
        async () =>
          daemon.planRegister({
            grantId: await mintClaimGrant(daemon, claim),
            issue,
            artifactId,
            version,
          }),
        restart
      );
    }
    case "stop_task": {
      const issue = requiredString(parameters, operation, "issue");
      const task = requiredString(parameters, operation, "task");
      await retryWhileDaemonRestarts(
        "stop_task",
        async () => daemon.taskStop({ grantId: await mintClaimGrant(daemon, claim), issue, task }),
        restart
      );
      return {};
    }
    case "release_children": {
      const issues = parameters.issues;
      if (!Array.isArray(issues) || !issues.every((issue) => typeof issue === "string")) {
        throw new Error("release_children requires issues");
      }
      const grantId = await mintClaimGrant(daemon, claim);
      return daemon.waveRelease({ grantId, issues });
    }
    case "escalate": {
      const reason = requiredString(parameters, operation, "reason");
      const requestId = crypto.randomUUID();
      await retryWhileDaemonRestarts(
        "escalate",
        async () =>
          daemon.escalate({ grantId: await mintClaimGrant(daemon, claim), requestId, reason }),
        restart
      );
      return {};
    }
    case "sign_off": {
      const issue = requiredString(parameters, operation, "issue");
      const task = namedTask(parameters, operation);
      await retryWhileDaemonRestarts(
        "sign_off",
        async () =>
          daemon.signOff({ grantId: await mintClaimGrant(daemon, claim), issue, ...task }),
        restart
      );
      return {};
    }
    case "withdraw_defect": {
      const issue = requiredString(parameters, operation, "issue");
      const defect = requiredString(parameters, operation, "defect");
      const reason = requiredString(parameters, operation, "reason");
      const grantId = await mintClaimGrant(daemon, claim);
      return daemon.withdrawDefect({ grantId, issue, defect, reason });
    }
    case "close_root": {
      const grantId = await mintClaimGrant(daemon, claim);
      await daemon.rootClose({
        grantId,
        issue: requiredString(parameters, operation, "issue"),
        reason: requiredString(parameters, operation, "reason"),
      });
      return {};
    }
    case "rerun_child": {
      const grantId = await mintClaimGrant(daemon, claim);
      await daemon.childRerun({ grantId, issue: requiredString(parameters, operation, "issue") });
      return {};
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
      await daemon.reviewAssign({
        grantId: await mintClaimGrant(daemon, claim),
        issue,
        repo,
        pullRequest,
        head,
      });
      return {};
    }
    default:
      throw new Error(`Unsupported legion operation: ${operation}`);
  }
}
