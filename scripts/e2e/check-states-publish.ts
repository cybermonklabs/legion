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
// The settler (the header of packages/envoy/internal/dispatch/api/check_states.go) appends one
// check.state_changed event on the issue for each change of the state of a check at a head, as
// the system actor dispatch-check-states, in the transaction that stores the state in
// check_states with the seq of that event (event_seq) and deletes the marks of check_states_owed
// it settled; a write that changes no state appends none. A row of check_states or
// check_state_sets that names no event (event_seq 0), as a release that withholds the event
// stores it, is published by the settler's next pass with no mark: one event for each such row,
// carrying the state the settle computes then. A `test` handoff waits for no check state and
// stores no check_states_serial.
//
// The issue is ACME-1, whose Verification document holds the two `before_merge` checks k1 and k2,
// and whose one pull request, acme/app#70 on the branch legion/ACME-1, is at the head H1 and moves
// to the head H2. Every check.state_changed payload the run reads is parsed with
// CheckStateChangedEventPayloadSchema of packages/contracts.
//
// A case reads the envelopes a write caused in a window that ends at the envelope of a later event
// of ACME-1: a comment the driver posts once it has read the state stored (the sentinel). A state
// event commits in the transaction that stores the state, so its id is below the sentinel's, and
// the outbox sends an issue's events to the issue's topic family one at a time in id order
// (planChains' chain of ownerTopicKey, and sendChains, in
// packages/envoy/internal/dispatch/outbox/batch.go): the state envelope comes before the
// sentinel's whatever the timing. The sentinel's envelope has 30 s to come, and a window it does
// not end within them fails the case, since such a window shows nothing. "One envelope" of a check
// at a head is exactly one check.state_changed envelope in the window, of that check at that head:
// the schema reads its payload, which carries the state stored (its state, reason and roles, the
// pull requests [70] and the repository acme/app) and the head's set of checks, k1 and k2; it
// names the actor dispatch-check-states; and its event's seq in the issue's log, which the
// envelope carries too, is the stored row's event_seq. "No envelope" is no check.state_changed
// envelope in the window.
//
// The cases, in this order, each run alone or after the others: a case first brings the pull
// request to the head it needs (opened at H1, then pushed from H1 to H2), once a run, and waits
// for the states of k1 and k2 stored there, with one envelope of each and no other in the window
// and the row of check_state_sets at that head naming the seq of one of the two: the head is new,
// and a check's event carries the head's set. CHECK_STATES_PUBLISH_E2E_CASES chooses them (a
// comma- or space-separated list; every case when it is unset or empty); a name that is no case
// exits 2. "Stored" below is the row of check_states of the check at the head, with the pull
// requests the row of check_state_sets at that head names, read once ACME-1 owes no mark of
// check_states_owed, within 30 s of the write.
//   - open-head: the `opened` envelope at H1, then a fail of k1 recorded with `dispatch result`:
//     k1 at H1 stored no for fail, naming acme/app and [70], and one envelope of it. The case then
//     retracts that fail: k1 at H1 stored no for no_result, and one envelope of it, so the pass of
//     former-head counts alone there;
//   - former-head: the `synchronize` envelope from H1 to H2, then a pass of k1 at H1, the head #70
//     left: k1 at H1 stored yes from the tester, and one envelope of it;
//   - no-change: a pass of k2 at H2: stored yes from the tester, and one envelope of it; then the
//     same pass again: stored as it was, naming the first pass's event, once its mark is settled,
//     and no envelope. The case then retracts the two passes: k2 at H2 stored no for no_result, and
//     one envelope of it, so the fail of test-handoff counts alone there;
//   - test-handoff: a fail of k2 at H2, then at once `dispatch handoff-write --phase test`: it exits
//     0 within 20 s with one new test handoff, whose check_states_serial is unset: the stored
//     column null, and GET /api/v1/handoffs/{id} without that member; then k2 at H2 stored no for
//     fail, and one envelope of it;
//   - test-handoff-unsettled: the settler's lease of ACME-1 held on a connection of the driver's
//     own (duty.Exclusive's two-key lock, the namespace "LOOP" and hashtext('check-states:ACME-1')),
//     a pass of k1 at H2, then `dispatch handoff-write --phase test`: it exits 0 within 20 s with
//     one new test handoff whose check_states_serial is unset as in test-handoff, while k1 at H2 is
//     still stored as it was before the pass and ACME-1 still owes the pass's mark: a test handoff
//     waits for no check state. With the lease let go, k1 at H2 stored yes from the tester, and one
//     envelope of it. A build whose test handoff waits for its issue's due marks fails it: there the
//     handoff exits 1 naming CHECK_STATES_UNSETTLED once its 30 s wait ends;
//   - withheld-row: the settler's lease of ACME-1 held as in test-handoff-unsettled, then one
//     transaction on the lease's own connection writes what a settle that withholds the event
//     writes there: it marks ACME-1 owed with check_states_owe, whose notification Postgres
//     delivers at the commit and so wakes the settler, sets event_seq 0 on the rows of k1 and k2
//     at H2 and on the row of check_state_sets at H2, and deletes ACME-1's due marks. While the
//     lease is held, no envelope comes within 3 s, the three rows still name no event, and ACME-1
//     owes no mark. With the lease let go, the settler's next pass finds ACME-1 by those rows
//     alone: k1 and k2 at H2 stored as before, each row of the three naming an event, ACME-1
//     owing no mark, one envelope of each of k1 and k2 at H2 and no other, set form included, the
//     row of check_state_sets naming the seq of one of the two, and the two serials the two after
//     ACME-1's serial before. A build that does not publish such a row fails it: k1 and k2 at H2
//     still name no event 30 s after the lease is let go;
//   - withheld-set: as withheld-row, but the transaction sets event_seq 0 on the row of
//     check_state_sets at H1 alone, the head #70 left, whose states keep the events that carried
//     them. With the lease let go: k1 and k2 at H1 stored as before, each naming the event it
//     named, ACME-1 owing no mark, and exactly one envelope in the window, the set form at H1 (no
//     check), carrying the checks k1 and k2, [70] and acme/app and the serial after ACME-1's
//     serial before, whose seq the set's row names. A build that does not publish such a row
//     fails it: the set at H1 still names no event 30 s after the lease is let go.
// An envelope, event_seq or serial assertion that fails does not stop its case: the case goes on
// through the retractions that leave the issue as the next case needs it, and its FAIL line names
// each such failure. So a build that withholds the event fails every case, on its first envelope
// assertion or, for withheld-row and withheld-set after the others, on rows that never name an
// event, and on no state an earlier case left.
//
// Each case prints `== <case>`, what it read, then `ok <case>` or `FAIL <case>: <why>`. Then the
// run checks every check.state_changed envelope of ACME-1 it read, the setup's heads included:
// their serials, in the order of their event ids, run 1, 2, 3 and on with no gap, the schema reads
// each payload, and each came in the window of a case: an envelope that came between two windows,
// where no case read the bus, is one no write of the run caused. It prints `ok envelopes` or
// `FAIL envelopes: <why>`, and a run that read no such envelope fails it, having nothing to count.
// A summary follows, and the exit status is 1
// when any case or that check failed. A step outside the cases that fails (the sign-in, the
// project, the fake GitHub's seed, the delivery intake's bind, the issue's seed) exits 2 naming
// it.
import { connect, StringCodec } from "nats";
// By path: the root package does not depend on @legion/contracts. The namespace import defers the
// schema lookup until a state payload arrives, so a base whose contracts lack the schema runs the
// cases and fails their assertions, rather than stopping at the import.
import * as issueContracts from "../../packages/contracts/src/dispatch-api-issues";
import {
  commandText,
  type DispatchRun,
  dispatchRunner,
  printed,
  runDatabase,
  type Stored,
} from "./check-states-publish-processes";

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
  "withheld-row",
  "withheld-set",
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
/** How soon `dispatch handoff-write --phase test` exits after it starts: a test handoff waits for
 *  no check state, so it answers within the 20 s the command waits on a write that answers nothing
 *  before it asks again under the write's key (DISPATCH_WRITE_RETRY.silenceMs in
 *  packages/envoy-client/src/dispatch-http.ts). */
