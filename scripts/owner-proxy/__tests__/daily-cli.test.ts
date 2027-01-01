import { afterAll, expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { text as readStreamText } from "node:stream/consumers";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { feedbackAsk } from "./fixtures/daily-cli-dispatch.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const preload = new URL("./fixtures/daily-cli-dispatch.ts", import.meta.url).pathname;
const workerSource = `
import { workerData } from "node:worker_threads";
await import(workerData.preload);
await import(workerData.cli);
`;

const activeRuns = new Set<() => Promise<void>>();
let closing = false;
afterAll(async () => {
  closing = true;
  await Promise.all([...activeRuns].map((stop) => stop()));
});
const fixtureRoot = temporaryDirectory("owner-proxy-daily-cli", { root: memoryRoot() });

async function trackFixtureRun<T>(result: Promise<T>, stop: () => unknown): Promise<T> {
  const cancel = async () => {
    await stop();
    await result.catch(() => undefined);
  };
  activeRuns.add(cancel);
  try {
    return await result;
  } finally {
    activeRuns.delete(cancel);
  }
}

async function runFixtureProcess(
  cmd: string[],
  { env, stdin }: { env: NodeJS.ProcessEnv; stdin?: string }
) {
  if (closing) throw new Error("The daily CLI fixture is closing");
  const child = Bun.spawn({
    cmd,
    env,
    stdin: stdin === undefined ? "ignore" : new Blob([stdin]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const result = Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  const [code, stdout, stderr] = await trackFixtureRun(result, () => child.kill("SIGKILL"));
  return { code, stdout, stderr };
}

async function runFixtureWorker(argv: string[], env: NodeJS.ProcessEnv) {
  if (closing) throw new Error("The daily CLI fixture is closing");
  const worker = new Worker(workerSource, {
    eval: true,
    argv,
    env,
    workerData: { cli, preload },
    stdout: true,
    stderr: true,
  });
  if (!worker.stdout || !worker.stderr) {
    await worker.terminate();
    throw new Error("The daily CLI fixture worker has no output streams");
  }
  const exited = Promise.withResolvers<number>();
  worker.once("exit", exited.resolve);
  worker.once("error", exited.reject);
  const [code, stdout, stderr] = await trackFixtureRun(
    Promise.all([exited.promise, readStreamText(worker.stdout), readStreamText(worker.stderr)]),
    () => worker.terminate()
  );
  return { code, stdout, stderr };
}

interface FixtureOptions {
  reportTo?: boolean;
  attested?: boolean;
  broker?: "wake" | "feedback";
}

async function fixture({ reportTo = true, attested = true, broker }: FixtureOptions = {}) {
  const directory = await mkdtemp(join(fixtureRoot, "case-"));
  const statePath = join(directory, "dispatch.json");
  await writeFile(statePath, JSON.stringify({ asks: [], comments: [] }));
  const config = join(directory, "config.yaml");
  const ledger = openLedger(join(directory, "ledger.md"));
  await writeFile(
    config,
    `owner: {email: owner@example.test, github: example-owner}
ledger: ${join(directory, "ledger.md")}
report_to: ${reportTo ? "dispatch://TEST-7" : "file:owner-notices.jsonl"}
model: test-model
kinds: {approvals: off, questions: shadow, code_owner_reviews: off, deployments: off}
credentials: {dispatch: TEST_READ}
review_at: 00:00Z
`
  );
  const origin = "http://127.0.0.1:1";
  const dispatchEnv = attested
    ? attestDispatchFixture(directory, origin)
    : { DISPATCH_URL: origin };
  const invoke = async (
    command: string,
    session = "local-review-parent",
    at?: string,
    mode: "worker" | "subprocess" = "worker"
  ) => {
    const argv = [command, "--config", config];
    const env = {
      PATH: process.env.PATH ?? "/usr/bin:/bin",
      ...dispatchEnv,
      XDG_STATE_HOME: directory,
      OMP_SESSION_ID: session,
      OWNER_PROXY_DAILY_CLI_STATE: statePath,
      ...(at && { OWNER_PROXY_DAILY_CLI_TIME: at }),
      ...(broker && { OWNER_PROXY_DAILY_CLI_BROKER: broker }),
    };
    const output =
      mode === "subprocess"
        ? await runFixtureProcess([process.execPath, "--preload", preload, cli, ...argv], { env })
        : await runFixtureWorker(argv, env);
    if (output.code !== 0)
      throw new Error(`${command} exited ${output.code}: ${output.stdout}${output.stderr}`);
    return JSON.parse(output.stdout);
  };
  return { config, directory, ledger, invoke, statePath };
}

test("the daily CLI publishes a review and report once, and writes no review on an empty day", async () => {
  const [f, empty] = await Promise.all([fixture(), fixture()]);
  const at = new Date().toISOString();
  const dayStart = Date.parse(`${at.slice(0, 10)}T00:00:00Z`);
  const actAt = new Date(dayStart - 60_000).toISOString();
  const oldArrival = new Date(dayStart - 2 * 86_400_000).toISOString();
  const verdict = newEntry({
    type: "verdict",
    kind: "questions",
    at: actAt,
    item: "dispatch://TEST-7/ask/external-fixture",
    revision: null,
    project: "TEST",
    mode: "decide",
    verdict: "act",
    act_text: "Keep the fixture local",
    action: "answer",
    cost: 0.4,
    actor: "agent:judge",
    session: "judge",
    arrived: oldArrival,
    review: {
      reason: "scope",
      confidence: 0.4,
      impact: 4,
      situation: "A reviewer asked about fixture placement.",
      asker: "Test author",
      uncertainty: "Whether imported suites share its setup",
      owner_words: [],
    },
  });
  await f.ledger.appendBatch([
    verdict,
    newEntry({
      ...verdict,
      id: undefined,
      type: "confirmed",
      verdict_id: verdict.id,
      at: actAt,
      acted_at: actAt,
      receipt: { link: "dispatch://TEST-7/ask/act-receipt" },
    }),
  ]);
  const day = new Date(dayStart).toISOString().slice(0, 10);
  await writeFile(
    f.statePath,
    JSON.stringify({
      asks: [
        {
          id: "non-proxy-ask",
          asked_of: "owner@example.test",
          author: { kind: "session", id: "unrelated-session" },
          question: `An unrelated ask with the same marker. <!-- owner-proxy:daily-review-${day} -->`,
        },
      ],
      comments: [
        {
          id: "non-proxy-comment",
          author: { kind: "user", id: "different@example.test" },
          body: `An unrelated comment with the same marker. <!-- owner-proxy:daily-report-${day} -->`,
        },
      ],
    })
  );
  await Promise.all([
    (async () => {
      expect((await f.invoke("review", undefined, at)).state).toBe("sent");
      expect((await f.invoke("report", undefined, at)).acts).toBe(1);
      await f.invoke("review", undefined, at);
      await f.invoke("report", undefined, at);
      const out = JSON.parse(await readFile(f.statePath, "utf-8"));
      expect(out.asks).toHaveLength(2);
      expect(out.comments).toHaveLength(2);
      expect(out.asks[1].question).toContain("dispatch://TEST-7/artifact/owner-proxy-review-");
      expect(out.markdown).toContain("Keep the fixture local");
      expect(out.comments[1].body).toContain("dispatch://TEST-7/ask/act-receipt");
    })(),
    (async () => {
      expect((await empty.invoke("review", undefined, at)).state).toBe("empty");
      expect((await empty.invoke("report", undefined, at)).acts).toBe(0);
      const emptyOut = JSON.parse(await readFile(empty.statePath, "utf-8"));
      expect(emptyOut.asks).toHaveLength(0);
      expect(emptyOut.markdown).toBeUndefined();
      expect(emptyOut.comments[0].body).toContain("No daily review was written.");
      expect(emptyOut.comments[0].body).toContain("0 agreements, 0 disagreements.");
      expect(emptyOut.feedbackReads).toBeUndefined();
      const emptyRecords = await empty.ledger.readDays();
      expect(emptyRecords.filter((row) => row.type === "report")).toHaveLength(0);
    })(),
  ]);
});

test.each(["review", "report"])("%s rejects the ledger staged for a switch", async (command) => {
  const f = await fixture();
  const active = join(f.directory, "active.md");
  await writeFile(active, "");
  await writeFile(`${f.config}.ledger-location`, JSON.stringify(active));
  if (command === "report") {
    await f.ledger.append(
      newEntry({
        type: "daily_review",
        kind: "proxy",
        day: new Date().toISOString().slice(0, 10),
        state: "empty",
        session: "local-review-parent",
        actor: "agent:local-review-parent",
      })
    );
  }
  const before = await f.ledger.readDays();
  await expect(f.invoke(command, undefined, undefined, "subprocess")).rejects.toThrow(
    /switch-ledger/
  );
  expect(await f.ledger.readDays()).toEqual(before);
  expect(JSON.parse(await readFile(f.statePath, "utf-8"))).toEqual({ asks: [], comments: [] });
});

test.concurrent("the credentialed correction subprocess rejects the staged ledger", async () => {
  const f = await fixture();
  const active = join(f.directory, "active.md");
  await writeFile(active, "");
  await writeFile(`${f.config}.ledger-location`, JSON.stringify(active));
  const child = new URL(
    "../../../skills/owner-proxy/scripts/lib/daily-review-repair-transport.ts",
    import.meta.url
  ).pathname;
  const result = await runFixtureProcess([process.execPath, child], {
    env: {
      PATH: process.env.PATH,
      XDG_STATE_HOME: f.directory,
      OWNER_PROXY_ACT_CREDENTIAL: "fixture-credential",
      DISPATCH_URL: "http://127.0.0.1:1",
    },
    stdin: JSON.stringify({
      configPath: f.config,
      session: "fixture-review-worker",
      source: "dispatch",
      path: "/api/v1/asks/fixture/answer",
      key: "fixture-repair",
      body: { selected: ["A"] },
    }),
  });
  expect(result.code).toBe(1);
  expect(result.stderr).toMatch(/switch-ledger/);
});

test.concurrent.each([undefined, "fixture-token"])(
  "the credentialed correction subprocess sends only with its token ID (%s)",
  async (tokenId) => {
    const f = await fixture();
    const session = "fixture-review-worker";
    const item = "dispatch://TEST-7/ask/01930000-0000-7000-8000-000000000030";
    const attempt = newEntry({
      type: "review_repair_attempt",
      stage: "repair",
      kind: "questions",
      item,
      project: "TEST",
      revision: null,
      mode: "decide",
      session,
      actor: `agent:${session}`,
    });
    const write = {
      source: "dispatch",
      path: `/api/v1/asks/${item.split("/").at(-1)}/answer`,
      authority: "owner",
      key: attempt.id,
      body: { expected_edited_at: null, selected: ["A"] },
    };
    await f.ledger.append({ ...attempt, write_request: write });
    const requests: string[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const path = new URL(request.url).pathname;
        requests.push(`${request.method} ${path}`);
        if (path === "/auth/whoami")
          return Response.json({
            kind: "user",
            login: "owner@example.test",
            session,
            token_id: tokenId,
          });
        if (path === write.path) return Response.json({ ok: true });
        return new Response(null, { status: 404 });
      },
    });
    try {
      await writeFile(
        join(f.directory, "dispatch"),
        `#!${process.execPath}
const args = process.argv.slice(2);
const flag = (name) => args[args.indexOf(name) + 1];
if (process.env.DISPATCH_TOKEN !== 'fixture-credential' || process.env.DISPATCH_SESSION_ID !== ${JSON.stringify(session)} || !args.includes('--keyed-outcome')) process.exit(74);
const path = new URL(flag('--path'), process.env.DISPATCH_URL);
if (path.searchParams.get('session') !== ${JSON.stringify(session)}) process.exit(74);
const result = await fetch(path, {
  method: flag('--method'),
  body: await Bun.stdin.text(),
  headers: {Authorization:'Bearer ' + process.env.DISPATCH_TOKEN, 'Idempotency-Key':flag('--idempotency-key')},
});
if (!result.ok) process.exit(75);
console.log(JSON.stringify({ status:'created', receipt:await result.json() }));
`,
        { mode: 0o700 }
      );
      const child = new URL(
        "../../../skills/owner-proxy/scripts/lib/daily-review-repair-transport.ts",
        import.meta.url
      ).pathname;
      const result = await runFixtureProcess([process.execPath, child], {
        env: {
          PATH: `${f.directory}:${process.env.PATH}`,
          XDG_STATE_HOME: f.directory,
          OWNER_PROXY_ACT_CREDENTIAL: "fixture-credential",
          ...attestDispatchFixture(f.directory, server.url.origin),
        },
        stdin: JSON.stringify({ ...write, configPath: f.config, session }),
      });
      const sending = (await f.ledger.readDays()).filter((row) => row.stage === "sending");
      if (tokenId) {
        expect(requests).toEqual(["GET /auth/whoami", `POST ${write.path}`]);
        expect(result.code).toBe(0);
        expect(sending).toHaveLength(1);
        expect(sending[0]?.token_id).toBe(tokenId);
      } else {
        expect(requests).toEqual(["GET /auth/whoami"]);
        expect(result.code).toBe(1);
        expect(sending).toHaveLength(0);
      }
    } finally {
      server.stop(true);
    }
  }
);

test("daily report records an unreadable Inbox source and still reports confirmed acts", async () => {
  const f = await fixture({ broker: "wake" });
  const day = new Date().toISOString().slice(0, 10);
  const actAt = new Date(Date.parse(`${day}T00:00:00Z`) - 60_000).toISOString();
  const reportAt = `${day}T12:03:00Z`;
  const start = newEntry({
    type: "start",
    kind: "proxy",
    state: "running",
    at: `${day}T11:57:00Z`,
    event_cursor: 0,
    grants: [],
    session: "local-review-parent",
    actor: "agent:local-review-parent",
  });
  await f.ledger.append(start);
  await f.ledger.append(
    newEntry({
      type: "daily_review",
      kind: "proxy",
      day,
      state: "empty",
      session: "local-review-parent",
      actor: "agent:local-review-parent",
    })
  );
  await f.ledger.append(
    newEntry({
      type: "confirmed",
      kind: "questions",
      project: "TEST",
      item: `dispatch://TEST-7/ask/${feedbackAsk}`,
      revision: null,
      mode: "decide",
      acted_at: actAt,
      at: actAt,
      judge_session: "fixture-judge",
      token_id: "fixture-token-id",
      source_event_id: 743,
      session: "fixture-judge",
      actor: "agent:fixture-judge",
    })
  );
  await writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], failDailyReport: true }));
  const report = () => f.invoke("report", undefined, reportAt);
  await expect(report()).rejects.toThrow(/Cannot confirm the report on TEST-7/);
  const sent = await report();
  expect(sent.acts).toBe(1);
  expect(await report()).toEqual(sent);
  const source = JSON.parse(await readFile(f.statePath, "utf-8"));
  expect(source.feedbackReads).toBe(1);
  expect(source.comments).toHaveLength(1);
  expect(source.comments[0].body).toContain("Inbox feedback counts were unavailable.");
  const queued = (await readFile(join(f.directory, "legion/owner-proxy/reports.jsonl"), "utf8"))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line))
    .filter((row) => row.failure?.key === `daily-inbox-read:${day}`);
  expect(queued).toMatchObject([
    {
      type: "report",
      destination: "dispatch://TEST-7",
      failure: { type: "source_unreadable", key: `daily-inbox-read:${day}` },
    },
  ]);
  await f.invoke("wake", undefined, `${day}T12:05:00Z`, "subprocess");
  const delivered = JSON.parse(await readFile(f.statePath, "utf-8"));
  expect(delivered.comments).toHaveLength(2);
  expect(delivered.comments[0]).toEqual(source.comments[0]);
  expect(delivered.comments[1].body).toContain("could not read scoped Inbox feedback");
  expect(delivered.comments[1].body).not.toContain("fixture exact-ask source unavailable");
  const ledger = await f.ledger.readDays();
  expect(
    ledger.filter((row) => row.type === "report" && row.failure_key === `daily-inbox-read:${day}`)
  ).toMatchObject([
    {
      failure_type: "source_unreadable",
      failure_key: `daily-inbox-read:${day}`,
      state: "observed",
    },
  ]);
});

