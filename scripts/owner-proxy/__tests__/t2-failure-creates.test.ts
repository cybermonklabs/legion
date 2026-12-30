import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, watch, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const first = "00000000-0000-0000-0000-000000000001";
const second = "00000000-0000-0000-0000-000000000002";
const issue = "dispatch://FIXTURE-9";
const comments = "/api/v1/issues/FIXTURE-9/comments";
const artifacts = "/api/v1/projects/FIXTURE/artifacts";
const item = "dispatch://FIXTURE-1/ask/00000000-0000-0000-0000-000000000003";
const carriageReturnText = "First line\r\nSecond line\rThird line";

const dispatchFixture = `
import { appendFileSync, existsSync, readFileSync, watch, writeFileSync } from "node:fs";
import { join } from "node:path";
const dir = process.env.FIXTURE_DIR;
const journal = join(dir, "requests.jsonl");
const [command, ...args] = process.argv.slice(2);
const opt = (flag) => args.includes(flag) ? args[args.indexOf(flag) + 1] : undefined;
const comments = ${JSON.stringify(comments)};
const artifacts = ${JSON.stringify(artifacts)};
const reply = (row) => console.log(JSON.stringify(row));
const canonical = (body) => typeof body === "string" ? body.replace(/\\r\\n?/g, "\\n") : body;
const scenario = process.env.FIXTURE_CASE;
const phase = process.env.FIXTURE_PHASE;
const rows = existsSync(journal) ? readFileSync(journal, "utf8").trimEnd().split("\\n").map(JSON.parse) : [];
if (command === "api" && (opt("--method") ?? "GET") === "GET") {
  const path = opt("--path");
  appendFileSync(journal, JSON.stringify({ method: "GET", path }) + "\\n");
  const visible = ["later", "wrong-target"].includes(phase) && !["expired-missing", "typed-refusal"].includes(scenario);
  const stored = rows.find((row) => row.method === "POST" && row.path === artifacts);
  if (path === comments) {
    const planted = join(dir, "planted.json");
    const history = rows.filter((row) => row.method === "POST" && row.path === comments && !row.replay).map(({ id, body }) => ({
      id, issue_key: phase === "wrong-target" ? "OTHER-9" : "FIXTURE-9",
      artifact_id: null, body: canonical(body.body), author: { ...body.actor, proven: true },
    }));
    if (["committed-cold", "committed-overlap"].includes(scenario) && phase === "first") {
      console.error("UNAVAILABLE: first receipt read failed");
      process.exitCode = 1;
    } else {
      reply(visible ? [...history, ...(existsSync(planted) ? [JSON.parse(readFileSync(planted, "utf8"))] : [])] : []);
    }
  } else if (path.startsWith(artifacts + "/owner-proxy-record-")) {
    if (visible && stored) reply({ id: stored.id, kind: "doc", name: stored.body.name });
    else { console.error("ARTIFACT_NOT_FOUND: fixture does not expose the document yet"); process.exitCode = 1; }
  } else if (path === "/api/v1/artifacts/" + stored?.id + "/text?blocks=true") {
    reply({ markdown: stored.body.content, token: "fixture-v1", blocks: [] });
  } else {
    throw Error("Unexpected GET " + path);
  }
} else {
  const actor = { kind: "session", id: process.env.OMP_SESSION_ID };
  const [path, body] = command === "comment" && opt("--ref") === ${JSON.stringify(issue)}
    ? [comments, { body: await Bun.stdin.text(), actor }]
    : command === "artifact" && opt("--project") === "FIXTURE"
      ? [artifacts, { name: opt("--name"), content: opt("--content"), actor }]
      : [opt("--path"), JSON.parse(await Bun.stdin.text())];
  if (![comments, artifacts].includes(path)) throw Error("Unexpected POST " + path);
  const key = opt("--idempotency-key");
  const typed = args.includes("--keyed-outcome");
  if (key && !typed) throw Error("The create did not request a typed outcome");
  const previous = rows.filter((row) => row.method === "POST" && row.path === path);
  const replay = key && previous.find((row) => row.key === key);
  const id = replay?.id ?? "receipt-" + (previous.length + 1);
  appendFileSync(journal, JSON.stringify({ method: "POST", path, body, key, id, replay: !!replay }) + "\\n");
  if (replay && JSON.stringify(replay.body) !== JSON.stringify(body)) throw Error("The key was reused with a different request body");
  const loseFirst = scenario === "zero-notice-cut" || (
    !/^(zero-|crlf-|legacy-)/.test(scenario) && !["budget", "overlap"].includes(scenario)
  );
  if (scenario === "typed-refusal") {
    reply({ status: "refused", code: "FORBIDDEN" });
    process.exitCode = 1;
  } else if (scenario === "committed-cold") {
    reply({ status: "committed_no_receipt" });
  } else if (scenario === "committed-overlap") {
    if (phase === "first") {
      const release = Promise.withResolvers();
      const signal = AbortSignal.timeout(12_000);
      const watcher = watch(dir, { signal }, (_event, filename) => {
        if (filename === "release-commit") release.resolve();
      });
      signal.addEventListener("abort", () => release.reject(Error("The overlapping caller did not finish")), { once: true });
      try {
        writeFileSync(join(dir, "commit-ready"), "");
        if (!existsSync(join(dir, "release-commit"))) await release.promise;
      } finally {
        watcher.close();
      }
      reply({ status: "committed_no_receipt" });
    } else {
      reply({ status: "refused", code: "TRANSACTION_TIMEOUT" });
      process.exitCode = 1;
    }
  } else if (previous.length === 0 && loseFirst) {
    console.error("The create committed before the response was lost");
    process.exitCode = 1;
  } else if (process.env.FIXTURE_CASE === "committed") {
    reply({ status: "committed_no_receipt" });
  } else if (process.env.FIXTURE_CASE === "in-flight") {
    reply({ status: "in_flight" });
  } else {
    const receipt = path === comments
      ? { id, body: canonical(body.body) }
      : { id, ...body, kind: "doc" };
    reply(typed ? { status: replay ? "replayed" : "created", receipt } : receipt);
  }
}
`;

