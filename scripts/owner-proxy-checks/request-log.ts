import { appendFileSync, closeSync, constants, fstatSync, openSync } from "node:fs";
import { loadRequestConfig, type RequestConfig, services, startupMessage } from "./request-config";
import {
  deploymentReviewEvidence,
  dispatchAnswerRequest,
  dispatchAnswerStatus,
  dispatchAnswersRoute,
  dispatchArtifactReviewRoute,
  dispatchNoticeItem,
  githubPendingDeploymentsRoute,
  githubReviewRoute,
  idempotencyKey,
  isDispatchApprovalAnswer,
  judgeSessionId,
  projectReply,
  queryFor,
  recordsBody,
  replyId,
  routeFor,
  type Service,
  workflowRunAttempt,
} from "./request-evidence";

const ingressHeader = "x-request-log-key";
const judgeHeader = "x-owner-proxy-judge-session";
const originHeader = "x-request-log-origin";
const brokerTransportHeader = "x-request-log-approval-transport";
const approvalPlaceholder = /^DPoP agent-secrets-placeholder-approve-\S+$/i;
const brokerPlaceholderPrefix = "agent-secrets-placeholder-";
const githubWriteRoutes = [githubReviewRoute, githubPendingDeploymentsRoute];
const methods = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"];

const hopHeaders = [
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "proxy-connection",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
];

function githubPlaceholder(authorization: string) {
  return /^Bearer (\S+)$/i.exec(authorization)?.[1]?.startsWith(brokerPlaceholderPrefix);
}

function forwardedHeaders(input: Headers): Headers {
  const headers = new Headers(input);
  for (const name of headers.get("connection")?.split(",") ?? []) headers.delete(name.trim());
  for (const name of hopHeaders) headers.delete(name);
  headers.delete(ingressHeader);
  headers.delete(judgeHeader);
  headers.delete(originHeader);
  headers.delete(brokerTransportHeader);
  return headers;
}

type NoticeKeyEvidence = { idempotency_key: string } | { idempotency_key_redacted: true };

function containsCredential(key: string, credentials: Iterable<string | null | undefined>) {
  for (const credential of credentials) {
    if (credential && key.includes(credential)) return true;
  }
  return false;
}

function containsCookieValue(header: string | null, key: string) {
  for (const cookie of header?.split(/[;,]/) ?? []) {
    const separator = cookie.indexOf("=");
    if (separator < 1) continue;
    const name = cookie.slice(0, separator).trim();
    const wire = cookie.slice(separator + 1).trim();
    const value = wire.startsWith('"') && wire.endsWith('"') ? wire.slice(1, -1) : wire;
    if (
      value &&
      (key === value || ((name === "dsession" || name === "dprincipal") && key.includes(value)))
    )
      return true;
  }
  return false;
}

function noticeKeyEvidence(
  forwarded: Headers,
  incoming: Headers,
  config: RequestConfig
): NoticeKeyEvidence | undefined {
  const wireKey = forwarded.get("Idempotency-Key");
  if (wireKey !== null && containsCredential(wireKey, config.proxyCredentials))
    return { idempotency_key_redacted: true };
  const key = idempotencyKey(wireKey);
  if (key === undefined) return;
  const authorization = incoming.get("authorization");
  const proxyAuthorization = incoming.get("proxy-authorization");
  const incomingCredentials = [
    authorization,
    authorization?.split(/\s+/, 2)[1],
    proxyAuthorization,
    proxyAuthorization?.split(/\s+/, 2)[1],
    incoming.get("dpop"),
    incoming.get(brokerTransportHeader),
  ];
  if (
    containsCredential(key, incomingCredentials) ||
    containsCookieValue(incoming.get("cookie"), key) ||
    containsCredential(key, config.workers.keys()) ||
    Object.values(config.credentials).some(
      (credentials) => credentials && containsCredential(key, credentials.keys())
    )
  )
    return { idempotency_key_redacted: true };
  return { idempotency_key: key };
}

