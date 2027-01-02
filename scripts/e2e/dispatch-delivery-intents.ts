// The driver of dispatch-delivery-intents.sh: it owns the envoy-dispatch process (it starts it,
// SIGKILLs it or stops it with SIGTERM, and starts it again), drives it over HTTP as one person,
// and counts the copies of each write that the run's two sessions can read where a session reads
// its mail: Envoy's log for what is sent to the session itself, and the mailbox of the role that
// it holds, by the role service's call `catchup`.
//
//   DELIVERY_INTENTS_E2E_AGENT_TOKEN=<token> DELIVERY_INTENTS_E2E_DATABASE_HELPER=<delivery-intents-db.py> \
//     DELIVERY_INTENTS_E2E_DISPATCH_BIN=<binary> DELIVERY_INTENTS_E2E_DISPATCH_ENV=<json file> \
//     DELIVERY_INTENTS_E2E_DISPATCH_LOG=<file> DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE=<file> \
//     DELIVERY_INTENTS_E2E_DISPATCH_SOCKET=<keeper socket> DELIVERY_INTENTS_E2E_HELD_PORT=<held-port.py> \
//     DELIVERY_INTENTS_E2E_PYTHON=<python3> DELIVERY_INTENTS_E2E_NATS_SEED_FILE=<nkey seed file> \
//     DELIVERY_INTENTS_E2E_ROLE_SERVICE_ADDRESS=<host:port> DELIVERY_INTENTS_E2E_ROLE_SERVICE_BIN=<binary> \
//     DELIVERY_INTENTS_E2E_ROLE_SERVICE_LOG=<file> DELIVERY_INTENTS_E2E_ROLE_SERVICE_PID_FILE=<file> \
//     DELIVERY_INTENTS_E2E_ROLE_SERVICE_TOKEN_FILE=<file> DELIVERY_INTENTS_E2E_SESSION_BIN=<fixturesessions> \
//     DELIVERY_INTENTS_E2E_SESSION_LOG=<file> DELIVERY_INTENTS_E2E_SESSION_PID_FILE=<file> \
//     [DELIVERY_INTENTS_E2E_MODE=cases|timing] [DELIVERY_INTENTS_E2E_TIMING_BOUNDS=1] \
//     [DELIVERY_INTENTS_E2E_CASE=<case>] [DELIVERY_INTENTS_E2E_DECLARED_CASES=<cases>] \
//     bun scripts/e2e/dispatch-delivery-intents.ts <dispatch-url> <nats-url>
//
// The script holds every other process - NATS, the broker that answers its auth callout, the
// listener, the OIDC issuer, the two sessions' presence - except Envoy's role service, which the
// cases about a role stop and start again here, and the third session of a native case. It hands this
// driver the environment Dispatch runs with as a JSON object in DELIVERY_INTENTS_E2E_DISPATCH_ENV, which is the whole of
// that process's environment. Dispatch is the driver's because every case kills it at a moment
// only the driver knows: right after a write's answer, or once the server has logged that it holds
// a write before its commit. Each start serves on a copy of the one listening socket the script's
// keeper holds for the run (lib/held-port.py `exec --from`), so every server of the run serves the
// port the script named before the first one started. The pid file names the process the driver
// has running, with the start time the kernel gave it (record_pid_file, lib/process-tree.sh), so
// the script's cleanup ends one a failed run left behind and signals no stranger that took the pid
// since.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; every case
// runs, a summary line follows, and the exit status is 1 when any case failed. With
// DELIVERY_INTENTS_E2E_CASE set, the setup runs and then that one case alone, and a name that is no
// case runs nothing and exits 1, so a misspelled name never passes. With
// DELIVERY_INTENTS_E2E_DECLARED_CASES set, the run exits 1 unless it names exactly the driver's
// cases, in order, so a case that Bazel declares no target for fails every target. A step
// outside the cases that fails (a claim, the project, a process that will not start)
// exits 2 naming it.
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

/** How long a copy may take to reach its session. A copy this process relays arrives
 *  within a second; one its successor relays waits for that successor to take the outbox hold the
 *  killed process still held, which it reports lost within six seconds of its last renewal
 *  (packages/envoy/internal/dispatch/outbox/lease.go), and then for its intent pass. */
const copyWaitMs = 60_000;
/** How long the run keeps listening once every copy it expects has arrived: the window a second
 *  copy of the same write would show in. */