const handoffAtOnceMs = 20_000;
/** How long withheld-row reads the bus while it holds the settler's lease over rows that name no
 *  event: a pass that finds the issue's lease held tries again a second later, so a hold that let
 *  a settle through would show its envelopes within this time. */
const heldQuietMs = 3_000;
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
/** The `before_merge` checks of ACME-1's Verification document, the set of each head, sorted. */
const headChecks = ["k1", "k2"] as const;
/** The actor of every check.state_changed event, kind/id: model.CheckStatesActor. */
const stateActor = "system/dispatch-check-states";

/** The run's own database, read and locked with psql, and this checkout's `dispatch` command run
 *  as the run's session (check-states-publish-processes.ts). */
const { checkStatesSerial, eventSeq, holdSettlerLease, owedMarks, sql, storedState } = runDatabase({
  issue,
  note,
  pollMs,
  url: databaseUrl,
});
const runDispatch = dispatchRunner({ session, token: agentToken, url: dispatchUrl });

type Json = Record<string, unknown>;

const codec = StringCodec();
const nats = await connect({ name: "check-states-publish", servers: natsUrl });

/** One event of ACME-1 as an envelope of the outbox carried it: where it came in the order the
 *  run read the bus, the event's id and seq in the issue's log, its type, actor and payload, and
 *  for a check.state_changed event why the contract's schema refused the payload, where it did. */
