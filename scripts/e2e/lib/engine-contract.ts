import { deepStrictEqual } from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { connect } from "nats";
import {
  type DispatchEvent,
  type EngineEventType,
  engineEventProblems,
  transportedEvent,
} from "./engine-events";
import { subjectMessages } from "./nats-stream";

type Json = Record<string, unknown>;

interface Answer {
  status: number;
  body: Json;
}

interface IssueFacts {
  key: string;
  run_epoch: number;
  mode: string;
  mode_epoch: number;
}

const [dispatchUrl, natsUrl] = process.argv.slice(2);
const agentToken = process.env.ENGINE_CONTRACT_AGENT_TOKEN ?? "";
if (dispatchUrl === undefined || natsUrl === undefined || agentToken === "") {
  process.stderr.write(
    "usage: ENGINE_CONTRACT_AGENT_TOKEN=<token> bun engine-contract.ts <dispatch-url> <nats-url>\n"
  );
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

const stream = "ENVOY_NOTIFICATIONS";
const project = "ENG";
const repo = "acme/app";
const person = "alice";
const architect = "engine-contract-architect";
const stranger = "engine-contract-stranger";
const daemonSession = `legion-daemon:${project}`;
const publishWaitMs = 30_000;
const pollMs = 100;

const nats = await connect({ name: "engine-contract", servers: natsUrl });
const decoder = new TextDecoder();

function note(line: string): void {
  console.log(`   ${line}`);
}

function setupFailed(step: string, error: unknown): never {
  process.stderr.write(`setup ${step} failed: ${error instanceof Error ? error.message : error}\n`);
  process.exit(2);
}

async function send(
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<Answer> {
  const response = await fetch(new URL(path, dispatchUrl), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
    method,
  });
  const text = await response.text();
  return { status: response.status, body: text === "" ? {} : (JSON.parse(text) as Json) };
}

async function call(
  method: string,
  path: string,
  headers: Record<string, string>,
  body?: Json
): Promise<Json> {
  const answer = await send(method, path, headers, body);
  if (answer.status < 200 || answer.status > 299) {
    throw new Error(`${method} ${path}: ${answer.status} ${JSON.stringify(answer.body)}`);
  }
  return answer.body;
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

function asPerson(method: string, path: string, body?: Json): Promise<Json> {
  return call(method, path, { Cookie: personCookie, Origin: origin }, body);
}

function asSession(session: string, method: string, path: string, body: Json): Promise<Json> {
  return call(
    method,
    path,
    { Authorization: `Bearer ${agentToken}` },
    { ...body, actor: { kind: "session", id: session } }
  );
}

function decisionRequest(session: string, key: string, body: Json): RequestInit {
  return {
    body: JSON.stringify({ ...body, actor: { kind: "session", id: session } }),
    headers: {
      Authorization: `Bearer ${agentToken}`,
      "Content-Type": "application/json",
      "Idempotency-Key": key,
    },
    method: "POST",
  };
}

function decisionPath(issue: string): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}/work-record/decisions`;
}

async function decide(issue: string, session: string, key: string, body: Json): Promise<Answer> {
  const response = await fetch(
    new URL(decisionPath(issue), dispatchUrl),
    decisionRequest(session, key, body)
  );
  const text = await response.text();
  return { status: response.status, body: text === "" ? {} : (JSON.parse(text) as Json) };
}

async function decideWithoutAnswer(
  issue: string,
  session: string,
  key: string,
  body: Json
): Promise<string> {
  try {
    const response = await fetch(
      new URL(decisionPath(issue), dispatchUrl),
      decisionRequest(session, key, body)
    );
    return `Dispatch answered HTTP ${response.status}: ${await response.text()}`;
  } catch (error) {
    note(`the connection closed with no answer: ${error instanceof Error ? error.message : error}`);
    return "";
  }
}

async function issueFacts(issue: string): Promise<IssueFacts> {
  const read = await asPerson(
    "GET",
    `/api/v2/issues/${encodeURIComponent(issue)}?exclude=artifacts`
  );
  return {
    key: String(read.key),
    run_epoch: Number(read.run_epoch),
    mode: String(read.mode),
    mode_epoch: Number(read.mode_epoch),
  };
}

async function recordRevision(issue: string): Promise<number> {
  const record = await asPerson("GET", `/api/v2/issues/${encodeURIComponent(issue)}/work-record`);
  return Number(record.record_revision);
}

async function decisionIDs(issue: string): Promise<string[]> {
  const record = await asPerson("GET", `/api/v2/issues/${encodeURIComponent(issue)}/work-record`);
  return (record.decisions as { decision_id: string }[]).map((decision) => decision.decision_id);
}

function sessionRequest(issue: IssueFacts, revision: number, actionId: string): Json {
  return {
    run_epoch: issue.run_epoch,
    mode_epoch: issue.mode_epoch,
    expected_record_revision: revision,
    obligation_ids: [],
    actions: [
      {
        action_id: actionId,
        kind: "session_request",
        task_id: "t1",
        role: "implementer",
        model: null,
        work_label: "Implement the change",
        agent_key: null,
        brief: "Implement the change the issue's spec names and open its pull request.",
        checkout: { repo, ref: "main", commit: null, base: null },
        inputs: [],
      },
    ],
  };
}

function verifiedClose(issue: IssueFacts, revision: number, actionId: string): Json {
  return {
    run_epoch: issue.run_epoch,
    mode_epoch: issue.mode_epoch,
    expected_record_revision: revision,
    obligation_ids: [],
    actions: [{ action_id: actionId, kind: "close", result: "verified" }],
  };
}

function subjectOf(issue: string, type: string): string {
  return `notifications.dispatch.issue.${project}.${issue}.${type}`;
}

async function issueEvents(issue: string, type: string): Promise<DispatchEvent[]> {
  const seen = new Map<number, DispatchEvent>();
  for (const message of await subjectMessages(nats, stream, subjectOf(issue, type))) {
    const event = transportedEvent(decoder.decode(message.data));
    if (event.type !== type || event.issue_key !== issue) {
      throw new Error(
        `${message.subject} holds a ${event.type} event of ${event.issue_key} (event ${event.id})`
      );
    }
    seen.set(event.id, event);
  }
  return [...seen.values()].sort((left, right) => left.seq - right.seq);
}

async function awaitEvents(
  issue: string,
  type: string,
  accepts: (events: DispatchEvent[]) => boolean,
  what: string
): Promise<DispatchEvent[]> {
  const deadline = Date.now() + publishWaitMs;
  for (;;) {
    const events = await issueEvents(issue, type);
    if (accepts(events)) return events;
    if (Date.now() >= deadline) {
      throw new Error(
        `${what}: after ${publishWaitMs} ms ${subjectOf(issue, type)} holds ${events.length} events (${events.map((event) => event.id).join(", ") || "none"})`
      );
    }
    await Bun.sleep(pollMs);
  }
}

async function sentinel(issue: string, what: string): Promise<void> {
  const before = (await issueEvents(issue, "comment.created")).length;
  await asSession(stranger, "POST", `/api/v1/issues/${encodeURIComponent(issue)}/comments`, {
    body: `The engine contract proof's sentinel after ${what}.`,
  });
  const [last] = (
    await awaitEvents(
      issue,
      "comment.created",
      (events) => events.length > before,
      `the sentinel after ${what}`
    )
  ).slice(-1);
  note(`sentinel after ${what}: comment.created event ${last.id} at seq ${last.seq}`);
}