test.concurrent.each([false, true, "later partial snapshot"] as const)(
  "the daily report writes the Inbox answer event IDs it counts to the ledger (%p)",
  async (retry) => {
    const f = await fixture({ reportTo: false, broker: "feedback" });
    const day = "2026-11-06";
    const nextDay = "2026-11-07";
    const actAt = new Date(Date.parse(`${day}T00:00:00Z`) - 60_000).toISOString();
    const common = { session: "local-review-parent", actor: "agent:local-review-parent" };
    await f.ledger.append(
      newEntry({ ...common, type: "daily_review", kind: "proxy", day, state: "empty" })
    );
    await f.ledger.append(
      newEntry({
        ...common,
        type: "confirmed",
        kind: "questions",
        project: "TEST",
        item: `dispatch://TEST-7/ask/${feedbackAsk}`,
        revision: null,
        mode: "decide",
        acted_at: actAt,
        at: actAt,
        judge_session: "fixture-judge",
        token_id: "fixture-token-id",
        source_event_id: 743,
      })
    );
    const feedback = {
      answer: {
        kind: "answer",
        at: actAt,
        ask_id: feedbackAsk,
        ask_kind: "decision",
        event_id: 743,
        ref: `/issues/TEST-7/asks/${feedbackAsk}`,
        owner: { issue: { key: "TEST-7" } },
        answer: {
          user: "owner@example.test",
          at: actAt,
          selected: ["Continue"],
          text: null,
          act: { session: "fixture-judge", token_id: "fixture-token-id", session_proven: true },
        },
      },
      agreement: { ask_id: feedbackAsk, answer_event_id: 743, agreed_at: actAt },
    };
    if (retry) {
      const unavailable = await f.invoke("report", undefined, `${day}T00:02:00Z`);
      expect(await readFile(unavailable.link, "utf8")).toContain(
        `Inbox feedback could not be read for 1 ask (${feedbackAsk}).`
      );
      if (retry === "later partial snapshot") {
        const original = await readFile(unavailable.link, "utf8");
        const snapshot = JSON.parse(
          original.split("\n").find((line: string) => line.includes('"type":"daily_report"')) ??
            "null"
        );
        expect(snapshot?.feedback_retry_from).toHaveProperty(feedbackAsk);
        await writeFile(
          unavailable.link,
          `${original}${JSON.stringify({
            ...snapshot,
            day: nextDay,
            at: `${nextDay}T00:03:00Z`,
            acts: 0,
            act_keys: [],
            feedback_retry_complete: undefined,
            feedback_retry_from: { "01930000-0000-7000-8000-000000000022": `${day}T00:00:00Z` },
          })}\n`
        );
        await f.ledger.append(
          newEntry({
            ...common,
            at: `${nextDay}T00:03:00Z`,
            type: "daily_report",
            kind: "proxy",
            day: nextDay,
            state: "local",
          })
        );
      }
    }
    await writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], feedback }));
    const reportDay = retry === "later partial snapshot" ? "2026-11-08" : retry ? nextDay : day;
    const result = await f.invoke("report", undefined, `${reportDay}T00:02:00Z`);
    expect(result.state).toBe("local");
    expect((await f.ledger.readDays()).filter((row) => row.type === "daily_report")).toMatchObject([
      ...(retry ? [{ state: "local", day, feedback_event_ids: [] }] : []),
      ...(retry === "later partial snapshot" ? [{ state: "local", day: nextDay }] : []),
      { state: "local", day: reportDay, feedback_event_ids: [743] },
    ]);
    const saved = (await readFile(result.link, "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .find((row) => row.type === "daily_report" && row.day === reportDay);
    expect(saved.feedback_event_ids).toEqual([743]);
    expect(saved.body).toContain("Inbox feedback: 1 agreements");
    if (retry) {
      expect(saved.body).toContain(`Late Inbox agreement at ${actAt}`);
      expect(saved.feedback_retry_from).toEqual({});
    }
  }
);

