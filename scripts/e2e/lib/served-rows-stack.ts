import { appendFileSync, existsSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

export interface Stack {
  root: string;
  work: string;
  evidence: string;
  head: string;
  stackCommit: string;
  mainStack: boolean;
  launchHelper: { copy: "head" | "merge-base"; commit: string };
  tokenSeed: string;
  legion: string;
  claude: Record<string, { path: string; version: string; sha256: string }>;
  plugin: string;
  pluginManifest: { name: string; version: string; daemonApiVersion: number };
  bun: string;
  nats: string;
  envoy: string;
  envoyTokenFile: string;
  dispatch: string;
  mainDispatch: string;
  agentTokenFile: string;
  storeDsn: string;
  heartbeatMs: number;
  liveWindow: string;
  goneHorizon: string;
  control: string;
  chromium: string;
  launch: string;
  seamBridge: string;
}

export function readStack(path: string): Stack {
  return JSON.parse(readFileSync(path, "utf8")) as Stack;
}

export function pgUrl(dsn: string): URL {
  if (/^postgres(ql)?:\/\//.test(dsn)) return new URL(dsn);
  const keys: Record<string, string> = {};
  for (const match of dsn.matchAll(/(\w+)\s*=\s*(?:'((?:[^'\\]|\\.)*)'|(\S+))/g))
    keys[match[1] as string] = (match[2] ?? match[3] ?? "").replace(/\\(.)/g, "$1");
  const url = new URL("postgres://localhost/");
  url.hostname = keys.host ?? keys.hostaddr ?? "localhost";
  url.port = keys.port ?? "5432";
  url.username = encodeURIComponent(keys.user ?? "");
  url.password = encodeURIComponent(keys.password ?? "");
  url.pathname = `/${encodeURIComponent(keys.dbname ?? "")}`;
  if (keys.sslmode) url.searchParams.set("sslmode", keys.sslmode);
  return url;
}

export const PERSON = "served-rows";

export class RowFailure extends Error {
  constructor(
    readonly assertion: string,
    readonly detail: unknown
  ) {
    super(`${assertion}: ${typeof detail === "string" ? detail : JSON.stringify(detail)}`);
  }
}

export function check(condition: boolean, assertion: string, detail: unknown = {}): void {
  if (!condition) throw new RowFailure(assertion, detail);
}

export function sleep(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

export function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null && name in value
    ? Reflect.get(value, name)
    : undefined;
}

export class RunRecord {
  constructor(readonly path: string) {}
  emit(event: object): void {
    const line = `${JSON.stringify({ at: Date.now(), ...event })}\n`;
    appendFileSync(this.path, line);
    process.stdout.write(line);
  }
}

export function rowDirectory(stack: Stack, pin: string, row: string): string {
  const directory = join(stack.evidence, "rows", `${row}-${pin}`);
  mkdirSync(directory, { recursive: true });
  return directory;
}

export type ShownState =
  | "send-once-after-resume"
  | "session-gone"
  | "cannot-tell"
  | "take-record-not-saved"
  | "undecided-held-line"
  | "stop-could-not-stop";

export type Screenshots = Partial<
  Record<ShownState, { at: number; file?: string; error?: string }>
>;

export interface Hidden {
  name: string;
  value: string;
  password?: boolean;
}

export function missingScreenshots(
  kept: Screenshots,
  states: readonly ShownState[]
): string | undefined {
  const missing = states.filter((state) => kept[state]?.file === undefined);
  if (missing.length === 0) return undefined;
  return `no screenshot of ${missing
    .map((state) => `${state} (${kept[state]?.error ?? "never taken"})`)
    .join("; ")}`;
}

const PASSWORD_LENGTH = 8;

function sought({ value, password }: Hidden): boolean {
  return value !== "" && (!password || value.length >= PASSWORD_LENGTH);
}

function forms(value: string): string[] {
  const escaped = JSON.stringify(value).slice(1, -1);
  return escaped === value ? [value] : [value, escaped];
}

export function privateIn(text: string, hidden: readonly Hidden[]): string[] {
  return hidden
    .filter((h) => sought(h) && forms(h.value).some((form) => text.includes(form)))
    .map(({ name }) => name);
}

export function withoutPrivate(text: string, hidden: readonly Hidden[]): string {
  return hidden
    .filter(sought)
    .flatMap(({ name, value }) => forms(value).map((form) => ({ name, form })))
    .sort((a, b) => b.form.length - a.form.length)
    .reduce((kept, { name, form }) => kept.replaceAll(form, `<${name}>`), text);
}

export async function waitFor<T>(
  what: string,
  probe: () => T | Promise<T>,
  capMs: number,
  paceMs = 50
): Promise<NonNullable<T>> {
  const until = Date.now() + capMs;
  let last: unknown;
  for (;;) {
    const value = await probe();
    if (value) return value as NonNullable<T>;
    last = value;
    if (Date.now() >= until) {
      const again = await probe();
      if (again) return again as NonNullable<T>;
      throw new Error(
        `${what} did not happen within ${capMs} ms; last read ${JSON.stringify(last)}`
      );
    }
    await sleep(paceMs);
  }
}

export function jsonLines(path: string): Record<string, unknown>[] {
  if (!existsSync(path)) return [];
  const text = readFileSync(path, "utf8");
  const complete = text.slice(0, text.lastIndexOf("\n") + 1);
  return complete.split("\n").flatMap((line) => {
    if (line.trim() === "") return [];
    try {
      return [JSON.parse(line) as Record<string, unknown>];
    } catch {
      return [];
    }
  });
}

export function percentile(values: readonly number[], p: number): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)];
}

let seed: string | undefined;
let made = 0;

export function seedTokens(value: string): void {
  seed = value;
  made = 0;
}

export function token(label: string): string {
  const hex =
    seed === undefined
      ? [...crypto.getRandomValues(new Uint8Array(5))]
          .map((byte) => byte.toString(16).padStart(2, "0"))
          .join("")
      : new Bun.CryptoHasher("sha256")
          .update(`${seed}\0${++made}\0${label}`)
          .digest("hex")
          .slice(0, 10);
  return `SR${label.toUpperCase().replace(/[^A-Z0-9]/g, "")}-${hex}`;
}

export const TOKEN = /SR[A-Z0-9]+-[0-9a-f]{10}/g;
