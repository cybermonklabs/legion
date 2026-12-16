// The driver of check-states-publish.sh: it drives a real envoy-dispatch over HTTP as one session
// (the run's agent token, each write naming the session as `actor`) and one person (the dev
// sign-in cookie), records each result and writes each handoff with the real `dispatch` command
// (packages/envoy-client/bin/dispatch.ts), publishes each pull-request event as the normalized
// `pull_request` envelope on the run's own NATS, the one path Dispatch's delivery intake reads,
// reads every envelope Dispatch's outbox publishes on `notifications.dispatch.issue.ACME-1.>`,
// which holds the subject the Legion daemon's durable consumes (`notifications.dispatch.issue.>`),
// and reads what the check states settler stored with psql on the run's own database.
//
//   CHECK_STATES_PUBLISH_E2E_AGENT_TOKEN=<token> \
//     CHECK_STATES_PUBLISH_E2E_DATABASE_URL=<dsn> \
//     [CHECK_STATES_PUBLISH_E2E_CASES=<case>[,<case>...]] \
//     bun scripts/e2e/check-states-publish.ts <dispatch-url> <nats-url> <fake-github-url>
//
// The server withholds the check.state_changed event (the header of
// packages/envoy/internal/dispatch/api/check_states.go says why): its settler stores each change
// of a state in check_states, naming no event (event_seq 0), and deletes the marks of
// check_states_owed it settled, but appends no check.state_changed in either form, and a `test`
// handoff stores no check_states_serial. So each case reads the state the settler stored and finds
// no check.state_changed envelope. A release may append the event again once its rollback target
// knows the type; then the cases that read the event's envelope and the handoff's serial come back
// in place of these.
//
// The issue is ACME-1, whose Verification document holds the two `before_merge` checks k1 and k2,
// and whose one pull request, acme/app#70 on the branch legion/ACME-1, is at the head H1 and moves
// to the head H2.
//
// "No envelope" is none in a window that ends at the envelope of a later event of ACME-1: a
// comment the driver posts once it has read the state stored (the sentinel), or the
// handoff.recorded of the test handoff the case writes. A build that appends the event commits it
// in the transaction that stores the state, so its id is below that later event's, and the outbox
// sends an issue's events to the issue's topic family one at a time in id order (planChains' chain
// of ownerTopicKey, and sendChains, in packages/envoy/internal/dispatch/outbox/batch.go): its state
// envelope comes first whatever the timing. The later envelope has 30 s to come, and a window it
// does not end within them fails the case, since such a window shows nothing.
//
// The cases, in this order, each run alone or after the others: a case first brings the pull
// request to the head it needs (opened at H1, then pushed from H1 to H2), once a run, and waits
// for the states of k1 and k2 stored there. CHECK_STATES_PUBLISH_E2E_CASES chooses them (a comma-
// or space-separated list; every case when it is unset or empty); a name that is no case exits 2.
// "Stored" below is the row of check_states of the check at the head, with the pull requests the
// row of check_state_sets at that head names, read once ACME-1 owes no mark of check_states_owed,
// within 30 s of the write.
//   - open-head: the `opened` envelope at H1, then a fail of k1 recorded with `dispatch result`:
//     k1 at H1 stored no for fail, naming acme/app and [70], and no envelope. The case then
//     retracts that fail: k1 at H1 stored no for no_result, and no envelope, so the pass of
//     former-head counts alone there;
//   - former-head: the `synchronize` envelope from H1 to H2, then a pass of k1 at H1, the head #70
//     left: k1 at H1 stored yes from the tester, and no envelope;
//   - no-change: a pass of k2 at H2: stored yes from the tester, and no envelope; then the same pass
//     again: stored as it was once its mark is settled, and no envelope. The case then retracts the
//     two passes: k2 at H2 stored no for no_result, and no envelope, so the fail of test-handoff
//     counts alone there;
//   - test-handoff: a fail of k2 at H2, then at once `dispatch handoff-write --phase test`: it exits
//     0 with one new test handoff; k2 at H2 is stored no for fail when it returns, since the
//     handoff waited for the fail's settle; no envelope came before the handoff's handoff.recorded;
//     and its check_states_serial is unset: the stored column null, and GET /api/v1/handoffs/{id}
//     without that member;
//   - test-handoff-unsettled: the settler's lease of ACME-1 held on a connection of the driver's
//     own (duty.Exclusive's two-key lock, the namespace "LOOP" and hashtext('check-states:ACME-1')),
//     a pass of k1 at H2, then `dispatch handoff-write --phase test`: it exits 1 naming
//     CHECK_STATES_UNSETTLED once the server's 30 s wait ends, the issue holds no new test handoff,
//     k1 at H2 is stored as it was before the pass, and ACME-1 still owes the pass's mark; with the
//     lease let go, a second `dispatch handoff-write --phase test` at once exits 0 with one new test
//     handoff, k1 at H2 is stored yes from the tester when it returns, no envelope came before the
//     handoff's handoff.recorded, and its check_states_serial is unset as in test-handoff.
// Every state a case reads stored names no event (event_seq 0), which the case asserts after its
// window. A no-envelope, event_seq or serial assertion that fails does not stop its case: the case
// goes on through the retractions that leave the issue as the next case needs it, and its FAIL
// line names each such failure. So a build that appends the event fails every case on its
// no-envelope assertion, and on no state an earlier case left.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`; a summary
// follows, counting every check.state_changed envelope the run read, the setup's heads included,
// and the exit status is 1 when any case failed or the run read any such envelope. A step outside
// the cases that fails (the sign-in, the project, the fake GitHub's seed, the delivery intake's
// bind, the issue's seed) exits 2 naming it.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { connect, StringCodec } from "nats";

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