const repeatWaitMs = 4_000;
/** How long a create waits for the relay before it answers pending. */
const relayWaitMs = 1_000;
const accessLineWaitMs = 10_000;
/** How long the server has to log that it holds a delivery write before its commit. */
const holdLineWaitMs = 30_000;
/** How long the run gives the server to report that it no longer publishes the outbox once the
 *  run has taken the publisher hold from it (`/healthz`'s `outbox_publisher`): its renewal, which
 *  runs every second, is what finds the hold another holder's. */
const publisherHoldWaitMs = 30_000;
/** How long a process has to answer /healthz once it is started: it migrates the database on its
 *  first boot. */
const healthyWaitMs = 120_000;
/** How long a process has to exit once it is sent SIGTERM: an idle server's shutdown hands its
 *  outbox hold back and closes its pools within seconds. */
const stopWaitMs = 60_000;
/** How long a request may take: a message create waits a second for the relay's outcome, and this
 *  is that and the margin a loaded machine needs. */
const requestTimeoutMs = 30_000;
const roleServiceWaitMs = 30_000;
const sessionWaitMs = 30_000;
const silenceMs = 10_000;
const mailboxReadMs = 200;

/** The one line a server booted with DISPATCH_TEST_DELIVERY_COMMIT=hold writes from inside the
 *  transaction of a write that makes a delivery (cmd/dispatch's deliveryHoldMessage). */
const holdLine = "test hold: delivery write held before commit";
/** The line an outbox writes once it takes the publisher hold (outbox/lease.go), the first thing
 *  it does after the server is admitted, before it sends anything (cmd/dispatch/startup_outbox.go). */
const outboxHoldLine = "dispatch outbox: took the publisher hold";
/** The route of a person's send to one session, as its access line names it. */
const agentMessageRoute = "/api/v2/agents/{session_id}/comments";
/** The bounds --timing holds the server's own time of a message create to at this build. */
const p95BoundMs = 500;
const p99BoundMs = 2_000;
/** How many creates --timing measures one after another. */
const timingCreates = 200;
/** The bursts --timing sends after them: that many creates at once, all to one running session.
 *  The relay sends one session's intents one at a time, so a burst's later answers wait for the
 *  earlier sends, and past the wait's bound they read pending. */
const burstSizes = [10, 40];
/** What a create's attempt may answer: an outcome the relay settles a message's attempt with, or
 *  pending. */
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
/** What tells this run's writes from any other's in a stored message. */
const run = Math.random().toString(36).slice(2, 8);

type Json = Record<string, unknown>;