test.concurrent("the daily CLI retries the same private report after another receipt arrives", async () => {
  const f = await fixture();
  const day = new Date().toISOString().slice(0, 10);
  const actedAt = new Date(Date.parse(`${day}T00:00:00Z`) - 60_000).toISOString();
  const act = (item: string) =>
    newEntry({
      type: "confirmed",
      kind: "questions",
      item: `dispatch://TEST-7/ask/${item}`,
      revision: null,
      mode: "decide",
      acted_at: actedAt,
      session: "judge",
      actor: "agent:judge",
    });
  expect((await f.invoke("review")).state).toBe("empty");
  await f.ledger.append(act("first-act"));
  await writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], failDailyReport: true }));
  await expect(f.invoke("report")).rejects.toThrow(/Cannot confirm the report on TEST-7/);
  await f.ledger.append(act("receipt-arrived-during-retry"));

  const result = await f.invoke("report");
  expect(result.acts).toBe(1);
  const path = join(f.directory, "legion", "owner-proxy", "reports.jsonl");
  const reports = (await readFile(path, "utf8"))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(reports).toHaveLength(1);
  expect(reports[0].body).toContain("/ask/first-act");
  expect(reports[0].body).not.toContain("/ask/receipt-arrived-during-retry");
  const source = JSON.parse(await readFile(f.statePath, "utf8"));
  expect(source.comments).toHaveLength(1);
  expect(source.comments[0].body).toContain(reports[0].body);
  const report = (await f.ledger.readDays()).findLast((row) => row.type === "daily_report");
  expect(report?.act_keys).toEqual(reports[0].act_keys);
  expect(report?.correction_entry_ids).toEqual(reports[0].correction_entry_ids);
  expect(reports[0].correction_entry_ids).toHaveLength(1);
  expect(source.comments[0].body).toContain(`Correct act ${reports[0].correction_entry_ids[0]}:`);
});