interface Seen {
  readonly actor: Json;
  readonly arrival: number;
  readonly id: number;
  readonly payload: Json;
  readonly refused?: string;
  readonly seq: number;
  readonly type: string;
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
      const read = {
        actor: (event.actor ?? {}) as Json,
        arrival: seen.length,
        id,
        payload: (event.payload ?? {}) as Json,
        seq: Number(event.seq),
        type,
      };
      if (type !== "check.state_changed") {
        seen.push(read);
        continue;
      }
      let refused: string | undefined;
      try {
        const parsed = issueContracts.CheckStateChangedEventPayloadSchema.safeParse(read.payload);
        if (!parsed.success) refused = parsed.error.message;
      } catch (error) {
        refused = error instanceof Error ? error.message : String(error);
      }
      seen.push({ ...read, refused });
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

/** Writes the test handoff with `dispatch handoff-write`, its body on stdin, and answers the run
 *  and how long it took, in milliseconds. */
async function writeTestHandoff(): Promise<{ run: DispatchRun; tookMs: number }> {
  const started = performance.now();
  const run = await runDispatch(handoffArgv, handoffBody);
  return { run, tookMs: performance.now() - started };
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
      `handoff ${id} stores check_states_serial ${stored === "" ? "nothing, having no row" : stored}, want null: a test handoff stores no serial`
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
  const roles = Array.isArray(p.roles) && p.roles.length > 0 ? ` from ${p.roles.join(", ")}` : "";
  const at = `at ${String(p.head).slice(0, 12)} of ${p.repo} ${JSON.stringify(p.pull_requests)}`;
  const state =
    p.check == null
      ? `the set form ${at}, checks ${JSON.stringify(p.checks)}`
      : `${p.check} ${at}: ${p.state}${p.reason ? ` for ${p.reason}` : ""}${roles}`;
  return `${state}, serial ${p.serial} (event ${event.id}, seq ${event.seq}, arrival ${event.arrival + 1})`;
}

/** Posts a comment on ACME-1 as the session, the sentinel, and answers its comment.created
 *  envelope, which ends the window of a write (storedWithEnvelope). A comment is in no table a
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

/** The ids of the check.state_changed envelopes some case's window held (statesBefore). The
 *  summary fails every other one: an envelope that came between two windows, where no case read
 *  the bus, is one no write of the run caused. */
const windowed = new Set<number>();

/** The check.state_changed envelopes of ACME-1 that came after the first `after` and before `end`,
 *  the envelope of a later event: the window of a write (the header says why). Each one is counted
 *  as read in a window (windowed). */
function statesBefore(after: number, end: Seen): Seen[] {
  const states = seen
    .slice(after, end.arrival)
    .filter((event) => event.type === "check.state_changed");
  for (const event of states) windowed.add(event.id);
  return states;
}

/** The end of a window, as a line the driver prints names it. */
function windowText(end: Seen): string {
  return `the ${end.type} envelope (event ${end.id}, arrival ${end.arrival + 1}) that ends the window`;
}

/** Fails the case, going on (failLater), where a check.state_changed envelope of ACME-1 came in the
 *  window from the first `after` to `end`. */
function checkNoStateEnvelope(after: number, end: Seen, what: string): void {
  const states = statesBefore(after, end);
  for (const event of states) note(`envelope: ${stateText(event)}`);
  if (states.length > 0) {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, up to ${windowText(end)}, want none: it changes no state`
    );
    return;
  }
  note(`no check.state_changed envelope of ${issue} came after ${what}, up to ${windowText(end)}`);
}

/** Fails the case, going on (failLater), unless `event`, the envelope of `check` at `head`, is the
 *  event that stored `stored`: the schema reads its payload, which carries the state stored and
 *  the head's set of checks; it names the settler's actor; and its seq in ACME-1's log, which the
 *  envelope carries too, is the row's event_seq. Answers that seq, or undefined where the log
 *  holds no event of its id. */
async function checkStateEvent(
  event: Seen,
  check: string,
  head: string,
  stored: Stored
): Promise<number | undefined> {
  const p = event.payload;
  const named = `the envelope of ${check} at ${head.slice(0, 12)} (event ${event.id})`;
  if (event.refused !== undefined) {
    failLater(`CheckStateChangedEventPayloadSchema refuses ${named}: ${event.refused}`);
  }
  const actor = `${event.actor.kind}/${event.actor.id}`;
  if (actor !== stateActor) failLater(`${named} names the actor ${actor}, want ${stateActor}`);
  const carried = `${p.state}/${p.reason}/${JSON.stringify(p.roles)}/${JSON.stringify(p.pull_requests)}/${p.repo}`;
  if (carried !== storedKey(stored)) {
    failLater(
      `${named} carries ${carried} (state/reason/roles/pull requests/repository), want ${storedKey(stored)}, the state stored`
    );
  }
  const checks = JSON.stringify(Array.isArray(p.checks) ? [...p.checks].sort() : p.checks);
  if (checks !== JSON.stringify(headChecks)) {
    failLater(`${named} carries the head's checks ${checks}, want ${JSON.stringify(headChecks)}`);
  }
  const seq = await eventSeq(event.id);
  if (seq === undefined) {
    failLater(`${named}: ${issue}'s log holds no event ${event.id}`);
    return undefined;
  }
  if (event.seq !== seq) {
    failLater(`${named} carries seq ${event.seq}, want ${seq}, its event's seq in ${issue}'s log`);
  }
  if (stored.event_seq !== seq) {
    failLater(
      `${check} at ${head.slice(0, 12)} is stored with event_seq ${stored.event_seq}, want ${seq}, the seq of ${named}`
    );
  }
  return seq;
}

/** Fails the case, going on (failLater), unless the window from the first `after` to `end` holds
 *  exactly one check.state_changed envelope of ACME-1, the one of `check` at `head` that stored
 *  `stored` (checkStateEvent). Answers its event's seq where that envelope came. */
async function checkOneEnvelope(
  after: number,
  end: Seen,
  check: string,
  head: string,
  stored: Stored,
  what: string
): Promise<number | undefined> {
  const states = statesBefore(after, end);
  for (const event of states) note(`envelope: ${stateText(event)}`);
  const own = states.filter(
    (event) => event.payload.check === check && event.payload.head === head
  );
  if (states.length === 1 && own.length === 1) {
    note(
      `one check.state_changed envelope of ${issue} came after ${what}, up to ${windowText(end)}`
    );
  } else {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, ${own.length} of them of ${check} at ${head.slice(0, 12)}, up to ${windowText(end)}, want exactly one, of ${check} at ${head.slice(0, 12)}, where ${storedText(check, head, stored)} is stored`
    );
  }
  return own.length === 1 ? checkStateEvent(own[0] as Seen, check, head, stored) : undefined;
}

/** Fails the case, going on (failLater), unless the window from the first `after` to `end` holds
 *  exactly one check.state_changed envelope of ACME-1 for each check of the head, k1 and k2 at
 *  `head`, each the one that stored its state of `stored` (checkStateEvent), and no other, and the
 *  row of check_state_sets at `head` names the seq of one of them: an event of a check carries the
 *  head's set, so a set that is new, or names no event, at a head where a check's event comes gets
 *  no set-form event of its own. Answers the envelopes the window holds. */
async function checkHeadEnvelopes(
  after: number,
  end: Seen,
  head: string,
  stored: readonly Stored[],
  what: string
): Promise<Seen[]> {
  const states = statesBefore(after, end);
  for (const event of states) note(`envelope: ${stateText(event)}`);
  const at = head.slice(0, 12);
  if (states.length !== headChecks.length) {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, up to ${windowText(end)}, want exactly ${headChecks.length}, one of each of ${headChecks.join(" and ")} at ${at}`
    );
  }
  const seqs: number[] = [];
  for (const [index, check] of headChecks.entries()) {
    const own = states.filter(
      (event) => event.payload.check === check && event.payload.head === head
    );
    if (own.length !== 1) {
      failLater(
        `${own.length} check.state_changed envelope(s) of ${check} at ${at} came after ${what}, up to ${windowText(end)}, want 1`
      );
      continue;
    }
    const seq = await checkStateEvent(own[0] as Seen, check, head, stored[index] as Stored);
    if (seq !== undefined) seqs.push(seq);
  }
  const setSeq = stored[0]?.set_event_seq;
  note(`the row of check_state_sets at ${at} names event_seq ${setSeq}`);
  if (setSeq == null || !seqs.includes(setSeq)) {
    failLater(
      `the row of check_state_sets at ${at} names event_seq ${setSeq}, want the seq of the event of ${headChecks.join(" or of ")} there${seqs.length > 0 ? ` (${seqs.join(" or ")})` : ""}`
    );
  }
  return states;
}

