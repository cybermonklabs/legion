import { expect, test } from "bun:test";
import { mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import type { WakeResult } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const scripts = new URL("../../../skills/owner-proxy/scripts/", import.meta.url).pathname;
const session = "00000000-0000-4000-8000-000000000011";
const owner = { email: "signed-in-owner@example.org", github: "unrelated-github-login" };
const time = "2026-12-30T09:00:00.000Z";
const commentPath = "/api/v1/issues/REPORTS-8/comments";
const artifact = "133ccfef-752b-4498-9652-ee4454482234";
const otherArtifact = "c1e7555f-62dd-4a11-acc3-3d9ea23b07d1";
const askPath = `/api/v1/artifacts/${artifact}/asks`;
const askId = "133ccfef-752b-4498-9652-ee4454480001";
const nextSession = "00000000-0000-4000-8000-000000000012";

interface FixtureOptions {
  artifact?: string;
  fault?: "known commit" | "ask lost" | "ask refusal";
}

const transport = `#!${process.execPath}
const args = Bun.argv.slice(2);
const option = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
const path = option("--path");
if (!path) process.exit(86);
const method = option("--method") ?? "GET";
const key = option("--idempotency-key");
const response = await fetch(process.env.DISPATCH_URL + path, {
  method,
  headers: { "Content-Type": "application/json", ...(key && { "Idempotency-Key": key }) },
  body: method === "POST" ? await Bun.stdin.text() : undefined,
});
console.log(await response.text());
if (!response.ok) process.exitCode = 1;
`;

const wake = `
import { loadConfig } from ${JSON.stringify(`${scripts}lib/config.ts`)};
import { newEntry } from ${JSON.stringify(`${scripts}lib/entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${scripts}lib/failure-delivery.ts`)};
import { deliverFailure } from ${JSON.stringify(`${scripts}lib/failure-report.ts`)};
import { openLedger } from ${JSON.stringify(`${scripts}lib/ledger.ts`)};
import { runWake } from ${JSON.stringify(`${scripts}lib/wake-engine.ts`)};
const config = loadConfig(process.env.FIXTURE_CONFIG);
const now = new Date(process.env.FIXTURE_AT);
Date.now = () => now.getTime();
const session = process.env.OMP_SESSION_ID;
let deadline = 0;
const ledger = openLedger(config.ledger);
const append = (fields) => ledger.append(newEntry({ ...fields, at: now.toISOString(), session, actor: session }));
const data = await ledger.readDays();
if (!data.some(({ type }) => type === "start")) {
  data.push(await append({ type: "start", kind: "proxy", state: "running", dispatch_events_off: true }));
}
const empty = { ok: true, items: [], count: 0, emptyConfirmed: true };
console.log(JSON.stringify(await runWake({
  config, session, now, records: data, append, alwaysAsk: [],
  deadlineMs: 30_000, monotonicNow: () => deadline,
  sources: [{ kind: "questions", mode: () => "shadow", waiting: async () => empty, full: async () => empty }],
  beforeWork: async (state) => {
    for (const failure of JSON.parse(process.env.FIXTURE_FAILURES)) await state.report(failure);
    if (process.env.FIXTURE_CUT) deadline = 30_000;
  },
  report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
})));
`;

interface Fixture {
  calls: {
    method: string;
    path: string;
    key: string | null;
    body: Record<string, unknown>;
  }[];
  ledger: Ledger;
  configureArtifact(artifact: string): Promise<void>;
  journal(): Promise<unknown[]>;
  stop(): void;
  start(attested?: boolean): Promise<{ code: number; stdout: string; stderr: string }>;
  wake(
    failures: readonly Omit<ProxyFailure, "at">[],
    at?: string,
    cut?: boolean,
    sessionId?: string
  ): Promise<WakeResult>;
}

async function withFixture(
  reportTo: string | undefined,
  exercise: (fixture: Fixture) => Promise<void>,
  options: FixtureOptions = {}
) {
  const rig = await fixture(reportTo, options);
  try {
    await exercise(rig);
  } finally {
    rig.stop();
  }
}

async function fixture(reportTo: string | undefined, options: FixtureOptions): Promise<Fixture> {
  const { fault } = options;
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-r13-"));
  const calls: Fixture["calls"] = [];
  const server = Bun.serve({ hostname: "127.0.0.1", port: 0, async fetch(request) {
    const { pathname, search } = new URL(request.url);
    const path = `${pathname}${search}`;
    const body = request.method === "POST" ? await request.json() as Record<string, unknown> : {};
    calls.push({ method: request.method, path, key: request.headers.get("Idempotency-Key"), body });
    const original = calls.find(({ method }) => method === "POST");
    if (fault === "known commit" && request.method === "GET" && path === commentPath && original) {
      return Response.json([{
        id: "wrong-token-receipt",
        issue_key: "REPORTS-8",
        artifact_id: null,
        body: original.body.body,
        author: { kind: "session", id: session, proven: true, act: { token_id: "other-token" } },
      }]);
    }
    if (request.method === "POST" && path === commentPath) {
      if (fault === "known commit" && original === calls.at(-1)) {
        return Response.json({ status: "committed_no_receipt" });
      }
      return Response.json({ status: "created", receipt: { id: `receipt-${calls.length}`, body: body.body } });
    }
    if (request.method === "POST" && path === askPath) {
      if (fault === "ask refusal")
        return Response.json({ status: "refused", code: "FORBIDDEN" }, { status: 403 });
      if (fault === "ask lost" && original === calls.at(-1))
        return new Response(null, { status: 502 });
      return Response.json({
        status: fault === "ask lost" ? "replayed" : "created",
        receipt: {
          id: askId, kind: "question", question: body.question, asked_of: body.asked_of,
          artifact_id: artifact, issue_key: null, author: { ...body.actor as object, proven: true },
        },
      });
    }
    if (request.method === "GET" && path === `${askPath}?state=all`) return Response.json([]);
    return Response.json({ error: "Unexpected fixture route" }, { status: 404 });
  } });
  const config = join(directory, "config.yaml");
  const ledgerPath = join(directory, "ledger.md");
  const state = join(directory, "state");
  const probe = join(directory, "wake.ts");
  const configuration = {
    owner, ledger: ledgerPath, model: "fixture", report_to: reportTo, report_project: "NEVER",
    report_inbox_artifact: options.artifact,
    kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
    projects: { WRONG: { kinds: { questions: "off" } } },
  };
  await writeFile(config, JSON.stringify(configuration));
  await writeFile(probe, wake);
  await writeFile(join(directory, "dispatch"), transport, { mode: 0o700 });
  const env = {
    ...process.env, PATH: `${directory}:${process.env.PATH}`, XDG_STATE_HOME: state,
    OMP_SESSION_ID: session, FIXTURE_CONFIG: config,
    ...attestDispatchFixture(directory, server.url.origin),
  };
  async function run(args: string[], extra = {}) {
    const child = Bun.spawn([process.execPath, ...args], { env: { ...env, ...extra }, stdout: "pipe", stderr: "pipe" });
    const [code, stdout, stderr] = await Promise.all([
      child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
    ]);
    return { code, stdout, stderr };
  }
  return {
    calls, ledger: openLedger(ledgerPath), stop: () => server.stop(true),
    async configureArtifact(id) {
      configuration.report_inbox_artifact = id;
      await writeFile(config, JSON.stringify(configuration));
    },
    async journal() {
      const text = await readFile(join(state, "legion", "owner-proxy", "reports.jsonl"), "utf8");
      return text.trimEnd().split("\n").map((line) => JSON.parse(line));
    },
    start: (attested = true) => run([`${scripts}owner-proxy.ts`, "start", "--config", config], attested ? {} : {
      OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined,
    }),
    async wake(failures: readonly Omit<ProxyFailure, "at">[], at = time, cut = false, sessionId = session) {
      const result = await run([probe], {
        FIXTURE_FAILURES: JSON.stringify(failures), FIXTURE_AT: at, FIXTURE_CUT: cut ? "1" : undefined,
        OMP_SESSION_ID: sessionId,
      });
      expect(result.code, result.stderr).toBe(0);
      return JSON.parse(result.stdout);
    },
  };
}

function failures(count: number, sameCause: boolean) {
  return Array.from({ length: count }, (_, i) => ({
    type: "cannot_judge", kind: "questions", item: `dispatch://ITEM-${100 + i}/ask/fixture`,
    key: `verdict-${i}`, message: sameCause ? "Dispatch credential unavailable (503)." : `Unavailable fact ${i}.`,
  }));
}

test("R13 starts with an omitted report_to on the attested fixture", async () => {
  await withFixture(undefined, async (rig) => {
    const result = await rig.start();
    expect(result.code, result.stderr || result.stdout).toBe(0);
    expect(rig.calls).toEqual([]);
  });
});

test("R13 blocks an omitted report_to when the Inbox origin is unattested", async () => {
  await withFixture(undefined, async (rig) => {
    const result = await rig.start(false);
    expect(result.code).not.toBe(0);
    expect(result.stderr + result.stdout).toContain("attested isolated Dispatch origin");
    expect(rig.calls).toEqual([]);
  });
});

test("R13 explicit file mode starts and makes zero Dispatch calls for a failure", async () => {
  await withFixture("file", async (rig) => {
    const result = await rig.start(false);
    expect(result.code, result.stderr || result.stdout).toBe(0);
    await rig.wake(failures(1, true));
    expect(rig.calls).toEqual([]);
    const records = (await rig.ledger.readDays()).filter(({ type }) => type === "report");
    expect(records).toMatchObject([{ failure_item: "dispatch://ITEM-100/ask/fixture", owner_delivered: false }]);
  });
});

test("R13 sends one explicit issue comment listing all 18 items with one cause", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const batch = failures(18, true);
    await rig.wake(batch);
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", commentPath]]);
    for (const { item } of batch) expect(rig.calls[0]?.body.body).toContain(item);
    expect(rig.calls[0]?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
  });
}, 20_000);

