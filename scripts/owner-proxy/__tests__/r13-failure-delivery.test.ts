import { afterEach, expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Worker } from "node:worker_threads";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import type { WakeResult } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const scripts = new URL("../../../skills/owner-proxy/scripts/", import.meta.url).pathname;
const session = "00000000-0000-4000-8000-000000000011";
const time = "2026-12-30T09:00:00.000Z";
const commentPath = "/api/v2/comments?issue=REPORTS-8";
const nextPath = "/api/v2/comments?issue=REPORTS-9";
const artifactPath = "/api/v2/artifacts?issue=REPORTS-8";
const nextArtifactPath = "/api/v2/artifacts?issue=REPORTS-9";
const versionPath = "/api/v2/artifacts/full-list/versions/1";
const wireKey = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const fixtureFile = "file:owner-reports.jsonl";
const sourceFailure = "The Dispatch question grant could not read the source.";
const liveWork = "dispatch://LOCK-1/ask/da5d83c6-9b21-4bde-9429-1d4c9310d66a";

const transport = join(import.meta.dir, "fixtures", "r13-fast-transport.ts");
const monitoring = join(import.meta.dir, "fixtures", "monitoring.ts");
const root = memoryRoot();
const activeFixtures = new Set<() => Promise<void>>();
afterEach(async () => {
  await Promise.all([...activeFixtures].map((stop) => stop()));
});
const makeDirectory = temporaryDirectories("owner-proxy-r13", {
  root: root === tmpdir() ? bunModuleRoot() : root,
});

const wake = `
import { appendFileSync } from "node:fs";
import { open } from "node:fs/promises";
import { parentPort } from "node:worker_threads";
import { installWakeProbeDispatchTransport } from ${JSON.stringify(transport)};
import { loadConfig } from ${JSON.stringify(`${scripts}lib/config.ts`)};
import { newEntry } from ${JSON.stringify(`${scripts}lib/entry.ts`)};
import { acquireExclusiveFlock } from ${JSON.stringify(`${scripts}lib/file-flock.ts`)};
import { sendFailureWithDestination } from ${JSON.stringify(`${scripts}lib/failure-delivery.ts`)};
import { deliverFailure, reportUsingLedger } from ${JSON.stringify(`${scripts}lib/failure-report.ts`)};
import { reportUnknownDispatchCreate } from ${JSON.stringify(`${scripts}lib/report-unknown-create.ts`)};
import { withReportDocumentByteLimit, withReportNoticeItemLimit } from ${JSON.stringify(`${scripts}lib/report-notice.ts`)};
import { openLedger } from ${JSON.stringify(`${scripts}lib/ledger.ts`)};
import { runReportPath } from ${JSON.stringify(`${scripts}lib/run-report-file.ts`)};
import { checkWakeDeadline } from ${JSON.stringify(`${scripts}lib/wake-deadline.ts`)};
import { runWake } from ${JSON.stringify(`${scripts}lib/wake-engine.ts`)};
const brokerLog = process.env.FIXTURE_BROKER_LOG;
installWakeProbeDispatchTransport(brokerLog ? (command) => {
  appendFileSync(brokerLog, JSON.stringify(command) + "\\n");
} : undefined);
const config = loadConfig(process.env.FIXTURE_CONFIG);
const now = new Date(process.env.FIXTURE_AT);
Date.now = () => now.getTime();
const session = process.env.OMP_SESSION_ID;
const deadlineMs = 5_000;
let deadline = 0;
const ledger = openLedger(config.ledger);
const append = (fields) => ledger.append(newEntry({
  ...JSON.parse(JSON.stringify(fields)), at: now.toISOString(), session, actor: session,
}));
const records = await ledger.readDays();
if (!records.some(({ type }) => type === "start")) {
  records.push(await append({ type: "start", kind: "proxy", state: "running", dispatch_events_off: true }));
}
const empty = { ok: true, items: [], count: 0, emptyConfirmed: true };
const lockWake = process.env.FIXTURE_LOCK_WAKE;
const visible = lockWake ? {
  ok: true, count: 1,
  items: [{ item: ${JSON.stringify(liveWork)}, project: "LOCK", arrived: now.toISOString(), revision: 1 }],
} : empty;
let heldReport;
let blockedReplay = false;
if (lockWake === "journal" || lockWake === "replay") {
  const spawn = Bun.spawn;
  Bun.spawn = (...args) => {
    const command = args[0];
    const timeout = Array.isArray(command) && command[0] === "flock"
      ? command.indexOf("--timeout")
      : -1;
    // Keep the real conflicting flock and shorten only its wait to fit the test's default cap.
    if (timeout >= 0) {
      args[0] = [...command];
      args[0][timeout + 1] = "0.05";
    }
    const child = Reflect.apply(spawn, Bun, args);
    if (lockWake === "replay" && timeout >= 0) {
      void child.exited.then((status) => {
        if (status === 75) blockedReplay = true;
      });
    }
    return child;
  };
}
async function reportDueCommit() {
  return reportUnknownDispatchCreate(config, {
    key: "unattributed-project-day",
    target: "dispatch://LEDGER-19/artifact/unattributed-day",
    committed: true,
  });
}
if (process.env.FIXTURE_SEED_NOTICE) {
  try {
    await reportDueCommit();
  } catch (error) {
    console.log(String(error));
    process.exit(0);
  }
  throw new Error("Expected the seeded notice to lose its response");
}
if (process.env.FIXTURE_SEED_MIGRATED) {
  const failure = { ...JSON.parse(process.env.FIXTURE_SEED_MIGRATED), at: now.toISOString(), session };
  const attempt = await reportUsingLedger(config, failure, undefined, ledger);
  console.log(JSON.stringify(attempt.errors));
  process.exit(0);
}
if (process.env.FIXTURE_STANDALONE_FAILURE) {
  const { queueFailureForWake } = await import(${JSON.stringify(`${scripts}lib/report-wake-queue.ts`)});
  const failure = { ...JSON.parse(process.env.FIXTURE_STANDALONE_FAILURE), at: now.toISOString(), session };
  const queued = typeof queueFailureForWake === "function" &&
    await queueFailureForWake(config, failure);
  console.log(JSON.stringify(queued));
  process.exit(0);
}
const run = () => runWake({
  config, session, now, records, alwaysAsk: [],
  deadlineMs, monotonicNow: () => deadline,
  sources: [{ kind: "questions", mode: () => "shadow", waiting: async () => visible, full: async () => visible }],
  append: async (fields) => {
    if (lockWake === "replay" && fields.type === "report" && fields.state === "observed") {
      if (!blockedReplay) throw new Error("The fixture did not block the replay");
      throw new Error("Cannot append report observation: ENOSPC");
    }
    const entry = await append(fields);
    if ((lockWake === "journal" || lockWake === "replay") && fields.type === "wake") {
      const path = lockWake === "replay" ? runReportPath() + ".dispatch-creates.jsonl" : runReportPath();
      heldReport = await open(path, "r+");
      if (!(await acquireExclusiveFlock(heldReport.fd, 0)))
        throw new Error("The fixture could not hold the report lock");
    }
    return entry;
  },
  beforeWork: async (state) => {
    for (const failure of await Bun.file(process.env.FIXTURE_FAILURES).json()) await state.report(failure);
    for (const { item, resolved } of JSON.parse(process.env.FIXTURE_JUDGMENTS)) {
      await state.append({
        type: "verdict", kind: "questions", item, project: "FIXTURE", revision: "fixture", mode: "shadow",
        verdict: resolved ? "hold" : "cannot_judge",
        cannot_judge_reason: resolved ? undefined : "The answer still requires an owner decision.",
      });
    }
    if (process.env.FIXTURE_DUE_COMMIT) await reportDueCommit();
    if (process.env.FIXTURE_CUT === "before-plan") deadline = deadlineMs;
  },
  report: async (failure, previous) => {
    if (process.env.FIXTURE_CUT === "before-first-post") {
      deadline = deadlineMs;
      checkWakeDeadline();
    }
    const attempt = await deliverFailure(config, failure, undefined, sendFailureWithDestination, previous);
    if (process.env.FIXTURE_CUT === "after-first-attempt" && attempt.errors.length) {
      process.kill(process.pid, "SIGKILL");
      throw new Error("The lost report response did not stop the wake process");
    }
    return attempt;
  },
});
const byteLimit = Number(process.env.FIXTURE_DOCUMENT_BYTES);
let result;
try {
  result = byteLimit
    ? await withReportNoticeItemLimit(1, () => withReportDocumentByteLimit(byteLimit, run))
    : await run();
} finally {
  await heldReport?.close();
}
if (parentPort) parentPort.postMessage(JSON.stringify(result));
else console.log(JSON.stringify(result));
`;

type Failure = Omit<ProxyFailure, "at">;
interface Result {
  code: number;
  stdout: string;
  stderr: string;
  signal?: Bun.Subprocess["signalCode"];
}
interface Call {
  method: string;
  path: string;
  key: string | null;
  body: Record<string, unknown>;
}
interface FixtureOptions {
  ceiling?: number;
  reportLock?: "journal" | "replay";
  fault?:
    | "known commit"
    | "lost notice response"
    | "lost replacement response"
    | "document author"
    | "document content"
    | "persistent document content"
    | "lost part response"
    | "unreadable saved artifact history"
    | "old document replay refused"
    | "document refused";
  ledger?: string;
  dueCommit?: boolean;
  documentByteLimit?: number;
  loseFirstMovedNotice?: boolean;
  loseFirstMovedNoticeRead?: boolean;
  shadowOnly?: boolean;
}
interface Judgment {
  item: string;
  resolved?: boolean;
}
type Cut = boolean | "before-first-post";

