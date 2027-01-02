import { openSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";

import { DeliverPolicy, jetstream } from "@nats-io/jetstream";
import { headers } from "@nats-io/nats-core";
import { connect, nkeyAuthenticator } from "@nats-io/transport-node";

import {
  type CanonicalScope,
  DISPATCH_AGENT_PREFIX,
  decodeRoleCatchupAnswer,
  decodeRoleClaimAnswer,
  ENVOY_ROLE_MAILBOX_PREFIX,
  encodeRoleCatchupRequest,
  encodeRoleClaimRequest,
  encodeRoleRequestAuthority,
  ROLE_AUTHORITY_HEADER,
  roleCallSubject,
  roleServiceReplyPrefix,
  tokenAnswerContextId,
} from "../../packages/contracts/src/envoy-native";
import { NO_PROJECT } from "../../packages/contracts/src/subject";
import { roleProject } from "../../packages/contracts/src/subject-project";
import { wholeNumber } from "./lib/dispatch-log-line";
import { dispatchRequestLine } from "./lib/dispatch-request-line";

const [dispatchUrl, natsUrl] = process.argv.slice(2);
const agentToken = process.env.DELIVERY_INTENTS_E2E_AGENT_TOKEN ?? "";
const databaseHelper = process.env.DELIVERY_INTENTS_E2E_DATABASE_HELPER ?? "";
const dispatchBin = process.env.DELIVERY_INTENTS_E2E_DISPATCH_BIN ?? "";
const dispatchEnvFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_ENV ?? "";
const dispatchLogFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_LOG ?? "";
const dispatchPidFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE ?? "";
const dispatchSocket = process.env.DELIVERY_INTENTS_E2E_DISPATCH_SOCKET ?? "";
const heldPort = process.env.DELIVERY_INTENTS_E2E_HELD_PORT ?? "";
const python = process.env.DELIVERY_INTENTS_E2E_PYTHON ?? "";
const natsSeedFile = process.env.DELIVERY_INTENTS_E2E_NATS_SEED_FILE ?? "";
const roleServiceAddress = process.env.DELIVERY_INTENTS_E2E_ROLE_SERVICE_ADDRESS ?? "";
const roleServiceBin = process.env.DELIVERY_INTENTS_E2E_ROLE_SERVICE_BIN ?? "";
const roleServiceLogFile = process.env.DELIVERY_INTENTS_E2E_ROLE_SERVICE_LOG ?? "";
const roleServicePidFile = process.env.DELIVERY_INTENTS_E2E_ROLE_SERVICE_PID_FILE ?? "";
const roleServiceTokenFile = process.env.DELIVERY_INTENTS_E2E_ROLE_SERVICE_TOKEN_FILE ?? "";
const sessionBin = process.env.DELIVERY_INTENTS_E2E_SESSION_BIN ?? "";
const sessionLogFile = process.env.DELIVERY_INTENTS_E2E_SESSION_LOG ?? "";
const sessionPidFile = process.env.DELIVERY_INTENTS_E2E_SESSION_PID_FILE ?? "";
const mode = process.env.DELIVERY_INTENTS_E2E_MODE ?? "cases";
const judgeTiming = process.env.DELIVERY_INTENTS_E2E_TIMING_BOUNDS === "1";
const onlyCase = process.env.DELIVERY_INTENTS_E2E_CASE ?? "";
const declaredCases = process.env.DELIVERY_INTENTS_E2E_DECLARED_CASES;
if (
  dispatchUrl === undefined ||
  natsUrl === undefined ||
  !agentToken ||
  !databaseHelper ||
  !dispatchBin ||
  !dispatchEnvFile ||
  !dispatchLogFile ||
  !dispatchPidFile ||
  !dispatchSocket ||
  !heldPort ||
  !python ||
  !natsSeedFile ||
  !roleServiceAddress ||
  !roleServiceBin ||
  !roleServiceLogFile ||
  !roleServicePidFile ||
  !roleServiceTokenFile ||
  !sessionBin ||
  !sessionLogFile ||
  !sessionPidFile
) {
  process.stderr.write(
    "usage: DELIVERY_INTENTS_E2E_AGENT_TOKEN=<token> DELIVERY_INTENTS_E2E_DATABASE_HELPER=<delivery-intents-db.py> DELIVERY_INTENTS_E2E_DISPATCH_BIN=<binary> DELIVERY_INTENTS_E2E_DISPATCH_ENV=<json> DELIVERY_INTENTS_E2E_DISPATCH_LOG=<file> DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE=<file> DELIVERY_INTENTS_E2E_DISPATCH_SOCKET=<socket> DELIVERY_INTENTS_E2E_HELD_PORT=<held-port.py> DELIVERY_INTENTS_E2E_PYTHON=<python3> DELIVERY_INTENTS_E2E_NATS_SEED_FILE=<file> DELIVERY_INTENTS_E2E_ROLE_SERVICE_ADDRESS=<host:port> DELIVERY_INTENTS_E2E_ROLE_SERVICE_BIN=<binary> DELIVERY_INTENTS_E2E_ROLE_SERVICE_LOG=<file> DELIVERY_INTENTS_E2E_ROLE_SERVICE_PID_FILE=<file> DELIVERY_INTENTS_E2E_ROLE_SERVICE_TOKEN_FILE=<file> DELIVERY_INTENTS_E2E_SESSION_BIN=<fixturesessions> DELIVERY_INTENTS_E2E_SESSION_LOG=<file> DELIVERY_INTENTS_E2E_SESSION_PID_FILE=<file> bun dispatch-delivery-intents.ts <dispatch-url> <nats-url>\n"
  );
  process.exit(2);
}

const copyWaitMs = 60_000;
const repeatWaitMs = 4_000;
const relayWaitMs = 1_000;
const accessLineWaitMs = 10_000;
const holdLineWaitMs = 30_000;
const publisherHoldWaitMs = 30_000;
const healthyWaitMs = 120_000;
const stopWaitMs = 60_000;
const requestTimeoutMs = 30_000;
const roleServiceWaitMs = 30_000;
const sessionWaitMs = 30_000;
const silenceMs = 10_000;
const mailboxReadMs = 200;

const holdLine = "test hold: delivery write held before commit";
const outboxHoldLine = "dispatch outbox: took the publisher hold";
const agentMessageRoute = "/api/v2/agents/{session_id}/comments";
const p95BoundMs = 500;
const p99BoundMs = 2_000;
const timingCreates = 200;
const burstSizes = [10, 40];
const answeredStates: Record<string, true> = {
  pending: true,
  sent: true,
  queued: true,
  failed: true,
};

const person = "delivery-intents";
const sessionA = "dintents-a";
const sessionB = "dintents-b";
const role = "dintents-role";
const unheldRole = "dintents-unheld";
const controllerRole = "legion-din-controller";
const runningSession = "dintents-running";
const stoppedSession = "dintents-stopped";
const memberSession = "dintents-member";
const asideSession = "dintents-aside";
const asideRole = "dintents-aside-role";
const privateProject = "DPV";
const run = Math.random().toString(36).slice(2, 8);

type Json = Record<string, unknown>;

function note(line: string): void {
  console.log(`   ${line}`);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

type Mail = { message: string; seq: number; text: string };
const copies = new Map<string, Mail[]>();
const nats = await connect({
  authenticator: nkeyAuthenticator(readFileSync(natsSeedFile)),
  name: "dispatch-delivery-intents",
  servers: natsUrl,
}).catch((error: unknown) => setupFailed("the NATS connection", error));

const logStream = "ENVOY_NOTIFICATIONS";

async function readLog(session: string, topics: string[] = []): Promise<void> {
  const received: Mail[] = [];
  copies.set(session, received);
  const reader = await jetstream(nats).consumers.get(logStream, {
    deliver_policy: DeliverPolicy.New,
    filter_subjects: [
      `notifications.agent.${session}`,
      `notifications.agent.*.${session}`,
      `${DISPATCH_AGENT_PREFIX}*.${session}`,
      ...topics,
    ],
  });
  const mail = await reader.consume();
  void (async () => {
    for await (const message of mail) {
      const { seq } = message;
      received.push({ message: `log/${seq}`, seq, text: message.string() });
    }
  })();
}
for (const session of [sessionA, sessionB]) {
  await readLog(session).catch((error: unknown) =>
    setupFailed(`the reader of ${session}'s messages`, error)
  );
}

function messagesOf(session: string, marker: string): Mail[] {
  const seen = new Map<string, Mail>();
  for (const mail of copies.get(session) ?? []) {
    if (mail.text.includes(marker) && !seen.has(mail.message)) seen.set(mail.message, mail);
  }
  return [...seen.values()];
}

function countOf(session: string, marker: string): number {
  return messagesOf(session, marker).length;
}

function countsLine(marker: string, sessions = [sessionA, sessionB]): string {
  return `stored copies: ${sessions.map((session) => `${session} received ${countOf(session, marker)}`).join(", ")}`;
}

function orderFault(session: string, markers: string[]): string | undefined {
  const faults: string[] = [];
  let previous = -1;
  for (const [index, marker] of markers.entries()) {
    const [stored, ...more] = messagesOf(session, marker);
    if (stored === undefined || more.length > 0) {
      faults.push(`${marker}: ${countOf(session, marker)} stored copies`);
      continue;
    }
    if (stored.seq <= previous) {
      faults.push(
        `${marker} (write ${index + 1}) is stream message ${stored.seq}, not after ${previous}`
      );
    }
    previous = Math.max(previous, stored.seq);
  }
  return faults.length === 0 ? undefined : faults.join("; ");
}

async function settledWithin(enough: () => boolean, hold: number): Promise<void> {
  const deadline = Date.now() + copyWaitMs;
  while (!enough() && Date.now() < deadline) await Bun.sleep(200);
  await Bun.sleep(hold);
}

async function settledCopies(
  marker: string,
  want: Record<string, number>,
  hold = repeatWaitMs
): Promise<void> {
  await settledWithin(
    () => Object.entries(want).every(([session, count]) => countOf(session, marker) >= count),
    hold
  );
}

function copiesDiffer(marker: string, want: Record<string, number>): string | undefined {
  const read = Object.fromEntries(
    Object.keys(want).map((session) => [session, countOf(session, marker)])
  );
  const same = Object.entries(want).every(([session, count]) => read[session] === count);
  const shown = (counts: Record<string, number>) =>
    Object.entries(counts)
      .map(([session, count]) => `${session}=${count}`)
      .join(" ");
  return same ? undefined : `expected ${shown(want)}, read ${shown(read)}`;
}

type Stored = { subject: string; text: string };
type Mark = Map<string, number>;

const streams = [logStream, ...[0, 1, 2, 3].map((n) => `ENVOY_ROLE_MAILBOXES_${n}`)];

async function streamCall(call: string, stream: string, request: Json): Promise<Json> {
  const answer = await nats.request(`$JS.API.STREAM.${call}.${stream}`, JSON.stringify(request), {
    timeout: requestTimeoutMs,
  });
  return answer.json<Json>();
}

async function lastStored(): Promise<Mark> {
  const mark: Mark = new Map();
  for (const stream of streams) {
    const answer = await streamCall("INFO", stream, {});
    if (answer.error !== undefined) {
      throw new Error(`${stream}'s state could not be read: ${JSON.stringify(answer.error)}`);
    }
    mark.set(stream, Number((answer.state as Json).last_seq));
  }
  return mark;
}

async function copiesStoredSince(from: Mark): Promise<Stored[]> {
  const stored: Stored[] = [];
  for (const [stream, last] of from) {
    let seq = last + 1;
    for (;;) {
      const answer = await streamCall("MSG.GET", stream, { next_by_subj: ">", seq });
      const message = answer.message as { data?: string; seq: number; subject: string } | undefined;
      if (message === undefined) {
        if ((answer.error as Json | undefined)?.code === 404) break;
        throw new Error(`${stream} could not be read from ${seq}: ${JSON.stringify(answer)}`);
      }
      const { subject } = message;
      if (
        !subject.startsWith("notifications.dispatch.") ||
        subject.startsWith(DISPATCH_AGENT_PREFIX)
      ) {
        stored.push({ subject, text: Buffer.from(message.data ?? "", "base64").toString("utf8") });
      }
      seq = message.seq + 1;
    }
  }
  return stored;
}

async function storedNative(
  from: Mark,
  markers: string[],
  want: Record<string, number>
): Promise<string | undefined> {
  for (const marker of markers) await settledCopies(marker, want, 0);
  await Bun.sleep(repeatWaitMs);
  const stored = await copiesStoredSince(from);
  const faults = markers.flatMap((marker) => {
    const subjects = stored
      .filter(({ text }) => text.includes(marker))
      .map(({ subject }) => subject);
    note(
      `${marker}: on ${subjects.join(", ") || "no subject of a session"}; ${countsLine(marker, Object.keys(want))}`
    );
    const fault = copiesDiffer(marker, want);
    return fault === undefined ? [] : [`${marker}: ${fault}`];
  });
  if (askedOfTheListener.length > 0) {
    faults.push(`Dispatch asked the listener for ${[...new Set(askedOfTheListener)].join(", ")}`);
  }
  return faults.length === 0 ? undefined : faults.join("; ");
}

async function onceEachFault(
  markers: string[],
  want: number,
  from: Mark
): Promise<string | undefined> {
  const stored = await copiesStoredSince(from);
  const faults = markers.flatMap((marker) => {
    const kept = stored.filter((message) => message.text.includes(marker));
    note(
      `${marker}: the streams hold ${kept.length} (${kept.map((message) => message.subject).join(", ") || "none"}); ${countsLine(marker)}`
    );
    const handed = copiesDiffer(marker, { [sessionA]: want, [sessionB]: 0 });
    return [
      ...(kept.length === want ? [] : [`${marker}: the streams hold ${kept.length}, want ${want}`]),
      ...(handed === undefined ? [] : [`${marker}: ${handed}`]),
    ];
  });
  return faults.length === 0 ? undefined : faults.join("; ");
}

function envelopeOf(text: string): Json {
  try {
    return JSON.parse(text) as Json;
  } catch {
    return {};
  }
}

let roleService: Bun.Subprocess | undefined;

async function awaitRoleService(): Promise<void> {
  const deadline = Date.now() + roleServiceWaitMs;
  for (;;) {
    const ready = await fetch(`http://${roleServiceAddress}/readyz`, {
      signal: AbortSignal.timeout(2_000),
    })
      .then((response) => response.ok)
      .catch(() => false);
    if (ready) return;
    if (Date.now() > deadline) {
      throw new Error(
        `the role service was not ready within ${roleServiceWaitMs / 1000}s; see ${roleServiceLogFile}`
      );
    }
    await Bun.sleep(100);
  }
}

async function startRoleService(): Promise<void> {
  await stopRoleService();
  const log = openSync(roleServiceLogFile, "a");
  roleService = Bun.spawn([roleServiceBin], {
    env: {
      ENVOY_ROLE_LISTEN_ADDR: roleServiceAddress,
      NATS_SERVICE_TOKEN_FILE: roleServiceTokenFile,
      NATS_URLS: natsUrl,
    },
    stderr: log,
    stdin: "ignore",
    stdout: log,
  });
  recordPid(roleServicePidFile, roleService);
  await awaitRoleService();
}

async function stopRoleService(): Promise<void> {
  if (roleService === undefined) return;
  const stopping = roleService;
  roleService = undefined;
  stopping.kill("SIGTERM");
  await stopping.exited;
  rmSync(roleServicePidFile, { force: true });
}

async function roleServiceFault(from: Mark): Promise<string | undefined> {
  const stored = (await copiesStoredSince(from)).filter((message) => {
    const { source, topic } = envelopeOf(message.text);
    return source === "dispatch" && String(topic).startsWith("notifications.role.");
  }).length;
  const page = await (await fetch(`http://${roleServiceAddress}/metrics`)).text();
  const sends = page.matchAll(
    /^envoy_role_service_sends_total\{caller_kind="dispatch",outcome="(?:delivered|stored)",reason=""\} (\d+)$/gm
  );
  const sent = [...sends].reduce((total, line) => total + Number(line[1]), 0);
  note(`the role service sent ${sent} for Dispatch; the streams stored ${stored} for a role`);
  return stored > 0 && sent === stored
    ? undefined
    : `the streams stored ${stored} of Dispatch's messages for a role, and the role service sent ${sent}`;
}

const sessionRights: CanonicalScope = {
  approve_only: false,
  binding_generation: 0,
  member: "full",
  on_behalf_of: "person:fixture@example.com",
  projects: [],
  read_only: false,
  scope: "public",
};
const roleAuthority = headers();
roleAuthority.set(ROLE_AUTHORITY_HEADER, encodeRoleRequestAuthority({ scope: sessionRights }));

async function roleCall(
  session: string,
  verb: "claim" | "catchup",
  request: string
): Promise<Uint8Array> {
  const context = tokenAnswerContextId(sessionRights, session);
  const answer = await nats.request(roleCallSubject(verb, session, context), request, {
    headers: roleAuthority,
    noMux: true,
    reply: `${roleServiceReplyPrefix("session", session, context)}.${crypto.randomUUID()}`,
    timeout: requestTimeoutMs,
  });
  const refused = answer.headers?.get("Nats-Service-Error");
  if (refused) throw new Error(`the role service answered a ${verb} of ${session}: ${refused}`);
  return answer.data;
}

type Holding = { session: string; role: string; project: string; epoch: bigint; after: bigint };
const holdings = new Map<string, Holding>();

async function claimRole(session: string, claimed = role): Promise<void> {
  const project = roleProject(claimed);
  const request = encodeRoleClaimRequest({
    client_instance_id: `${session}-1`,
    mode: "hard",
    project,
    role: claimed,
  });
  const deadline = Date.now() + roleServiceWaitMs;
  for (;;) {
    const answer = decodeRoleClaimAnswer(await roleCall(session, "claim", request));
    if (answer.result === "held") {
      holdings.set(claimed, {
        after: 0n,
        epoch: answer.holder_epoch,
        project,
        role: claimed,
        session,
      });
      return;
    }
    if (answer.result !== "unavailable" || Date.now() > deadline) {
      throw new Error(
        `the role service answered ${session}'s claim of ${claimed} ${answer.result === "refused" ? answer.reason : answer.result}`
      );
    }
    await Bun.sleep(answer.retry_after_ms);
  }
}

async function readMailbox(holding: Holding): Promise<void> {
  const { epoch, project, role: held, session } = holding;
  for (;;) {
    const page = decodeRoleCatchupAnswer(
      await roleCall(
        session,
        "catchup",
        encodeRoleCatchupRequest({
          after: holding.after,
          holder_epoch: epoch,
          project,
          role: held,
        })
      )
    );
    if (page.result === "unavailable") return;
    if (page.result !== "page") {
      if (holdings.get(held) === holding) holdings.delete(held);
      note(`${session} no longer reads the mailbox of ${held}: ${page.result}`);
      return;
    }
    for (const { body, copy, seq } of page.copies) {
      copies.get(session)?.push({ message: `${held}/${copy}`, seq: Number(seq), text: body });
    }
    holding.after = page.next;
    if (!page.more) return;
  }
}

void (async () => {
  for (;;) {
    for (const holding of [...holdings.values()]) {
      if (roleService === undefined) break;
      await readMailbox(holding).catch((error: unknown) => {
        if (roleService === undefined) return;
        note(`the mailbox of ${holding.role} could not be read: ${error}`);
      });
    }
    await Bun.sleep(mailboxReadMs);
  }
})();

type Standing = { topics?: string[]; projects?: string[]; capabilities?: string[] };
const sessionCommand = [sessionBin, "-url", natsUrl];
let caseSession: Bun.Subprocess | undefined;

async function startSession(session: string, standing: Standing = {}): Promise<void> {
  const { capabilities = [], projects = [], topics = [] } = standing;
  const started = Bun.spawn(
    [
      ...sessionCommand,
      ...(projects.length > 0 ? ["-projects", projects.join(",")] : []),
      ...(capabilities.length > 0 ? ["-capabilities", capabilities.join(",")] : []),
      "-session",
      topics.length > 0 ? `${session}=${topics.join(",")}` : session,
    ],
    {
      env: { FIXTURESESSIONS_NKEY_SEED_FILE: natsSeedFile },
      stderr: openSync(sessionLogFile, "a"),
      stdin: "ignore",
      stdout: "pipe",
    }
  );
  caseSession = started;
  recordPid(sessionPidFile, started);
  const stands = await Promise.race([
    started.stdout
      .getReader()
      .read()
      .then(({ done }) => !done),
    Bun.sleep(sessionWaitMs).then(() => false),
  ]);
  if (!stands) throw new Error(`${session} does not stand; see ${sessionLogFile}`);
}

async function stopSession(): Promise<void> {
  if (caseSession === undefined) return;
  const stopping = caseSession;
  caseSession = undefined;
  stopping.kill("SIGTERM");
  await stopping.exited;
  rmSync(sessionPidFile, { force: true });
}

async function beside(
  session: string,
  standing: Standing,
  body: () => Promise<string | undefined>
): Promise<string | undefined> {
  await readLog(session, standing.topics);
  await startSession(session, standing);
  try {
    return await body();
  } finally {
    await stopSession();
  }
}

const dispatchEnv = JSON.parse(readFileSync(dispatchEnvFile, "utf8")) as Record<string, string>;
let dispatch: Bun.Subprocess | undefined;

function startTimeOf(pid: number): string {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return "";
  }
  const fields = stat
    .slice(stat.lastIndexOf(") ") + 2)
    .trim()
    .split(/\s+/);
  return fields[19] ?? "";
}

function recordPid(file: string, started: Bun.Subprocess): void {
  writeFileSync(`${file}.tmp`, `${started.pid} ${startTimeOf(started.pid)}\n`);
  renameSync(`${file}.tmp`, file);
}

const overEnvoy = new Set(["native-running", "native-stopped", "native-private"]);
let sessionsOverEnvoy = overEnvoy.has(onlyCase);

const askedOfTheListener: string[] = [];
const rolesAlone = Bun.serve({
  fetch: (request) => {
    const { pathname, search } = new URL(request.url);
    if (request.method === "GET" && pathname.startsWith("/v1/roles/")) {
      const headers = new Headers(request.headers);
      headers.delete("host");
      return fetch(new URL(`${pathname}${search}`, dispatchEnv.ENVOY_URL), { headers });
    }
    askedOfTheListener.push(`${request.method} ${pathname}`);
    return new Response("this run serves Dispatch the roles alone", { status: 503 });
  },
  hostname: "127.0.0.1",
  port: 0,
});

function spawnDispatch(extra: Record<string, string>): Bun.Subprocess {
  const log = openSync(dispatchLogFile, "a");
  const env = {
    ...dispatchEnv,
    ...(mode === "timing"
      ? {}
      : { DISPATCH_PRIVATE_SWITCH: privateProject, DISPATCH_ROLE_DELIVERY: "service" }),
    ...(sessionsOverEnvoy
      ? { DISPATCH_SESSION_DELIVERY: "envoy", ENVOY_URL: rolesAlone.url.origin }
      : {}),
    ...extra,
  };
  const started = Bun.spawn(
    [
      python,
      heldPort,
      "exec",
      "--from",
      dispatchSocket,
      "--fd-env",
      "DISPATCH_LISTEN_FD",
      ...Object.keys(env).flatMap((name) => ["--pass", name]),
      "--",
      dispatchBin,
    ],
    { env, stderr: log, stdin: "ignore", stdout: log }
  );
  dispatch = started;
  recordPid(dispatchPidFile, started);
  return started;
}

async function startDispatch(extra: Record<string, string> = {}): Promise<void> {
  const started = spawnDispatch(extra);
  const deadline = Date.now() + healthyWaitMs;
  for (;;) {
    if (started.exitCode !== null || started.signalCode !== null) {
      throw new Error(`envoy-dispatch exited before it was healthy; see ${dispatchLogFile}`);
    }
    const healthy = await fetch(new URL("/healthz", dispatchUrl), {
      signal: AbortSignal.timeout(2_000),
    })
      .then(async (response) => {
        const body = (await response.json()) as Json;
        return response.ok && body.ok === true && body.nats === true;
      })
      .catch(() => false);
    if (healthy) return;
    if (Date.now() > deadline) {
      throw new Error(
        `envoy-dispatch did not answer /healthz within ${healthyWaitMs / 1000}s; see ${dispatchLogFile}`
      );
    }
    await Bun.sleep(200);
  }
}

async function killDispatch(): Promise<void> {
  if (dispatch === undefined) return;
  dispatch.kill(9);
  await dispatch.exited;
  dispatch = undefined;
  rmSync(dispatchPidFile, { force: true });
}

async function stopDispatch(): Promise<void> {
  if (dispatch === undefined) return;
  const stopping = dispatch;
  stopping.kill("SIGTERM");
  const exited = await Promise.race([
    stopping.exited.then(() => true),
    Bun.sleep(stopWaitMs).then(() => false),
  ]);
  if (!exited) {
    throw new Error(
      `envoy-dispatch did not exit within ${stopWaitMs / 1000}s of SIGTERM; see ${dispatchLogFile}`
    );
  }
  dispatch = undefined;
  rmSync(dispatchPidFile, { force: true });
}

async function restartDispatch(extra: Record<string, string> = {}): Promise<void> {
  await killDispatch();
  await startDispatch(extra);
}

async function call(
  method: string,
  url: URL,
  headers: Record<string, string>,
  body?: Json
): Promise<unknown> {
  const response = await fetch(url, {
    body: body === undefined ? null : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
    signal: AbortSignal.timeout(requestTimeoutMs),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${url.pathname}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}

function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return call(method, new URL(path, dispatchUrl), { "X-Dispatch-User": person }, body);
}

const publisherHold = "dispatch-outbox";
const runHolder = "dddddddd-0000-4000-8000-000000000001";

function sql(statement: string, doing: string): string {
  const read = Bun.spawnSync([python, databaseHelper, "json", dispatchEnvFile, "-c", statement]);
  if (!read.success) throw new Error(`libpq could not ${doing}: ${read.stderr.toString().trim()}`);
  return read.stdout.toString().trim();
}

function intentsHeld(): number {
  return Number(sql("select count(*) from delivery_intents", "count the delivery intents"));
}

function writeRowsOf(marker: string): { comments: number; attempts: number } {
  if (!/^[a-z0-9-]+$/.test(marker)) {
    throw new Error(`the marker ${JSON.stringify(marker)} is no plain name`);
  }
  const like = `'${marker}%'`;
  const read = sql(
    `select (select count(*) from comments where body like ${like}), ` +
      `(select count(*) from comment_deliveries d join comments c on c.id = d.comment_id ` +
      `where c.body like ${like})`,
    "count the write's rows"
  );
  const [comments, attempts, ...rest] = read.split("|").map(Number);
  if (
    comments === undefined ||
    attempts === undefined ||
    rest.length > 0 ||
    Number.isNaN(comments) ||
    Number.isNaN(attempts)
  ) {
    throw new Error(`the write's row counts read ${JSON.stringify(read)}, not two numbers`);
  }
  return { comments, attempts };
}

async function awaitSql(statement: string, what: string): Promise<void> {
  const deadline = Date.now() + copyWaitMs;
  while (sql(statement, "wait for a row") !== "t") {
    if (Date.now() > deadline) throw new Error(`${what} within ${copyWaitMs / 1000}s`);
    await Bun.sleep(100);
  }
}

function takeOutboxHold(): void {
  sql(
    `insert into duty_holds (name, holder, token, expires_at) values ` +
      `('${publisherHold}', '${runHolder}', 'dispatch-delivery-intents e2e', now() + interval '10 minutes') ` +
      `on conflict (name) do update set holder = excluded.holder, token = excluded.token, ` +
      `expires_at = excluded.expires_at`,
    "take the outbox's publisher hold"
  );
}

function releaseOutboxHold(): void {
  sql(
    `delete from duty_holds where name = '${publisherHold}' and holder = '${runHolder}'`,
    "release the outbox's publisher hold"
  );
}

function outboxHoldRow(): boolean {
  return (
    sql(
      `select exists (select 1 from duty_holds where name = '${publisherHold}')`,
      "read the outbox's publisher hold"
    ) === "t"
  );
}

async function awaitPublisher(publishing: boolean): Promise<void> {
  const deadline = Date.now() + publisherHoldWaitMs;
  for (;;) {
    const reported = await fetch(new URL("/healthz", dispatchUrl), {
      signal: AbortSignal.timeout(2_000),
    })
      .then(async (response) => ((await response.json()) as Json).outbox_publisher)
      .catch(() => undefined);
    if (reported === publishing) return;
    if (Date.now() > deadline) {
      throw new Error(
        publishing
          ? `the server does not report outbox_publisher after ${publisherHoldWaitMs / 1000}s (it reports ${JSON.stringify(reported)})`
          : `the server still reports outbox_publisher after ${publisherHoldWaitMs / 1000}s, though the run holds ${publisherHold}`
      );
    }
    await Bun.sleep(200);
  }
}

const refusedLine = "a live server process refuses this one's signing keys";
const registeredLine = "dispatch: registered this server process";

function addRefusingPeer(): string {
  return sql(
    "with peer as (insert into server_processes " +
      "(instance, commit, signing_keys, heartbeat_at, owner_lock_protocol) " +
      "values (gen_random_uuid(), 'dintents-refusing-peer', '{a-fingerprint-no-server-here-holds}', now(), 1) " +
      "returning instance) select instance from peer",
    "add a live server process that refuses the next server"
  );
}

function registeredProcesses(): string {
  return sql(
    "select coalesce(string_agg(instance::text, ','), '') from server_processes",
    "list the registered server processes"
  );
}

function registeredBeside(known: string): boolean {
  return (
    sql(
      `select exists (select 1 from server_processes where instance::text <> all(string_to_array('${known}', ',')))`,
      "read whether the restarted server is registered"
    ) === "t"
  );
}

function outboxHoldRowBeforeRegistration(known: string): boolean {
  return (
    sql(
      `select exists (select 1 from duty_holds where name = '${publisherHold}') and not exists (select 1 from server_processes where instance::text <> all(string_to_array('${known}', ',')))`,
      "read whether the outbox's publisher hold stands without the restarted server's registration"
    ) === "t"
  );
}

const refusedHeartbeat = "2s";

function stampRefusingPeer(peer: string, age: string): void {
  sql(
    `update server_processes set heartbeat_at = now() - interval '${age}' where instance = '${peer}'`,
    "stamp the refusing peer's heartbeat"
  );
}

function poolCounts(): string {
  return sql(
    `select name || ' ' || open || ' open, ' || idle || ' idle' from (` +
      `select coalesce(nullif(regexp_replace(application_name, ' ?[0-9a-f-]{36}$', ''), ''), '(no name)') as name, count(*) as open, ` +
      `count(*) filter (where state = 'idle') as idle from pg_stat_activity ` +
      `where datname = current_database() and pid <> pg_backend_pid() group by 1) pools order by name`,
    "read the server's pools"
  )
    .split("\n")
    .join("; ");
}

function markerFor(name: string): string {
  return `dintents-${run}-${name}`;
}

function comment(key: string, target: string, marker: string, ...more: string[]): Promise<unknown> {
  return asPerson("POST", `/api/v1/issues/${encodeURIComponent(key)}/comments`, {
    body: `${marker} - the delivery intents proof mentions ${[target, ...more].join(" and ")}.`,
    mentions: [target, ...more].map((named) => ({ target: named })),
  });
}

function agentMessage(session: string, marker: string): Promise<unknown> {
  return asPerson("POST", `/api/v2/agents/${encodeURIComponent(session)}/comments`, {
    body: `${marker} - a direct message.`,
    delivery: "aside",
  });
}

function roleMessage(marker: string, to = role, delivery = "aside"): Promise<unknown> {
  return asPerson("POST", `/api/v1/issues/${encodeURIComponent(issueKey)}/comments`, {
    body: `${marker} - a message to role:${to}.`,
    delivery,
    mentions: [{ target: `role:${to}` }],
  });
}

async function newIssue(title: string, project = "DIN"): Promise<string> {
  return String(((await asPerson("POST", "/api/v2/issues", { project, title })) as Json).key);
}

async function issueRoutedTo(routed: string): Promise<string> {
  const key = await newIssue(`An issue routed to ${routed}`);
  await asPerson("PATCH", `/api/v2/issues/${encodeURIComponent(key)}`, { route: `role:${routed}` });
  await awaitSql(
    `select not exists (select 1 from event_delivery where issue_key = '${key}' and published_at is null)`,
    `the events of ${key} were not sent`
  );
  return key;
}

function issueEvent(key: string, marker: string): Promise<unknown> {
  return asPerson("POST", `/api/v1/issues/${encodeURIComponent(key)}/comments`, {
    body: `${marker} - an event of the issue.`,
  });
}

function broadcast(marker: string): Promise<unknown> {
  return asPerson("POST", "/api/v2/broadcasts", {
    body: `${marker} - a broadcast to both sessions.`,
    delivery: "aside",
    session_ids: [sessionA, sessionB],
  });
}

function firstAttempt(answer: unknown): Json {
  const deliveries = ((answer as Json | undefined)?.deliveries ?? []) as Json[];
  return deliveries[0] ?? { state: "(no attempt)" };
}

function deliveryState(answer: unknown): string {
  return String(firstAttempt(answer).state);
}

async function settledAttempt(created: unknown): Promise<Json> {
  let attempt = firstAttempt(created);
  const path = `/api/v1/comments/${encodeURIComponent(String((created as Json).id))}`;
  const deadline = Date.now() + copyWaitMs;
  while (attempt.state === "pending" && Date.now() < deadline) {
    await Bun.sleep(200);
    attempt = firstAttempt(((await asPerson("GET", path)) as Json).comment);
  }
  return attempt;
}

async function settledState(created: unknown): Promise<string> {
  return String((await settledAttempt(created)).state);
}

const results: { name: string; ok: boolean }[] = [];
const caseNames: string[] = [];

async function runCase(name: string, body: () => Promise<string | undefined>): Promise<void> {
  caseNames.push(name);
  if (onlyCase !== "" && name !== onlyCase) return;
  console.log(`== ${name}`);
  const started = Date.now();
  let failure: string | undefined;
  try {
    if (sessionsOverEnvoy !== overEnvoy.has(name)) {
      sessionsOverEnvoy = overEnvoy.has(name);
      await restartDispatch();
    }
    failure = await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  note(`${name} took ${Date.now() - started} ms`);
  console.log(failure === undefined ? `ok ${name}` : `FAIL ${name}: ${failure}`);
}

await startDispatch().catch((error: unknown) => setupFailed("the first envoy-dispatch", error));
if (mode !== "timing") {
  await startRoleService().catch((error: unknown) => setupFailed("the role service", error));
  await claimRole(sessionA).catch((error: unknown) => setupFailed(`the claim of ${role}`, error));
}
await asPerson("POST", "/api/v2/projects", { key: "DIN", name: "Delivery intents" }).catch(
  (error: unknown) => setupFailed("the project", error)
);
const issue = (await asPerson("POST", "/api/v2/issues", {
  project: "DIN",
  title: "The delivery intents proof",
}).catch((error: unknown) => setupFailed("the issue", error))) as Json;
const issueKey = String(issue.key);
console.log(
  `setup: person ${person}; sessions ${sessionA} and ${sessionB}${mode === "timing" ? "" : `; role ${role} held by ${sessionA}`}; issue ${issueKey}`
);

if (mode === "timing") {
  const marker = markerFor("timing");
  const started = Date.now();
  for (let index = 0; index < timingCreates; index++) {
    await agentMessage(sessionA, `${marker}-${index}`).catch((error: unknown) =>
      setupFailed(`the direct message ${index + 1} of ${timingCreates}`, error)
    );
  }
  const wall = Date.now() - started;
  const serverTimes = async (from: number, count: number): Promise<number[]> => {
    const deadline = Date.now() + accessLineWaitMs;
    for (;;) {
      const times: number[] = [];
      for (const line of readFileSync(dispatchLogFile)
        .subarray(from)
        .toString("utf8")
        .split("\n")) {
        const request = dispatchRequestLine(line);
        const elapsed = wholeNumber(request?.elapsed_ms);
        if (request?.route === agentMessageRoute && elapsed !== undefined) times.push(elapsed);
      }
      if (times.length >= count || Date.now() >= deadline) {
        return times.sort((left, right) => left - right);
      }
      await Bun.sleep(50);
    }
  };
  const percentileOf = (sorted: number[], fraction: number): number => {
    const at = sorted[Math.max(1, Math.ceil(fraction * sorted.length)) - 1];
    if (at === undefined) throw new Error(`no percentile of ${sorted.length} times`);
    return at;
  };
  const times = await serverTimes(0, timingCreates);
  if (times.length !== timingCreates) {
    setupFailed(
      "the access lines",
      `the log holds ${times.length} lines of ${agentMessageRoute}, not the ${timingCreates} creates this run made`
    );
  }
  const p50 = percentileOf(times, 0.5);
  const p95 = percentileOf(times, 0.95);
  const p99 = percentileOf(times, 0.99);
  console.log(
    `timing: ${timingCreates} direct messages to ${sessionA} in ${(wall / 1000).toFixed(1)}s; the server's own time of each create: p50 ${p50}ms p95 ${p95}ms p99 ${p99}ms (min ${times[0]}ms, max ${times[times.length - 1]}ms)`
  );
  note(`${countOf(sessionA, marker)} of the ${timingCreates} copies reached ${sessionA}`);
  const burstFaults: string[] = [];
  for (const size of burstSizes) {
    const burstMarker = (index: number) =>
      markerFor(`burst${size}-${String(index).padStart(2, "0")}`);
    try {
      await stopDispatch();
      await startDispatch();
      await awaitPublisher(true);
    } catch (error) {
      setupFailed(`the server for the burst of ${size}`, error);
    }
    console.log(`pools: before the burst of ${size}, on a server just started: ${poolCounts()}`);
    const from = Bun.file(dispatchLogFile).size;
    const answers = (await Promise.all(
      Array.from({ length: size }, (_, index) => agentMessage(sessionA, burstMarker(index)))
    ).catch((error: unknown) => setupFailed(`the burst of ${size}`, error))) as Json[];
    const states = new Map<string, number>();
    for (const answer of answers) {
      const state = deliveryState(answer);
      states.set(state, (states.get(state) ?? 0) + 1);
    }
    const counts = () =>
      Array.from({ length: size }, (_, index) => countOf(sessionA, burstMarker(index)));
    await settledWithin(() => counts().every((count) => count >= 1), repeatWaitMs);
    const burstTimes = await serverTimes(from, size);
    console.log(
      `burst: ${size} direct messages at once to ${sessionA}; answers ${[...states].map(([state, count]) => `${state} x${count}`).join(", ")}; the server's own time of each create: p50 ${percentileOf(burstTimes, 0.5)}ms p95 ${percentileOf(burstTimes, 0.95)}ms p99 ${percentileOf(burstTimes, 0.99)}ms (max ${burstTimes[burstTimes.length - 1]}ms)`
    );
    if (burstTimes.length !== size) {
      burstFaults.push(`the burst of ${size} left ${burstTimes.length} access lines, not ${size}`);
    }
    const unanswered = [...states.keys()].filter((state) => !answeredStates[state]);
    if (unanswered.length > 0) {
      burstFaults.push(
        `the burst of ${size} answered ${unanswered.join(", ")}, neither an outcome of the relay nor pending`
      );
    }
    const wrong = counts().flatMap((count, index) =>
      count === 1 ? [] : [`${burstMarker(index)}: ${count}`]
    );
    if (wrong.length > 0) {
      burstFaults.push(
        `the burst of ${size} did not reach ${sessionA} once each (${wrong.join(", ")})`
      );
    } else {
      note(`each of the ${size} copies reached ${sessionA} once`);
    }
  }
  await killDispatch();
  await nats.close();
  if (burstFaults.length > 0) {
    console.log(`FAIL burst: ${burstFaults.join("; ")}`);
    process.exit(1);
  }
  if (!judgeTiming) {
    console.log(
      "timing: these are the numbers of the build this run was given, judged by nothing here"
    );
    process.exit(0);
  }
  const over: string[] = [];
  if (p95 > p95BoundMs) over.push(`p95 ${p95}ms is over ${p95BoundMs}ms`);
  if (p99 > p99BoundMs) over.push(`p99 ${p99}ms is over ${p99BoundMs}ms`);
  if (over.length > 0) {
    console.log(`FAIL timing: ${over.join("; ")}`);
    process.exit(1);
  }
  console.log(`timing: p95 within ${p95BoundMs}ms and p99 within ${p99BoundMs}ms`);
  process.exit(0);
}

await runCase("mention-session", async () => {
  const marker = markerFor("mention-session");
  const written = (await comment(issueKey, `session:${sessionA}`, marker)) as Json;
  note(`the person commented ${String(written.id)} on ${issueKey} mentioning session:${sessionA}`);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

await runCase("mention-session-killed", async () => {
  const marker = markerFor("mention-session-killed");
  const written = (await comment(issueKey, `session:${sessionA}`, marker)) as Json;
  await killDispatch();
  note(`the person commented ${String(written.id)}; envoy-dispatch was SIGKILLed on its answer`);
  await startDispatch();
  await awaitPublisher(true);
  note("envoy-dispatch is up again and holds the publisher hold");
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

const mentionRole = async (name: string): Promise<string | undefined> => {
  const marker = markerFor(name);
  const written = (await comment(issueKey, `role:${role}`, marker)) as Json;
  note(`the person commented ${String(written.id)} mentioning role:${role}, held by ${sessionA}`);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
};

const mentionRoleMoved = async (name: string): Promise<string | undefined> => {
  const marker = markerFor(name);
  takeOutboxHold();
  try {
    await awaitPublisher(false);
    note(`the run holds ${publisherHold}, so this server relays nothing it writes`);
    const written = (await comment(issueKey, `role:${role}`, marker)) as Json;
    await killDispatch();
    note(`the person commented ${String(written.id)} mentioning role:${role}, held by ${sessionA}`);
    await claimRole(sessionB);
    note(`${role} is held by ${sessionB} now, with envoy-dispatch down`);
  } finally {
    releaseOutboxHold();
  }
  await startDispatch();
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 1 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 0, [sessionB]: 1 });
};

await runCase("message-direct", async () => {
  const marker = markerFor("message-direct");
  const started = performance.now();
  const created = await agentMessage(sessionA, marker);
  const waited = Math.round(performance.now() - started);
  const answered = deliveryState(created);
  const state = await settledState(created);
  note(
    `the person sent a message to ${sessionA}; its create answered the attempt ${answered} after ${waited} ms, and it settled ${state}`
  );
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  if (answered === "pending" && waited < relayWaitMs) {
    return `the create answered pending after ${waited} ms, before its wait of ${relayWaitMs} ms for the relay`;
  }
  if (state !== "sent") return `expected the attempt to settle sent, read ${state}`;
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

await runCase("message-direct-during-registration", async () => {
  const pending = markerFor("message-before-registration");
  const marker = markerFor("message-direct-during-registration");
  takeOutboxHold();
  try {
    await awaitPublisher(false);
    const state = deliveryState(await agentMessage(sessionA, pending));
    if (state !== "pending") return `expected the held create to answer pending, read ${state}`;
    await killDispatch();
  } finally {
    releaseOutboxHold();
  }

  const logStart = readFileSync(dispatchLogFile, "utf8").length;
  const logSince = () => readFileSync(dispatchLogFile, "utf8").slice(logStart);
  if (outboxHoldRow()) return `a ${publisherHold} row stood before the server started`;
  const peer = addRefusingPeer();
  const known = registeredProcesses();
  let earlyRelay = false;
  let earlyHold = false;
  let create: Promise<PromiseSettledResult<unknown>[]>;
  try {
    const restarted = spawnDispatch({
      DISPATCH_TEST_HOOKS: "1",
      DISPATCH_TEST_PROCESS_HEARTBEAT: refusedHeartbeat,
    });
    const refusedBy = Date.now() + healthyWaitMs;
    for (;;) {
      stampRefusingPeer(peer, "0 seconds");
      if (logSince().includes(refusedLine)) break;
      if (restarted.exitCode !== null || Date.now() >= refusedBy) {
        return `the restarted server logged no "${refusedLine}" line, so it never waited at admission`;
      }
      await Bun.sleep(200);
    }
    stampRefusingPeer(peer, "4 seconds");
    create = Promise.allSettled([agentMessage(sessionA, marker)]);
    const admittedBy = Date.now() + healthyWaitMs;
    for (;;) {
      const relayed = countOf(sessionA, pending) !== 0;
      earlyRelay ||= relayed && !registeredBeside(known);
      earlyHold ||= outboxHoldRowBeforeRegistration(known);
      const log = logSince();
      const registered = log.indexOf(registeredLine);
      if (registered !== -1) {
        const held = log.indexOf(outboxHoldLine);
        earlyHold ||= held !== -1 && held < registered;
        break;
      }
      if (restarted.exitCode !== null || Date.now() >= admittedBy) {
        return `the restarted server logged no "${registeredLine}" line after the refusal`;
      }
      await Bun.sleep(20);
    }
  } finally {
    sql(`delete from server_processes where instance = '${peer}'`, "remove the refusing peer");
  }
  const [answer] = await create;
  if (earlyHold) {
    return `the outbox took the publisher hold${earlyRelay ? " and tried to send" : ""} before registration: the log held a "${outboxHoldLine}" line before "${registeredLine}" (one queue writes both lines, in the order the server logged them), or a ${publisherHold} row stood before the server's own row in server_processes`;
  }
  if (earlyRelay) {
    return "the outbox tried to send before registration: a copy of the pending message was there before the server's own row stood in server_processes";
  }
  if (answer?.status === "rejected") throw answer.reason;
  const state = await settledState(answer?.value);
  note(
    `the first create queued before registration answered ${deliveryState(answer?.value)}, and its attempt settled ${state}`
  );
  if (state !== "sent") return `expected the queued create's attempt to settle sent, read ${state}`;
  const takenBy = Date.now() + publisherHoldWaitMs;
  for (;;) {
    const row = outboxHoldRow();
    const line = logSince().includes(outboxHoldLine);
    if (row && line) break;
    if (Date.now() >= takenBy) {
      return `${publisherHold} ${publisherHoldWaitMs / 1000}s after registration: row ${row ? "found" : "missing"}, "${outboxHoldLine}" line ${line ? "found" : "missing"}`;
    }
    await Bun.sleep(20);
  }
  await settledCopies(pending, { [sessionA]: 1, [sessionB]: 0 }, 0);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  return (
    copiesDiffer(pending, { [sessionA]: 1, [sessionB]: 0 }) ??
    copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 })
  );
});

await runCase("message-direct-killed", async () => {
  const marker = markerFor("message-direct-killed");
  const state = deliveryState(await agentMessage(sessionA, marker));
  await killDispatch();
  note(
    `the person sent a message to ${sessionA}, answered ${state}; envoy-dispatch was SIGKILLed on its answer`
  );
  await startDispatch();
  await awaitPublisher(true);
  note("envoy-dispatch is up again and holds the publisher hold");
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

await runCase("broadcast", async () => {
  const marker = markerFor("broadcast");
  const sent = (await broadcast(marker)) as Json;
  note(
    `the person broadcast ${String(sent.id)} to ${sessionA} and ${sessionB}; excluded ${JSON.stringify(sent.excluded ?? [])}`
  );
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 1 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 1 });
});

await runCase("broadcast-killed", async () => {
  const marker = markerFor("broadcast-killed");
  const sent = (await broadcast(marker)) as Json;
  await killDispatch();
  note(
    `the person broadcast ${String(sent.id)} to both sessions; envoy-dispatch was SIGKILLed on its answer`
  );
  await startDispatch();
  await awaitPublisher(true);
  note("envoy-dispatch is up again and holds the publisher hold");
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 1 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 1 });
});

const orderBurstSize = 10;
const burstMarkers = (name: string): string[] =>
  Array.from({ length: orderBurstSize }, (_, index) =>
    markerFor(`${name}-${String(index).padStart(2, "0")}`)
  );
const orderBurst = async (name: string): Promise<string[]> => {
  const markers = burstMarkers(name);
  for (const marker of markers) await agentMessage(sessionA, marker);
  return markers;
};

const commitPacedBurst = async (name: string): Promise<{ markers: string[]; states: string[] }> => {
  const markers = burstMarkers(name);
  const before = intentsHeld();
  const answers: Promise<unknown>[] = [];
  for (const [index, marker] of markers.entries()) {
    let failure: unknown;
    const answer = agentMessage(sessionA, marker);
    answer.catch((error: unknown) => {
      failure = error ?? new Error(`the create of ${marker} failed`);
    });
    answers.push(answer);
    const deadline = Date.now() + requestTimeoutMs;
    while (intentsHeld() < before + index + 1) {
      if (failure !== undefined) throw failure;
      if (Date.now() > deadline) {
        throw new Error(
          `the create of ${marker} committed no delivery intent within ${requestTimeoutMs / 1000}s`
        );
      }
      await Bun.sleep(20);
    }
  }
  return { markers, states: (await Promise.all(answers)).map(deliveryState) };
};

await runCase("order-burst", async () => {
  const markers = await orderBurst("order-burst");
  note(`the person sent ${markers.length} direct messages to ${sessionA}, one after another`);
  await settledWithin(
    () => markers.every((marker) => countOf(sessionA, marker) >= 1),
    repeatWaitMs
  );
  note(
    `${sessionA}'s stream sequences: ${markers
      .map(
        (marker) =>
          messagesOf(sessionA, marker)
            .map((m) => m.seq)
            .join("+") || "none"
      )
      .join(", ")}`
  );
  return orderFault(sessionA, markers);
});

await runCase("order-burst-killed", async () => {
  takeOutboxHold();
  let markers: string[];
  let states: string[];
  try {
    await awaitPublisher(false);
    note(`the run holds ${publisherHold}, so this server relays nothing it writes`);
    ({ markers, states } = await commitPacedBurst("order-burst-killed"));
    await killDispatch();
    note(
      `the person sent ${markers.length} direct messages to ${sessionA}, each once the one before it committed; they answered ${[...new Set(states)].join(", ")}; envoy-dispatch was SIGKILLed on the last answer`
    );
  } finally {
    releaseOutboxHold();
  }
  await startDispatch();
  note("envoy-dispatch is up again");
  await settledWithin(
    () => markers.every((marker) => countOf(sessionA, marker) >= 1),
    repeatWaitMs
  );
  note(
    `${sessionA}'s stream sequences: ${markers
      .map(
        (marker) =>
          messagesOf(sessionA, marker)
            .map((m) => m.seq)
            .join("+") || "none"
      )
      .join(", ")}`
  );
  const early = states.findIndex((state) => state !== "pending");
  if (early !== -1) {
    return `create ${early + 1} of the burst answered ${states[early]}, want pending while the run holds ${publisherHold}`;
  }
  return orderFault(sessionA, markers);
});

await runCase("rolled-back", async () => {
  const marker = markerFor("rolled-back");
  const before = intentsHeld();
  await restartDispatch({
    DISPATCH_TEST_DELIVERY_COMMIT: "rollback",
    DISPATCH_TEST_HOOKS: "1",
  });
  let answered = "";
  try {
    const written = (await comment(issueKey, `session:${sessionA}`, marker)) as Json;
    answered = `201 ${String(written.id)}`;
  } catch (error) {
    answered = (error instanceof Error ? error.message : String(error)).split("\n")[0] ?? "";
  }
  note(`with DISPATCH_TEST_DELIVERY_COMMIT=rollback the comment answered: ${answered}`);
  await restartDispatch();
  note("envoy-dispatch is up again with no hook");
  await awaitPublisher(true);
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 0 });
  const after = intentsHeld();
  const left = writeRowsOf(marker);
  note(
    `${countsLine(marker)}; delivery_intents holds ${after} rows, ${before} before the write; ` +
      `the rolled-back write left ${left.comments} comment(s) and ${left.attempts} delivery attempt(s)`
  );
  if (!answered.startsWith(`POST /api/v1/issues/${issueKey}/comments: 500 `)) {
    return `the rolled-back write was answered ${answered}, not the hook's 500`;
  }
  if (after !== before) return `the rolled-back write left ${after - before} delivery intent(s)`;
  if (left.comments !== 0 || left.attempts !== 0) {
    return `the rolled-back write left ${left.comments} comment(s) and ${left.attempts} delivery attempt(s), want none`;
  }
  return copiesDiffer(marker, { [sessionA]: 0, [sessionB]: 0 });
});

await runCase("killed-before-the-commit", async () => {
  const marker = markerFor("killed-before-the-commit");
  const before = intentsHeld();
  const logBefore = Bun.file(dispatchLogFile).size;
  await restartDispatch({ DISPATCH_TEST_DELIVERY_COMMIT: "hold", DISPATCH_TEST_HOOKS: "1" });
  const held = comment(issueKey, `session:${sessionA}`, marker).catch(() => undefined);
  const deadline = Date.now() + holdLineWaitMs;
  while (!(await Bun.file(dispatchLogFile).slice(logBefore).text()).includes(holdLine)) {
    if (Date.now() > deadline) {
      await restartDispatch();
      return `the server logged no ${JSON.stringify(holdLine)} within ${holdLineWaitMs / 1000}s`;
    }
    await Bun.sleep(100);
  }
  note(`the server logged ${JSON.stringify(holdLine)}; SIGKILL`);
  await killDispatch();
  await held;
  await startDispatch();
  note("envoy-dispatch is up again with no hook");
  await awaitPublisher(true);
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 0 });
  const after = intentsHeld();
  const left = writeRowsOf(marker);
  note(
    `${countsLine(marker)}; delivery_intents holds ${after} rows, ${before} before the write; ` +
      `the killed write left ${left.comments} comment(s) and ${left.attempts} delivery attempt(s)`
  );
  if (after !== before) return `the killed write left ${after - before} delivery intent(s)`;
  if (left.comments !== 0 || left.attempts !== 0) {
    return `the killed write left ${left.comments} comment(s) and ${left.attempts} delivery attempt(s), want none`;
  }
  return copiesDiffer(marker, { [sessionA]: 0, [sessionB]: 0 });
});

