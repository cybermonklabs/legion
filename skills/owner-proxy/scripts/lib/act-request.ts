import { createHash } from "node:crypto";
import type { ActWrite } from "./act-types.ts";
import type { ProxyConfig } from "./config.ts";
import { asObject, field, stringField } from "./json.ts";
import { isolatedReportOrigin, readPrivateAttestation } from "./report-destination.ts";

export const credentialEnv = "OWNER_PROXY_ACT_CREDENTIAL";

export function dispatchRetryWindowOpen(at: string): boolean {
  const age = Date.now() - Date.parse(at);
  return age >= 0 && age < 24 * 60 * 60 * 1_000 - 45_000;
}

export class ActAuthError extends Error {
  override name = "ActAuthError";
}

interface SourceRequest {
  path?: string;
  method: ActWrite["method"];
  body: ActWrite["body"] | string;
  key?: string;
}

export interface AuthenticatedAct {
  request(path: string, write?: SourceRequest): Promise<Response>;
  tokenId: string;
  eventHead: number | undefined;
}

export function dispatchOrigin(value = process.env.DISPATCH_URL): string {
  const url = URL.parse(value ?? "");
  if (
    !url ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    url.pathname !== "/" ||
    (url.protocol !== "https:" &&
      !(url.protocol === "http:" && ["127.0.0.1", "[::1]", "localhost"].includes(url.hostname)))
  ) {
    throw new ActAuthError("DISPATCH_URL must be an HTTPS origin or a loopback HTTP origin");
  }
  return url.origin;
}

function liveDispatchOrigin(): string | undefined {
  if (
    process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION !== undefined ||
    process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN !== undefined
  )
    return;
  const configured = process.env.DISPATCH_URL;
  const url = URL.parse(configured ?? "");
  if (
    url?.protocol === "https:" &&
    (configured === url.origin || configured === `${url.origin}/`) &&
    readPrivateAttestation(process.env.OWNER_PROXY_LIVE_DISPATCH_ATTESTATION) === url.origin
  ) {
    return url.origin;
  }
}

export function attestedDispatchOrigin(expected?: string): string {
  const origin = isolatedReportOrigin() ?? liveDispatchOrigin();
  if (!origin || (expected !== undefined && origin !== expected))
    throw new ActAuthError("Acts require an attested Dispatch origin");
  return origin;
}

export async function authenticatedAct(
  config: ProxyConfig,
  service: "dispatch" | "github",
  token: string,
  judgeSession: string,
  send = fetch
): Promise<AuthenticatedAct> {
  if (!token || (service === "github" && token.startsWith("agent-secrets-placeholder-")))
    throw new ActAuthError("The broker did not release a usable write credential");
  const origin = service === "dispatch" ? attestedDispatchOrigin() : "https://api.github.com";
  const headers = {
    Authorization: `Bearer ${token}`,
    Accept: service === "github" ? "application/vnd.github+json" : "application/json",
    "Content-Type": "application/json",
    "User-Agent": "owner-proxy",
    "X-Owner-Proxy-Judge-Session": judgeSession,
    ...(service === "github" ? { "X-GitHub-Api-Version": "2022-11-28" } : {}),
  };
  function request(path: string, write?: SourceRequest) {
    if (service === "dispatch") attestedDispatchOrigin(origin);
    const target = new URL(path, origin);
    if (
      !path.startsWith("/") ||
      target.origin !== origin ||
      target.hash ||
      target.username ||
      target.password
    )
      throw new Error("Act requests must stay on the configured source origin");
    if (write?.key && (service !== "dispatch" || write.method !== "POST"))
      throw new Error("Only Dispatch POST requests can use a saved write key");
    return send(target, {
      headers: write?.key ? { ...headers, "Idempotency-Key": write.key } : headers,
      redirect: "manual",
      signal: AbortSignal.timeout(45_000),
      ...(write && {
        method: write.method,
        body: typeof write.body === "string" ? write.body : JSON.stringify(write.body),
      }),
    });
  }
  const identity = await request(service === "github" ? "/user" : "/auth/whoami");
  if (!identity.ok)
    throw new ActAuthError(`The act credential identity read returned ${identity.status}`);
  const who: unknown = await identity.json();
  const expected = service === "github" ? config.owner.github : config.owner.email;
  const owner = stringField(who, "login");
  if (owner.toLowerCase() !== expected.toLowerCase())
    throw new ActAuthError("The released act credential belongs to a different owner");
  const tokenId =
    service === "dispatch"
      ? stringField(who, "token_id").trim()
      : `sha256:${createHash("sha256").update(token).digest("hex")}`;
  if (!tokenId)
    throw new ActAuthError("Dispatch did not identify the authenticated personal token");
  if (
    service === "dispatch" &&
    stringField(who, "session") &&
    stringField(who, "session") !== judgeSession
  )
    throw new ActAuthError("The Dispatch credential is bound to a different session");
  const eventHead = stringField(who, "event_head");
  const cursor = Number(eventHead);
  const safeHead = /^\d+$/.test(eventHead) && Number.isSafeInteger(cursor) ? cursor : undefined;
  return { request, tokenId, eventHead: safeHead };
}

export async function decodeActRead(response: Response): Promise<unknown> {
  if (!response.ok) throw new Error(`Act source read returned HTTP ${response.status}`);
  return response.json();
}

export async function dispatchActJson(response: Response): Promise<unknown> {
  const mediaType = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  if (
    (mediaType !== "application/json" && !mediaType?.endsWith("+json")) ||
    /^\s*attachment(?:;|$)/i.test(response.headers.get("content-disposition") ?? "")
  )
    throw new Error("Dispatch did not return a JSON response");
  return response.json();
}

export async function decodeDispatchActRead(path: string, response: Response): Promise<unknown> {
  const scopedNotFound = response.status === 404 && path.startsWith("/api/v2/events/");
  if (response.status !== 200 && !scopedNotFound)
    throw new Error(`Dispatch act read returned HTTP ${response.status}`);
  const payload = await dispatchActJson(response);
  if (!scopedNotFound) return payload;
  if (field(payload, "code") === "NOT_FOUND" && field(payload, "error") === "event not found")
    return undefined;
  throw new Error("Dispatch did not return an event or a scoped event-not-found response");
}

export async function writeRefusal(response: Response): Promise<string | undefined> {
  if (response.status !== 409) {
    await response.body?.cancel();
    return undefined;
  }
  const body: unknown = await response.json().catch(() => null);
  const code = stringField(asObject(field(body, "error")) ?? body, "code");
  if (
    [
      "ASK_EDITED",
      "ASK_WAITING_PERSON_CHANGED",
      "ASK_CLOSED",
      "ASK_NOT_OPEN",
      "ASK_ALREADY_ANSWERED",
      "REVIEW_VERSION_MOVED",
      "APPROVAL_REQUEST_MOVED",
    ].includes(code)
  )
    return code;
}
