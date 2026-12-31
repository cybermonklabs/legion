import { expect } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ProxyEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { WakeResult } from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";
import { DispatchDocuments } from "./dispatch-documents.ts";
import { runInPrivateJudgeWorker } from "./private-judge-environment.ts";
import { matrixServer, readMatrixBody } from "./t2-matrix-http.ts";

export type MatrixFault = "503" | "malformed" | "lost response" | "at deadline";
export type MatrixCreate = "failure comment" | "project ledger document";

const lib = new URL("../../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const at = "2026-12-30T09:00:00.000Z";
const next = "2026-12-30T09:05:00.000Z";
const day = at.slice(0, 10);
const dayName = `owner-proxy-record-${day}.md`;
const daySlug = `owner-proxy-record-${day}-md`;
const dayText = `# Owner proxy record ${day}\n`;
const reportPath = "/api/v1/issues/PROBE-1/comments";
const artifactPath = "/api/v1/projects/PROBE/artifacts";
const owner = "3c55c086-ef39-4d7c-921e-d2aec6d4fe04";
const replacement = "8f92c95b-4a68-4054-b00d-f539928ffc0d";
const failure = {
  type: "missed_event",
  kind: "questions",
  item: "dispatch://PROBE-2/ask/12351253-4fb6-4c63-8954-821f22994a53",
  key: "matrix-missed-event",
  message: "The fixture question missed its event.",
};

const fakeDispatch = `
async function dispatchReply({ cmd, env = process.env, stdin }, signal) {
  const [, command, ...args] = cmd;
  const flag = (name) => args[args.indexOf(name) + 1];
  const option = (name) => args.includes(name) ? flag(name) : undefined;
  const input = () => stdin instanceof Blob ? stdin.text() : "";
  let path = option("--path");
  let method = option("--method") ?? "GET";
  let body;
  if (command === "api" && method === "POST") body = JSON.parse(await input());
  if (command === "comment") {
    path = ${JSON.stringify(reportPath)};
    method = "POST";
    body = { body: await input(), actor: { kind: "session", id: env.OMP_SESSION_ID } };
  }
  if (command === "artifact") {
    path = ${JSON.stringify(artifactPath)};
    method = "POST";
    body = { name: flag("--name"), content: flag("--content"), actor: { kind: "session", id: env.OMP_SESSION_ID } };
  }
  if (command === "doc-edit") {
    if (option("--project") !== "PROBE" || option("--artifact") !== ${JSON.stringify(daySlug)}) {
      throw new Error("Unexpected fixture document edit");
    }
    path = "/fixture/document-edit";
    method = "PUT";
    body = { ops: JSON.parse(await input()), match: JSON.parse(flag("--precondition-json")) };
  }
  if (!path || env.DISPATCH_URL !== process.env.DISPATCH_URL) {
    throw new Error("Unexpected fixture Dispatch destination");
  }
  const key = option("--idempotency-key");
  const headers = new Headers();
  if (key) headers.set("Idempotency-Key", key);
  if (body) headers.set("Content-Type", "application/json");
  if (args.includes("--keyed-outcome")) headers.set("X-Fixture-Keyed-Outcome", "true");
  const response = await fetch(env.DISPATCH_URL + path, {
    method, headers, body: body ? JSON.stringify(body) : undefined, signal,
  });
  const text = await response.text();
  if (response.status < 400) return { code: 0, stdout: text + "\\n", stderr: "" };
  const detail = JSON.parse(text);
  return {
    code: 1,
    stdout: (typeof detail === "string" ? detail : Bun.inspect(detail)) + "\\n",
    stderr: "dispatch: status: " + response.status + "\\n",
  };
}
const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const options = args[0];
  if (Array.isArray(options) || options.cmd[0] !== "dispatch") {
    return Reflect.apply(spawn, Bun, args);
  }
  const cancellation = new AbortController();
  const reply = dispatchReply(options, cancellation.signal).catch((error) => ({
    code: 1,
    stdout: "",
    stderr: "Fixture connection closed before a response: " + error + "\\n",
  }));
  function stream(channel) {
    let cancelled = false;
    return new ReadableStream({
      async pull(controller) {
        const text = (await reply)[channel];
        if (cancelled) return;
        if (text) controller.enqueue(Buffer.from(text));
        controller.close();
      },
      cancel() { cancelled = true; },
    });
  }
  return {
    exited: reply.then(({ code }) => code),
    stdout: stream("stdout"),
    stderr: stream("stderr"),
    kill: () => cancellation.abort(),
  };
};
`;

const wakeProbe = `
import { existsSync, readFileSync } from "node:fs";
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${lib}failure-delivery.ts`)};
import { deliverFailure } from ${JSON.stringify(`${lib}failure-report.ts`)};
import { DispatchLedgerCreateUnknown } from ${JSON.stringify(`${lib}ledger-day-create.ts`)};
import { openLedger } from ${JSON.stringify(`${lib}ledger.ts`)};
import { runReportPath } from ${JSON.stringify(`${lib}run-report-file.ts`)};
import { runWake } from ${JSON.stringify(`${lib}wake-engine.ts`)};
import { pendingReports } from ${JSON.stringify(`${lib}wake-reports.ts`)};