test.concurrent.each([
  { reportTo: false, attested: true },
  { reportTo: true, attested: false },
])("daily report only writes its private file with %j", async (options) => {
  const f = await fixture(options);
  expect((await f.invoke("review")).state).toBe("empty");
  const report = await f.invoke("report");
  expect(report).toMatchObject({ state: "local", acts: 0 });
  expect(await f.invoke("report")).toEqual(report);
  const path = join(f.directory, "legion", "owner-proxy", "reports.jsonl");
  expect((await stat(path)).mode & 0o777).toBe(0o600);
  const rows = (await readFile(path, "utf8"))
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(rows.filter((row) => row.type === "daily_report")).toMatchObject([
    { acts: 0, body: expect.stringContaining("No daily review was written.") },
  ]);
  expect(rows.filter((row) => row.type === "destination_refused")).toHaveLength(
    options.reportTo ? 1 : 0
  );
  expect(JSON.parse(await readFile(f.statePath, "utf8"))).toEqual({ asks: [], comments: [] });
});

test.concurrent("round 6 reads an accepted report whose response was lost", async () => {
  const f = await fixture();
  const at = "2026-11-06T00:01:00Z";
  expect((await f.invoke("review", "original-parent", at)).state).toBe("empty");
  await writeFile(
    f.statePath,
    JSON.stringify({ asks: [], comments: [], loseReportReceipt: true, reportWrites: [] })
  );
  expect(await f.invoke("report", "original-parent", at)).toMatchObject({
    state: "sent",
    link: "dispatch://TEST-7/comment/row-0",
  });
  const accepted = JSON.parse(await readFile(f.statePath, "utf8"));
  expect(accepted.comments).toHaveLength(1);
  expect(await f.invoke("report", "replacement-parent", at)).toMatchObject({
    state: "sent",
    link: "dispatch://TEST-7/comment/row-0",
  });
  const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
  expect(recovered.comments).toEqual(accepted.comments);
  expect(recovered.reportReads).toBe(1);
  expect(recovered.reportWrites).toEqual([expect.objectContaining({ session: "original-parent" })]);
  const reportPath = join(f.directory, "legion", "owner-proxy", "reports.jsonl");
  const checkpoint = JSON.parse((await readFile(reportPath, "utf8")).trim());
  expect(checkpoint.key).toBe(accepted.reportWrites[0].key);
});

