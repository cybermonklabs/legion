// The driver of check-states-publish.sh: it drives a real envoy-dispatch over HTTP as one session
// (the run's agent token, each write naming the session as `actor`) and one person (the dev
// sign-in cookie), records each result and writes each handoff with the real `dispatch` command
// (packages/envoy-client/bin/dispatch.ts), publishes each pull-request event as the normalized
// `pull_request` envelope on the run's own NATS, the one path Dispatch's delivery intake reads,
// and reads every envelope Dispatch's outbox publishes on `notifications.dispatch.issue.ACME-1.>`,
// which holds the subject the Legion daemon's durable consumes (`notifications.dispatch.issue.>`).
//
//   CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN=<token> \
//     CHECK_STATES_PUBLISH_E2E_DATABASE_URL=<dsn> \
//     [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
//     bun scripts/e2e/check-states-publish.ts <dispatch-url> <nats-url> <fake-github-url>
//
// The issue is ACME-1, whose Verification document holds the two `before_merge` checks k1 and k2,
// and whose one pull request, acme/app#70 on the branch legion/ACME-1, is at the head H1 and moves
// to the head H2. Every check.state_changed payload the run reads is parsed with
// CheckStateChangedEventPayloadSchema of packages/contracts, and a payload the schema refuses
// fails the case that reads it.
//
// The cases, in this order, each run alone or after the others: a case first brings the pull
// request to the head it needs (opened at H1, then pushed from H1 to H2), once a run, and waits
// for the states that publishes. CHECK_STATES_PUBLISH_E2E_CASES chooses them (a comma- or
// space-separated list; every case when it is unset or empty); a name that is no case exits 2.
//   - open-head: the `opened` envelope at H1, then a fail of k1 recorded with `dispatch result`:
//     one envelope of k1 at H1, no for fail, naming #70. The case then retracts that fail and reads
//     k1 at H1 back to no for no_result, so the pass of former-head counts alone there;
//   - former-head: the `synchronize` envelope from H1 to H2, then a pass of k1 at H1, the head #70
//     left: one envelope of k1 at H1, yes from the tester;
//   - no-change: a pass of k2 at H2, which publishes one envelope, yes; then the same pass again,
//     which publishes no envelope of k2 at H2 within 10 s;
//   - test-handoff: a fail of k2 at H2, then at once `dispatch handoff-write --phase test`: the
//     envelope of k2 at H2 comes before the `handoff.recorded` envelope, in the issue's log and on
//     the bus, and GET /api/v1/handoffs/{id} of the handoff that envelope names carries
//     check_states_serial equal to the serial of k2's envelope;
//   - test-handoff-unsettled: the settler's lease of ACME-1 held on a connection of the driver's
//     own (duty.Exclusive's two-key lock, the namespace "LOOP" and hashtext('check-states:ACME-1')),
//     a pass of k1 at H2, then `dispatch handoff-write --phase test`: it exits 1 naming
//     CHECK_STATES_UNSETTLED once the server's 30 s wait ends, and the issue holds no new test
//     handoff; with the lease let go, the envelope of k1 at H2 comes, and a second `dispatch
//     handoff-write --phase test` exits 0 with one new test handoff whose check_states_serial is
//     that envelope's serial.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; a summary
// follows, and the exit status is 1 when any case failed. A step outside the cases that fails (the
// sign-in, the project, the fake GitHub's seed, the delivery intake's bind, the issue's seed)
// exits 2 naming it.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { connect, StringCodec } from "nats";
// By path: the root package does not depend on @legion/contracts. The namespace import defers
// the schema lookup until a state payload arrives, so a base with no publisher or schema runs
// the cases and fails their assertions. A missing schema still refuses any state payload.
import * as issueContracts from "../../packages/contracts/src/dispatch-api-issues";

