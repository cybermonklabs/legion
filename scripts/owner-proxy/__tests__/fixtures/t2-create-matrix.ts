import { expect } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ProxyEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { listField } from "../../../../skills/owner-proxy/scripts/lib/json.ts";
import type { WakeResult } from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";
import { DispatchDocuments } from "./dispatch-documents.ts";
import { runInPrivateJudgeWorker } from "./private-judge-environment.ts";
import { matrixServer, readMatrixBody, readMatrixUpload } from "./t2-matrix-http.ts";

export type MatrixFault = "503" | "malformed" | "lost response" | "at deadline";
export type MatrixCreate = "failure comment" | "project ledger document";

const lib = new URL("../../../../skills/owner-proxy/scripts/lib/", import.meta.url).pathname;
const nativeTransport = new URL("./t2-ledger-day-recovery-transport.ts", import.meta.url).pathname;
const at = "2026-12-30T09:00:00.000Z";
const next = "2026-12-30T09:05:00.000Z";
const day = at.slice(0, 10);
const dayName = `owner-proxy-record-${day}.md`;
const daySlug = `owner-proxy-record-${day}-md`;
const dayText = `# Owner proxy record ${day}\n`;
const reportPath = "/api/v2/comments";
const reportHistory = `${reportPath}?issue=PROBE-1&limit=200`;
const artifactPath = "/api/v2/artifacts?project=PROBE";
const projectDays = `${artifactPath}&issue=none`;
const artifactSlugPath = `${projectDays}&slug=${daySlug}&limit=2`;
const owner = "3c55c086-ef39-4d7c-921e-d2aec6d4fe04";
const replacement = "8f92c95b-4a68-4054-b00d-f539928ffc0d";
const failure = {
  type: "missed_event",
  kind: "questions",
  item: "dispatch://PROBE-2/ask/12351253-4fb6-4c63-8954-821f22994a53",
  key: "matrix-missed-event",
  message: "The fixture question missed its event.",
};

const wakeProbe = `
import ${JSON.stringify(nativeTransport)};
import { existsSync, readFileSync } from "node:fs";
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { sendFailure } from ${JSON.stringify(`${lib}failure-delivery.ts`)};
import { deliverFailure } from ${JSON.stringify(`${lib}failure-report.ts`)};
import { DispatchLedgerCreateUnknown } from ${JSON.stringify(`${lib}ledger-day-create.ts`)};
import { openLedger } from ${JSON.stringify(`${lib}ledger.ts`)};
import { runReportPath } from ${JSON.stringify(`${lib}run-report-file.ts`)};
import { runWake } from ${JSON.stringify(`${lib}wake-engine.ts`)};
import { pendingReports } from ${JSON.stringify(`${lib}wake-reports.ts`)};

const session = process.env.OMP_SESSION_ID;
const later = process.env.FIXTURE_PHASE === "later";
const comment = process.env.FIXTURE_CREATE === "failure comment";
const at = later ? ${JSON.stringify(next)} : ${JSON.stringify(at)};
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
let dayWithoutReceipt;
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
  if (error instanceof DispatchLedgerCreateUnknown) {
    dayWithoutReceipt = { key: error.key, target: error.target, committed: error.committed };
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
const wakeResult = JSON.stringify({ result, ambiguity, dayWithoutReceipt, appendedWake, reads, records: saved, pending: [...pendingReports(saved)], journal });
`;

interface CreateBody {
  body?: string;
  issue?: string;
  name?: string;
  content?: string;
  actor?: { kind: string; id: string };
}

