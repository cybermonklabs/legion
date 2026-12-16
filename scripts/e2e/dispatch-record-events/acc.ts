// The driver of run.sh beside it: it drives a real envoy-dispatch over HTTP as two people (alice
// and bob) and the Legion daemon of the run's project, reads Dispatch's events log, its database
// and every message the run's NATS carried under notifications.dispatch.> (bus.jsonl, which the
// `record` mode writes), and prints one `ok` or `FAIL` line per check. Each check states what the
// build under test must do once Dispatch publishes the daemon's step and plan writes as records:
// rows of the events log that no issue owns, on notifications.dispatch.record.<PROJECT>.<KEY>.<type>,
// which never move the issue's last_seq. scripts/e2e/docs/dispatch-record-events.md says what each
// mode proves and which build fails it.
//
//   bun acc.ts <mode> --dispatch <url> --nats <url> --bus <bus.jsonl> --state <state.json>
//
// The agent token is ACC_AGENT_TOKEN and the server's database ACC_DATABASE_URL, both read from the
// environment so neither is on a command line. The run exits 1 when a check failed.
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

import { connect, type NatsConnection, StringCodec } from "nats";

// biome-ignore lint/suspicious/noExplicitAny: each check reads Dispatch's JSON answers field by field, by the names the routes document
type Json = Record<string, any>;

const { positionals, values } = parseArgs({
  allowPositionals: true,
  options: {
    bus: { type: "string" },
    dispatch: { type: "string" },
    nats: { type: "string" },
    not: { type: "string" },
    project: { type: "string" },
    "scope-out": { type: "string" },
    state: { type: "string" },
  },
});
const mode = positionals[0] ?? "";
const base = values.dispatch ?? "";
const natsUrl = values.nats ?? "";
const busFile = values.bus ?? "";
const stateFile = values.state ?? "";
const project = values.project ?? "LEG";
const agentToken = process.env.ACC_AGENT_TOKEN ?? "";
const databaseUrl = process.env.ACC_DATABASE_URL ?? "";

const recordTypes = ["step.recorded", "plan.recorded"];
const recordSubject = (key: string, type: string) =>
  `notifications.dispatch.record.${project}.${key}.${type}`;

let failures = 0;
function check(name: string, ok: boolean, detail: unknown): boolean {
  const text = typeof detail === "string" ? detail : (JSON.stringify(detail) ?? String(detail));
  const limit = ok ? 300 : 2000;
  console.log(
    `${ok ? "ok  " : "FAIL"} ${name}: ${text.length > limit ? `${text.slice(0, limit)}…` : text}`
  );
  if (!ok) failures++;
  return ok;
}
const note = (line: string) => console.log(`     ${line}`);
const sleep = (ms: number) => Bun.sleep(ms);
const iso = () => new Date().toISOString();

// --- HTTP ------------------------------------------------------------------------------------------
interface Answer {
  status: number;
  headers: Headers;
  json: Json | undefined;
  text: string;
}
type Who = { cookie?: string; bearer?: string };
async function req(method: string, path: string, who: Who, body?: unknown): Promise<Answer> {
  const headers: Record<string, string> = {};
  if (who.cookie) {
    headers.Cookie = who.cookie;
    headers.Origin = new URL(base).origin;
  }
  if (who.bearer) headers.Authorization = `Bearer ${who.bearer}`;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(new URL(path, base), {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers,
    method,
  });
  const text = await response.text();
  let json: Json | undefined;
  try {
    json = text === "" ? undefined : JSON.parse(text);
  } catch {
    json = undefined;
  }
  return { headers: response.headers, json, status: response.status, text };
}
async function must(method: string, path: string, who: Who, body?: unknown): Promise<Json> {
  const answer = await req(method, path, who, body);
  if (answer.status < 200 || answer.status >= 300) {
    throw new Error(`${method} ${path}: ${answer.status} ${answer.text.slice(0, 400)}`);
  }
  return answer.json ?? {};
}
async function signIn(login: string): Promise<string> {
  const response = await fetch(new URL(`/auth/_dev/signin?login=${login}`, base), {
    redirect: "manual",
  });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined)
    throw new Error(`sign-in ${login}: ${response.status}`);
  return cookie;
}
const listOf = (json: Json | undefined): Json[] =>
  Array.isArray(json) ? json : (json?.events ?? json?.issues ?? json?.items ?? []);