${fakeDispatch}
const session = process.env.OMP_SESSION_ID;
const later = process.env.FIXTURE_PHASE === "later";
const comment = process.env.FIXTURE_CREATE === "failure comment";
const at = later ? ${JSON.stringify(next)} : ${JSON.stringify(at)};
Date.now = () => Date.parse(at);
const config = {
  owner: { email: "owner@example.org", github: "owner" },
  ledger: comment ? process.env.FIXTURE_LEDGER : "dispatch://PROBE",
  ...(comment && { report_to: "dispatch://PROBE-1" }),
  kinds: { questions: "shadow", approvals: "off", code_owner_reviews: "off", deployments: "off" },
};
const ledger = openLedger(config.ledger);
let appendedWake;
const append = async (fields) => {
  const entry = newEntry({ ...fields, at, session, actor: session });
  const result = await ledger.append(entry);
  if (fields.type === "wake") appendedWake = entry;
  return result;
};
const start = { kind: "proxy", type: "start" };
if (comment && !later) await append(start);
const records = comment ? await ledger.readDays() : [newEntry({ ...start, at, session, actor: session })];
const empty = { ok: true, count: 0, items: [], emptyConfirmed: true };
const reads = [];
const deadlineMs = 240_000;
let result;
let ambiguity;
let committedLedgerCreate;
try {
  result = await runWake({
    config,
    session,
    deadlineMs,
    monotonicNow: () => !later && existsSync(process.env.FIXTURE_CUT_PATH) ? deadlineMs : 0,
    now: new Date(at),
    records,
    sources: [{
      kind: "questions",
      mode: () => "shadow",
      waiting: async () => {
        reads.push("empty waiting");
        return empty;
      },
      full: async () => empty,
    }],
    append,
    alwaysAsk: [],
    beforeWork: comment && !later ? (state) => state.report(${JSON.stringify(failure)}) : undefined,
    report: (failure, previous) => deliverFailure(config, failure, undefined, sendFailure, previous),
  });
} catch (error) {
  if (comment || later) throw error;
  if (error instanceof DispatchLedgerCreateUnknown && error.committed) {
    committedLedgerCreate = { key: error.key, target: error.target };
  } else if (error instanceof Error && error.message.startsWith("Ambiguous ledger write ")) {
    ambiguity = error.message;
  } else {
    throw error;
  }
}
const saved = comment || later ? await ledger.readDays() : [];
const journal = comment
  ? readFileSync(runReportPath(), "utf8").trimEnd().split("\\n").map(JSON.parse)
  : [];