const probe = `
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { captureCommand } from ${JSON.stringify(`${lib}commands.ts`)};
import { claimReportPost } from ${JSON.stringify(`${lib}report-post-budget.ts`)};
import { dispatchBackend } from ${JSON.stringify(`${lib}ledger-dispatch.ts`)};
import { openLedger } from ${JSON.stringify(`${lib}ledger.ts`)};
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${lib}failure-delivery.ts`)};
import { deliverFailure, reportUsingLedger } from ${JSON.stringify(`${lib}failure-report.ts`)};
import { pendingReports, retryWakeReports, sendWakeReport } from ${JSON.stringify(`${lib}wake-reports.ts`)};
import { WakeState } from ${JSON.stringify(`${lib}wake-state.ts`)};
const scenario = process.env.FIXTURE_CASE;
const ledgerPath = process.env.FIXTURE_DIR + "/ledger.md";
const config = { owner: { email: "owner@example.com", github: "example-owner" }, ledger: ledgerPath, report_to: ${JSON.stringify(issue)} };
const ledger = openLedger(ledgerPath);
const fiveMinutes = 5 * 60_000;
let now = Number(process.env.FIXTURE_CLOCK ?? Math.floor(Date.now() / fiveMinutes) * fiveMinutes + 1000);
Date.now = () => now;
const at = new Date(now).toISOString();
const failure = { type: "missed_event", kind: "questions", at, item: ${JSON.stringify(item)}, key: "missed-event-3", message: "The fixture item missed its event." };
const stateDir = join(process.env.XDG_STATE_HOME, "legion", "owner-proxy");
const append = (fields) => {
  const session = process.env.OMP_SESSION_ID;
  return ledger.append(newEntry({ ...fields, at: new Date(++now).toISOString(), session, actor: session }));
};
const wakeReports = async () => retryWakeReports(new WakeState({
  now: new Date(now), records: await ledger.readDays(), config, sources: [], alwaysAsk: [],
  append,
  report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
}));
if (["budget", "artifact", "batch-omit", "overlap"].includes(scenario)) {
  for (let count = 0; count < 3; count++) {
    const claim = await claimReportPost({ destination: ${JSON.stringify(issue)} });
    if (!claim.sent) throw Error("The test could not fill the report budget");
  }
}
if (["committed-cold", "committed-overlap"].includes(scenario)) {
  if (process.env.FIXTURE_PHASE !== "later") {
    const before = await reportUsingLedger(config, failure, undefined, ledger);
    console.log(JSON.stringify({ before }));
  } else {
    await wakeReports();
    console.log(JSON.stringify({ records: await ledger.readDays() }));
  }
} else if (scenario.startsWith("legacy-")) {
  const owner = config.owner.github;
  const destination = config.report_to;
  const log = [];
  for (const suffix of ["matched", "ambiguous", "foreign", "confirmed"]) {
    const original = { ...failure, key: suffix, item: failure.item + "-" + suffix, session: process.env.OMP_SESSION_ID };
    const omitted = await append({
      type: "report", kind: "proxy", state: "reported", failure_at: original.at,
      failure_type: original.type, failure_kind: original.kind, failure_item: original.item, failure_session: original.session,
      failure_key: original.key, attempted_key: original.key, owner_delivered: false, delivery_route: "local",
      delivery_errors: [], delivery_pending: [], delivery_omitted: true,
    });
    if (suffix === "ambiguous") {
      for (const message of ["private ambiguous one", "private ambiguous two"]) {
        log.push(JSON.stringify({ type: "report", owner, destination, failure: { ...original, message } }));
      }
    } else {
      log.push(JSON.stringify({
        type: "report", owner: suffix === "foreign" ? "different-owner" : owner,
        destination, failure: { ...original, message: suffix + " original diagnostic" },
      }));
    }
    if (suffix === "confirmed") {
      await append({
        ...omitted, id: undefined, type: "report", report_retry_of: omitted.id, owner_delivered: true,
        owner_receipt: "earlier-receipt", delivery_pending: [], delivery_omitted: false,
      });
    }
  }
  if (scenario === "legacy-damaged") log.splice(1, 0, "PRIVATE_MALFORMED_REPORT_LINE");
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  const logPath = join(stateDir, "reports.jsonl");
  await Bun.write(logPath, log.join("\\n") + "\\n");
  await wakeReports();
  await wakeReports();
  console.log(JSON.stringify({ records: await ledger.readDays(), log: await Bun.file(logPath).text() }));
} else if (scenario === "crlf-new") {
  const before = await reportUsingLedger(config, { ...failure, message: ${JSON.stringify(carriageReturnText)} }, undefined, ledger);
  console.log(JSON.stringify({ before }));
} else if (scenario === "crlf-older") {
  const key = "fixture-old-carriage-return";
  const body = ${JSON.stringify(carriageReturnText)};
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  const saved = {
    type: "dispatch_create_attempt", origin: process.env.DISPATCH_URL, path: ${JSON.stringify(comments)}, key,
    session: process.env.OMP_SESSION_ID, body: { body: body + "\\n\\n<!-- owner-proxy-report:" + key + " -->" },
  };
  await Bun.write(join(stateDir, "reports.jsonl.dispatch-creates.jsonl"), JSON.stringify(saved) + "\\n");
  const delivery = { channel: "comment", issue: config.report_to, key, body };
  const captured = async () => sendFailure(delivery).catch((error) => ({ name: error.name, message: error.message }));
  const before = await captured();
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  const after = await captured();
  now += 23 * 60 * 60_000;
  process.env.FIXTURE_PHASE = "wrong-target";
  const wrongTarget = await captured();
  process.env.FIXTURE_PHASE = "later";
  const expired = await captured();
  console.log(JSON.stringify({ before, after, expired, wrongTarget }));
} else if (scenario === "typed-refusal") {
  const before = await deliverFailure(config, failure, undefined, sendFailure);
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  now += fiveMinutes;
  await wakeReports();
  now += 23 * 60 * 60_000;
  await wakeReports();
  console.log(JSON.stringify({ before, records: await ledger.readDays() }));
} else if (scenario.startsWith("unreadable-attempt-")) {
  const path = ${JSON.stringify(comments)};
  const entry = {
    origin: process.env.DISPATCH_URL, path, key: "unrelated-fixture-key",
    type: scenario.endsWith("type") ? "dispatch_create_unreadable" : "dispatch_create_started",
    at: now,
  };
  if (scenario.endsWith("identity")) delete entry.path;
  await mkdir(stateDir, { recursive: true, mode: 0o700 });
  await Bun.write(join(stateDir, "reports.jsonl.dispatch-creates.jsonl"), JSON.stringify(entry) + "\\n");
  const delivery = { channel: "comment", issue: config.report_to, key: "fixture-other-key", body: failure.message };
  const before = await sendFailure(delivery).catch((error) => ({ message: error.message }));
  console.log(JSON.stringify({ before }));
} else if (scenario === "artifact") {
  const unrelated = await captureCommand(
    ["dispatch", "api", "--path", ${JSON.stringify(artifacts)}, "--method", "POST", "--idempotency-key", "ordinary-artifact", "--keyed-outcome", "--body-file", "-"],
    { timeoutMs: 30000, stdin: JSON.stringify({ name: "other.md", content: "not a ledger day" }) }
  );
  const backend = dispatchBackend("dispatch://FIXTURE");
  const day = at.slice(0, 10);
  const snapshot = await backend.read(day);
  const before = await backend.insert(snapshot, day, "proxy", "fixture row");
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  process.env.FIXTURE_PHASE = "later";
  const after = await backend.insert(snapshot, day, "proxy", "fixture row");
  now += 23 * 60 * 60_000;
  const expired = await backend.insert(snapshot, day, "proxy", "fixture row");
  console.log(JSON.stringify({ day, before, after, expired, unrelated }));
} else if (scenario === "batch-omit") {
  const attempts = [];
  for (const index of [1, 2, 3, 4]) {
    attempts.push(await reportUsingLedger(config, {
      ...failure, item: failure.item + "-" + index, key: "unique-failure-" + index,
    }, undefined, ledger));
  }
  console.log(JSON.stringify(attempts));
} else if (scenario === "overlap") {
  const session = process.env.OMP_SESSION_ID;
  const paused = Promise.withResolvers();
  const release = Promise.withResolvers();
  const append = (fields) => ledger.append(newEntry({
    ...fields, at: new Date(now).toISOString(), session, actor: session,
  }));
  const runtime = {
    now: new Date(now),
    sources: [],
    config,
    alwaysAsk: [],
    append,
    report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
  };
  const older = new WakeState({
    ...runtime,
    records: [],
    async append(fields) {
      if (!fields.delivery_omitted) throw Error("The old wake did not omit the report");
      paused.resolve();
      await release.promise;
      return append(fields);
    },
  });
  const delayed = sendWakeReport(older, failure);
  try {
    await Promise.race([paused.promise, delayed]);
    now += fiveMinutes;
    await retryWakeReports(new WakeState({ ...runtime, records: await ledger.readDays() }));
  } finally {
    ++now;
    release.resolve();
    await delayed;
  }
  const records = await ledger.readDays();
  await retryWakeReports(new WakeState({ ...runtime, records }));
  console.log(JSON.stringify({
    before: records,
    after: [...pendingReports(records)],
    reversed: [...pendingReports([...records].reverse())],
  }));
} else if (scenario.startsWith("zero-")) {
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const command = Array.isArray(args[0]) ? args[0] : args[0].cmd;
    if (command[0] === "dispatch" && command.includes(${JSON.stringify(comments)}) && command.includes("POST")) {
      throw Error("Fixture stops after beforeSpawn and before a process can send the POST");
    }
    return Reflect.apply(spawn, Bun, args);
  };
  let before;
  try {
    before = await reportUsingLedger(config, failure, undefined, ledger);
  } finally {
    Bun.spawn = spawn;
  }
  const stateDir = join(process.env.XDG_STATE_HOME, "legion", "owner-proxy");
  const journal = await Bun.file(join(stateDir, "reports.jsonl.dispatch-creates.jsonl")).text();
  const entries = journal.trimEnd().split("\\n").map(JSON.parse);
  const original = entries.find(({ type }) => type === "dispatch_create_attempt");
  if (!entries.some(({ type, key }) => type === "dispatch_create_started" && key === original.key)) {
    throw Error("The fixture cut did not leave a beforeSpawn checkpoint");
  }
  const requests = Bun.file(join(process.env.FIXTURE_DIR, "requests.jsonl"));
  const preSend = await requests.exists() ? (await requests.text()).trimEnd().split("\\n").map(JSON.parse) : [];
  const firstPosts = preSend.filter(({ method }) => method === "POST").length;
  const session = ${JSON.stringify(second)};
  process.env.OMP_SESSION_ID = session;
  process.env.FIXTURE_PHASE = scenario === "zero-notice-cut" ? "hidden" : "later";
  if (scenario !== "zero-within") now += 23 * 60 * 60_000;
  if (scenario.startsWith("zero-planted-")) {
    await Bun.write(join(process.env.FIXTURE_DIR, "planted.json"), JSON.stringify({
      id: "planted-receipt",
      issue_key: "FIXTURE-9",
      artifact_id: null,
      body: original.body.body,
      actor: { kind: "session", id: original.session },
      author: {
        kind: "session",
        id: scenario === "zero-planted-exact" ? original.session : session,
        proven: true,
      },
    }));
  }
  const wake = async () => retryWakeReports(new WakeState({
    now: new Date(now),
    records: await ledger.readDays(),
    sources: [],
    config,
    alwaysAsk: [],
    append: (fields) => ledger.append(newEntry({ ...fields, at: new Date(++now).toISOString(), session, actor: session })),
    report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
  }));
  await wake();
  await wake();
  const records = await ledger.readDays();
  console.log(JSON.stringify({ before, records, firstPosts, originalKey: original.key }));
} else if (scenario.startsWith("batch-") || scenario.startsWith("ordinary-")) {
  if (scenario === "ordinary-cutover") config.report_to = "dispatch://OTHER-9";
  const session = process.env.OMP_SESSION_ID;
  const state = new WakeState({
    now: new Date(now),
    records: await ledger.readDays(),
    sources: [],
    config,
    alwaysAsk: [],
    append: (fields) => ledger.append(newEntry({ ...fields, session, actor: session })),
    async report(failure, previous) {
      const attempt = await deliverFailure(config, failure, undefined, sendFailure, previous);
      if (scenario === "batch-cut" || scenario === "ordinary-cut") process.exit(92);
      return attempt;
    },
  });
  if (scenario === "ordinary-cut") await sendWakeReport(state, failure);
  else await retryWakeReports(state);
  console.log(JSON.stringify({ pending: [...pendingReports(await ledger.readDays())], records: await ledger.readDays() }));
} else {
  const before = await reportUsingLedger(config, failure, undefined, ledger);
  const [saved] = pendingReports(await ledger.readDays());
  process.env.OMP_SESSION_ID = ${JSON.stringify(second)};
  process.env.FIXTURE_PHASE = "later";
  if (scenario === "budget") now += 25 * 60 * 60_000;
  if (scenario.startsWith("expired")) now += 23 * 60 * 60_000;
  if (scenario === "comment") {
    saved.failure.message = "A later wake rendered a different description.";
    config.report_to = "dispatch://OTHER-9";
    config.owner.email = "replacement@example.com";
  }
  const after = saved && await reportUsingLedger(config, saved.failure, undefined, ledger, saved.previous, saved.retryOf);
  console.log(JSON.stringify({ before, after, saved }));
}
`;

interface DispatchRequest {
  method: string;
  path: string;
  key?: string;
  id?: string;
  replay?: boolean;
  body?: { actor?: { kind: string; id: string }; body?: string; content?: string; name?: string };
}

function fixture(dir: string, scenario: string) {
  writeFileSync(join(dir, "dispatch.ts"), dispatchFixture);
  writeFileSync(join(dir, "probe.ts"), probe);
  writeFileSync(
    join(dir, "dispatch"),
    '#!/bin/sh\nexec "$FIXTURE_BUN" "$FIXTURE_DIR/dispatch.ts" "$@"\n',
    { mode: 0o700 }
  );
  return {
    env: {
      ...attestDispatchFixture(dir, "http://127.0.0.1:32579"),
      FIXTURE_DIR: dir,
      FIXTURE_BUN: process.execPath,
      FIXTURE_CASE: scenario,
      PATH: `${dir}:${process.env.PATH}`,
      XDG_STATE_HOME: join(dir, "state"),
      OMP_SESSION_ID: first,
    },
    requests(): DispatchRequest[] {
      const path = join(dir, "requests.jsonl");
      return existsSync(path)
        ? readFileSync(path, "utf8")
            .trimEnd()
            .split("\n")
            .map((line) => JSON.parse(line))
        : [];
    },
  };
}

function run(scenario: string) {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-failure-create-"));
  try {
    const { env, requests } = fixture(dir, scenario);
    const result = Bun.spawnSync([process.execPath, join(dir, "probe.ts")], { env });
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    return { ...JSON.parse(result.stdout.toString()), requests: requests() } as {
      before: unknown;
      after?: unknown;
      reversed?: unknown;
      unrelated?: unknown;
      expired?: unknown;
      log?: string;
      wrongTarget?: unknown;
      saved?: unknown;
      records?: unknown[];
      firstPosts?: number;
      originalKey?: string;
      day?: string;
      requests: DispatchRequest[];
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

function expectSingleCreateAcrossRetry(posts: DispatchRequest[]) {
  expect(posts).toHaveLength(2);
  expect(posts[0]?.key).toBeTruthy();
  expect(posts[1]).toMatchObject({ key: posts[0]?.key, id: "receipt-1", replay: true });
  expect(posts[1]?.body).toEqual(posts[0]?.body);
  expect(posts[0]?.body?.actor).toEqual({ kind: "session", id: first });
}

test("a new session replays a lost failure-comment response using the original request", () => {
  const { before, after, requests } = run("comment");
  expect(before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
  expectSingleCreateAcrossRetry(requests.filter(({ method }) => method === "POST"));
  expect(after).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] });
});

test("only a typed project-day create can retry outside the shared post budget", () => {
  const { day, before, after, expired, unrelated, requests } = run("artifact");
  expect(unrelated).toMatchObject({ dispatchPostOmitted: true });
  expect(before).toMatchObject({ status: "ambiguous" });
  expect(after).toEqual({ status: "stale" });
  expectSingleCreateAcrossRetry(requests.filter(({ method }) => method === "POST"));
  expect(requests.find(({ method }) => method === "POST")?.body).toMatchObject({
    name: `owner-proxy-record-${day}.md`,
    content: `# Owner proxy record ${day}\n`,
  });
  expect(expired).toEqual({ status: "stale" });
});