/** A stored state in the words a case prints. */
function storedText(check: string, head: string, stored: Stored | undefined): string {
  if (stored === undefined) return `${check} at ${head.slice(0, 12)}: nothing stored`;
  const roles = stored.roles.length > 0 ? ` from ${stored.roles.join(", ")}` : "";
  return `${check} at ${head.slice(0, 12)} of ${stored.repo} ${JSON.stringify(stored.pull_requests)}: ${stored.state}${stored.reason === "" ? "" : ` for ${stored.reason}`}${roles}, event_seq ${stored.event_seq} (the set's ${stored.set_event_seq})`;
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

/** Waits, bounded, until ACME-1 owes no mark and each check of `checks` at `head` is stored as
 *  `accepts` takes it, given the check's index in `checks`, and answers what is stored, in the
 *  order of `checks`. The marks are read first: the settle that deletes the last one stores its
 *  states in the same transaction, so a state read after it is the one that settle left. `want`
 *  says what `accepts` takes, in the error a wait that runs out throws. */
async function awaitStates(
  head: string,
  checks: readonly string[],
  accepts: (stored: Stored | undefined, index: number) => stored is Stored,
  want: string,
  what: string
): Promise<Stored[]> {
  const deadline = Date.now() + settleWaitMs;
  for (;;) {
    const owed = await owedMarks();
    const states: (Stored | undefined)[] = [];
    for (const check of checks) states.push(await storedState(check, head));
    const texts = checks.map((check, index) => storedText(check, head, states[index]));
    if (owed === 0 && states.every(accepts)) {
      for (const text of texts) note(`stored: ${text}`);
      note(`${issue} owes no check states mark`);
      return states;
    }
    if (Date.now() >= deadline) {
      const read = texts.map((text, index) => `${text} (${storedKey(states[index])})`).join(", ");
      throw new Error(
        `${settleWaitMs / 1_000} s after ${what}, ${read}, and ${issue} owes ${owed} check states mark(s), want ${want} and none owed`
      );
    }
    await Bun.sleep(pollMs);
  }
}

/** Waits, bounded, until ACME-1 owes no mark and `check` at `head` is stored as `want`, and
 *  answers what is stored (awaitStates). */
async function awaitStored(
  check: string,
  head: string,
  want: string,
  what: string
): Promise<Stored> {
  const accepts = (stored: Stored | undefined): stored is Stored =>
    stored !== undefined && storedKey(stored) === want;
  return (await awaitStates(head, [check], accepts, want, what))[0] as Stored;
}

/** `what`, a write, changed `check` at `head` to `want`: it is stored and ACME-1 owes no mark, and
 *  one envelope of it came in the window the sentinel ends (checkOneEnvelope). Answers the seq of
 *  its event where that envelope came. */
async function storedWithEnvelope(
  after: number,
  check: string,
  head: string,
  want: string,
  what: string
): Promise<number | undefined> {
  const stored = await awaitStored(check, head, want, what);
  return checkOneEnvelope(after, await sentinel(what), check, head, stored, what);
}

/** `what` brought the pull request to `head`, a head new to it: once ACME-1 owes no mark, k1 and
 *  k2 are stored there, with one envelope of each and the set's row naming one of them
 *  (checkHeadEnvelopes). */
async function headStoredWithEnvelopes(after: number, head: string, what: string): Promise<void> {
  const accepts = (stored: Stored | undefined): stored is Stored => stored !== undefined;
  const stored = await awaitStates(head, headChecks, accepts, "both stored", what);
  await checkHeadEnvelopes(after, await sentinel(what), head, stored, what);
}

/** The checks of a test handoff the session wrote after a result, whose settle it does not wait
 *  for: the run exited 0 within handoffAtOnceMs, ACME-1 holds exactly one new test handoff, and
 *  that handoff's check states serial is unset. A build whose test handoff waits for its issue's
 *  due marks exits 1 naming CHECK_STATES_UNSETTLED where they do not settle within its wait. */
async function checkTestHandoff(
  written: { run: DispatchRun; tookMs: number },
  before: readonly { id: string }[]
): Promise<void> {
  const { run, tookMs } = written;
  const took = `${Math.round(tookMs)} ms`;
  if (run.code !== 0) {
    throw new Error(
      `${commandText(handoffArgv)} exited ${run.code} after ${took}, want 0 at once: a test handoff waits for no check state: ${printed(run)}`
    );
  }
  note(`dispatch handoff-write --phase test exited 0 after ${took}: ${run.stdout.trim()}`);
  if (tookMs >= handoffAtOnceMs) {
    throw new Error(
      `${commandText(handoffArgv)} exited 0 after ${took}, want within ${handoffAtOnceMs / 1_000} s: a test handoff waits for no check state`
    );
  }
  await checkNoSerial((await newTestHandoff(before)).id);
}

let opened = false;
let pushed = false;

/** Opens #70 at H1 with the `opened` envelope, once a run, and waits for the states of k1 and k2
 *  stored there, with their envelopes (headStoredWithEnvelopes). */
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
  await headStoredWithEnvelopes(after, H1, "the opened envelope");
}

