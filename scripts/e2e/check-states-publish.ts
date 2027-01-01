import { pullRequestIdOf } from "@legion/dispatch-e2e/fake-github-ids";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";
import { CheckStateChangedEventPayloadSchema } from "../../packages/contracts/src/dispatch-api-issues";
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

const caseNames = [
  "open-head",
  "former-head",
  "new-result",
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

const settleWaitMs = 30_000;
const envelopeWaitMs = 30_000;
const handoffAtOnceMs = 20_000;
const heldQuietMs = 3_000;
const intakeBindWaitMs = 60_000;
const pollMs = 100;

const person = "alice";
const session = "check-states-publish-e2e";
const project = "ACME";
const issue = "ACME-1";
const repo = "acme/app";
const installationID = 512;
const repositoryID = 512_001;
const pullRequest = 70;
const pullRequestID = pullRequestIdOf(repositoryID, pullRequest);
const H1 = "a1".repeat(20);
const H2 = "a2".repeat(20);
const mainHead = "a0".repeat(20);
const headChecks = ["k1", "k2"] as const;
const stateActor = "system/dispatch-check-states";

const { checkStatesSerial, eventSeq, holdSettlerLease, owedMarks, sql, storedState } = runDatabase({
  issue,
  note,
  pollMs,
  url: databaseUrl,
});
const runDispatch = dispatchRunner({ session, token: agentToken, url: dispatchUrl });

type Json = Record<string, unknown>;

const nats = await connect({ name: "check-states-publish", servers: natsUrl });

interface Seen {
  readonly actor: Json;
  readonly arrival: number;
  readonly id: number;
  readonly payload: Json;
  readonly refused?: string;
  readonly seq: number;
  readonly type: string;
}

const seen: Seen[] = [];
const seenIDs = new Set<number>();
let copies = 0;
const subscription = nats.subscribe(`notifications.dispatch.issue.${issue}.>`);
void (async () => {
  for await (const message of subscription) {
    try {
      const envelope = message.json<Json>();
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
      const parsed = CheckStateChangedEventPayloadSchema.safeParse(read.payload);
      seen.push({ ...read, refused: parsed.success ? undefined : parsed.error.message });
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

function asPerson(method: string, path: string, body?: Json): Promise<unknown> {
  return call(method, path, { Cookie: personCookie, Origin: origin }, body);
}

function issuePath(rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(issue)}${rest}`;
}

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

const handoffBody = `${JSON.stringify({ summary: "The check states publish proof's test handoff." })}\n`;
const handoffArgv = ["handoff-write", "--issue", issue, "--phase", "test", "--body-file", "-"];

async function writeTestHandoff(): Promise<{ run: DispatchRun; tookMs: number }> {
  const started = performance.now();
  const run = await runDispatch(handoffArgv, handoffBody);
  return { run, tookMs: performance.now() - started };
}

async function testHandoffs(): Promise<{ id: string; version: number }[]> {
  const page = (await asSession(
    "GET",
    `/api/v2/issues/${encodeURIComponent(issue)}/handoffs?phase=test&limit=200`
  )) as { items: { id: string; version: number }[] | null };
  return page.items ?? [];
}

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

async function checkNoSerial(id: string): Promise<void> {
  const stored = await sql(
    `select coalesce(check_states_serial::text, 'null') from handoffs where id = '${id}'`
  );
  const read = (await asSession("GET", `/api/v2/handoffs/${encodeURIComponent(id)}`)) as Json;
  const carried = Object.hasOwn(read, "check_states_serial")
    ? `carries check_states_serial ${JSON.stringify(read.check_states_serial)}`
    : "";
  note(
    `handoff ${id}: stored check_states_serial ${stored === "" ? "(no row)" : stored}; GET /api/v2/handoffs/${id} ${carried === "" ? "has no check_states_serial member" : carried}`
  );
  if (stored !== "null") {
    failLater(
      `handoff ${id} stores check_states_serial ${stored === "" ? "nothing, having no row" : stored}, want null: a test handoff stores no serial`
    );
  }
  if (carried !== "") {
    failLater(`GET /api/v2/handoffs/${id} ${carried}, want no such member`);
  }
}

async function publishPullRequest(
  fields: Record<string, string>
): Promise<{ subject: string; eventID: string }> {
  const [owner, name] = repo.split("/");
  const subject = `notifications.github.${owner}.${name}.pr.${pullRequest}`;
  const payload = {
    base_ref: "main",
    base_sha: mainHead,
    body: `Proves ${issue}.`,
    head_ref: `legion/${issue}`,
    head_repo: repo,
    kind: "pr",
    merged: "false",
    number: String(pullRequest),
    pull_repository_id: String(repositoryID),
    pull_request_id: String(pullRequestID),
    repo,
    state: "open",
    title: `${issue} the check states proof's pull request`,
    url: `https://github.com/${repo}/pull/${pullRequest}`,
    ...fields,
  };
  const eventID = `check-states-publish-pr-${pullRequest}-${fields.action}-${String(fields.head_sha).slice(0, 7)}`;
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
  return { subject, eventID };
}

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

const windowed = new Set<number>();

function statesBefore(after: number, end: Seen): Seen[] {
  const states = seen
    .slice(after, end.arrival)
    .filter((event) => event.type === "check.state_changed");
  for (const event of states) windowed.add(event.id);
  return states;
}

function windowText(end: Seen): string {
  return `the ${end.type} envelope (event ${end.id}, arrival ${end.arrival + 1}) that ends the window`;
}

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

async function checkEnvelopes(
  after: number,
  end: Seen,
  head: string,
  checks: readonly string[],
  stored: readonly Stored[],
  what: string
): Promise<{ states: Seen[]; seqs: (number | undefined)[] }> {
  const states = statesBefore(after, end);
  for (const event of states) note(`envelope: ${stateText(event)}`);
  const at = head.slice(0, 12);
  const each = `one of each of ${checks.join(" and ")} at ${at}`;
  if (states.length === checks.length) {
    note(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, up to ${windowText(end)}, ${each}`
    );
  } else {
    failLater(
      `${states.length} check.state_changed envelope(s) of ${issue} came after ${what}, up to ${windowText(end)}, want exactly ${checks.length}, ${each}`
    );
  }
  const seqs: (number | undefined)[] = [];
  for (const [index, check] of checks.entries()) {
    const own = states.filter(
      (event) => event.payload.check === check && event.payload.head === head
    );
    if (own.length !== 1) {
      failLater(
        `${own.length} check.state_changed envelope(s) of ${check} at ${at} came after ${what}, up to ${windowText(end)}, want 1, where ${storedText(check, head, stored[index])} is stored`
      );
      seqs.push(undefined);
      continue;
    }
    seqs.push(await checkStateEvent(own[0] as Seen, check, head, stored[index] as Stored));
  }
  return { states, seqs };
}

async function checkHeadEnvelopes(
  after: number,
  end: Seen,
  head: string,
  stored: readonly Stored[],
  what: string
): Promise<Seen[]> {
  const { states, seqs } = await checkEnvelopes(after, end, head, headChecks, stored, what);
  const at = head.slice(0, 12);
  const found = seqs.filter((seq): seq is number => seq !== undefined);
  const setSeq = stored[0]?.set_event_seq;
  note(`the row of check_state_sets at ${at} names event_seq ${setSeq}`);
  if (setSeq == null || !found.includes(setSeq)) {
    failLater(
      `the row of check_state_sets at ${at} names event_seq ${setSeq}, want the seq of the event of ${headChecks.join(" or of ")} there${found.length > 0 ? ` (${found.join(" or ")})` : ""}`
    );
  }
  return states;
}

function storedText(check: string, head: string, stored: Stored | undefined): string {
  if (stored === undefined) return `${check} at ${head.slice(0, 12)}: nothing stored`;
  const roles = stored.roles.length > 0 ? ` from ${stored.roles.join(", ")}` : "";
  return `${check} at ${head.slice(0, 12)} of ${stored.repo} ${JSON.stringify(stored.pull_requests)}: ${stored.state}${stored.reason === "" ? "" : ` for ${stored.reason}`}${roles}, event_seq ${stored.event_seq} (the set's ${stored.set_event_seq})`;
}

function storedKey(stored: Stored | undefined): string {
  if (stored === undefined) return "nothing";
  return `${stored.state}/${stored.reason}/${JSON.stringify(stored.roles)}/${JSON.stringify(stored.pull_requests)}/${stored.repo}`;
}

function wanted(state: string, reason: string, roles: readonly string[]): string {
  return `${state}/${reason}/${JSON.stringify(roles)}/[${pullRequest}]/${repo}`;
}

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

async function storedWithEnvelope(
  after: number,
  check: string,
  head: string,
  want: string,
  what: string
): Promise<number | undefined> {
  const stored = await awaitStored(check, head, want, what);
  const end = await sentinel(what);
  return (await checkEnvelopes(after, end, head, [check], [stored], what)).seqs[0];
}

async function headStoredWithEnvelopes(
  after: number,
  head: string,
  what: string,
  delivery: string
): Promise<void> {
  const deadline = Date.now() + settleWaitMs;
  for (;;) {
    const stored = await sql(
      `select number, pull_repository_id, pull_request_id, coalesce(issue_key, 'nobody')
       from pull_request_heads where repo = '${repo}' and number = ${pullRequest} and head_sha = '${head}'
         and exists (select from applied_deliveries where delivery_id = '${delivery}' and effect = 'pull_request_head')`
    );
    if (stored !== "") {
      note(`${what} stored ${stored} at ${head}`);
      const [number, repository, pull, credited] = stored.split("|");
      const identity = `${number}|${repository}|${pull}`;
      if (identity !== "70|512001|251956677") {
        throw new Error(
          `${what} stored ${identity} for ${repo}#70 at ${head}, want 70|512001|251956677 (number, repository ID, pull ID)`
        );
      }
      if (credited !== issue) throw new Error(`${what} credits ${credited}, want ${issue}`);
      break;
    }
    if (Date.now() >= deadline) throw new Error(`${what} did not write the head row at ${head}`);
    await Bun.sleep(pollMs);
  }
  const accepts = (stored: Stored | undefined): stored is Stored => stored !== undefined;
  const stored = await awaitStates(head, headChecks, accepts, "both stored", what);
  await checkHeadEnvelopes(after, await sentinel(what), head, stored, what);
}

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

async function ensureOpened(): Promise<void> {
  if (opened) return;
  opened = true;
  const after = seen.length;
  const { subject, eventID } = await publishPullRequest({
    action: "opened",
    head_sha: H1,
    updated_at: new Date(Date.now() - 120_000).toISOString(),
  });
  note(`published #${pullRequest}'s opened envelope at H1 ${H1.slice(0, 12)} on ${subject}`);
  await headStoredWithEnvelopes(after, H1, "the opened envelope", eventID);
}

async function ensurePushed(): Promise<void> {
  await ensureOpened();
  if (pushed) return;
  pushed = true;
  const after = seen.length;
  const { subject, eventID } = await publishPullRequest({
    action: "synchronize",
    before: H1,
    head_sha: H2,
    updated_at: new Date(Date.now() - 60_000).toISOString(),
  });
  note(
    `published #${pullRequest}'s synchronize envelope from H1 ${H1.slice(0, 12)} to H2 ${H2.slice(0, 12)} on ${subject}`
  );
  await headStoredWithEnvelopes(after, H2, "the synchronize envelope", eventID);
}

async function resultIDs(check: string, commit: string, verdict: string): Promise<string[]> {
  const path = `/api/v2/issues/${encodeURIComponent(issue)}/checks?limit=200`;
  const body = (await asSession("GET", path)) as {
    items: {
      block_id: string;
      results?: {
        id: string;
        commit_sha: string;
        verdict: string;
        created_at: string;
        retracted?: unknown;
      }[];
    }[];
  };
  const found = (body.items.find((block) => block.block_id === check)?.results ?? [])
    .filter(
      (result) =>
        result.commit_sha === commit && result.verdict === verdict && result.retracted == null
    )
    .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at))
    .map((result) => result.id);
  if (found.length === 0) {
    throw new Error(`${issue} holds no unretracted ${verdict} of ${check} at ${commit}`);
  }
  return found;
}

async function retract(ids: readonly string[], what: string, reason: string): Promise<void> {
  for (const id of ids) {
    await asSession("PUT", `/api/v2/results/${encodeURIComponent(id)}/state`, {
      reason,
      state: "retracted",
    });
    note(`retracted ${what} (${id})`);
  }
}

function note(line: string): void {
  console.log(`   ${line}`);
}

const results: { name: string; ok: boolean }[] = [];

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

{
  const seeded = await fetch(new URL("/__fixture/repos", githubUrl), {
    body: JSON.stringify({
      [repo]: {
        actions: "read",
        branch_commits: { main: [mainHead] },
        commits: [H1, H2, mainHead],
        contents: "read",
        database_id: repositoryID,
        default_branch: "main",
        installation_id: installationID,
        pull_requests: "read",
        pulls: {},
      },
    }),
    headers: { "Content-Type": "application/json" },
    method: "PUT",
  }).catch((error: unknown) => setupFailed("fake GitHub seed", error));
  if (!seeded.ok) setupFailed("fake GitHub seed", `${seeded.status} ${await seeded.text()}`);
}

await asPerson("POST", "/api/v2/projects", { key: project, name: "Check states" }).catch(
  (error: unknown) => setupFailed(`project ${project}`, error)
);
await asPerson("PATCH", `/api/v2/projects/${project}`, { default_repository: repo }).catch(
  (error: unknown) => setupFailed(`default repository ${repo} of ${project}`, error)
);
const recordedRepository = await sql(
  `select repository_id from project_repository_ids where project = '${project}' and repo = '${repo}'`
);
if (recordedRepository !== "512001") {
  setupFailed("the default repository's identity", `stored ${recordedRepository}, want 512001`);
}
note(`the project holds ${repo} by repository ID ${recordedRepository}`);

{
  const manager = await jetstreamManager(nats);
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

await runCase("open-head", async () => {
  await ensureOpened();
  const after = seen.length;
  await recordResult("k1", "fail", H1);
  await storedWithEnvelope(after, "k1", H1, wanted("no", "fail", []), "the fail of k1 at H1");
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

await runCase("new-result", async () => {
  await ensurePushed();
  const yes = wanted("yes", "", ["tester"]);
  const after = seen.length;
  await recordResult("k2", "pass", H2);
  const first = await storedWithEnvelope(after, "k2", H2, yes, "the first pass of k2 at H2");
  const again = seen.length;
  await recordResult("k2", "pass", H2);
  const what = "a second pass of k2 at H2, whose result is a new reference";
  const second = await storedWithEnvelope(again, "k2", H2, yes, what);
  if (first !== undefined && second !== undefined && second <= first) {
    failLater(
      `k2 at H2 is stored with event_seq ${second} after ${what}, want one after ${first}, the seq of the first pass's event`
    );
  }
  const retractAfter = seen.length;
  await retract(
    await resultIDs("k2", H2, "pass"),
    "a pass of k2 at H2",
    "The proof's new-result case leaves k2 at H2 with no result."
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

async function withholdUnderLease(
  head: string,
  label: string,
  rows: readonly string[],
  done: string,
  withheld: (stored: Stored, before: Stored) => boolean
): Promise<{ prior: Stored[]; serial: number; after: number }> {
  const transaction = [
    "begin;",
    `select check_states_owe('${issue}');`,
    ...rows,
    `delete from check_states_owed where issue_key = '${issue}' and due_at <= now();`,
    "commit;",
  ].join("\n");
  const lease = await holdSettlerLease();
  try {
    const prior: Stored[] = [];
    for (const check of headChecks) {
      const row = await storedState(check, head);
      if (row === undefined)
        throw new Error(`nothing is stored of ${check} at ${label} to withhold`);
      prior.push(row);
    }
    const serial = await checkStatesSerial();
    note(
      `stored before, the lease held: ${headChecks.map((check, index) => storedText(check, head, prior[index])).join("; ")}; ${issue}'s check states serial ${serial}`
    );
    const after = seen.length;
    await lease.run(transaction);
    note(
      `ran in one transaction on the lease's session: check_states_owe('${issue}'), ${done}, ${issue}'s due marks deleted`
    );
    await Bun.sleep(heldQuietMs);
    const held: (Stored | undefined)[] = [];
    for (const check of headChecks) held.push(await storedState(check, head));
    const owed = await owedMarks();
    const texts = headChecks.map((check, index) => storedText(check, head, held[index])).join("; ");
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
    const moved = held.some(
      (stored, index) => stored === undefined || !withheld(stored, prior[index] as Stored)
    );
    if (moved || owed !== 0) {
      throw new Error(
        `${heldQuietMs / 1_000} s after the transaction, the lease still held, ${texts}, and ${issue} owes ${owed} mark(s), want ${done} as the transaction left them and none owed: else nothing after shows such rows published by their own pass`
      );
    }
    return { prior, serial, after };
  } finally {
    await lease.release();
  }
}

await runCase("withheld-row", async () => {
  await ensurePushed();
  const what = "the settler's lease let go over the rows at H2 that name no event";
  const { prior, serial, after } = await withholdUnderLease(
    H2,
    "H2",
    [
      `update check_states set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H2}' and check_block_id in ('k1', 'k2');`,
      `update check_state_sets set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H2}';`,
    ],
    "event_seq 0 on k1 and k2 at H2 and on the set at H2",
    (stored) => stored.event_seq === 0 && stored.set_event_seq === 0
  );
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
  const what = "the settler's lease let go over the set at H1 that names no event";
  const { prior, serial, after } = await withholdUnderLease(
    H1,
    "H1, the head #70 left,",
    [
      `update check_state_sets set event_seq = 0 where issue_key = '${issue}' and head_sha = '${H1}';`,
    ],
    "event_seq 0 on the set at H1",
    (stored, before) => stored.set_event_seq === 0 && stored.event_seq === before.event_seq
  );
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