const throughRoleService = async (
  mention: () => Promise<string | undefined>
): Promise<string | undefined> => {
  const from = await lastStored();
  await startRoleService();
  await claimRole(sessionA);
  return (await mention()) ?? (await roleServiceFault(from));
};

await runCase("mention-role-service", () =>
  throughRoleService(() => mentionRole("mention-role-service"))
);

await runCase("mention-role-moved-service", () =>
  throughRoleService(() => mentionRoleMoved("mention-role-moved-service"))
);

await runCase("role-held", async () => {
  await awaitPublisher(true);
  await startRoleService();
  await claimRole(sessionA);
  const routed = await issueRoutedTo(role);
  await stopRoleService();
  const from = await lastStored();
  const mention = markerFor("role-held-mention");
  const event = markerFor("role-held-event");
  const markers = [mention, markerFor("role-held-message"), event];
  const written = (await comment(issueKey, `role:${role}`, mention)) as Json;
  await roleMessage(markerFor("role-held-message"));
  await issueEvent(routed, event);
  note(
    `with the role service stopped, the person commented ${String(written.id)}, sent a message and commented on ${routed}`
  );
  await Bun.sleep(silenceMs);
  const early = await onceEachFault(markers, 0, from);
  if (early !== undefined) return `with the role service stopped for ${silenceMs} ms: ${early}`;
  const tries = Number(
    sql(
      `select coalesce(max(attempt_count), 0) from event_delivery where issue_key = '${routed}' and published_at is null`,
      "read the waiting event's tries"
    )
  );
  if (tries === 0) return "the outbox did not try the waiting event, so the silence shows nothing";
  note(`the waiting event was tried ${tries} times`);

  await startRoleService();
  await settledWithin(
    () => markers.every((marker) => countOf(sessionA, marker) >= 1),
    repeatWaitMs
  );
  const wrong = (await onceEachFault(markers, 1, from)) ?? (await roleServiceFault(from));
  if (wrong !== undefined) return wrong;
  const foreign = markers.filter(
    (marker) => envelopeOf(messagesOf(sessionA, marker)[0]?.text ?? "").source !== "dispatch"
  );
  if (foreign.length > 0) return `${foreign.join(", ")} did not come as Dispatch's`;
  const reply = (await call(
    "POST",
    new URL(`/api/v1/comments/${encodeURIComponent(String(written.id))}/reply`, dispatchUrl),
    { Authorization: `Bearer ${agentToken}` },
    { actor: { id: sessionA, kind: "session" }, attempt: 1, body: "The role's holder answers." }
  )) as Json;
  note(`Dispatch took ${sessionA}'s reply ${String(reply.id)} to the comment`);
  return undefined;
});