const [dispatchUrl, natsUrl, githubUrl] = process.argv.slice(2);
const agentToken = process.env.CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN ?? "";
const databaseUrl = process.env.CHECK_STATES_PUBLISH_E2E_DATABASE_URL ?? "";
if (
  dispatchUrl === undefined ||
  natsUrl === undefined ||
  githubUrl === undefined ||
  !agentToken ||
  !databaseUrl
) {
  process.stderr.write(
    "usage: CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN=<token> CHECK_STATES_PUBLISH_E2E_DATABASE_URL=<dsn> [CHECK_STATES_PUBLISH_E2E_CASES=<case>,...] bun check-states-publish.ts <dispatch-url> <nats-url> <fake-github-url>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

/** Every case, in the order a run makes them. */
const caseNames = [
  "open-head",
  "former-head",
  "no-change",
  "test-handoff",
  "test-handoff-unsettled",
] as const;
type CaseName = (typeof caseNames)[number];

const asked = (process.env.CHECK_STATES_PUBLISH_E2E_CASES ?? "")
  .split(/[\s,]+/)
  .filter((name) => name !== "");
const unknown = asked.filter((name) => !(caseNames as readonly string[]).includes(name));
if (unknown.length > 0) {
  process.stderr.write(
    `CHECK_STATES_PUBLISH_E2E_CASES names ${unknown.join(", ")}, which is no case; the cases are ${caseNames.join(", ")}\n`
  );
  process.exit(2);
}
const chosen = new Set<string>(asked.length === 0 ? caseNames : asked);

/** How long an envelope a write causes may take to come: the settle runs on the write's own
 *  notification, and the outbox publishes within its tick. */
const envelopeWaitMs = 30_000;
/** How long a case listens past the first envelope it waited for, so that a second envelope of
 *  the same check and head, which would break "one envelope", has come by the time it counts. */
const quietMs = 3_000;
/** How long no-change listens for an envelope its second pass must not cause. */
const noChangeMs = 10_000;
/** How long the setup waits for the delivery intake to bind its durable after the server answers. */
const intakeBindWaitMs = 60_000;
const pollMs = 100;

const person = "alice";
const session = "check-states-publish-e2e";
const project = "ACME";
const issue = "ACME-1";
const repo = "acme/app";
const pullRequest = 70;
const H1 = "a1".repeat(20);
const H2 = "a2".repeat(20);
/** The commit the default branch ends at, which heads no pull request. */
const mainHead = "a0".repeat(20);
/** duty.Exclusive's lease, a session-level two-key advisory lock: the namespace "LOOP"
 *  (duty's leaseNamespace, 0x4C4F4F50) and the hashtext of the lease's name, which for a settle
 *  of an issue is "check-states:" and the issue's key (api's checkStatesLeasePrefix). */
const leaseNamespace = 0x4c4f4f50;
const settlerLease = `check-states:${issue}`;

type Json = Record<string, unknown>;

const codec = StringCodec();
const nats = await connect({ name: "check-states-publish", servers: natsUrl });

/** One event of ACME-1 as an envelope of the outbox carried it: where it came in the order the
 *  run read the bus, the event's id in the issue's log, its type and payload, and for a
 *  check.state_changed event the payload as the contract's schema read it, or why it refused it. */
interface Seen {
  readonly arrival: number;
  readonly id: number;
  readonly type: string;
  readonly payload: Json;
  readonly refused?: string;
}

/** Every event of ACME-1 the bus carried, once each, in the order the run read them. */
const seen: Seen[] = [];
const seenIDs = new Set<number>();
/** Copies of an event already read, which the outbox may send again. */
let copies = 0;
const subscription = nats.subscribe(`notifications.dispatch.issue.${issue}.>`);
void (async () => {
  for await (const message of subscription) {
    try {
      const envelope = JSON.parse(codec.decode(message.data)) as Json;
      const event = JSON.parse(String(envelope.payload)) as Json;
      const id = Number(event.id);
      if (seenIDs.has(id)) {
        copies++;
        continue;
      }
      seenIDs.add(id);
      const type = String(event.type);
      const payload = (event.payload ?? {}) as Json;
      if (type !== "check.state_changed") {
        seen.push({ arrival: seen.length, id, payload, type });
        continue;
      }
      let refused: string | undefined;
      try {
        const parsed = issueContracts.CheckStateChangedEventPayloadSchema.safeParse(payload);
        if (!parsed.success) refused = parsed.error.message;
      } catch (error) {
        refused = error instanceof Error ? error.message : String(error);
      }
      seen.push({ arrival: seen.length, id, payload, refused, type });
    } catch (error) {
      process.stderr.write(
        `an envelope on ${message.subject} did not decode: ${error instanceof Error ? error.message : error}\n`
      );
    }
  }
})();

async function call(
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<unknown> {
  const response = await fetch(new URL(path, dispatchUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text === "" ? undefined : JSON.parse(text);
}

/** The session's request: the agent token, and on a write the session as its `actor`. */
function asSession(method: string, path: string, body?: Json): Promise<unknown> {
  const payload =
    body === undefined ? undefined : { ...body, actor: { id: session, kind: "session" } };
  return call(method, path, { Authorization: `Bearer ${agentToken}` }, payload);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

async function signIn(login: string): Promise<string> {
  const path = `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
  const response = await fetch(new URL(path, dispatchUrl), { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) {
    throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  }
  return cookie;
}

const personCookie = await signIn(person).catch((error: unknown) => setupFailed("sign-in", error));

/** The person's request: the session cookie, and the dashboard origin every cookie write needs. */
function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return call(method, path, { Cookie: personCookie, Origin: origin }, body);
}

function issuePath(rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(issue)}${rest}`;
}

/** What one run of the `dispatch` command answered: its exit code and what it printed. */
interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

/** This checkout's `dispatch` command. */
const dispatchCommand = join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts");

/** Runs the `dispatch` command with `argv` against the run's own server as the run's session,
 *  with `stdin` on its standard input, and answers its exit code and what it printed, whatever
 *  the code. It gets a home of its own and the variables that name its host, its session and the
 *  server, so no envoy.json, token file or session state of the caller's is read. */
async function runDispatch(argv: readonly string[], stdin?: string): Promise<DispatchRun> {
  const home = mkdtempSync(join(tmpdir(), "check-states-publish-cli-"));
  try {
    const child = Bun.spawn([process.execPath, dispatchCommand, ...argv], {
      env: {
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: session,
        DISPATCH_TOKEN: agentToken,
        DISPATCH_URL: dispatchUrl,
        HOME: home,
        PATH: process.env.PATH ?? "",
      },
      stderr: "pipe",
      stdin: stdin === undefined ? "ignore" : new Blob([stdin]),
      stdout: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { code, stderr, stdout };
  } finally {
    rmSync(home, { force: true, recursive: true });
  }
}

/** The command line `dispatch` with `argv`, as a FAIL line names it. */
function commandText(argv: readonly string[]): string {
  return `dispatch ${argv.join(" ")}`;
}

/** What a run printed, as one FAIL line carries it. */
function printed(run: DispatchRun): string {
  return `stdout ${JSON.stringify(run.stdout.trim())}, stderr ${JSON.stringify(run.stderr.trim())}`;
}

/** Records `verdict` of `check` at `commit` with `dispatch result`, as the tester: the run's
 *  session holds the tester role of ACME-1, and Dispatch stores the role its recording session
 *  holds on the issue. A pass states its negative control, which a `before_merge` pass needs. */
async function recordResult(
  check: string,
  verdict: "pass" | "fail",
  commit: string
): Promise<void> {
  const argv = [
    "result",
    "--issue",
    issue,
    "--check",
    check,
    "--role",
    "tester",
    "--verdict",
    verdict,
    "--commit",
    commit,
    "--run",
    "bash scripts/e2e/check-states-publish.sh",
    "--observed",
    `${verdict} of ${check} at ${commit.slice(0, 12)}`,
    ...(verdict === "pass"
      ? ["--negative-control", "Broke what the check proves and the run failed."]
      : []),
  ];
  const run = await runDispatch(argv);
  if (run.code !== 0) {
    throw new Error(`${commandText(argv)} exited ${run.code}: ${printed(run)}`);
  }
  note(`recorded ${verdict} of ${check} at ${commit.slice(0, 12)} with dispatch result`);
}

/** The handoff body each `dispatch handoff-write --phase test` sends: one JSON object. */
const handoffBody = `${JSON.stringify({ summary: "The check states publish proof's test handoff." })}\n`;
const handoffArgv = ["handoff-write", "--issue", issue, "--phase", "test", "--body-file", "-"];

/** Writes the test handoff with `dispatch handoff-write`, its body on stdin. */
function writeTestHandoff(): Promise<DispatchRun> {
  return runDispatch(handoffArgv, handoffBody);
}

/** ACME-1's test handoffs, newest first, as GET /api/v1/issues/{key}/handoffs lists them. */
async function testHandoffs(): Promise<{ id: string; version: number }[]> {
  const listed = (await asSession("GET", issuePath("/handoffs"))) as {
    id: string;
    phase: string;
    version: number;
  }[];
  return listed.filter((handoff) => handoff.phase === "test");
}

/** The check_states_serial GET /api/v1/handoffs/{id} answers, read with the agent token. */
async function handoffSerial(id: string): Promise<number | undefined> {
  const handoff = (await asSession("GET", `/api/v1/handoffs/${encodeURIComponent(id)}`)) as {
    check_states_serial?: number;
  };
  return handoff.check_states_serial;
}

/** Publishes one normalized `pull_request` envelope of #70, the shape Envoy relays and the shape
 *  Dispatch's intake reads: the envelope's `payload` is the flat string map, and its subject is
 *  `notifications.github.<owner>.<repo>.pr.<number>`. */
async function publishPullRequest(fields: Record<string, string>): Promise<string> {
  const [owner, name] = repo.split("/");
  const subject = `notifications.github.${owner}.${name}.pr.${pullRequest}`;
  const payload = {
    base_ref: "main",
    body: `Proves ${issue}.`,
    head_ref: `legion/${issue}`,
    head_repo: repo,
    kind: "pr",
    merged: "false",
    number: String(pullRequest),
    repo,
    state: "open",
    title: `${issue} the check states proof's pull request`,
    url: `https://github.com/${repo}/pull/${pullRequest}`,
    ...fields,
  };
  const eventID = `check-states-publish-pr-${pullRequest}-${fields.action}-${String(fields.head_sha).slice(0, 7)}`;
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

/** The check.state_changed events of `check` at `head` read after the first `after`. */
function statesOf(after: number, check: string, head: string): Seen[] {
  return seen
    .slice(after)
    .filter(
      (event) =>
        event.type === "check.state_changed" &&
        event.payload.check === check &&
        event.payload.head === head
    );
}

/** Waits, bounded, for `found` to answer an event from what the bus carried, and answers it. */
async function awaitSeen(
  found: () => Seen | undefined,
  withinMs = envelopeWaitMs
): Promise<Seen | undefined> {
  const deadline = Date.now() + withinMs;
  for (;;) {
    const event = found();
    if (event !== undefined || Date.now() >= deadline) return event;
    await Bun.sleep(pollMs);
  }
}

/** A state event in the words a case prints and compares. */
function stateText(event: Seen): string {
  const p = event.payload;
  const roles = Array.isArray(p.roles) && p.roles.length > 0 ? ` from ${p.roles.join(", ")}` : "";
  return `${p.check} at ${String(p.head).slice(0, 12)} of ${p.repo} ${JSON.stringify(p.pull_requests)}: ${p.state}${p.reason === "" ? "" : ` for ${p.reason}`}${roles}, serial ${p.serial} (event ${event.id})`;
}

/** The one state event of `check` at `head` that `what` causes: it waits for the first, listens
 *  `quietMs` more, and fails unless exactly one came and the contract's schema reads it. */
async function oneState(after: number, check: string, head: string, what: string): Promise<Seen> {
  const first = await awaitSeen(() => statesOf(after, check, head)[0]);
  if (first === undefined) {
    throw new Error(
      `no check.state_changed envelope of ${check} at ${head.slice(0, 12)} came within ${envelopeWaitMs / 1_000} s of ${what}`
    );
  }
  await Bun.sleep(quietMs);
  const all = statesOf(after, check, head);
  for (const event of all) note(`envelope: ${stateText(event)}`);
  if (all.length !== 1) {
    throw new Error(
      `${all.length} check.state_changed envelopes of ${check} at ${head.slice(0, 12)} came after ${what}, want 1`
    );
  }
  if (first.refused !== undefined) {
    throw new Error(`CheckStateChangedEventPayloadSchema refuses the payload: ${first.refused}`);
  }
  return first;
}

/** Fails where the event's state, reason or roles are not what is wanted. */
function want(event: Seen, state: string, reason: string, roles: readonly string[]): void {
  const p = event.payload;
  const got = `${p.state}/${p.reason}/${JSON.stringify(p.roles)}/${JSON.stringify(p.pull_requests)}/${p.repo}`;
  const wanted = `${state}/${reason}/${JSON.stringify(roles)}/[${pullRequest}]/${repo}`;
  if (got !== wanted) {
    throw new Error(
      `the envelope reads ${got} (state/reason/roles/pull requests/repo), want ${wanted}`
    );
  }
}

/** Waits for the first state event of each of k1 and k2 at `head` after `after`. */
async function awaitHeadStates(after: number, head: string, what: string): Promise<void> {
  for (const check of ["k1", "k2"]) {
    const event = await awaitSeen(() => statesOf(after, check, head)[0]);
    if (event === undefined) {
      throw new Error(
        `no check.state_changed envelope of ${check} at ${head.slice(0, 12)} came within ${envelopeWaitMs / 1_000} s of ${what}`
      );
    }
    note(`envelope: ${stateText(event)}`);
  }
}

let opened = false;
let pushed = false;

/** Opens #70 at H1 with the `opened` envelope, once a run, and waits for the first states of k1
 *  and k2 there. */
async function ensureOpened(): Promise<void> {
  if (opened) return;
  opened = true;
  const after = seen.length;
  const subject = await publishPullRequest({
    action: "opened",
    head_sha: H1,
    updated_at: new Date(Date.now() - 120_000).toISOString(),
  });
  note(`published #${pullRequest}'s opened envelope at H1 ${H1.slice(0, 12)} on ${subject}`);
  await awaitHeadStates(after, H1, "the opened envelope");
}

/** Pushes #70 from H1 to H2 with the `synchronize` envelope, once a run, after opening it, and
 *  waits for the first states of k1 and k2 at H2. */
async function ensurePushed(): Promise<void> {
  await ensureOpened();
  if (pushed) return;
  pushed = true;
  const after = seen.length;
  const subject = await publishPullRequest({
    action: "synchronize",
    before: H1,
    head_sha: H2,
    updated_at: new Date(Date.now() - 60_000).toISOString(),
  });
  note(
    `published #${pullRequest}'s synchronize envelope from H1 ${H1.slice(0, 12)} to H2 ${H2.slice(0, 12)} on ${subject}`
  );
  await awaitHeadStates(after, H2, "the synchronize envelope");
}

/** The id of ACME-1's newest result of `check` at `commit` with `verdict`. */
async function resultID(check: string, commit: string, verdict: string): Promise<string> {
  const body = (await asSession("GET", issuePath("/results"))) as {
    checks: { block_id: string; results?: { id: string; commit_sha: string; verdict: string }[] }[];
  };
  const found = body.checks
    .find((block) => block.block_id === check)
    ?.results?.find((result) => result.commit_sha === commit && result.verdict === verdict);
  if (found === undefined) throw new Error(`${issue} holds no ${verdict} of ${check} at ${commit}`);
  return found.id;
}

/** Runs one statement against the run's own database with psql and answers what it printed,
 *  rows bare and columns separated by `|` (`-tA`). */
async function sql(statement: string): Promise<string> {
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

/** The application_name of the connection that holds the settler's lease, by which the lock's
 *  holder is told from a settle's own lease connection in pg_locks. */
const leaseHolderName = "check-states-publish-lease";
/** How many sessions named `leaseHolderName` hold the settler's lease of ACME-1, which is the lock
 *  duty's leaseHeld reads (pg_locks' objsubid 2 for a two-key advisory lock). */
const leaseHeldQuery = `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
  where l.locktype = 'advisory' and l.granted and l.objsubid = 2
    and l.classid = ${leaseNamespace}::oid and l.objid = hashtext('${settlerLease}')::oid
    and a.application_name = '${leaseHolderName}'`;

/** A connection of the driver's own that holds the settler's lease of ACME-1, as another
 *  process's settle holds it: one psql session, alive until `release`. */
interface HeldLease {
  release(): Promise<void>;
}

/** Takes the settler's lease of ACME-1 on a psql session of its own and answers once pg_locks
 *  shows that session holding it. It takes the lock with pg_advisory_lock, the waiting form of the
 *  pg_try_advisory_lock a settle takes, so a settle running at that moment ends first and the
 *  session holds the lease the moment it is free. The hold is read from pg_locks, by the
 *  session's application_name, rather than from what psql prints, which the driver discards. */
async function holdSettlerLease(): Promise<HeldLease> {
  const child = Bun.spawn(["psql", databaseUrl, "-X", "-q", "-v", "ON_ERROR_STOP=1"], {
    env: { ...process.env, PGAPPNAME: leaseHolderName },
    stderr: "pipe",
    stdin: "pipe",
    stdout: "ignore",
  });
  child.stdin.write(`select pg_advisory_lock(${leaseNamespace}, hashtext('${settlerLease}'));\n`);
  await child.stdin.flush();
  const deadline = Date.now() + 10_000;
  while ((await sql(leaseHeldQuery)) !== "1") {
    if (child.exitCode !== null) {
      throw new Error(
        `psql ended before it held ${settlerLease}: ${await new Response(child.stderr).text()}`
      );
    }
    if (Date.now() >= deadline) {
      child.kill();
      throw new Error(`the driver's psql session does not hold ${settlerLease} after 10 s`);
    }
    await Bun.sleep(pollMs);
  }
  note(`holding the settler's lease ${settlerLease} on a psql session of the driver's own`);
  let released = false;
  return {
    async release() {
      if (released) return;
      released = true;
      child.stdin.write(
        `select pg_advisory_unlock(${leaseNamespace}, hashtext('${settlerLease}'));\n\\q\n`
      );
      await child.stdin.end();
      const code = await child.exited;
      const left = await sql(leaseHeldQuery);
      note(
        `let the settler's lease go (psql exited ${code}; sessions of the driver holding it: ${left})`
      );
      if (left !== "0") throw new Error(`the driver's psql session still holds ${settlerLease}`);
    },
  };
}

function note(line: string): void {
  console.log(`   ${line}`);
}

const results: { name: string; ok: boolean }[] = [];

async function runCase(name: CaseName, body: () => Promise<void>): Promise<void> {
  if (!chosen.has(name)) return;
  console.log(`== ${name}`);
  const started = Date.now();
  let failure: string | undefined;
  try {
    await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === undefined });
  const seconds = Math.round((Date.now() - started) / 1_000);
  console.log(failure === undefined ? `ok ${name} (${seconds}s)` : `FAIL ${name}: ${failure}`);
}

// --- setup ---------------------------------------------------------------------------------------

// The fake GitHub answers for acme/app, the repository ACME's issues resolve to: the record route
// asks GitHub whether that repository holds a result's commit and refuses one it does not, so the
// repository holds H1 and H2. `commit_pulls` is empty: the record route's read-through asks GitHub
// which pull requests name a result's commit, and with no answer there the only thing that teaches
// Dispatch a head is the envelope a case publishes.
{
  const seeded = await fetch(new URL("/__fixture/repos", githubUrl), {
    body: JSON.stringify({
      [repo]: {
        actions: "read",
        branch_commits: { main: [mainHead] },
        commits: [H1, H2, mainHead],
        contents: "read",
        default_branch: "main",
        installation_id: 512,
        pull_requests: "read",
        pulls: {},
      },
    }),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  }).catch((error: unknown) => setupFailed("fake GitHub seed", error));
  if (!seeded.ok) setupFailed("fake GitHub seed", `${seeded.status} ${await seeded.text()}`);
}

await asPerson("POST", "/api/v1/projects", { key: project, name: "Check states" }).catch(
  (error: unknown) => setupFailed(`project ${project}`, error)
);
await asSession("PUT", `/api/v1/projects/${project}/default-repository`, { repo }).catch(
  (error: unknown) => setupFailed(`default repository ${repo} of ${project}`, error)
);

// The delivery intake binds its durable at boot, with no delivery settings saved, and its first
// bind starts at the stream's next message, so an envelope published before that bind is never
// delivered: the setup waits for the durable to be push-bound before any case publishes one.
{
  const manager = await nats.jetstreamManager();
  const deadline = Date.now() + intakeBindWaitMs;
  let state = "not read";
  for (;;) {
    try {
      const info = await manager.consumers.info("ENVOY_NOTIFICATIONS", "delivery-events");
      if (info.push_bound) break;
      state = "created, not push-bound";
    } catch (error) {
      state = error instanceof Error ? error.message : String(error);
    }
    if (Date.now() >= deadline) {
      setupFailed(
        "the delivery intake's bind",
        `delivery-events is ${state} after ${intakeBindWaitMs} ms`
      );
    }
    await Bun.sleep(pollMs);
  }
}

// ACME-1: a spec that marks one requirement, a Verification document holding k1 and k2, and the
// run's session as its tester, published as the Legion daemon of the project publishes it, which
// the server takes from the agent token because it runs without DISPATCH_LEGION_STATUS_SCOPE.
{
  const created = (await asPerson("POST", "/api/v1/issues", {
    force: true,
    project,
    spec: "Each change of a check's state is published.\n\n:::requirement{#r1}\nA state event comes for each change of a check's state.\n:::\n",
    title: "Each change of a check's state is published",
  }).catch((error: unknown) => setupFailed(`issue ${issue}`, error))) as Json;
  if (created.key !== issue) setupFailed(`issue ${issue}`, `the issue was made as ${created.key}`);
  const check = (id: string): string =>
    `:::check{#${id} serves="dispatch://${issue}/spec#b-r1" surface="cli" run="bash scripts/e2e/check-states-publish.sh" when="before_merge"}\nThe state of ${id} at each head is published.\n:::\n`;
  await asSession("POST", issuePath("/artifacts"), {
    content: `How ${issue} is proved.\n\n${check("k1")}\n${check("k2")}`,
    name: "verification.md",
  }).catch((error: unknown) => setupFailed(`${issue}'s Verification document`, error));
  await call(
    "PUT",
    issuePath("/role-holders"),
    { Authorization: `Bearer ${agentToken}` },
    {
      actor: { id: `legion-daemon:${project}`, kind: "session" },
      holders: [{ role: "tester", session }],
    }
  ).catch((error: unknown) => setupFailed(`${issue}'s role holders`, error));
}

console.log(
  `setup: person ${person}; session ${session}, the tester of ${issue} (checks k1 and k2, before_merge); ${repo}#${pullRequest} on legion/${issue}, H1 ${H1.slice(0, 12)}, H2 ${H2.slice(0, 12)}; cases ${[...chosen].join(", ")}`
);

// --- cases ---------------------------------------------------------------------------------------

await runCase("open-head", async () => {
  await ensureOpened();
  const after = seen.length;
  await recordResult("k1", "fail", H1);
  const event = await oneState(after, "k1", H1, "the fail of k1 at H1");
  want(event, "no", "fail", []);
  // The pass former-head records at H1 must count there alone, so this fail is retracted, and
  // k1 at H1 reads no for no_result again.
  const retractAfter = seen.length;
  const id = await resultID("k1", H1, "fail");
  await asSession("POST", `/api/v1/results/${encodeURIComponent(id)}/retract`, {
    reason: "The proof's open-head case leaves k1 at H1 with no result.",
  });
  note(`retracted the fail of k1 at H1 (${id})`);
  want(await oneState(retractAfter, "k1", H1, "the retraction"), "no", "no_result", []);
});

await runCase("former-head", async () => {
  await ensurePushed();
  const after = seen.length;
  await recordResult("k1", "pass", H1);
  const event = await oneState(after, "k1", H1, "the pass of k1 at H1, the head #70 left");
  want(event, "yes", "", ["tester"]);
});

await runCase("no-change", async () => {
  await ensurePushed();
  const after = seen.length;
  await recordResult("k2", "pass", H2);
  want(await oneState(after, "k2", H2, "the first pass of k2 at H2"), "yes", "", ["tester"]);
  const again = seen.length;
  await recordResult("k2", "pass", H2);
  await Bun.sleep(noChangeMs);
  const second = statesOf(again, "k2", H2);
  for (const event of second) note(`envelope: ${stateText(event)}`);
  if (second.length > 0) {
    throw new Error(
      `the same pass again published ${second.length} envelope(s) of k2 at H2 within ${noChangeMs / 1_000} s, want none`
    );
  }
  note(`no envelope of k2 at H2 in the ${noChangeMs / 1_000} s after the same pass again`);
});

await runCase("test-handoff", async () => {
  await ensurePushed();
  const after = seen.length;
  await recordResult("k2", "fail", H2);
  const run = await writeTestHandoff();
  if (run.code !== 0) {
    throw new Error(`${commandText(handoffArgv)} exited ${run.code}, want 0: ${printed(run)}`);
  }
  note(`dispatch handoff-write --phase test: ${run.stdout.trim()}`);
  const state = await awaitSeen(() => statesOf(after, "k2", H2)[0]);
  const recorded = await awaitSeen(() =>
    seen.slice(after).find((event) => event.type === "handoff.recorded")
  );
  if (state === undefined) {
    throw new Error(
      `no check.state_changed envelope of k2 at H2 came within ${envelopeWaitMs / 1_000} s of the fail of k2 at H2`
    );
  }
  note(`envelope: ${stateText(state)} (read ${state.arrival + 1}th)`);
  if (state.refused !== undefined) {
    throw new Error(`CheckStateChangedEventPayloadSchema refuses the payload: ${state.refused}`);
  }
  if (recorded === undefined) {
    throw new Error(`no handoff.recorded envelope came within ${envelopeWaitMs / 1_000} s`);
  }
  note(
    `envelope: handoff.recorded of ${recorded.payload.handoff_id} (event ${recorded.id}, read ${recorded.arrival + 1}th)`
  );
  if (!(state.id < recorded.id && state.arrival < recorded.arrival)) {
    throw new Error(
      `k2's state event ${state.id} (read ${state.arrival + 1}th) does not come before handoff.recorded ${recorded.id} (read ${recorded.arrival + 1}th)`
    );
  }
  const serial = await handoffSerial(String(recorded.payload.handoff_id));
  note(`GET /api/v1/handoffs/${recorded.payload.handoff_id} carries check_states_serial ${serial}`);
  if (serial !== state.payload.serial) {
    throw new Error(
      `the handoff's check_states_serial is ${serial}, want ${state.payload.serial}, the serial of k2's state event`
    );
  }
});

await runCase("test-handoff-unsettled", async () => {
  await ensurePushed();
  const before = await testHandoffs();
  const after = seen.length;
  const lease = await holdSettlerLease();
  try {
    await recordResult("k1", "pass", H2);
    const started = performance.now();
    const first = await writeTestHandoff();
    const elapsed = performance.now() - started;
    note(
      `the first dispatch handoff-write --phase test exited ${first.code} after ${Math.round(elapsed / 1_000)} s`
    );
    if (elapsed < 30_000) {
      throw new Error(
        `the handoff answered after ${elapsed} ms, before the production 30-second fence elapsed`
      );
    }
    const said = `${first.stdout}\n${first.stderr}`;
    if (first.code !== 1 || !said.includes("CHECK_STATES_UNSETTLED")) {
      throw new Error(
        `${commandText(handoffArgv)} exited ${first.code}, want 1 naming CHECK_STATES_UNSETTLED: ${printed(first)}`
      );
    }
    const between = await testHandoffs();
    if (between.length !== before.length) {
      throw new Error(
        `${issue} holds ${between.length - before.length} new test handoff(s) after the refusal, want none`
      );
    }
    const early = statesOf(after, "k1", H2);
    if (early.length > 0) {
      throw new Error(
        `k1 at H2 was published while the settler's lease was held (${stateText(early[0] as Seen)}), so the hold kept nothing from settling`
      );
    }
    note(`${issue} holds no new test handoff, and no state of k1 at H2 was published`);
  } finally {
    await lease.release();
  }
  const state = await awaitSeen(() => statesOf(after, "k1", H2)[0]);
  if (state === undefined) {
    throw new Error(
      `no check.state_changed envelope of k1 at H2 came within ${envelopeWaitMs / 1_000} s of the lease's release`
    );
  }
  note(`envelope: ${stateText(state)}`);
  if (state.refused !== undefined) {
    throw new Error(`CheckStateChangedEventPayloadSchema refuses the payload: ${state.refused}`);
  }
  want(state, "yes", "", ["tester"]);
  const second = await writeTestHandoff();
  if (second.code !== 0) {
    throw new Error(
      `the second ${commandText(handoffArgv)} exited ${second.code}, want 0: ${printed(second)}`
    );
  }
  note(`the second dispatch handoff-write --phase test: ${second.stdout.trim()}`);
  const listed = await testHandoffs();
  const added = listed.filter((handoff) => !before.some((old) => old.id === handoff.id));
  if (added.length !== 1) {
    throw new Error(`${issue} holds ${added.length} new test handoff(s), want 1`);
  }
  const [handoff] = added as [{ id: string; version: number }];
  const serial = await handoffSerial(handoff.id);
  note(
    `GET /api/v1/handoffs/${handoff.id} (version ${handoff.version}) carries check_states_serial ${serial}`
  );
  if (serial !== state.payload.serial) {
    throw new Error(
      `the handoff's check_states_serial is ${serial}, want ${state.payload.serial}, the serial of k1's state event`
    );
  }
});

// --- summary -------------------------------------------------------------------------------------

const refused = seen.filter((event) => event.refused !== undefined);
for (const event of refused) {
  note(`event ${event.id}: CheckStateChangedEventPayloadSchema refuses it: ${event.refused}`);
}
const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}; ${seen.length} events of ${issue} read, ${copies} copies of one already read`
);
subscription.unsubscribe();
await nats.close();
process.exit(failed.length === 0 && refused.length === 0 ? 0 : 1);
