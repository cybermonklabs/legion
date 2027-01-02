import { appendFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { splitDatabaseUrl } from "@legion/dispatch-e2e/pg-url";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { newDpopKey } from "../../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../../packages/cipher-client/src/projected-token";
import { BrokerTokenClient } from "../../../packages/cipher-client/src/token-client";

export type Json = Record<string, unknown>;

export function note(line: string): void {
  console.log(`   ${line}`);
}

/**
 * Records that this run reported the case NAME, in the file `LEGION_E2E_CASE_RECEIPTS` names.
 * A run outside a build Job, where that name is unset, records nothing.
 */
export function reportCase(name: string): void {
  const receipts = process.env.LEGION_E2E_CASE_RECEIPTS;
  if (receipts === undefined || receipts === "") return;
  appendFileSync(receipts, `${name}\n`);
}

export async function dispatchCall(
  base: string,
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<unknown> {
  const response = await fetch(new URL(path, base), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}

export async function devSignIn(base: string, login: string): Promise<string> {
  const path = `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
  const response = await fetch(new URL(path, base), { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  }
  return cookie;
}

export function issuePath(key: string, rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(key)}${rest}`;
}

export async function publishRoleHolders(
  base: string,
  key: string,
  holders: Record<string, string>
): Promise<void> {
  const brokerUrl = process.env.AGENT_SECRETS_URL;
  const subjectFile = process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE;
  if (!brokerUrl || !subjectFile) {
    throw new Error(
      "Role-holder seeds need the harness's local broker URL and fixture identity file"
    );
  }
  const project = key.slice(0, key.indexOf("-"));
  const session = `legion-daemon:${project}`;
  const path = `/api/v2/issues/${encodeURIComponent(key)}/role-holder-set`;
  const proofKey = await newDpopKey();
  const client = new BrokerTokenClient({
    brokerUrl,
    key: proofKey,
    launcherCredential: false,
    session,
    subject: projectedToken(subjectFile, "AGENT_SECRETS_MACHINE_TOKEN_FILE"),
  });
  try {
    const { accessToken } = await client.token();
    await dispatchCall(
      base,
      "PUT",
      path,
      {
        Authorization: `DPoP ${accessToken}`,
        DPoP: await proofKey.proof({
          accessToken,
          method: "PUT",
          url: new URL(path, base).href,
        }),
      },
      {
        actor: { id: session, kind: "session" },
        holders: Object.entries(holders).map(([role, holder]) => ({ role, session: holder })),
      }
    );
    note(`${key}: role holders published as broker-proven ${session}`);
  } finally {
    client.close();
  }
}

export function repositoryIdOf(ids: Readonly<Record<string, number>>, repository: string): number {
  const id = ids[repository];
  if (id === undefined) throw new Error(`the fixture names no GitHub id for ${repository}`);
  return id;
}

export async function publishPullRequestEnvelope(
  nats: NatsConnection,
  repo: string,
  payload: Record<string, string>,
  idPrefix: string,
  eventID = `${idPrefix}-${payload.number}-${payload.action}-${String(payload.head_sha).slice(0, 7)}`
): Promise<string> {
  const [owner, name] = repo.split("/");
  const subject = `notifications.github.${String(owner).replaceAll(".", "_")}.${String(name).replaceAll(".", "_")}.pr.${payload.number}`;
  nats.publish(
    subject,
    JSON.stringify({
      dedupe_key: eventID,
      event_id: eventID,
      issued_at: Date.now(),
      payload: JSON.stringify(payload),
      payload_summary: subject,
      source: "github",
      source_event_id: eventID,
      topic: subject,
      trace_id: eventID,
    })
  );
  await nats.flush();
  return subject;
}

export async function awaitDeliveryIntake(
  nats: NatsConnection,
  waitMs: number,
  pollMs: number
): Promise<void> {
  const manager = await jetstreamManager(nats);
  const deadline = Date.now() + waitMs;
  let state = "not read";
  for (;;) {
    try {
      const info = await manager.consumers.info("ENVOY_NOTIFICATIONS", "delivery-events");
      if (info.push_bound) return;
      state = "created, not push-bound";
    } catch (error) {
      state = error instanceof Error ? error.message : String(error);
    }
    if (Date.now() >= deadline) {
      throw new Error(`delivery-events is ${state} after ${waitMs} ms`);
    }
    await Bun.sleep(pollMs);
  }
}

/** Every user of the machine can read a process's arguments, and only its owner its environment. */
export function psqlTarget(databaseUrl: string): { url: string; env: NodeJS.ProcessEnv } {
  const { url, password } = splitDatabaseUrl(databaseUrl);
  return {
    url,
    env: password === undefined ? process.env : { ...process.env, PGPASSWORD: password },
  };
}

export async function psql(databaseUrl: string, statement: string): Promise<string> {
  const { url, env } = psqlTarget(databaseUrl);
  const child = Bun.spawn(
    ["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
    { env, stderr: "pipe", stdout: "pipe" }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 0) throw new Error(`psql exited ${code}: ${stderr.trim()}`);
  return stdout.trim();
}

export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly wallMs: number;
}

export async function runDispatchCommand(
  command: readonly string[],
  argv: readonly string[],
  run: {
    readonly url: string;
    readonly token: string;
    readonly session: string;
    readonly stdin?: string;
    readonly cwd?: string;
    readonly killAfterMs?: number;
    readonly env?: Readonly<Record<string, string>>;
  }
): Promise<DispatchRun> {
  const home = mkdtempSync(join(tmpdir(), "dispatch-cli-"));
  try {
    const started = performance.now();
    const child = Bun.spawn([...command, ...argv], {
      cwd: run.cwd,
      env: {
        ...run.env,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: run.session,
        DISPATCH_TOKEN: run.token,
        DISPATCH_URL: run.url,
        HOME: home,
        PATH: process.env.PATH ?? "",
      },
      stderr: "pipe",
      stdin: run.stdin === undefined ? "ignore" : new Blob([run.stdin]),
      stdout: "pipe",
    });
    const killer =
      run.killAfterMs === undefined ? undefined : setTimeout(() => child.kill(), run.killAfterMs);
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    clearTimeout(killer);
    return { code, stderr, stdout, wallMs: Math.round(performance.now() - started) };
  } finally {
    rmSync(home, { force: true, recursive: true });
  }
}