await runCase("role-unheld", async () => {
  await awaitPublisher(true);
  const from = await lastStored();
  await startRoleService();
  const routed = await issueRoutedTo(unheldRole);
  const events = [markerFor("role-unheld-event-1"), markerFor("role-unheld-event-2")];
  const markers = [markerFor("role-unheld-mention"), ...events];
  await comment(issueKey, `role:${unheldRole}`, markerFor("role-unheld-mention"));
  for (const event of events) await issueEvent(routed, event);
  const kept = async () => {
    const stored = await copiesStoredSince(from);
    return markers.map((marker) => stored.filter((message) => message.text.includes(marker)));
  };
  const deadline = Date.now() + copyWaitMs;
  while (!(await kept()).every((copies) => copies.length >= 1) && Date.now() < deadline) {
    await Bun.sleep(200);
  }
  const lanes = (await kept()).map((copies) => copies.map((message) => message.subject));
  note(`with no holder the streams keep ${JSON.stringify(lanes)}`);
  const inMailbox = (subject = "") =>
    subject.startsWith(ENVOY_ROLE_MAILBOX_PREFIX) &&
    subject.includes(`.${NO_PROJECT}.${unheldRole}.`);
  if (!lanes.every((subjects) => subjects.length === 1 && inMailbox(subjects[0]))) {
    return `expected one copy of each write in the mailbox of ${unheldRole}, read ${JSON.stringify(lanes)}`;
  }
  const wrong = await roleServiceFault(from);
  if (wrong !== undefined) return wrong;

  await claimRole(sessionA, unheldRole);
  await settledWithin(
    () => markers.every((marker) => countOf(sessionA, marker) >= 1),
    repeatWaitMs
  );
  const faults = markers.flatMap((marker) => {
    note(`${marker}: ${countsLine(marker)}`);
    return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 }) ?? [];
  });
  return faults.length > 0 ? faults.join("; ") : orderFault(sessionA, events);
});

