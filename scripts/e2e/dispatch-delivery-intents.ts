// The driver of dispatch-delivery-intents.sh: it owns the envoy-dispatch process (it starts it,
// SIGKILLs it and starts it again), drives it over HTTP as one person, and counts the copies each
// of the run's two sessions received through its own consumer at the real Envoy listener - the
// relay frames the listener publishes on `notifications.envoy.deliver.<session>`, which this
// driver answers as a plugin does.
//
//   DELIVERY_INTENTS_E2E_AGENT_TOKEN=<token> DELIVERY_INTENTS_E2E_DATABASE_URL=<dsn> \
//     DELIVERY_INTENTS_E2E_DISPATCH_BIN=<binary> DELIVERY_INTENTS_E2E_DISPATCH_ENV=<json file> \
//     DELIVERY_INTENTS_E2E_DISPATCH_LOG=<file> DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE=<file> \
//     [DELIVERY_INTENTS_E2E_MODE=cases|timing] [DELIVERY_INTENTS_E2E_TIMING_BOUNDS=1] \
//     bun scripts/e2e/dispatch-delivery-intents.ts <dispatch-url> <nats-url> <listener-url>
//
// The script holds every other process - NATS, the listener, the OIDC issuer - and hands this
// driver the environment Dispatch runs with as a JSON object in DELIVERY_INTENTS_E2E_DISPATCH_ENV,
// which is the whole of that process's environment. Dispatch is the driver's because every case
// kills it at a moment only the driver knows: right after a write's answer, or once the server has
// logged that it holds a write before its commit. The pid file names the process the driver has
// running, so the script's cleanup ends one a failed run left behind.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; every case
// runs, a summary line follows, and the exit status is 1 when any case failed. A step outside the
// cases that fails (a registration, the project, a process that will not start) exits 2 naming it.
import { openSync, readFileSync, rmSync, writeFileSync } from "node:fs";

import { connect, StringCodec } from "nats";

const [dispatchUrl, natsUrl, listenerUrl] = process.argv.slice(2);
const agentToken = process.env.DELIVERY_INTENTS_E2E_AGENT_TOKEN ?? "";
const databaseUrl = process.env.DELIVERY_INTENTS_E2E_DATABASE_URL ?? "";
const dispatchBin = process.env.DELIVERY_INTENTS_E2E_DISPATCH_BIN ?? "";
const dispatchEnvFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_ENV ?? "";
const dispatchLogFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_LOG ?? "";
const dispatchPidFile = process.env.DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE ?? "";
const listenerToken = process.env.DELIVERY_INTENTS_E2E_LISTENER_TOKEN ?? "";
const mode = process.env.DELIVERY_INTENTS_E2E_MODE ?? "cases";
const judgeTiming = process.env.DELIVERY_INTENTS_E2E_TIMING_BOUNDS === "1";
if (
  dispatchUrl === undefined ||
  natsUrl === undefined ||
  listenerUrl === undefined ||
  !agentToken ||
  !databaseUrl ||
  !dispatchBin ||
  !dispatchEnvFile ||
  !dispatchLogFile ||
  !dispatchPidFile ||
  !listenerToken
) {
  process.stderr.write(
    "usage: DELIVERY_INTENTS_E2E_AGENT_TOKEN=<token> DELIVERY_INTENTS_E2E_DATABASE_URL=<dsn> DELIVERY_INTENTS_E2E_DISPATCH_BIN=<binary> DELIVERY_INTENTS_E2E_DISPATCH_ENV=<json> DELIVERY_INTENTS_E2E_DISPATCH_LOG=<file> DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE=<file> bun dispatch-delivery-intents.ts <dispatch-url> <nats-url> <listener-url>\n"
  );
  process.exit(2);
}

/** How long a copy may take to reach its session's consumer. A copy this process relays arrives
 *  within a second; one its successor relays waits for that successor to take the outbox hold the
 *  killed process still held, which it reports lost within six seconds of its last renewal
 *  (packages/envoy/internal/dispatch/outbox/lease.go), and then for its intent pass. */
const copyWaitMs = 60_000;
/** How long the run keeps listening once every copy it expects has arrived: the window a second
 *  copy of the same write would show in. */
const repeatWaitMs = 4_000;
/** How long a case that expects no copy at all listens, with a server up and its outbox holding
 *  the publisher hold throughout. */
const noCopyWaitMs = 25_000;
/** How long the server has to log that it holds a delivery write before its commit. */
const holdLineWaitMs = 30_000;
/** How long a process has to answer /healthz once it is started: it migrates the database on its
 *  first boot. */