interface Fixture {
  calls: Call[];
  logicalKey(call: Call | undefined): string | undefined;
  directory: string;
  origin: string;
  ledger: Ledger;
  configureReportTo(destination?: string): Promise<void>;
  journal(): Promise<unknown[]>;
  stop(): Promise<void>;
  cli(action: "start" | "wake", attested?: boolean): Promise<Result>;
  seedNotice(): Promise<Result>;
  seedMigrated(failure: Failure): Promise<Result>;
  stageStandalone(failure: Failure): Promise<Result>;
  crashWake(failure: Failure): Promise<void>;
  coldWake: Fixture["wake"];
  wake(
    failures: readonly Failure[],
    minute?: number,
    cut?: Cut,
    judgments?: readonly Judgment[]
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
    await rig.stop();
  }
}

async function fixture(reportTo: string | undefined, options: FixtureOptions): Promise<Fixture> {
  const directory = makeDirectory();
  const calls: Call[] = [];
  const logicalKeys = new WeakMap<Call, string>();
  const documents = new Map<string, { id: string; name: string; content: unknown }>();
  const versions = new Map<string, { content: unknown; sessionAuthored: boolean }>();
  let versionReads = 0;
  let documentReads = 0;
  let missingDocumentReads = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body =
        request.method === "POST" ? ((await request.json()) as Record<string, unknown>) : {};
      const comment = url.pathname === "/api/v2/comments";
      const namedIssue = /^\/api\/v2\/issues\/([^/]+)\/artifacts$/.exec(url.pathname)?.[1];
      const artifact = Boolean(namedIssue) || url.pathname === "/api/v2/artifacts";
      const issue =
        comment && request.method === "POST"
          ? body.issue
          : (namedIssue ?? url.searchParams.get("issue"));
      const slug = url.searchParams.get("slug");
      const path =
        (comment || artifact) && typeof issue === "string"
          ? `${artifact ? "/api/v2/artifacts" : url.pathname}?issue=${issue}${slug === null ? "" : `&slug=${encodeURIComponent(slug)}`}`
          : url.pathname + url.search;
      const key = request.headers.get("Idempotency-Key");
      const call = { method: request.method, path, key, body };
      if (request.method === "POST") {
        const endpoint = comment ? "/api/v2/comments" : path;
        if (namedIssue) {
          expect(key).toBeNull();
          expect(url.search).toBe("");
          expect(body.actor).toEqual({ kind: "session", id: session });
        } else {
          expect(key).toMatch(wireKey);
          expect(url.pathname + url.search).toBe(endpoint);
        }
        const journal = join(
          directory,
          "state",
          "legion",
          "owner-proxy",
          "reports.jsonl.dispatch-creates.jsonl"
        );
        const rows = (await readFile(journal, "utf8"))
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        const prepared = rows.findLast((row) => {
          const attempt = row.next ?? row;
          return namedIssue
            ? attempt.keyed === false &&
                attempt.path === endpoint &&
                attempt.body?.name === body.name &&
                attempt.body?.content === body.content
            : attempt.requestKey === key;
        });
        const logical = prepared?.next?.logicalKey ?? prepared?.key;
        expect(logical).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
        if (typeof logical === "string") logicalKeys.set(call, logical);
        expect(rows).toContainEqual(
          expect.objectContaining({
            type: "dispatch_create_started",
            key: logical,
            endpoint,
            ...(namedIssue && { keyed: false }),
          })
        );
      }
      calls.push(call);
      const page = (items: readonly unknown[] = []) =>
        Response.json({ items, total: items.length, next: null });
      const original = calls.find(({ method }) => method === "POST");
      if ([artifactPath, nextArtifactPath].includes(path) && request.method === "POST") {
        if (options.fault === "document refused") {
          return Response.json(
            { code: "CAP_EXCEEDED", error: "document too large to store" },
            { status: 413 }
          );
        }
        if (options.fault === "old document replay refused" && path === artifactPath) {
          return original === calls.at(-1)
            ? Response.json({ error: "Lost response" }, { status: 502 })
            : Response.json(
                { code: "CAP_EXCEEDED", error: "document too large to store" },
                { status: 413 }
              );
        }
        if (typeof body.content === "string" && body.content.includes("\0")) {
          return Response.json({ code: "NUL_CHARACTER" }, { status: 400 });
        }
        if (typeof body.name !== "string") return Response.json({}, { status: 400 });
        const slug = body.name.replace(/\.md$/, "-md");
        const documentPath = `${path}&slug=${encodeURIComponent(slug)}`;
        const existing = documents.get(documentPath);
        if (existing)
          return Response.json(
            { artifact: existing },
            {
              status: 201,
              headers: { "Idempotency-Replayed": "?1" },
            }
          );
        const id = documents.size ? `full-list-${documents.size + 1}` : "full-list";
        const document = { id, name: body.name, content: body.content };
        documents.set(documentPath, document);
        versions.set(`/api/v2/artifacts/${id}/versions/1`, {
          content: document.content,
          sessionAuthored: Boolean(namedIssue),
        });
        if (options.fault === "lost part response" && documents.size === 1) {
          return Response.json({ error: "Lost response" }, { status: 502 });
        }
        return Response.json({ artifact: { id } }, { status: 201 });
      }
      const version = versions.get(path);
      if (request.method === "GET" && version) {
        const first = ++versionReads === 1;
        return Response.json({
          number: 1,
          markdown:
            options.fault === "persistent document content" ||
            (first && options.fault === "document content")
              ? "A different list"
              : version.content,
          authors: version.sessionAuthored
            ? [
                {
                  id: session,
                  kind: "session",
                  proven: true,
                  ...(first &&
                    options.fault === "document author" && { act: { token_id: "other-token" } }),
                },
              ]
            : [{ id: "owner@example.org", kind: "user", act: { session, session_proven: true } }],
        });
      }
      const document = documents.get(path);
      if (request.method === "GET" && document) {
        if (++documentReads === 1 && options.fault === "lost part response") {
          return Response.json({ error: "Lost read", status: 502 }, { status: 502 });
        }
        const { id, name } = document;
        return page([
          {
            id,
            issue_key: issue,
            session_id: null,
            kind: "doc",
            name,
            slug: name.replace(/\.md$/, "-md"),
          },
        ]);
      }
      if (request.method === "GET" && artifact && slug !== null) {
        if (options.fault === "unreadable saved artifact history" && ++missingDocumentReads === 2) {
          return Response.json({ error: "Lost read" }, { status: 502 });
        }
        return page();
      }
      if (
        options.fault === "known commit" &&
        request.method === "GET" &&
        path === commentPath &&
        original
      ) {
        return page([
          {
            id: "wrong-token-receipt",
            issue_key: "REPORTS-8",
            artifact_id: null,
            ask_id: null,
            reply_to: null,
            deleted_at: null,
            body: original.body.body,
            author: {
              kind: "session",
              id: session,
              proven: true,
              act: { token_id: "other-token" },
            },
          },
        ]);
      }
      if (request.method === "POST" && [commentPath, nextPath].includes(path)) {
        const firstComment = calls.find(
          ({ method, path }) => method === "POST" && [commentPath, nextPath].includes(path)
        );
        if (options.fault === "known commit" && original === calls.at(-1)) {
          return Response.json({ code: "KEY_COMMITTED" }, { status: 409 });
        }
        if (options.fault === "lost notice response" && original === calls.at(-1)) {
          return Response.json({ error: "Lost response" }, { status: 502 });
        }
        const firstMovedComment =
          path === nextPath &&
          calls.filter((call) => call.path === path && call.method === "POST").length === 1;
        if (
          (options.fault === "lost replacement response" &&
            (firstComment === calls.at(-1) || firstMovedComment)) ||
          (options.loseFirstMovedNotice && firstMovedComment)
        ) {
          return Response.json({ error: "Lost response" }, { status: 502 });
        }
        return Response.json(
          {
            id: `receipt-${calls.length}`,
            body: body.body,
            issue_key: issue,
            artifact_id: null,
            ask_id: null,
            reply_to: null,
            deleted_at: null,
            author: { kind: "session", id: session, proven: true },
          },
          { status: 201 }
        );
      }
      if (request.method === "GET" && path === commentPath) return page();
      if (
        request.method === "GET" &&
        path === nextPath &&
        (options.loseFirstMovedNoticeRead || options.loseFirstMovedNotice) &&
        calls.filter((call) => call.method === "GET" && call.path === path).length === 1
      ) {
        return Response.json({ error: "Lost receipt read" }, { status: 502 });
      }
      if (
        request.method === "GET" &&
        path === nextPath &&
        (options.fault === "lost replacement response" || options.loseFirstMovedNotice)
      )
        return page();
      if (request.method === "GET" && comment) return page();
      return Response.json({ error: "Unexpected fixture route" }, { status: 404 });
    },
  });
  const children = new Set<Pick<Bun.Subprocess, "exited" | "kill">>();
  const workers = new Set<Worker>();
  let stopping: Promise<void> | undefined;
  function stop() {
    stopping ??= (async () => {
      const active = [...children];
      for (const child of active) child.kill("SIGKILL");
      await Promise.all([
        server.stop(true),
        ...active.map((child) => child.exited),
        ...[...workers].map((worker) => worker.terminate()),
      ]);
    })().finally(() => {
      activeFixtures.delete(stop);
    });
    return stopping;
  }
  activeFixtures.add(stop);
  const config = join(directory, "config.yaml");
  const ledgerPath = options.ledger ?? join(directory, "ledger.md");
  const state = join(directory, "state");
  const probe = join(directory, "wake.ts");
  const monitoringPreload = join(directory, "monitoring.ts");
  const configuration = {
    owner: { email: "owner@example.org", github: "example-owner" },
    credentials: {
      dispatch: options.shadowOnly
        ? { read: "REPORT_READER", write: "REPORT_WRITER" }
        : { write: "REPORT_WRITER" },
      grant_ttl: "1m",
    },
    ledger: ledgerPath,
    model: "fixture",
    report_to: reportTo,
    report_ceiling: options.ceiling,
    kinds: {
      approvals: "off",
      questions: options.shadowOnly ? "shadow" : "off",
      code_owner_reviews: "off",
      deployments: "off",
    },
    projects: { WRONG: { kinds: { questions: "off" } } },
  };
  await writeFile(config, JSON.stringify(configuration));
  await writeFile(probe, wake);
  const brokerLog = options.shadowOnly ? join(directory, "broker.jsonl") : undefined;
  if (brokerLog) await writeFile(brokerLog, "");
  await writeFile(
    monitoringPreload,
    `import { installMonitoringStartFixture } from ${JSON.stringify(monitoring)};
installMonitoringStartFixture("REPORTS-10", ${JSON.stringify(join(directory, "markers.jsonl"))});
`
  );
  await writeFile(
    join(directory, "dispatch"),
    '#!/bin/sh\nexec "$FIXTURE_BUN" --no-env-file "$FIXTURE_DISPATCH_SCRIPT" "$@"\n',
    { mode: 0o700 }
  );
  const env = {
    ...process.env,
    ...bunCacheOff,
    PATH: `${directory}:${process.env.PATH}`,
    XDG_STATE_HOME: state,
    OMP_SESSION_ID: session,
    FIXTURE_CONFIG: config,
    FIXTURE_BROKER_LOG: brokerLog,
    FIXTURE_BUN: process.execPath,
    FIXTURE_DISPATCH_SCRIPT: transport,
    OWNER_PROXY_DOWNTIME_ISSUE: "REPORTS-10",
    ...attestDispatchFixture(directory, server.url.origin),
  };
  async function run(args: string[], extra: Record<string, string | undefined> = {}) {
    if (stopping) throw new Error("The R13 fixture is closed");
    const child = Bun.spawn([process.execPath, "--no-env-file", ...args], {
      env: { ...env, ...extra },
      stdout: "pipe",
      stderr: "pipe",
    });
    children.add(child);
    try {
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stdout, stderr, signal: child.signalCode };
    } catch (error) {
      child.kill("SIGKILL");
      await child.exited;
      throw error;
    } finally {
      children.delete(child);
    }
  }
  async function runWorker(extra: NodeJS.ProcessEnv): Promise<Result> {
    if (stopping) throw new Error("The R13 fixture is closed");
    const workerEnv: Record<string, string> = {};
    for (const [key, value] of Object.entries({ ...env, ...extra })) {
      if (value !== undefined) workerEnv[key] = value;
    }
    const worker = new Worker(probe, { env: workerEnv, execArgv: [] });
    workers.add(worker);
    const { promise, resolve, reject } = Promise.withResolvers<string>();
    worker.once("message", resolve);
    worker.once("error", reject);
    worker.once("exit", (code) =>
      reject(new Error(`The R13 wake worker exited with code ${code}`))
    );
    try {
      return { code: 0, stdout: await promise, stderr: "" };
    } finally {
      if (!stopping) await worker.terminate();
      workers.delete(worker);
    }
  }
  async function runWakeProbe(
    cold: boolean,
    failures: readonly Failure[],
    minute: number,
    cut: Cut | "after-first-attempt",
    judgments: readonly Judgment[]
  ) {
    const at = new Date(Date.parse(time) + minute * 60_000).toISOString();
    const inputs = join(directory, "wake-failures.json");
    await writeFile(inputs, JSON.stringify(failures));
    const extra = {
      FIXTURE_FAILURES: inputs,
      FIXTURE_AT: at,
      FIXTURE_CUT: cut === true ? "before-plan" : cut || undefined,
      FIXTURE_JUDGMENTS: JSON.stringify(judgments),
      FIXTURE_DUE_COMMIT: options.dueCommit ? "1" : undefined,
      FIXTURE_DOCUMENT_BYTES: options.documentByteLimit?.toString(),
      FIXTURE_LOCK_WAKE: options.reportLock && (minute === 0 ? options.reportLock : "work"),
    };
    return cold ? run([probe], extra) : runWorker(extra);
  }
  const wakeWith =
    (cold: boolean): Fixture["wake"] =>
    async (failures, minute = 0, cut = false, judgments = []) => {
      const result = await runWakeProbe(cold, failures, minute, cut, judgments);
      expect(result.code, result.stderr || result.stdout).toBe(0);
      const wakeResult: WakeResult = JSON.parse(result.stdout);
      if (!cut) expect(wakeResult.deadline_exceeded).toBeUndefined();
      return wakeResult;
    };
  return {
    calls,
    logicalKey: (call) => call && logicalKeys.get(call),
    directory,
    origin: server.url.origin,
    ledger: openLedger(ledgerPath),
    stop,
    async configureReportTo(destination) {
      configuration.report_to = destination;
      await writeFile(config, JSON.stringify(configuration));
    },
    async journal() {
      const text = await readFile(join(state, "legion", "owner-proxy", "reports.jsonl"), "utf8");
      return text
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
    },
    cli: (action, attested = true) =>
      run(
        ["--preload", monitoringPreload, `${scripts}owner-proxy.ts`, action, "--config", config],
        attested
          ? {}
          : {
              OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined,
            }
      ),
    seedNotice: () => run([probe], { FIXTURE_AT: time, FIXTURE_SEED_NOTICE: "1" }),
    seedMigrated: (failure) =>
      run([probe], { FIXTURE_AT: time, FIXTURE_SEED_MIGRATED: JSON.stringify(failure) }),
    stageStandalone: (failure) =>
      run([probe], {
        FIXTURE_AT: time,
        FIXTURE_STANDALONE_FAILURE: JSON.stringify(failure),
      }),
    async crashWake(failure) {
      const result = await runWakeProbe(true, [failure], 0, "after-first-attempt", []);
      expect(result.signal, result.stderr || result.stdout).toBe("SIGKILL");
      expect(result.stdout).toBe("");
    },
    coldWake: wakeWith(true),
    wake: wakeWith(false),
  };
}