function note(line: string): void {
  console.log(`   ${line}`);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

// --- the sessions' mail --------------------------------------------------------------------------

// What each session can read: a message of the log on one of the subjects that name the session, or
// a copy in the mailbox of a role that it holds. `message` is the message's own name there, so one
// stored message that is read twice counts once, and two stored copies of one write count twice.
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

/** The stored messages marked `marker` that the session read, in the order it read them. */
function messagesOf(session: string, marker: string): Mail[] {
  const seen = new Map<string, Mail>();
  for (const mail of copies.get(session) ?? []) {
    if (mail.text.includes(marker) && !seen.has(mail.message)) seen.set(mail.message, mail);
  }
  return [...seen.values()];
}

/** How many stored copies of the write marked `marker` the session read. */
function countOf(session: string, marker: string): number {
  return messagesOf(session, marker).length;
}

function countsLine(marker: string, sessions = [sessionA, sessionB]): string {
  return `stored copies: ${sessions.map((session) => `${session} received ${countOf(session, marker)}`).join(", ")}`;
}

/** Why `session` does not have the writes marked `markers` once each and stored in that order, or
 *  undefined when it does. */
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

/** Waits until `enough` holds, for up to `copyWaitMs`, and `hold` more, so what arrives after the
 *  wait is counted too. A caller with nothing to wait for waits `hold` alone. */
async function settledWithin(enough: () => boolean, hold: number): Promise<void> {
  const deadline = Date.now() + copyWaitMs;
  while (!enough() && Date.now() < deadline) await Bun.sleep(200);
  await Bun.sleep(hold);
}

/** Waits until every session holds the copies of `marker` that `want` names and `hold` more has
 *  passed, so a second copy of one write is counted too. A case that expects none has nothing to
 *  wait for and waits `hold` alone. */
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

/** Why the copies of `marker` are not the ones `want` names, or undefined when they are. */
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

// --- the stores ----------------------------------------------------------------------------------

type Stored = { subject: string; text: string };
/** The last sequence of each stream. */
type Mark = Map<string, number>;

/** The log, and the stream of role mail. */
const streams = [logStream, "ENVOY_ROLE_MAILBOXES"];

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

/** What the streams stored since `from`, without Dispatch's own topics, which name no session and
 *  no role. */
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

// --- the role service ----------------------------------------------------------------------------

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

// --- the roles' holders --------------------------------------------------------------------------

/** What a session of no project may do, in a token answer's words. */
const sessionRights: CanonicalScope = {
  approve_only: false,
  binding_generation: 0,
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

/** Takes the role for `session` from whoever holds it, and then reads the role's mailbox for it. */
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

// --- the third session of a case ----------------------------------------------------------------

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

// --- the Dispatch process -----------------------------------------------------------------------

const dispatchEnv = JSON.parse(readFileSync(dispatchEnvFile, "utf8")) as Record<string, string>;
let dispatch: Bun.Subprocess | undefined;

/** The start time the kernel recorded for `pid`: field 22 of /proc/<pid>/stat, the clock ticks
 *  since boot it was forked at, which an exec keeps. The script's cleanup holds its signal to the
 *  pid and this start (record_pid_file, lib/process-tree.sh), so a pid the kernel has given to
 *  another process since gets none. It is empty for a process that has already gone, which leaves
 *  the file one the cleanup refuses rather than a pid it signals blind. */
function startTimeOf(pid: number): string {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return "";
  }
  // A process names itself between parentheses, and that name may hold both spaces and `) `, so
  // the fields are read past the last `) `: field 22 is then the twentieth of them, as
  // lib/process-tree.sh reads it.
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

/** Starts Dispatch and waits until /healthz reports that NATS is up. */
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

/** SIGKILLs the running envoy-dispatch and waits for it to go, as the loss of its machine takes
 *  it: no shutdown, no hand-back of the outbox hold, no settle of what it was relaying. */
async function killDispatch(): Promise<void> {
  if (dispatch === undefined) return;
  dispatch.kill(9);
  await dispatch.exited;
  dispatch = undefined;
  rmSync(dispatchPidFile, { force: true });
}

/** Stops the running envoy-dispatch as a deploy does, with SIGTERM, and waits for it to exit: its
 *  shutdown hands the outbox's publisher hold back ("released the publisher hold", outbox's
 *  lease.go), so the next process takes the hold at once rather than once it lapses. */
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

// --- the HTTP calls ---------------------------------------------------------------------------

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

/** A write or read as the person this run acts as: Dispatch runs with
 *  DISPATCH_IDENTITY=header:X-Dispatch-User and DISPATCH_IDENTITY_HEADER_TRUSTED=1, so the header
 *  names them with no sign-in. */
function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return call(method, new URL(path, dispatchUrl), { "X-Dispatch-User": person }, body);
}

// --- the database ------------------------------------------------------------------------------

/** The name the outbox's single publisher holds in `duty_holds` while it publishes and relays
 *  (`outbox.publisherHold`, migration 20261101143201_duty_holds). */
const publisherHold = "dispatch-outbox";
/** The holder this run records when it takes that hold for itself: a uuid no process draws. */
const runHolder = "dddddddd-0000-4000-8000-000000000001";

function sql(statement: string, doing: string): string {
  const read = Bun.spawnSync([python, databaseHelper, "json", dispatchEnvFile, "-c", statement]);
  if (!read.success) throw new Error(`libpq could not ${doing}: ${read.stderr.toString().trim()}`);
  return read.stdout.toString().trim();
}

/** How many delivery intents the database holds: a write that rolled back, and one a kill ended
 *  before its commit, leave this number where it was. */
function intentsHeld(): number {
  return Number(sql("select count(*) from delivery_intents", "count the delivery intents"));
}

/** The rows a write marked `marker` left behind: the comments whose body carries it and the
 *  delivery attempts of those comments. A write that rolled back, and one a kill ended before its
 *  commit, leave neither. The copy counts alone would not see one that did commit: an attempt
 *  with no intent is sent by no path of this build until the relay's adoption takes it, a claim
 *  lease after the write, which is longer than a case that expects no copy listens. */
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

/** Takes the outbox's publisher hold for this run, from whichever process holds it: the running
 *  server's next renewal finds the row another holder's and gives the hold up, so its outbox
 *  publishes and relays nothing until releaseOutboxHold puts the name back. The statement is
 *  duty.TryHold's without its "absent, lapsed or already mine" guard, which is what lets it take
 *  a live hold. */
function takeOutboxHold(): void {
  sql(
    `insert into duty_holds (name, holder, token, expires_at) values ` +
      `('${publisherHold}', '${runHolder}', 'dispatch-delivery-intents e2e', now() + interval '10 minutes') ` +
      `on conflict (name) do update set holder = excluded.holder, token = excluded.token, ` +
      `expires_at = excluded.expires_at`,
    "take the outbox's publisher hold"
  );
}

/** Puts the publisher hold back, deleting only a row this run still holds, so the next server
 *  takes the name at once (duty.Release deletes its own row the same way). Sending it again
 *  deletes nothing. */
function releaseOutboxHold(): void {
  sql(
    `delete from duty_holds where name = '${publisherHold}' and holder = '${runHolder}'`,
    "release the outbox's publisher hold"
  );
}

/** Whether any process holds the outbox's publisher hold: a row of its name, whoever's. */
function outboxHoldRow(): boolean {
  return (
    sql(
      `select exists (select 1 from duty_holds where name = '${publisherHold}')`,
      "read the outbox's publisher hold"
    ) === "t"
  );
}

/** Waits until the running server reports `publishing` as its `/healthz` `outbox_publisher`, which
 *  is true only while it holds the outbox's publisher hold and that hold's deadline has not
 *  passed. It is the server's own word, so a case waits for a state rather than for a length of
 *  time: false once the hold this run took is in force, and a case that must not be relayed may
 *  write; true once a server just started has taken the hold, and a burst's relay runs. */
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

/** What a server logs while a live process refuses its signing keys and it waits for that
 *  process's heartbeat to lapse (processes.waitForAdmission), and once the registry admits it
 *  (cmd/dispatch's joinRegistry). */
const refusedLine = "a live server process refuses this one's signing keys";
const registeredLine = "dispatch: registered this server process";

/** Adds a live server process whose signing keys no server of this run holds, so the next server
 *  to start is refused and waits at admission until this row's heartbeat lapses (processes'
 *  LiveWindow, by the database's now()). It registers at this build's owner lock protocol
 *  (store.OwnerLockProtocol), so only the keys refuse. Answers the row's instance. */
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

/** The heartbeat of the server the start-order case refuses: its LiveWindow is three of them
 *  (6 s), and it waits a LiveWindow and a HeartbeatInterval (8 s) after its first refusal,
 *  retrying every heartbeat (cmd/dispatch's startup_preflight). */
const refusedHeartbeat = "2s";

/** Stamps the refusing peer's heartbeat `age` before the database's now(): 0 s keeps it live
 *  however slowly the server boots, and 4 s lets it lapse about 2 s later, well inside the 8 s
 *  that a server booted with refusedHeartbeat waits for it. */
function stampRefusingPeer(peer: string, age: string): void {
  sql(
    `update server_processes set heartbeat_at = now() - interval '${age}' where instance = '${peer}'`,
    "stamp the refusing peer's heartbeat"
  );
}

/** Each pool's open and idle connections to the run's database, as pg_stat_activity reads them,
 *  one `<name> <open> open, <idle> idle` a pool: a separate pool's connections name themselves by
 *  its application_name (store's openPoolLocked, the relay's `dispatch-relay` among them), and the
 *  shared pool's carry none, so `(no name)` counts the shared pool with any other pool that names
 *  none. The server's identity, which ends each name, is cut off. The session that reads them is
 *  left out. */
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

// --- the writes ---------------------------------------------------------------------------------

/** A marker no other write of this run carries, written at the head of the body, so a stored copy
 *  holds it however the body is clipped (model.EventBody). */
function markerFor(name: string): string {
  return `dintents-${run}-${name}`;
}

/** The person's comment on the run's issue mentioning `target` (`session:<id>` or `role:<name>`),
 *  marked `marker`. */
function comment(key: string, target: string, marker: string, ...more: string[]): Promise<unknown> {
  return asPerson("POST", `/api/v1/issues/${encodeURIComponent(key)}/comments`, {
    body: `${marker} - the delivery intents proof mentions ${[target, ...more].join(" and ")}.`,
    mentions: [target, ...more].map((named) => ({ target: named })),
  });
}

/** The person's send to one session, answered with the attempt as the relay settled it, or
 *  pending. */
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

/** The person's broadcast to both sessions, marked `marker`. */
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

/** The message's first attempt once the relay has settled it: the one its create answered, or,
 *  after an answer of pending, the one the message reads. */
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

// --- the cases -----------------------------------------------------------------------------------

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

// --- setup ---------------------------------------------------------------------------------------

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

// --- timing --------------------------------------------------------------------------------------

if (mode === "timing") {
  const marker = markerFor("timing");
  const started = Date.now();
  for (let index = 0; index < timingCreates; index++) {
    await agentMessage(sessionA, `${marker}-${index}`).catch((error: unknown) =>
      setupFailed(`the direct message ${index + 1} of ${timingCreates}`, error)
    );
  }
  const wall = Date.now() - started;
  // The server's own time of each create, from the one line each served request writes after
  // byte `from` of the log.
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
  // The nearest-rank percentile: the smallest time at or above the fraction of the run.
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
  // The bursts: each answer is the attempt the relay settled, or pending, and each copy reaches
  // the session once, at any build; the server's time of each create is printed for the burst
  // rule, which reads this build's p99 beside the base's. Each burst runs on a
  // server started just before it, so a build's burst starts where the other build's does: its
  // pools at their boot size and nothing warmed by the creates before it. The server before it is
  // stopped with SIGTERM, which hands the publisher hold back, and the burst waits for the new one
  // to report it holds the hold, so its relay runs from the burst's first create.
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

// --- cases ---------------------------------------------------------------------------------------

// A session a comment mentions gets that comment once, through the intent the write committed.
await runCase("mention-session", async () => {
  const marker = markerFor("mention-session");
  const written = (await comment(issueKey, `session:${sessionA}`, marker)) as Json;
  note(`the person commented ${String(written.id)} on ${issueKey} mentioning session:${sessionA}`);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

// The same write with the process SIGKILLed the moment its answer arrives: the intent is
// committed, its relay is the next process's, and that process sends it once.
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

// A mention of a role that the first session holds.
const mentionRole = async (name: string): Promise<string | undefined> => {
  const marker = markerFor(name);
  const written = (await comment(issueKey, `role:${role}`, marker)) as Json;
  note(`the person commented ${String(written.id)} mentioning role:${role}, held by ${sessionA}`);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
};

// The role's claim moves between the write and its relay: the holder at delivery gets the copy, and
// the holder at the write gets none. The window is not the kill's: the first
// process's outbox wakes on the comment's own commit and would resolve the role and send while
// the write's answer is still in flight, so the case takes the publisher hold from that process
// first and waits for it to say it stood down. Nothing here rests on which of two things happens
// sooner.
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

// A direct message to a running session: its attempt is sent, and its create answers so, or answers
// pending once it has waited for the relay.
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

// The first create is queued on the retained socket while the restarted process waits at
// admission, refused by a live peer until that peer's heartbeat lapses: the wait where its outbox
// already stands built and must not run. A message from before the restart gives the outbox work
// at boot. Taking the publisher hold or sending before admission, or backing the send off when the
// relay is not ready, all violate the startup order.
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

// The same send with the process SIGKILLed on its answer: the copy it relayed is not sent again.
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

// A broadcast to both sessions: one intent per copy, and one copy each.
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

// The bursts that read the stream's order: a burst
// of direct messages to one session, each sent once the one before it has answered, so the run
// knows the order they committed in. The log must hold each once, in that order. The plain burst
// runs with the server relaying as it writes.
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

/** The burst paced by commits: each create is sent once the one before it has committed, which
 *  its delivery intent row shows, so the run still knows the order they committed in without
 *  waiting out each create's one-second wait for the relay's outcome. Answers each create's
 *  delivery state, in the order they were sent. */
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

// The same burst with the process SIGKILLed once its last create has answered, before it relayed
// any of them: the run holds the outbox's publisher hold while it writes, so the server relays
// nothing and every create answers pending, and the next process relays the whole burst, its
// intent pass and its event batches side by side. The burst is paced by commits, since each
// create answers pending only after the relay's one-second wait.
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

// A write that rolls back commits no intent, leaves no comment and no attempt of its own, and
// nothing is ever sent for it. The rows are read as well as the copies and the intents,
// because a comment and its attempt that committed without their intent would leave the counts
// where they were and show in no copy count within this case's wait.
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

// A kill between a write's delivery intents and its commit leaves no comment, no attempt and no
// intent, and sends nothing: the write is held inside its own transaction, the process is
// killed there, and its successor finds nothing to relay. The rows are read as well as the
// copies, because a write whose intents were not of its own transaction would leave the comment
// and its attempt behind with no intent, which no copy count would show within this case's wait.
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

// A send to a role has one way out: with the role service stopped, a comment that mentions the
// role, a message to it and an event of an issue routed to it all wait, though the listener is up
// and a session holds the role. Once the service runs, each arrives once.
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

// Nobody holds the role: its mailbox keeps each write, and the session that takes the role gets
// each once, the two events of the issue in their order.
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

// An event of the controller feed has no reader but a running controller: nothing keeps one for a
// project without one, and the outbox's next try sends it to the session that took the role.
// Nothing writes the feed yet, so the case puts the event into the database as the broker does.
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
  // The first try to end after the claim can have asked for the holder before it.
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
