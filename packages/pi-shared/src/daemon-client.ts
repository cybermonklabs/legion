import {
  LegionAgentActionResponse,
  LegionClaimRequest,
  LegionCompactResponse,
  LegionControllerGrantRequest,
  LegionControllerRegisterResponse,
  type LegionControllerRegistration,
  LegionErrorResponse,
  LegionFreshSessionResponse,
  LegionGrantResponse,
  type LegionHealth,
  LegionHealthResponse,
  LegionIntakeDiscardRequest,
  LegionIntakeDiscardResponse,
  LegionIntakeReplayRequest,
  LegionIntakeReplayResponse,
  LegionP0BoundResponse,
  LegionPodUpdateRequest,
  LegionPodUpdateResponse,
  LegionProjectP0BoundClearRequest,
  LegionProjectP0BoundRequest,
  LegionProjectPauseRequest,
  LegionProjectPauseResponse,
  LegionProjectResumeRequest,
  LegionProjectResumeResponse,
  type LegionReadyRequest,
  type LegionState,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import type { z } from "zod";

export interface RegisterInput {
  readonly bootToken: string;
  readonly sessionId: string;
  readonly ompSessionFile: string;
  readonly agentId: string;
  readonly pluginContract: number;
}

export interface StateReader {
  readonly claimToken: string;
  readonly secret: string;
}

export interface LegionDaemonClient {
  readonly state: (reader: StateReader) => Promise<LegionState>;
  readonly health: () => Promise<LegionHealth>;
  readonly daemonContract: () => Promise<number | undefined>;
  readonly registerController: (input: RegisterInput) => Promise<LegionControllerRegistration>;
  readonly ready: (input: z.input<typeof LegionReadyRequest>) => Promise<void>;
  readonly controllerGrant: (
    input: z.input<typeof LegionControllerGrantRequest>
  ) => Promise<z.output<typeof LegionGrantResponse>>;
  readonly freshSession: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionFreshSessionResponse>>;
  readonly compact: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionCompactResponse>>;
  readonly stopAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly retryAgent: (
    input: z.input<typeof LegionClaimRequest>
  ) => Promise<z.output<typeof LegionAgentActionResponse>>;
  readonly issuePodUpdate: (
    input: z.input<typeof LegionPodUpdateRequest>
  ) => Promise<z.output<typeof LegionPodUpdateResponse>>;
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
}

export class LegionDaemonApiError extends Error {
  constructor(
    readonly method: string,
    readonly path: string,
    readonly status: number,
    readonly code: string | undefined,
    readonly detail: string,
    // The cause the daemon names beside `detail`. `detail` stays the refusal's own `error`.
    readonly reason?: string
  ) {
    super(
      `${method} ${path} failed with ${status}${code === undefined ? "" : ` ${code}`}: ${detail}${reason === undefined ? "" : ` (reason: ${reason})`}`
    );
    this.name = "LegionDaemonApiError";
  }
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
    readonly problem: string
  ) {
    super(
      `${method} ${path} answered ${status} with a body the daemon API contract does not describe: ${problem}. This build speaks daemon API contract ${pluginContract}.`
    );
    this.name = "LegionDaemonContractError";
  }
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
    reader?: StateReader
  ): Promise<{
    readonly status: number;
    readonly text: string;
    readonly daemonContract: number | undefined;
  }> => {
    const credential: Record<string, string> =
      reader === undefined
        ? {}
        : { Authorization: `Bearer ${reader.secret}`, [STATE_CLAIM_HEADER]: reader.claimToken };
    const response = await fetchFn(`${endpoint}${path}`, {
      method,
      headers: {
        [PLUGIN_CONTRACT_HEADER]: String(pluginContract),
        ...credential,
        ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      ...(path === "/legion/v1/claims/register" ? { redirect: "manual" } : {}),
    });
    const text = await response.text();
    const daemonContract = statedContract(response.headers);
    if (response.ok) return { status: response.status, text, daemonContract };
    const refusal = parseBody(LegionErrorResponse, text);
    if ("value" in refusal) {
      throw new LegionDaemonApiError(
        method,
        path,
        response.status,
        refusal.value.code,
        refusal.value.error,
        refusal.value.reason
      );
    }
    throw new LegionDaemonApiError(
      method,
      path,
      response.status,
      undefined,
      `${unreadableBody(text)} is not the daemon's refusal shape (${refusal.problem}). This build speaks daemon API contract ${pluginContract}.`
    );
  };

  const read = async <T>(
    method: "GET" | "POST",
    path: string,
    schema: z.ZodType<T>,
    body?: object,
    reader?: StateReader
  ): Promise<T> => {
    const { status, text } = await call(method, path, body, reader);
    const parsed = parseBody(schema, text);
    if ("problem" in parsed) {
      throw new LegionDaemonContractError(method, path, status, pluginContract, parsed.problem);
    }
    return parsed.value;
  };

  const post = <Input, Output>(
    path: string,
    request: z.ZodType<Input>,
    response: z.ZodType<Output>,
    body: Input
  ): Promise<Output> => read("POST", path, response, request.parse(body) as object);

  const acknowledge = async (path: string, body: object): Promise<void> => {
    const { status, text } = await call("POST", path, body);
    if (status !== 204 || text !== "") {
      throw new LegionDaemonContractError(
        "POST",
        path,
        status,
        pluginContract,
        "the route answers 204 with no body"
      );
    }
  };

  return {
    state: (reader) => read("GET", "/legion/v1/state", LegionStateResponse, undefined, reader),
    health: () => read("GET", "/healthz", LegionHealthResponse),
    daemonContract: async () => (await call("GET", "/healthz")).daemonContract,
    registerController: (input) =>
      read("POST", "/legion/v1/claims/register", LegionControllerRegisterResponse, input),
    ready: (input) => acknowledge("/legion/v1/claims/ready", input),
    controllerGrant: (input) =>
      post("/legion/v1/grants", LegionControllerGrantRequest, LegionGrantResponse, input),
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
    issuePodUpdate: (input) =>
      post("/legion/v1/issues/pod-update", LegionPodUpdateRequest, LegionPodUpdateResponse, input),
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
  };
}