function incidents(count: number, distinct: boolean, start = 0): Failure[] {
  const types = ["cannot_judge", "source_unreadable", "judge_failed", "queue_wait", "missed_event"];
  return Array.from({ length: count }, (_, index) => {
    const number = start + index;
    const type = distinct ? types[index % types.length] : "missed_event";
    if (!type) throw new Error("The incident fixture requires a failure type");
    return {
      type,
      ...(distinct ? {} : { sourceFailure, recoveredFrom: "source_unreadable" as const }),
      kind: "questions",
      item: `dispatch://ITEM-${100 + number}/ask/fixture`,
      key: `report-${number}`,
      message: `Diagnostic for item ${number}.`,
    };
  });
}

test("a contended report flush returns listed work and delivers its notice on the next wake", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const failure = {
        type: "follow_failed",
        kind: "questions",
        key: "staged-before-the-report-lock",
        item: liveWork,
        message: "The wake must deliver this notice after the report lock is released.",
      };
      const first = await rig.wake([failure]).catch((error: unknown) => ({
        error: error instanceof Error ? error.stack : String(error),
      }));
      const listed = (await rig.ledger.readDays()).findLast(({ type }) => type === "wake");
      expect(listed, JSON.stringify(first)).toMatchObject({
        work: [{ kind: "questions", item: liveWork }],
      });
      expect(first).toMatchObject({ work: [{ kind: "questions", item: liveWork }] });
      expect(rig.calls.filter(({ method }) => method === "POST")).toEqual([]);

      await rig.coldWake([], 5);
      expect(rig.calls.filter(({ method }) => method === "POST")).toMatchObject([
        { path: commentPath, body: { body: expect.stringContaining(failure.message) } },
      ]);
    },
    { reportLock: "journal" }
  );
});

test("a contended report replay does not hide a later ledger append failure", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [saved, fresh] = incidents(2, true);
      if (!saved || !fresh) throw new Error("Expected two distinct failures");
      const seeded = await rig.seedMigrated(saved);
      expect(seeded.code, seeded.stderr).toBe(0);
      expect(seeded.stdout).toContain("no confirmed receipt");
      expect(rig.calls.filter(({ method }) => method === "POST")).toHaveLength(1);

      const outcome = await rig.wake([fresh]).catch((error: unknown) => ({
        error: error instanceof Error ? error.message : String(error),
      }));
      const listed = (await rig.ledger.readDays()).findLast(({ type }) => type === "wake");
      expect(listed).toMatchObject({ work: [{ kind: "questions", item: liveWork }] });
      expect(outcome).toEqual({ error: "Cannot append report observation: ENOSPC" });
      expect(rig.calls.filter(({ method }) => method === "POST")).toHaveLength(1);
    },
    { fault: "lost notice response", reportLock: "replay" }
  );
});

test.each(["start", "wake"] as const)(
  "R13 refuses missing report_to before %s creates any file or request",
  async (action) => {
    await withFixture(
      undefined,
      async (rig) => {
        const before = (await readdir(rig.directory)).sort();
        const result = await rig.cli(action);
        expect(result.code).not.toBe(0);
        expect(result.stdout + result.stderr).toContain("report_to");
        expect(rig.calls).toEqual([]);
        expect((await readdir(rig.directory)).sort()).toEqual(before);
      },
      { ledger: "dispatch://LEDGER-19/artifact/ledger" }
    );
  }
);

test("R13 writes to the named file without invoking a Dispatch sender", async () => {
  await withFixture(fixtureFile, async (rig) => {
    const initial = await rig.cli("start");
    expect(initial.code, initial.stdout + initial.stderr).toBe(0);
    const result = await rig.cli("start", false);
    expect(result.code, result.stdout + result.stderr).toBe(0);
    await rig.wake(incidents(1, false));
    expect(rig.calls).toEqual([]);
    expect(await readFile(join(rig.directory, "owner-reports.jsonl"), "utf8")).toContain(
      "Diagnostic for item 0."
    );
  });
});

