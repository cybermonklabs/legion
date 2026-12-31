import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const first = "00000000-0000-0000-0000-000000000001";
const second = "00000000-0000-0000-0000-000000000002";
const issue = "dispatch://FIXTURE-9";
const comments = "/api/v1/issues/FIXTURE-9/comments";
const artifacts = "/api/v1/projects/FIXTURE/artifacts";
const item = "dispatch://FIXTURE-1/ask/00000000-0000-0000-0000-000000000003";

const dispatchFixture = `
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
const dir = process.env.FIXTURE_DIR;
const journal = join(dir, "requests.jsonl");
const [command, ...args] = process.argv.slice(2);
const opt = (flag) => args.includes(flag) ? args[args.indexOf(flag) + 1] : undefined;
const comments = ${JSON.stringify(comments)};
const artifacts = ${JSON.stringify(artifacts)};
const reply = (row) => console.log(JSON.stringify(row));
const scenario = process.env.FIXTURE_CASE;
const knownCommit = scenario.startsWith("known-commit-");
const directCommit = scenario.startsWith("typed-commit-");
const original = (body) => body.body.startsWith("Owner proxy reported missed_event ");
const rows = existsSync(journal) ? readFileSync(journal, "utf8").trimEnd().split("\\n").map(JSON.parse) : [];
if (command === "api" && (opt("--method") ?? "GET") === "GET") {
  const path = opt("--path");
  appendFileSync(journal, JSON.stringify({ method: "GET", path }) + "\\n");
  const phase = process.env.FIXTURE_PHASE;
  const visible = ["later", "confirmed"].includes(phase) && scenario !== "expired-missing";
  const stored = rows.find((row) => row.method === "POST" && row.path === artifacts);
  if (path === comments) {
    const wrongAuthor = (!visible && scenario === "known-commit-wrong-author") ||
      (directCommit && phase !== "confirmed");
    reply(visible || wrongAuthor ? rows
      .filter((row) => row.method === "POST" && row.path === comments && !row.replay)
      .map(({ id, body }) => ({
        id, body: body.body, issue_key: "FIXTURE-9", artifact_id: null,
        author: {
          ...body.actor,
          id: wrongAuthor && original(body) ? ${JSON.stringify(second)} : body.actor.id,
          proven: true,
        },
      })) : []);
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
  if (directCommit && path === comments && original(body) &&
      (scenario === "typed-commit-created" || replay)) {
    reply({
      status: replay ? "replayed" : "created",
      receipt: {
        id, body: body.body, issue_key: "FIXTURE-9", artifact_id: null,
        author: { kind: "session", id: ${JSON.stringify(second)}, proven: true },
      },
    });
  } else if (knownCommit && path === comments && original(body)) {
    reply({ status: "committed_no_receipt" });
  } else if (previous.length === 0 && scenario !== "budget") {
    console.error("The create committed before the response was lost");
    process.exitCode = 1;
  } else if (process.env.FIXTURE_CASE === "committed") {
    reply({ status: "committed_no_receipt" });
  } else if (process.env.FIXTURE_CASE === "in-flight") {
    reply({ status: "in_flight" });
  } else {
    const receipt = { id, ...body, ...(path === artifacts && { kind: "doc" }) };
    reply(typed ? { status: replay ? "replayed" : "created", receipt } : receipt);
  }
}
`;

