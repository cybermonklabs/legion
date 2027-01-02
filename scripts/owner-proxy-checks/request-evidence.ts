import { IDEMPOTENCY_KEY_PATTERN } from "../../packages/contracts/src/dispatch-api-limits";
import { ISSUE_KEY_PATTERN } from "../../packages/contracts/src/dispatch-block-ref";
import { dispatchAsks, dispatchIdentity, dispatchLog, type Row, time } from "./record-model";

export type Service = "dispatch" | "github" | "broker";

export const dispatchAnswersRoute = "/api/v2/answers";
const dispatchAskStateRoute = "/api/v2/asks/{id}/state";
export const dispatchArtifactReviewRoute = "/api/v2/artifacts/{id}/reviews";
const historicalDispatchAnswerRoute = "/api/v1/asks/{id}/answer";
const dispatchCommentsRoute = "/api/v2/comments";
const dispatchArtifactsRoute = "/api/v2/artifacts";
const commentTargets = ["issue", "artifact", "agent", "reply_to", "ask"] as const;
type DispatchAnswerOutcome = "answered" | "approved" | "changes_requested";
interface DispatchAnswerRequest {
  item: string;
  outcome: DispatchAnswerOutcome;
  artifactVersion?: number;
}
export const githubReviewRoute = "/repos/{repository}/pulls/{number}/reviews";
export const githubPendingDeploymentsRoute =
  "/repos/{repository}/actions/runs/{id}/pending_deployments";
const dispatchInboxV2Route = "/api/v2/me/inbox";
const inboxEntryTypes = ["question", "approval", "decision", "thread"] as const;
const githubWorkflowRunStatuses = {
  completed: true,
  in_progress: true,
  pending: true,
  queued: true,
  requested: true,
  waiting: true,
} as const;