interface ProbeResult {
  result?: WakeResult;
  ambiguity?: string;
  dayWithoutReceipt?: { key: string; target: string; committed: boolean };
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
  const createJournal = join(
    directory,
    "legion",
    "owner-proxy",
    "reports.jsonl.dispatch-creates.jsonl"
  );
  const docs = new DispatchDocuments();
  const posts: {
    key: string;
    wireKey: string;
    body: CreateBody;
  }[] = [];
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
  const dayVersionPath = "/api/v2/artifacts/0193a000-0000-7000-8000-000000000001/versions/1";
  const resumedSession =
    comment && (fault === "503" || fault === "lost response") ? owner : replacement;
  const commentRow = (id: string, text: string | undefined, author: CreateBody["actor"]) => ({
    id,
    issue_key: "PROBE-1",
    artifact_id: null,
    ask_id: null,
    reply_to: null,
    deleted_at: null,
    author: { ...author, proven: true },
    body: text,
  });
  const server = await matrixServer(async (request) => {
    const { pathname, search } = new URL(request.url ?? "", "http://127.0.0.1");
    const method = request.method;
    if (cut && !recovering) lateRequests.push(`${method} ${pathname}`);
    const path = pathname + search;
    if (method === "GET" && path === "/api/v2/me") {
      const session = request.headers.authorization?.match(/^Bearer fixture-session:(.+)$/)?.[1];
      if (!session) throw new Error("The fixture request did not identify a session");
      expect([owner, replacement]).toContain(session);
      return { body: { kind: "agent", person: null, session, service: null } };
    }
    if (method === "POST" && path === target) {
      const wireKey = request.headers["idempotency-key"]?.toString() ?? "";
      expect(wireKey).toMatch(/^[a-f0-9-]{36}$/);
      const body: CreateBody = comment
        ? JSON.parse(await readMatrixBody(request))
        : await readMatrixUpload(request);
      const rows = (await readFile(createJournal, "utf8"))
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      const attempt = rows.findLast(
        (row) =>
          row.type === "dispatch_create_attempt" &&
          row.path === target &&
          row.session === body.actor?.id &&
          row.requestKey === (comment ? wireKey : undefined)
      );
      expect(attempt?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
      expect(rows).toContainEqual(
        expect.objectContaining({
          type: "dispatch_create_started",
          key: attempt.key,
          path: target,
          endpoint: target,
        })
      );
      if (comment) {
        expect(body.issue).toBe("PROBE-1");
      } else {
        expect(attempt.requestKey).toBeUndefined();
        expect(attempt.keyed).toBe(false);
      }
      posts.push({ key: attempt.key, wireKey, body });
      const inject = posts.length === 1;
      if (inject) faultHits.push(fault);
      if (inject && fault === "503") {
        return {
          status: 503,
          body: {
            code: "UNAVAILABLE",
            error: "Fixture rejected the first POST",
          },
        };
      }
      const existing = attempts.get(wireKey);
      if (existing) expect(body).toEqual(existing.body);
      const receipt = existing ?? { id: `receipt-${posts.length}`, body };
      if (!existing) {
        commits.push(receipt);
        attempts.set(wireKey, receipt);
        if (!comment && commits.length === 1)
          docs.put("PROBE", body.name ?? "", body.content ?? "");
      }
      if (inject && fault === "lost response") return null;
      const headers = { "Idempotency-Key": wireKey };
      if (inject && fault === "malformed") {
        return { status: 201, headers, body: { id: null } };
      }
      visible = true;
      if (inject && fault === "at deadline") {
        await writeFile(cutPath, "source committed\n");
        cut = true;
      }
      if (comment)
        return {
          status: 201,
          headers,
          body: commentRow(receipt.id, receipt.body.body, receipt.body.actor),
        };
      const artifact = listField(docs.answer(artifactSlugPath)?.body, "items")[0];
      if (!artifact) throw new Error("The project upload did not store its document");
      return { status: 201, headers, body: { artifact, version: { number: 1 } } };
    }
    if (comment && method === "GET" && path === reportHistory) {
      historyReads++;
      const items = [
        commentRow("unrelated", `Owner proxy reported another failure. ${failure.message}`, {
          kind: "session",
          id: owner,
        }),
        ...(visible ? commits.map(({ id, body }) => commentRow(id, body.body, body.actor)) : []),
      ];
      return { body: { items, total: items.length, next: null } };
    }
    if (!comment && method === "GET" && !visible) {
      if (path === artifactSlugPath && commits.length > 0)
        return {
          status: 503,
          body: {
            code: "UNAVAILABLE",
            error: "The receipt is not readable yet",
          },
        };
      if (path === artifactSlugPath || path === `${projectDays}&limit=200`)
        return { body: { items: [], total: 0, next: null } };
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
    if (!comment && method === "PUT" && path === `/fixture/edit/${daySlug}`) {
      edits++;
      const { after, markdown, document } = JSON.parse(await readMatrixBody(request)) as {
        after: string;
        markdown: string;
        document: string;
      };
      const edit = await docs.docEdit({
        project: "PROBE",
        slug: daySlug,
        token: document,
        after,
        markdown,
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
      OMP_SESSION_ID: later ? resumedSession : owner,
      OWNER_PROXY_DAY_RECOVERY_AT: later ? next : at,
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
    expect(post).toMatchObject({
      body: { actor: { kind: "session", id: owner } },
    });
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
      expect(stopped.result).toMatchObject({
        deadline_exceeded: true,
        wake: null,
        work: [],
      });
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
      if (malformedDayReceipt || fault === "lost response") {
        expect(stopped.dayWithoutReceipt).toEqual({
          key: post?.key,
          target: `dispatch://PROBE/artifact/${daySlug}`,
          committed: malformedDayReceipt,
        });
        expect(stopped.ambiguity).toBeUndefined();
      } else {
        expect(stopped.ambiguity).toMatch(/^Ambiguous ledger write \S+: /);
        expect(stopped.dayWithoutReceipt).toBeUndefined();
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
    if (committedWithoutReceipt || (!comment && fault !== "503")) visible = true;
    const resumed = await wake(true);
    expect(typeof resumed.result?.wake).toBe("string");
    expect(resumed.result).toMatchObject({
      sources: { questions: { ok: true, count: 0, emptyConfirmed: true } },
    });
    expect(resumed.result?.deadline_exceeded).toBeUndefined();
    expect(resumed.reads).toEqual(["empty waiting"]);
    expect(unexpected).toEqual([]);
    expect(server.errors).toEqual([]);
    const expectedOriginal = {
      id: fault === "503" ? "receipt-2" : "receipt-1",
      body:
        !comment && fault === "503"
          ? { ...post?.body, actor: { kind: "session", id: replacement } }
          : post?.body,
    };
    if (committedWithoutReceipt) {
      const [, notice] = posts;
      expect(posts).toHaveLength(2);
      expect(posts.filter(({ key }) => key === post?.key)).toEqual([post]);
      expect(notice?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
      expect(notice?.wireKey).toMatch(/^[a-f0-9-]{36}$/);
      expect(notice?.body.actor).toEqual({ kind: "session", id: replacement });
      expect(notice?.body.body).toContain(`Dispatch committed the create for ${commitTarget}`);
      expect(notice?.body.body).toContain(`<!-- owner-proxy-report:${notice?.key} -->`);
      expect(commits).toEqual([expectedOriginal, { id: "receipt-2", body: notice?.body }]);
      expect(historyReads).toBe(2);
    } else {
      expect(commits).toEqual([expectedOriginal]);
      if (fault === "at deadline" || (!comment && fault !== "503")) {
        expect(posts).toEqual([post]);
      } else if (comment) {
        expect(posts).toEqual([post, post]);
      } else {
        expect(posts).toHaveLength(2);
        expect(posts[1]).toMatchObject({ body: expectedOriginal.body });
        expect(posts[1]?.key).not.toBe(post?.key);
        expect(posts[1]?.wireKey).not.toBe(post?.wireKey);
      }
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
        session: resumedSession,
        actor: resumedSession,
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