await runCase("controller-feed", async () => {
  await awaitPublisher(true);
  const from = await lastStored();
  await startRoleService();
  const marker = markerFor("controller-feed");
  const payload = JSON.stringify({
    changes: [{ issue: issueKey, kind: "created", title: "The delivery intents proof" }],
    project: "DIN",
    text: `${marker} - created ${issueKey}`,
    write: { actor: { id: person, kind: "user" }, event_id: 1, event_type: "issue.created" },
  });
  const id = sql(
    `with project as (update projects set last_seq = last_seq + 1 where key = 'DIN' returning last_seq) ` +
      `insert into events (project_key, seq, type, actor, payload, notify) ` +
      `select 'DIN', last_seq, 'controller.feed', '{"kind":"system","id":"controller-feed"}', '${payload}', true ` +
      `from project returning id`,
    "write an event of the controller feed"
  );
  await awaitSql(
    `select next_attempt_at is not null or published_at is not null from event_delivery where id = ${id}`,
    "the outbox did not try the controller feed's event"
  );
  const vacant = await onceEachFault([marker], 0, from);
  if (vacant !== undefined) return `with no controller: ${vacant}`;

  const tries = () =>
    Number(
      sql(`select attempt_count from event_delivery where id = ${id}`, "read the feed's tries")
    );
  const before = tries();
  await claimRole(sessionA, controllerRole);
  const isOver = () => countOf(sessionA, marker) > 0 || tries() >= before + 2;
  await settledWithin(isOver, repeatWaitMs);
  note(`${sessionA} took ${controllerRole} after ${before} tries of the feed's event`);
  return (await onceEachFault([marker], 1, from)) ?? (await roleServiceFault(from));
});