/** Pushes #70 from H1 to H2 with the `synchronize` envelope, once a run, after opening it, and
 *  waits for the states of k1 and k2 stored at H2, with their envelopes (headStoredWithEnvelopes):
 *  H1, the head it left, changes no state. */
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
  await headStoredWithEnvelopes(after, H2, "the synchronize envelope");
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

function note(line: string): void {
  console.log(`   ${line}`);
}

const results: { name: string; ok: boolean }[] = [];

/** The failures of the running case that let it go on: a check.state_changed envelope, a stored
 *  event_seq or a handoff's serial. The case's later steps leave the issue as the next case needs
 *  it whatever these found, so a build that withholds the event fails each case on them, not on
 *  what an earlier case left. */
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
  await storedWithEnvelope(after, "k1", H1, wanted("no", "fail", []), "the fail of k1 at H1");
  // The pass former-head records at H1 must count there alone, so this fail is retracted, and
  // k1 at H1 is stored no for no_result again.
  const retractAfter = seen.length;
  await retract(
    await resultIDs("k1", H1, "fail"),
    "the fail of k1 at H1",
    "The proof's open-head case leaves k1 at H1 with no result."
  );
  await storedWithEnvelope(retractAfter, "k1", H1, wanted("no", "no_result", []), "the retraction");
});