test("a standalone failure joins the next cold wake only once under the named-file ceiling", async () => {
  await withFixture(
    fixtureFile,
    async (rig) => {
      const failure = {
        type: "follow_failed",
        kind: "questions",
        key: "the worker's durable failure",
        item: "dispatch://ITEM-100/ask/fixture",
        message: "The standalone worker could not finish this act.",
      };
      const destination = join(rig.directory, "owner-reports.jsonl");
      for (let attempt = 0; attempt < 2; attempt++) {
        const staged = await rig.stageStandalone(failure);
        expect(staged.code, staged.stderr).toBe(0);
        expect(JSON.parse(staged.stdout)).toBe(true);
        expect(await Bun.file(destination).exists()).toBe(false);
      }
      await rig.coldWake(incidents(1, true, 1), 5);
      await rig.wake([], 10);
      const reports = (await readFile(destination, "utf8"))
        .trim()
        .split("\n")
        .map((row) => JSON.parse(row));
      expect(reports).toMatchObject([{ failure: { type: "failure_summary" } }]);
      expect(reports[0].failure.message).toContain(failure.message);
      expect(reports[0].failure.message).toContain("Diagnostic for item 1.");
      const observations = (await rig.ledger.readDays()).filter(
        ({ failure_type }) => failure_type === failure.type
      );
      expect(observations).toMatchObject([
        {
          failure_key: failure.key,
          failure_item: failure.item,
          failure_at: time,
          report_notice_key: reports[0].notice_key,
        },
      ]);
      expect(rig.calls).toEqual([]);
    },
    { ceiling: 1 }
  );
});

test("R13 uses the same final summary ceiling at the named file", async () => {
  await withFixture(
    fixtureFile,
    async (rig) => {
      await rig.wake(incidents(3, true));
      const output = await readFile(join(rig.directory, "owner-reports.jsonl"), "utf8");
      expect(output.trimEnd().split("\n")).toHaveLength(1);
      for (const { message } of incidents(3, true)) expect(output).toContain(message);
      expect(rig.calls).toEqual([]);
    },
    { ceiling: 1 }
  );
});

test.each([50, 51])("R13 uses the named file for the complete %i-item list", async (count) => {
  await withFixture(
    fixtureFile,
    async (rig) => {
      const failures = incidents(count, true);
      await rig.wake(failures);
      await rig.wake([], 5);
      const output = await readFile(join(rig.directory, "owner-reports.jsonl"), "utf8");
      const rows = output
        .trimEnd()
        .split("\n")
        .map((row) => JSON.parse(row));
      expect(rows).toHaveLength(1);
      const [row] = rows;
      if (count === 51) {
        expect(row.failure.message).toContain("51 causes, 51 items");
        expect(row.failure.message).toContain(`owner-reports.jsonl#${row.notice_key}`);
        expect(row.failure.message).not.toContain(failures[50]?.item);
        expect(typeof row.full_list).toBe("string");
      } else {
        expect(row.full_list).toBeUndefined();
      }
      const list = row.full_list ?? row.failure.message;
      for (const { item } of failures) expect(list.split(item).length - 1).toBe(1);
      expect(rig.calls).toEqual([]);
    },
    { ceiling: 1 }
  );
});

test.each([16_000, 16_001])(
  "R13 applies the UTF-16 limit to %i astral characters",
  async (count) => {
    await withFixture(fixtureFile, async (rig) => {
      const item = "dispatch://ITEM-100/ask/fixture";
      const message = "🙂".repeat(count);
      await rig.wake([
        { type: "cannot_judge", key: "astral-diagnostic", kind: "questions", item, message },
      ]);
      const text = await readFile(join(rig.directory, "owner-reports.jsonl"), "utf8");
      const row = JSON.parse(text);
      if (count === 16_001) {
        expect(row.failure.message).toContain("1 cause, 1 item.");
        expect(row.failure.message).toContain(`owner-reports.jsonl#${row.notice_key}`);
        expect(row.failure.message.length).toBeLessThanOrEqual(32_000);
        expect(row.full_list.split(item)).toHaveLength(2);
        expect(row.full_list.endsWith(message)).toBe(true);
      } else {
        expect(row.failure.message).toBe(message);
        expect(row.full_list).toBeUndefined();
      }
      expect(rig.calls).toEqual([]);
    });
  }
);

test("R13 writes a shadow-only full list as the session without an owner write grant", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const item = "dispatch://ITEM-100/ask/shadow-full-list";
      const message = `The shadow verdict needs a full list. ${"🙂".repeat(16_001)}`;
      await rig.coldWake([{ type: "cannot_judge", kind: "questions", item, message }]);
      const brokerLog = await readFile(join(rig.directory, "broker.jsonl"), "utf8");
      expect(brokerLog).not.toContain("REPORT_WRITER");
      const posts = rig.calls.filter(({ method }) => method === "POST");
      expect(posts.map(({ path, key }) => ({ path, key }))).toEqual([
        { path: artifactPath, key: null },
        { path: commentPath, key: expect.stringMatching(wireKey) },
      ]);
      const slug = String(posts[0]?.body.name).replace(/\.md$/, "-md");
      expect(posts[1]?.body.body).toContain(`Full list: dispatch://REPORTS-8/artifact/${slug}@v1`);
      const version = await fetch(`${rig.origin}${versionPath}`);
      expect(version.status).toBe(200);
      const receipt = await version.json();
      expect(receipt).toMatchObject({
        number: 1,
        authors: [{ kind: "session", id: session, proven: true }],
      });
      expect(receipt.markdown).toContain(item);
      expect(receipt.markdown).toContain("The shadow verdict needs a full list.");
      expect(receipt.markdown.match(/🙂/gu)).toHaveLength(16_001);
    },
    { ceiling: 1, shadowOnly: true }
  );
});

test.each(["a proved receipt", "authoritative absence after expiry"] as const)(
  "R13 reconciles a saved owner-keyed full list with %s",
  async (outcome) => {
    await withFixture(
      "dispatch://REPORTS-8",
      async (rig) => {
        const item = "dispatch://ITEM-100/ask/saved-owner-full-list";
        const message = "🙂".repeat(16_001);
        await rig.wake(
          [{ type: "cannot_judge", kind: "questions", item, message }],
          0,
          "before-first-post"
        );
        expect(rig.calls).toEqual([]);
        const state = join(rig.directory, "state", "legion", "owner-proxy");
        const [plan] = (await readFile(join(state, "reports.jsonl.failure-causes.jsonl"), "utf8"))
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line));
        const { key, name, content, slug } = plan.notices[0].fullList;
        const journal = join(state, "reports.jsonl.dispatch-creates.jsonl");
        const identity = { origin: rig.origin, key, path: artifactPath };
        const requestKey = crypto.randomUUID();
        const login = JSON.stringify({
          kind: "user",
          person: "owner@example.org",
          session: null,
          service: null,
          grantAlias: "REPORT_WRITER",
        });
        const savedRows = [
          {
            ...identity,
            type: "dispatch_create_attempt",
            session,
            requestKey,
            body: { name, content },
          },
          {
            ...identity,
            type: "dispatch_create_started",
            login,
            at: Date.parse(time),
            endpoint: artifactPath,
          },
        ];
        await writeFile(journal, `${savedRows.map((row) => JSON.stringify(row)).join("\n")}\n`, {
          mode: 0o600,
        });

        const receiptPath = `${artifactPath}&slug=${slug}`;
        if (outcome === "a proved receipt") {
          const stored = await fetch(rig.origin + artifactPath, {
            method: "POST",
            headers: { "Content-Type": "application/json", "Idempotency-Key": requestKey },
            body: JSON.stringify({ name, content, actor: { kind: "session", id: session } }),
          });
          expect(stored.status).toBe(201);
          await rig.coldWake([], 5);
          expect(rig.calls.slice(1).map(({ method, path }) => [method, path])).toEqual([
            ["GET", receiptPath],
            ["GET", versionPath],
            ["POST", commentPath],
          ]);
          expect(rig.calls.at(-1)?.body.body).toContain(
            `Full list: dispatch://REPORTS-8/artifact/${slug}@v1`
          );
          expect(await readFile(join(rig.directory, "broker.jsonl"), "utf8")).not.toContain(
            "REPORT_WRITER"
          );
          return;
        }

        await rig.wake([], 5);
        await rig.wake([], 24 * 60 + 5);
        expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
          ["GET", receiptPath],
          ["GET", receiptPath],
        ]);

        await rig.coldWake([], 24 * 60 + 10);
        expect(await readFile(join(rig.directory, "broker.jsonl"), "utf8")).not.toContain(
          "REPORT_WRITER"
        );
        const posts = rig.calls.filter(({ method }) => method === "POST");
        expect(posts).toMatchObject([
          {
            path: artifactPath,
            key: null,
            body: { name, content, actor: { kind: "session", id: session } },
          },
          {
            path: commentPath,
            key: expect.stringMatching(wireKey),
            body: {
              body: expect.stringContaining(`Full list: dispatch://REPORTS-8/artifact/${slug}@v1`),
            },
          },
        ]);
        const next = rig.logicalKey(posts[0]);
        expect(next).toBeDefined();
        expect(next).not.toEqual(key);
        const rows = (await readFile(journal, "utf8"))
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(rows).toContainEqual(
          expect.objectContaining({
            type: "dispatch_create_superseded",
            key,
            previousEndpoint: artifactPath,
            next: expect.objectContaining({
              path: artifactPath,
              logicalKey: next,
              keyed: false,
              body: { name, content, actor: { kind: "session", id: session } },
            }),
          })
        );
        const checked = rig.calls.findIndex((call) => call.path === versionPath);
        expect(checked).toBeGreaterThanOrEqual(0);
        expect(checked).toBeLessThan(
          rig.calls.findIndex(({ method, path }) => method === "POST" && path === commentPath)
        );
      },
      {
        ceiling: 1,
        fault: outcome === "a proved receipt" ? undefined : "unreadable saved artifact history",
        shadowOnly: true,
      }
    );
  }
);

