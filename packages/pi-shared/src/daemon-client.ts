import { mayHaveReachedServer, outage, retryAfterMs } from "@legion/contracts/http-status";
import {
  LEGION_POD_RELEASE_WARNING_HEADER,
  type LegionActivityRequest,
  LegionAgentActionResponse,
  LegionChildRequest,
  LegionClaimRequest,
  LegionCompactResponse,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  type LegionControllerRegistration,
  LegionDefectReportRequest,
  LegionDefectReportResponse,
  LegionDefectWithdrawRequest,
  LegionDefectWithdrawResponse,
  LegionEmptyResponse,
  LegionErrorResponse,
  LegionEscalateRequest,
  LegionFreshSessionResponse,
  LegionGateRegisterRequest,
  LegionGrantRequest,
  LegionGrantResponse,
  LegionHandoffCompleteRequest,
  LegionHandoffCompleteResponse,
  type LegionHealth,
  LegionHealthResponse,
  LegionIntakeDiscardRequest,
  LegionIntakeDiscardResponse,
  LegionIntakeReplayRequest,
  LegionIntakeReplayResponse,
  type LegionIssue,
  LegionIssueRecordResponse,
  LegionIssueStatusRequest,
  type LegionOwed,
  LegionOwedRequest,
  LegionOwedResponse,
  LegionP0BoundResponse,
  LegionPhaseBackwardRequest,
  LegionPhaseRetryRequest,
  LegionPlanRegisterRequest,
  LegionPlanRegisterResponse,
  LegionPodReleaseConfirmationRequest,
  LegionPodReleaseRecordsResponse,
  LegionPodUpdateRequest,
  LegionPodUpdateResponse,
  LegionProjectP0BoundClearRequest,
  LegionProjectP0BoundRequest,
  LegionProjectPauseRequest,
  LegionProjectPauseResponse,
  LegionProjectResumeRequest,
  LegionProjectResumeResponse,
  type LegionReadyForUpdateRequest,
  type LegionReadyRequest,
  LegionRegisterResponse,
  type LegionRegistration,
  LegionReleaseRecordsRequest,
  LegionReleaseRecordsResponse,
  LegionReviewAssignRequest,
  LegionReviewSubmitRequest,
  LegionReviewSubmitResponse,
  LegionRootCloseRequest,
  LegionSignOffRequest,
  LegionStallStoppedRequest,
  type LegionState,
  LegionStateResponse,
  LegionTaskStopRequest,
  LegionTurnOutcomeRequest,
  LegionTurnOutcomeResponse,
  LegionWaitNewsRequest,
  LegionWaitNewsResponse,
  LegionWaitRequest,
  LegionWaitResponse,
  LegionWaveReleaseRequest,
  LegionWaveReleaseResponse,
} from "@legion/contracts/legion-api";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";

const DefectTarget = z.object({
  issue: z.string().trim().min(1),
  defect: z.string().trim().min(1),
});
const EngineDefectReport = DefectTarget.extend({
  evidence_link: z.url(),
  task_id: z.string().min(1).optional(),
  check: z.string().min(1).optional(),
}).strict();
export const DEFECT_WITHDRAW_REASONS = ["fixed", "invalid", "duplicate"] as const;
const EngineDefectWithdraw = DefectTarget.extend({
  defect: z.uuid(),
  reason: z.enum(DEFECT_WITHDRAW_REASONS),
}).strict();
const DefectReported = z.object({ defect_id: z.uuid(), obligation_id: z.uuid().nullable() });
const DefectWithdrawn = z.object({ state: z.literal("withdrawn") });

type A1DefectReport = z.input<typeof LegionDefectReportRequest>;
type A1DefectWithdraw = z.input<typeof LegionDefectWithdrawRequest>;

export interface DispatchDefectSession {
  readonly dispatch: DispatchClient;
  readonly env: NodeJS.ProcessEnv;
}

const DefectAuthority = z.object({
  run_epoch: z.int().nonnegative(),
  mode_epoch: z.int().nonnegative(),
  authority_epoch: z.int().nonnegative().nullable(),
});