const healthyWaitMs = 120_000;
/** How long a request may take: a message create waits a second for the relay's outcome, and this
 *  is that and the margin a loaded machine needs. */
const requestTimeoutMs = 30_000;

/** The line every served request writes (accesslog.Message), as a reader of the log matches it. */
const requestLine = 'msg="dispatch: request"';
/** The one line a server booted with DISPATCH_TEST_DELIVERY_COMMIT=hold writes from inside the
 *  transaction of a write that makes a delivery (cmd/dispatch's deliveryHoldMessage). */
const holdLine = "test hold: delivery write held before commit";
/** The route of a person's send to one session, as its access line names it. */
const agentMessageRoute = "/api/v1/agents/{session_id}/messages";
/** What R5 holds the server's own time of a message create to (plan v9, c-answers-keep). */
const p95BoundMs = 500;
const p99BoundMs = 2_000;
/** How many creates --timing measures. */
const timingCreates = 200;

const person = "delivery-intents";
const sessionA = "dintents-a";
const sessionB = "dintents-b";
const role = "dintents-role";
/** The stand-ins' one NATS connection, as a plugin mints one string per connection of its own. */
const epoch = `dintents-${process.pid}`;
/** What tells this run's writes from any other's in a frame the listener relayed. */
const run = Math.random().toString(36).slice(2, 8);

type Json = Record<string, unknown>;