test("R13 links a complete bounded Dispatch list from its one comment", async () => {
  const documentByteLimit = 512;
  const batch = incidents(3, true);
  const first = batch[0];
  if (!first) throw new Error("Expected the first diagnostic");
  const diagnosticBody = `A diagnostic\n\`\`\`\n:::ask fixture\n${"🙂界".repeat(75)}\nEnd of diagnostic.`;
  first.message = `NUL:\0\n${diagnosticBody}`;
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      await rig.wake(batch);
      const sent = [...rig.calls];
      const comments = sent.filter(
        ({ method, path }) => method === "POST" && path.startsWith("/api/v2/comments?issue=")
      );
      expect(comments).toHaveLength(1);
      const [comment] = comments;
      if (!comment) throw new Error("Expected one comment linking the full list");
      expect(comment.path).toBe(commentPath);
      expect(comment.body.body).toContain("3 causes, 3 items.");
      const entry = String(comment.body.body).match(
        /Full list: dispatch:\/\/REPORTS-8\/artifact\/([a-z0-9-]+)@v1/
      )?.[1];
      if (!entry) throw new Error("The notice did not link its entry document");
      const entryPost = sent.findIndex(
        ({ method, path, body }) =>
          method === "POST" &&
          path === artifactPath &&
          String(body.name) === `${entry.slice(0, -3)}.md`
      );
      expect(entryPost).toBeGreaterThanOrEqual(0);
      const commentPost = sent.indexOf(comment);

      const seen = new Set<string>();
      const pending = [entry];
      let diagnostic = "";
      while (pending.length) {
        const slug = pending.shift();
        if (!slug) throw new Error("Expected a linked document slug");
        expect(seen.has(slug)).toBe(false);
        seen.add(slug);
        const artifact = await fetch(`${rig.origin}${artifactPath}&slug=${slug}`);
        expect(artifact.status).toBe(200);
        const {
          items: [{ id, issue_key }],
        } = (await artifact.json()) as { items: [{ id: string; issue_key: string }] };
        expect(typeof id).toBe("string");
        expect(issue_key).toBe("REPORTS-8");
        const path = `/api/v2/artifacts/${id}/versions/1`;
        const version = await fetch(`${rig.origin}${path}`);
        expect(version.status).toBe(200);
        const { markdown, number, authors } = (await version.json()) as {
          markdown: unknown;
          number: unknown;
          authors: unknown;
        };
        expect(number).toBe(1);
        expect(authors).toMatchObject([{ id: session, kind: "session", proven: true }]);
        if (typeof markdown !== "string") throw new Error("Expected first-version Markdown");
        expect(Buffer.byteLength(markdown, "utf8")).toBeLessThanOrEqual(documentByteLimit);
        const verified = sent.findIndex((call) => call.method === "GET" && call.path === path);
        expect(verified).toBeGreaterThanOrEqual(0);
        expect(verified).toBeLessThan(slug === entry ? commentPost : entryPost);

        const outside = markdown.replace(
          /^([`~]{3,})text\n([\s\S]*?)\n\1$/gm,
          (_: string, _fence: string, text: string) => {
            diagnostic += text;
            return "";
          }
        );
        for (const match of outside.matchAll(
          /^\[(?:Part \d+ \(\d+ items?\)|More parts)\]\(dispatch:\/\/REPORTS-8\/artifact\/([a-z0-9-]+)@v1\)$/gm
        )) {
          if (match[1]) pending.push(match[1]);
        }
      }
      expect(seen.size).toBeGreaterThan(2);
      const documents = sent.filter(
        ({ method, path }) => method === "POST" && path === artifactPath
      );
      expect(documents).toHaveLength(seen.size);
      expect(new Set(documents.map((call) => rig.logicalKey(call))).size).toBe(seen.size);
      for (const { key } of documents) expect(key).toBeNull();
      const references = Array.from(
        diagnostic.matchAll(
          /^- (\w+) at .* \(questions (dispatch:\/\/ITEM-\d+\/ask\/fixture)\)$/gm
        ),
        (match) => match.slice(1)
      );
      expect(references).toEqual(batch.map(({ type, item }) => [type, item ?? ""]));
      expect(diagnostic).toContain(`NUL:\\u0000\n${diagnosticBody}`);
      for (const { message } of batch.slice(1)) expect(diagnostic).toContain(message);
    },
    { ceiling: 1, documentByteLimit }
  );
});

test("R13 resumes a begun part on the same issue after a temporary file destination", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const batch = incidents(3, true);
      const first = batch[0];
      if (!first) throw new Error("Expected the first diagnostic");
      first.message = "🙂界".repeat(75);
      await rig.coldWake(batch);
      const [begun] = rig.calls;
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
        ["POST", artifactPath],
        ["GET", expect.stringContaining(`${artifactPath}&slug=`)],
      ]);
      const failed = (await rig.ledger.readDays()).filter(
        ({ state }) => state === "delivery_failed"
      );
      expect(failed).toMatchObject([{ owner_delivered: false, delivery_pending: ["owner"] }]);
      expect(failed[0]?.delivery_key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);

      const plan = await readFile(
        join(rig.directory, "state", "legion", "owner-proxy", "reports.jsonl.failure-causes.jsonl"),
        "utf8"
      );
      const [snapshot] = plan
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      const [saved] = snapshot.notices;
      expect(saved.key).toBe(failed[0]?.delivery_key);
      expect(saved.destination).toBe("dispatch://REPORTS-8");
      expect(saved.fullList.parts.length).toBeGreaterThan(1);
      expect(saved.fullList.parts[0]).toMatchObject({
        key: rig.logicalKey(begun),
        name: begun?.body.name,
        content: begun?.body.content,
      });
      expect(saved.fullList.key).not.toBe(rig.logicalKey(begun));

      await rig.configureReportTo(fixtureFile);
      await rig.wake([], 5);
      expect(rig.calls).toHaveLength(2);

      const [next] = incidents(1, true, 51);
      if (!next) throw new Error("Expected a failure for the next wake");
      await rig.configureReportTo("dispatch://REPORTS-8");
      await rig.coldWake([next], 10);
      const replay = rig.calls.slice(2);
      const posts = replay.filter(({ method }) => method === "POST");
      expect(replay.slice(0, 2)).toMatchObject([
        { method: "GET", path: `${artifactPath}&slug=${saved.fullList.parts[0].slug}` },
        { method: "GET", path: "/api/v2/artifacts/full-list/versions/1" },
      ]);
      expect(posts.some((call) => rig.logicalKey(call) === rig.logicalKey(begun))).toBe(false);
      expect(
        posts.slice(0, -1).map((call) => ({ ...call, key: rig.logicalKey(call) }))
      ).toMatchObject(
        [...saved.fullList.parts.slice(1), saved.fullList].map(({ key, name, content }) => ({
          key,
          path: artifactPath,
          body: { name, content },
        }))
      );
      const comment = posts.at(-1);
      expect(comment).toMatchObject({ path: commentPath, key: expect.stringMatching(wireKey) });
      const body = comment?.body.body;
      expect(body).toContain(`dispatch://REPORTS-8/artifact/${saved.fullList.slug}@v1`);
      expect(body).toBe(`${saved.body}\n\n<!-- owner-proxy-report:${saved.key} -->`);
      expect(
        replay.filter(({ method, path }) => method === "GET" && path.endsWith("/versions/1"))
      ).toHaveLength(saved.fullList.parts.length + 1);
      expect(
        (await rig.ledger.readDays()).filter(({ owner_delivered }) => owner_delivered)
      ).toMatchObject([{ delivery_key: saved.key, delivery_destination: "dispatch://REPORTS-8" }]);

      await rig.wake([], 15);
      const newest = rig.calls.filter(({ method }) => method === "POST").at(-1);
      expect(newest).toMatchObject({
        path: commentPath,
        body: { body: expect.stringContaining(next.message) },
      });
    },
    { ceiling: 1, documentByteLimit: 512, fault: "lost part response" }
  );
});

test("R13 starts no new writes on the old issue after a partial document moves", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const batch = incidents(3, true);
      const first = batch[0];
      if (!first) throw new Error("Expected the first diagnostic");
      first.message += `\n${"🙂界".repeat(75)}`;
      await rig.coldWake(batch);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
        ["POST", artifactPath],
        ["GET", expect.stringContaining(`${artifactPath}&slug=`)],
      ]);
      const begun = rig.calls[0];
      const before = rig.calls.length;
      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.coldWake([], 5);

      const recovery = rig.calls.slice(before);
      const posts = recovery.filter(({ method }) => method === "POST");
      expect(posts.filter(({ path }) => path === artifactPath || path === commentPath)).toEqual([]);
      expect(recovery.slice(0, 2)).toMatchObject([
        { method: "GET", path: expect.stringContaining(`${artifactPath}&slug=`) },
        { method: "GET", path: versionPath },
      ]);
      const documents = posts.filter(({ path }) => path === nextArtifactPath);
      expect(documents.length).toBeGreaterThan(1);
      expect(documents.every((call) => rig.logicalKey(call) !== rig.logicalKey(begun))).toBe(true);
      expect(documents.find(({ body }) => body.name === begun?.body.name)?.body.content).toBe(
        begun?.body.content
      );
      const notice = posts.at(-1);
      if (!notice || notice.path !== nextPath) throw new Error("Expected the notice on REPORTS-9");
      const entry = String(notice.body.body).match(
        /Full list: dispatch:\/\/REPORTS-9\/artifact\/([a-z0-9-]+)@v1/
      )?.[1];
      if (!entry)
        throw new Error(
          `The notice did not link its list on the configured issue: ${notice.body.body}`
        );
      const pending = [entry];
      const visited = new Set<string>();
      const diagnostics = [];
      while (pending.length) {
        const slug = pending.pop();
        if (!slug || visited.has(slug)) throw new Error("Expected a distinct linked document");
        visited.add(slug);
        const linked = await fetch(`${rig.origin}${nextArtifactPath}&slug=${slug}`);
        expect(linked.status).toBe(200);
        const {
          items: [{ id }],
        } = (await linked.json()) as { items: [{ id: string }] };
        const version = `/api/v2/artifacts/${id}/versions/1`;
        const verifiedAt = recovery.findIndex(({ path }) => path === version);
        expect(verifiedAt).toBeGreaterThan(0);
        expect(verifiedAt).toBeLessThan(recovery.indexOf(notice));
        const { markdown } = (await (await fetch(`${rig.origin}${version}`)).json()) as {
          markdown: string;
        };
        expect(markdown).not.toContain("](dispatch://REPORTS-8/artifact/");
        diagnostics.push(markdown);
        for (const match of markdown.matchAll(
          /\]\(dispatch:\/\/REPORTS-9\/artifact\/([a-z0-9-]+)@v1\)/g
        )) {
          if (match[1]) pending.push(match[1]);
        }
      }
      expect(visited.size).toBe(documents.length);
      for (const { message } of batch) {
        expect(diagnostics.join("\n")).toContain(message.split("\n", 1)[0] ?? message);
      }
      expect((await rig.ledger.readDays()).some(({ owner_delivered }) => owner_delivered)).toBe(
        false
      );

      await rig.configureReportTo("dispatch://REPORTS-8");
      const retry = rig.calls.length;
      await rig.coldWake([], 10);
      const [check, replay, uncertainty] = rig.calls.slice(retry);
      expect(check).toEqual({ method: "GET", path: nextPath, key: null, body: {} });
      expect(replay).toEqual(notice);
      expect(uncertainty).toMatchObject({
        method: "POST",
        path: commentPath,
        body: {
          body: expect.stringContaining("The owner proxy could not confirm a Dispatch create"),
        },
      });
      expect(uncertainty?.key).not.toBe(notice.key);
      expect(rig.calls.slice(retry)).toHaveLength(3);
      const allPosts = [begun, ...posts, notice, uncertainty];
      expect(rig.calls.filter(({ method }) => method === "POST")).toEqual(allPosts);
      expect(
        (await rig.ledger.readDays()).filter(({ owner_delivered }) => owner_delivered)
      ).toMatchObject([
        { delivery_key: rig.logicalKey(notice), delivery_destination: "dispatch://REPORTS-9" },
        { delivery_key: rig.logicalKey(uncertainty), delivery_destination: "dispatch://REPORTS-8" },
      ]);
      await rig.wake([], 15);
      expect(rig.calls.filter(({ method }) => method === "POST")).toEqual(allPosts);
    },
    { ceiling: 1, documentByteLimit: 512, fault: "lost part response", loseFirstMovedNotice: true }
  );
});