test("R13 sends three of five distinct causes and sends both counted omissions on the next wake", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    await rig.wake(failures(5, false));
    expect(rig.calls.map(({ body }) => body.body)).toEqual([0, 1, 2].map((i) => expect.stringContaining(`Unavailable fact ${i}.`)));
    const records = await rig.ledger.readDays();
    expect(records.filter(({ delivery_omitted }) => delivery_omitted === true)).toHaveLength(2);
    await rig.wake([], "2026-12-30T09:05:00.000Z");
    expect(rig.calls.slice(3).map(({ body }) => body.body)).toEqual([3, 4].map((i) => expect.stringContaining(`Unavailable fact ${i}.`)));
    expect(rig.calls.every(({ method, path }) => method === "POST" && path === commentPath)).toBe(true);
  });
}, 20_000);

test("R13 recovers grouped failures saved before a wake expires without posting", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const batch = failures(2, true);
    expect(await rig.wake(batch, time, true)).toHaveProperty("deadline_exceeded", true);
    expect(rig.calls).toEqual([]);
    await rig.wake([], "2026-12-30T09:05:00.000Z");
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", commentPath]]);
    for (const { item } of batch) expect(rig.calls[0]?.body.body).toContain(item);
  });
}, 20_000);

test("R13 records a known commit with the wrong-token receipt once and sends one keyed notice", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    await rig.wake(failures(1, true));
    const writes = rig.calls.filter(({ method }) => method === "POST");
    expect(writes).toHaveLength(2);
    expect(writes[1]?.key).not.toBe(writes[0]?.key);
    expect(writes[1]?.body.body).toContain("Dispatch committed");
    await rig.wake([], "2026-12-30T09:05:00.000Z");
    expect(rig.calls.filter(({ method }) => method === "POST")).toEqual(writes);
    expect((await rig.journal()).filter((row) =>
      typeof row === "object" && row !== null && "state" in row && row.state === "committed_unattributed"
    )).toMatchObject([{
      type: "report", kind: "proxy", state: "committed_unattributed",
      failure_type: "dispatch_committed_unattributed", failure_key: writes[0]?.key,
      failure_item: "dispatch://ITEM-100/ask/fixture", write_operation: "failure_comment",
    }]);
    const records = await rig.ledger.readDays();
    expect(records.some(({ owner_receipt }) => owner_receipt === "wrong-token-receipt")).toBe(false);
  }, { fault: "known commit" });
}, 20_000);