function openPrivateLog(path: string) {
  const fd = openSync(
    path,
    constants.O_APPEND |
      constants.O_WRONLY |
      constants.O_CREAT |
      constants.O_NOFOLLOW |
      constants.O_NONBLOCK,
    0o600
  );
  try {
    const stat = fstatSync(fd);
    if (
      !stat.isFile() ||
      (stat.mode & 0o077) !== 0 ||
      stat.nlink !== 1 ||
      stat.uid !== process.getuid?.()
    ) {
      throw new Error("Expected a private evidence file");
    }
    return fd;
  } catch (error) {
    closeSync(fd);
    throw error;
  }
}

function errorResponse(status: number, error: string) {
  return Response.json({ error }, { status });
}

function brokerTransport(value: string | null, origin: string) {
  if (value === null) return;
  try {
    const route: { origin?: unknown; proxy?: unknown; ca?: unknown } = JSON.parse(
      Buffer.from(value, "base64url").toString("utf8")
    );
    if (route.origin !== origin || typeof route.proxy !== "string" || typeof route.ca !== "string")
      return;
    const proxy = URL.parse(route.proxy);
    if (
      !proxy ||
      !["http:", "https:"].includes(proxy.protocol) ||
      proxy.username !== "agent" ||
      !proxy.password ||
      proxy.pathname !== "/" ||
      proxy.search ||
      proxy.hash ||
      !route.ca.trim()
    )
      return;
    return { proxy: proxy.href, ca: route.ca };
  } catch {
    return;
  }
}

function workflowRunHeaders(forwarded: Headers) {
  const headers = new Headers({
    Accept: "application/vnd.github+json",
    "Cache-Control": "no-cache",
  });
  const authorization = forwarded.get("authorization");
  if (authorization !== null) headers.set("authorization", authorization);
  return headers;
}

interface WorkflowRunProbe {
  url: URL;
  id: string;
  options: BunFetchRequestInit;
  timeoutMs: number;
}

async function readWorkflowRunAttempt(probe: WorkflowRunProbe, waiting: boolean) {
  try {
    const response = await fetch(probe.url, {
      ...probe.options,
      method: "GET",
      signal: AbortSignal.timeout(probe.timeoutMs),
    });
    if (response.status !== 200) {
      await response.body?.cancel();
      return;
    }
    return workflowRunAttempt(await response.json(), probe.id, waiting);
  } catch {
    return;
  }
}

