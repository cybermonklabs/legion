import { beforeAll, expect, onTestFinished, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { deadlineFor, markRow } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const startNonce = "00000000-0000-4000-8000-000000000003";
const monitoring = join(import.meta.dir, "fixtures", "monitoring.ts");
const transport = join(import.meta.dir, "fixtures", "r13-fast-transport.ts");
const dir = temporaryDirectory("owner-proxy-report-limit", { root: memoryRoot() });
const modules = temporaryDirectory("owner-proxy-report-limit-modules", { root: bunModuleRoot() });
const preload = join(modules, "wake-fixture.ts");
const now = Date.parse("2026-02-01T12:00:01.000Z");

const wakeFixture = `
import { readFileSync } from "node:fs";
import { installMonitoringPublishFixture } from ${JSON.stringify(monitoring)};
import { installWakeProbeDispatchTransport } from ${JSON.stringify(transport)};
installMonitoringPublishFixture(${JSON.stringify(startNonce)});

const now = Number(process.env.REPORT_LIMIT_NOW);
Date.now = () => now;
globalThis.Date = new Proxy(Date, {
  construct(target, args) {
    return Reflect.construct(target, args.length ? args : [now]);
  },
});

function reply(args) {
  if (args[0] === "self") return [0, '{"grants":[],"pending_requests":[]}'];
  if (args[0] === "DATADOG_HOST_INTAKE=DD_API_KEY") return [0, ""];
  const path = args.at(-1);
  if (path === "/auth/whoami") return [0, '{"event_head":"0"}'];
  if (path === "/api/v2/events?after=0&limit=1000") return [0, '{"items":[],"next":null}'];
  if (path === "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200") {
    return [0, readFileSync(process.env.REPORT_LIMIT_INBOX, "utf8")];
  }
  return [2, ""];
}

const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const first = args[0];
  const cmd = Array.isArray(first) ? first : first.cmd;
  if (cmd[0] !== "agent-secrets") return Reflect.apply(spawn, Bun, args);
  const [code, text] = reply(cmd.slice(1));
  return {
    exited: Promise.resolve(code),
    stdout: new ReadableStream({
      start(controller) {
        controller.enqueue(Buffer.from(text));
        controller.close();
      },
    }),
    stderr: new Blob().stream(),
    kill() {},
  };
};
installWakeProbeDispatchTransport();
`;

beforeAll(() => {
  writeFileSync(preload, wakeFixture);
});

const commentPath = "/api/v2/comments";
const commentIssue = "FIXTURE-9";
const noticeKeyPattern = /^owner-proxy:[a-f0-9]{64}$/;
const wireKeyPattern = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;

type WirePost = { path: string; wireKey: string; noticeKey: string; request: string };

function readJournal(path: string) {
  return readFileSync(path, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
}

test("a wake counts historical failures in its final summary and retries only the started notice", async () => {
  markRow();
  const started = performance.now();
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const journalPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
  const createJournalPath = `${journalPath}.dispatch-creates.jsonl`;
  const rowsPath = join(dir, "inbox.json");
  const settings = {
    owner: { email: "owner@example.com", github: "example-owner" },
    model: "example-model",
    ledger: ledgerPath,
    report_to: `dispatch://${commentIssue}`,
    credentials: { dispatch: "EXAMPLE_DISPATCH" },
    kinds: {
      approvals: "off",
      questions: "shadow",
      code_owner_reviews: "off",
      deployments: "off",
    },
  };
  writeFileSync(config, JSON.stringify(settings));
  const items = Array.from({ length: 5 }, (_, index) => ({
    id: `ask-${index}`,
    kind: "question",
    issue_key: "FIXTURE-1",
    created_at: new Date(now).toISOString(),
    state: "open",
    waiting_on: "human",
    last_reply: null,
  }));
  writeFileSync(rowsPath, JSON.stringify({ items, total: items.length, limit: 200, offset: 0 }));
  const ledger = openLedger(ledgerPath);
  const retries = [
    ["session_only", "prior session retry"],
    ["source_unreadable", "first post will be rejected"],
    ["notice_from_new_kind", "first unknown type"],
    ["missed_event", "earlier missed event"],
    ["another_unrecognized_type", "second unknown type"],
  ];
  await ledger.appendBatch([
    newEntry({
      type: "start",
      kind: "proxy",
      state: "running",
      session,
      actor: session,
      at: new Date(now - 6_000).toISOString(),
      event_cursor: 0,
      grants: [],
      downtime_nonce: startNonce,
    }),
    newEntry({
      type: "report",
      kind: "proxy",
      session,
      actor: session,
      at: new Date(now - 6_000).toISOString(),
      downtime_published: startNonce,
    }),
    ...retries.map(([type, message], index) =>
      newEntry({
        type: "report",
        kind: "proxy",
        state: index === 0 ? "reported" : "delivery_failed",
        session,
        actor: session,
        at: new Date(now - 5_000 + index).toISOString(),
        failure_type: type,
        message,
        attempted_key: `fixture-retry-${index}`,
        delivery_pending: [index === 0 ? "session" : "owner"],
      })
    ),
  ]);

  const posts: WirePost[] = [];
  const comments = new Map<string, object>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const path = pathname + search;
      if (request.method === "GET" && path === `${commentPath}?issue=${commentIssue}`) {
        return Response.json({ items: [...comments.values()], total: comments.size, next: null });
      }
      if (request.method !== "POST") return new Response(null, { status: 404 });
      expect(path).toBe(commentPath);

      const wireKey = request.headers.get("Idempotency-Key") ?? "";
      expect(wireKey).toMatch(wireKeyPattern);
      const rows = readJournal(createJournalPath);
      const attempt = rows.find(
        (row) => row.type === "dispatch_create_attempt" && row.requestKey === wireKey
      );
      const noticeKey = attempt?.key;
      expect(noticeKey).toMatch(noticeKeyPattern);
      expect(rows).toContainEqual(
        expect.objectContaining({
          type: "dispatch_create_started",
          key: noticeKey,
          endpoint: commentPath,
          path,
          login: expect.any(String),
        })
      );

      const text = await request.text();
      const { body, issue } = JSON.parse(text);
      expect(issue).toBe(commentIssue);
      expect(attempt).toMatchObject({ path, session, body: { issue, body } });
      posts.push({ path, wireKey, noticeKey, request: text });
      if (posts.length === 1 && body.includes("first post will be rejected")) {
        return Response.json({ error: "Lost response" }, { status: 502 });
      }
      const comment = {
        id: crypto.randomUUID(),
        body,
        issue_key: issue,
        artifact_id: null,
        ask_id: null,
        reply_to: null,
        deleted_at: null,
        author: { kind: "session", id: session, proven: true },
      };
      comments.set(wireKey, comment);
      return Response.json(comment, { status: 201 });
    },
  });
  onTestFinished(() => {
    server.stop(true);
  });
  const attestation = attestDispatchFixture(dir, server.url.origin);
  const wake = async (at = now) => {
    const deadline = deadlineFor(started, "the owner proxy wake");
    const child = Bun.spawn(
      [process.execPath, "--no-env-file", "--preload", preload, cli, "wake", "--config", config],
      {
        cwd: dir,
        env: {
          ...bunCacheOff,
          HOME: dir,
          PATH: "/usr/bin:/bin",
          XDG_STATE_HOME: dir,
          ...attestation,
          OWNER_PROXY_DOWNTIME_ISSUE: "FIXTURE-8",
          OMP_SESSION_ID: session,
          REPORT_LIMIT_INBOX: rowsPath,
          REPORT_LIMIT_NOW: String(at),
        },
        stdout: "pipe",
        stderr: "pipe",
        signal: AbortSignal.timeout(Math.max(1, Math.floor(deadline.at - performance.now()))),
        killSignal: "SIGKILL",
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) throw new Error(`owner-proxy wake exited ${code}\n${stdout}${stderr}`);
    return JSON.parse(stdout);
  };
  expect(await wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
  const written = [...posts];
  const messages = written.map(({ request }) => JSON.parse(request).body as string);
  expect(messages).toEqual([
    expect.stringContaining("first post will be rejected"),
    expect.stringContaining("first unknown type"),
    expect.stringContaining("earlier missed event"),
  ]);
  const records = await ledger.readDays();
  expect(
    records.filter((entry) => entry.type === "report" && typeof entry.failure_item === "string")
  ).toHaveLength(5);
  const unknown = records.findLast((entry) => entry.failure_type === "another_unrecognized_type");
  expect(unknown?.state).toBe("observed");
  expect(messages[2]).toContain("second unknown type");
  for (const { failure_item } of records.filter(
    (entry) => typeof entry.failure_item === "string"
  )) {
    expect(messages[2]).toContain(failure_item as string);
  }
  expect(readJournal(journalPath).filter((row) => row.type === "report_post_refused")).toEqual([]);

  const nextWake = now + 5 * 60_000;
  const fresh = [
    { item: "dispatch://FIXTURE-10/ask/fresh-a", message: "Fresh judgment failure A" },
    { item: "dispatch://FIXTURE-11/ask/fresh-b", message: "Fresh judgment failure B" },
  ];
  writeFileSync(config, JSON.stringify({ ...settings, report_ceiling: 1 }));
  await ledger.appendBatch(
    fresh.map(({ item, message }, index) =>
      newEntry({
        type: "report",
        kind: "proxy",
        state: "delivery_failed",
        session,
        actor: session,
        at: new Date(nextWake - 2 + index).toISOString(),
        failure_type: "cannot_judge",
        failure_item: item,
        message,
        attempted_key: `fixture-fresh-${index}`,
        delivery_pending: ["owner"],
      })
    )
  );
  expect(await wake(nextWake)).toMatchObject({
    sources: { questions: { ok: true, count: 5 } },
  });
  expect(posts).toEqual([
    ...written,
    written[0],
    expect.objectContaining({
      path: commentPath,
      noticeKey: expect.stringMatching(noticeKeyPattern),
    }),
  ]);
  const freshPost = posts.at(-1);
  expect(written.map(({ wireKey }) => wireKey)).not.toContain(freshPost?.wireKey);
  expect(written.map(({ noticeKey }) => noticeKey)).not.toContain(freshPost?.noticeKey);
  expect(
    readJournal(createJournalPath)
      .filter(({ type }) => type === "dispatch_create_started")
      .map(({ key, at }) => ({ key, at }))
  ).toEqual([
    ...written.map(({ noticeKey }) => ({ key: noticeKey, at: now })),
    { key: freshPost?.noticeKey, at: nextWake },
  ]);
  for (const { item, message } of fresh) {
    expect(freshPost?.request).toContain(item);
    expect(freshPost?.request).toContain(message);
  }
  const saved = await ledger.readDays();
  for (const key of [written[2]?.noticeKey, freshPost?.noticeKey]) {
    const batch = saved.findLast(
      (entry) => entry.failure_type === "failure_summary" && entry.delivery_key === key
    );
    expect(batch).toMatchObject({
      owner_delivered: true,
      owner_receipt: expect.any(String),
      delivery_pending: [],
    });
  }
  expect(readJournal(journalPath).filter(({ type }) => type === "report_posts_omitted")).toEqual(
    []
  );
});