test.concurrent.each([false, true, "normalized newlines", "no saved sender"] as const)(
  "an unfinished prior-day report reads back before sending (previously accepted: %s)",
  async (accepted) => {
    const f = await fixture();
    const today = "2026-11-06";
    const boundary = Date.parse(`${today}T00:00:00Z`);
    const day = new Date(boundary - 86_400_000).toISOString().slice(0, 10);
    const at = `${day}T00:01:00Z`;
    const id = "01KAA000000000000000000009";
    const item = "dispatch://TEST-7/ask/from-prior-report";
    const session = "prior-report-parent";
    const lineBreak = accepted === "normalized newlines" ? "\r\n" : "\n";
    const body = `Saved verdict for ${item}.${lineBreak}${lineBreak}Correct act ${id}:`;
    const destination = "dispatch://TEST-7";
    const key = "owner-proxy:fixture-prior-report";
    const directory = join(f.directory, "legion", "owner-proxy");
    await mkdir(directory, { recursive: true, mode: 0o700 });
    await writeFile(
      join(directory, "reports.jsonl"),
      `${JSON.stringify({
        type: "daily_report",
        stream: JSON.stringify([f.config, "owner@example.test"]),
        day,
        at,
        acts: 1,
        act_keys: [JSON.stringify(["questions", item, id])],
        correction_entry_ids: [id],
        body,
        destination,
        key,
        owner: "example-owner",
        session: accepted === "no saved sender" ? undefined : session,
      })}\n`,
      { mode: 0o600 }
    );
    await f.ledger.append(
      newEntry({
        type: "confirmed",
        kind: "questions",
        id,
        item,
        revision: null,
        mode: "decide",
        acted_at: new Date(boundary - 86_460_000).toISOString(),
        at,
        session: "judge",
        actor: "agent:judge",
      })
    );
    const published = {
      id: "previously-accepted",
      issue_key: "TEST-7",
      author: { kind: "session", id: session },
      body: `${body}\n\n<!-- owner-proxy:daily-report-${day} -->`.replace(/\r\n/g, "\n"),
    };
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: accepted ? [published] : [],
        reportWrites: [],
      })
    );
    const clock = `${today}T00:01:00Z`;
    const onlyPrior = typeof accepted === "string";
    const todayState = onlyPrior ? "local" : "sent";
    if (onlyPrior) {
      await f.ledger.append(
        newEntry({
          type: "daily_report",
          kind: "proxy",
          state: "local",
          day: today,
          at: `${today}T00:00:00Z`,
          acts: 0,
          session: "local-review-parent",
          actor: "agent:local-review-parent",
        })
      );
    } else {
      expect((await f.invoke("review", "local-review-parent", clock)).state).toBe("empty");
    }
    expect(await f.invoke("report", "local-review-parent", clock)).toMatchObject({
      day: today,
      acts: 0,
      state: todayState,
    });
    const source = JSON.parse(await readFile(f.statePath, "utf8"));
    const posts = source.comments;
    expect(posts).toHaveLength(onlyPrior ? 1 : 2);
    expect(posts.filter((post: { body: string }) => post.body.includes(item))).toHaveLength(1);
    expect(posts[0].body).toEqual(published.body);
    expect(source.reportReads).toBe(1);
    const writes = source.reportWrites as { key: string; input: { body: string } }[];
    expect(writes).toHaveLength(onlyPrior ? 0 : accepted ? 1 : 2);
    const priorWrites = writes.filter(
      (write: { input: { body: string } }) => write.input.body === published.body
    );
    expect(priorWrites.map((write: { key: string }) => write.key)).toEqual(accepted ? [] : [key]);
    if (accepted) expect(posts[0].id).toBe(published.id);
    expect((await f.ledger.readDays()).filter((row) => row.type === "daily_report")).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          day,
          state: accepted === "no saved sender" ? "unknown" : "sent",
          acts: 1,
          correction_entry_ids: [id],
        }),
        expect.objectContaining({ day: today, state: todayState, acts: 0 }),
      ])
    );
  }
);