test("R13 sends at the current issue after readback finds no old artifact", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [failure] = incidents(1, true);
      if (!failure) throw new Error("Expected a failure for the full list");
      await rig.coldWake([{ ...failure, message: "🙂".repeat(16_001) }]);
      const [firstPost, firstRead] = rig.calls;
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
        ["POST", artifactPath],
        ["GET", expect.stringContaining(`${artifactPath}&slug=`)],
      ]);
      const pending = (await rig.ledger.readDays()).find(
        ({ state }) => state === "delivery_failed"
      );
      expect(pending?.owner_delivered).toBe(false);
      expect(pending?.delivery_key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);

      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.coldWake([], 5);
      const recovery = rig.calls.slice(2);
      expect(recovery[0]).toEqual(firstRead);
      const newWrites = recovery.filter(({ method }) => method === "POST");
      expect(newWrites.map(({ path }) => path)).toEqual([nextArtifactPath, nextPath]);
      expect(rig.logicalKey(newWrites[0])).not.toBe(rig.logicalKey(firstPost));
      expect(newWrites[0]?.body.content).toBe(firstPost?.body.content);
      expect(newWrites[1]).toMatchObject({
        key: expect.stringMatching(wireKey),
        body: { body: expect.stringContaining("Full list: dispatch://REPORTS-9/artifact/") },
      });
      const logicalKey = pending?.delivery_key;
      if (typeof logicalKey !== "string") throw new Error("The failed notice has no saved key");
      expect(rig.logicalKey(newWrites[1])).toBe(logicalKey);
      expect(
        (await rig.ledger.readDays()).filter(({ owner_delivered }) => owner_delivered)
      ).toMatchObject([
        { delivery_key: pending?.delivery_key, delivery_destination: "dispatch://REPORTS-9" },
      ]);
    },
    { ceiling: 1, fault: "old document replay refused" }
  );
});

test("R13 identifies the moved notice's issue when its receipt cannot be read", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [failure] = incidents(1, true);
      if (!failure?.item) throw new Error("Expected a failure for the full list");
      await rig.coldWake([{ ...failure, message: "🙂".repeat(16_001) }]);

      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.coldWake([], 5);
      const notice = rig.calls.find(({ method, path }) => method === "POST" && path === nextPath);
      if (!notice) throw new Error("Expected the moved notice's first POST");
      expect(notice.key).toMatch(wireKey);
      expect(
        (await rig.ledger.readDays()).find(
          ({ delivery_key, state }) =>
            delivery_key === rig.logicalKey(notice) && state === "unknown"
        )
      ).toMatchObject({ owner_delivered: false });

      const before = rig.calls.length;
      await rig.coldWake([], 10);
      const writes = rig.calls.slice(before).filter(({ method }) => method === "POST");
      expect(writes).toHaveLength(2);
      expect(writes[0]).toEqual(notice);
      expect(writes[1]).toMatchObject({ path: nextPath });
      expect(writes[1]?.body.body).toContain(
        "The owner proxy could not confirm a Dispatch create for dispatch://REPORTS-9."
      );
    },
    {
      ceiling: 1,
      fault: "lost part response",
      loseFirstMovedNotice: true,
      loseFirstMovedNoticeRead: true,
    }
  );
});

test.each(["document author", "document content"] as const)(
  "R13 holds the linked comment after wrong %s and counts its saved slot on recovery",
  async (fault) => {
    await withFixture(
      "dispatch://REPORTS-8",
      async (rig) => {
        const [failure] = incidents(1, true);
        if (!failure?.item) throw new Error("Expected one failure with an item");
        const message = "🙂".repeat(16_001);
        await rig.coldWake([{ ...failure, message }]);
        expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
          ["POST", artifactPath],
          ["GET", expect.stringContaining(`${artifactPath}&slug=`)],
          ["GET", versionPath],
        ]);
        const [document] = rig.calls;
        expect(document?.key).toBeNull();
        expect(String(document?.body.content).match(/🙂/gu)).toHaveLength(16_001);
        const records = await rig.ledger.readDays();
        expect(records.filter(({ state }) => state === "delivery_failed")).toMatchObject([
          {
            owner_delivered: false,
            delivery_pending: ["owner"],
            delivery_errors: [expect.stringContaining("session artifact command requires history")],
          },
        ]);
        const failureKey = records.find(({ state }) => state === "delivery_failed")?.delivery_key;
        if (typeof failureKey !== "string")
          throw new Error("The failed document has no saved notice key");
        expect(failureKey).toMatch(/^owner-proxy:[a-f0-9]{64}$/);

        await rig.configureReportTo("dispatch://REPORTS-9");
        const pending = incidents(1, true, 51);
        await rig.coldWake(pending, 5);
        const resumed = rig.calls.filter(({ method }) => method === "POST");
        expect(resumed.map(({ path }) => path)).toEqual([artifactPath, nextArtifactPath, nextPath]);
        expect(rig.logicalKey(resumed[1])).not.toBe(rig.logicalKey(document));
        expect(resumed[1]?.body.content).toBe(document?.body.content);
        expect(rig.logicalKey(resumed[2])).toBe(failureKey);
        const comment = String(resumed[2]?.body.body);
        expect(comment).toMatch(/1 cause, 1 item/);
        expect(comment).toContain(failure.item);
        expect(comment).toContain("dispatch://REPORTS-9/artifact/");
        expect(comment.length).toBeLessThanOrEqual(32_000);
        expect(
          (await rig.ledger.readDays()).filter(({ owner_delivered }) => owner_delivered)
        ).toMatchObject([
          { delivery_key: failureKey, delivery_destination: "dispatch://REPORTS-9" },
        ]);
        await rig.wake([], 10);
        expect(rig.calls.filter(({ method }) => method === "POST").map(({ path }) => path)).toEqual(
          [artifactPath, nextArtifactPath, nextPath, nextPath]
        );
      },
      { fault, ceiling: 1 }
    );
  }
);

test("R13 lets a healthy notice send while its sibling's documents stay unreadable", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [first, next] = incidents(2, true);
      if (!first || !next) throw new Error("Expected two distinct failures");
      await rig.coldWake([{ ...first, message: "🙂".repeat(16_001) }]);
      expect(rig.calls.filter(({ method }) => method === "POST").map(({ path }) => path)).toEqual([
        artifactPath,
      ]);
      const failed = (await rig.ledger.readDays()).find(({ state }) => state === "delivery_failed");
      expect(failed?.delivery_key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);

      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.coldWake([next], 5);
      const writes = rig.calls.filter(({ method }) => method === "POST");
      expect(writes.map(({ path }) => path)).toEqual([artifactPath, nextArtifactPath, nextPath]);
      expect(writes[1]?.body.content).toBe(writes[0]?.body.content);
      expect(writes[2]?.body.body).toContain(next.message);
      expect(rig.calls.filter(({ path }) => path === versionPath)).toHaveLength(2);
      const records = await rig.ledger.readDays();
      expect(records.filter(({ owner_delivered }) => owner_delivered)).toMatchObject([
        { delivery_key: rig.logicalKey(writes[2]), delivery_destination: "dispatch://REPORTS-9" },
      ]);
      expect(
        records.filter(({ delivery_key }) => delivery_key === failed?.delivery_key).at(-1)
      ).toMatchObject({ owner_delivered: false, delivery_pending: ["owner"] });
    },
    { ceiling: 1, fault: "persistent document content" }
  );
});