test.each(["expired-present", "expired-missing"])(
  "an expired failure comment uses only read-back for the original (%s)",
  (scenario) => {
    const { after, requests } = run(scenario);
    const posts = requests.filter(({ method }) => method === "POST");
    const original = posts[0];
    expect(original?.key).toBeTruthy();
    expect(posts.filter(({ key }) => key === original?.key)).toHaveLength(1);
    if (scenario === "expired-missing") {
      expect(posts).toHaveLength(2);
      expect(posts[1]?.body?.body).toContain("could not confirm");
    } else {
      expect(posts).toHaveLength(1);
    }
    expect(requests).toContainEqual({ method: "GET", path: comments });
    expect(after).toMatchObject(
      scenario === "expired-present"
        ? { ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] }
        : { ownerDelivered: false, ownerUnknown: true, pending: ["owner"] }
    );
  }
);

test.each([undefined, "FIXTURE"])(
  "startup requires a report issue when report_project is %s",
  (project) => {
    const dir = mkdtempSync(join(tmpdir(), "owner-proxy-failure-start-"));
    try {
      const { env } = fixture(dir, "startup");
      const config = join(dir, "config.yaml");
      const ledger = join(dir, "ledger.md");
      writeFileSync(
        config,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "example-owner" },
          model: "example-model",
          ledger,
          report_project: project,
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );
      const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
        .pathname;
      const result = Bun.spawnSync([process.execPath, cli, "start", "--config", config], { env });
      expect(result.exitCode).not.toBe(0);
      expect(JSON.parse(result.stdout.toString())).toMatchObject({
        error: expect.stringMatching(/report_to.*Dispatch issue/i),
      });
      expect(existsSync(ledger)).toBe(false);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
);

test("a budget-omitted failure keeps its item and starts its replay clock at admission", () => {
  const { before, saved, after, requests } = run("budget");
  expect(before).toMatchObject({ ownerOmitted: true, ownerDelivered: false, pending: ["owner"] });
  expect(saved).toMatchObject({ failure: { item, message: "The fixture item missed its event." } });
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(1);
  expect(posts[0]?.body?.body).toContain(item);
  expect(after).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] });
});