/** How long a case waits for the settler to store what a write changed and settle every mark
 *  ACME-1 owes: a settle runs on the write's own notification, else on the sweep a second later. */
const settleWaitMs = 30_000;
/** How long the envelope that ends a window may take to come: the outbox publishes an event
 *  within its tick of the event's commit. */
const envelopeWaitMs = 30_000;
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
 *  run read the bus, the event's id in the issue's log, its type and its payload. */
interface Seen {
  readonly arrival: number;
  readonly id: number;
  readonly type: string;
  readonly payload: Json;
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
      const payload = (event.payload ?? {}) as Json;
      seen.push({ arrival: seen.length, id, payload, type: String(event.type) });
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

/** The one test handoff of ACME-1 that `before` does not hold; fails unless exactly one is new. */
async function newTestHandoff(
  before: readonly { id: string }[]
): Promise<{ id: string; version: number }> {
  const added = (await testHandoffs()).filter(
    (handoff) => !before.some((old) => old.id === handoff.id)
  );
  if (added.length !== 1) {
    throw new Error(`${issue} holds ${added.length} new test handoff(s), want 1`);
  }
  const [handoff] = added as [{ id: string; version: number }];
  note(`${issue} holds one new test handoff, ${handoff.id} (version ${handoff.version})`);
  return handoff;
}

/** Fails the case, going on (failLater), unless the handoff `id` leaves its check states serial
 *  unset: its stored check_states_serial null, and GET /api/v1/handoffs/{id}, read with the agent
 *  token, without the check_states_serial member, which a read leaves out for a null serial. */
async function checkNoSerial(id: string): Promise<void> {
  const stored = await sql(
    `select coalesce(check_states_serial::text, 'null') from handoffs where id = '${id}'`
  );
  const read = (await asSession("GET", `/api/v1/handoffs/${encodeURIComponent(id)}`)) as Json;
  const carried = Object.hasOwn(read, "check_states_serial")
    ? `carries check_states_serial ${JSON.stringify(read.check_states_serial)}`
    : "";
  note(
    `handoff ${id}: stored check_states_serial ${stored === "" ? "(no row)" : stored}; GET /api/v1/handoffs/${id} ${carried === "" ? "has no check_states_serial member" : carried}`
  );
  if (stored !== "null") {
    failLater(
      `handoff ${id} stores check_states_serial ${stored === "" ? "nothing, having no row" : stored}, want null: this release stores no serial`
    );
  }
  if (carried !== "") {
    failLater(`GET /api/v1/handoffs/${id} ${carried}, want no such member`);
  }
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

/** A state event in the words a case prints. */
function stateText(event: Seen): string {
  const p = event.payload;
  return `${p.check} at ${String(p.head).slice(0, 12)}: ${p.state}${p.reason ? ` for ${p.reason}` : ""}, serial ${p.serial} (event ${event.id}, arrival ${event.arrival + 1})`;
}

/** Posts a comment on ACME-1 as the session, the sentinel, and answers its comment.created
 *  envelope, which ends the window of a case that writes no handoff. A comment is in no table a
 *  check state is computed from, so it marks nothing owed. */
async function sentinel(what: string): Promise<Seen> {
  const posted = (await asSession("POST", issuePath("/comments"), {
    body: `The check states proof's sentinel after ${what}.`,
  })) as Json;
  const id = String(posted.id);
  const end = await awaitSeen(() =>
    seen.find((event) => event.type === "comment.created" && event.payload.id === id)
  );
  if (end === undefined) {
    throw new Error(
      `no comment.created envelope of the sentinel comment ${id} came within ${envelopeWaitMs / 1_000} s, so the window after ${what} has no end and shows nothing`
    );
  }
  return end;
}

/** The handoff.recorded envelope of the handoff `id`, read after the first `after`, which ends
 *  the window of a case that writes a test handoff. */
async function recordedEnvelope(after: number, id: string): Promise<Seen> {
  const end = await awaitSeen(() =>
    seen
      .slice(after)
      .find((event) => event.type === "handoff.recorded" && event.payload.handoff_id === id)
  );
  if (end === undefined) {
    throw new Error(
      `no handoff.recorded envelope of the handoff ${id} came within ${envelopeWaitMs / 1_000} s, so the window has no end and shows nothing`
    );
  }
  return end;
}

/** Fails the case, going on (failLater), where a check.state_changed envelope of ACME-1 came after
 *  the first `after`, by the time `end`, the envelope of a later event, came: the window a build
 *  that appends the event always fills (the header says why). */
function checkNoStateEnvelope(after: number, end: Seen, what: string): void {
  const states = seen.slice(after).filter((event) => event.type === "check.state_changed");
  for (const event of states) note(`envelope: ${stateText(event)}`);
  const window = `the ${end.type} envelope (event ${end.id}, arrival ${end.arrival + 1}) that ends the window`;
  if (states.length > 0) {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, up to ${window}, want none: this release appends no check.state_changed`
    );
    return;
  }
  note(`no check.state_changed envelope of ${issue} came after ${what}, up to ${window}`);
}

/** What the settler stored of a check at a head: its row of check_states, and the pull requests
 *  the row of check_state_sets at that head names (null where there is no such row). */
interface Stored {
  readonly repo: string;
  readonly state: string;
  readonly reason: string;
  readonly roles: string[];
  readonly event_seq: number;
  readonly pull_requests: number[] | null;
}

/** The state of `check` at `head` as the settler stored it, read with psql; undefined where
 *  nothing is stored. */
async function storedState(check: string, head: string): Promise<Stored | undefined> {
  const rows = await sql(`select json_build_object('repo', s.repo, 'state', s.state,
      'reason', s.reason, 'roles', s.roles, 'event_seq', s.event_seq, 'pull_requests', t.pull_requests)
    from check_states s left join check_state_sets t
      on t.issue_key = s.issue_key and t.repo = s.repo and t.head_sha = s.head_sha
    where s.issue_key = '${issue}' and s.head_sha = '${head}' and s.check_block_id = '${check}'`);
  if (rows === "") return undefined;
  const lines = rows.split("\n");
  if (lines.length !== 1) {
    throw new Error(
      `check_states holds ${lines.length} rows of ${check} at ${head.slice(0, 12)}, want 1: ${rows}`
    );
  }
  return JSON.parse(lines[0] as string) as Stored;
}

/** How many marks of check_states_owed ACME-1 holds, due or not. */
async function owedMarks(): Promise<number> {
  return Number(await sql(`select count(*) from check_states_owed where issue_key = '${issue}'`));
}

/** A stored state in the words a case prints. */
function storedText(check: string, head: string, stored: Stored | undefined): string {
  if (stored === undefined) return `${check} at ${head.slice(0, 12)}: nothing stored`;
  const roles = stored.roles.length > 0 ? ` from ${stored.roles.join(", ")}` : "";
  return `${check} at ${head.slice(0, 12)} of ${stored.repo} ${JSON.stringify(stored.pull_requests)}: ${stored.state}${stored.reason === "" ? "" : ` for ${stored.reason}`}${roles}, event_seq ${stored.event_seq}`;
}

/** What a case compares of a stored state: state/reason/roles/pull requests/repository. */
function storedKey(stored: Stored | undefined): string {
  if (stored === undefined) return "nothing";
  return `${stored.state}/${stored.reason}/${JSON.stringify(stored.roles)}/${JSON.stringify(stored.pull_requests)}/${stored.repo}`;
}

/** The state a case wants stored, in storedKey's words. */
function wanted(state: string, reason: string, roles: readonly string[]): string {
  return `${state}/${reason}/${JSON.stringify(roles)}/[${pullRequest}]/${repo}`;
}

/** Waits, bounded, until ACME-1 owes no mark and `check` at `head` is stored as `want`, and
 *  answers what is stored. The marks are read first: the settle that deletes the last one stores
 *  its states in the same transaction, so a state read after it is the one that settle left. */
async function awaitStored(
  check: string,
  head: string,
  want: string,
  what: string
): Promise<Stored> {
  const deadline = Date.now() + settleWaitMs;
  for (;;) {
    const owed = await owedMarks();
    const stored = await storedState(check, head);
    if (owed === 0 && stored !== undefined && storedKey(stored) === want) {
      note(`stored: ${storedText(check, head, stored)}; ${issue} owes no check states mark`);
      return stored;
    }
    if (Date.now() >= deadline) {
      throw new Error(
        `${settleWaitMs / 1_000} s after ${what}, ${storedText(check, head, stored)} (${storedKey(stored)}) and ${issue} owes ${owed} check states mark(s), want ${want} and none owed`
      );
    }
    await Bun.sleep(pollMs);
  }
}

/** Fails the case, going on (failLater), unless `stored` names no event: event_seq 0, since this
 *  release appends none. */
function checkNamesNoEvent(check: string, head: string, stored: Stored): void {
  if (stored.event_seq !== 0) {
    failLater(
      `${check} at ${head.slice(0, 12)} is stored with event_seq ${stored.event_seq}, want 0: this release appends no event for it to name`
    );
  }
}

/** `what`, a write, changed `check` at `head` to `want`: it is stored and ACME-1 owes no mark, no
 *  check.state_changed envelope came in the window the sentinel ends, and the state names no
 *  event. */
async function storedWithNoEnvelope(
  after: number,
  check: string,
  head: string,
  want: string,
  what: string
): Promise<void> {
  const stored = await awaitStored(check, head, want, what);
  checkNoStateEnvelope(after, await sentinel(what), what);
  checkNamesNoEvent(check, head, stored);
}

/** Waits, bounded, until ACME-1 owes no mark and both k1 and k2 are stored at `head`. */
async function awaitHeadStored(head: string, what: string): Promise<void> {
  const deadline = Date.now() + settleWaitMs;
  for (;;) {
    const owed = await owedMarks();
    const k1 = await storedState("k1", head);
    const k2 = await storedState("k2", head);
    if (owed === 0 && k1 !== undefined && k2 !== undefined) {
      note(`stored: ${storedText("k1", head, k1)}`);
      note(`stored: ${storedText("k2", head, k2)}`);
      return;
    }
    if (Date.now() >= deadline) {
      throw new Error(
        `${settleWaitMs / 1_000} s after ${what}, ${storedText("k1", head, k1)}, ${storedText("k2", head, k2)}, and ${issue} owes ${owed} check states mark(s), want both stored and none owed`
      );
    }
    await Bun.sleep(pollMs);
  }
}

let opened = false;
let pushed = false;

/** Opens #70 at H1 with the `opened` envelope, once a run, and waits for the states of k1 and k2
 *  stored there. */
async function ensureOpened(): Promise<void> {
  if (opened) return;
  opened = true;
  const subject = await publishPullRequest({
    action: "opened",
    head_sha: H1,
    updated_at: new Date(Date.now() - 120_000).toISOString(),
  });
  note(`published #${pullRequest}'s opened envelope at H1 ${H1.slice(0, 12)} on ${subject}`);
  await awaitHeadStored(H1, "the opened envelope");
}

/** Pushes #70 from H1 to H2 with the `synchronize` envelope, once a run, after opening it, and
 *  waits for the states of k1 and k2 stored at H2. */
async function ensurePushed(): Promise<void> {
  await ensureOpened();
  if (pushed) return;
  pushed = true;
  const subject = await publishPullRequest({
    action: "synchronize",
    before: H1,
    head_sha: H2,
    updated_at: new Date(Date.now() - 60_000).toISOString(),
  });
  note(
    `published #${pullRequest}'s synchronize envelope from H1 ${H1.slice(0, 12)} to H2 ${H2.slice(0, 12)} on ${subject}`
  );
  await awaitHeadStored(H2, "the synchronize envelope");
}

/** The ids of ACME-1's unretracted results of `check` at `commit` with `verdict`; fails where
 *  there is none. */
async function resultIDs(check: string, commit: string, verdict: string): Promise<string[]> {
  const body = (await asSession("GET", issuePath("/results"))) as {
    checks: {
      block_id: string;
      results?: { id: string; commit_sha: string; verdict: string; retracted?: unknown }[];
    }[];
  };
  const found = (body.checks.find((block) => block.block_id === check)?.results ?? [])
    .filter(
      (result) =>
        result.commit_sha === commit && result.verdict === verdict && result.retracted == null
    )
    .map((result) => result.id);
  if (found.length === 0) {
    throw new Error(`${issue} holds no unretracted ${verdict} of ${check} at ${commit}`);
  }
  return found;
}

/** Retracts each result of `ids` as the session, for `reason`. */
async function retract(ids: readonly string[], what: string, reason: string): Promise<void> {
  for (const id of ids) {
    await asSession("POST", `/api/v1/results/${encodeURIComponent(id)}/retract`, { reason });
    note(`retracted ${what} (${id})`);
  }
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
/** How many sessions named `leaseHolderName` hold the settler's lease of ACME-1 in the run's own
 *  database, which is the lock duty's leaseHeld reads (pg_locks' objsubid 2 for a two-key advisory
 *  lock). pg_locks shows every database of the server, and an advisory lock is a database's own,
 *  so a run beside this one on the same server, in a database of its own, is not counted. */
const leaseHeldQuery = `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
  where l.locktype = 'advisory' and l.granted and l.objsubid = 2
    and l.database = (select oid from pg_database where datname = current_database())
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

/** The failures of the running case that let it go on: a check.state_changed envelope, a stored
 *  event_seq or a handoff's serial, where this release differs from one that appends the event.
 *  The case's later steps leave the issue as the next case needs it whatever these found, so a
 *  build that appends fails each case on them, not on what an earlier case left. */
let failures: string[] = [];

function failLater(why: string): void {
  note(`fails: ${why}`);
  failures.push(why);
}

async function runCase(name: CaseName, body: () => Promise<void>): Promise<void> {
  if (!chosen.has(name)) return;
  console.log(`== ${name}`);
  const started = Date.now();
  failures = [];
  try {
    await body();
  } catch (error) {
    failures.push(error instanceof Error ? error.message : String(error));
  }
  results.push({ name, ok: failures.length === 0 });
  const seconds = Math.round((Date.now() - started) / 1_000);
  console.log(
    failures.length === 0 ? `ok ${name} (${seconds}s)` : `FAIL ${name}: ${failures.join("; ")}`
  );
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
  await storedWithNoEnvelope(after, "k1", H1, wanted("no", "fail", []), "the fail of k1 at H1");
  // The pass former-head records at H1 must count there alone, so this fail is retracted, and
  // k1 at H1 is stored no for no_result again.
  const retractAfter = seen.length;
  await retract(
    await resultIDs("k1", H1, "fail"),
    "the fail of k1 at H1",
    "The proof's open-head case leaves k1 at H1 with no result."
  );
  await storedWithNoEnvelope(
    retractAfter,
    "k1",
    H1,
    wanted("no", "no_result", []),
    "the retraction"
  );
});

await runCase("former-head", async () => {
  await ensurePushed();
  const after = seen.length;
  await recordResult("k1", "pass", H1);
  await storedWithNoEnvelope(
    after,
    "k1",
    H1,
    wanted("yes", "", ["tester"]),
    "the pass of k1 at H1, the head #70 left"
  );
});

await runCase("no-change", async () => {
  await ensurePushed();
  const yes = wanted("yes", "", ["tester"]);
  const after = seen.length;
  await recordResult("k2", "pass", H2);
  await storedWithNoEnvelope(after, "k2", H2, yes, "the first pass of k2 at H2");
  // The same pass again changes no state: its mark is settled, and the state stays as stored.
  const again = seen.length;
  await recordResult("k2", "pass", H2);
  await storedWithNoEnvelope(again, "k2", H2, yes, "the same pass of k2 at H2 again");
  // The fail test-handoff records at H2 must count there alone, so the two passes are retracted,
  // and k2 at H2 is stored no for no_result again.
  const retractAfter = seen.length;
  await retract(
    await resultIDs("k2", H2, "pass"),
    "a pass of k2 at H2",
    "The proof's no-change case leaves k2 at H2 with no result."
  );
  await storedWithNoEnvelope(
    retractAfter,
    "k2",
    H2,
    wanted("no", "no_result", []),
    "the retractions"
  );
});

await runCase("test-handoff", async () => {
  await ensurePushed();
  const before = await testHandoffs();
  const after = seen.length;
  await recordResult("k2", "fail", H2);
  const run = await writeTestHandoff();
  if (run.code !== 0) {
    throw new Error(`${commandText(handoffArgv)} exited ${run.code}, want 0: ${printed(run)}`);
  }
  note(`dispatch handoff-write --phase test: ${run.stdout.trim()}`);
  // Read at once: the handoff waited for the settle of the fail's mark, so its state is stored.
  const stored = await storedState("k2", H2);
  note(`stored when the handoff-write returned: ${storedText("k2", H2, stored)}`);
  const want = wanted("no", "fail", []);
  if (stored === undefined || storedKey(stored) !== want) {
    throw new Error(
      `k2 at H2 is stored as ${storedKey(stored)} when the handoff-write returned, want ${want}: the test handoff did not wait for the fail's settle`
    );
  }
  const handoff = await newTestHandoff(before);
  checkNoStateEnvelope(after, await recordedEnvelope(after, handoff.id), "the fail of k2 at H2");
  await checkNoSerial(handoff.id);
  checkNamesNoEvent("k2", H2, stored);
});