export interface EvidenceNames {
  projects: ReadonlySet<string>;
  repositories: ReadonlySet<string>;
  brokerSecrets: ReadonlyMap<string, string>;
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const decimal = /^(?:0|[1-9][0-9]{0,19})$/;
const githubRequestId = /^(?:[0-9a-f]{1,16}:){3,5}[0-9a-f]{1,16}$/i;

export function judgeSessionId(value: unknown) {
  return typeof value === "string" && uuid.test(value) ? value : null;
}

export function canonicalReviewId(value: unknown) {
  return typeof value === "string" && decimal.test(value) ? value : undefined;
}

export function canonicalEnvironmentId(value: unknown) {
  if (typeof value === "string" && value !== "0" && decimal.test(value)) return value;
}

export function canonicalRunAttempt(value: unknown) {
  if (typeof value === "number" && Number.isSafeInteger(value) && value > 0) return value;
}

export function canonicalDeploymentState(value: unknown) {
  if (value === "approved" || value === "rejected") return value;
}

export function workflowRunAttempt(value: unknown, expectedId: string, waiting: boolean) {
  const run = object(value);
  if (
    !run ||
    typeof run.id !== "number" ||
    !Number.isSafeInteger(run.id) ||
    run.id <= 0 ||
    String(run.id) !== expectedId ||
    typeof run.status !== "string" ||
    !Object.hasOwn(githubWorkflowRunStatuses, run.status) ||
    (waiting && run.status !== "waiting")
  )
    return;
  return canonicalRunAttempt(run.run_attempt);
}

function deploymentEnvironmentIds(values: unknown): string[] {
  if (!Array.isArray(values)) return [];
  const ids = new Set<string>();
  for (const value of values) {
    if (typeof value !== "number" || !Number.isSafeInteger(value) || value <= 0) return [];
    ids.add(String(value));
  }
  return [...ids];
}

export function deploymentReviewEvidence(body: ArrayBuffer | undefined) {
  if (!body?.byteLength) return { environment_ids: [] };
  try {
    const review = object(JSON.parse(new TextDecoder().decode(body)));
    return {
      environment_ids: deploymentEnvironmentIds(review?.environment_ids),
      state: canonicalDeploymentState(review?.state),
    };
  } catch {
    return { environment_ids: [] };
  }
}

export function idempotencyKey(value: string | null) {
  if (value === null) return;
  const wire = value.trim();
  const logical = wire.startsWith('"') && wire.endsWith('"') ? wire.slice(1, -1) : wire;
  if (IDEMPOTENCY_KEY_PATTERN.test(logical)) return logical;
}
const eventTypes = new Set([
  "ask.opened",
  "ask.edited",
  "ask.answered",
  "ask.handed_back",
  "ask.asked_of",
  "ask.resolved",
  "ask.closed",
  "ask.reopened",
  "artifact.approved",
  "artifact.changes_requested",
]);

function object(value: unknown): Record<string, unknown> | undefined {
  if (value && typeof value === "object" && !Array.isArray(value))
    return value as Record<string, unknown>;
}

function requestObject(body: ArrayBuffer | undefined) {
  if (!body?.byteLength) return;
  try {
    return object(JSON.parse(new TextDecoder().decode(body)));
  } catch {
    return;
  }
}

function singleReviewedArtifact(value: unknown) {
  if (!Array.isArray(value) || value.length !== 1) return;
  const artifact = object(value[0]);
  const item = dispatchUUID(artifact?.id);
  const version = safeCount(artifact?.version);
  if (item && version) return { item, version };
}

function id(value: unknown) {
  if (typeof value === "string" && (uuid.test(value) || decimal.test(value))) return value;
  if (typeof value === "number" && Number.isSafeInteger(value) && value >= 0) return String(value);
}

export function dispatchUUID(value: unknown) {
  if (typeof value !== "string") return;
  const lower = value.toLowerCase();
  if (uuid.test(lower)) return lower;
  if (/^[0-9a-f]{32}$/.test(lower)) {
    return `${lower.slice(0, 8)}-${lower.slice(8, 12)}-${lower.slice(12, 16)}-${lower.slice(16, 20)}-${lower.slice(20)}`;
  }
  const wrapped = /^(?:urn:uuid:([0-9a-f-]+)|\{([0-9a-f-]+)\})$/.exec(lower);
  const unwrapped = wrapped?.[1] ?? wrapped?.[2];
  if (unwrapped && uuid.test(unwrapped)) return unwrapped;
}

function dispatchPathTarget(segment: string) {
  try {
    const value = decodeURIComponent(segment).toLowerCase();
    const full = dispatchUUID(value);
    if (full) return full;
    const template = "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx";
    if (
      /^[0-9a-f][0-9a-f-]{7,34}$/.test(value) &&
      [...value].every((char, index) => (char === "-") === (template[index] === "-"))
    ) {
      return value;
    }
  } catch {
    return;
  }
}

export function isDispatchAnswerRoute(route: unknown) {
  return (
    route === dispatchAnswersRoute ||
    route === dispatchAskStateRoute ||
    route === dispatchArtifactReviewRoute
  );
}

export function dispatchAnswerStatus(route: unknown, method: unknown) {
  if (route === dispatchAskStateRoute && method === "PUT") return 200;
  if (
    (route === dispatchAnswersRoute || route === dispatchArtifactReviewRoute) &&
    method === "POST"
  )
    return 201;
}

export function isDispatchApprovalAnswer(body: ArrayBuffer | undefined): boolean {
  const outcome = requestObject(body)?.outcome;
  return outcome === "approved" || outcome === "changes_requested";
}

export function dispatchAnswerRequest(
  route: Route,
  body: ArrayBuffer | undefined
): DispatchAnswerRequest | undefined {
  const root = requestObject(body);
  if (!root) return;
  if (route.path === dispatchAskStateRoute && route.item && root.state === "answered") {
    return { item: route.item, outcome: "answered" };
  }
  if (route.path === dispatchArtifactReviewRoute && route.item && typeof root.state === "string") {
    const outcome = root.state.trim();
    if (outcome === "approved" || outcome === "changes_requested") {
      return { item: route.item, outcome };
    }
  }
  if (route.path === dispatchAnswersRoute) {
    const item = dispatchUUID(root.ask);
    const outcome = root.outcome;
    const review = outcome === "approved" || outcome === "changes_requested";
    if (item && (outcome === "answered" || review)) return { item, outcome };
    if (root.ask === undefined && root.replaces === undefined && review) {
      const artifact = singleReviewedArtifact(root.artifacts);
      if (artifact) return { item: artifact.item, outcome, artifactVersion: artifact.version };
    }
  }
}

export function isRecordedDispatchAnswer(request: Row) {
  if (request.phase !== "response" || request.service !== "dispatch") return false;
  if (request.route === historicalDispatchAnswerRoute) {
    return (
      request.method === "POST" &&
      typeof request.status === "number" &&
      request.status >= 200 &&
      request.status < 300 &&
      (request.idempotency_replayed === undefined || request.idempotency_replayed === false)
    );
  }
  const status = dispatchAnswerStatus(request.route, request.method);
  const reply = object(request.reply);
  const eventIds = reply?.event_ids;
  return (
    status !== undefined &&
    request.status === status &&
    request.idempotency_replayed === false &&
    reply?.schema === "dispatch-answer" &&
    Array.isArray(eventIds) &&
    eventIds.some((value) => typeof value === "string" && value !== "0" && decimal.test(value))
  );
}

export function dispatchAnswerMatchesEvent(route: unknown, reply: Row, event: string) {
  return (
    route === historicalDispatchAnswerRoute ||
    (Array.isArray(reply.event_ids) && reply.event_ids.includes(event))
  );
}

export function dispatchAnswerRequestItem(request: Row, reply: Row) {
  if (request.route === dispatchArtifactReviewRoute) {
    const artifact = dispatchUUID(request.item);
    if (artifact && artifact === reply.artifact_id) return dispatchUUID(reply.item);
    return;
  }
  if (request.route === dispatchAnswersRoute && reply.artifact_id !== undefined) {
    const artifact = dispatchUUID(request.item);
    return artifact === reply.artifact_id ? artifact : undefined;
  }
  return typeof request.item === "string" ? request.item : undefined;
}

function kind(value: unknown) {
  if (value === "approval" || value === "question" || value === "ask" || value === "decision")
    return value;
  return "unknown";
}

function inboxEntryType(value: unknown) {
  return inboxEntryTypes.find((type) => type === value) ?? "unknown";
}

interface Route {
  path: string;
  item?: string;
  revision?: string;
  repository?: string;
  queryProjection?: "dispatch-filters" | "github-run-status";
  dispatchNoticeCreate?: true;
}

const dispatchCredentialEndpoints = new Set([
  "/auth/start",
  "/auth/callback",
  "/auth/logout",
  "/auth/github/start",
  "/auth/github/callback",
  "/auth/github/complete",
  "/auth/_dev/signin",
  "/api/v1/credential-requests",
  "/api/v1/credential-requests/machine-lookup",
  "/api/v1/credential-grants",
  "/api/v1/machine-logins",
  "/api/v1/signins",
  "/api/v1/credentials/capabilities",
  "/api/v1/me/agent-tokens",
  "/api/v1/me/github-account",
  "/api/v2/me/credential-requests",
  "/api/v2/me/grants",
  "/api/v2/tokens",
  "/api/v2/settings",
  "/api/v2/credential-requests",
  "/api/v2/credential-grants",
  "/api/v2/machine-logins",
  "/api/v2/machine-login-lookups",
  "/api/v2/me/signins",
  "/api/v2/me/agent-tokens",
  "/api/v2/me/github-account",
  "/api/v2/settings/credential-broker",
  "/api/v2/snippets",
]);

const dispatchCredentialIdRoutes = [
  /^(\/api\/v1\/credential-requests)\/[^/]+(\/(?:approve|deny|dismiss))$/,
  /^(\/api\/v1\/(?:credential-grants|machine-logins|signins))\/[^/]+(\/revoke)$/,
  /^(\/api\/v2\/credential-requests)\/[^/]+(\/state)$/,
  /^(\/api\/v2\/(?:credential-grants|machine-logins|me\/signins))\/[^/]+$/,
  /^(\/api\/v2\/me\/(?:credential-requests|grants))\/[^/]+$/,
  /^(\/api\/v[12]\/me\/agent-tokens)\/[^/]+$/,
  /^(\/api\/v2\/(?:agent-tokens|tokens))\/[^/]+$/,
];

const brokerCredentialPaths = new Set([
  "/approve",
  "/oauth/token",
  "/signin/callback",
  "/signin/logout",
  "/signin/status",
  "/v1/access-losses",
  "/v1/enrollments",
  "/v1/enrollments/carried",
  "/v1/enrollments/self",
  "/v1/github/app-operations",
  "/v1/grant-log",
  "/v1/grants",
  "/v1/groups",
  "/v1/launcher-credentials",
  "/v1/launcher-credentials/token",
  "/v1/machine-logins/lookup",
  "/v1/nats/ends",
  "/v1/oauth/device_authorization",
  "/v1/oauth/exchange/actor-bindings",
  "/v1/oauth/exchange/actor-bindings/end",
  "/v1/oauth/exchange/pane-sessions",
  "/v1/oauth/exchange/pane-sessions/release",
  "/v1/oauth/exchange/pod-sessions",
  "/v1/oauth/exchange/pod-sessions/release",
  "/v1/oauth/introspect",
  "/v1/oauth/introspect/batch",
  "/v1/oauth/revoke",
  "/v1/oauth/token",
  "/v1/operator/grants",
  "/v1/operator/machines",
  "/v1/pending",
  "/v1/pending/count",
  "/v1/person-signins",
  "/v1/person-subjects/revoke",
  "/v1/requests",
  "/v1/settings",
]);

const brokerCredentialTemplates = [
  "/approve/{record}",
  "/v1/credential-requests/{record}/approve",
  "/v1/credential-requests/{record}/deny",
  "/v1/credential-requests/{record}/dismiss",
  "/v1/enrollments/{id}",
  "/v1/enrollments/{id}/renew",
  "/v1/grants/{id}/revoke",
  "/v1/grants/{id}/revoke-by-approver",
  "/v1/launcher-credentials/{id}/revoke-by-approver",
  "/v1/oauth/exchange/actor-bindings/{id}/renew",
  "/v1/operator/containers/{name}",
  "/v1/operator/grants/{id}/revoke",
  "/v1/operator/machines/{id}/retire",
  "/v1/operator/machines/{id}/revoke",
  "/v1/person-signins/{id}/revoke",
  "/v1/secrets/{name}/reread",
].map((route) => ({ route, segments: route.split("/") }));

function pathLiterals(path: string) {
  return path.replace(/%([0-9a-f]{2})/gi, (encoded: string, hex: string) => {
    const literal = String.fromCharCode(Number.parseInt(hex, 16));
    return /^[A-Za-z0-9._~-]$/.test(literal) ? literal : encoded;
  });
}

function dispatchCredentialRoute(path: string): Route | undefined {
  const normalized = pathLiterals(path);
  if (dispatchCredentialEndpoints.has(normalized)) return { path: normalized };
  const snippet = /^(\/api\/v[12]\/repositories)\/[^/]+\/[^/]+\/snippet$/.exec(normalized);
  if (snippet) return { path: `${snippet[1]}/{owner}/{repo}/snippet` };
  for (const pattern of dispatchCredentialIdRoutes) {
    const matched = pattern.exec(normalized);
    if (matched) return { path: `${matched[1]}/{id}${matched[2] ?? ""}` };
  }
}

export function routeFor(
  service: Service,
  path: string,
  names: EvidenceNames,
  method: string
): Route {
  if (service === "dispatch") {
    const credential = dispatchCredentialRoute(path);
    if (credential) return credential;
    const normalized = pathLiterals(path);
    if (normalized === dispatchAnswersRoute) return { path: dispatchAnswersRoute };
    const askState = /^\/api\/v2\/asks\/([^/]+)\/state$/.exec(normalized);
    if (askState) return { path: dispatchAskStateRoute, item: dispatchPathTarget(askState[1]) };
    const artifactReview = /^\/api\/v2\/artifacts\/([^/]+)\/reviews$/.exec(normalized);
    if (artifactReview) {
      return { path: dispatchArtifactReviewRoute, item: dispatchPathTarget(artifactReview[1]) };
    }
    if (normalized === dispatchInboxV2Route)
      return { path: dispatchInboxV2Route, queryProjection: "dispatch-filters" };
    if (
      method === "POST" &&
      (normalized === dispatchCommentsRoute || normalized === dispatchArtifactsRoute)
    ) {
      return { path: normalized, dispatchNoticeCreate: true };
    }
    const issueNotice =
      method === "POST" &&
      /^\/api\/(v[12])\/issues\/([^/]+)\/(comments|artifacts)$/.exec(normalized);
    if (issueNotice) {
      const [, version, key, endpoint] = issueNotice;
      return {
        path: `/api/${version}/issues/{key}/${endpoint}`,
        item: key && ISSUE_KEY_PATTERN.test(key) ? key : undefined,
        dispatchNoticeCreate: true,
      };
    }
    if (
      ["/auth/whoami", dispatchAsks, dispatchIdentity, dispatchLog, "/api/v2/projects"].includes(
        normalized
      )
    )
      return { path: normalized, queryProjection: "dispatch-filters" };
    const event = /^\/api\/v2\/events\/([0-9]+)$/.exec(path);
    if (event)
      return {
        path: "/api/v2/events/{id}",
        item: id(event[1]),
        queryProjection: "dispatch-filters",
      };
    const ask = /^\/api\/v2\/asks\/([^/]+)$/.exec(normalized);
    if (ask)
      return {
        path: "/api/v2/asks/{id}",
        item: id(ask[1]),
        queryProjection: "dispatch-filters",
      };
    const artifact =
      /^\/api\/(v[12])\/artifacts\/([^/]+)(?:\/versions\/([0-9]+)(\/reviews)?)?$/.exec(path);
    if (artifact)
      return {
        path: `/api/${artifact[1]}/artifacts/{id}${artifact[3] ? "/versions/{version}" : ""}${artifact[4] ?? ""}`,
        item: id(artifact[2]),
        revision: id(artifact[3]),
        queryProjection: "dispatch-filters",
      };
  }
  if (service === "github") {
    if (["/user", "/search/issues", "/graphql"].includes(path)) return { path };
    const repo = /^\/repos\/([^/]+\/[^/]+)(\/.*)?$/.exec(path);
    if (repo) {
      const repository = repo[1] && names.repositories.has(repo[1]) ? repo[1] : undefined;
      const endpoint = repo[2] ?? "";
      const pull =
        /^\/pulls\/([0-9]+)(\/reviews|\/requested_reviewers|\/files)?(?:\/([0-9]+)\/dismissals)?$/.exec(
          endpoint
        );
      const run = /^\/actions\/runs\/([0-9]+)(\/pending_deployments|\/jobs|\/artifacts)?$/.exec(
        endpoint
      );
      if (pull)
        return {
          path: `/repos/{repository}/pulls/{number}${pull[2] ?? ""}${pull[3] ? "/{id}/dismissals" : ""}`,
          repository,
          item: id(pull[1]),
          revision: id(pull[3]),
        };
      if (run)
        return {
          path: `/repos/{repository}/actions/runs/{id}${run[2] ?? ""}`,
          repository,
          item: id(run[1]),
        };
      if (endpoint === "/actions/runs")
        return {
          path: "/repos/{repository}/actions/runs",
          repository,
          queryProjection: "github-run-status",
        };
      if (endpoint === "/pulls") return { path: "/repos/{repository}/pulls", repository };
      return { path: "/repos/{repository}/{route}", repository };
    }
  }
  if (service === "broker") {
    const normalized = pathLiterals(path);
    if (brokerCredentialPaths.has(normalized)) return { path: normalized };
    const request = /^\/v1\/requests\/([^/]+)(\/cancel)?$/.exec(normalized);
    if (request) return { path: `/v1/requests/{id}${request[2] ?? ""}`, item: id(request[1]) };
    const grant = /^\/v1\/grants\/([^/]+)\/values$/.exec(normalized);
    if (grant) return { path: "/v1/grants/{id}/values", item: id(grant[1]) };
    const parts = normalized.split("/");
    const credential = brokerCredentialTemplates.find(
      ({ segments }) =>
        segments.length === parts.length &&
        segments.every(
          (segment, i) => segment === parts[i] || (segment.startsWith("{") && parts[i] !== "")
        )
    );
    if (credential) return { path: credential.route };
  }
  return { path: "other" };
}

export function dispatchNoticeItem(route: Route, url: URL, body: ArrayBuffer | undefined) {
  if (!route.dispatchNoticeCreate) return;
  if (route.path === dispatchArtifactsRoute) {
    const issue = url.searchParams.get("issue");
    if (url.searchParams.size === 1 && issue && ISSUE_KEY_PATTERN.test(issue)) return issue;
    return;
  }
  if (route.path === dispatchCommentsRoute) {
    const input = requestObject(body);
    if (!input || url.searchParams.size !== 0) return;
    const targets = commentTargets.filter((target) => Object.hasOwn(input, target));
    const [target] = targets;
    if (targets.length !== 1 || target === "agent") return;
    const value = input[target];
    if (target === "issue") {
      return typeof value === "string" && ISSUE_KEY_PATTERN.test(value) ? value : undefined;
    }
    return dispatchUUID(value);
  }
  return route.item;
}

export function queryFor(url: URL, names: EvidenceNames, route: Route) {
  const query: Record<string, string[]> = {};
  if (route.queryProjection === "github-run-status") {
    const statuses = url.searchParams.getAll("status");
    if (statuses.length === 1 && Object.hasOwn(githubWorkflowRunStatuses, statuses[0]))
      query.status = statuses;
    return {
      params: query,
      redactedQueryCount: url.searchParams.size - (query.status?.length ?? 0),
    };
  }
  if (route.queryProjection !== "dispatch-filters")
    return { params: query, redactedQueryCount: url.searchParams.size };
  const inboxV2 = route.path === dispatchInboxV2Route;
  const waitingAsks = route.path === dispatchAsks;
  const events = route.path === dispatchLog;
  let redacted = 0;
  for (const [key, value] of url.searchParams) {
    let safe: string | string[] | undefined;
    switch (key) {
      case "kind":
        safe = kind(value);
        break;
      case "type":
        if (inboxV2) safe = inboxEntryType(value);
        break;
      case "assignee":
        safe = value === "me" || value === "unassigned" ? value : "other";
        break;
      case "waiting_on":
        safe = (inboxV2
          ? ["me", "anyone"]
          : waitingAsks || events
            ? ["me", "none"]
            : ["human", "agent"]
        ).includes(value)
          ? value
          : "other";
        break;
      case "state":
        if (inboxV2) safe = ["inbox", "unread"].includes(value) ? value : "other";
        if (waitingAsks)
          safe = ["open", "answered", "resolved", "all"].includes(value) ? value : "other";
        break;
      case "shape":
        if (inboxV2) safe = ["list", "counts"].includes(value) ? value : "other";
        break;
      case "issue":
        if (inboxV2 || events) safe = ISSUE_KEY_PATTERN.test(value) ? value : "other";
        break;
      case "artifact":
        if (inboxV2 || events) safe = uuid.test(value) ? value : "other";
        break;
      case "types":
      case "exclude_types":
        if (events) {
          const types = value.split(",");
          if (types.every((type) => eventTypes.has(type))) safe = types;
        }
        break;
      case "ids":
        if (events) {
          const ids = value.split(",");
          if (ids.length <= 50 && ids.every((id) => id !== "0" && decimal.test(id))) safe = ids;
        }
        break;
      case "after_seq":
        if (events && decimal.test(value)) safe = value;
        break;
      case "sort":
        if (events && (value === "id" || value === "-id")) safe = value;
        break;
      case "view":
        safe = ["ids", "keys", "full"].includes(value) ? value : "other";
        break;
      case "confirm_empty":
        safe = value === "true" || value === "false" ? value : "other";
        break;
      case "projection":
        safe = ["ids-and-types", "keys-and-revisions", "full"].includes(value) ? value : "other";
        break;
      case "project":
      case "exclude_project":
        safe = names.projects.has(value) ? value : "other";
        break;
      case "exclude_question_prefix":
        safe = "redacted";
        break;
      case "after":
      case "before":
      case "limit":
      case "offset":
        safe = decimal.test(value) ? value : "other";
        break;
    }
    if (safe !== undefined) {
      query[key] ??= [];
      if (typeof safe === "string") query[key].push(safe);
      else query[key].push(...safe);
    } else {
      redacted++;
    }
  }
  return { params: query, redactedQueryCount: redacted };
}

function event(value: unknown, names: EvidenceNames) {
  const row = object(value);
  if (!row) return { shape: "malformed" };
  const eventId = id(row.id);
  const type = typeof row.type === "string" && eventTypes.has(row.type) ? row.type : "other";
  const metadata = Object.keys(row).every((key) => ["id", "type", "kind", "project"].includes(key));
  const itemKind = row.kind ?? object(row.payload)?.kind;
  const project =
    typeof row.project === "string" && names.projects.has(row.project) ? row.project : undefined;
  return {
    id: eventId,
    type,
    shape:
      !eventId || typeof row.type !== "string" ? "malformed" : metadata ? "ids-and-types" : "full",
    kind: itemKind === undefined ? undefined : kind(itemKind),
    project,
  };
}

export function replyId(service: Service, headers: Headers) {
  const requestId = headers.get(service === "github" ? "x-github-request-id" : "x-request-id");
  if (
    requestId &&
    (uuid.test(requestId) || (service === "github" && githubRequestId.test(requestId)))
  )
    return requestId;
}

export function recordsBody(
  service: Service,
  path: string,
  status: number,
  answerWriteStatus: number | undefined
) {
  if (status < 200 || status >= 300) return false;
  if (service === "dispatch")
    return (
      status === answerWriteStatus ||
      [dispatchAsks, dispatchInboxV2Route, dispatchLog, "/api/v2/events/{id}"].includes(path)
    );
  if (service === "broker") return path === "/v1/requests" || path === "/v1/requests/{id}";
  return (
    path === "/search/issues" ||
    path.endsWith("/actions/runs") ||
    path.endsWith("/pending_deployments") ||
    path.endsWith("/pulls") ||
    path.endsWith("/reviews") ||
    path.endsWith("/requested_reviewers")
  );
}

function safeCount(value: unknown) {
  if (typeof value === "number" && Number.isSafeInteger(value) && value >= 0) return value;
}

function inboxV2Reply(root: Record<string, unknown> | undefined, shape: string | undefined) {
  if (!Array.isArray(root?.items)) return { schema: "unexpected" };
  const counts = object(root?.counts);
  const byType = object(counts?.by_type);
  const projectedCounts = counts && {
    asks_waiting: safeCount(counts.asks_waiting),
    threads_unread: safeCount(counts.threads_unread),
    needs_you: safeCount(counts.needs_you),
    by_type:
      byType && Object.fromEntries(inboxEntryTypes.map((type) => [type, safeCount(byType[type])])),
  };
  const count = root.items.length;
  if (shape === "counts" && count === 0) return { schema: "inbox-counts", counts: projectedCounts };
  const kinds = { question: 0, approval: 0, decision: 0, thread: 0, unknown: 0 };
  for (const item of root.items) kinds[inboxEntryType(object(item)?.type)]++;
  if (shape === "counts")
    return { schema: "inbox-counts", count, kinds, counts: projectedCounts, items_mismatch: true };
  return {
    schema: "inbox",
    count,
    kinds,
    total: safeCount(root.total),
    counts: projectedCounts,
  };
}

function dispatchAnswerReply(path: string, root: Row | undefined, request: DispatchAnswerRequest) {
  const stateWrite = path === dispatchAskStateRoute;
  const artifactReview = path === dispatchArtifactReviewRoute;
  const standalone = request.artifactVersion !== undefined;
  const reviewed = standalone ? singleReviewedArtifact(root?.artifacts) : undefined;
  if (standalone && (root?.ask_id != null || reviewed?.version !== request.artifactVersion)) {
    return { schema: "unexpected" };
  }
  const artifact = artifactReview ? dispatchUUID(root?.artifact_id) : reviewed?.item;
  const item = standalone ? artifact : dispatchUUID(stateWrite ? root?.id : root?.ask_id);
  const requestItem = artifactReview ? artifact : item;
  const outcome = stateWrite || artifactReview ? root?.state : root?.outcome;
  if (!item || !requestItem?.startsWith(request.item) || outcome !== request.outcome) {
    return { schema: "unexpected" };
  }
  const ids = object(root?.write_recipients)?.event_ids;
  if (!Array.isArray(ids)) return { schema: "unexpected" };
  const eventIds = ids
    .filter((value) => typeof value === "number" && Number.isSafeInteger(value) && value > 0)
    .map(String);
  if (!eventIds.length) return { schema: "unexpected" };
  try {
    return {
      schema: "dispatch-answer",
      requestItem,
      item,
      at: time(
        stateWrite ? object(root?.answer)?.at : root?.created_at,
        "Dispatch answer receipt time"
      ),
      ...(artifact && { artifact_id: artifact }),
      ...(standalone && { version: request.artifactVersion, outcome }),
      event_ids: eventIds,
    };
  } catch {
    return { schema: "unexpected" };
  }
}

export function projectReply(
  service: Service,
  path: string,
  value: unknown,
  names: EvidenceNames,
  inboxShape: string | undefined,
  answerRequest?: DispatchAnswerRequest
) {
  const root = object(value);
  const items = Array.isArray(value) ? value : Array.isArray(root?.items) ? root.items : undefined;
  if (service === "dispatch" && answerRequest !== undefined) {
    return dispatchAnswerReply(path, root, answerRequest);
  }
  if (service === "dispatch" && path === dispatchInboxV2Route)
    return inboxV2Reply(root, inboxShape);
  if (service === "dispatch" && path === dispatchAsks) {
    const total = safeCount(root?.total);
    const asks = Array.isArray(root?.items)
      ? root.items
      : root?.items === null && total === 0
        ? []
        : undefined;
    if (!asks || total === undefined || asks.length > total) return { schema: "unexpected" };
    const kinds = { question: 0, approval: 0, ask: 0, decision: 0, unknown: 0 };
    for (const item of asks) kinds[kind(object(item)?.kind)]++;
    return { schema: "asks", count: asks.length, kinds, total };
  }
  if (service === "dispatch") {
    if (path === "/api/v2/events/{id}" && root)
      return { schema: "event", item: event(root, names) };
    if (items)
      return {
        schema: "events",
        count: items.length,
        items: items.map((item) => event(item, names)),
      };
  }
  if (service === "broker" && root) {
    const state =
      root.state === "granted" || root.state === "pending" || root.state === "denied"
        ? root.state
        : "unknown";
    const secrets = Array.isArray(root.secrets)
      ? root.secrets.map((secret) => {
          const { name, decision } = object(secret) ?? {};
          return {
            id: typeof name === "string" ? (names.brokerSecrets.get(name) ?? null) : null,
            decision:
              decision === "automatic" || decision === "approval" || decision === "deny"
                ? decision
                : "unknown",
          };
        })
      : undefined;
    return {
      schema: "broker-request",
      requestId: id(root.request_id),
      grantId: id(root.grant_id),
      state,
      secrets,
    };
  }
  if (service === "github") {
    if (items) return { schema: "list", count: items.length };
    if (Array.isArray(root?.workflow_runs))
      return { schema: "runs", count: root.workflow_runs.length };
    if (Array.isArray(root?.users) && Array.isArray(root.teams))
      return { schema: "reviewers", users: root.users.length, teams: root.teams.length };
    if (path === githubReviewRoute) {
      const reviewId = canonicalReviewId(id(root?.id));
      if (reviewId) return { schema: "review", reviewId };
    }
  }
  return { schema: "unexpected" };
}
