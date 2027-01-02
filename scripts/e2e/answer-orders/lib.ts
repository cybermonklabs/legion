// Pieces of scripts/e2e/answer-orders.ts (scripts/e2e/docs/answer-orders.md): the copy's parts as
// AGENT_SYSTEM names them, the person's Dispatch calls, the evidence snapshots, the gate observer's
// files and the single collector of ordinals.
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, readlinkSync, renameSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

export type System = {
  directory: string;
  commit: string;
  project: string;
  person: string;
  postgres: { url: string; databases: Record<string, string> };
  listener: { url: string; token_file: string; log: string };
  dispatch: { url: string; token_file: string; log: string };
  broker?: { url: string; log: string };
  kubernetes?: { kubeconfig: string; kubectl: string; namespace: string; logs: string };
  daemon?: { deployment: string; operatorTokenFile: string; config: string };
};

export const system = (): System => JSON.parse(readFileSync(process.env.AGENT_SYSTEM ?? "", "utf8"));

export const now = () => new Date().toISOString();
export const sleep = (ms: number) => Bun.sleep(ms);

/** Writes a file whole: readers never see half of it. */
export function install(file: string, text: string) {
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(`${file}.new`, text, { mode: 0o600 });
  renameSync(`${file}.new`, file);
}
export const json = (value: unknown) => `${JSON.stringify(value, null, 2)}\n`;

/** One collector of ordinals for a case: every observation and action of the driver takes the next. */
export class Ordinals {
  private next = 1;
  readonly log: { ordinal: number; what: string; at: string }[] = [];
  take(what: string): number {
    const ordinal = this.next++;
    this.log.push({ ordinal, what, at: now() });
    return ordinal;
  }
}

export type Answer = { status: number; text: string; body: unknown; headers: Headers };

/** A call to Dispatch as the copy's person, whose identity is the trusted header. */
export async function asPerson(sys: System, method: string, path: string, body?: unknown): Promise<Answer> {
  const answer = await fetch(`${sys.dispatch.url}${path}`, {
    method,
    headers: { "content-type": "application/json", "x-dispatch-user": sys.person },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await answer.text();
  let parsed: unknown = null;
  try {
    parsed = JSON.parse(text);
  } catch {}
  return { status: answer.status, text, body: parsed, headers: answer.headers };
}

export async function must(answer: Promise<Answer>, what: string): Promise<Record<string, unknown>> {
  const got = await answer;
  if (got.status < 200 || got.status > 299) throw new Error(`${what} answered ${got.status}: ${got.text}`);
  if (typeof got.body !== "object" || got.body === null) throw new Error(`${what} answered no JSON object: ${got.text}`);
  return got.body as Record<string, unknown>;
}

/** The evidence reads run as a role of their own: a session as Dispatch's role would count as a
 * Dispatch process without identity and make the production DispatchTargets refuse the move. */
export const evidenceRole = "answer_orders_evidence";

export async function run(argv: string[], env: Record<string, string> = {}): Promise<{ code: number; out: string; err: string }> {
  const child = Bun.spawn(argv, { env: { ...process.env, ...env }, stdout: "pipe", stderr: "pipe" });
  const [out, err, code] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited]);
  return { code, out, err };
}

export function asRole(url: string, role: string): string {
  const u = new URL(url);
  u.username = role;
  u.password = "";
  return u.toString();
}

export async function makeEvidenceRole(sys: System) {
  const admin = sys.postgres.databases.dispatch;
  const sql = `do $$ begin if not exists (select from pg_roles where rolname = '${evidenceRole}') then
      create role ${evidenceRole} login; end if; end $$;
    grant connect on database dispatch to ${evidenceRole};
    grant usage on schema public to ${evidenceRole};
    grant select on all tables in schema public to ${evidenceRole};
    do $$ begin if exists (select from pg_roles where rolname = 'dispatch_reader') then
      grant dispatch_reader to ${evidenceRole}; end if; end $$;`;
  const done = await run(["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", admin, "-c", sql]);
  if (done.code !== 0) throw new Error(`the evidence role: ${done.err}`);
}