await runCase("former-head", async () => {
  await ensurePushed();
  const after = seen.length;
  await recordResult("k1", "pass", H1);
  await storedWithEnvelope(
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
  const first = await storedWithEnvelope(after, "k2", H2, yes, "the first pass of k2 at H2");
  // The same pass again changes no state: once its mark is settled the state stays as stored, and
  // the row still names the first pass's event.
  const again = seen.length;
  await recordResult("k2", "pass", H2);
  const what = "the same pass of k2 at H2 again";
  const stored = await awaitStored("k2", H2, yes, what);
  checkNoStateEnvelope(again, await sentinel(what), what);
  if (first !== undefined && stored.event_seq !== first) {
    failLater(
      `k2 at H2 is stored with event_seq ${stored.event_seq} after ${what}, want ${first}, the seq of the first pass's event`
    );
  }
  // The fail test-handoff records at H2 must count there alone, so the two passes are retracted,
  // and k2 at H2 is stored no for no_result again.
  const retractAfter = seen.length;
  await retract(
    await resultIDs("k2", H2, "pass"),
    "a pass of k2 at H2",
    "The proof's no-change case leaves k2 at H2 with no result."
  );
  await storedWithEnvelope(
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
  await checkTestHandoff(await writeTestHandoff(), before);
  await storedWithEnvelope(
    after,
    "k2",
    H2,
    wanted("no", "fail", []),
    "the fail of k2 at H2 and the test handoff"
  );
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
    await checkTestHandoff(await writeTestHandoff(), before);
    const held = await storedState("k1", H2);
    const owed = await owedMarks();
    note(
      `once the test handoff was recorded, the lease still held: ${storedText("k1", H2, held)}; ${issue} owes ${owed} check states mark(s)`
    );
    if (storedKey(held) !== storedKey(prior) || owed === 0) {
      throw new Error(
        `once the test handoff was recorded, with the settler's lease still held, k1 at H2 is stored as ${storedKey(held)} and ${issue} owes ${owed} mark(s), want ${storedKey(prior)} as before the pass and the pass's mark owed: the handoff shows nothing of a state it did not wait for`
      );
    }
    note(
      `${issue} holds the test handoff while k1 at H2 is stored as before the pass and its mark is owed`
    );
  } finally {
    await lease.release();
  }
  await storedWithEnvelope(
    after,
    "k1",
    H2,
    wanted("yes", "", ["tester"]),
    "the pass of k1 at H2, once the lease was let go"
  );
});

await runCase("withheld-row", async () => {
  await ensurePushed();
  // What a settle that withholds the event writes under the lease: the mark of the write it
  // settles, whose notification Postgres delivers at the commit and wakes the settler, the states
  // at H2 as it computed them naming no event, and the deletion of the marks it read.
  const withholdingSettle = [
    "begin;",
    `select check_states_owe('${issue}');`,
    `update check_states set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H2}' and check_block_id in ('k1', 'k2');`,
    `update check_state_sets set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H2}';`,
    `delete from check_states_owed where issue_key = '${issue}' and due_at <= now();`,
    "commit;",
  ].join("\n");
  const what = "the settler's lease let go over the rows at H2 that name no event";
  const prior: Stored[] = [];
  let serial = 0;
  let after = 0;
  const lease = await holdSettlerLease();
  try {
    // Read under the lease, so no settle moves them before the transaction.
    for (const check of headChecks) {
      const row = await storedState(check, H2);
      if (row === undefined) throw new Error(`nothing is stored of ${check} at H2 to withhold`);
      prior.push(row);
    }
    serial = await checkStatesSerial();
    note(
      `stored before, the lease held: ${headChecks.map((check, index) => storedText(check, H2, prior[index])).join("; ")}; ${issue}'s check states serial ${serial}`
    );
    after = seen.length;
    await lease.run(withholdingSettle);
    note(
      `ran in one transaction on the lease's session: check_states_owe('${issue}'), event_seq 0 on k1 and k2 at H2 and on the set at H2, ${issue}'s due marks deleted`
    );
    await Bun.sleep(heldQuietMs);
    const held: (Stored | undefined)[] = [];
    for (const check of headChecks) held.push(await storedState(check, H2));
    const owed = await owedMarks();
    const texts = headChecks.map((check, index) => storedText(check, H2, held[index])).join("; ");
    note(
      `${heldQuietMs / 1_000} s on, the lease still held: ${texts}; ${issue} owes ${owed} check states mark(s)`
    );
    const early = seen.slice(after).filter((event) => event.type === "check.state_changed");
    for (const event of early) note(`envelope: ${stateText(event)}`);
    if (early.length > 0) {
      failLater(
        `${early.length} check.state_changed envelope(s) of ${issue} came while the settler's lease was held, want none`
      );
    }
    const named = held.some(
      (stored) => stored === undefined || stored.event_seq !== 0 || stored.set_event_seq !== 0
    );
    if (named || owed !== 0) {
      throw new Error(
        `${heldQuietMs / 1_000} s after the transaction, the lease still held, ${texts}, and ${issue} owes ${owed} mark(s), want the rows of k1, k2 and the set at H2 naming event_seq 0 and none owed: else nothing after shows such rows published by their own pass`
      );
    }
  } finally {
    await lease.release();
  }
  const published = (stored: Stored | undefined, index: number): stored is Stored =>
    stored !== undefined &&
    storedKey(stored) === storedKey(prior[index]) &&
    stored.event_seq !== 0 &&
    (stored.set_event_seq ?? 0) !== 0;
  const stored = await awaitStates(
    H2,
    headChecks,
    published,
    `${prior.map(storedKey).join(" and ")} as before, each naming an event at a set that names one`,
    what
  );
  const states = await checkHeadEnvelopes(after, await sentinel(what), H2, stored, what);
  const serials = states.map((event) => Number(event.payload.serial)).sort((a, b) => a - b);
  if (JSON.stringify(serials) !== JSON.stringify([serial + 1, serial + 2])) {
    failLater(
      `the envelopes after ${what} carry the serials [${serials.join(", ")}], want ${serial + 1} and ${serial + 2}, the two after ${issue}'s serial ${serial} before`
    );
  }
});

await runCase("withheld-set", async () => {
  await ensurePushed();
  // What a settle that withholds the event writes where only a head's set moved: H1, the head #70
  // left, keeps its states and the events that carried them, and its set names no event.
  const withholdingSettle = [
    "begin;",
    `select check_states_owe('${issue}');`,
    `update check_state_sets set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H1}';`,
    `delete from check_states_owed where issue_key = '${issue}' and due_at <= now();`,
    "commit;",
  ].join("\n");
  const what = "the settler's lease let go over the set at H1 that names no event";
  const prior: Stored[] = [];
  let serial = 0;
  let after = 0;
  const lease = await holdSettlerLease();
  try {
    for (const check of headChecks) {
      const row = await storedState(check, H1);
      if (row === undefined) {
        throw new Error(
          `nothing is stored of ${check} at H1, the head #70 left, to withhold its set`
        );
      }
      prior.push(row);
    }
    serial = await checkStatesSerial();
    note(
      `stored before, the lease held: ${headChecks.map((check, index) => storedText(check, H1, prior[index])).join("; ")}; the set at H1 names event_seq ${prior[0]?.set_event_seq}; ${issue}'s check states serial ${serial}`
    );
    after = seen.length;
    await lease.run(withholdingSettle);
    note(
      `ran in one transaction on the lease's session: check_states_owe('${issue}'), event_seq 0 on the set at H1, ${issue}'s due marks deleted`
    );
  } finally {
    await lease.release();
  }
  const kept = (stored: Stored | undefined, index: number): stored is Stored =>
    stored !== undefined &&
    storedKey(stored) === storedKey(prior[index]) &&
    stored.event_seq === prior[index]?.event_seq &&
    (stored.set_event_seq ?? 0) !== 0;
  const stored = await awaitStates(
    H1,
    headChecks,
    kept,
    `${prior.map(storedKey).join(" and ")} as before, each naming the event it named, at a set that names an event`,
    what
  );
  const end = await sentinel(what);
  const states = statesBefore(after, end);
  for (const event of states) note(`envelope: ${stateText(event)}`);
  const sets = states.filter((event) => event.payload.check == null && event.payload.head === H1);
  if (states.length !== 1 || sets.length !== 1) {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, ${sets.length} of them the set form at H1, up to ${windowText(end)}, want exactly one, the set form at H1`
    );
    return;
  }
  const event = sets[0] as Seen;
  const p = event.payload;
  const named = `the set form at H1 (event ${event.id})`;
  if (event.refused !== undefined) {
    failLater(`CheckStateChangedEventPayloadSchema refuses ${named}: ${event.refused}`);
  }
  const actor = `${event.actor.kind}/${event.actor.id}`;
  if (actor !== stateActor) failLater(`${named} names the actor ${actor}, want ${stateActor}`);
  const checks = JSON.stringify(Array.isArray(p.checks) ? [...p.checks].sort() : p.checks);
  const carried = `${checks}/${JSON.stringify(p.pull_requests)}/${p.repo}`;
  const want = `${JSON.stringify(headChecks)}/[${pullRequest}]/${repo}`;
  if (carried !== want) {
    failLater(`${named} carries ${carried} (checks/pull requests/repository), want ${want}`);
  }
  if (Number(p.serial) !== serial + 1) {
    failLater(
      `${named} carries the serial ${p.serial}, want ${serial + 1}, the one after ${issue}'s serial ${serial} before`
    );
  }
  const seq = await eventSeq(event.id);
  if (seq === undefined) {
    failLater(`${named}: ${issue}'s log holds no event ${event.id}`);
  } else if (stored[0]?.set_event_seq !== seq) {
    failLater(
      `the set at H1 names event_seq ${stored[0]?.set_event_seq}, want ${seq}, the seq of ${named}`
    );
  }
});