function serverFor(config: RequestConfig, fd: number) {
  return Bun.serve({
    hostname: "127.0.0.1",
    port: config.port,
    idleTimeout: 0,
    async fetch(request) {
      const worker = config.workers.get(request.headers.get(ingressHeader) ?? "");
      if (!worker) return errorResponse(401, "Recorder authentication required");
      const incoming = new URL(request.url);
      const service = services.find((name) => incoming.pathname.startsWith(`/${name}/`));
      const upstream = service && config.upstreams[service];
      if (!service || !upstream) return errorResponse(404, "Recorder service unavailable");
      const target = new URL(
        upstream.origin + incoming.href.slice(incoming.origin.length + service.length + 1)
      );
      const route = routeFor(service, target.pathname, config.names, request.method);
      const authorization = request.headers.get("authorization") ?? "";
      const authentication = /^(?:Bearer|DPoP) (\S+)$/i.exec(authorization)?.[1];
      const brokerApproval = service === "dispatch" && approvalPlaceholder.test(authorization);
      const wireTransport = request.headers.get(brokerTransportHeader);
      const brokerGitHub =
        service === "github" && wireTransport !== null && githubPlaceholder(authorization);
      const transport = brokerApproval ? "broker-approval" : brokerGitHub ? "broker-github" : null;
      const credential =
        (authentication && config.credentials[service]?.get(authentication)) || null;
      const fields = {
        version: 2,
        id: crypto.randomUUID(),
        ...worker,
        judge_session: judgeSessionId(request.headers.get(judgeHeader)),
        service,
        credential,
        ...(transport ? { transport } : {}),
        method: methods.includes(request.method) ? request.method : "other",
        route: route.path,
        item: route.item,
        revision: route.revision,
        repository: route.repository,
        ...queryFor(target, config.names, route),
      };
      const requestIdHeader = { "x-request-log-id": fields.id };
      let notice: NoticeKeyEvidence | undefined;
      function log(phase: string, details?: Record<string, unknown>) {
        appendFileSync(
          fd,
          `${JSON.stringify({ ...fields, ...notice, phase, at: new Date().toISOString(), ...details })}\n`
        );
      }
      try {
        log("attempt");
        const originalOrigin = request.headers.get(originHeader);
        if (originalOrigin !== null && originalOrigin !== target.origin) {
          log("failed", { reason: "upstream-origin-mismatch", status: null });
          return Response.json(
            { error: "Recorder upstream does not match the request origin" },
            { status: 502, headers: requestIdHeader }
          );
        }
        const supportedPath = brokerApproval
          ? route.path === dispatchAnswersRoute || route.path === dispatchArtifactReviewRoute
          : brokerGitHub && githubWriteRoutes.includes(route.path);
        const perCall =
          supportedPath &&
          request.method === "POST" &&
          target.protocol === "https:" &&
          !target.port &&
          brokerTransport(wireTransport, target.origin);
        if ((brokerApproval || wireTransport !== null) && !perCall) {
          const githubWrite = service === "github";
          log("failed", {
            reason: githubWrite ? "github-transport-required" : "approval-transport-required",
            status: null,
          });
          return Response.json(
            {
              error: githubWrite
                ? "Recorder requires a supported GitHub write with its per-call proxy and trust roots"
                : "Recorder requires the Dispatch review's per-call proxy and trust roots",
            },
            { status: 502, headers: requestIdHeader }
          );
        }
        if (authentication?.startsWith(brokerPlaceholderPrefix) && !perCall && !upstream.proxy) {
          log("failed", { reason: "airlock-route-required", status: null });
          return Response.json(
            { error: "Recorder upstream requires an airlock route" },
            { status: 502, headers: requestIdHeader }
          );
        }
        let body: ArrayBuffer | undefined;
        try {
          if (request.body) body = await request.arrayBuffer();
        } catch {
          log("failed", { reason: "ingress-body-unavailable", status: null });
          return errorResponse(400, "Recorder could not read the request body");
        }
        if (request.signal.aborted) {
          log("failed", { reason: "client-closed-before-forward", status: null });
          return errorResponse(400, "Recorder client disconnected");
        }
        if (
          brokerApproval &&
          route.path === dispatchAnswersRoute &&
          !isDispatchApprovalAnswer(body)
        ) {
          log("failed", { reason: "approval-outcome-required", status: null });
          return Response.json(
            { error: "Recorder requires an approval or changes-requested outcome" },
            { status: 502, headers: requestIdHeader }
          );
        }
        const answerWriteStatus =
          service === "dispatch" ? dispatchAnswerStatus(route.path, request.method) : undefined;
        const answerRequest =
          answerWriteStatus === undefined ? undefined : dispatchAnswerRequest(route, body);
        if (answerRequest?.item !== undefined) fields.item = answerRequest.item;
        const headers = forwardedHeaders(request.headers);
        headers.delete("host");
        headers.delete("content-length");
        headers.delete("expect");
        const noticeItem = dispatchNoticeItem(route, target, body);
        if (noticeItem !== undefined) {
          fields.item = noticeItem;
          notice = noticeKeyEvidence(headers, request.headers, config);
        }
        const deployment =
          service === "github" &&
          request.method === "POST" &&
          route.path === githubPendingDeploymentsRoute;
        const proxyUrl = perCall ? perCall.proxy : upstream.proxy;
        const proxy = proxyUrl ? { url: proxyUrl, respectNoProxy: false } : "";
        const ca = perCall ? perCall.ca : upstream.ca;
        const upstreamOptions = {
          redirect: "manual",
          proxy,
          tls: { rejectUnauthorized: true, ...(ca ? { ca } : {}) },
          ...(perCall ? { keepalive: false } : {}),
        } satisfies BunFetchRequestInit;
        const probe =
          deployment && route.repository && route.item && route.item !== "0"
            ? {
                url: new URL(
                  `/repos/${route.repository}/actions/runs/${route.item}`,
                  upstream.origin
                ),
                id: route.item,
                options: { ...upstreamOptions, headers: workflowRunHeaders(headers) },
                timeoutMs: config.timeoutMs,
              }
            : undefined;
        const beforeAttempt = probe ? await readWorkflowRunAttempt(probe, true) : undefined;
        if (probe && request.signal.aborted) {
          log("failed", { reason: "client-closed-before-forward", status: null });
          return errorResponse(400, "Recorder client disconnected");
        }
        const signal = AbortSignal.timeout(config.timeoutMs);
        log("forward");
        let answer: Response;
        try {
          answer = await fetch(target, {
            ...upstreamOptions,
            method: request.method,
            headers,
            body,
            signal,
          });
        } catch (error) {
          const tunnelRefused =
            proxyUrl && error instanceof Error && Reflect.get(error, "code") === "ERR_PROXY_TUNNEL";
          const tunnelStatus = tunnelRefused && /: ([1-5][0-9]{2})\b/.exec(error.message);
          log("failed", {
            reason: tunnelRefused
              ? "upstream-tunnel-refused"
              : signal.aborted
                ? "upstream-timeout"
                : "upstream-unavailable",
            status: tunnelStatus ? Number(tunnelStatus[1]) : null,
          });
          return Response.json(
            { error: "Recorder could not receive upstream headers" },
            { status: 502, headers: requestIdHeader }
          );
        }
        const status = answer.status;
        const upstreamRequestId = replyId(service, answer.headers);
        log("upstream-headers", { status, upstreamRequestId });
        let payload: ArrayBuffer | null = null;
        try {
          if (answer.body) payload = await answer.arrayBuffer();
        } catch {
          log("failed", { reason: "upstream-body-unavailable", status, upstreamRequestId });
          return Response.json(
            { error: "Recorder could not read the upstream body" },
            { status: 502, headers: requestIdHeader }
          );
        }
        let projected: {
          schema: string;
          requestItem?: string;
          reviewId?: string;
          items_mismatch?: boolean;
        } = {
          schema: payload?.byteLength ? "uninspected" : "no-body",
        };
        if (
          payload?.byteLength &&
          recordsBody(service, route.path, status, answerRequest ? answerWriteStatus : undefined)
        ) {
          try {
            projected = projectReply(
              service,
              route.path,
              JSON.parse(new TextDecoder().decode(payload)),
              config.names,
              fields.params.shape?.[0],
              answerRequest
            );
          } catch {
            projected = { schema: "invalid-json" };
          }
        }
        const { reviewId, requestItem, ...reply } = projected;
        if (requestItem !== undefined) fields.item = requestItem;
        const answerReplay = answer.headers.get("Idempotency-Replayed");
        const successfulDeployment = deployment && answer.ok;
        const afterAttempt =
          probe && successfulDeployment ? await readWorkflowRunAttempt(probe, false) : undefined;
        log("response", {
          status,
          upstreamRequestId,
          reply,
          review_id:
            service === "github" && request.method === "POST" && route.path === githubReviewRoute
              ? reviewId
              : undefined,
          ...(successfulDeployment && {
            ...deploymentReviewEvidence(body),
            run_attempt: beforeAttempt === afterAttempt ? (beforeAttempt ?? null) : null,
          }),
          ...(service === "dispatch" &&
            (noticeItem !== undefined || answerWriteStatus !== undefined) && {
              idempotency_replayed:
                answerReplay === "?1"
                  ? true
                  : answerReplay === null || answerReplay === "?0"
                    ? false
                    : null,
            }),
          clientAborted: request.signal.aborted,
        });
        if (reply.items_mismatch) {
          return Response.json(
            { error: "Recorder received items in a counts-only Inbox response" },
            { status: 502, headers: requestIdHeader }
          );
        }
        const answered = forwardedHeaders(answer.headers);
        answered.delete("content-length");
        answered.delete("content-encoding");
        answered.set("x-request-log-id", fields.id);
        return new Response(payload?.byteLength ? payload : null, { headers: answered, status });
      } catch {
        console.error("Recorder could not write request evidence");
        return errorResponse(503, "Recorder evidence unavailable");
      }
    },
  });
}

