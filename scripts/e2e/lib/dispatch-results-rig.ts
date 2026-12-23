// The pieces of a driver that drives a real envoy-dispatch over HTTP, its own NATS and its own
// database, which verification-results.ts and results-many-heads.ts share
// (scripts/e2e/docs/lib/dispatch-results-rig.md): one request with the status checked, the dev
// sign-in's cookie, the role holders a project's Legion daemon publishes, a pull-request envelope
// on the bus, the wait for the delivery intake's bind, one psql statement, one run of a
// `dispatch` command, and one indented line of the driver's report. Importing it starts nothing.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type NatsConnection, StringCodec } from "nats";
import { newDpopKey } from "../../../packages/cipher-client/src/dpop";
import { projectedToken } from "../../../packages/cipher-client/src/projected-token";
import { BrokerTokenClient } from "../../../packages/cipher-client/src/token-client";

/** A JSON object as a request body takes it. */
export type Json = Record<string, unknown>;

/** Prints `line` indented under the step of the driver's report it belongs to. */
export function note(line: string): void {
  console.log(`   ${line}`);
}

/** One request to the server at `base`, with `body` as JSON where there is one, answering the
 *  parsed answer, or undefined for an empty one. A status other than 2xx throws, naming the
 *  method, the path, the status and the answer's words. */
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

/** The cookie `GET /auth/_dev/signin?login=<login>` sets for the person `login`, on a server run
 *  with DISPATCH_DEV_SIGNIN=1: `dsession=<value>`, ready for a Cookie header. Any answer but the
 *  redirect that sets it throws. */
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

/** The path of one issue's route: `/api/v1/issues/<key><rest>`. */
export function issuePath(key: string, rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(key)}${rest}`;
}

/** Publishes the whole role-holder set as the issue project's broker-proven daemon. */
export async function publishRoleHolders(
  base: string,
  key: string,
  holders: Record<string, string>
): Promise<void> {
  const brokerUrl = process.env.AGENT_SECRETS_URL;
  const subjectFile = process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE;
  if (!brokerUrl || !subjectFile) {
    throw new Error("Role-holder seeds need the harness's local broker URL and fixture identity file");
  }
  const project = key.slice(0, key.indexOf("-"));
  const session = `legion-daemon:${project}`;
  const path = issuePath(key, "/role-holders");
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

const codec = StringCodec();

/** Publishes one normalized `pull_request` envelope of `repo`, the shape Envoy relays and the
 *  shape Dispatch's intake reads: the envelope's `payload` is the flat string map, and its subject
 *  is `notifications.github.<owner>.<repo>.pr.<number>` with each segment's dots written `_`. Its
 *  event id is `<idPrefix>-<number>-<action>-<first 7 of head_sha>` unless the caller gives one.
 *  It answers the subject. */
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
    codec.encode(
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
    )
  );
  await nats.flush();
  return subject;
}

/** Waits, bounded by `waitMs` and polling every `pollMs`, for Dispatch's delivery intake to
 *  push-bind its durable `delivery-events` on ENVOY_NOTIFICATIONS. The intake binds at boot with
 *  no delivery settings saved, and its first bind starts at the stream's next message, so an
 *  envelope published before the bind is never delivered. It throws, naming what it last read,
 *  when the bound passes. */
export async function awaitDeliveryIntake(
  nats: NatsConnection,
  waitMs: number,
  pollMs: number
): Promise<void> {
  const manager = await nats.jetstreamManager();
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

/** Runs one statement against the database `databaseUrl` names and answers what psql printed,
 *  rows bare and columns separated by `|` (`-tA`), trimmed. psql's failure throws with its own
 *  words, which never carry the URL. */
export async function psql(databaseUrl: string, statement: string): Promise<string> {
  const child = Bun.spawn(
    ["psql", databaseUrl, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
    { stderr: "pipe", stdout: "pipe" }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 0) throw new Error(`psql exited ${code}: ${stderr.trim()}`);
  return stdout.trim();
}

/** What one run of the `dispatch` command answered: its exit code, what it printed, and how long
 *  it ran in milliseconds. */
export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly wallMs: number;
}

/** Runs the `dispatch` command `command` (its program and the arguments before the command's own,
 *  `[bun, <bin/dispatch.ts>]` or `[<package>/bin/dispatch]`) with `argv`, against the server at
 *  `url` as the session `session` with `token`, and answers its exit code and what it printed,
 *  whatever the code. The command is given a home of its own and the variables that name its host,
 *  its session and the server, so no envoy.json, token file or session state of the caller's is
 *  read. Its standard input holds `stdin`, or nothing; it runs in `cwd`, or in the caller's
 *  working directory; and where `killAfterMs` is set, a run still going after it is killed. */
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
  }
): Promise<DispatchRun> {
  const home = mkdtempSync(join(tmpdir(), "dispatch-cli-"));
  try {
    const started = performance.now();
    const child = Bun.spawn([...command, ...argv], {
      cwd: run.cwd,
      env: {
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