// --- summary -------------------------------------------------------------------------------------

const states = seen
  .filter((event) => event.type === "check.state_changed")
  .sort((a, b) => a.id - b.id);
for (const event of states) note(`envelope: ${stateText(event)}`);
const serials = states.map((event) => event.payload.serial);
const envelopeFailures = states
  .filter((event) => event.refused !== undefined)
  .map(
    (event) => `CheckStateChangedEventPayloadSchema refuses event ${event.id}: ${event.refused}`
  );
if (states.length === 0) {
  envelopeFailures.push(
    `the run read no check.state_changed envelope of ${issue}, so it has no serial to count`
  );
} else if (serials.some((serial, index) => serial !== index + 1)) {
  envelopeFailures.push(
    `the serials of ${issue}'s ${states.length} check.state_changed envelopes, in the order of their event ids, run ${serials.join(", ")}, want 1 to ${states.length} with no gap`
  );
}
const outside = states.filter((event) => !windowed.has(event.id));
if (outside.length > 0) {
  envelopeFailures.push(
    `${outside.length} check.state_changed envelope(s) of ${issue} came outside every case's window, where no write of the run caused one: ${outside.map(stateText).join("; ")}`
  );
}
console.log(
  envelopeFailures.length === 0
    ? `ok envelopes (${states.length}, serials 1 to ${states.length})`
    : `FAIL envelopes: ${envelopeFailures.join("; ")}`
);
const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  `summary: ${results.length - failed.length} ok, ${failed.length} FAIL${failed.length === 0 ? "" : ` (${failed.join(", ")})`}; ${seen.length} events of ${issue} read, ${states.length} of them check.state_changed, ${copies} copies of one already read`
);
subscription.unsubscribe();
await nats.close();
process.exit(failed.length === 0 && envelopeFailures.length === 0 ? 0 : 1);