const probe = `
import { captureCommand } from ${JSON.stringify(`${lib}commands.ts`)};
import { claimReportPost } from ${JSON.stringify(`${lib}report-post-budget.ts`)};
import { dispatchBackend } from ${JSON.stringify(`${lib}ledger-dispatch.ts`)};
import { openLedger } from ${JSON.stringify(`${lib}ledger.ts`)};
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${lib}failure-delivery.ts`)};
import { deliverFailure, reportUsingLedger } from ${JSON.stringify(`${lib}failure-report.ts`)};
import { runReportPath } from ${JSON.stringify(`${lib}run-report-file.ts`)};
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
if (["budget", "artifact", "batch-omit"].includes(scenario)) {
  for (let count = 0; count < 3; count++) {
    const claim = await claimReportPost({ destination: ${JSON.stringify(issue)} });
    if (!claim.sent) throw Error("The test could not fill the report budget");
  }
}
if (scenario === "artifact") {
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
  if (scenario.startsWith("typed-commit-")) {
    const original = [...pendingReports(await ledger.readDays())].find(({ failure }) => failure.type === "missed_event");
    process.env.FIXTURE_PHASE = "confirmed";
    const recovered = original && await reportUsingLedger(
      config, original.failure, undefined, ledger, original.previous, original.retryOf
    );
    const entries = async (path) => {
      const file = Bun.file(path);
      return await file.exists() ? (await file.text()).trim().split("\\n").filter(Boolean).map(JSON.parse) : [];
    };
    console.log(JSON.stringify({
      before, after, recovered,
      createJournal: await entries(runReportPath() + ".dispatch-creates.jsonl"),
      reportJournal: await entries(runReportPath()),
    }));
  } else {
    console.log(JSON.stringify({ before, after, saved }));
  }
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
      recovered?: unknown;
      createJournal?: { type: string; key: string }[];
      reportJournal?: { type: string; state?: string; failure_key?: string }[];
      unrelated?: unknown;
      expired?: unknown;
      saved?: unknown;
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
  "an expired failure comment uses only read-back (%s)",
  (scenario) => {
    const { after, requests } = run(scenario);
    expect(requests.filter(({ method }) => method === "POST")).toHaveLength(1);
    expect(requests).toContainEqual({ method: "GET", path: comments });
    expect(after).toMatchObject(
      scenario === "expired-present"
        ? { ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] }
        : { ownerDelivered: false, pending: ["owner"] }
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

test.each(["known-commit-missing", "known-commit-wrong-author"])(
  "a known commit retries only read-back and confirms the original author (%s)",
  (scenario) => {
    const { after, before, requests } = run(scenario);
    expect(before).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    const original = requests.filter(
      ({ method, body }) =>
        method === "POST" && body?.body?.startsWith("Owner proxy reported missed_event ")
    );
    expect(original).toHaveLength(1);
    expect(original[0]?.key).toBeTruthy();
    expect(original[0]?.body?.actor).toEqual({ kind: "session", id: first });
    expect(
      requests.filter(({ method, path }) => method === "GET" && path === comments)
    ).toHaveLength(2);
    expect(after).toMatchObject({ ownerDelivered: true, ownerReceipt: "receipt-1", pending: [] });
  }
);

test.each(["created", "replayed"] as const)(
  "a typed %s with the wrong author records the commit before read-back",
  (status) => {
    const { before, after, recovered, requests, createJournal, reportJournal } = run(
      `typed-commit-${status}`
    );
    const posts = requests.filter(({ method }) => method === "POST");
    const original = posts.filter(({ body }) =>
      body?.body?.startsWith("Owner proxy reported missed_event ")
    );
    expect(original).toHaveLength(status === "created" ? 1 : 2);
    expect(original[0]?.key).toBeTruthy();
    if (status === "replayed") expectSingleCreateAcrossRetry(original);
    expect(status === "created" ? before : after).toMatchObject({
      ownerDelivered: false,
      receiptUnknown: true,
      pending: ["owner"],
    });
    expect(after).toMatchObject({ ownerDelivered: false, pending: ["owner"] });
    expect(recovered).toMatchObject({
      ownerDelivered: true,
      ownerReceipt: "receipt-1",
      pending: [],
    });
    expect(
      createJournal?.filter(
        (row) => row.type === "dispatch_create_committed" && row.key === original[0]?.key
      )
    ).toHaveLength(1);
    expect(reportJournal?.filter(({ state }) => state === "committed_unattributed")).toMatchObject([
      {
        type: "report",
        failure_type: "dispatch_committed_unattributed",
        failure_key: original[0]?.key,
        failure_item: item,
      },
    ]);
    const notices = posts.filter(({ body }) =>
      body?.body?.startsWith(`Dispatch committed the create for ${item}`)
    );
    expect(notices).toHaveLength(1);
    expect(notices[0]?.key).not.toBe(original[0]?.key);
  }
);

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