await runCase("native-running", async () => {
  await awaitPublisher(true);
  const followed = await newIssue("An issue that a session follows");
  const topics = [`notifications.dispatch.issue.DIN.${followed}.>`];
  return beside(runningSession, { topics }, async () => {
    const from = await lastStored();
    const message = markerFor("native-running-message");
    const mention = markerFor("native-running-mention");
    const event = markerFor("native-running-event");
    const state = await settledState(await agentMessage(runningSession, message));
    if (state !== "sent") return `expected the message to settle sent, read ${state}`;
    await comment(issueKey, `session:${runningSession}`, mention);
    await issueEvent(followed, event);
    return storedNative(from, [message, mention, event], { [runningSession]: 1, [sessionB]: 0 });
  });
});

await runCase("native-stopped", async () => {
  await awaitPublisher(true);
  return beside(stoppedSession, {}, async () => {
    await stopSession();
    const from = await lastStored();
    const marker = markerFor("native-stopped");
    const state = await settledState(await agentMessage(stoppedSession, marker));
    note(`the message to the stopped session settled ${state}`);
    if (state !== "queued") return `expected the message to settle queued, read ${state}`;
    await startSession(stoppedSession);
    return storedNative(from, [marker], { [stoppedSession]: 1, [sessionB]: 0 });
  });
});