await runCase("test-handoff-unsettled", async () => {
  await ensurePushed();
  const before = await testHandoffs();
  const prior = await storedState("k1", H2);
  note(`stored before the pass: ${storedText("k1", H2, prior)}`);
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
    const held = await storedState("k1", H2);
    const owed = await owedMarks();
    note(
      `while the lease was held: ${storedText("k1", H2, held)}; ${issue} owes ${owed} check states mark(s)`
    );
    if (storedKey(held) !== storedKey(prior) || owed === 0) {
      throw new Error(
        `while the settler's lease was held, k1 at H2 is stored as ${storedKey(held)} and ${issue} owes ${owed} mark(s), want ${storedKey(prior)} as before the pass and the pass's mark owed, so the hold kept nothing from settling`
      );
    }
    note(
      `${issue} holds no new test handoff, k1 at H2 is stored as before the pass, and its mark is owed`
    );
  } finally {
    await lease.release();
  }
  const second = await writeTestHandoff();
  if (second.code !== 0) {
    throw new Error(
      `the second ${commandText(handoffArgv)} exited ${second.code}, want 0: ${printed(second)}`
    );
  }
  note(`the second dispatch handoff-write --phase test: ${second.stdout.trim()}`);
  const stored = await storedState("k1", H2);
  note(`stored when the second handoff-write returned: ${storedText("k1", H2, stored)}`);
  const want = wanted("yes", "", ["tester"]);
  if (stored === undefined || storedKey(stored) !== want) {
    throw new Error(
      `k1 at H2 is stored as ${storedKey(stored)} when the second handoff-write returned, want ${want}: the test handoff did not wait for the pass's settle`
    );
  }
  const handoff = await newTestHandoff(before);
  checkNoStateEnvelope(after, await recordedEnvelope(after, handoff.id), "the pass of k1 at H2");
  await checkNoSerial(handoff.id);
  checkNamesNoEvent("k1", H2, stored);
});

// --- summary -------------------------------------------------------------------------------------

const states = seen.filter((event) => event.type === "check.state_changed");
for (const event of states) note(`envelope: ${stateText(event)}`);
const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}; ${seen.length} events of ${issue} read, ${states.length} of them check.state_changed (want none), ${copies} copies of one already read`
);
subscription.unsubscribe();
await nats.close();
process.exit(failed.length === 0 && states.length === 0 ? 0 : 1);