test.each(["committed", "in-flight"])(
  "a %s outcome keeps the original key and requires a receipt",
  (scenario) => {
    const { after, requests } = run(scenario);
    expectSingleCreateAcrossRetry(requests.filter(({ method }) => method === "POST"));
    expect(after).toMatchObject(
      scenario === "committed"
        ? { ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] }
        : { ownerDelivered: false, pending: ["owner"] }
    );
  }
);

test("a committed comment with a failed receipt read stays read-only across a cold retry", () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-committed-cold-"));
  try {
    const { env, requests } = fixture(dir, "committed-cold");
    const command = [process.execPath, join(dir, "probe.ts")];
    const time = Math.floor(Date.now() / (5 * 60_000)) * 5 * 60_000 + 1000;
    const invoke = (phase: "first" | "later", session: string, clock: number) => {
      const result = Bun.spawnSync(command, {
        env: { ...env, FIXTURE_PHASE: phase, OMP_SESSION_ID: session, FIXTURE_CLOCK: `${clock}` },
      });
      expect(result.exitCode, result.stderr.toString()).toBe(0);
      return JSON.parse(result.stdout.toString());
    };
    const { before } = invoke("first", first, time);
    expect(before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    expect(requests().map(({ method }) => method)).toEqual(["POST", "GET"]);
    const { records } = invoke("later", second, time + 5 * 60_000);
    expect(requests().map(({ method }) => method)).toEqual(["POST", "GET", "GET"]);
    expect(records.at(-1)).toMatchObject({ owner_delivered: true, owner_receipt: "receipt-1" });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// SLOW(>=2s): The contender waits for the production lock acquisition deadline.
test("overlapping failure comments cannot record a refusal ahead of a known commit", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-committed-overlap-"));
  const { env, requests } = fixture(dir, "committed-overlap");
  const command = [process.execPath, join(dir, "probe.ts")];
  const time = Math.floor(Date.now() / (5 * 60_000)) * 5 * 60_000 + 1000;
  const release = join(dir, "release-commit");
  const ready = Promise.withResolvers<void>();
  const signal = AbortSignal.timeout(5_000);
  const watcher = watch(dir, { signal }, (_event, filename) => {
    if (filename === "commit-ready") ready.resolve();
  });
  signal.addEventListener("abort", () => ready.reject(new Error("The first POST did not start")), {
    once: true,
  });
  const original = Bun.spawn(command, {
    env: { ...env, FIXTURE_PHASE: "first", FIXTURE_CLOCK: `${time}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    await ready.promise;
    watcher.close();
    expect(requests().map(({ method }) => method)).toEqual(["POST"]);
    const contender = Bun.spawnSync(command, {
      env: { ...env, FIXTURE_PHASE: "contender", OMP_SESSION_ID: second, FIXTURE_CLOCK: `${time}` },
    });
    expect(contender.exitCode, contender.stderr.toString()).toBe(0);
    writeFileSync(release, "");
    const [status, out, err] = await Promise.all([
      original.exited,
      new Response(original.stdout).text(),
      new Response(original.stderr).text(),
    ]);
    expect(status, err).toBe(0);
    expect(requests().map(({ method }) => method)).toEqual(["POST", "GET"]);
    expect(JSON.parse(out).before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    const later = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_PHASE: "later",
        OMP_SESSION_ID: second,
        FIXTURE_CLOCK: `${time + 5 * 60_000}`,
      },
    });
    expect(later.exitCode, later.stderr.toString()).toBe(0);
    expect(requests().map(({ method }) => method)).toEqual(["POST", "GET", "GET"]);
    expect(JSON.parse(later.stdout.toString()).records.at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: "receipt-1",
    });
  } finally {
    watcher.close();
    if (original.exitCode === null) {
      writeFileSync(release, "");
      original.kill();
    }
    await original.exited;
    rmSync(dir, { recursive: true, force: true });
  }
}, 15_000);

test("the next report post names four omitted items and survives a restart after a lost response", () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-failure-batch-"));
  try {
    const { env, requests } = fixture(dir, "batch-omit");
    const command = [process.execPath, join(dir, "probe.ts")];
    const interval = 5 * 60_000;
    const pinned = Math.floor(Date.now() / interval) * interval + 1000;
    const omitted = Bun.spawnSync(command, { env: { ...env, FIXTURE_CLOCK: `${pinned}` } });
    expect(omitted.exitCode, omitted.stderr.toString()).toBe(0);
    expect(JSON.parse(omitted.stdout.toString())).toEqual(
      Array.from({ length: 4 }, () =>
        expect.objectContaining({ pending: ["owner"], ownerOmitted: true })
      )
    );
    expect(requests()).toEqual([]);
    const cut = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_CASE: "batch-cut",
        FIXTURE_CLOCK: `${pinned + interval}`,
      },
    });
    expect(cut.exitCode, cut.stderr.toString()).toBe(92);
    const sent = requests().filter(({ method }) => method === "POST");
    expect(sent).toHaveLength(1);
    for (const index of [1, 2, 3, 4]) expect(sent[0]?.body?.body).toContain(`${item}-${index}`);
    const resumed = Bun.spawnSync(command, {
      env: {
        ...env,
        FIXTURE_CASE: "batch-resume",
        FIXTURE_PHASE: "later",
        FIXTURE_CLOCK: `${pinned + interval}`,
        OMP_SESSION_ID: second,
      },
    });
    expect(resumed.exitCode, resumed.stderr.toString()).toBe(0);
    expectSingleCreateAcrossRetry(requests().filter(({ method }) => method === "POST"));
    const { pending, records } = JSON.parse(resumed.stdout.toString());
    expect(pending).toEqual([]);
    expect(records.at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: "receipt-1",
      report_batch_members: expect.arrayContaining(
        records.slice(0, 4).map(({ id }: { id: string }) => id)
      ),
    });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("an ordinary failure survives a lost result before the ledger can record it", () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-failure-cut-"));
  try {
    const { env, requests } = fixture(dir, "ordinary-cut");
    const command = [process.execPath, join(dir, "probe.ts")];
    const interval = 5 * 60_000;
    const pinned = Math.floor(Date.now() / interval) * interval + 1000;
    const cut = Bun.spawnSync(command, { env: { ...env, FIXTURE_CLOCK: `${pinned}` } });
    expect(cut.exitCode, cut.stderr.toString()).toBe(92);
    const original = requests();
    expect(original.filter(({ method }) => method === "POST")).toHaveLength(1);
    const nextEnv = {
      ...env,
      FIXTURE_CLOCK: `${pinned + interval}`,
      FIXTURE_PHASE: "later",
      OMP_SESSION_ID: second,
    };
    const cutover = Bun.spawnSync(command, {
      env: { ...nextEnv, FIXTURE_CASE: "ordinary-cutover" },
    });
    expect(cutover.exitCode, cutover.stderr.toString()).toBe(0);
    expect(JSON.parse(cutover.stdout.toString()).records).toEqual([]);
    expect(requests()).toEqual(original);
    const resumed = Bun.spawnSync(command, {
      env: { ...nextEnv, FIXTURE_CASE: "ordinary-resume" },
    });
    expect(resumed.exitCode, resumed.stderr.toString()).toBe(0);
    expectSingleCreateAcrossRetry(requests().filter(({ method }) => method === "POST"));
    expect(JSON.parse(resumed.stdout.toString()).records).toMatchObject([
      {
        failure_item: item,
        owner_delivered: true,
        owner_receipt: "receipt-1",
        delivery_pending: [],
      },
    ]);
    const settled = requests();
    const again = Bun.spawnSync(command, { env: { ...nextEnv, FIXTURE_CASE: "ordinary-resume" } });
    expect(again.exitCode, again.stderr.toString()).toBe(0);
    expect(requests()).toEqual(settled);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("an overlapping wake's receipt supersedes the late omission of the same report", () => {
  const { before, after, reversed, requests } = run("overlap");
  expect(before).toMatchObject([
    { owner_delivered: true, owner_receipt: "receipt-1", failure_item: item },
    { owner_delivered: false, delivery_omitted: true, failure_item: item },
  ]);
  expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  expect(after).toEqual([]);
  expect(reversed).toEqual([]);
});

test("a zero-send checkpoint inside the replay window makes one original POST", () => {
  const { firstPosts, originalKey, records, requests } = run("zero-within");
  expect(firstPosts).toBe(0);
  expect(originalKey).toBeTruthy();
  expect(requests.filter(({ method }) => method === "POST")).toMatchObject([
    { key: originalKey, id: "receipt-1", replay: false, body: { actor: { id: first } } },
  ]);
  const confirmed = records?.filter(
    (row) =>
      field(row, "type") === "report" &&
      field(row, "delivery_key") === originalKey &&
      field(row, "owner_receipt") === "receipt-1"
  );
  expect(confirmed).toMatchObject([{ owner_delivered: true, owner_receipt: "receipt-1" }]);
});

test.each(["zero-expired", "zero-planted-wrong", "zero-notice-cut"])(
  "an expired zero-send checkpoint retains its unknown original and posts one distinct notice (%s)",
  (scenario) => {
    const { firstPosts, originalKey, records, requests } = run(scenario);
    expect(firstPosts).toBe(0);
    expect(originalKey).toBeTruthy();
    const posts = requests.filter(({ method }) => method === "POST");
    expect(posts.filter(({ key }) => key === originalKey)).toEqual([]);
    const notices = posts.filter(({ replay }) => !replay);
    expect(notices).toHaveLength(1);
    expect(notices[0]?.key).toBeTruthy();
    expect(notices[0]?.body?.body).toContain("could not confirm");
    const unknown = records?.filter(
      (row) =>
        field(row, "type") === "report" &&
        field(row, "delivery_key") === originalKey &&
        field(row, "state") === "unknown"
    );
    expect(unknown).toMatchObject([{ owner_delivered: false, delivery_pending: ["owner"] }]);
    if (scenario === "zero-notice-cut") {
      expect(posts).toHaveLength(2);
      expect(posts[1]).toMatchObject({ key: posts[0]?.key, id: posts[0]?.id, replay: true });
      expect(posts[1]?.body).toEqual(posts[0]?.body);
    } else {
      expect(posts).toHaveLength(1);
    }
  }
);

test("an expired zero-send checkpoint joins a planted receipt by its writing session", () => {
  const { firstPosts, originalKey, records, requests } = run("zero-planted-exact");
  expect(firstPosts).toBe(0);
  expect(requests.filter(({ method }) => method === "POST")).toEqual([]);
  const confirmed = records?.filter(
    (row) =>
      field(row, "type") === "report" &&
      field(row, "delivery_key") === originalKey &&
      field(row, "owner_receipt") === "planted-receipt"
  );
  expect(confirmed).toMatchObject([{ owner_delivered: true, delivery_pending: [] }]);
});

test.each(["legacy-omission", "legacy-damaged"])(
  "base-shaped budget omissions reach the owner with scoped text or structured details (%s)",
  (scenario) => {
    const { requests, log } = run(scenario);
    const posts = requests.filter(({ method }) => method === "POST");
    const [batch] = posts.filter(({ body }) => body?.body?.includes(`${item}-matched`));
    expect(batch?.body?.body).toContain("matched original diagnostic");
    expect(batch?.body?.body).toContain(`${item}-ambiguous`);
    expect(batch?.body?.body).toContain(`${item}-foreign`);
    expect(batch?.body?.body).not.toContain("private ambiguous");
    expect(batch?.body?.body).not.toContain("foreign original diagnostic");
    expect(posts.some(({ body }) => body?.body?.includes(`${item}-confirmed`))).toBe(false);
    if (scenario === "legacy-damaged") {
      const notices = posts.filter(({ body }) => body?.body?.includes("reports.jsonl"));
      expect(notices).toHaveLength(1);
      expect(notices[0]?.body?.body).toMatch(/line 2\b/);
      expect(notices[0]?.body?.body).not.toContain("PRIVATE_MALFORMED_REPORT_LINE");
      expect(log).toContain("PRIVATE_MALFORMED_REPORT_LINE");
    } else {
      expect(posts).toHaveLength(1);
    }
  }
);

test("new carriage returns are normalized before the keyed comment is sent", () => {
  const { before, requests } = run("crlf-new");
  const posts = requests.filter(({ method }) => method === "POST");
  expect(posts).toHaveLength(1);
  expect(posts[0]?.body?.body).toContain("First line\nSecond line\nThird line");
  expect(posts[0]?.body?.body).not.toContain("\r");
  expect(before).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1" });
});

test("older carriage returns replay unchanged and use normalized scoped receipts", () => {
  const { before, after, expired, wrongTarget, requests } = run("crlf-older");
  const posts = requests.filter(({ method }) => method === "POST");
  expectSingleCreateAcrossRetry(posts);
  expect(posts[0]?.body?.body).toBe(
    `${carriageReturnText}\n\n<!-- owner-proxy-report:fixture-old-carriage-return -->`
  );
  expect(before).toBe("receipt-1");
  expect(after).toBe("receipt-1");
  expect(expired).toBe("receipt-1");
  expect(wrongTarget).toMatchObject({ name: "DispatchCreateUnknown" });
});

test("a definitive native refusal persists without further POSTs, read-back, or an unknown notice", () => {
  const { before, records, requests } = run("typed-refusal");
  expect(requests).toMatchObject([{ method: "POST", path: comments }]);
  expect(before).toMatchObject({ ownerDelivered: false, pending: [], refusalCode: "FORBIDDEN" });
  expect(records).toMatchObject([
    { type: "report", state: "refused", delivery_pending: [], delivery_refusal_code: "FORBIDDEN" },
  ]);
});

test.each(["unreadable-attempt-type", "unreadable-attempt-identity"])(
  "a syntactically valid but unreadable create checkpoint blocks new POSTs (%s)",
  (scenario) => {
    const { before, requests } = run(scenario);
    expect(requests).toEqual([]);
    expect(before).toMatchObject({ message: expect.stringMatching(/invalid.*dispatch create/i) });
  }
);