function note(line: string): void {
  console.log(`   ${line}`);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

// --- the sessions' stand-ins -------------------------------------------------------------------

// Every relay frame each session's consumer was handed, as its text. A plugin answers each frame
// `received` and then `done`, which acks it and moves the consumer's resume point, and answers the
// send route's connection probe `done` with nothing written down; these do the same, so the
// listener finds a live receiver for every send and the stream hands each stored message over
// exactly as it does to a real session (packages/envoy/scripts/e2e-local.sh's stand-in).
const codec = StringCodec();
const copies = new Map<string, string[]>([
  [sessionA, []],
  [sessionB, []],
]);
const nats = await connect({ name: "dispatch-delivery-intents", servers: natsUrl }).catch(
  (error: unknown) => setupFailed("the NATS connection", error)
);
for (const session of [sessionA, sessionB]) {
  const frames = nats.subscribe(`notifications.envoy.deliver.${session}`);
  void (async () => {
    for await (const message of frames) {
      if (message.headers?.get("Envoy-Probe") === "1") {
        if (message.reply) message.respond(codec.encode("done"));
        continue;
      }
      if (!message.reply) continue;
      message.respond(codec.encode("received"));
      copies.get(session)?.push(codec.decode(message.data));
      message.respond(codec.encode("done"));
    }
  })();
}
await nats.flush();

/** How many copies of the write marked `marker` the session's consumer has been handed. */
function countOf(session: string, marker: string): number {
  return (copies.get(session) ?? []).filter((frame) => frame.includes(marker)).length;
}

/** What each session was handed of `marker`, as one line. */
function countsLine(marker: string): string {
  return `${sessionA} received ${countOf(sessionA, marker)} copy(ies), ${sessionB} received ${countOf(sessionB, marker)}`;
}

/** Waits until every session holds the copies of `marker` that `want` names and `hold` more has
 *  passed, so a second copy of one write is counted too. A case that expects none has nothing to
 *  wait for and waits `hold` alone. */
async function settledCopies(
  marker: string,
  want: Record<string, number>,
  hold = repeatWaitMs
): Promise<void> {
  const deadline = Date.now() + copyWaitMs;
  const enough = () =>
    Object.entries(want).every(([session, count]) => countOf(session, marker) >= count);
  while (!enough() && Date.now() < deadline) await Bun.sleep(200);
  await Bun.sleep(hold);
}

/** Why the copies of `marker` are not the ones `want` names, or undefined when they are. */
function copiesDiffer(marker: string, want: Record<string, number>): string | undefined {
  const read: Record<string, number> = {
    [sessionA]: countOf(sessionA, marker),
    [sessionB]: countOf(sessionB, marker),
  };
  const same = Object.entries(want).every(([session, count]) => read[session] === count);
  const shown = (counts: Record<string, number>) =>
    Object.entries(counts)
      .map(([session, count]) => `${session}=${count}`)
      .join(" ");
  return same ? undefined : `expected ${shown(want)}, read ${shown(read)}`;
}

// --- the Dispatch process -----------------------------------------------------------------------

const dispatchEnv = JSON.parse(readFileSync(dispatchEnvFile, "utf8")) as Record<string, string>;
let dispatch: Bun.Subprocess | undefined;

/** Starts envoy-dispatch with the script's environment and `extra` over it, and returns once it
 *  answers /healthz with its NATS up. Every process of the run appends to one log. */
async function startDispatch(extra: Record<string, string> = {}): Promise<void> {
  const log = openSync(dispatchLogFile, "a");
  const started = Bun.spawn([dispatchBin], {
    env: { ...dispatchEnv, ...extra },
    stderr: log,
    stdin: "ignore",
    stdout: log,
  });
  dispatch = started;
  writeFileSync(dispatchPidFile, `${started.pid}\n`);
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

async function restartDispatch(extra: Record<string, string> = {}): Promise<void> {
  await killDispatch();
  await startDispatch(extra);
}

/** Every line each process of this run has written. */
function dispatchLog(): string {
  return readFileSync(dispatchLogFile, "utf8");
}

// --- the HTTP calls ---------------------------------------------------------------------------

async function call(
  method: string,
  url: URL,
  headers: Record<string, string>,
  body?: Json
): Promise<unknown> {
  const response = await fetch(url, {
    body: body === undefined ? undefined : JSON.stringify(body),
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

/** A call to the listener as a session's plugin makes it: the run's own shared token, which a
 *  listener that verifies Dispatch's identity asks every caller for. */
function atListener(method: string, path: string, body?: Json): Promise<unknown> {
  return call(
    method,
    new URL(path, listenerUrl),
    { Authorization: `Bearer ${listenerToken}` },
    body
  );
}

/** Registers `session` at the listener as a plugin does, asking for its own consumer, and fails
 *  the setup when the listener answers it anything else: a session with no consumer receives
 *  nothing, and every count below would read zero for a reason no case is about. */
async function registerSession(session: string): Promise<void> {
  const answer = (await atListener("POST", "/v1/interests/subscribe", {
    capabilities: ["steer", "aside", "btw"],
    delivery: { consumer: true, epoch },
    dir: `/tmp/dispatch-delivery-intents/${session}`,
    driving: true,
    self_subscribed: true,
    session_id: session,
    title: session,
    topics: [],
  })) as Json;
  const delivery = answer.delivery as Json | undefined;
  if (delivery?.mode !== "consumer") {
    throw new Error(`the listener answered ${session} delivery ${JSON.stringify(delivery)}`);
  }
}

/** Claims the run's role for `session`, last-claim-wins: no registration here names a client
 *  instance, so the claim is the outright one, which the listener takes from whoever held it. */
async function claimRole(session: string): Promise<void> {
  await atListener("POST", "/v1/roles/set", { role, session_id: session });
}

/** The session the listener says holds the run's role now. */
async function roleHolder(): Promise<string> {
  const answer = (await atListener("GET", `/v1/roles/${encodeURIComponent(role)}`)) as Json;
  return String(answer.holder ?? "");
}

// --- the database ------------------------------------------------------------------------------

/** How many delivery intents the database holds, read with psql: a write that rolled back, and one
 *  a kill ended before its commit, leave this number where it was. */
function intentsHeld(): number {
  const read = Bun.spawnSync([
    "psql",
    databaseUrl,
    "-At",
    "-c",
    "select count(*) from delivery_intents",
  ]);
  if (!read.success) {
    throw new Error(`psql could not count the delivery intents: ${read.stderr.toString().trim()}`);
  }
  return Number(read.stdout.toString().trim());
}

/** The rows a write marked `marker` left behind, read with psql as intentsHeld reads the
 *  intents: the comments whose body carries it and the delivery attempts of those comments. A
 *  write a kill ended before its commit leaves neither. The copy counts alone would not see one
 *  that did commit: an attempt with no intent is sent by no path of this build until the relay's
 *  adoption takes it, a claim lease after the write, which is longer than a case that expects no
 *  copy listens. */
function writeRowsOf(marker: string): { comments: number; attempts: number } {
  // psql runs no variable interpolation in a -c command, so the marker goes in as a literal; it
  // is this run's own name (markerFor), which holds nothing to quote.
  if (!/^[a-z0-9-]+$/.test(marker)) {
    throw new Error(`the marker ${JSON.stringify(marker)} is no plain name`);
  }
  const like = `'${marker}%'`;
  const read = Bun.spawnSync([
    "psql",
    databaseUrl,
    "-At",
    "-c",
    `select (select count(*) from comments where body like ${like}), ` +
      `(select count(*) from comment_deliveries d join comments c on c.id = d.comment_id ` +
      `where c.body like ${like})`,
  ]);
  if (!read.success) {
    throw new Error(`psql could not count the write's rows: ${read.stderr.toString().trim()}`);
  }
  const [comments, attempts] = read.stdout.toString().trim().split("|").map(Number);
  return { comments, attempts };
}

// --- the writes ---------------------------------------------------------------------------------

/** A marker no other write of this run carries, written at the head of the body, so the copy of
 *  the body the listener carries holds it however that body is clipped (model.EventBody). */
function markerFor(name: string): string {
  return `dintents-${run}-${name}`;
}

/** The person's comment on the run's issue mentioning `target` (`session:<id>` or `role:<name>`),
 *  marked `marker`. */
function comment(key: string, target: string, marker: string): Promise<unknown> {
  return asPerson("POST", `/api/v1/issues/${encodeURIComponent(key)}/comments`, {
    body: `${marker} - the delivery intents proof mentions ${target}.`,
    mentions: [{ target }],
  });
}

/** The person's send to one session, answered with the attempt as the relay settled it, or
 *  pending (R5). */
function agentMessage(session: string, marker: string): Promise<unknown> {
  return asPerson("POST", `/api/v1/agents/${encodeURIComponent(session)}/messages`, {
    body: `${marker} - a direct message.`,
    delivery: "aside",
  });
}

/** The person's broadcast to both sessions, marked `marker`. */
function broadcast(marker: string): Promise<unknown> {
  return asPerson("POST", "/api/v1/broadcasts", {
    body: `${marker} - a broadcast to both sessions.`,
    delivery: "aside",
    session_ids: [sessionA, sessionB],
  });
}

/** The state the first delivery attempt of a message's answer carries. */
function deliveryState(answer: unknown): string {
  const deliveries = ((answer as Json | undefined)?.deliveries ?? []) as Json[];
  return String(deliveries[0]?.state ?? "(no attempt)");
}

// --- the cases -----------------------------------------------------------------------------------

const results: { name: string; ok: boolean }[] = [];

async function runCase(name: string, body: () => Promise<string | undefined>): Promise<void> {
  console.log(`== ${name}`);
  let failure: string | undefined;
  try {
    failure = await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  console.log(failure === undefined ? `ok ${name}` : `FAIL ${name}: ${failure}`);
}

// --- setup ---------------------------------------------------------------------------------------

await startDispatch().catch((error: unknown) => setupFailed("the first envoy-dispatch", error));
for (const session of [sessionA, sessionB]) {
  await registerSession(session).catch((error: unknown) =>
    setupFailed(`the registration of ${session}`, error)
  );
}
await claimRole(sessionA).catch((error: unknown) => setupFailed(`the claim of ${role}`, error));
await asPerson("POST", "/api/v1/projects", { key: "DIN", name: "Delivery intents" }).catch(
  (error: unknown) => setupFailed("the project", error)
);
const issue = (await asPerson("POST", "/api/v1/issues", {
  project: "DIN",
  title: "The delivery intents proof",
}).catch((error: unknown) => setupFailed("the issue", error))) as Json;
const issueKey = String(issue.key);
console.log(
  `setup: person ${person}; sessions ${sessionA} and ${sessionB}, each on its own consumer; role ${role} held by ${await roleHolder()}; issue ${issueKey}`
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
  // The server's own time of each create, from the one line each served request writes.
  const times: number[] = [];
  for (const line of dispatchLog().split("\n")) {
    if (!line.includes(requestLine) || !line.includes(`route=${agentMessageRoute}`)) continue;
    const elapsed = /\belapsed_ms=(\d+)\b/.exec(line);
    if (elapsed !== null) times.push(Number(elapsed[1]));
  }
  times.sort((left, right) => left - right);
  if (times.length !== timingCreates) {
    setupFailed(
      "the access lines",
      `the log holds ${times.length} lines of ${agentMessageRoute}, not the ${timingCreates} creates this run made`
    );
  }
  // The nearest-rank percentile: the smallest time at or above the fraction of the run.
  const percentile = (fraction: number) =>
    times[Math.max(1, Math.ceil(fraction * times.length)) - 1];
  const p50 = percentile(0.5);
  const p95 = percentile(0.95);
  const p99 = percentile(0.99);
  console.log(
    `timing: ${timingCreates} direct messages to ${sessionA} in ${(wall / 1000).toFixed(1)}s; the server's own time of each create: p50 ${p50}ms p95 ${p95}ms p99 ${p99}ms (min ${times[0]}ms, max ${times[times.length - 1]}ms)`
  );
  note(
    `${countOf(sessionA, marker)} of the ${timingCreates} copies reached ${sessionA}'s consumer`
  );
  await killDispatch();
  await nats.close();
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
  console.log(`timing: p95 within ${p95BoundMs}ms and p99 within ${p99BoundMs}ms (R5)`);
  process.exit(0);
}

// --- cases ---------------------------------------------------------------------------------------

// A session a comment mentions is handed that comment once, through the intent the write
// committed.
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
  note("envoy-dispatch is up again");
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

// A mention of a role the first session holds: the relay resolves the role and its send carries
// the role's mark (D1).
await runCase("mention-role", async () => {
  const marker = markerFor("mention-role");
  const written = (await comment(issueKey, `role:${role}`, marker)) as Json;
  note(
    `the person commented ${String(written.id)} mentioning role:${role}, held by ${await roleHolder()}`
  );
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
});

// The role's claim moves between the write and its relay, which the kill makes a window of: the
// holder at delivery is handed the copy, and the holder at the write is handed none (R2).
await runCase("mention-role-moved", async () => {
  const marker = markerFor("mention-role-moved");
  const written = (await comment(issueKey, `role:${role}`, marker)) as Json;
  await killDispatch();
  note(`the person commented ${String(written.id)} mentioning role:${role}, held by ${sessionA}`);
  await claimRole(sessionB);
  note(`${role} is held by ${await roleHolder()} now, with envoy-dispatch down`);
  await startDispatch();
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 1 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 0, [sessionB]: 1 });
});

// A direct message to a running session: its create answers the attempt as the relay settled it,
// which is sent (R5).
await runCase("message-direct", async () => {
  const marker = markerFor("message-direct");
  const state = deliveryState(await agentMessage(sessionA, marker));
  note(`the person sent a message to ${sessionA}; its create answered the attempt ${state}`);
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 0 });
  note(countsLine(marker));
  if (state !== "sent") return `expected the create to answer the attempt sent, read ${state}`;
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 0 });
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
  await settledCopies(marker, { [sessionA]: 1, [sessionB]: 1 });
  note(countsLine(marker));
  return copiesDiffer(marker, { [sessionA]: 1, [sessionB]: 1 });
});

