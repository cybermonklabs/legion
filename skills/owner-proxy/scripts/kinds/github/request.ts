import { stringField } from "../../lib/json.ts";

const origin = "https://api.github.com";
export const githubTimeoutMs = 45_000;
export const githubDefaultAccept = "application/vnd.github+json";

export function apiUrl(path: string): URL {
  const url = new URL(path, origin);
  if (!path.startsWith("/") || url.origin !== origin || url.hash || url.username || url.password) {
    throw new Error("GitHub request must name an API path");
  }
  return url;
}

export class GitHubReadError extends Error {
  readonly status?: number;

  constructor(
    readonly path: string,
    message: string,
    options?: ErrorOptions & { status?: number }
  ) {
    super(`GitHub ${path}: ${message}`, options);
    this.status = options?.status;
  }
}

export function githubReadError(path: string, error: unknown): GitHubReadError {
  const message = error instanceof Error ? error.message : String(error);
  return new GitHubReadError(path, message, {
    cause: error,
    ...(error instanceof GitHubReadError && { status: error.status }),
  });
}

const responsePaths = new WeakMap<Response, string>();

export function githubResponsePath(response: Response): string | undefined {
  return responsePaths.get(response);
}

export function withGitHubResponsePath(response: Response, path?: string): Response {
  if (path) responsePaths.set(response, path);
  return response;
}

type BodyFailureObserver = (reason: unknown, answeredWithoutFact?: true) => Promise<void>;
const bodyFailures = new WeakMap<Response, BodyFailureObserver>();

export function observeGitHubBodyFailure(
  response: Response,
  failed: BodyFailureObserver
): Response {
  bodyFailures.set(response, failed);
  return response;
}

export async function decodeGitHubBody<T>(
  response: Response,
  decode: () => Promise<T>,
  answeredWithoutFact?: (error: unknown) => boolean
): Promise<T> {
  try {
    return await decode();
  } catch (error) {
    await bodyFailures.get(response)?.(error, answeredWithoutFact?.(error) || undefined);
    throw error;
  }
}

export async function githubJson(
  response: Response,
  path: string,
  message = "invalid JSON"
): Promise<unknown> {
  return decodeGitHubBody(response, () => response.json()).catch((cause: unknown) => {
    throw new GitHubReadError(path, message, { cause });
  });
}

export async function githubAnsweredWithoutFact(
  response: Response,
  path: string,
  reason: unknown
): Promise<never> {
  const error = githubReadError(path, reason);
  await bodyFailures.get(response)?.(error, true);
  throw error;
}

export async function githubRequest(
  owner: string,
  token: string,
  path: string,
  accept = githubDefaultAccept,
  send: typeof fetch = fetch,
  observe?: (path: string) => void
): Promise<Response> {
  const target = apiUrl(path);
  if (!token) throw new Error("GitHub owner credential was not supplied");
  const headers = new Headers({
    Authorization: `Bearer ${token}`,
    Accept: githubDefaultAccept,
    "User-Agent": "owner-proxy",
    "X-GitHub-Api-Version": "2022-11-28",
  });
  const signal = AbortSignal.timeout(githubTimeoutMs);
  observe?.("/user");
  const user = await send(new URL("/user", origin), { headers, redirect: "manual", signal });
  if (!user.ok)
    throw new GitHubReadError("/user", `identity read returned HTTP ${user.status}`, {
      status: user.status,
    });
  const identity: unknown = await user.json().catch(() => {
    throw githubReadError("/user", "identity reply is not JSON");
  });
  if (stringField(identity, "login").toLowerCase() !== owner.toLowerCase()) {
    throw githubReadError("/user", "owner mismatch");
  }
  headers.set("Accept", accept);
  const route = target.pathname + target.search;
  observe?.(route);
  const response = await send(target, { headers, redirect: "manual", signal });
  if (
    response.status !== 302 ||
    !/^\/repos\/[^/]+\/[^/]+\/actions\/artifacts\/\d+\/zip$/.test(target.pathname)
  ) {
    return withGitHubResponsePath(response, route);
  }
  await response.body?.cancel();
  const asset = URL.parse(response.headers.get("location") ?? "");
  if (
    asset?.protocol !== "https:" ||
    asset.username ||
    asset.password ||
    asset.port ||
    ![".actions.githubusercontent.com", ".blob.core.windows.net"].some((suffix) =>
      asset.hostname.endsWith(suffix)
    )
  ) {
    throw githubReadError(route, "artifact redirected outside the download service");
  }
  const archive = asset.origin + asset.pathname;
  observe?.(archive);
  return withGitHubResponsePath(await send(asset, { redirect: "manual", signal }), archive);
}