function payloadProblems(type: EngineEventType, event: DispatchEvent): string[] {
  return engineEventProblems(type, event.payload).map((problem) => `event ${event.id}: ${problem}`);
}

function must(condition: boolean, why: string): void {
  if (!condition) throw new Error(why);
}

function refusal(answer: Answer, reason: string, what: string): void {
  must(
    answer.status === 200 &&
      answer.body.answer === "refused" &&
      answer.body.reason === reason &&
      answer.body.result === null,
    `${what} answered ${answer.status} ${JSON.stringify(answer.body)}, not 200 refused ${reason}`
  );
}

const results: { name: string; ok: boolean }[] = [];

async function runCase(name: string, body: () => Promise<void>): Promise<boolean> {
  console.log(`== ${name}`);
  const started = Date.now();
  let failure = "";
  try {
    await body();
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  results.push({ name, ok: failure === "" });
  const seconds = Math.round((Date.now() - started) / 1_000);
  console.log(failure === "" ? `ok ${name} (${seconds}s)` : `FAIL ${name}: ${failure}`);
  return failure === "";
}

const afterMerge = (issue: string): string =>
  `:::check{#file-on-main serves="dispatch://${issue}/spec#b-r1" surface="cli" run="Read the file on main." when="after_merge"}\nThe file is on main after the merge.\n:::\n`;
const beforeMerge = (issue: string): string =>
  `:::check{#file-in-pr serves="dispatch://${issue}/spec#b-r1" surface="cli" run="Read the file in the pull request." when="before_merge"}\nThe file is in the pull request.\n:::\n`;

async function newIssue(title: string, checks: (issue: string) => string): Promise<IssueFacts> {
  const created = await asPerson("POST", "/api/v1/issues", {
    force: true,
    project,
    spec: `${title}.\n\n:::requirement{#r1}\nThe file holds the issue key.\n:::\n`,
    title,
  });
  const key = String(created.key);
  await asSession(architect, "POST", `/api/v1/issues/${key}/artifacts`, {
    content: `How ${key} is proved.\n\n${checks(key)}`,
    name: "verification.md",
  });
  for (const artifact of (await asPerson("GET", `/api/v1/issues/${key}/artifacts`)) as unknown as {
    id: string;
  }[]) {
    await asPerson("POST", `/api/v1/artifacts/${artifact.id}/versions/1/reviews`, {
      state: "approved",
    });
  }
  await asSession(daemonSession, "PUT", `/api/v2/issues/${key}/role-holder-session-set`, {
    holders: [{ role: "architect", session: architect }],
  });
  const facts = await issueFacts(key);
  if (facts.mode !== "a2" || facts.run_epoch < 1 || facts.mode_epoch < 1) {
    throw new Error(`${key} reads ${JSON.stringify(facts)}, not mode a2 at epochs of at least 1`);
  }
  return facts;
}

let closeIssue: IssueFacts;
let twinIssue: IssueFacts;
try {
  await asPerson("POST", "/api/v1/projects", { key: project, name: "Engine contract" });
  await asPerson("PUT", `/api/v1/projects/${project}/default-repository`, { repo });
  const changed = await asPerson("PATCH", `/api/v2/projects/${project}`, { default_mode: "a2" });
  if (changed.default_mode !== "a2") {
    throw new Error(`PATCH /api/v2/projects/${project} answered ${JSON.stringify(changed)}`);
  }
  closeIssue = await newIssue("One file on main after one merge", afterMerge);
  twinIssue = await newIssue("One file in one pull request", beforeMerge);
} catch (error) {
  setupFailed(`project ${project} and its two A2 issues`, error);
}
console.log(
  `setup: project ${project} in mode a2; ${closeIssue.key} names an after_merge check, ${twinIssue.key} only a before_merge check; architect ${architect}, stranger ${stranger}`
);

const lostKey = randomUUID();
const lostAction = randomUUID();
const lostBody = sessionRequest(closeIssue, 0, lostAction);
let lostEvent: DispatchEvent | undefined;

await runCase("session-requested", async () => {
  const created = await awaitEvents(
    closeIssue.key,
    "issue.created",
    (events) => events.length === 1,
    "control: the issue's own issue.created"
  );
  note(
    `control: ${subjectOf(closeIssue.key, "issue.created")} holds issue.created event ${created[0].id}`
  );
  const refused = await decide(
    closeIssue.key,
    stranger,
    randomUUID(),
    sessionRequest(closeIssue, 0, randomUUID())
  );
  refusal(refused, "not_custodian", "control: the stranger's session request");
  await sentinel(closeIssue.key, "the stranger's refused session request");
  const none = await issueEvents(closeIssue.key, "work.session_requested");
  must(
    none.length === 0,
    `control: a refused decision published work.session_requested ${none.map((event) => event.id).join(", ")}`
  );
  note("control: the refused decision published no work.session_requested");
  const lost = await decideWithoutAnswer(closeIssue.key, architect, lostKey, lostBody);
  must(
    lost === "",
    `the first committed decision was answered (${lost}): this Dispatch was not built with -tags engineanswerloss or did not get DISPATCH_ENGINE_ANSWER_LOSS=work_decision`
  );
  const [published] = await awaitEvents(
    closeIssue.key,
    "work.session_requested",
    (events) => events.length >= 1,
    "the committed decision's work.session_requested"
  );
  lostEvent = published;
  const problems = payloadProblems("work.session_requested", published);
  must(problems.length === 0, problems.join("; "));
  const payload = published.payload;
  const want = {
    decision_id: lostKey,
    request_id: lostAction,
    role: "implementer",
    task_id: "t1",
    work_label: "Implement the change",
    model: null,
    agent_key: null,
    run_epoch: closeIssue.run_epoch,
    mode: "a2",
    mode_epoch: closeIssue.mode_epoch,
  };
  const got = Object.fromEntries(Object.keys(want).map((name) => [name, payload[name]]));
  must(
    JSON.stringify(got) === JSON.stringify(want),
    `work.session_requested event ${published.id} carries ${JSON.stringify(got)}, not ${JSON.stringify(want)}`
  );
  note(
    `work.session_requested event ${published.id} at seq ${published.seq}: decision ${lostKey}, request ${lostAction}, handle ${payload.runtime_handle}, record revision ${payload.record_revision}`
  );
});

await runCase("lost-answer", async () => {
  must(lostEvent !== undefined, "the session-requested case committed no decision to retry");
  const event = lostEvent as DispatchEvent;
  const controlKey = randomUUID();
  const controlAction = randomUUID();
  const revision = await recordRevision(closeIssue.key);
  const control = await decide(
    closeIssue.key,
    architect,
    controlKey,
    sessionRequest(closeIssue, revision, controlAction)
  );
  must(
    control.status === 200 &&
      control.body.answer === "committed" &&
      (control.body.result as Json | null)?.decision_id === controlKey,
    `control: the decision under a new key answered ${control.status} ${JSON.stringify(control.body)}, not a committed decision ${controlKey}`
  );
  await awaitEvents(
    closeIssue.key,
    "work.session_requested",
    (events) => events.some((published) => published.payload.decision_id === controlKey),
    "control: the second decision's work.session_requested"
  );
  note(`control: the decision under new key ${controlKey} committed and published its own event`);
  const retried = await decide(closeIssue.key, architect, lostKey, lostBody);
  const result = retried.body.result as Json | null;
  must(
    retried.status === 200 &&
      retried.body.answer === "committed" &&
      retried.body.request_id === lostKey &&
      retried.body.record_revision === event.payload.record_revision &&
      result?.decision_id === lostKey &&
      JSON.stringify(result?.actions) ===
        JSON.stringify([
          {
            action_id: lostAction,
            request_id: lostAction,
            runtime_handle: event.payload.runtime_handle,
          },
        ]),
    `the retry under ${lostKey} answered ${retried.status} ${JSON.stringify(retried.body)}, not the stored answer of decision ${lostKey} at record revision ${event.payload.record_revision}`
  );
  const again = await decide(closeIssue.key, architect, lostKey, lostBody);
  deepStrictEqual(again, retried, "a second retry got another answer than the first");
  await sentinel(closeIssue.key, "the two retries");
  const forLost = (await issueEvents(closeIssue.key, "work.session_requested")).filter(
    (published) => published.payload.decision_id === lostKey
  );
  must(
    forLost.length === 1,
    `decision ${lostKey} has ${forLost.length} work.session_requested events: ${forLost.map((published) => published.id).join(", ")}`
  );
  const decisions = await decisionIDs(closeIssue.key);
  must(
    JSON.stringify(decisions) === JSON.stringify([lostKey, controlKey]),
    `the work record holds decisions ${decisions.join(", ")}, not ${lostKey} then ${controlKey}`
  );
  note(
    `the retries got the stored answer of ${lostKey}, and the stream holds its one event ${forLost[0].id}`
  );
});

async function refusedClose(issue: IssueFacts): Promise<DispatchEvent> {
  const before = new Set(
    (await issueEvents(issue.key, "issue.close_basis")).map((basis) => basis.id)
  );
  const answer = await decide(
    issue.key,
    architect,
    randomUUID(),
    verifiedClose(issue, await recordRevision(issue.key), randomUUID())
  );
  refusal(answer, "close_basis_unmet", `the verified close of ${issue.key}`);
  const current = Number(answer.body.current_revision);
  const bases = await awaitEvents(
    issue.key,
    "issue.close_basis",
    (events) => events.some((basis) => !before.has(basis.id)),
    `the close basis the refused close of ${issue.key} stored`
  );
  const [basis] = bases.filter((stored) => !before.has(stored.id)).slice(-1);
  const problems = payloadProblems("issue.close_basis", basis);
  must(problems.length === 0, problems.join("; "));
  must(
    basis.payload.holds === false && basis.seq <= current,
    `issue.close_basis event ${basis.id} at seq ${basis.seq} reads ${JSON.stringify(basis.payload)}, not a basis that does not hold at or before revision ${current}`
  );
  const status = (await asPerson("GET", `/api/v1/issues/${issue.key}`)).status;
  must(status !== "done", `${issue.key} is done after its refused close`);
  note(
    `${issue.key}: close refused at revision ${current}; issue.close_basis event ${basis.id} at seq ${basis.seq} names ${JSON.stringify(basis.payload.unmet)}; status ${status}`
  );
  return basis;
}

function namesAfterMerge(basis: DispatchEvent): boolean {
  return (basis.payload.unmet as { condition: string }[]).some(
    (unmet) => unmet.condition === "after_merge"
  );
}

await runCase("close-basis", async () => {
  const twin = await refusedClose(twinIssue);
  must(
    !namesAfterMerge(twin),
    `control: ${twinIssue.key}, whose Verification names no after_merge check, was refused for after_merge`
  );
  note(`control: ${twinIssue.key}'s refusal names no after_merge condition`);
  const basis = await refusedClose(closeIssue);
  must(
    namesAfterMerge(basis),
    `${closeIssue.key}'s refusal names ${JSON.stringify(basis.payload.unmet)}, not its pending after_merge check`
  );
});

await nats.close();
const failed = results.filter((result) => !result.ok).map((result) => result.name);
console.log(
  failed.length === 0
    ? `engine contract: ${results.length} cases passed`
    : `engine contract: ${failed.join(", ")} failed`
);
process.exit(failed.length === 0 ? 0 : 1);
