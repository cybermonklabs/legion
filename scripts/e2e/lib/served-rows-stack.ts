// The served rows' run: the stack claude-served-rows.sh started, the run's record, and the waits
// and checks every row shares. A row fails on a `RowFailure` naming the assertion it failed; any
// other error is a step of the rig that failed, which fails the row too, with its own words.
import { appendFileSync, existsSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

/** The stack claude-served-rows.sh built and started, as its stack.json records it. */
export interface Stack {
  root: string;
  work: string;
  evidence: string;
  head: string;
  // The commit every part of the stack was built from: `head`, or with --main-stack the merge base
  // of main and `head`, while the driver stays `head`'s.
  stackCommit: string;
  // Main's whole stack (--main-stack), whose Dispatch keeps no write receipts.
  mainStack: boolean;
  // Whose TestServedRowsLaunch built `launch`: the head's, or on main's stack the merge base's own
  // where the merge base holds one.
  launchHelper: { copy: "head" | "merge-base"; commit: string };
  // The seed of the run's tokens (--token-seed), empty where they are fresh.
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
  // main's Dispatch, a build older than the handoff record, which handoff-main-dispatch's session
  // reaches; empty where the run selected no such row and started none.
  mainDispatch: string;
  agentTokenFile: string;
  storeDsn: string;
  heartbeatMs: number;
  liveWindow: string;
  goneHorizon: string;
  control: string;
  chromium: string;
  // What TestServedRowsLaunch wrote: the stack's launch builder's command line and environment.
  launch: string;
  // The internal/claudebridge test binary with TestServedRowsSeamBridge, for the seam rows; empty
  // on main's stack, which runs none.
  seamBridge: string;
}

export function readStack(path: string): Stack {
  return JSON.parse(readFileSync(path, "utf8")) as Stack;
}

/** The PostgreSQL DSN `dsn`, a postgres:// URL or libpq's keyword form (`host='…' port='…'`, as
 *  lib/loopback-dsn.sh writes it), as a postgres:// URL. */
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

/** The person every browser request and every Send of the run is. */
export const PERSON = "served-rows";

/** An assertion a row makes that the run found false. */
export class RowFailure extends Error {
  constructor(
    readonly assertion: string,
    readonly detail: unknown
  ) {
    super(`${assertion}: ${typeof detail === "string" ? detail : JSON.stringify(detail)}`);
  }
}

/** Fails the row on `assertion` unless `condition` holds, keeping `detail` beside it. */
export function check(condition: boolean, assertion: string, detail: unknown = {}): void {
  if (!condition) throw new RowFailure(assertion, detail);
}

export function sleep(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

/** The member `name` of `value` where `value` is an object that has it; undefined otherwise. */
export function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null && name in value
    ? Reflect.get(value, name)
    : undefined;
}

/** The run's record: one JSON line per event, in proof.jsonl and on stdout. */
export class RunRecord {
  constructor(readonly path: string) {}
  emit(event: object): void {
    const line = `${JSON.stringify({ at: Date.now(), ...event })}\n`;
    appendFileSync(this.path, line);
    process.stdout.write(line);
  }
}

/** A row's own directory of evidence under the run's, which it makes. */
export function rowDirectory(stack: Stack, pin: string, row: string): string {
  const directory = join(stack.evidence, "rows", `${row}-${pin}`);
  mkdirSync(directory, { recursive: true });
  return directory;
}

/** A state a person sees on the live view that a row keeps a screenshot of, as `<state>.png` in
 *  its directory beside its facts. */
export type ShownState =
  | "send-once-after-resume"
  | "session-gone"
  | "cannot-tell"
  | "take-record-not-saved"
  | "undecided-held-line"
  | "stop-could-not-stop";

/** What a row kept of each state it took: the screenshot's file, or why it has none. */
export type Screenshots = Partial<
  Record<ShownState, { at: number; file?: string; error?: string }>
>;

/** A value no screenshot may show, and the name a refusal gives it in place of the value; a
 *  password is looked for only at `PASSWORD_LENGTH` characters or more. */
export interface Hidden {
  name: string;
  value: string;
  password?: boolean;
}

/** The fault of a row that kept no screenshot of one of `states`, naming each such state and why,
 *  or undefined where it kept them all. */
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

/** The fewest characters a password has for a page to be refused over it (NIST SP 800-63B). A
 *  shorter one is no secret, and ordinary words hold it, as "specific" holds `ci`, the password of
 *  the CI's test databases. */
const PASSWORD_LENGTH = 8;

/** Whether `privateIn` looks for `hidden`'s value: not an empty one, nor a password shorter than
 *  `PASSWORD_LENGTH`. */
function sought({ value, password }: Hidden): boolean {
  return value !== "" && (!password || value.length >= PASSWORD_LENGTH);
}

/** The forms a text holds `value` in: as written, and escaped as inside a JSON string, as a line of
 *  Claude Code's stdout holds a path with a quote or a backslash. */
function forms(value: string): string[] {
  const escaped = JSON.stringify(value).slice(1, -1);
  return escaped === value ? [value] : [value, escaped];
}

/** The names of the values of `hidden` that `text` holds in any of their forms, leaving out an
 *  empty value and a password shorter than `PASSWORD_LENGTH`. */
export function privateIn(text: string, hidden: readonly Hidden[]): string[] {
  return hidden
    .filter((h) => sought(h) && forms(h.value).some((form) => text.includes(form)))
    .map(({ name }) => name);
}

/** `text` with each form of each value of `hidden` that `privateIn` looks for put in place by the
 *  value's name in angle brackets, so that a file the run keeps holds none of them. The longest
 *  goes first, so that a value inside another, a host name inside a path, leaves none of the
 *  outer one behind. */
export function withoutPrivate(text: string, hidden: readonly Hidden[]): string {
  return hidden
    .filter(sought)
    .flatMap(({ name, value }) => forms(value).map((form) => ({ name, form })))
    .sort((a, b) => b.form.length - a.form.length)
    .reduce((kept, { name, form }) => kept.replaceAll(form, `<${name}>`), text);
}

/**
 * Waits until `probe` gives a truthy value, asking every `paceMs`, and gives it back. Past `capMs`
 * it asks once more and throws, naming `what` and the last value read; a probe that throws ends the
 * wait with that error. The cap bounds a step of the rig, so a row whose fact never comes ends;
 * a row that asserts a bound judges the times it recorded, not this cap.
 */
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

/** Every whole JSON line of `path`, skipping a partial last line; none where it does not exist. */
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

/** The p-th percentile of `values` by the nearest-rank rule, undefined for none. */
export function percentile(values: readonly number[], p: number): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)];
}

let seed: string | undefined;
let made = 0;

/** Makes each later token of the run from `value` and the count of tokens made before it, so two
 *  runs given one seed that run the same rows on the same pins put the same tokens in their Sends,
 *  and the Messages stand-in answers both with the same bytes. */
export function seedTokens(value: string): void {
  seed = value;
  made = 0;
}

/** A token unique to the run, which a row puts in a Send's text to find it in every surface. */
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

/** The tokens `token` makes, as a pattern over any text. */
export const TOKEN = /SR[A-Z0-9]+-[0-9a-f]{10}/g;