test("R13 records a refused full list and sends one bounded explanation on the next wake", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [failure] = incidents(1, true);
      if (!failure) throw new Error("Expected one failure");
      const message = `Diagnostic kept in the report journal. ${"🙂".repeat(16_001)}`;
      await rig.coldWake([{ ...failure, message }]);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", artifactPath]]);
      const records = await rig.ledger.readDays();
      const refused = records.filter(({ state }) => state === "refused");
      expect(refused).toMatchObject([
        {
          owner_delivered: false,
          delivery_refusal_code: "CAP_EXCEEDED",
          delivery_destination: "dispatch://REPORTS-8",
        },
      ]);
      const state = join(rig.directory, "state", "legion", "owner-proxy");
      const plan = await readFile(join(state, "reports.jsonl.failure-causes.jsonl"), "utf8");
      const [snapshot] = plan
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      const [saved] = snapshot.notices;
      expect(saved.key).toBe(refused[0]?.delivery_key);
      expect(saved.fullList).toMatchObject({
        content: rig.calls[0]?.body.content,
        key: rig.logicalKey(rig.calls[0]),
      });
      expect(snapshot.observations).toMatchObject([{ failure: { item: failure.item, message } }]);

      await rig.coldWake([], 5);
      await rig.wake([], 10);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
        ["POST", artifactPath],
        ["POST", commentPath],
      ]);
      const diagnostic = String(rig.calls[1]?.body.body);
      expect(diagnostic).toContain("CAP_EXCEEDED");
      expect(diagnostic).toContain(saved.key);
      expect(diagnostic).not.toContain("/artifact/");
      expect(diagnostic.length).toBeLessThanOrEqual(32_000);
    },
    { fault: "document refused", ceiling: 1 }
  );
});

function sourceIncidents(count: number, start = 0): Failure[] {
  return incidents(count, false, start).map(({ kind, item, key, message }) => ({
    type: "source_unreadable",
    sourceFailure,
    kind,
    item,
    key,
    message,
  }));
}

test("R13 groups 18 reports of one source and failure class under a ceiling of 19", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const batch = sourceIncidents(18);
      await rig.wake(batch);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", commentPath]]);
      for (const { item } of batch) expect(rig.calls[0]?.body.body).toContain(item);
      expect(rig.calls[0]?.key).toMatch(wireKey);
      expect(rig.logicalKey(rig.calls[0])).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
    },
    { ceiling: 19 }
  );
});

test("R13 varies only the ceiling and includes every overflow cause before destination cutover", async () => {
  const batch = incidents(5, true);
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      await rig.wake(batch);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual(
        Array.from({ length: 5 }, () => ["POST", commentPath])
      );
      expect(rig.calls.map(({ body }) => body.body)).toEqual(
        batch.map(({ message }) => expect.stringContaining(message))
      );
    },
    { ceiling: 5 }
  );
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      await rig.wake(batch);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual(
        Array.from({ length: 3 }, () => ["POST", commentPath])
      );
      expect(rig.calls[0]?.body.body).toContain(batch[0]?.message);
      expect(rig.calls[1]?.body.body).toContain(batch[1]?.message);
      for (const { message } of batch.slice(2)) expect(rig.calls[2]?.body.body).toContain(message);
      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.wake([], 5);
      expect(rig.calls).toHaveLength(3);
    },
    { ceiling: 3 }
  );
});

test("R13 records continuing failure details, keeps an open cause over an incomplete wake, then reopens after clear", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    await rig.wake(sourceIncidents(1));
    await rig.wake(sourceIncidents(1, 1), 5);
    expect(await rig.wake([], 10, true)).toHaveProperty("deadline_exceeded", true);
    await rig.wake(sourceIncidents(1, 2), 15);
    expect(rig.calls).toHaveLength(1);
    expect(JSON.stringify(await rig.ledger.readDays())).toContain("Diagnostic for item 2.");
    expect(await rig.wake([], 20)).toMatchObject({ sources: { questions: { ok: true } } });
    expect(rig.calls).toHaveLength(2);
    expect(rig.calls[1]?.method).toBe("POST");
    expect(rig.calls[1]?.path).toBe(commentPath);
    expect(rig.calls[1]?.body.body).toContain("The source recovered and found no missed events.");
    await rig.wake(sourceIncidents(1, 3), 25);
    const observed = (await rig.ledger.readDays()).filter(({ state }) => state === "observed");
    expect(observed.map(({ report_cause }) => report_cause)).toEqual(
      Array(4).fill(JSON.stringify(["source_unreadable", "source", "questions"]))
    );
    expect(rig.calls.map(({ body }) => body.body)).toEqual([
      expect.stringContaining("Diagnostic for item 0."),
      expect.stringContaining("The source recovered and found no missed events."),
      expect.stringContaining("Diagnostic for item 3."),
    ]);
    expect(new Set(rig.calls.map(({ key }) => key)).size).toBe(3);
  });
});

test("R13 records recovered items under the open source cause and clears it on the healthy wake", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const outage = {
        type: "source_unreadable",
        kind: "questions",
        sourceFailure,
        key: "source-outage",
        message: "The source credential was refused.",
      };
      await rig.wake([outage]);
      expect(rig.calls.map(({ method }) => method)).toEqual(["POST"]);
      const original = rig.calls[0];
      const missed = incidents(18, false, 100);
      expect(await rig.coldWake(missed, 5, true)).toHaveProperty("deadline_exceeded", true);
      expect(await rig.coldWake([], 10)).toMatchObject({ sources: { questions: { ok: true } } });
      expect(rig.calls.map(({ method }) => method)).toEqual(["POST", "POST"]);
      const closure = rig.calls[1];
      expect(closure?.key).not.toBe(original?.key);
      for (const { item } of missed) expect(closure?.body.body).toContain(item);
      const recovered = (await rig.ledger.readDays()).filter(
        (row) => row.failure_type === "missed_event"
      );
      expect(
        recovered.map((row) => ({
          item: row.failure_item,
          cause: row.report_cause,
          notice: row.report_notice_key,
        }))
      ).toEqual(
        missed.map(({ item }) => ({
          item,
          cause: JSON.stringify(["source_unreadable", "source", "questions"]),
          notice: rig.logicalKey(original),
        }))
      );
      await rig.wake([], 12);
      expect(rig.calls).toEqual([original, closure]);
      await rig.wake([{ ...outage, key: "outage-again", message: "The source failed again." }], 15);
      expect(rig.calls.map(({ method }) => method)).toEqual(["POST", "POST", "POST"]);
      expect(rig.calls[2]?.body.body).toContain("The source failed again.");
    },
    { ceiling: 20 }
  );
});

test("R13 reports a recovered source that found no missed events", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    await rig.wake([
      {
        type: "source_unreadable",
        kind: "questions",
        sourceFailure,
        key: "source-outage",
        message: "The source credential was refused.",
      },
    ]);
    expect(rig.calls.map(({ method }) => method)).toEqual(["POST"]);
    expect(await rig.wake([], 5)).toMatchObject({ sources: { questions: { ok: true } } });
    expect(rig.calls.map(({ body }) => body.body)).toEqual([
      expect.stringContaining("The source credential was refused."),
      expect.stringContaining("found no missed events"),
    ]);
    expect(rig.calls[1]?.key).not.toBe(rig.calls[0]?.key);
    await rig.wake([], 10);
    expect(rig.calls).toHaveLength(2);
  });
});

test("R13 delivers a recovered item when no durable source failure is open", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const [missed] = incidents(1, false);
    if (!missed?.item) throw new Error("The fixture requires a recovered item");
    await rig.wake([missed]);
    expect(rig.calls.map(({ method }) => method)).toEqual(["POST"]);
    expect(rig.calls[0]?.body.body).toContain("reported missed_event");
    expect(rig.calls[0]?.body.body).toContain(missed.item);
  });
});

test("R13 keeps a persistent judgment failure open across a healthy source read", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const first = { item: "dispatch://FIXTURE-1/ask/first" };
    await rig.wake([], 0, false, [first]);
    expect(rig.calls.map(({ method }) => method)).toEqual(["POST"]);
    expect(rig.calls[0]?.body.body).toContain(first.item);
    expect(await rig.wake([], 5)).toMatchObject({ sources: { questions: { ok: true } } });
    await rig.wake([], 10, false, [first]);
    expect(rig.calls).toHaveLength(1);
    const occurrences = (await rig.ledger.readDays()).filter((row) => row.state === "observed");
    expect(occurrences.map(({ failure_item }) => failure_item)).toEqual([first.item, first.item]);
    await rig.wake([], 15, false, [{ ...first, resolved: true }]);
    await rig.wake([], 20, false, [first]);
    expect(rig.calls.map(({ method }) => method)).toEqual(["POST", "POST"]);
    expect(rig.calls[1]?.body.body).toContain(first.item);
  });
});

test("R13 keeps different items and expiring grants in separate causes", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const items = incidents(2, true).map((failure) => ({ ...failure, type: "cannot_judge" }));
      const grants = ["example-one", "example-two"].map((id) => ({
        type: "grant_expiring",
        key: `grant_expiring:${id}`,
        message: `Grant ${id} is expiring.`,
      }));
      await rig.wake([...items, ...grants]);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual(
        Array.from({ length: 4 }, () => ["POST", commentPath])
      );
      expect(rig.calls.map(({ body }) => body.body)).toEqual(
        [...items, ...grants].map(({ message }) => expect.stringContaining(message))
      );
    },
    { ceiling: 4 }
  );
});

test("R13 recovers grouped failures saved before a wake expires without posting", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const batch = sourceIncidents(2);
    expect(await rig.coldWake(batch, 0, true)).toHaveProperty("deadline_exceeded", true);
    expect(rig.calls).toEqual([]);
    await rig.coldWake([], 5);
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", commentPath]]);
    for (const { item } of batch) expect(rig.calls[0]?.body.body).toContain(item);
  });
});

