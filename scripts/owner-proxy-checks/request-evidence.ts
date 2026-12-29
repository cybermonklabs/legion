import { time } from "./record-model";

export type Service = "dispatch" | "github" | "broker";

export const dispatchAnswerRoutes = ["/api/v1/asks/{id}/answer", "/api/v2/asks/{id}/answer"];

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
const eventTypes = new Set([
  "ask.opened",
  "ask.edited",
  "ask.answered",
  "ask.handed_back",
  "ask.closed",
  "ask.reopened",
  "artifact.approved",
  "artifact.changes_requested",
]);

function object(value: unknown): Record<string, unknown> | undefined {
  if (value && typeof value === "object" && !Array.isArray(value))
    return value as Record<string, unknown>;
}

function id(value: unknown) {
  if (typeof value === "string" && (uuid.test(value) || decimal.test(value))) return value;
  if (typeof value === "number" && Number.isSafeInteger(value) && value >= 0) return String(value);
}

function kind(value: unknown) {
  if (value === "approval" || value === "question" || value === "ask") return value;
  return "unknown";
}

interface Route {
  path: string;
  item?: string;
  revision?: string;
  repository?: string;
}

export function routeFor(service: Service, path: string, names: EvidenceNames): Route {
  if (service === "dispatch") {
    if (
      [
        "/auth/whoami",
        "/api/v1/inbox",
        "/api/v1/events/log",
        "/api/v2/events",
        "/api/v1/projects",
      ].includes(path)
    )
      return { path };
    const event = /^\/api\/v2\/events\/([0-9]+)$/.exec(path);
    if (event) return { path: "/api/v2/events/{id}", item: id(event[1]) };
    const ask = /^\/api\/(v[12])\/asks\/([^/]+)(\/answer)?$/.exec(path);
    if (ask) return { path: `/api/${ask[1]}/asks/{id}${ask[3] ?? ""}`, item: id(ask[2]) };
    const artifact =
      /^\/api\/(v[12])\/artifacts\/([^/]+)(?:\/versions\/([0-9]+)(\/reviews)?)?$/.exec(path);
    if (artifact)
      return {
        path: `/api/${artifact[1]}/artifacts/{id}${artifact[3] ? "/versions/{version}" : ""}${artifact[4] ?? ""}`,
        item: id(artifact[2]),
        revision: id(artifact[3]),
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
      if (["/pulls", "/actions/runs"].includes(endpoint))
        return { path: `/repos/{repository}${endpoint}`, repository };
      return { path: "/repos/{repository}/{route}", repository };
    }
  }
  if (service === "broker") {
    if (["/v1/requests", "/v1/enrollments/self", "/oauth/token"].includes(path)) return { path };
    const request = /^\/v1\/requests\/([^/]+)(\/cancel)?$/.exec(path);
    if (request) return { path: `/v1/requests/{id}${request[2] ?? ""}`, item: id(request[1]) };
    const grant = /^\/v1\/grants\/([^/]+)\/values$/.exec(path);
    if (grant) return { path: "/v1/grants/{id}/values", item: id(grant[1]) };
  }
  return { path: "other" };
}

export function queryFor(service: Service, url: URL, names: EvidenceNames) {
  const query: Record<string, string[]> = {};
  let redacted = 0;
  for (const [key, value] of url.searchParams) {
    if (service === "dispatch") {
      let safe: string | undefined;
      switch (key) {
        case "kind":
          safe = kind(value);
          break;
        case "assignee":
          safe = value === "me" || value === "unassigned" ? value : "other";
          break;
        case "waiting_on":
          safe = ["human", "agent"].includes(value) ? value : "other";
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
        query[key].push(safe);
        continue;
      }
    }
    redacted++;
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

export function recordsBody(service: Service, path: string, status: number) {
  if (status < 200 || status >= 300) return false;
  if (service === "dispatch")
    return [
      "/api/v1/inbox",
      "/api/v1/events/log",
      "/api/v2/events",
      "/api/v2/events/{id}",
      ...dispatchAnswerRoutes,
    ].includes(path);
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

export function projectReply(service: Service, path: string, value: unknown, names: EvidenceNames) {
  const root = object(value);
  const items = Array.isArray(value) ? value : Array.isArray(root?.items) ? root.items : undefined;
  if (service === "dispatch" && dispatchAnswerRoutes.includes(path)) {
    const item = id(root?.id);
    if (item) {
      try {
        return {
          schema: "dispatch-answer",
          item,
          at: time(object(root?.answer)?.at, "Dispatch answer receipt time"),
        };
      } catch {
        return { schema: "unexpected" };
      }
    }
    return { schema: "unexpected" };
  }
  if (service === "dispatch" && path === "/api/v1/inbox" && root?.status === "none_waiting")
    return { schema: "inbox", count: 0, status: "none_waiting" };
  if (service === "dispatch" && path === "/api/v1/inbox" && items) {
    const kinds = { question: 0, approval: 0, ask: 0, unknown: 0 };
    for (const item of items) kinds[kind(object(item)?.kind)]++;
    return { schema: "inbox", count: items.length, kinds };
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
    if (path.endsWith("/reviews") && root && id(root.id))
      return { schema: "review", id: id(root.id) };
  }
  return { schema: "unexpected" };
}
