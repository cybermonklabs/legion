import { existsSync, lstatSync, readdirSync, realpathSync } from "node:fs";
import path from "node:path";
import type {
  ArtifactVersionText,
  Ask,
  Comment,
  IssueDetails,
  IssueSummary,
  MessageRead,
} from "@legion/contracts";
import { DISPATCH_ASKS_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { ArtifactV2, Version } from "@legion/contracts/dispatch-api-v2";
import { outage } from "@legion/contracts/http-status";
import { everyRow, type ListPage } from "@legion/contracts/whole-list";
import { credentialDeadline, type RequestCredential } from "@legion/envoy-client/bearer";
import { type DispatchEnvironment, dispatchSettings } from "@legion/envoy-client/dispatch-config";
import { envoyConfigPath, readEnvoyConfig } from "@legion/envoy-client/envoy-config";
import { messageFor } from "@legion/envoy-client/errors";

export type Fetch = (url: string, init: RequestInit) => Promise<Response>;

export type Sleep = (ms: number) => Promise<void>;

export interface CliIo {
  readonly env: DispatchEnvironment;
  readonly cwd: string;
  readonly fetch: Fetch;
  readonly sleep: Sleep;
  readonly out: (line: string) => void;
  readonly err: (line: string) => void;
}

export function processIo(): CliIo {
  return {
    env: process.env,
    cwd: process.cwd(),
    fetch: (url, init) => fetch(url, init),
    sleep: (ms) => Bun.sleep(ms),
    out: (line) => console.log(line),
    err: (line) => console.error(line),
  };
}

export interface DispatchCredentials {
  readonly url: string;
  readonly credential: RequestCredential;
}

export async function resolveDispatch(
  env: DispatchEnvironment,
  cwd: string
): Promise<DispatchCredentials> {
  let file: string;
  try {
    file = envoyConfigPath("command", env);
  } catch (error) {
    throw new Error(`Dispatch is not configured: ${messageFor(error)}`);
  }
  const resolution = await dispatchSettings(env, await readEnvoyConfig(file, env, { cwd }));
  if (!resolution.enabled) {
    throw new Error(`Dispatch is not configured: ${resolution.error ?? resolution.notice}`);
  }
  return { url: resolution.url, credential: resolution.credential };
}

const READ_TRIES = 6;
export const REQUEST_TIMEOUT_MS = 60_000;

export function backoffMs(n: number): number {
  return Math.min(30_000, 1000 * 2 ** (n - 1));
}

export async function dispatchGet(
  credential: RequestCredential,
  fetchImpl: Fetch,
  url: string,
  timeoutMs = REQUEST_TIMEOUT_MS
): Promise<Response> {
  const deadline = AbortSignal.timeout(timeoutMs);
  return fetchImpl(url, {
    method: "GET",
    headers: {
      Accept: "application/json",
      ...(await credential.headers("GET", url, undefined, credentialDeadline(deadline, timeoutMs))),
    },
    redirect: "manual",
    signal: deadline,
  });
}

export function fetchWithAsks(url: string, init: RequestInit): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set(DISPATCH_ASKS_HEADER, "1");
  return fetch(url, { ...init, headers });
}

export function documentAt<Row extends { readonly slug?: unknown }>(
  rows: readonly Row[],
  slug: string
): Row | undefined {
  return rows.find((row) => row.slug === slug) ?? (rows.length === 1 ? rows[0] : undefined);
}

export class ProductionDispatch {
  readonly #base: string;
  readonly #credential: RequestCredential;
  readonly #fetch: Fetch;
  readonly #sleep: Sleep;
  readonly #timeoutMs: number;

  constructor(
    credentials: DispatchCredentials,
    fetchImpl: Fetch,
    sleep: Sleep,
    timeoutMs = REQUEST_TIMEOUT_MS
  ) {
    this.#base = credentials.url.replace(/\/+$/, "");
    this.#credential = credentials.credential;
    this.#fetch = fetchImpl;
    this.#sleep = sleep;
    this.#timeoutMs = timeoutMs;
  }

  get<T>(route: string): Promise<T> {
    return this.#get(route);
  }

  async issues(): Promise<IssueSummary[]> {
    const answer = await this.#get<unknown>(["api", "v1", "issues"]);
    if (!Array.isArray(answer)) {
      throw new Error("GET /api/v1/issues answered something other than a JSON array of issues");
    }
    return answer as IssueSummary[];
  }