const wakeResult = JSON.stringify({ result, ambiguity, committedLedgerCreate, appendedWake, reads, records: saved, pending: [...pendingReports(saved)], journal });
`;

interface CreateBody {
  body?: string;
  name?: string;
  content?: string;
  actor?: { kind: string; id: string };
}

interface ProbeResult {
  result?: WakeResult;
  ambiguity?: string;
  committedLedgerCreate?: { key: string; target: string };
  appendedWake?: ProxyEntry;
  reads: string[];
  records: ProxyEntry[];
  pending: unknown[];
  journal: unknown[];
}

export async function assertCreateFault(operation: MatrixCreate, fault: MatrixFault) {
  const malformedDayReceipt = operation === "project ledger document" && fault === "malformed";
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-create-matrix-"));
  const cutPath = join(directory, "deadline");
  const docs = new DispatchDocuments();
  const posts: { key: string | undefined; body: CreateBody; typed: boolean }[] = [];
  const commits: { id: string; body: CreateBody }[] = [];
  const attempts = new Map<string, (typeof commits)[number]>();
  const unexpected: string[] = [];
  const lateRequests: string[] = [];
  const faultHits: string[] = [];
  let historyReads = 0;
  let edits = 0;
  let cut = false;
  let recovering = false;
  let visible = false;
  const comment = operation === "failure comment";
  const target = comment ? reportPath : artifactPath;
  const dayVersionPath = "/api/v1/artifacts/0193a000-0000-7000-8000-000000000001/versions/1";
  const server = await matrixServer(async (request) => {
    const { pathname, search } = new URL(request.url ?? "", "http://127.0.0.1");
    const method = request.method;
    if (cut && !recovering) lateRequests.push(`${method} ${pathname}`);
    if (method === "POST" && pathname === target && !search) {
      const key = request.headers["idempotency-key"]?.toString();
      const body = JSON.parse(await readMatrixBody(request)) as CreateBody;
      const typed = request.headers["x-fixture-keyed-outcome"] === "true";
      posts.push({ key, body, typed });
      const inject = posts.length === 1;
      if (inject) faultHits.push(fault);
      if (inject && fault === "503") {
        return { status: 503, body: "UNAVAILABLE: fixture rejected the first POST" };
      }
      const existing = key ? attempts.get(key) : undefined;
      if (existing) expect(body).toEqual(existing.body);
      const receipt = existing ?? { id: `receipt-${posts.length}`, body };
      if (!existing) {
        commits.push(receipt);
        if (key) attempts.set(key, receipt);
        if (!comment && commits.length === 1)
          docs.put("PROBE", body.name ?? "", body.content ?? "");
      }
      if (inject && fault === "lost response") return null;
      if (inject && fault === "malformed") {
        return { status: 201, body: { status: "created", receipt: { id: null } } };
      }
      visible = true;
      if (inject && fault === "at deadline") {
        await writeFile(cutPath, "source committed\n");
        cut = true;
      }
      const wireReceipt = { id: receipt.id, ...receipt.body, ...(!comment && { kind: "doc" }) };
      return {
        body: typed
          ? { status: existing ? "replayed" : "created", receipt: wireReceipt }
          : wireReceipt,
      };
    }
    if (comment && method === "GET" && pathname === reportPath && !search) {
      historyReads++;
      return {
        body: [
          {
            id: "unrelated",
            issue_key: "PROBE-1",
            artifact_id: null,
            author: { kind: "session", id: owner, proven: true },
            body: `Owner proxy reported some other failure. ${failure.message}`,
          },
          ...(visible
            ? commits.map(({ id, body }) => ({
                id,
                issue_key: "PROBE-1",
                artifact_id: null,
                author: { ...body.actor, proven: true },
                body: body.body,
              }))
            : []),
        ],
      };
    }
    if (!comment && method === "GET" && pathname === artifactPath && search === "?unlinked=true") {
      return { body: visible ? [{ kind: "doc", name: dayName }] : [] };
    }
    if (!comment && method === "GET" && pathname === `${artifactPath}/${daySlug}` && !visible) {
      return { status: 404, body: `ARTIFACT_NOT_FOUND: document ${daySlug} not found by slug` };
    }
    if (!comment && method === "GET" && pathname === dayVersionPath && !search && visible) {
      const original = commits[0]?.body;
      return {
        body: {
          number: 1,
          markdown: original?.content,
          authors: [{ ...original?.actor, proven: true }],
        },
      };
    }
    if (!comment && method === "PUT" && pathname === "/fixture/document-edit") {
      edits++;
      const { ops, match } = JSON.parse(await readMatrixBody(request)) as {
        ops: { after: string; markdown: string }[];
        match: { document: string };
      };
      const patch = ops[0];
      if (!patch || ops.length !== 1) return { status: 422, body: "Expected one document insert" };
      const edit = await docs.docEdit({
        project: "PROBE",
        slug: daySlug,
        token: match.document,
        ...patch,
      });
      return edit.ok ? { body: { ok: true } } : { status: 409, body: edit.text };
    }
    const document = !comment && method === "GET" && docs.answer(`${pathname}${search}`);
    if (document) return document;
    unexpected.push(`${method} ${pathname}${search}`);
    return { status: 404, body: "Unexpected create matrix request" };
  });
  const env = {
    ...process.env,
    ...attestDispatchFixture(directory, server.origin),
    ...bunCacheOff,
    FIXTURE_CREATE: operation,
    FIXTURE_CUT_PATH: cutPath,
    FIXTURE_LEDGER: join(directory, "ledger.md"),
    XDG_STATE_HOME: directory,
  };
  async function wake(later: boolean): Promise<ProbeResult> {
    const wakeEnv = {
      ...env,
      FIXTURE_PHASE: later ? "later" : "first",
      OMP_SESSION_ID: later ? replacement : owner,
    };
    if (later) {
      const encoded = await runInPrivateJudgeWorker<string>(
        `${wakeProbe}\nparentPort.postMessage(wakeResult);`,
        wakeEnv
      );
      return JSON.parse(encoded) as ProbeResult;
    }
    const processResult = Bun.spawn(
      [process.execPath, "--no-env-file", "--eval", `${wakeProbe}\nconsole.log(wakeResult);`],
      { env: wakeEnv, stdout: "pipe", stderr: "pipe" }
    );
    const [code, stdout, stderr] = await Promise.all([
      processResult.exited,
      new Response(processResult.stdout).text(),
      new Response(processResult.stderr).text(),
    ]);
    expect(code, stderr).toBe(0);
    return JSON.parse(stdout) as ProbeResult;
  }
  try {
    const stopped = await wake(false);
    expect(posts).toHaveLength(1);
    expect(faultHits).toEqual([fault]);
    const post = posts[0];
    expect(post?.key).toBeTruthy();
    expect(post).toMatchObject({ typed: true, body: { actor: { kind: "session", id: owner } } });
    expect(commits).toHaveLength(fault === "503" ? 0 : 1);
    expect(visible).toBe(fault === "at deadline");
    expect(edits).toBe(0);
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    const stoppedReports = stopped.records.filter(({ type }) => type === "report");
    const [observation, delivery] = stoppedReports;
    const committedWithoutReceipt = comment && fault === "malformed";
    const commitFailureType = "dispatch_committed_unattributed";
    const commitTarget = `dispatch://PROBE-1 for ${failure.item}`;
    if (comment) {
      expect(observation).toMatchObject({
        state: "observed",
        failure_type: failure.type,
        failure_at: at,
        failure_session: owner,
        failure_item: failure.item,
        failure_key: failure.key,
        message: failure.message,
        report_notice_key: post?.key,
      });
      expect(typeof observation?.report_occurrence).toBe("string");
      expect(observation?.owner_receipt).toBeUndefined();
    }
    if (!comment) {
      expect(post?.body).toMatchObject({ name: dayName, content: dayText });
      expect(docs.markdown("PROBE", daySlug)).toBe(fault === "503" ? undefined : dayText);
    }
    if (fault === "at deadline") {
      expect(stopped.result).toMatchObject({ deadline_exceeded: true, wake: null, work: [] });
      expect(stoppedReports).toEqual(comment ? [observation] : []);
      expect(lateRequests).toEqual([]);
      expect(historyReads).toBe(0);
    } else if (comment) {
      expect(stopped.result).toMatchObject({
        sources: { questions: { ok: true } },
        reports: [{ ...failure, at, session: owner }],
      });
      expect(stopped.pending).toHaveLength(1);
      expect(stoppedReports).toHaveLength(2);
      expect(delivery).toMatchObject({
        owner_delivered: false,
        delivery_key: post?.key,
        report_batch_members: [observation?.report_occurrence],
        delivery_pending: ["owner"],
        failure_at: at,
        failure_session: owner,
        failure_item: failure.item,
      });
      expect(delivery?.owner_receipt).toBeUndefined();
      if (committedWithoutReceipt) expect(delivery?.state).toBe("unknown");
      expect(historyReads).toBe(1);
    } else {
      expect(stopped.result).toBeUndefined();
      if (malformedDayReceipt) {
        expect(stopped.committedLedgerCreate?.key).toBe(post?.key);
        expect(stopped.committedLedgerCreate?.target).toBe(`dispatch://PROBE/artifact/${daySlug}`);
        expect(stopped.ambiguity).toBeUndefined();
      } else {
        expect(stopped.ambiguity).toMatch(/^Ambiguous ledger write \S+: /);
      }
    }
    if (comment) {
      expect(post?.body.body).toContain(failure.item);
      expect(post?.body.body).toContain(`<!-- owner-proxy-report:${post?.key} -->`);
      expect(stopped.journal).toMatchObject([
        {
          type: "report",
          delivery_key: observation?.report_occurrence,
          failure: { ...failure, at, session: owner },
        },
        ...(committedWithoutReceipt
          ? [
              {
                type: "report",
                kind: "proxy",
                state: "committed_unattributed",
                failure_type: commitFailureType,
                failure_key: post?.key,
                failure_item: failure.item,
                write_operation: "failure_comment",
              },
              {
                type: "report",
                destination: "dispatch://PROBE-1",
                failure: { type: commitFailureType, item: commitTarget },
              },
            ]
          : []),
      ]);
      if (committedWithoutReceipt) {
        expect(typeof (stopped.journal[2] as { delivery_key?: unknown })?.delivery_key).toBe(
          "string"
        );
      }
    }

    recovering = true;
    if (committedWithoutReceipt || malformedDayReceipt) visible = true;
    const resumed = await wake(true);
    expect(typeof resumed.result?.wake).toBe("string");
    expect(resumed.result).toMatchObject({
      sources: { questions: { ok: true, count: 0, emptyConfirmed: true } },
    });
    expect(resumed.result?.deadline_exceeded).toBeUndefined();
    expect(resumed.reads).toEqual(["empty waiting"]);
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    const expectedOriginal = { id: fault === "503" ? "receipt-2" : "receipt-1", body: post?.body };
    if (committedWithoutReceipt) {
      const [, notice] = posts;
      expect(posts).toHaveLength(2);
      expect(posts.filter(({ key }) => key === post?.key)).toEqual([post]);
      expect(notice?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
      expect(notice?.typed).toBe(true);
      expect(notice?.body.actor).toEqual({ kind: "session", id: replacement });
      expect(notice?.body.body).toContain(`Dispatch committed the create for ${commitTarget}`);
      expect(notice?.body.body).toContain(`<!-- owner-proxy-report:${notice?.key} -->`);
      expect(commits).toEqual([expectedOriginal, { id: "receipt-2", body: notice?.body }]);
      expect(historyReads).toBe(2);
    } else {
      expect(commits).toEqual([expectedOriginal]);
      expect(posts).toEqual(fault === "at deadline" || malformedDayReceipt ? [post] : [post, post]);
    }
    if (comment) {
      if (!committedWithoutReceipt) {
        expect(historyReads).toBe(fault === "at deadline" ? 1 : 2);
        expect(resumed.journal).toEqual(stopped.journal);
        expect(resumed.result?.reports).toEqual([]);
      } else {
        expect(resumed.journal.slice(0, stopped.journal.length)).toEqual(stopped.journal);
      }
      expect(resumed.pending).toEqual([]);
      const reports = resumed.records.filter(
        ({ type, failure_type }) => type === "report" && failure_type === failure.type
      );
      expect(reports).toHaveLength(stoppedReports.length + 1);
      expect(reports.slice(0, -1)).toEqual(stoppedReports);
      expect(reports.at(-1)).toMatchObject({
        failure_at: at,
        failure_item: failure.item,
        failure_session: owner,
        session: replacement,
        actor: replacement,
        report_retry_of: post?.key,
        report_batch_members: [observation?.report_occurrence],
        delivery_destination: "dispatch://PROBE-1",
        delivery_key: post?.key,
        owner_delivered: true,
        owner_receipt: commits[0]?.id,
        delivery_pending: [],
      });
      if (committedWithoutReceipt) {
        const after = await wake(true);
        expect(after.pending).toEqual([]);
        expect(posts).toHaveLength(2);
        expect(commits).toHaveLength(2);
        expect(historyReads).toBe(2);
        expect(after.journal).toEqual(resumed.journal);
      }
    } else {
      expect(edits).toBe(1);
      expect(docs.version("PROBE", daySlug)).toBe(2);
      if (!resumed.appendedWake) throw new Error("The resumed process did not append a wake row");
      expect(resumed.records).toEqual([resumed.appendedWake]);
      expect(resumed.appendedWake).toMatchObject({
        id: resumed.result?.wake,
        type: "wake",
        kind: "proxy",
        at: next,
        session: replacement,
        actor: replacement,
        cursor: null,
        sources: resumed.result?.sources,
        work: [],
        in_flight: [],
        running: 0,
        limit: 4,
        full: true,
        full_sources: ["questions"],
      });
      const checkpoints = resumed.appendedWake?.source_checkpoints;
      expect(checkpoints).toHaveLength(4);
      if (!Array.isArray(checkpoints)) throw new Error("Missing persisted source checkpoints");
      expect(new Set(checkpoints).size).toBe(4);
    }
  } finally {
    await server.stop();
    await rm(directory, { recursive: true, force: true });
  }
}