test("R13 shares the current ceiling between unstarted saved slots and new causes", async () => {
  await withFixture("dispatch://REPORTS-8", async (rig) => {
    const batch = incidents(5, true);
    expect(await rig.coldWake(batch.slice(0, 3), 0, "before-first-post")).toHaveProperty(
      "deadline_exceeded",
      true
    );
    expect(rig.calls).toEqual([]);
    const state = join(rig.directory, "state", "legion", "owner-proxy");
    const saved = (await readFile(join(state, "reports.jsonl.failure-causes.jsonl"), "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(saved.flatMap(({ notices }) => notices)).toHaveLength(3);
    await rig.coldWake(batch.slice(3), 1);
    expect(rig.calls.map(({ method, path }) => [method, path])).toEqual(
      Array.from({ length: 3 }, () => ["POST", commentPath])
    );
    expect(new Set(rig.calls.map(({ key }) => key)).size).toBe(3);
    expect(rig.calls[0]?.body.body).toContain(batch[0]?.message);
    expect(rig.calls[1]?.body.body).toContain(batch[1]?.message);
    for (const { message } of batch.slice(2)) expect(rig.calls[2]?.body.body).toContain(message);
  });
});

test.each(["planned", "migrated"] as const)(
  "R13 replays a paid comment without using the new wake ceiling (%s)",
  async (kind) => {
    await withFixture(
      "dispatch://REPORTS-8",
      async (rig) => {
        const [first, next, overflow] = incidents(3, true);
        if (!first || !next || !overflow) throw new Error("Expected three distinct failures");

        if (kind === "planned") {
          await rig.coldWake([first]);
        } else {
          const seeded = await rig.seedMigrated(first);
          expect(seeded.code, seeded.stderr).toBe(0);
          expect(seeded.stdout).toContain("no confirmed receipt");
        }
        expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
          ["POST", commentPath],
          ["GET", commentPath],
        ]);
        const [saved] = rig.calls;
        expect(saved?.key).toMatch(wireKey);
        expect(saved?.body.body).toContain(first.message);
        expect(
          (await rig.ledger.readDays()).filter(({ owner_delivered }) => owner_delivered)
        ).toEqual([]);

        await rig.configureReportTo(fixtureFile);
        await rig.wake([], 2);
        expect(rig.calls).toHaveLength(2);

        await rig.configureReportTo("dispatch://REPORTS-9");
        const before = rig.calls.length;
        await rig.coldWake([next, overflow], 5);
        const writes = rig.calls.slice(before).filter(({ method }) => method === "POST");
        expect(writes).toEqual([
          saved,
          {
            method: "POST",
            path: nextPath,
            key: expect.stringMatching(wireKey),
            body: expect.any(Object),
          },
        ]);
        const summary = writes[1];
        expect(summary?.body.body).toContain(next.message);
        expect(summary?.body.body).toContain(overflow.message);
        expect(summary?.key).not.toBe(saved?.key);
        const recovered = (await rig.ledger.readDays()).filter(
          ({ owner_delivered }) => owner_delivered
        );
        expect(recovered).toMatchObject([
          expect.objectContaining({
            delivery_destination: "dispatch://REPORTS-8",
            delivery_key: rig.logicalKey(saved),
          }),
          expect.objectContaining({
            delivery_destination: "dispatch://REPORTS-9",
            delivery_key: rig.logicalKey(summary),
          }),
        ]);

        const after = rig.calls.length;
        await rig.wake([], 10);
        expect(rig.calls.slice(after).filter(({ method }) => method === "POST")).toEqual([]);
      },
      { ceiling: 1, fault: "lost notice response" }
    );
  }
);

test("R13 replaces an expired notice at the current issue and charges it once", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const [first, next] = incidents(2, true);
      if (!first || !next) throw new Error("Expected two distinct failures");
      await rig.crashWake(first);
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([
        ["POST", commentPath],
        ["GET", commentPath],
      ]);
      const [saved] = rig.calls;

      await rig.configureReportTo("dispatch://REPORTS-9");
      const expiredMinute = 24 * 60 + 1;
      await rig.coldWake([next], expiredMinute);
      const recovery = rig.calls.slice(2);
      expect(recovery[0]).toMatchObject({ method: "GET", path: commentPath });
      expect(recovery.filter(({ method }) => method === "POST")).toEqual([
        {
          method: "POST",
          path: nextPath,
          key: expect.stringMatching(wireKey),
          body: { ...saved?.body, issue: "REPORTS-9" },
        },
      ]);
      const replacement = recovery.find(({ method }) => method === "POST");
      expect(replacement?.key).not.toBe(saved?.key);

      await rig.configureReportTo("dispatch://REPORTS-8");
      const after = rig.calls.length;
      await rig.coldWake([], expiredMinute + 5);
      expect(rig.calls[after]).toMatchObject({ method: "GET", path: nextPath });
      expect(rig.calls.slice(after).filter(({ method }) => method === "POST")).toMatchObject([
        replacement,
        { path: commentPath, body: { body: expect.stringContaining(next.message) } },
      ]);
      const delivered = (await rig.ledger.readDays()).filter(
        ({ owner_delivered }) => owner_delivered
      );
      expect(delivered).toMatchObject([
        { delivery_destination: "dispatch://REPORTS-9" },
        { delivery_destination: "dispatch://REPORTS-8" },
      ]);
    },
    { ceiling: 1, fault: "lost replacement response" }
  );
});

test("R13 replaces an expired notice and its full list on the current report issue", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const batch = incidents(2, true);
      const first = batch[0];
      if (!first) throw new Error("Expected a failure for the full list");
      first.message += `\n${"🙂界".repeat(75)}`;
      await rig.coldWake(batch);
      const original = rig.calls.find(
        ({ method, path }) => method === "POST" && path === commentPath
      );
      expect(original?.body.body).toContain("Full list: dispatch://REPORTS-8/artifact/");

      await rig.configureReportTo("dispatch://REPORTS-9");
      const before = rig.calls.length;
      await rig.coldWake([], 25 * 60);
      const recovery = rig.calls.slice(before);
      expect(recovery[0]).toMatchObject({ method: "GET", path: commentPath });
      const posts = recovery.filter(({ method }) => method === "POST");
      const replacement = posts.at(-1);
      expect(replacement?.path).toBe(nextPath);
      expect(replacement?.key).not.toBe(original?.key);
      const entry = String(replacement?.body.body).match(
        /Full list: dispatch:\/\/REPORTS-9\/artifact\/([a-z0-9-]+)@v1/
      )?.[1];
      if (!entry) throw new Error("The replacement does not link a full list on REPORTS-9");
      expect(replacement?.body.body).not.toContain("dispatch://REPORTS-8/artifact/");
      const documents = posts.slice(0, -1);
      expect(documents.length).toBeGreaterThan(1);
      expect(documents.every(({ path }) => path === nextArtifactPath)).toBe(true);
      const linked = await fetch(`${rig.origin}${nextArtifactPath}&slug=${entry}`);
      expect(linked.status).toBe(200);
      expect(await linked.json()).toMatchObject({
        items: [{ issue_key: "REPORTS-9", slug: entry }],
      });
      const content = documents.map(({ body }) => String(body.content)).join("\n");
      expect(content).toContain("](dispatch://REPORTS-9/artifact/");
      expect(content).not.toContain("](dispatch://REPORTS-8/artifact/");
      expect(content).toContain("Diagnostic for item 0.");
      expect(content).toContain("Diagnostic for item 1.");

      await rig.configureReportTo("dispatch://REPORTS-8");
      const after = rig.calls.length;
      await rig.coldWake([], 25 * 60 + 5);
      expect(rig.calls.slice(after)).toMatchObject([
        { method: "GET", path: nextPath },
        replacement,
      ]);
    },
    { ceiling: 1, fault: "lost replacement response", documentByteLimit: 512 }
  );
});

test("R13 uses one summary for an ordinary failure and a known commit already due at ceiling one", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      await rig.wake(incidents(1, false));
      expect(rig.calls.map(({ method, path }) => [method, path])).toEqual([["POST", commentPath]]);
      expect(rig.calls[0]?.body.body).toContain("Diagnostic for item 0.");
      expect(rig.calls[0]?.body.body).toContain("Dispatch committed");
      expect(rig.calls[0]?.body.body).toContain("dispatch://LEDGER-19/artifact/unattributed-day");
    },
    { ceiling: 1, dueCommit: true }
  );
});

test("R13 queues a known commit found during delivery for the next wake", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      await rig.wake(incidents(1, false));
      expect(rig.calls.filter(({ method }) => method === "POST")).toHaveLength(1);
      await rig.wake([], 5);
      const writes = rig.calls.filter(({ method }) => method === "POST");
      expect(writes).toHaveLength(2);
      expect(writes[1]?.key).not.toBe(writes[0]?.key);
      expect(writes[1]?.body.body).toContain("Dispatch committed");
      await rig.wake([], 10);
      expect(rig.calls.filter(({ method }) => method === "POST")).toEqual(writes);
      expect(
        (await rig.journal()).filter(
          (row) =>
            typeof row === "object" &&
            row !== null &&
            "state" in row &&
            row.state === "committed_unattributed"
        )
      ).toMatchObject([
        {
          type: "report",
          kind: "proxy",
          state: "committed_unattributed",
          failure_type: "dispatch_committed_unattributed",
          failure_key: rig.logicalKey(writes[0]),
          failure_item: "dispatch://ITEM-100/ask/fixture",
          write_operation: "failure_comment",
        },
      ]);
      const records = await rig.ledger.readDays();
      expect(records.some(({ owner_receipt }) => owner_receipt === "wrong-token-receipt")).toBe(
        false
      );
    },
    { ceiling: 1, fault: "known commit" }
  );
});

test("R13 resumes an already started uncertainty notice without using the new wake ceiling", async () => {
  await withFixture(
    "dispatch://REPORTS-8",
    async (rig) => {
      const seeded = await rig.seedNotice();
      expect(seeded.code, seeded.stderr).toBe(0);
      expect(seeded.stdout).toContain("no confirmed receipt");
      expect(rig.calls.map(({ method }) => method)).toEqual(["POST", "GET"]);
      const [saved] = rig.calls;
      await rig.configureReportTo("dispatch://REPORTS-9");
      await rig.coldWake(incidents(1, true), 1);
      expect(rig.calls.slice(0, 4)).toEqual([
        saved,
        { method: "GET", path: commentPath, key: null, body: {} },
        { method: "GET", path: commentPath, key: null, body: {} },
        saved,
      ]);
      expect(rig.calls.slice(4)).toEqual([
        {
          method: "POST",
          path: nextPath,
          key: expect.stringMatching(wireKey),
          body: expect.objectContaining({
            body: expect.stringContaining("Diagnostic for item 0."),
          }),
        },
      ]);
      expect(rig.calls[4]?.key).not.toBe(saved?.key);
    },
    { ceiling: 1, dueCommit: true, fault: "lost notice response" }
  );
});