await runCase("native-private", async () => {
  await awaitPublisher(true);
  await asPerson("POST", "/api/v2/projects", { key: privateProject, name: "Private intents" });
  const key = await newIssue("An issue of a private project", privateProject);
  await asPerson("PUT", `/api/v2/projects/${privateProject}/access`, { visibility: "private" });
  return beside(memberSession, { projects: ["DIN", privateProject] }, async () => {
    const from = await lastStored();
    const marker = markerFor("native-private");
    await comment(key, `session:${memberSession}`, marker, `session:${sessionB}`);
    return storedNative(from, [marker], { [memberSession]: 1, [sessionB]: 0 });
  });
});

await runCase("native-role", async () => {
  await awaitPublisher(true);
  return beside(asideSession, { capabilities: ["aside"] }, async () => {
    await startRoleService();
    await claimRole(asideSession, asideRole);
    const from = await lastStored();
    const taken = markerFor("native-role-taken");
    const refused = markerFor("native-role-refused");
    const sent = await settledState(await roleMessage(taken, asideRole));
    if (sent !== "sent") return `expected the aside to settle sent, read ${sent}`;
    const { error, state } = await settledAttempt(await roleMessage(refused, asideRole, "steer"));
    note(`the steer, which the holder does not take, settled ${state}: ${error}`);
    const names = [asideSession, "does not advertise steer"];
    if (state !== "failed" || !names.every((name) => String(error).includes(name))) {
      return `expected the steer to fail with ${names.join(" and ")}`;
    }
    return (
      (await storedNative(from, [taken], { [asideSession]: 1, [sessionB]: 0 })) ??
      (await onceEachFault([refused], 0, from)) ??
      (await roleServiceFault(from))
    );
  });
});

const failed = results.filter((result) => !result.ok).map((result) => result.name);
if (onlyCase !== "" && results.length === 0) {
  failed.push(onlyCase);
  console.log(`FAIL ${onlyCase}: DELIVERY_INTENTS_E2E_CASE names no case of this driver`);
}
if (declaredCases !== undefined && declaredCases !== caseNames.join(" ")) {
  failed.push("declared-cases");
  console.log(
    `FAIL declared-cases: Bazel declares the cases "${declaredCases}" (DELIVERY_INTENTS_CASES in scripts/BUILD.bazel) and this driver runs "${caseNames.join(" ")}": make the two lists the same`
  );
}
console.log(
  `summary: ${results.filter((result) => result.ok).length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}`
);
await killDispatch();
rolesAlone.stop(true);
await stopRoleService();
await stopSession();
await nats.close();
process.exit(failed.length === 0 ? 0 : 1);