  issue(key: string): Promise<IssueDetails> {
    return this.#get(["api", "v1", "issues", key]);
  }

  comments(key: string): Promise<Comment[]> {
    return this.#list(["api", "v1", "issues", key, "comments"]);
  }

  messages(key: string): Promise<MessageRead[]> {
    return this.#list(["api", "v1", "issues", key, "messages"]);
  }

  asks(key: string): Promise<Ask[]> {
    return this.#list(["api", "v1", "issues", key, "asks"]);
  }

  artifact(
    id: string,
    include?: "blocks" | "text" | "text,blocks"
  ): Promise<ArtifactV2> {
    return this.#get(
      ["api", "v2", "artifacts", id],
      include === undefined ? undefined : { include }
    );
  }

  async artifactMarkdown(id: string): Promise<string> {
    const { markdown } = await this.artifact(id, "text");
    if (markdown === undefined) throw new Error(`Dispatch's artifact ${id} is no document`);
    return markdown;
  }

  artifactVersions(id: string): Promise<Version[]> {
    return this.#rows(["api", "v2", "artifacts", id, "versions"], {}, (version) =>
      String(version.number)
    );
  }

  artifactVersion(id: string, version: number): Promise<ArtifactVersionText> {
    return this.#get(["api", "v2", "artifacts", id, "versions", String(version)]);
  }

  async projectArtifact(project: string, slug: string): Promise<ArtifactV2> {
    const list = ["api", "v2", "projects", project, "artifacts"];
    const rows = await this.#rows<ArtifactV2>(list, { issue: "none", slug }, ({ id }) => id);
    const row = documentAt(rows, slug);
    if (row === undefined)
      throw new Error(`project ${project} has ${rows.length} documents that answer to ${slug}`);
    return row;
  }

  #rows<Row>(
    segments: readonly string[],
    query: Readonly<Record<string, string>>,
    keyOf: (row: Row) => string
  ): Promise<Row[]> {
    return everyRow(
      ({ limit, offset }) =>
        this.#get<ListPage<Row>>(segments, {
          ...query,
          limit: String(limit),
          offset: String(offset),
        }),
      keyOf,
      `GET ${describe(segments, query)} answered another list on each reading`
    );
  }

  async #list<T>(segments: readonly string[], query?: Record<string, string>): Promise<T[]> {
    const answer = await this.#get<unknown>(segments, query);
    if (!Array.isArray(answer)) {
      throw new Error(
        `GET ${describe(segments, query)} answered something other than a JSON array`
      );
    }
    return answer as T[];
  }

  async #get<T>(route: string | readonly string[], query?: Record<string, string>): Promise<T> {
    const shown = typeof route === "string" ? route : describe(route, query);
    if (!shown.startsWith("/")) throw new Error("Dispatch GET requires a path starting with /");
    const url = new URL(`${this.#base}${shown}`);
    let last = "";
    for (let attempt = 1; attempt <= READ_TRIES; attempt++) {
      if (attempt > 1) await this.#sleep(backoffMs(attempt - 1));
      let response: Response;
      try {
        response = await dispatchGet(
          this.#credential,
          this.#fetch,
          url.toString(),
          this.#timeoutMs
        );
      } catch (error) {
        last = `failed: ${messageFor(error)}`;
        continue;
      }
      const { status } = response;
      if (status >= 300 && status < 400 && status !== 304) {
        await response.body?.cancel().catch(() => {});
        throw new Error(`GET ${shown} answered ${status}; redirects are not followed`);
      }
      let text: string;
      try {
        text = await response.text();
      } catch (error) {
        last = `failed: ${messageFor(error)}`;
        continue;
      }
      if (response.ok) {
        try {
          return JSON.parse(text) as T;
        } catch {
          throw new Error(`GET ${shown} answered ${response.status} with a body that is not JSON`);
        }
      }
      if (outage(response.status)) {
        last = `answered ${response.status}`;
        continue;
      }
      throw new Error(`GET ${shown} answered ${response.status}${dispatchError(text)}`);
    }
    throw new Error(`GET ${shown} ${last} on each of ${READ_TRIES} tries`);
  }
}