test.concurrent.each([false, true])(
  "the daily CLI recovers a private file with an unterminated final record (valid JSON: %s)",
  async (valid) => {
    const f = await fixture({ reportTo: false });
    const directory = join(f.directory, "legion", "owner-proxy");
    await mkdir(directory, { recursive: true, mode: 0o700 });
    const path = join(directory, "reports.jsonl");
    const receipt = { type: "fixture", receipt: "previous delivery" };
    const tail = valid ? JSON.stringify({ type: "fixture", receipt: "last delivery" }) : '{"type":';
    await writeFile(path, `${JSON.stringify(receipt)}\n${tail}`, { mode: 0o600 });
    expect((await f.invoke("review")).state).toBe("empty");
    expect(await f.invoke("report", undefined, undefined, "subprocess")).toMatchObject({
      acts: 0,
      state: "local",
    });
    const lines = (await readFile(path, "utf8")).trimEnd().split("\n");
    expect(JSON.parse(lines[0])).toEqual(receipt);
    expect(lines[1]).toBe(tail);
    const appended = lines.slice(2).map((line) => JSON.parse(line));
    expect(appended).toMatchObject(
      valid
        ? [{ type: "daily_report", acts: 0 }]
        : [
            { type: "report_row_unreadable", line: 2 },
            { type: "daily_report", acts: 0 },
          ]
    );
  }
);