/** One snapshot from dispatch-evidence.sql, as the evidence role, in one read-only transaction. */
export async function snapshot(sys: System, sqlFile: string, origin: string, recipient: string, kind: string): Promise<Record<string, unknown>> {
  const url = asRole(sys.postgres.databases.dispatch, evidenceRole);
  const read = await run(
    ["psql", "-X", "-qAt", "-w", "-v", `origin=${origin}`, "-v", `recipient=${recipient}`, "-v", `kind=${kind}`, "-f", sqlFile, url],
    { PGAPPNAME: "answer-orders-evidence" }
  );
  if (read.code !== 0) throw new Error(`snapshot: ${read.err}`);
  const line = read.out.split("\n").find((each) => each.startsWith("{"));
  if (!line) throw new Error(`snapshot printed no JSON: ${read.out}`);
  return JSON.parse(line) as Record<string, unknown>;
}

/** A string field of a JSON object, or "". */
export const text = (value: unknown, key: string): string => {
  if (typeof value !== "object" || value === null || !(key in value)) return "";
  const found = (value as Record<string, unknown>)[key];
  return typeof found === "string" ? found : "";
};

export async function query(sys: System, sql: string): Promise<string> {
  const url = asRole(sys.postgres.databases.dispatch, evidenceRole);
  const read = await run(["psql", "-X", "-qAt", "-w", url, "-c", sql], { PGAPPNAME: "answer-orders-evidence" });
  if (read.code !== 0) throw new Error(`query: ${read.err}`);
  return read.out.trim();
}

/** The SHA-256 of the executables of the running processes whose program is NAME. */
export function processes(name: string): { pid: number; sha256: string }[] {
  const found: { pid: number; sha256: string }[] = [];
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue;
    try {
      const exe = readlinkSync(`/proc/${entry}/exe`).replace(/ \(deleted\)$/, "");
      if (exe.split("/").at(-1) !== name) continue;
      const bytes = readFileSync(`/proc/${entry}/exe`);
      found.push({ pid: Number(entry), sha256: createHash("sha256").update(bytes).digest("hex") });
    } catch {}
  }
  return found;
}

// The gate observer's files (overlay/answer_gate_acceptance.go.txt).
export type GateEvent = Record<string, unknown> & { event: string; case: string; writer: string; n: number };

export class Gate {
  private seen = 0;
  constructor(readonly dir: string) {
    mkdirSync(dir, { recursive: true });
  }
  arm(arm: { case: string; origin: string; hold: string[]; control: string | null; recipient: string }) {
    install(join(this.dir, "armed.json"), json(arm));
  }
  disarm() {
    install(join(this.dir, "armed.json"), json({}));
  }
  release(id: string, writer: "engine" | "harness" | "both", barrier = "") {
    install(join(this.dir, `release-${id}-${writer}`), barrier);
  }
  /** The gate's events since the last call. */
  events(): GateEvent[] {
    const file = join(this.dir, "gate.jsonl");
    if (!existsSync(file)) return [];
    const lines = readFileSync(file, "utf8").split("\n").filter(Boolean);
    const fresh = lines.slice(this.seen).map((line) => JSON.parse(line) as GateEvent);
    this.seen = lines.length;
    return fresh;
  }
}

/** Waits for a condition, polling every 20 ms; gives the value, or throws after `within` ms. */
export async function until<T>(what: string, within: number, test: () => Promise<T | undefined> | T | undefined): Promise<T> {
  const end = Date.now() + within;
  for (;;) {
    const value = await test();
    if (value !== undefined && value !== null && value !== false) return value as T;
    if (Date.now() > end) throw new Error(`waited ${within} ms for ${what}`);
    await sleep(20);
  }
}

/** Lines of Dispatch's log that name the production terminal-evidence read for an origin. */
export function terminalReads(log: string, origin: string): number {
  if (!existsSync(log)) return -1;
  return readFileSync(log, "utf8")
    .split("\n")
    .filter((line) => line.includes("answer terminal evidence read") && line.includes(origin)).length;
}