// --- the database ----------------------------------------------------------------------------------
// The database's password goes to psql in its environment (PGPASSWORD) and the connection string
// without it on its command line, so the password is on no command line.
// run.sh gives the run's own database as lib/loopback-dsn.sh's run_database_url rebuilds it, a
// libpq key=value string; a caller may give a postgres:// URL instead. Each is split as libpq
// reads it (fe-connect.c): a URL's password is its credentials' text after the first `:`,
// percent-decoded; a key=value string is pairs split at blanks, a value in single quotes running to
// the next unescaped quote, and `\` taking the next character as it is, in or out of quotes.
function withoutPassword(dsn: string): { target: string; password: string } {
  if (/^postgres(ql)?:\/\//.test(dsn)) {
    const url = new URL(dsn);
    const password = decodeURIComponent(url.password);
    url.password = "";
    return { target: url.toString(), password };
  }
  const kept: string[] = [];
  let password = "";
  let at = 0;
  const blank = (index: number) => /\s/.test(dsn.charAt(index));
  while (at < dsn.length) {
    while (at < dsn.length && blank(at)) at++;
    if (at >= dsn.length) break;
    const start = at;
    const equals = dsn.indexOf("=", at);
    if (equals < 0) throw new Error("the database connection string holds a keyword with no value");
    const keyword = dsn.slice(at, equals).trim();
    at = equals + 1;
    while (at < dsn.length && blank(at)) at++;
    let value = "";
    const quoted = dsn.charAt(at) === "'";
    if (quoted) at++;
    while (at < dsn.length && (quoted ? dsn.charAt(at) !== "'" : !blank(at))) {
      if (dsn.charAt(at) === "\\") at++;
      value += dsn.charAt(at);
      at++;
    }
    if (quoted) {
      if (dsn.charAt(at) !== "'")
        throw new Error("the database connection string holds an unterminated quote");
      at++;
    }
    if (keyword === "password") password = value;
    else kept.push(dsn.slice(start, at));
  }
  return { target: kept.join(" "), password };
}
async function sql(statement: string): Promise<string> {
  const { target, password } = withoutPassword(databaseUrl);
  const child = Bun.spawn(
    ["psql", target, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
    {
      env: { ...process.env, PGPASSWORD: password },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`psql: ${err.trim()}`);
  return out.trim();
}
async function sqlJson(statement: string): Promise<Json[]> {
  return JSON.parse(
    (await sql(`select coalesce(json_agg(t), '[]') from (${statement}) t`)) || "[]"
  );
}
const recordRows = (afterId: number) =>
  sqlJson(
    `select id, type, issue_key, created_at, published_at, published_destinations from events where type in ('step.recorded', 'plan.recorded') and id > ${afterId} order by id`
  );
async function outboxHolder(): Promise<string> {
  return sql(
    `select coalesce((select holder::text from duty_holds where name = 'dispatch-outbox' and expires_at > now()), '')`
  );
}

// --- the bus ---------------------------------------------------------------------------------------
// The recorder writes one line per message: its subject and the Dispatch event its envelope carries.
interface Frame {
  subject: string;
  event: Json;
}
function frames(): Frame[] {
  if (!existsSync(busFile)) return [];
  return readFileSync(busFile, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Frame);
}
async function framesOf(eventId: number, want: number, waitMs = 10_000): Promise<Frame[]> {
  const deadline = Date.now() + waitMs;
  for (;;) {
    const found = frames().filter((frame) => frame.event.id === eventId);
    if (found.length >= want || Date.now() > deadline) return found;
    await sleep(200);
  }
}
async function record(): Promise<void> {
  const nc = await connect({ name: "dispatch-record-events-recorder", servers: natsUrl });
  const codec = StringCodec();
  const subscription = nc.subscribe("notifications.dispatch.>");
  const stop = () => {
    subscription.unsubscribe();
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  for await (const message of subscription) {
    let envelope: Json = {};
    try {
      envelope = JSON.parse(codec.decode(message.data));
    } catch {
      envelope = {};
    }
    let event: Json = {};
    try {
      event =
        typeof envelope.payload === "string"
          ? JSON.parse(envelope.payload)
          : (envelope.payload ?? {});
    } catch {
      event = {};
    }
    appendFileSync(busFile, `${JSON.stringify({ event, subject: message.subject })}\n`);
  }
  await nc.close();
}

// --- state shared between a run's phases -----------------------------------------------------------
function loadState(): Json {
  return stateFile && existsSync(stateFile) ? JSON.parse(readFileSync(stateFile, "utf8")) : {};
}
function saveState(state: Json): void {
  writeFileSync(stateFile, JSON.stringify(state, null, 2));
}

// --- reads ------------------------------------------------------------------------------------------
let alice = "";
let bob = "";
const daemon = () => ({ id: `legion-daemon:${project}`, kind: "session" });
const asDaemon = (method: string, path: string, body: Json) =>
  req(method, path, { bearer: agentToken }, { ...body, actor: daemon() });
async function issueEvents(key: string, version: 1 | 2 = 1): Promise<Json[]> {
  const out: Json[] = [];
  let after = 0;
  for (;;) {
    const page = listOf(
      await must("GET", `/api/v${version}/issues/${key}/events?after=${after}&limit=200`, {
        cookie: alice,
      })
    );
    out.push(...page);
    if (page.length < 200) return out;
    after = page[page.length - 1].seq;
  }
}
async function logAfter(afterId: number): Promise<Json[]> {
  const out: Json[] = [];
  let after = afterId;
  for (;;) {
    const page = listOf(
      await must("GET", `/api/v1/events/log?after=${after}&limit=1000`, { cookie: alice })
    );
    out.push(...page);
    if (page.length < 1000) return out;
    after = page[page.length - 1].id;
  }
}
async function logHead(): Promise<number> {
  const all = await logAfter(0);
  return all.length ? all[all.length - 1].id : 0;
}
async function listed(key: string): Promise<Json | undefined> {
  return listOf(await must("GET", `/api/v1/issues?project=${project}`, { cookie: alice })).find(
    (row) => row.key === key
  );
}
async function lastSeq(key: string): Promise<number> {
  return (await listed(key))?.last_seq ?? -1;
}
async function markRead(key: string, seq: number): Promise<void> {
  await must("PUT", `/api/v1/me/issues/${key}/state`, { cookie: alice }, { last_read_seq: seq });
}
async function stepRecord(key: string, id: string): Promise<Json | undefined> {
  const steps = await must("GET", `/api/v1/issues/${key}/steps`, { cookie: alice });
  for (const task of steps.tasks ?? [])
    for (const run of task.steps ?? []) if (run.id === id) return run;
  return undefined;
}
const withoutChanged = (payload: Json) => {
  const { changed: _changed, ...rest } = payload ?? {};
  return rest;
};
const withoutAudience = (answer: Json) => {
  const { write_recipients: _audience, ...rest } = answer ?? {};
  return rest;
};

// --- writes -----------------------------------------------------------------------------------------
async function makeProject(name: string): Promise<void> {
  const answer = await req("POST", "/api/v1/projects", { cookie: alice }, { key: project, name });
  if (answer.status >= 300 && answer.status !== 409)
    throw new Error(`create project ${project}: ${answer.status} ${answer.text}`);
}
async function newIssue(title: string, who = alice): Promise<string> {
  return String(
    (await must("POST", "/api/v1/issues", { cookie: who }, { project, spec: "A run.\n", title }))
      .key
  );
}
const identity = (step: number, role: string, type: string, generation = 1) => ({
  generation,
  kind: "step",
  role,
  step,
  task: "default",
  type,
});
const retro = { generation: 1, kind: "retro", role: "implementer", step: 0, task: "default" };
const agentOf = (key: string, role: string) =>
  `legion-${project.toLowerCase()}-${key.toLowerCase()}-${role}`;

interface Expect {
  event: boolean;
  type: string;
  changed?: string[];
  node: string;
}
// recordWrite makes one step or plan write as the daemon and checks the record it must append: one
// row of the events log that no issue owns, its payload the route's answer and (for a step) the steps
// read's record plus changed, published once on the record family and on no issue subject, and the
// issue's sequence unmoved. A write that sets nothing appends no row and publishes nothing.
async function recordWrite(
  label: string,
  key: string,
  path: string,
  body: Json,
  expect: Expect
): Promise<void> {
  const cursor = await logHead();
  const seqBefore = await lastSeq(key);
  const framesBefore = frames().length;
  const answer = await asDaemon("PUT", path, body);
  check(
    `${label}: answers 200`,
    answer.status === 200,
    `${answer.status} ${answer.status === 200 ? "" : answer.text.slice(0, 300)}`
  );
  const rows = (await logAfter(cursor)).filter((event) => recordTypes.includes(event.type));
  const seqAfter = await lastSeq(key);
  check(
    `${label}: the issue's last_seq does not move`,
    seqAfter === seqBefore,
    `${seqBefore} -> ${seqAfter}`
  );
  if (!expect.event) {
    await sleep(1500);
    const late = frames()
      .slice(framesBefore)
      .filter((frame) => recordTypes.includes(frame.event.type));
    check(
      `${label}: appends no record and publishes none`,
      rows.length === 0 && late.length === 0,
      `log +${rows.length}, bus +${late.length}`
    );
    return;
  }
  const row = rows.find((event) => event.type === expect.type);
  check(
    `${label}: appends exactly one ${expect.type} row`,
    rows.length === 1 && row !== undefined,
    rows.map((event) => `${event.id}:${event.type}`)
  );
  if (row === undefined) return;
  check(
    `${label}: no issue owns the row (issue_key null), and its payload names the issue`,
    row.issue_key == null && row.payload?.issue === key,
    {
      issue_key: row.issue_key,
      payload_issue: row.payload?.issue,
    }
  );
  check(
    `${label}: payload less changed is the route's answer less write_recipients`,
    Bun.deepEquals(withoutChanged(row.payload), withoutAudience(answer.json), true),
    {
      answer: answer.json,
      payload: row.payload,
    }
  );
  if (expect.type === "step.recorded") {
    const read = await stepRecord(key, expect.node);
    check(
      `${label}: payload less changed is the steps read's record`,
      Bun.deepEquals(withoutChanged(row.payload), read, true),
      { payload: row.payload, read }
    );
  }
  check(
    `${label}: payload id is the node's id`,
    row.payload?.id === expect.node,
    `${row.payload?.id} want ${expect.node}`
  );
  if (expect.changed) {
    check(
      `${label}: changed names the fields the write set`,
      Bun.deepEquals(row.payload?.changed, expect.changed),
      `changed ${JSON.stringify(row.payload?.changed)} want ${JSON.stringify(expect.changed)}`
    );
  }
  check(
    `${label}: the row notifies nobody and is the daemon's`,
    row.notify === false && row.actor?.id === daemon().id,
    { actor: row.actor, notify: row.notify }
  );
  const copies = await framesOf(row.id, 1);
  await sleep(300);
  const all = frames().filter((frame) => frame.event.id === row.id);
  const subjects = all.map((frame) => frame.subject);
  check(
    `${label}: published once, on ${recordSubject(key, expect.type)}, and on no other subject`,
    Bun.deepEquals(subjects, [recordSubject(key, expect.type)]),
    subjects
  );
  const event = copies[0]?.event ?? {};
  check(
    `${label}: the published event carries issue_key, project, seq 0, quiet and the stored payload`,
    event.issue_key === key &&
      event.project === project &&
      (event.seq ?? 0) === 0 &&
      event.quiet === true &&
      Bun.deepEquals(event.payload, row.payload, true),
    {
      issue_key: event.issue_key,
      project: event.project,
      quiet: event.quiet,
      seq: event.seq,
    }
  );
}

// --- core -------------------------------------------------------------------------------------------
async function core(): Promise<void> {
  alice = await signIn("alice");
  bob = await signIn("bob");
  await makeProject("Dispatch record events");
  const key = await newIssue("A run of steps");
  const mark = await lastSeq(key);
  await markRead(key, mark);
  const before = await listed(key);
  note(
    `${key}: alice read through ${mark}; listing last_seq ${before?.last_seq} updated_at ${before?.updated_at}`
  );

  const planPath = (id: string) => `/api/v1/issues/${key}/plans/${id}`;
  const stepPath = (id: string, version = 1, suffix = "") =>
    `/api/v${version}/issues/${key}/steps/${id}${suffix}`;
  const planId = crypto.randomUUID();
  const artifact = crypto.randomUUID();
  const planV1 = {
    artifact_id: artifact,
    generation: 1,
    source: "owner",
    tasks: [{ id: "default", needs: [], steps: ["planner", "implementer", "tester", "reviewer"] }],
    version: 1,
  };
  const planV2 = {
    ...planV1,
    tasks: [
      {
        id: "default",
        needs: [],
        steps: ["planner", "implementer", "tester", "reviewer", "acceptance:owner"],
      },
    ],
    version: 2,
  };
  await recordWrite("plan make", key, planPath(planId), planV1, {
    event: true,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite("plan sent again", key, planPath(planId), planV1, {
    event: false,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite("plan version 2", key, planPath(planId), planV2, {
    changed: ["source", "artifact_id", "version", "tasks"],
    event: true,
    node: planId,
    type: "plan.recorded",
  });
  await recordWrite(
    "plan version 1 again (below the held version)",
    key,
    planPath(planId),
    planV1,
    { event: false, node: planId, type: "plan.recorded" }
  );

  const run = Object.fromEntries(
    ["a", "b", "c", "d", "e", "f"].map((name) => [name, crypto.randomUUID()])
  );
  const step = (
    label: string,
    id: string,
    body: Json,
    expect: Partial<Expect> & { event: boolean },
    path = stepPath(id)
  ) => recordWrite(label, key, path, body, { node: id, type: "step.recorded", ...expect });
  await step(
    "run a planner start",
    run.a,
    { ...identity(1, "planner", "planning"), agent: agentOf(key, "planner"), started_at: iso() },
    { event: true }
  );
  await step(
    "run a planner end passed",
    run.a,
    { ...identity(1, "planner", "planning"), ended_at: iso(), model: "m", result: "passed" },
    { changed: ["model", "result", "ended_at"], event: true }
  );
  await step(
    "run b implementer start",
    run.b,
    {
      ...identity(2, "implementer", "implementation"),
      agent: agentOf(key, "implementer"),
      started_at: iso(),
    },
    { event: true }
  );
  await step(
    "run b implementer end passed",
    run.b,
    {
      ...identity(2, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "passed",
    },
    { event: true }
  );
  await step(
    "run c tester start",
    run.c,
    { ...identity(3, "tester", "testing"), agent: agentOf(key, "tester"), started_at: iso() },
    { event: true }
  );
  const failed = {
    ...identity(3, "tester", "testing"),
    ended_at: iso(),
    model: "m",
    result: "failed",
    returned_to: 2,
  };
  await step("run c tester end failed, back to step 2", run.c, failed, {
    changed: ["model", "result", "ended_at", "returned_to"],
    event: true,
  });
  await step("run c tester end sent again", run.c, failed, { event: false });
  await step(
    "run d implementer rerun start",
    run.d,
    {
      ...identity(2, "implementer", "implementation"),
      agent: agentOf(key, "implementer"),
      started_at: iso(),
    },
    { event: true }
  );
  await step(
    "run d implementer rerun end passed",
    run.d,
    {
      ...identity(2, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "passed",
    },
    { event: true }
  );
  await step(
    "run e tester rerun start",
    run.e,
    { ...identity(3, "tester", "testing"), agent: agentOf(key, "tester"), started_at: iso() },
    { event: true }
  );
  await step(
    "run e tester rerun end passed (v2)",
    run.e,
    { ...identity(3, "tester", "testing"), ended_at: iso(), model: "m", result: "passed" },
    { event: true },
    stepPath(run.e, 2)
  );
  const commits = { end_commit: "b".repeat(40), start_commit: "a".repeat(40) };
  await step(
    "run e commit set (v2)",
    run.e,
    commits,
    { changed: ["start_commit", "end_commit"], event: true },
    stepPath(run.e, 2, "/commit-set")
  );
  await step(
    "run e commit set sent again",
    run.e,
    commits,
    { event: false },
    stepPath(run.e, 2, "/commit-set")
  );
  await step(
    "run e experiment",
    run.e,
    { experiment: "exp-one", variant: "control" },
    { changed: ["experiment", "variant"], event: true },
    stepPath(run.e, 1, "/experiment")
  );
  await step(
    "run f retro start",
    run.f,
    { ...retro, agent: agentOf(key, "retro"), started_at: iso() },
    { event: true }
  );
  await step(
    "run f retro rating",
    run.f,
    { rating: 4, rating_reason: "fine" },
    { changed: ["rating", "rating_reason"], event: true },
    stepPath(run.f, 1, "/rating")
  );
  {
    const cursor = await logHead();
    const answer = await req(
      "PUT",
      stepPath(crypto.randomUUID()),
      { cookie: alice },
      { ...identity(4, "reviewer", "review"), agent: "x", started_at: iso() }
    );
    const rows = (await logAfter(cursor)).filter((event) => recordTypes.includes(event.type));
    check(
      "a person's step write is refused 403 STEP_WRITER and appends nothing",
      answer.status === 403 && answer.text.includes("STEP_WRITER") && rows.length === 0,
      `${answer.status} ${answer.text.slice(0, 120)}; log +${rows.length}`
    );
  }

  // The issue's own event lists hold no record; the whole log holds each one, owned by no issue.
  {
    const v1 = (await issueEvents(key, 1)).filter((event) => recordTypes.includes(event.type));
    const v2 = (await issueEvents(key, 2)).filter((event) => recordTypes.includes(event.type));
    const log = (await logAfter(0)).filter((event) => recordTypes.includes(event.type));
    check(
      "GET /api/v1 and /api/v2 issues/{key}/events list no record",
      v1.length === 0 && v2.length === 0,
      { v1: v1.length, v2: v2.length }
    );
    check(
      "GET /api/v1/events/log lists every record, each with issue_key null",
      log.length === 16 && log.every((event) => event.issue_key == null),
      {
        records: log.length,
        with_issue_key: log.filter((event) => event.issue_key != null).length,
      }
    );
  }

  // The issue as alice reads it is as it was before the record writes.
  {
    const after = await listed(key);
    check(
      "after the record writes, last_seq and updated_at are unchanged and alice's dot stays off",
      after?.last_seq === before?.last_seq &&
        after?.updated_at === before?.updated_at &&
        (after?.last_seq ?? 0) <= mark,
      {
        after: { last_seq: after?.last_seq, updated_at: after?.updated_at },
        before: { last_seq: before?.last_seq, updated_at: before?.updated_at },
        mark,
      }
    );
    check(
      "the listing serves no unread_seq",
      after !== undefined && !("unread_seq" in after),
      Object.keys(after ?? {}).filter((name) => name.includes("unread"))
    );
  }

  // The timeline as the record family alone states it equals the steps read.
  {
    const steps = await must("GET", `/api/v1/issues/${key}/steps`, { cookie: alice });
    const fromApi = new Map<string, Json>();
    for (const task of steps.tasks ?? [])
      for (const runRecord of task.steps ?? []) fromApi.set(runRecord.id, runRecord);
    const fromBus = new Map<string, Json>();
    for (const frame of frames()
      .filter(
        (frame) =>
          frame.event.type === "step.recorded" &&
          frame.subject.startsWith(`notifications.dispatch.record.${project}.${key}.`)
      )
      .sort((left, right) => left.event.id - right.event.id)) {
      fromBus.set(frame.event.payload.id, withoutChanged(frame.event.payload));
    }
    const differences: string[] = [];
    for (const [id, runRecord] of fromApi) {
      const published = fromBus.get(id);
      if (!published) {
        differences.push(`${id} absent from the record family`);
        continue;
      }
      for (const field of [
        "task",
        "step",
        "kind",
        "role",
        "started_at",
        "ended_at",
        "result",
        "returned_to",
        "attempt",
        "generation",
        "agent",
        "model",
        "rating",
        "experiment",
        "variant",
        "start_commit",
        "end_commit",
      ]) {
        if (!Bun.deepEquals(published[field], runRecord[field])) differences.push(`${id} ${field}`);
      }
    }
    check(
      "each run's boundaries, result, return and attempt, read from the record family alone, equal the steps read",
      fromApi.size === 6 && fromBus.size === 6 && differences.length === 0,
      {
        api: fromApi.size,
        bus: fromBus.size,
        differences,
      }
    );
  }

  // A fenced write sent at the sequence read before a record write is not refused.
  const surfaces: { label: string; send: (sequence: number) => Promise<Answer> }[] = [
    {
      label: "PATCH /api/v1/issues/{key} (title)",
      send: (sequence) =>
        req(
          "PATCH",
          `/api/v1/issues/${key}`,
          { cookie: alice },
          { expected_sequence: sequence, title: `A run of steps, fenced at ${sequence}` }
        ),
    },
    {
      label: "POST /api/v1/issues/{key}/status-change",
      send: (sequence) =>
        req(
          "POST",
          `/api/v1/issues/${key}/status-change`,
          { cookie: alice },
          { expected_sequence: sequence, status: "todo" }
        ),
    },
    {
      label: "POST /api/v2/issues/{key}/status-writes",
      send: (sequence) =>
        asDaemon("POST", `/api/v2/issues/${key}/status-writes`, {
          expected_sequence: sequence,
          status: "in_progress",
          write_id: crypto.randomUUID(),
        }),
    },
    {
      label: "PATCH /api/v2/issues/{key} (status)",
      send: (sequence) =>
        req(
          "PATCH",
          `/api/v2/issues/${key}`,
          { cookie: alice },
          { expected_sequence: sequence, status: "testing" }
        ),
    },
  ];
  for (const surface of surfaces) {
    const sequence = await lastSeq(key);
    const id = crypto.randomUUID();
    const write = await asDaemon("PUT", stepPath(id), {
      ...identity(5, "reviewer", "review"),
      agent: agentOf(key, "reviewer"),
      started_at: iso(),
    });
    const moved = await lastSeq(key);
    const answer = await surface.send(sequence);
    check(
      `${surface.label} at the sequence read before a step write answers 200`,
      write.status === 200 && answer.status === 200,
      `step ${write.status}; last_seq ${sequence} -> ${moved} after the step; fenced write ${answer.status} ${answer.status === 200 ? "" : answer.text.slice(0, 200)}`
    );
  }

  // The other quiet events light the dot as on main: a change of role holders moves last_seq.
  {
    const read = await lastSeq(key);
    await markRead(key, read);
    const holders = await req(
      "PUT",
      `/api/v1/issues/${key}/role-holders`,
      { bearer: agentToken },
      { actor: daemon(), holders: [{ role: "implementer", session: "ses_implementer" }] }
    );
    const now = await lastSeq(key);
    check(
      "a change of role holders lights alice's dot, as on main",
      holders.status < 300 && now > read,
      `${holders.status}; last_seq ${read} -> ${now}`
    );
  }

  // What the event store's writer reads: the ENVOY_NOTIFICATIONS stream.
  await streamCounts(key);
}

async function streamCounts(key: string): Promise<void> {
  const nc: NatsConnection = await connect({
    name: "dispatch-record-events-stream",
    servers: natsUrl,
  });
  const jsm = await nc.jetstreamManager();
  const records =
    (
      await jsm.streams.info("ENVOY_NOTIFICATIONS", {
        subjects_filter: "notifications.dispatch.record.>",
      })
    ).state.subjects ?? {};
  const issues =
    (
      await jsm.streams.info("ENVOY_NOTIFICATIONS", {
        subjects_filter: "notifications.dispatch.issue.>",
      })
    ).state.subjects ?? {};
  await nc.close();
  const stored = Object.values(records).reduce((sum, count) => sum + Number(count), 0);
  const onIssueSubjects = Object.entries(issues).filter(([subject]) =>
    recordTypes.some((type) => subject.endsWith(`.${type}`))
  );
  const rows = (await logAfter(0)).filter(
    (event) => recordTypes.includes(event.type) && event.payload?.issue === key
  ).length;
  note(`ENVOY_NOTIFICATIONS: ${JSON.stringify(records)}`);
  check(
    "ENVOY_NOTIFICATIONS holds one record-family message per record row, and no record under the issue subjects",
    rows > 0 && stored === rows && onIssueSubjects.length === 0,
    {
      on_issue_subjects: onIssueSubjects,
      rows,
      stored,
    }
  );
}

// --- txn --------------------------------------------------------------------------------------------
async function refused(
  type: string,
  write: () => Promise<Answer>
): Promise<{ status: number; rows: number; frames: number }> {
  await sql(
    `create or replace function dispatch_record_events_refuse() returns trigger language plpgsql as $$ begin if new.type = '${type}' then raise exception 'dispatch-record-events refuses ${type}'; end if; return new; end $$; create trigger dispatch_record_events_refuse before insert on events for each row execute function dispatch_record_events_refuse();`
  );
  const cursor = await logHead();
  const framesBefore = frames().length;
  let answer: Answer;
  try {
    answer = await write();
  } finally {
    await sql(
      "drop trigger dispatch_record_events_refuse on events; drop function dispatch_record_events_refuse();"
    );
  }
  await sleep(1500);
  const rows = (await logAfter(cursor)).filter((event) => event.type === type).length;
  const published = frames()
    .slice(framesBefore)
    .filter((frame) => frame.event.type === type).length;
  return { frames: published, rows, status: answer.status };
}
async function txn(): Promise<void> {
  alice = await signIn("alice");
  await makeProject("Dispatch record events");
  const key = await newIssue("One transaction");
  const id = crypto.randomUUID();
  const body = {
    ...identity(1, "implementer", "implementation"),
    agent: agentOf(key, "implementer"),
    started_at: iso(),
  };
  const stepRefused = await refused("step.recorded", () =>
    asDaemon("PUT", `/api/v1/issues/${key}/steps/${id}`, body)
  );
  const kept = await stepRecord(key, id);
  check(
    "with the record's insert refused, the step write fails and keeps neither its record nor a row, and publishes nothing",
    stepRefused.status >= 500 &&
      kept === undefined &&
      stepRefused.rows === 0 &&
      stepRefused.frames === 0,
    { ...stepRefused, record: kept ? "kept" : "absent" }
  );
  const cursor = await logHead();
  const again = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${id}`, body);
  const rows = (await logAfter(cursor)).filter((event) => event.type === "step.recorded").length;
  check(
    "the same step write, allowed, leaves its record and one row",
    again.status === 200 && (await stepRecord(key, id)) !== undefined && rows === 1,
    { rows, status: again.status }
  );

  const planId = crypto.randomUUID();
  const plan = {
    generation: 1,
    source: "default",
    tasks: [{ id: "default", needs: [], steps: ["implementer", "tester+reviewer"] }],
  };
  const planRefused = await refused("plan.recorded", () =>
    asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, plan)
  );
  check(
    "with the record's insert refused, the plan write fails and appends no row, and publishes nothing",
    planRefused.status >= 500 && planRefused.rows === 0 && planRefused.frames === 0,
    planRefused
  );
  const planCursor = await logHead();
  const planAgain = await asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, plan);
  const planRow = (await logAfter(planCursor)).find((event) => event.type === "plan.recorded");
  check(
    "the same plan write, allowed, is a first write (changed names issue): the refused write kept no plan",
    planAgain.status === 200 &&
      Array.isArray(planRow?.payload?.changed) &&
      planRow.payload.changed.includes("issue"),
    {
      changed: planRow?.payload?.changed,
      status: planAgain.status,
    }
  );
}

// --- scope: the writes, and the judgement of what the listener's sessions received ------------------
// Two projects, PA and PB, each with one issue and a plan and a step write on it, written while
// scope.ts holds two sessions at a real cmd/listener: s1 holds PA alone, s2 both.
async function scopeWrite(): Promise<void> {
  alice = await signIn("alice");
  const projects = (values.project ?? "PA,PB").split(",");
  const state = loadState();
  state.records = {};
  for (const key of projects) {
    const answer = await req(
      "POST",
      "/api/v1/projects",
      { cookie: alice },
      { key, name: `Scope ${key}` }
    );
    if (answer.status >= 300 && answer.status !== 409)
      throw new Error(`create project ${key}: ${answer.status}`);
    const issue = String(
      (
        await must(
          "POST",
          "/api/v1/issues",
          { cookie: alice },
          { project: key, spec: "Scoped.\n", title: `Records of ${key}` }
        )
      ).key
    );
    const actor = { id: `legion-daemon:${key}`, kind: "session" };
    const cursor = await logHead();
    const plan = await req(
      "PUT",
      `/api/v1/issues/${issue}/plans/${crypto.randomUUID()}`,
      { bearer: agentToken },
      {
        actor,
        generation: 1,
        source: "default",
        tasks: [{ id: "default", needs: [], steps: ["implementer"] }],
      }
    );
    const step = await req(
      "PUT",
      `/api/v1/issues/${issue}/steps/${crypto.randomUUID()}`,
      { bearer: agentToken },
      { ...identity(1, "implementer", "implementation"), actor, agent: "a", started_at: iso() }
    );
    const rows = (await logAfter(cursor))
      .filter((event) => recordTypes.includes(event.type))
      .map((event) => event.id);
    check(
      `${issue}: the plan and step writes land and append two records`,
      plan.status === 200 && step.status === 200 && rows.length === 2,
      { plan: plan.status, rows, step: step.status }
    );
    state.records[key] = { ids: rows, issue };
  }
  saveState(state);
}

// scopeJudge reads scope.ts's lines (--scope-out): each session's registration, every frame it
// received and the run's end. s1, which holds PA alone, keeps the topic of PA's records, is refused
// PB's and the family's wildcard, and receives exactly PA's records; s2, which holds both, receives
// every record of both. scope.ts's own probe through the edge makes a count of zero a real count.
async function scopeJudge(): Promise<void> {
  const state = loadState();
  const lines = readFileSync(values["scope-out"] ?? "", "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Json);
  const end = lines.find((line) => line.kind === "end");
  check(
    "scope.ts saw both sessions' probes through the edge (verdict complete)",
    end?.verdict === "complete",
    end ?? "no end line"
  );
  const registration = (session: string) =>
    lines
      .filter(
        (line) => line.kind === "registration" && line.session === session && line.status === 200
      )
      .pop();
  const s1 = registration("s1");
  const refusedS1 = lines
    .filter((line) => line.kind === "registration" && line.session === "s1")
    .flatMap((line) => line.refused ?? []);
  check(
    "s1 (PA alone) keeps notifications.dispatch.record.PA.> and is refused record.PB.> and record.>",
    (s1?.kept ?? []).includes("notifications.dispatch.record.PA.>") &&
      !(s1?.kept ?? []).includes("notifications.dispatch.record.PB.>") &&
      refusedS1.includes("notifications.dispatch.record.PB.>") &&
      refusedS1.includes("notifications.dispatch.record.>"),
    { kept: s1?.kept, refused: refusedS1 }
  );
  const records = (session: string) =>
    lines
      .filter(
        (line) =>
          line.kind === "frame" && line.session === session && recordTypes.includes(line.event_type)
      )
      .map((line) => Number(line.envelope?.source_event_id));
  const want = (key: string): number[] => (state.records?.[key]?.ids ?? []).map(Number);
  const sorted = (ids: number[]) => [...ids].sort((left, right) => left - right);
  check(
    "s1 receives PA-1's two records and nothing of PB-1's",
    want("PA").length === 2 && Bun.deepEquals(sorted(records("s1")), sorted(want("PA"))),
    { got: records("s1"), pa: want("PA"), pb: want("PB") }
  );
  check(
    "s2 (PA and PB) receives the records of both",
    want("PB").length === 2 &&
      Bun.deepEquals(sorted(records("s2")), sorted([...want("PA"), ...want("PB")])),
    { got: records("s2"), pa: want("PA"), pb: want("PB") }
  );
}

// --- roll -------------------------------------------------------------------------------------------
// The release before holds the outbox while this build serves beside it and writes records.
async function rollSeed(): Promise<void> {
  alice = await signIn("alice");
  await makeProject("A roll");
  const key = await newIssue("Written while the release before publishes");
  const holder = await outboxHolder();
  check("the release before, serving alone, holds the outbox", holder !== "", holder);
  saveState({ key, prev_holder: holder });
}
async function rollOld(): Promise<void> {
  alice = await signIn("alice");
  bob = await signIn("bob");
  const state = loadState();
  const key = state.key;
  const holder = await outboxHolder();
  check(
    "while both serve, the release before still holds the outbox",
    holder === state.prev_holder,
    { holder, prev: state.prev_holder }
  );
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const planId = crypto.randomUUID();
  const writes = [
    await asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, {
      generation: 1,
      source: "default",
      tasks: [{ id: "default", needs: [], steps: ["implementer"] }],
    }),
    await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
      ...identity(1, "implementer", "implementation"),
      agent: "a",
      started_at: iso(),
    }),
  ];
  const message = await req(
    "POST",
    `/api/v1/issues/${key}/messages`,
    { cookie: bob },
    { body: "bob, while the release before publishes" }
  );
  await sleep(6000);
  const rows = await recordRows(cursor);
  const published = rows.filter((row) => frames().some((frame) => frame.event.id === row.id));
  const settled = rows.filter((row) => row.published_at != null);
  const messageId = message.json?.event?.id ?? message.json?.event_id;
  const messageFrames = frames().filter(
    (frame) => frame.event.type === "message.created" && frame.subject.includes(`.${key}.`)
  );
  note(
    `record rows written through this build: ${rows.map((row) => `${row.id}:${row.type} published_at=${row.published_at ? "set" : "null"} destinations=${JSON.stringify(row.published_destinations)}`).join("; ")}`
  );
  check(
    "the record writes, made through this build, land",
    writes.every((write) => write.status === 200) && rows.length === 2,
    { rows: rows.length, statuses: writes.map((write) => write.status) }
  );
  check(
    "the release before's outbox settles the record rows and publishes none of them",
    rows.length > 0 && settled.length === rows.length && published.length === 0,
    {
      published: published.map((row) => row.id),
      rows: rows.length,
      settled: settled.length,
    }
  );
  check(
    "other events keep publishing: bob's message reaches the bus",
    message.status < 300 && messageFrames.length > 0,
    { frames: messageFrames.length, message: message.status, messageId }
  );
  state.settled_unpublished = rows
    .filter((row) => row.published_at != null && !published.includes(row))
    .map((row) => ({ created_at: row.created_at, id: row.id }));
  saveState(state);
}
async function rollNew(): Promise<void> {
  alice = await signIn("alice");
  const state = loadState();
  const key = state.key;
  let holder = "";
  for (let i = 0; i < 60 && (holder === "" || holder === state.prev_holder); i++) {
    await sleep(500);
    holder = await outboxHolder();
  }
  check(
    "once the release before stops, this build holds the outbox",
    holder !== "" && holder !== state.prev_holder,
    { holder, prev: state.prev_holder }
  );
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const write = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
    ...identity(2, "tester", "testing"),
    agent: "t",
    started_at: iso(),
  });
  const rows = await recordRows(cursor);
  const copies = rows.length ? await framesOf(rows[0].id, 1) : [];
  check(
    "a later record publishes on the record family",
    write.status === 200 &&
      rows.length === 1 &&
      copies.length === 1 &&
      copies[0].subject === recordSubject(key, "step.recorded"),
    {
      rows: rows.length,
      status: write.status,
      subjects: copies.map((frame) => frame.subject),
    }
  );
  // This build announces only once the release before has left the live set, and every record
  // the release before settled was written before that announcement.
  let announced: Json | undefined;
  for (let i = 0; i < 90 && announced?.published_at == null; i++) {
    const rowsNow = await sqlJson(`select * from server_build_announcements order by seq`);
    announced = rowsNow
      .filter(
        (row) => Array.isArray(row.emits) && recordTypes.every((type) => row.emits.includes(type))
      )
      .pop();
    if (announced?.published_at != null) break;
    await sleep(1000);
  }
  const announcedAt = Date.parse(announced?.announced_at ?? announced?.created_at ?? "");
  const stoppedAt = Date.parse(state.prev_stopped_at ?? "");
  note(
    `announcement ${JSON.stringify({ announced_at: announced?.announced_at, commit: announced?.commit, emits: announced?.emits, seq: announced?.seq })}; the release before stopped at ${state.prev_stopped_at}`
  );
  check(
    "this build's announcement comes after the release before stopped, within the live window",
    Number.isFinite(announcedAt) &&
      Number.isFinite(stoppedAt) &&
      announcedAt >= stoppedAt - 1000 &&
      announcedAt - stoppedAt <= 60_000,
    {
      announced_at: announced?.announced_at,
      stopped_at: state.prev_stopped_at,
    }
  );
  const late = (state.settled_unpublished ?? []).filter(
    (row: Json) => Date.parse(row.created_at) >= announcedAt
  );
  check(
    "every record row the release before settled unpublished was written before the announcement",
    (state.settled_unpublished ?? []).length > 0 && late.length === 0,
    {
      late,
      settled: (state.settled_unpublished ?? []).length,
    }
  );
}

// --- rollback ---------------------------------------------------------------------------------------
async function rbSeed(): Promise<void> {
  alice = await signIn("alice");
  await makeProject("A rollback");
  const key = await newIssue("Written across a rollback");
  const write = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
    ...identity(1, "implementer", "implementation"),
    agent: "a",
    started_at: iso(),
  });
  check("this build, serving alone, takes a step write", write.status === 200, write.status);
  saveState({ key });
}
async function rbOld(): Promise<void> {
  alice = await signIn("alice");
  const state = loadState();
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const write = await asDaemon("PUT", `/api/v1/issues/${state.key}/steps/${crypto.randomUUID()}`, {
    ...identity(2, "tester", "testing"),
    agent: "t",
    started_at: iso(),
  });
  const rows = await recordRows(cursor);
  check(
    "the release before starts on the migrated database and writes a step with no record",
    write.status === 200 && rows.length === 0,
    { rows: rows.length, status: write.status }
  );
  state.prev_holder_b3 = await outboxHolder();
  saveState(state);
}
async function awaitHolder(): Promise<void> {
  const not = values.not ?? "";
  let holder = "";
  for (let i = 0; i < 60; i++) {
    holder = await outboxHolder();
    if (holder !== "" && holder !== not) break;
    await sleep(500);
  }
  const state = loadState();
  state.holder = holder;
  saveState(state);
  check(
    `another process takes the outbox from ${not || "nobody"}`,
    holder !== "" && holder !== not,
    holder
  );
}
async function rbBoth(): Promise<void> {
  alice = await signIn("alice");
  const state = loadState();
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  for (let i = 0; i < 3; i++) {
    const write = await asDaemon(
      "PUT",
      `/api/v1/issues/${state.key}/steps/${crypto.randomUUID()}`,
      { ...identity(3 + i, "reviewer", "review"), agent: "r", started_at: iso() }
    );
    check(
      `step write ${i + 1} through this build, while the release before holds the outbox, lands`,
      write.status === 200,
      write.status
    );
  }
  await sleep(6000);
  const rows = await recordRows(cursor);
  const unpublished = rows.filter(
    (row) => row.published_at != null && !frames().some((frame) => frame.event.id === row.id)
  );
  note(
    `record rows: ${rows.map((row) => `${row.id} created ${row.created_at} published_at=${row.published_at ? "set" : "null"}`).join("; ")}`
  );
  check(
    "the release before settles this build's record rows unpublished",
    rows.length === 3 && unpublished.length === 3,
    { rows: rows.length, unpublished: unpublished.length }
  );
  state.unpublished = unpublished.map((row) => ({ created_at: row.created_at, id: row.id }));
  state.announcements_before_b4 = Number(
    await sql("select coalesce(max(seq), 0) from server_build_announcements")
  );
  saveState(state);
}

// rbWindow holds each record row the release before settled unpublished to the history copy's
// windows, as the history copy states them (packages/envoy/README.md, "A rollback below that release opens a
// window in the cut"): each announcement of a build that publishes neither event opens a window at
// the announcement before it, less the 10-minute margin, and the next announcement of a build that
// publishes both closes it, at the later of its two times, plus the margin; a window still open
// stays open. It waits first for the release before, now serving alone, to be announced.
async function rbWindow(): Promise<void> {
  const state = loadState();
  const margin = 600_000;
  const both = (row: Json) =>
    Array.isArray(row.emits) && recordTypes.every((type) => row.emits.includes(type));
  const neither = (row: Json) =>
    !Array.isArray(row.emits) || !recordTypes.some((type) => row.emits.includes(type));
  const time = (value: unknown) => Date.parse(String(value ?? ""));
  const seenBefore = Number(state.announcements_before_b4 ?? 0);
  let announcements: Json[] = [];
  for (let i = 0; i < 90; i++) {
    announcements = await sqlJson(`select * from server_build_announcements order by seq`);
    if (
      announcements.some(
        (row) => Number(row.seq) > seenBefore && neither(row) && row.published_at != null
      )
    )
      break;
    await sleep(1000);
  }
  note(
    `announcements: ${announcements.map((row) => `#${row.seq} ${String(row.commit).slice(0, 11)} emits=${JSON.stringify(row.emits)} at ${row.announced_at}`).join("; ")}`
  );
  check(
    "the release before, serving alone after the rollback, is announced",
    announcements.some(
      (row) => Number(row.seq) > seenBefore && neither(row) && row.published_at != null
    ),
    {
      after_seq: seenBefore,
    }
  );
  const windows: { opens: number; closes: number; by: number }[] = [];
  announcements.forEach((row, index) => {
    if (!neither(row) || index === 0) return;
    const opens = time(announcements[index - 1].announced_at) - margin;
    const closing = announcements.slice(index + 1).find(both);
    const closes = closing
      ? Math.max(time(closing.announced_at), time(closing.published_at)) + margin
      : Number.POSITIVE_INFINITY;
    windows.push({ by: Number(row.seq), closes, opens });
  });
  note(
    `windows: ${windows.map((window) => `#${window.by}: ${new Date(window.opens).toISOString()} to ${Number.isFinite(window.closes) ? new Date(window.closes).toISOString() : "open"}`).join("; ")}`
  );
  const outside = (state.unpublished ?? []).filter(
    (row: Json) =>
      !windows.some(
        (window) => window.opens <= time(row.created_at) && time(row.created_at) < window.closes
      )
  );
  check(
    "every record row the release before settled unpublished falls inside one of the history copy's windows",
    (state.unpublished ?? []).length > 0 && outside.length === 0,
    {
      outside,
      rows: (state.unpublished ?? []).length,
      windows: windows.length,
    }
  );
}

// --- browser: the dashboard's seed and its live writes ---------------------------------------------
async function browserSeed(): Promise<void> {
  alice = await signIn("alice");
  bob = await signIn("bob");
  await makeProject("Dashboard");
  const quiet = await newIssue("Record writes only");
  const loud = await newIssue("A message too");
  for (const key of [quiet, loud]) await markRead(key, await lastSeq(key));
  const run = crypto.randomUUID();
  const writes = [
    await asDaemon("PUT", `/api/v1/issues/${quiet}/plans/${crypto.randomUUID()}`, {
      generation: 1,
      source: "default",
      tasks: [{ id: "default", needs: [], steps: ["implementer", "tester"] }],
    }),
    await asDaemon("PUT", `/api/v1/issues/${quiet}/steps/${run}`, {
      ...identity(1, "implementer", "implementation"),
      agent: "i",
      started_at: iso(),
    }),
    await asDaemon("PUT", `/api/v1/issues/${quiet}/steps/${run}`, {
      ...identity(1, "implementer", "implementation"),
      ended_at: iso(),
      model: "m",
      result: "failed",
      returned_to: 1,
    }),
  ];
  const message = await req(
    "POST",
    `/api/v1/issues/${loud}/messages`,
    { cookie: bob },
    { body: "bob's message" }
  );
  check(
    "the dashboard seed's writes land",
    writes.every((write) => write.status === 200) && message.status < 300,
    [...writes.map((write) => write.status), message.status]
  );
  const state: Json = { keys: { loud, quiet } };
  for (const key of [quiet, loud]) state[key] = { title: (await listed(key))?.title };
  saveState(state);
}
async function browserLive(): Promise<void> {
  alice = await signIn("alice");
  const state = loadState();
  const write = await asDaemon(
    "PUT",
    `/api/v1/issues/${state.keys.quiet}/steps/${crypto.randomUUID()}`,
    { ...identity(2, "tester", "testing"), agent: "t", started_at: iso() }
  );
  check("the live step write lands", write.status === 200, write.status);
}
async function browserLoud(): Promise<void> {
  bob = await signIn("bob");
  const state = loadState();
  const message = await req(
    "POST",
    `/api/v1/issues/${state.keys.quiet}/messages`,
    { cookie: bob },
    { body: "bob, while alice's board is open" }
  );
  check("the live message lands", message.status < 300, message.status);
}

const modes: Record<string, () => Promise<void>> = {
  "await-holder": awaitHolder,
  "browser-live": browserLive,
  "browser-loud": browserLoud,
  "browser-seed": browserSeed,
  core,
  "rb-both": rbBoth,
  "rb-old": rbOld,
  "rb-seed": rbSeed,
  "rb-window": rbWindow,
  record,
  "roll-new": rollNew,
  "roll-old": rollOld,
  "roll-seed": rollSeed,
  "scope-judge": scopeJudge,
  "scope-write": scopeWrite,
  txn,
};
try {
  const run = modes[mode];
  if (!run)
    throw new Error(
      `unknown mode ${JSON.stringify(mode)}; modes: ${Object.keys(modes).join(", ")}`
    );
  await run();
} catch (error) {
  check(
    `${mode} ran to its end`,
    false,
    String(error instanceof Error ? (error.stack ?? error.message) : error)
  );
}
if (mode !== "record")
  console.log(failures === 0 ? `PASS ${mode}` : `FAIL ${mode} (${failures} failed)`);
process.exit(failures === 0 ? 0 : 1);
