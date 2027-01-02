import { beforeAll, expect, test } from "bun:test";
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

const cliSource = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;
const session = "00000000-0000-0000-0000-000000000001";
const startNonce = "00000000-0000-4000-8000-000000000003";
const monitoring = join(import.meta.dir, "fixtures", "monitoring.ts");
const dir = temporaryDirectory("owner-proxy-report-limit", { root: memoryRoot() });
const modules = temporaryDirectory("owner-proxy-report-limit-modules", { root: bunModuleRoot() });
const cli = join(modules, "owner-proxy.js");
const preload = join(modules, "wake-fixture.ts");
const now = Date.parse("2026-02-01T12:00:01.000Z");

const wakeFixture = `
import { appendFileSync, readFileSync } from "node:fs";
import { installMonitoringPublishFixture } from ${JSON.stringify(monitoring)};
installMonitoringPublishFixture(${JSON.stringify(startNonce)});

const now = Number(process.env.REPORT_LIMIT_NOW);
Date.now = () => now;
globalThis.Date = new Proxy(Date, {
  construct(target, args) {
    return Reflect.construct(target, args.length ? args : [now]);
  },
});

async function reply([command, ...args], stdin) {
  if (command === "agent-secrets") {
    if (args[0] === "self") return [0, '{"grants":[],"pending_requests":[]}'];
    if (args[0] === "DATADOG_HOST_INTAKE=DD_API_KEY") return [0, ""];
    const path = args.at(-1);
    if (path === "/auth/whoami") return [0, '{"event_head":"0"}'];
    if (path === "/api/v2/events?after=0&limit=1000") return [0, '{"items":[],"next":null}'];
    if (path === "/api/v2/asks?state=open&waiting_on=me&limit=200") {
      return [0, readFileSync(process.env.REPORT_LIMIT_INBOX, "utf8")];
    }
    return [2, ""];
  }
  const [action, pathFlag, path, methodFlag, method] = args;
  if (action !== "api" || pathFlag !== "--path") return [2, ""];
  if (path.startsWith("/api/v1/issues/FIXTURE-8/events?")) {
    return [0, '[{"type":"comment.created","issue_key":"FIXTURE-8","actor":{"kind":"session","id":"${session}","proven":true},"payload":{"body":"owner-proxy example-owner route 00000000-0000-0000-0000-000000000002 FIXTURE-9"}}]'];
  }
  if (path !== "/api/v1/issues/FIXTURE-9/comments") return [2, ""];
  if (methodFlag !== "--method" || method !== "POST") return [0, "[]"];
  const request = await stdin.text();
  const { body } = JSON.parse(request);
  const keyIndex = args.indexOf("--idempotency-key");
  const key = keyIndex === -1 ? undefined : args[keyIndex + 1];
  const posts = process.env.REPORT_LIMIT_POSTS;
  const first = readFileSync(posts).length === 0;
  appendFileSync(posts, JSON.stringify({ path, key, request }) + "\\n");
  if (first && body.includes("first post will be rejected")) return [1, ""];
  return [0, JSON.stringify({ status: "created", receipt: { id: crypto.randomUUID(), body } })];
}

const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const first = args[0];
  const [cmd, options] = Array.isArray(first) ? args : [first.cmd, first];
  if (cmd[0] !== "agent-secrets" && cmd[0] !== "dispatch") {
    return Reflect.apply(spawn, Bun, args);
  }
  const response = reply(cmd, options?.stdin);
  return {
    exited: response.then(([code]) => code),
    stdout: new ReadableStream({
      async start(controller) {
        const [, text] = await response;
        controller.enqueue(Buffer.from(text));
        controller.close();
      },
    }),
    stderr: new Blob().stream(),
    kill() {},
  };
};
`;

beforeAll(async () => {
  const result = await Bun.build({
    entrypoints: [cliSource],
    target: "bun",
    format: "esm",
    outdir: modules,
    naming: "owner-proxy.js",
  });
  if (!result.success) throw new Error(`Could not bundle owner-proxy: ${result.logs.join("\n")}`);
  writeFileSync(preload, wakeFixture);
});

type WirePost = { path: string; key?: string; request: string };

test("a wake counts historical failures in its final summary and retries only the started notice", async () => {
  markRow();
  const started = performance.now();
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const postsPath = join(dir, "posts.jsonl");
  const rowsPath = join(dir, "inbox.json");
  const settings = {
    owner: { email: "owner@example.com", github: "example-owner" },
    model: "example-model",
    ledger: ledgerPath,
    report_to: "dispatch://FIXTURE-9",
    credentials: { dispatch: "EXAMPLE_DISPATCH" },
    kinds: {
      approvals: "off",
      questions: "shadow",
      code_owner_reviews: "off",
      deployments: "off",
    },
  };
  writeFileSync(config, JSON.stringify(settings));
  writeFileSync(postsPath, "");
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

  const attestation = attestDispatchFixture(dir, "http://127.0.0.1:32579");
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
          REPORT_LIMIT_POSTS: postsPath,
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
  const posts = () =>
    readFileSync(postsPath, "utf8")
      .trimEnd()
      .split("\n")
      .filter(Boolean)
      .map((line): WirePost => JSON.parse(line));

  expect(await wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
  const written = posts();
  const messages = written.map(({ request }) => JSON.parse(request).body as string);
  expect(written[0]?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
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
  const journalPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
  const receipts = () =>
    readFileSync(journalPath, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
  expect(receipts().filter((row) => row.type === "report_post_refused")).toEqual([]);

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
  const posted = posts();
  expect(posted).toEqual([
    ...written,
    written[0],
    expect.objectContaining({
      path: "/api/v1/issues/FIXTURE-9/comments",
      key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
    }),
  ]);
  const freshPost = posted.at(-1);
  expect(written.map(({ key }) => key)).not.toContain(freshPost?.key);
  for (const { item, message } of fresh) {
    expect(freshPost?.request).toContain(item);
    expect(freshPost?.request).toContain(message);
  }
  const saved = await ledger.readDays();
  for (const key of [written[2]?.key, freshPost?.key]) {
    const batch = saved.findLast(
      (entry) => entry.failure_type === "failure_summary" && entry.delivery_key === key
    );
    expect(batch).toMatchObject({
      owner_delivered: true,
      owner_receipt: expect.any(String),
      delivery_pending: [],
    });
  }
  expect(receipts().filter(({ type }) => type === "report_posts_omitted")).toEqual([]);
});