test("R13 opens one explicitly anchored Inbox ask for the owner's Dispatch email", async () => {
  await withFixture(undefined, async (rig) => {
    await rig.wake(failures(1, true));
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", askPath]]);
    expect(rig.calls[0]).toMatchObject({
      key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
      body: {
        asked_of: "signed-in-owner@example.org",
        kind: "question",
        question: expect.stringContaining("dispatch://ITEM-100/ask/fixture"),
        actor: { kind: "session", id: session },
      },
    });
    expect((await rig.ledger.readDays()).findLast(({ type }) => type === "report")).toMatchObject({
      owner_delivered: true, owner_receipt: askId, ask_id: askId,
    });
  }, { artifact });
}, 25_000);

test("R13 restarts a lost Inbox create on the same key, artifact, body and author", async () => {
  await withFixture(undefined, async (rig) => {
    await rig.wake(failures(1, true));
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
      ["POST", askPath], ["GET", `${askPath}?state=all`],
    ]);
    const original = rig.calls[0];
    await rig.configureArtifact(otherArtifact);
    await rig.wake([], "2026-12-30T09:05:00.000Z", false, nextSession);
    expect(rig.calls.filter(({ method }) => method === "POST")).toEqual([original, original]);
    expect((await rig.ledger.readDays()).findLast(({ type }) => type === "report")).toMatchObject({
      owner_delivered: true, ask_id: askId,
    });
  }, { artifact, fault: "ask lost" });
}, 25_000);

test("R13 records a definite Inbox refusal without replaying or reading back", async () => {
  await withFixture(undefined, async (rig) => {
    await rig.wake(failures(1, true));
    await rig.wake([], "2026-12-31T09:05:00.000Z");
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", askPath]]);
    expect((await rig.ledger.readDays()).findLast(({ type }) => type === "report")).toMatchObject({
      state: "refused", delivery_refusal_code: "FORBIDDEN", delivery_pending: [],
    });
  }, { artifact, fault: "ask refusal" });
}, 25_000);

test("R13 leaves the Inbox failure pending without an explicit anchor", async () => {
  await withFixture(undefined, async (rig) => {
    await rig.wake(failures(1, true));
    expect(rig.calls).toEqual([]);
    expect((await rig.ledger.readDays()).findLast(({ type }) => type === "report")).toMatchObject({
      owner_delivered: false, delivery_pending: ["owner"],
    });
    await rig.configureArtifact(artifact);
    await rig.wake([], "2026-12-30T09:05:00.000Z");
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", askPath]]);
  });
}, 25_000);