function issueDefectsPath(issue: string): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}/defects`;
}

async function defectEnvelope({ dispatch, env }: DispatchDefectSession, issue: string) {
  const authority =
    env["LEGION_ROLE"] === "architect"
      ? await dispatch
          .readRoute(`/api/v2/issues/${encodeURIComponent(issue)}/work-record`)
          .then((answer) => DefectAuthority.parse("payload" in answer ? answer.payload : undefined))
      : DefectAuthority.parse({
          run_epoch: Number(env["LEGION_RUN_EPOCH"] || NaN),
          mode_epoch: Number(env["LEGION_MODE_EPOCH"] || NaN),
          authority_epoch: null,
        });
  const current = await dispatch.getIssue(issue);
  return {
    ...authority,
    request_id: crypto.randomUUID(),
    expected_revision: z.int().nonnegative().parse(current.last_seq),
  };
}

export interface RegisterInput {
  readonly bootToken: string;
  readonly sessionId: string;
  readonly ompSessionFile: string;
  readonly agentId: string;
  readonly pluginContract: number;
}

export type ReadyInput = z.input<typeof LegionReadyRequest>;

export type ReadyForUpdateInput = z.input<typeof LegionReadyForUpdateRequest>;

export interface ExitInput {
  readonly claimToken: string;
  readonly sessionId: string;
  readonly secret: string;
  readonly generation: number;
  readonly reason: string;
}

export type ActivityInput = z.input<typeof LegionActivityRequest>;

export type OwedInput = z.input<typeof LegionOwedRequest>;
export type WaitNewsInput = z.input<typeof LegionWaitNewsRequest>;

export interface StateReader {
  readonly claimToken: string;
  readonly secret: string;
}

export interface PodReleaseConfirmationResult {
  readonly records: z.output<typeof LegionPodReleaseRecordsResponse>;
  readonly warning: string | undefined;
}

export interface LegionDaemonClient {
  readonly state: (reader: StateReader) => Promise<LegionState>;
  readonly record: (
    issue: string,
    options: {
      readonly reader: StateReader;
      readonly claim?: string;
      readonly signal?: AbortSignal;
    }
  ) => Promise<LegionIssue | undefined>;
  readonly health: (options?: { readonly signal?: AbortSignal }) => Promise<LegionHealth>;
  readonly daemonContract: (options?: {
    readonly signal?: AbortSignal;
  }) => Promise<number | undefined>;
  readonly register: (input: RegisterInput) => Promise<LegionRegistration>;
  readonly registerController: (input: RegisterInput) => Promise<LegionControllerRegistration>;
  readonly ready: (input: ReadyInput, options?: { readonly signal?: AbortSignal }) => Promise<void>;
  readonly readyForUpdate: (input: ReadyForUpdateInput) => Promise<void>;
  readonly declareWait: (
    input: z.input<typeof LegionWaitRequest>
  ) => Promise<z.output<typeof LegionWaitResponse>>;
  readonly waitNews: (
    input: z.input<typeof LegionWaitNewsRequest>,
    options?: { readonly signal?: AbortSignal }
  ) => Promise<z.output<typeof LegionWaitNewsResponse>>;
  readonly exit: (input: ExitInput) => Promise<void>;
  readonly turnOutcome: (
    input: z.input<typeof LegionTurnOutcomeRequest>
  ) => Promise<z.output<typeof LegionTurnOutcomeResponse> | undefined>;
  readonly activity: (
    input: ActivityInput,
    options?: { readonly signal?: AbortSignal }
  ) => Promise<void>;
  readonly owed: (
    input: OwedInput,
    options?: { readonly signal?: AbortSignal }
  ) => Promise<LegionOwed>;
  readonly releaseRecords: (
    input: z.input<typeof LegionReleaseRecordsRequest>
  ) => Promise<z.output<typeof LegionReleaseRecordsResponse>>;
  readonly grant: (
    input: z.input<typeof LegionGrantRequest>
  ) => Promise<z.output<typeof LegionGrantResponse>>;
  readonly controllerGrant: (
    input: z.input<typeof LegionControllerGrantRequest>
  ) => Promise<z.output<typeof LegionGrantResponse>>;
  readonly handoffComplete: (
    input: z.input<typeof LegionHandoffCompleteRequest>
  ) => Promise<z.output<typeof LegionHandoffCompleteResponse>>;
  readonly reviewSubmit: (
    input: z.input<typeof LegionReviewSubmitRequest>
  ) => Promise<z.output<typeof LegionReviewSubmitResponse>>;
  readonly issueStatus: (
    input: z.input<typeof LegionIssueStatusRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly freshSession: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionFreshSessionResponse>>;
  readonly gateRegister: (
    input: z.input<typeof LegionGateRegisterRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly compact: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionCompactResponse>>;
  readonly stopAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly retryAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly suspendAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly resumeAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly issuePodUpdate: (
    input: z.input<typeof LegionPodUpdateRequest>
  ) => Promise<z.output<typeof LegionPodUpdateResponse>>;
  readonly controllerNotice: (
    input: z.input<typeof LegionControllerNoticeRequest>
  ) => Promise<z.output<typeof LegionControllerNoticeResponse>>;
  readonly podReleaseConfirmation: (
    input: z.input<typeof LegionPodReleaseConfirmationRequest>
  ) => Promise<PodReleaseConfirmationResult>;
  readonly projectPause: (
    input: z.input<typeof LegionProjectPauseRequest>
  ) => Promise<z.output<typeof LegionProjectPauseResponse>>;
  readonly projectResume: (
    input: z.input<typeof LegionProjectResumeRequest>
  ) => Promise<z.output<typeof LegionProjectResumeResponse>>;
  readonly p0Bound: (
    input: z.input<typeof LegionProjectP0BoundRequest>
  ) => Promise<z.output<typeof LegionP0BoundResponse>>;
  readonly p0BoundClear: (
    input: z.input<typeof LegionProjectP0BoundClearRequest>
  ) => Promise<z.output<typeof LegionP0BoundResponse>>;
  readonly intakeReplay: (
    input: z.input<typeof LegionIntakeReplayRequest>
  ) => Promise<z.output<typeof LegionIntakeReplayResponse>>;
  readonly intakeDiscard: (
    input: z.input<typeof LegionIntakeDiscardRequest>
  ) => Promise<z.output<typeof LegionIntakeDiscardResponse>>;
  readonly waveRelease: (
    input: z.input<typeof LegionWaveReleaseRequest>
  ) => Promise<z.output<typeof LegionWaveReleaseResponse>>;
  readonly phaseBackward: (
    input: z.input<typeof LegionPhaseBackwardRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly phaseRetry: (
    input: z.input<typeof LegionPhaseRetryRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly escalate: (
    input: z.input<typeof LegionEscalateRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly stallStopped: (
    input: z.input<typeof LegionStallStoppedRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly signOff: (
    input: z.input<typeof LegionSignOffRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly reportDefect: {
    (input: A1DefectReport): Promise<z.output<typeof LegionDefectReportResponse>>;
    (input: unknown, session: DispatchDefectSession): Promise<z.output<typeof DefectReported>>;
  };
  readonly withdrawDefect: {
    (input: A1DefectWithdraw): Promise<z.output<typeof LegionDefectWithdrawResponse>>;
    (input: unknown, session: DispatchDefectSession): Promise<z.output<typeof DefectWithdrawn>>;
  };
  readonly rootClose: (
    input: z.input<typeof LegionRootCloseRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly childRerun: (
    input: z.input<typeof LegionChildRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly reviewAssign: (
    input: z.input<typeof LegionReviewAssignRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
  readonly planRegister: (
    input: z.input<typeof LegionPlanRegisterRequest>
  ) => Promise<z.output<typeof LegionPlanRegisterResponse>>;
  readonly taskStop: (
    input: z.input<typeof LegionTaskStopRequest>
  ) => Promise<z.output<typeof LegionEmptyResponse>>;
}

export class LegionDaemonApiError extends Error {
  constructor(
    readonly method: string,
    readonly path: string,
    readonly status: number,
    readonly code: string | undefined,
    readonly detail: string,
    readonly refusalShape: boolean,
    readonly retryAfterMs: number
  ) {
    super(
      `${method} ${path} failed with ${status}${code === undefined ? "" : ` ${code}`}: ${detail}`
    );
    this.name = "LegionDaemonApiError";
  }
}

export function routeNotServed(error: unknown): boolean {
  return (
    error instanceof LegionDaemonApiError &&
    error.status === 404 &&
    error.code === undefined &&
    error.refusalShape
  );
}

function retiredClaimRefusal(error: unknown): boolean {
  return (
    error instanceof LegionDaemonApiError && error.status === 409 && error.code === "CLAIM_RETIRED"
  );
}

function contractStanding(mine: number, daemon: number | undefined): string {
  if (daemon === undefined) {
    return `This build speaks daemon API contract ${mine}. The daemon stated no contract, so this build cannot say which side is behind.`;
  }
  if (mine < daemon) {
    return `This build speaks daemon API contract ${mine}. The daemon speaks ${daemon}. This process is behind the daemon and waits for its replacement.`;
  }
  if (mine > daemon) {
    return `This build speaks daemon API contract ${mine}. The daemon speaks ${daemon}. The daemon is older than this build.`;
  }
  return `This build speaks daemon API contract ${mine}. The daemon speaks ${daemon}. Neither side is behind.`;
}

function unreadableBody(text: string): string {
  return `a body of ${new TextEncoder().encode(text).length} bytes`;
}

export class LegionDaemonContractError extends Error {
  constructor(
    readonly method: string,
    readonly path: string,
    readonly status: number,
    readonly pluginContract: number,
    readonly daemonContract: number | undefined,
    readonly problem: string
  ) {
    super(
      `${method} ${path} answered ${status} with a body the daemon API contract does not describe: ${problem}. ${contractStanding(pluginContract, daemonContract)}`
    );
    this.name = "LegionDaemonContractError";
  }
}

const READY_RETRY_ATTEMPTS = 3;
const READY_RETRY_DELAY_MS = 1_000;
const READY_RETRY_AFTER_MAX_MS = 30_000;

function isNetworkOrTimeoutError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  if (error.name === "NetworkError" || error.name === "TimeoutError") return true;

  const code = "code" in error && typeof error.code === "string" ? error.code : undefined;
  return (
    code === "ConnectionRefused" ||
    code === "ConnectionTimeout" ||
    code === "FailedToOpenSocket" ||
    code === "EAI_AGAIN" ||
    code === "ECONNREFUSED" ||
    code === "ECONNRESET" ||
    code === "EHOSTUNREACH" ||
    code === "ENETUNREACH" ||
    code === "ENOTFOUND" ||
    code === "ETIMEDOUT" ||
    (error instanceof TypeError &&
      (error.message === "Failed to fetch" || error.message === "fetch failed"))
  );
}

export async function callReadyWithRetry(
  label: string,
  call: () => Promise<void>,
  host: { readonly log: (line: string) => void; readonly signal?: AbortSignal | undefined },
  sleep: (ms: number, signal: AbortSignal | undefined) => Promise<void> = (ms, signal) => {
    const waited = Promise.withResolvers<void>();
    const timer = setTimeout(waited.resolve, ms);
    const stop = (): void => {
      clearTimeout(timer);
      waited.resolve();
    };
    if (signal?.aborted === true) stop();
    else signal?.addEventListener("abort", stop, { once: true });
    return waited.promise.finally(() => signal?.removeEventListener("abort", stop));
  }
): Promise<void> {
  const { log, signal } = host;
  const stopped = (): boolean => signal?.aborted === true;
  for (let attempt = 1; ; attempt++) {
    try {
      await call();
      return;
    } catch (error) {
      const retryable =
        error instanceof LegionDaemonApiError
          ? outage(error.status)
          : isNetworkOrTimeoutError(error);
      if (!retryable || stopped()) throw error;
      if (attempt === READY_RETRY_ATTEMPTS) {
        log(`${label} failed after ${attempt} attempts: ${messageFor(error)}`);
        throw error;
      }
      const asked = error instanceof LegionDaemonApiError ? error.retryAfterMs : 0;
      const wait = Math.min(Math.max(READY_RETRY_DELAY_MS, asked), READY_RETRY_AFTER_MAX_MS);
      log(
        `${label} failed (attempt ${attempt}/${READY_RETRY_ATTEMPTS}), retrying in ${wait / 1_000} s: ${messageFor(error)}`
      );
      await sleep(wait, signal);
      if (stopped()) throw error;
    }
  }
}

export interface DaemonRestartRetry {
  readonly onRetrying?: (message: string) => void;
  readonly signal?: AbortSignal;
  readonly now?: () => number;
  readonly sleep?: (ms: number, signal?: AbortSignal) => Promise<void>;
}

export const DAEMON_RESTART_BUDGET_MS = 10 * 60_000;
const DAEMON_RESTART_FIRST_DELAY_MS = 500;
const DAEMON_RESTART_MAX_DELAY_MS = 30_000;

export function daemonUnreachable(error: unknown): "refused" | "dropped" | undefined {
  if (error instanceof LegionDaemonApiError) {
    if (error.refusalShape || !outage(error.status)) return undefined;
    return mayHaveReachedServer(error.status) ? "dropped" : "refused";
  }
  if (!(error instanceof Error)) return undefined;
  const code = "code" in error && typeof error.code === "string" ? error.code : undefined;
  if (
    code === "ConnectionRefused" ||
    code === "FailedToOpenSocket" ||
    code === "ECONNREFUSED" ||
    code === "ENOTFOUND" ||
    code === "EAI_AGAIN"
  ) {
    return "refused";
  }
  if (code === "ConnectionClosed" || code === "ECONNRESET" || code === "EPIPE") return "dropped";
  return error instanceof TypeError &&
    (error.message === "Failed to fetch" || error.message === "fetch failed")
    ? "dropped"
    : undefined;
}

export async function retryWhileDaemonRestarts<T>(
  label: string,
  call: () => Promise<T>,
  options: DaemonRestartRetry = {}
): Promise<T> {
  const { signal } = options;
  const now = options.now ?? Date.now;
  const sleep =
    options.sleep ??
    ((ms: number, abort?: AbortSignal) => {
      const wait = Promise.withResolvers<void>();
      const timer = setTimeout(wait.resolve, ms);
      abort?.addEventListener(
        "abort",
        () => {
          clearTimeout(timer);
          wait.resolve();
        },
        { once: true }
      );
      return wait.promise;
    });
  const deadline = now() + DAEMON_RESTART_BUDGET_MS;
  let delay = DAEMON_RESTART_FIRST_DELAY_MS;
  let told = false;
  let dropped = false;
  let lastFailure: unknown;
  for (;;) {
    if (signal?.aborted && lastFailure !== undefined) {
      throw new Error(
        `${label}: the Legion daemon was unreachable (${messageFor(lastFailure)}) and the call was aborted${dropped ? "; an attempt lost its connection before the daemon answered and may have been applied, so read the record before calling again" : "; call it again once the daemon is back"}`
      );
    }
    try {
      return await call();
    } catch (error) {
      const unreachable = daemonUnreachable(error);
      if (unreachable === undefined) {
        if (
          dropped &&
          (error instanceof LegionDaemonApiError || error instanceof LegionDaemonContractError)
        ) {
          error.message += ` (an earlier attempt of ${label} lost its connection before the daemon answered, and may have been applied: read_record of your own issue says whether it landed)`;
        }
        throw error;
      }
      lastFailure = error;
      dropped ||= unreachable === "dropped";
      const remaining = deadline - now();
      if (remaining <= 0) {
        throw new Error(
          `${label}: the Legion daemon was unreachable (${messageFor(error)}) and stayed so for ${DAEMON_RESTART_BUDGET_MS / 60_000} minutes${dropped ? "; an attempt lost its connection before the daemon answered and may have been applied, so read the record before calling again" : "; call it again once the daemon is back"}`
        );
      }
      if (!told && !signal?.aborted) {
        told = true;
        const message = `The Legion daemon is unreachable, most likely restarting (${messageFor(error)}); ${label} is being retried for up to ${DAEMON_RESTART_BUDGET_MS / 60_000} minutes.`;
        console.error(`[legion] ${message}`);
        options.onRetrying?.(message);
      }
      if (!signal?.aborted) await sleep(Math.min(delay, remaining), signal);
      delay = Math.min(delay * 2, DAEMON_RESTART_MAX_DELAY_MS);
    }
  }
}

export async function withBound<T>(
  work: (signal: AbortSignal) => Promise<T>,
  ms: number
): Promise<T> {
  const controller = new AbortController();
  const deadline = Promise.withResolvers<T>();
  const timer = setTimeout(() => {
    const late = new Error(`no answer within ${ms}ms`);
    deadline.reject(late);
    controller.abort(late);
  }, ms);
  try {
    return await Promise.race([work(controller.signal), deadline.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export async function withinBudget<T>(
  work: Promise<T>,
  ms: number,
  onDeadline: () => T
): Promise<T> {
  const deadline = Promise.withResolvers<T>();
  const timer = setTimeout(() => deadline.resolve(onDeadline()), ms);
  try {
    return await Promise.race([work, deadline.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export const FAILURE_LOG_INTERVAL_MS = 60 * 60 * 1000;

export function createFailureLogGate(now: () => number): (key: string) => boolean {
  const logged = new Map<string, number>();
  return (key) => {
    const at = now();
    const last = logged.get(key);
    if (last !== undefined && at - last < FAILURE_LOG_INTERVAL_MS) return false;
    logged.set(key, at);
    return true;
  };
}

function parseBody<T>(
  schema: z.ZodType<T>,
  body: string
): { readonly value: T } | { readonly problem: string } {
  let json: unknown;
  try {
    json = JSON.parse(body);
  } catch {
    return { problem: "not JSON" };
  }
  const parsed = schema.safeParse(json);
  if (parsed.success) return { value: parsed.data };
  return {
    problem: parsed.error.issues
      .map((issue) => `${issue.path.join(".") || "(root)"}: ${issue.message}`)
      .join("; "),
  };
}

export interface LegionDaemonClientOptions {
  readonly pluginContract: number;
  readonly fetch?: typeof fetch;
}

const PLUGIN_CONTRACT_HEADER = "Legion-Plugin-Contract";
const DAEMON_CONTRACT_HEADER = "Legion-Daemon-Contract";
const STATE_CLAIM_HEADER = "Legion-Claim";

function statedContract(headers: Headers): number | undefined {
  const stated = headers.get(DAEMON_CONTRACT_HEADER);
  if (stated === null) return undefined;
  const contract = Number(stated);
  return Number.isSafeInteger(contract) && contract > 0 ? contract : undefined;
}

export function createLegionDaemonClient(
  baseUrl: string,
  options: LegionDaemonClientOptions
): LegionDaemonClient {
  const endpoint = withoutTrailingSlashes(baseUrl);
  const pluginContract = options.pluginContract;
  const fetchFn = options.fetch ?? fetch;

  const call = async (
    method: "GET" | "POST",
    path: string,
    body?: object,
    signal?: AbortSignal,
    reader?: StateReader,
    query = ""
  ): Promise<{
    readonly status: number;
    readonly text: string;
    readonly headers: Headers;
    readonly daemonContract: number | undefined;
  }> => {
    const credential: Record<string, string> =
      reader === undefined
        ? {}
        : { Authorization: `Bearer ${reader.secret}`, [STATE_CLAIM_HEADER]: reader.claimToken };
    const response = await fetchFn(`${endpoint}${path}${query}`, {
      method,
      headers: {
        [PLUGIN_CONTRACT_HEADER]: String(pluginContract),
        ...credential,
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      ...(signal === undefined ? {} : { signal }),
    });
    const text = await response.text();
    const daemonContract = statedContract(response.headers);
    if (response.ok)
      return { status: response.status, text, headers: response.headers, daemonContract };
    const asked = retryAfterMs(response.headers);
    const refusal = parseBody(LegionErrorResponse, text);
    if ("value" in refusal) {
      throw new LegionDaemonApiError(
        method,
        path,
        response.status,
        refusal.value.code,
        refusal.value.error,
        true,
        asked
      );
    }
    throw new LegionDaemonApiError(
      method,
      path,
      response.status,
      undefined,
      `${unreadableBody(text)} is not the daemon's refusal shape (${refusal.problem}). ${contractStanding(pluginContract, daemonContract)}`,
      false,
      asked
    );
  };

  const readWithHeaders = async <T>(
    method: "GET" | "POST",
    path: string,
    schema: z.ZodType<T>,
    body?: object,
    signal?: AbortSignal,
    reader?: StateReader,
    query = ""
  ): Promise<{ readonly value: T; readonly headers: Headers }> => {
    const { status, text, headers, daemonContract } = await call(
      method,
      path,
      body,
      signal,
      reader,
      query
    );
    const parsed = parseBody(schema, text);
    if ("problem" in parsed) {
      throw new LegionDaemonContractError(
        method,
        path,
        status,
        pluginContract,
        daemonContract,
        parsed.problem
      );
    }
    return { value: parsed.value, headers };
  };

  const read = async <T>(
    method: "GET" | "POST",
    path: string,
    schema: z.ZodType<T>,
    body?: object,
    signal?: AbortSignal,
    reader?: StateReader,
    query = ""
  ): Promise<T> => (await readWithHeaders(method, path, schema, body, signal, reader, query)).value;

  const post = <Input, Output>(
    path: string,
    request: z.ZodType<Input>,
    response: z.ZodType<Output>,
    body: Input,
    signal?: AbortSignal
  ): Promise<Output> => read("POST", path, response, request.parse(body) as object, signal);

  const acknowledge = async (path: string, body: object, signal?: AbortSignal): Promise<void> => {
    const { status, text, daemonContract } = await call("POST", path, body, signal);
    if (status !== 204 || text !== "") {
      throw new LegionDaemonContractError(
        "POST",
        path,
        status,
        pluginContract,
        daemonContract,
        "the route answers 204 with no body"
      );
    }
  };

  const pendingDefects = new Map<string, Promise<string>>();
  async function sendDefect<T>(
    session: DispatchDefectSession,
    issue: string,
    path: string,
    fields: object,
    result: z.ZodType<T>
  ): Promise<T> {
    if (session.env["LEGION_ISSUE_MODE"] !== "a2") {
      throw new Error("Dispatch defect writes require an A2 session");
    }
    const key = JSON.stringify([path, fields]);
    let body = pendingDefects.get(key);
    if (body === undefined) {
      body = defectEnvelope(session, issue).then((envelope) =>
        JSON.stringify({ ...envelope, ...fields })
      );
      pendingDefects.set(key, body);
      void body.catch(() => pendingDefects.delete(key));
    }
    const response = await session.dispatch.sendRoute("POST", path, await body, {
      engineAnswer: true,
    });
    const receipt = z
      .discriminatedUnion("answer", [
        z.object({ answer: z.literal("committed"), result }),
        z.object({ answer: z.literal("refused"), reason: z.string() }),
      ])
      .parse("payload" in response ? response.payload : undefined);
    if (pendingDefects.get(key) === body) pendingDefects.delete(key);
    if (receipt.answer === "refused")
      throw new Error(`Dispatch refused the defect write: ${receipt.reason}`);
    return receipt.result;
  }

  function reportDefect(
    input: A1DefectReport
  ): Promise<z.output<typeof LegionDefectReportResponse>>;
  function reportDefect(
    input: unknown,
    session: DispatchDefectSession
  ): Promise<z.output<typeof DefectReported>>;
  function reportDefect(input: unknown, session?: DispatchDefectSession) {
    if (session === undefined) {
      return post(
        "/legion/v1/defects/report",
        LegionDefectReportRequest,
        LegionDefectReportResponse,
        input as A1DefectReport
      );
    }
    const { issue, defect, evidence_link, task_id, check } = EngineDefectReport.parse(input);
    const session_request_id =
      session.env["LEGION_ROLE"] === "architect"
        ? null
        : z.uuid().parse(session.env["LEGION_SESSION_REQUEST_ID"]);
    return sendDefect(
      session,
      issue,
      issueDefectsPath(issue),
      {
        summary: defect,
        evidence_link,
        task_id: task_id ?? null,
        check_id: check ?? null,
        session_request_id,
      },
      DefectReported
    );
  }

  function withdrawDefect(
    input: A1DefectWithdraw
  ): Promise<z.output<typeof LegionDefectWithdrawResponse>>;
  function withdrawDefect(
    input: unknown,
    session: DispatchDefectSession
  ): Promise<z.output<typeof DefectWithdrawn>>;
  function withdrawDefect(input: unknown, session?: DispatchDefectSession) {
    if (session === undefined) {
      return post(
        "/legion/v1/defects/withdraw",
        LegionDefectWithdrawRequest,
        LegionDefectWithdrawResponse,
        input as A1DefectWithdraw
      );
    }
    const { issue, defect, reason } = EngineDefectWithdraw.parse(input);
    return sendDefect(
      session,
      issue,
      `${issueDefectsPath(issue)}/${defect}/withdraw`,
      { reason },
      DefectWithdrawn
    );
  }

  return {
    state: (reader) =>
      read("GET", "/legion/v1/state", LegionStateResponse, undefined, undefined, reader),
    record: async (issue, reading) => {
      const query =
        reading?.claim === undefined ? "" : `?claim=${encodeURIComponent(reading.claim)}`;
      try {
        return await read(
          "GET",
          `/legion/v1/issues/${encodeURIComponent(issue)}/record`,
          LegionIssueRecordResponse,
          undefined,
          reading.signal,
          reading.reader,
          query
        );
      } catch (error) {
        if (
          error instanceof LegionDaemonApiError &&
          error.status === 404 &&
          error.code === "RECORD_NOT_FOUND"
        ) {
          return undefined;
        }
        throw error;
      }
    },
    health: (reading) => read("GET", "/healthz", LegionHealthResponse, undefined, reading?.signal),
    daemonContract: async (reading) =>
      (await call("GET", "/healthz", undefined, reading?.signal)).daemonContract,
    register: (input) => read("POST", "/legion/v1/claims/register", LegionRegisterResponse, input),
    registerController: (input) =>
      read("POST", "/legion/v1/claims/register", LegionControllerRegisterResponse, input),
    ready: (input, options) => acknowledge("/legion/v1/claims/ready", input, options?.signal),
    readyForUpdate: (input) => acknowledge("/legion/v1/claims/ready-for-update", input),
    exit: (input) => acknowledge("/legion/v1/claims/exit", input),
    turnOutcome: async (input) => {
      try {
        return await post(
          "/legion/v1/claims/turn-outcome",
          LegionTurnOutcomeRequest,
          LegionTurnOutcomeResponse,
          input
        );
      } catch (error) {
        if (retiredClaimRefusal(error)) return undefined;
        throw error;
      }
    },
    activity: async (input, options) => {
      try {
        await acknowledge("/legion/v1/claims/activity", input, options?.signal);
      } catch (error) {
        if (retiredClaimRefusal(error)) return;
        throw error;
      }
    },
    owed: async (input, options) =>
      post("/legion/v1/claims/owed", LegionOwedRequest, LegionOwedResponse, input, options?.signal),
    declareWait: (input) =>
      post("/legion/v1/claims/wait", LegionWaitRequest, LegionWaitResponse, input),
    waitNews: (input, options) =>
      post(
        "/legion/v1/claims/wait-news",
        LegionWaitNewsRequest,
        LegionWaitNewsResponse,
        input,
        options?.signal
      ),
    releaseRecords: (input) =>
      post(
        "/legion/v1/claims/release-records",
        LegionReleaseRecordsRequest,
        LegionReleaseRecordsResponse,
        input
      ),
    grant: (input) => post("/legion/v1/grants", LegionGrantRequest, LegionGrantResponse, input),
    controllerGrant: (input) =>
      post("/legion/v1/grants", LegionControllerGrantRequest, LegionGrantResponse, input),
    handoffComplete: (input) =>
      post(
        "/legion/v1/handoff/complete",
        LegionHandoffCompleteRequest,
        LegionHandoffCompleteResponse,
        input
      ),
    reviewSubmit: (input) =>
      post(
        "/legion/v1/reviews/submit",
        LegionReviewSubmitRequest,
        LegionReviewSubmitResponse,
        input
      ),
    issueStatus: (input) =>
      post("/legion/v1/issues/status", LegionIssueStatusRequest, LegionEmptyResponse, input),
    freshSession: (input) =>
      post(
        "/legion/v1/claims/fresh-session",
        LegionClaimRequest,
        LegionFreshSessionResponse,
        input
      ),
    compact: (input) =>
      post("/legion/v1/claims/compact", LegionClaimRequest, LegionCompactResponse, input),
    stopAgent: (input) =>
      post("/legion/v1/agents/stop", LegionClaimRequest, LegionAgentActionResponse, input),
    retryAgent: (input) =>
      post("/legion/v1/agents/retry", LegionClaimRequest, LegionAgentActionResponse, input),
    suspendAgent: (input) =>
      post("/legion/v1/agents/suspend", LegionClaimRequest, LegionAgentActionResponse, input),
    resumeAgent: (input) =>
      post("/legion/v1/agents/resume", LegionClaimRequest, LegionAgentActionResponse, input),
    issuePodUpdate: (input) =>
      post("/legion/v1/issues/pod-update", LegionPodUpdateRequest, LegionPodUpdateResponse, input),
    controllerNotice: (input) =>
      post(
        "/legion/v1/controller/notice",
        LegionControllerNoticeRequest,
        LegionControllerNoticeResponse,
        input
      ),
    podReleaseConfirmation: async (input) => {
      const { value: records, headers } = await readWithHeaders(
        "POST",
        "/legion/v1/issues/pod-release-confirmation",
        LegionPodReleaseRecordsResponse,
        LegionPodReleaseConfirmationRequest.parse(input)
      );
      return {
        records,
        warning: headers.get(LEGION_POD_RELEASE_WARNING_HEADER) ?? undefined,
      };
    },
    projectPause: (input) =>
      post(
        "/legion/v1/project/pause",
        LegionProjectPauseRequest,
        LegionProjectPauseResponse,
        input
      ),
    projectResume: (input) =>
      post(
        "/legion/v1/project/resume",
        LegionProjectResumeRequest,
        LegionProjectResumeResponse,
        input
      ),
    p0Bound: (input) =>
      post(
        "/legion/v1/project/p0-bound",
        LegionProjectP0BoundRequest,
        LegionP0BoundResponse,
        input
      ),
    p0BoundClear: (input) =>
      post(
        "/legion/v1/project/p0-bound/clear",
        LegionProjectP0BoundClearRequest,
        LegionP0BoundResponse,
        input
      ),
    intakeReplay: (input) =>
      post(
        "/legion/v1/intake/replay",
        LegionIntakeReplayRequest,
        LegionIntakeReplayResponse,
        input
      ),
    intakeDiscard: (input) =>
      post(
        "/legion/v1/intake/discard",
        LegionIntakeDiscardRequest,
        LegionIntakeDiscardResponse,
        input
      ),
    gateRegister: (input) =>
      post("/legion/v1/gates/register", LegionGateRegisterRequest, LegionEmptyResponse, input),
    waveRelease: (input) =>
      post("/legion/v1/waves/release", LegionWaveReleaseRequest, LegionWaveReleaseResponse, input),
    phaseBackward: (input) =>
      post("/legion/v1/phase/backward", LegionPhaseBackwardRequest, LegionEmptyResponse, input),
    phaseRetry: (input) =>
      post("/legion/v1/phase/retry", LegionPhaseRetryRequest, LegionEmptyResponse, input),
    escalate: (input) =>
      post("/legion/v1/escalations", LegionEscalateRequest, LegionEmptyResponse, input),
    stallStopped: (input) =>
      post("/legion/v1/stall/stopped", LegionStallStoppedRequest, LegionEmptyResponse, input),
    signOff: (input) =>
      post("/legion/v1/signoff", LegionSignOffRequest, LegionEmptyResponse, input),
    reportDefect,
    withdrawDefect,
    rootClose: (input) =>
      post("/legion/v1/roots/close", LegionRootCloseRequest, LegionEmptyResponse, input),
    childRerun: (input) =>
      post("/legion/v1/children/rerun", LegionChildRequest, LegionEmptyResponse, input),
    reviewAssign: (input) =>
      post("/legion/v1/reviews/assign", LegionReviewAssignRequest, LegionEmptyResponse, input),
    planRegister: (input) =>
      post(
        "/legion/v1/plans/register",
        LegionPlanRegisterRequest,
        LegionPlanRegisterResponse,
        input
      ),
    taskStop: (input) =>
      post("/legion/v1/tasks/stop", LegionTaskStopRequest, LegionEmptyResponse, input),
  };
}