export interface RequestLogTransport {
  url: string;
  key: string;
  origins: Partial<Record<Service, string>>;
}

export function requestLogFetch(config: RequestLogTransport): typeof fetch {
  const ingress = new URL(config.url);
  if (
    ingress.protocol !== "http:" ||
    ingress.hostname !== "127.0.0.1" ||
    ingress.username ||
    ingress.password ||
    ingress.pathname !== "/" ||
    ingress.search ||
    ingress.hash
  )
    throw new Error("Expected the recorder's loopback origin");
  const origins = services.flatMap((service) => {
    const origin = config.origins[service];
    return origin ? [{ origin: new URL(origin).origin, service }] : [];
  });
  if (new Set(origins.map(({ origin }) => origin)).size !== origins.length)
    throw new Error("Recorder client origins must be distinct");
  const send: typeof fetch = Object.assign(
    async (input: string | URL | Request, init?: BunFetchRequestInit) => {
      const url = new URL(input instanceof Request ? input.url : input);
      const route = origins.find(({ origin }) => origin === url.origin);
      if (!route || url.username || url.password)
        throw new Error("URL is outside the recorder's client routes");
      const request = new Request(input, init);
      const headers = new Headers(request.headers);
      headers.delete(brokerTransportHeader);
      headers.set(originHeader, url.origin);
      const authorization = headers.get("authorization") ?? "";
      const hasTransportOptions = init?.proxy !== undefined || init?.tls !== undefined;
      const perCall =
        (route.service === "dispatch" && approvalPlaceholder.test(authorization)) ||
        (route.service === "github" && hasTransportOptions && githubPlaceholder(authorization));
      if (
        init?.unix ||
        (!perCall && hasTransportOptions) ||
        init?.tls?.rejectUnauthorized === false ||
        (init?.tls &&
          Object.keys(init.tls).some((key) => key !== "ca" && key !== "rejectUnauthorized"))
      )
        throw new Error("Configure the recorder's upstream transport explicitly");
      if (perCall) {
        headers.set(
          brokerTransportHeader,
          Buffer.from(
            JSON.stringify({ origin: url.origin, proxy: init?.proxy, ca: init?.tls?.ca })
          ).toString("base64url")
        );
      }
      headers.set(ingressHeader, config.key);
      return fetch(`${ingress.origin}/${route.service}${url.pathname}${url.search}`, {
        method: request.method,
        headers,
        body: request.body,
        signal: request.signal,
        redirect: "manual",
        proxy: "",
      });
    },
    { preconnect: fetch.preconnect }
  );
  return send;
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  if (args.length !== 2 || args[0] !== "--config" || !args[1]) {
    console.error("Usage: bun scripts/owner-proxy-checks/request-log.ts --config <file>");
    process.exit(2);
  }
  let fd: number | undefined;
  try {
    const config = loadRequestConfig(args[1]);
    fd = openPrivateLog(config.log);
    const server = serverFor(config, fd);
    console.log(JSON.stringify({ url: server.url.origin }));
  } catch (error) {
    if (fd !== undefined) closeSync(fd);
    console.error(startupMessage(error));
    process.exit(2);
  }
}