// A write that rolls back commits no intent, and nothing is ever sent for it (R1).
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
    answered = (error instanceof Error ? error.message : String(error)).split("\n")[0];
  }
  note(`with DISPATCH_TEST_DELIVERY_COMMIT=rollback the comment answered: ${answered}`);
  await restartDispatch();
  note("envoy-dispatch is up again with no hook");
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 0 }, noCopyWaitMs);
  const after = intentsHeld();
  note(`${countsLine(marker)}; delivery_intents holds ${after} rows, ${before} before the write`);
  if (answered.startsWith("201 ")) return "the rolled-back write was answered 201";
  if (after !== before) return `the rolled-back write left ${after - before} delivery intent(s)`;
  return copiesDiffer(marker, { [sessionA]: 0, [sessionB]: 0 });
});

// A kill between a write's delivery intents and its commit leaves no comment, no attempt and no
// intent, and sends nothing (R1): the write is held inside its own transaction, the process is
// killed there, and its successor finds nothing to relay. The rows are read as well as the
// copies, because a write whose intents were not of its own transaction would leave the comment
// and its attempt behind with no intent, which no copy count would show within this case's wait.
await runCase("killed-before-the-commit", async () => {
  const marker = markerFor("killed-before-the-commit");
  const before = intentsHeld();
  const logBefore = dispatchLog().length;
  await restartDispatch({ DISPATCH_TEST_DELIVERY_COMMIT: "hold", DISPATCH_TEST_HOOKS: "1" });
  const held = comment(issueKey, `session:${sessionA}`, marker).catch(() => undefined);
  const deadline = Date.now() + holdLineWaitMs;
  while (!dispatchLog().slice(logBefore).includes(holdLine)) {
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
  await settledCopies(marker, { [sessionA]: 0, [sessionB]: 0 }, noCopyWaitMs);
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

const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}`
);
await killDispatch();
await nats.close();
process.exit(failed.length === 0 ? 0 : 1);