function describe(segments: readonly string[], query?: Record<string, string>): string {
  const pathname = `/${segments.map((segment) => encodeURIComponent(segment)).join("/")}`;
  const search = query === undefined ? "" : `?${new URLSearchParams(query).toString()}`;
  return `${pathname}${search}`;
}

function dispatchError(text: string): string {
  try {
    const shape = JSON.parse(text) as { error?: unknown; code?: unknown };
    if (typeof shape.error === "string") {
      return ` ${typeof shape.code === "string" ? shape.code : "ERROR"}: ${shape.error}`;
    }
  } catch {}
  return " with a body that is not Dispatch's error JSON";
}

export function checkoutAbove(target: string): string | undefined {
  let current = resolveExisting(path.resolve(target));
  for (;;) {
    if (holdsRepository(path.join(current, ".git")) || holdsRepository(path.join(current, ".jj"))) {
      return current;
    }
    const parent = path.dirname(current);
    if (parent === current) return undefined;
    current = parent;
  }
}

function holdsRepository(marker: string): boolean {
  if (!existsSync(marker)) return false;
  try {
    return !lstatSync(marker).isDirectory() || readdirSync(marker).length > 0;
  } catch {
    return true;
  }
}

export function resolveExisting(absolute: string): string {
  const rest: string[] = [];
  let current = absolute;
  while (!existsSync(current)) {
    const parent = path.dirname(current);
    if (parent === current) return absolute;
    rest.unshift(path.basename(current));
    current = parent;
  }
  return path.join(realpathSync(current), ...rest);
}

export function outRefusal(out: string): string | undefined {
  const resolved = resolveExisting(path.resolve(out));
  const checkout = checkoutAbove(resolved);
  if (checkout === undefined) return undefined;
  return `Output directory ${resolved} is inside the checkout ${checkout}. Production text must stay out of a checkout, where git or jj can record it. Name a directory outside every checkout.`;
}

const RFC3339 =
  /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/;

export function parseInstant(text: string): bigint | undefined {
  const match = RFC3339.exec(text);
  if (match === null) return undefined;
  const [, year, month, day, hour, minute, second, fraction, zulu, sign, offsetH, offsetM] = match;
  const parts = [year, month, day, hour, minute, second].map(Number) as [
    number,
    number,
    number,
    number,
    number,
    number,
  ];
  const [y, mo, d, h, mi, s] = parts;
  if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 60) return undefined;
  let seconds = BigInt(Date.UTC(y, mo - 1, d, h, mi, s) / 1000);
  if (zulu === undefined) {
    const offset = (Number(offsetH) * 60 + Number(offsetM)) * 60;
    seconds -= BigInt(sign === "-" ? -offset : offset);
  }
  const nanos = BigInt((fraction ?? "").padEnd(9, "0"));
  return seconds * 1_000_000_000n + nanos;
}

export interface Window {
  readonly since: bigint;
  readonly until: bigint;
}

export function parseWindow(since: string, until: string): Window | string {
  const from = parseInstant(since);
  if (from === undefined) {
    return `--since ${since} is not an RFC 3339 time, for example 2026-10-16T00:00:00Z`;
  }
  const to = parseInstant(until);
  if (to === undefined) {
    return `--until ${until} is not an RFC 3339 time, for example 2026-10-23T00:00:00Z`;
  }
  if (from >= to) return `--since ${since} is not before --until ${until}`;
  return { since: from, until: to };
}

export function inWindow(window: Window, createdAt: string): boolean {
  const at = parseInstant(createdAt);
  if (at === undefined)
    throw new Error(`Dispatch gave created_at ${createdAt}, not an RFC 3339 time`);
  return at >= window.since && at < window.until;
}

export function byCreatedAt(a: { created_at: string }, b: { created_at: string }): number {
  const left = parseInstant(a.created_at) ?? 0n;
  const right = parseInstant(b.created_at) ?? 0n;
  return left < right ? -1 : left > right ? 1 : 0;
}

export async function mapLimit<T, R>(
  items: readonly T[],
  limit: number,
  fn: (item: T, index: number) => Promise<R>
): Promise<R[]> {
  const results = new Array<R>(items.length);
  let next = 0;
  const worker = async (): Promise<void> => {
    while (next < items.length) {
      const index = next++;
      results[index] = await fn(items[index] as T, index);
    }
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
  return results;
}
