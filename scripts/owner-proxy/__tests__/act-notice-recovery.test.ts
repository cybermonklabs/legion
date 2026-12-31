import { expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const reporter = "11111111-1111-4111-8111-111111111111";
const parent = "22222222-2222-4222-8222-222222222222";
const foreign = "33333333-3333-4333-8333-333333333333";
const owner = "owner@example.com";
const actor = { kind: "session", id: reporter, owner, proven: true };
const comments = "/api/v1/issues/REPORT-1/comments";
const commentEvents = "/api/v1/issues/REPORT-1/events";
const noticeToken = "44444444-4444-4444-8444-444444444444";
const reportArtifact = "55555555-5555-4555-8555-555555555555";
const reportDocuments = "/api/v1/projects/REPORT/artifacts";
const reportDocumentRead = `${reportDocuments}/owner-proxy-reports-md`;
const inbox = `/api/v1/artifacts/${reportArtifact}/asks`;
const artifactEvents = `/api/v1/artifacts/${reportArtifact}/events`;
const roleLookup = "/v1/roles/owner-proxy-example-owner";
const sessionMessage = "/v1/messages/send";
const roleMessage = "/v1/messages/publish";
const program = new URL("fixtures/notice-worker.ts", import.meta.url).pathname;
const dispatch = new URL("fixtures/notice-dispatch.ts", import.meta.url).pathname;

interface Comment {
  id: string;
  body: string;
  author: { kind: string; id: string };
  edited_at?: string | null;
  issue_key?: string;
  artifact_id?: null;
  mentions: { target: string }[];
  people?: string[];
}

type CommentEvent =
  | "matching"
  | "matching after a page"
  | "missing"
  | "wrong source"
  | "wrong session"
  | "wrong token"
  | "wrong recipient";
type CommentReceipt =
  | "complete"
  | "missing id"
  | "wrong id"
  | "wrong author"
  | "wrong body"
  | "wrong issue"
  | "no recipient"
  | "no replay";
type CommentReplay = { status: 201 | 409; event: CommentEvent; receipt: CommentReceipt };

function created(row: unknown, key: string | null, replayed = false) {
  const headers = new Headers();
  if (key) headers.set("Idempotency-Key", key);
  if (replayed) headers.set("Idempotency-Replayed", "?1");
  return Response.json(row, { status: 201, headers });
}

function unknownBody(row: ProxyEntry, addressed = true) {
  const prefix = addressed ? "[Owner](dispatch://person/owner@example.com)\n\n" : "";
  return `${prefix}Owner proxy reported unknown_write at ${row.at}.\n\n${row.reason}\n\nquestions ${row.item}\n\nOwner proxy notice unknown_write:${row.id}.`;
}

async function fixture(noReportTo = false, roleHolder?: string, reportLedger?: string) {
  const directory = await mkdtemp(join(tmpdir(), "act-notice-"));
  const budgetDirectory = join(directory, "legion", "owner-proxy");
  await mkdir(budgetDirectory, { recursive: true, mode: 0o700 });
  const budgetPath = join(budgetDirectory, "report-posts.json");
  const budget = Bun.file(budgetPath);
  await writeFile(
    budgetPath,
    JSON.stringify({ window: Math.floor(Date.now() / (5 * 60_000)) + 1, posted: 0, omitted: 0 }),
    { mode: 0o600 }
  );
  const config = join(directory, "proxy.json");
  const path = join(directory, "ledger.md");
  const ledger = openLedger(path);
  const nativeComments: Comment[] = [];
  const commentsByKey = new Map<string, Comment>();
  let createdCommentEvent: Record<string, unknown> | undefined;
  const nativeAsks: Record<string, unknown>[] = [];
  const askOpened = new Map<number, Record<string, unknown>>();
  const asksByKey = new Map<string, Record<string, unknown>>();
  let inFlightAsk:
    | { key: string | null; session: string | null; commit: () => Record<string, unknown> }
    | undefined;
  const commentFaults: {
    loseNext: boolean;
    omitPeople: boolean;
    refuse?: true;
    replay?: CommentReplay;
  } = {
    loseNext: false,
    omitPeople: false,
  };
  const askFaults = { commitOnRetry: false };
  const reportDocument: {
    exists: boolean;
    requests: string[];
    refusal?: { code: string; status: number };
  } = { exists: true, requests: [] };
  const identity = { proveSession: true };
  const sent: { path: string; key: string | null; bytes: string; session: string }[] = [];
  const attempted: string[] = [];
  const commentEventQueries: string[] = [];
  const inboxRequests: { method: string; query: string }[] = [];
  const loseResponses = new Set<string>();
  const unreadable = new Set<number>();
  let commentReads = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === roleLookup) {
        expect(request.method).toBe("GET");
        attempted.push(url.pathname);
        return roleHolder
          ? Response.json({ holder: roleHolder })
          : new Response(null, { status: 404 });
      }
      if (url.pathname === sessionMessage || url.pathname === roleMessage) {
        expect(request.method).toBe("POST");
        sent.push({ path: url.pathname, key: null, bytes: await request.text(), session: "" });
        return Response.json({ accepted: true });
      }
      const session = request.headers.get("x-fixture-session");
      expect(session).toBeTruthy();
      if (url.pathname === inbox) {
        inboxRequests.push({ method: request.method, query: url.search });
      }
      if (request.method === "GET") {
        attempted.push(url.pathname);
        switch (url.pathname) {
          case "/api/v1/whoami":
            return Response.json({
              kind: "agent",
              owner,
              session: identity.proveSession ? session : null,
              service: null,
            });
          case comments:
            if (unreadable.has(++commentReads)) {
              return Response.json({ code: "UNAVAILABLE" }, { status: 503 });
            }
            return Response.json(
              nativeComments.map((row) => ({
                issue_key: "REPORT-1",
                artifact_id: null,
                edited_at: null,
                ...row,
                ...(commentFaults.replay && { people: undefined }),
              }))
            );
          case commentEvents: {
            commentEventQueries.push(url.search);
            if (
              commentFaults.replay?.event === "matching after a page" &&
              !url.searchParams.has("before")
            ) {
              return Response.json(
                Array.from({ length: 100 }, (_, index) => ({
                  id: 1000 - index,
                  seq: 109 - index,
                  type: "comment.edited",
                  issue_key: "REPORT-1",
                }))
              );
            }
            return Response.json(createdCommentEvent ? [createdCommentEvent] : []);
          }
          case reportDocumentRead:
            reportDocument.requests.push("GET");
            return reportDocument.exists
              ? Response.json({ kind: "doc", id: reportArtifact })
              : Response.json({ code: "ARTIFACT_NOT_FOUND" }, { status: 404 });
          case inbox:
            expect(url.searchParams.get("state")).toBe("all");
            return Response.json(nativeAsks);
          case artifactEvents: {
            const ids = url.searchParams.get("ids");
            expect(ids).toMatch(/^[1-9]\d*$/);
            const opened = askOpened.get(Number(ids));
            return Response.json(opened ? [opened] : []);
          }
          default:
            throw new Error(`Unexpected fixture GET ${url}`);
        }
      }
      expect(request.method).toBe("POST");
      const bytes = await request.text();
      const input = JSON.parse(bytes);
      const key = request.headers.get("Idempotency-Key");
      sent.push({ path: url.pathname, key, bytes, session: session ?? "" });
      if (url.pathname === reportDocuments) {
        reportDocument.requests.push("POST");
        expect(key).toMatch(/^owner-proxy:[0-9a-f]{64}$/);
        expect(input).toEqual({ name: "owner-proxy-reports.md" });
        const refusal =
          reportDocument.refusal ??
          (reportDocument.exists ? { code: "ARTIFACT_INPUT", status: 400 } : undefined);
        if (refusal)
          return Response.json(
            { code: refusal.code },
            { status: refusal.status, headers: { "Idempotency-Key": key as string } }
          );
        reportDocument.exists = true;
        return created({ artifact: { kind: "doc", id: reportArtifact } }, key);
      }
      const author = { kind: "session", id: session as string, owner, proven: true };
      if (url.pathname === inbox) {
        const previous = key && asksByKey.get(key);
        if (previous) return created(previous, key, true);
        if (inFlightAsk && key && inFlightAsk.key === key) {
          if (inFlightAsk.session !== session) inFlightAsk.commit();
          return Response.json(
            { code: "KEY_IN_FLIGHT" },
            { status: 409, headers: { "Idempotency-Key": key, "Retry-After": "1" } }
          );
        }
        if (input.actor) expect(input.actor).toEqual({ kind: "session", id: session });
        const commit = () => {
          const opened_event_id = askOpened.size + 73;
          const ask = {
            ...input,
            id: crypto.randomUUID(),
            author,
            opened_event_id,
            artifact_id: reportArtifact,
            issue_key: null,
          };
          askOpened.set(opened_event_id, {
            id: opened_event_id,
            type: "ask.opened",
            artifact_id: reportArtifact,
            issue_key: null,
            actor: author,
            payload: { ...ask },
          });
          nativeAsks.push(ask);
          if (key) asksByKey.set(key, ask);
          return ask;
        };
        if (askFaults.commitOnRetry && !inFlightAsk) {
          inFlightAsk = { key, session, commit };
          return Response.json({ code: "PROXY_DISPATCH_UNREACHABLE" }, { status: 502 });
        }
        const ask = commit();
        const match = /Owner proxy notice (\S+)\.$/.exec(String(input.question));
        if (match?.[1] && loseResponses.delete(match[1])) {
          return Response.json({ code: "UNAVAILABLE" }, { status: 502 });
        }
        return created(ask, key);
      }
      expect(url.pathname).toBe(comments);
      if (
        !key &&
        String(input.body).includes("additional owner proxy Dispatch posts were omitted")
      ) {
        expect(input.mentions).toEqual([]);
        return created({ id: "omission-summary" }, null);
      }
      expect(input.mentions).toEqual([{ target: `person:${owner}` }]);
      if (key && commentFaults.refuse) {
        return Response.json(
          { code: "INVALID_COMMENT" },
          { status: 400, headers: { "Idempotency-Key": key } }
        );
      }
      const previous = key && commentsByKey.get(key);
      if (previous) {
        const replay = commentFaults.replay;
        if (replay && replay.event !== "missing") {
          const nativeActor = previous.author;
          createdCommentEvent = {
            id: 91,
            seq: 5,
            type: "comment.created",
            issue_key: "REPORT-1",
            artifact_id: null,
            actor: {
              ...nativeActor,
              ...(replay.event === "wrong session" && { id: foreign }),
              ...(replay.event === "wrong token" && {
                act: { session: nativeActor.id, session_proven: true, token_id: noticeToken },
              }),
            },
            payload: {
              body: previous.body,
              edited_at: previous.edited_at,
              mentions: previous.mentions,
              thread_logins: [replay.event === "wrong recipient" ? "other@example.com" : owner],
              id: replay.event === "wrong source" ? crypto.randomUUID() : previous.id,
              issue_key: "REPORT-1",
              artifact_id: null,
              author: nativeActor,
            },
          };
        }
        if (replay?.status === 409) {
          return Response.json(
            { code: "KEY_COMMITTED" },
            { status: 409, headers: { "Idempotency-Key": key } }
          );
        }
        return created(
          {
            ...previous,
            ...(replay?.receipt === "missing id" && { id: "" }),
            ...(replay?.receipt === "wrong id" && { id: crypto.randomUUID() }),
            ...(replay?.receipt === "wrong author" && {
              author: { ...previous.author, id: foreign },
            }),
            ...(replay?.receipt === "wrong body" && { body: `${previous.body}\nEdited body` }),
            ...(replay?.receipt === "wrong issue" && { issue_key: "REPORT-2" }),
            ...(replay?.receipt === "no recipient" && { people: [] }),
          },
          key,
          true
        );
      }
      if (input.actor) expect(input.actor).toEqual({ kind: "session", id: session });
      const id = crypto.randomUUID();
      const row = {
        id,
        issue_key: "REPORT-1",
        artifact_id: null,
        body: input.body,
        author,
        mentions: input.mentions,
        edited_at: null,
        people: commentFaults.omitPeople ? [] : [owner],
      };
      nativeComments.push(row);
      if (key) commentsByKey.set(key, row);
      if (key && (commentFaults.loseNext || loseResponses.delete(key))) {
        commentFaults.loseNext = false;
        return Response.json({ code: "PROXY_DISPATCH_UNREACHABLE" }, { status: 502 });
      }
      return created(row, key);
    },
  });
  const attestation = join(directory, "isolated-dispatch-origin");
  await writeFile(attestation, server.url.origin, { mode: 0o600 });
  const bin = join(directory, "dispatch");
  await Bun.write(bin, `#!/bin/sh\nexec '${process.execPath}' '${dispatch}' "$@"\n`);
  await chmod(bin, 0o700);
  await Bun.write(
    config,
    JSON.stringify({
      owner: { email: owner, github: "example-owner" },
      ledger: path,
      ...(noReportTo ? { report_project: "REPORT" } : { report_to: "dispatch://REPORT-1" }),
      model: "fixture",
      kinds: { approvals: "off", questions: "off", deployments: "off", code_owner_reviews: "off" },
    })
  );
  await ledger.append(newEntry({ type: "start", kind: "proxy", session: parent, actor: parent }));

  return {
    server,
    nativeComments,
    nativeAsks,
    askOpened,
    commentFaults,
    askFaults,
    reportDocument,
    identity,
    sent,
    attempted,
    commentEventQueries,
    inboxRequests,
    loseResponses,
    unreadable,
    rows: () => ledger.readDays(),
    async endReportWindow() {
      const counter = await budget.json();
      const window = Math.floor(Date.now() / (5 * 60_000)) - 1;
      await Bun.write(budget, JSON.stringify({ ...counter, window }));
    },
    async localReports() {
      const file = Bun.file(join(directory, "legion", "owner-proxy", "reports.jsonl"));
      if (!(await file.exists())) return [];
      return (await file.text())
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));
    },
    async recordPending(row: ProxyEntry, fields: Record<string, unknown> = {}) {
      return ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: "delivery_failed",
          session: reporter,
          actor: reporter,
          attempted_key: `unknown_write:${row.id}`,
          failure_type: "unknown_write",
          failure_at: row.at,
          message: row.reason,
          failure_item: row.item,
          failure_kind: row.kind,
          owner_delivered: false,
          delivery_pending: ["owner"],
          ...fields,
        })
      );
    },
    async row(fields: Record<string, unknown> = {}) {
      return ledger.append(
        newEntry({
          type: "unknown",
          kind: "questions",
          state: "final",
          mode: "decide",
          revision: null,
          project: "REPORT",
          actor: reporter,
          session: reporter,
          judge_session: reporter,
          item: `dispatch://REPORT-1/ask/${crypto.randomUUID()}`,
          reason: "Write read-back was unavailable",
          ...fields,
        })
      );
    },
    async invoke(
      mode: string,
      row?: ProxyEntry,
      session = reporter,
      attested = true,
      envoyAttested = true
    ) {
      const child = Bun.spawn([process.execPath, program, config, mode, row?.id ?? ""], {
        env: {
          PATH: `${directory}:/usr/bin:/bin`,
          OMP_SESSION_ID: session,
          XDG_STATE_HOME: directory,
          DISPATCH_TOKEN_BROKER: "1",
          NOTICE_FIXTURE_ORIGIN: server.url.origin,
          ...(reportLedger && { NOTICE_FIXTURE_REPORT_LEDGER: reportLedger }),
          DISPATCH_URL: server.url.origin,
          ...(envoyAttested && {
            OWNER_PROXY_ISOLATED_ENVOY_URL: server.url.origin,
            OWNER_PROXY_ISOLATED_ENVOY_ATTESTATION: attestation,
          }),
          ...(attested && { OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation }),
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (code !== 0) throw new Error(`Notice ${mode} exited ${code}: ${stdout}${stderr}`);
    },
  };
}

function reports(rows: ProxyEntry[], row: ProxyEntry) {
  return rows.filter(
    (entry) => entry.type === "report" && String(entry.attempted_key).endsWith(`:${row.id}`)
  );
}

test.each([false, true])(
  "keeps one local notice and leaves owner delivery pending (Inbox: %s)",
  async (noReportTo) => {
    const f = await fixture(noReportTo);
    try {
      const row = await f.row();
      if (noReportTo) {
        await f.recordPending(row, {
          state: "recorded",
          locally_recorded: true,
          delivery_pending: [],
        });
      }
      await expect(f.invoke("wake", undefined, foreign, false)).rejects.toThrow(
        /requires the attested isolated Dispatch origin/
      );
      expect(f.attempted).toEqual([]);
      expect(f.sent).toEqual([]);
      const matching = (await f.localReports()).filter(
        (notice) => notice.key === `unknown_write:${row.id}`
      );
      expect(matching).toHaveLength(1);
      expect(matching[0]).toMatchObject({ message: row.reason, item: row.item });
      const report = reports(await f.rows(), row).at(-1);
      expect(report).toMatchObject({ locally_recorded: true });
      expect(report?.delivery_pending).toContain("owner");
      expect(report?.delivery_route).toBe("local");
      expect(report?.owner_delivered).toBe(false);
      expect(report?.owner_receipt).toBeUndefined();
      await f.invoke("act", row, reporter, false);
      expect(
        (await f.localReports()).filter((entry) => entry.key === matching[0]?.key)
      ).toHaveLength(1);
    } finally {
      f.server.stop(true);
    }
  },
  60_000
);

test("a foreign sender, a different body, an unproved sender or a missing recipient prove no delivery", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    const marker = `Owner proxy notice unknown_write:${row.id}.`;
    f.nativeComments.push(
      {
        id: "foreign",
        body: unknownBody(row),
        author: { kind: "session", id: foreign },
        mentions: [{ target: owner }],
      },
      {
        id: "different",
        body: `Different contents.\n\n${marker}`,
        author: actor,
        mentions: [{ target: owner }],
      },
      {
        id: "unproved",
        body: unknownBody(row),
        author: { kind: "session", id: reporter },
        mentions: [],
      },
      { id: "unaddressed", body: unknownBody(row, false), author: actor, mentions: [] }
    );
    await f.invoke("wake");
    expect(f.nativeComments).toHaveLength(5);
    const written = f.nativeComments[4];
    expect(written?.body).toBe(unknownBody(row));
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_receipt: written?.id,
      state: "reported",
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("an edited exact match leaves owner delivery unresolved without another comment", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    f.nativeComments.push({
      id: "edited-comment",
      author: actor,
      body: unknownBody(row),
      mentions: [],
      edited_at: new Date().toISOString(),
    });
    await f.invoke("wake");
    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(0);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
      delivery_errors: [expect.stringContaining("edited")],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a keyed write response without its owner recipient leaves the notice pending", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    f.commentFaults.omitPeople = true;
    await f.invoke("act", row);
    expect(f.nativeComments).toHaveLength(1);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
      delivery_errors: [expect.stringContaining("recipient")],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("recovering the exact comment without owner delivery leaves it pending without a second POST", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    const key = `unknown_write:${row.id}`;
    f.commentFaults.omitPeople = true;
    f.loseResponses.add(key);
    await f.invoke("act", row);
    expect(f.nativeComments).toEqual([
      expect.objectContaining({
        author: actor,
        body: unknownBody(row),
        edited_at: null,
        mentions: [{ target: `person:${owner}` }],
        people: [],
      }),
    ]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
      notice_source: { author: actor, path: comments, recipient: owner, keyed: true },
    });

    const readsBeforeRecovery = f.attempted.length;
    await f.invoke("wake", undefined, foreign);
    expect(f.attempted.slice(readsBeforeRecovery)).toContain(comments);
    expect(f.sent.filter(({ path }) => path === comments).map((post) => post.key)).toEqual([key]);
    const recovered = reports(await f.rows(), row).at(-1);
    expect(recovered).toMatchObject({ owner_delivered: false, delivery_pending: ["owner"] });
    expect(recovered?.owner_receipt).toBeUndefined();
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a definite Dispatch notice refusal is recorded without repeating that POST", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    f.commentFaults.refuse = true;
    await f.invoke("act", row);
    await f.invoke("wake", undefined, foreign);
    await f.invoke("wake", undefined, foreign);

    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(1);
    expect(f.nativeComments).toHaveLength(0);
    expect(f.sent.filter(({ path }) => path === sessionMessage)).toHaveLength(1);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: [],
      notice_source: { refusalCode: "INVALID_COMMENT" },
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test.each([400, 409, undefined])(
  "an Inbox notice resolves the configured project document with a keyed create (refusal: %s)",
  async (refusalStatus) => {
    const f = await fixture(true, undefined, "dispatch://UNRELATED-1/artifact/ledger-md");
    try {
      const existing = refusalStatus !== undefined;
      f.reportDocument.exists = existing;
      if (refusalStatus === 409)
        f.reportDocument.refusal = { code: "ARTIFACT_NAME_TAKEN", status: refusalStatus };
      const row = await f.row();
      await f.invoke("act", row);
      expect(f.reportDocument.requests).toEqual(existing ? ["POST", "GET"] : ["POST"]);
      expect(f.sent.filter(({ key }) => key)).toEqual([
        expect.objectContaining({ path: reportDocuments, session: reporter }),
        expect.objectContaining({ path: inbox, session: reporter }),
      ]);
      expect(f.nativeAsks).toEqual([expect.objectContaining({ asked_of: owner })]);
      expect(reports(await f.rows(), row).at(-1)).toMatchObject({
        owner_delivered: true,
        owner_receipt: f.nativeAsks[0]?.id,
        delivery_route: "inbox",
      });
    } finally {
      f.server.stop(true);
    }
  },
  60_000
);

test("a refused report document keeps the owner notice pending and alerts the parent session", async () => {
  const f = await fixture(true);
  try {
    f.reportDocument.exists = false;
    f.reportDocument.refusal = { code: "FORBIDDEN", status: 403 };
    const row = await f.row();
    await f.invoke("act", row);
    expect(f.nativeAsks).toHaveLength(0);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      report_document_refusal_code: "FORBIDDEN",
      delivery_pending: ["owner"],
    });
    expect(reports(await f.rows(), row).at(-1)?.delivery_refusal_code).toBeUndefined();
    const messages = f.sent.filter(({ path }) => path === sessionMessage);
    expect(messages).toHaveLength(1);
    expect(messages[0]?.bytes).toContain("The full report document could not be stored");

    await f.invoke("wake");
    expect(f.reportDocument.requests.filter((method) => method === "POST")).toHaveLength(1);
    expect(f.nativeAsks).toHaveLength(0);
    f.reportDocument.exists = true;
    await f.invoke("wake");
    expect(f.reportDocument.requests.filter((method) => method === "POST")).toHaveLength(1);
    expect(f.nativeAsks).toEqual([expect.objectContaining({ asked_of: owner })]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: true,
      delivery_pending: [],
    });
    expect(f.sent.filter(({ path }) => path === sessionMessage)).toHaveLength(1);
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a refused document alerts the parent after the ordinary session notice was delivered", async () => {
  const f = await fixture(true);
  try {
    f.reportDocument.exists = false;
    f.reportDocument.refusal = { code: "INTERNAL_ERROR", status: 503 };
    const row = await f.row();
    await f.invoke("act", row);
    const sessionMessages = () => f.sent.filter(({ path }) => path === sessionMessage);
    expect(sessionMessages()).toHaveLength(1);
    expect(sessionMessages()[0]?.bytes).not.toContain(
      "The full report document could not be stored"
    );
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
    });

    f.reportDocument.refusal = { code: "FORBIDDEN", status: 403 };
    await f.endReportWindow();
    await f.invoke("wake");
    expect(sessionMessages()).toHaveLength(2);
    expect(sessionMessages()[1]?.bytes).toContain("The full report document could not be stored");
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      report_document_refusal_code: "FORBIDDEN",
      delivery_pending: ["owner"],
    });
    expect(f.nativeAsks).toHaveLength(0);
    expect(f.reportDocument.requests).toEqual(["POST", "POST", "GET"]);
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a committed own-name notice joins the original writer independently of the act", async () => {
  const f = await fixture();
  try {
    const row = await f.row({ judge_session: parent, token_id: noticeToken });
    const key = `unknown_write:${row.id}`;
    f.commentFaults.replay = { status: 409, event: "matching", receipt: "no replay" };
    f.loseResponses.add(key);
    await f.invoke("act", row);
    await f.invoke("wake", undefined, foreign);

    expect(f.nativeComments).toHaveLength(1);
    expect(f.attempted).toContain(commentEvents);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: f.nativeComments[0]?.id,
      owner_event_id: 91,
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test.each([
  [201, "matching", "complete", true],
  [201, "missing", "complete", true],
  [201, "missing", "missing id", false],
  [201, "missing", "wrong id", false],
  [201, "missing", "wrong author", false],
  [201, "missing", "wrong body", false],
  [201, "missing", "wrong issue", false],
  [201, "missing", "no recipient", false],
  [409, "matching", "no replay", true],
  [409, "matching after a page", "no replay", true],
  [409, "missing", "no replay", false],
  [409, "wrong source", "no replay", false],
  [409, "wrong session", "no replay", false],
  [409, "wrong token", "no replay", false],
  [409, "wrong recipient", "no replay", false],
] as const)(
  "keyed notice control: comment replay %d, %s event, %s receipt",
  async (status, event, receipt, delivered) => {
    const f = await fixture();
    try {
      const row = await f.row({ token_id: noticeToken });
      const key = `unknown_write:${row.id}`;
      f.commentFaults.replay = { status, event, receipt };
      f.loseResponses.add(key);
      await f.invoke("act", row);
      await f.invoke("wake", undefined, foreign);
      await f.invoke("wake", undefined, foreign);

      const posts = f.sent.filter(({ path }) => path === comments);
      expect(posts).toHaveLength(status === 409 || delivered ? 2 : 3);
      expect(posts.slice(0, 2).map((post) => post.session)).toEqual([reporter, foreign]);
      expect([...new Set(posts.map((post) => post.key))]).toEqual([key]);
      expect([...new Set(posts.map((post) => post.bytes))]).toHaveLength(1);
      expect(f.nativeComments).toEqual([
        expect.objectContaining({ body: unknownBody(row), author: actor }),
      ]);
      if (status === 409) expect(f.attempted).toContain(commentEvents);
      if (event === "matching after a page") {
        expect(f.commentEventQueries).toEqual([
          "?order=desc&limit=100",
          "?order=desc&limit=100&before=10",
        ]);
      }

      const rows = await f.rows();
      const latest = reports(rows, row).at(-1);
      const canonical = rows.filter(
        ({ failure_type, failure_key }) =>
          failure_type === "dispatch_committed_unattributed" && failure_key === key
      );
      const privateRows = (await f.localReports()).filter(
        (entry) => entry.type === "dispatch_committed_unattributed" && entry.key === key
      );
      if (delivered) {
        expect(latest).toMatchObject({
          owner_delivered: true,
          owner_receipt: f.nativeComments[0]?.id,
          delivery_pending: [],
        });
        if (status === 409) expect(latest?.owner_event_id).toBe(91);
      } else {
        expect(latest).toMatchObject({ owner_delivered: false });
        expect(latest?.owner_receipt).toBeUndefined();
      }
      if (status === 409 && !delivered) {
        expect(latest).toMatchObject({
          delivery_pending: ["owner"],
          notice_source: { committed: true },
        });
        expect(canonical).toEqual([
          expect.objectContaining({
            type: "report",
            kind: "proxy",
            state: "committed_unattributed",
            failure_type: "dispatch_committed_unattributed",
            failure_key: key,
            failure_item: row.item,
            write_operation: "comment",
          }),
        ]);
        expect(canonical[0]?.delivery_pending).toBeUndefined();
        expect(canonical[0]?.owner_receipt).toBeUndefined();
        expect(canonical[0]?.item).toBeUndefined();
        expect(privateRows).toEqual([
          expect.objectContaining({
            type: "dispatch_committed_unattributed",
            failure_type: "dispatch_committed_unattributed",
            key,
            at: canonical[0]?.at,
            failure_item: row.item,
          }),
        ]);
      } else {
        expect(canonical).toEqual([]);
        expect(privateRows).toEqual([]);
      }
    } finally {
      f.server.stop(true);
    }
  },
  60_000
);

test("a corrupt notice checkpoint leaves its owner pending and the wake still reports the next item", async () => {
  const f = await fixture();
  try {
    const unreadable = await f.row();
    const corrupt = {
      author: { kind: "session", id: reporter },
      path: comments,
      recipient: owner,
      keyed: true,
    };
    await f.recordPending(unreadable, { notice_source: corrupt });
    const fresh = await f.row();
    await f.invoke("wake");
    await f.invoke("wake");
    expect(f.sent.filter(({ path }) => path === comments).map(({ key }) => key)).toEqual([
      `unknown_write:${fresh.id}`,
    ]);
    expect(reports(await f.rows(), unreadable).at(-1)).toMatchObject({
      notice_source: corrupt,
      owner_delivered: false,
      delivery_pending: ["owner"],
      delivery_errors: [expect.stringContaining("checkpoint")],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("lost comment responses below the cap and at its last slot recover without another POST", async () => {
  const f = await fixture();
  try {
    const first = await f.row();
    await f.row();
    const third = await f.row();
    const next = await f.row();
    f.loseResponses.add(`unknown_write:${first.id}`);
    f.loseResponses.add(`unknown_write:${third.id}`);
    await f.invoke("wake");
    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(3);
    expect(f.nativeComments.some(({ body }) => body.includes(next.id))).toBe(false);
    expect(reports(await f.rows(), next).at(-1)).toMatchObject({
      delivery_pending: ["owner"],
      state: "delivery_failed",
    });
    await f.invoke("wake", undefined, foreign);
    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(3);
    const recoveredAtCap = await f.rows();
    for (const row of [first, third]) {
      expect(reports(recoveredAtCap, row).at(-1)).toMatchObject({
        owner_receipt: f.nativeComments.find(({ body }) => body === unknownBody(row))?.id,
        delivery_pending: [],
      });
    }
    await f.endReportWindow();
    await f.invoke("wake", undefined, foreign);
    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(5);
    const recorded = await f.rows();
    for (const row of [first, third, next]) {
      const matches = f.nativeComments.filter(({ body }) => body === unknownBody(row));
      expect(matches).toHaveLength(1);
      expect(reports(recorded, row).at(-1)).toMatchObject({
        owner_receipt: matches[0]?.id,
        delivery_pending: [],
      });
    }
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a receipt lookup at the cap succeeds and only an unsent notice is summarized", async () => {
  const f = await fixture();
  try {
    await f.row();
    await f.row();
    await f.row();
    const landed = await f.row();
    const omitted = await f.row();
    f.nativeComments.push({
      id: "known-receipt",
      people: [owner],
      author: actor,
      mentions: [{ target: owner }],
      body: unknownBody(landed),
    });
    await f.invoke("wake");
    expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(3);
    expect(
      (await f.localReports()).filter((entry) => entry.type === "report_post_refused")
    ).toEqual([expect.objectContaining({ body: expect.stringContaining(omitted.id) })]);
    expect(reports(await f.rows(), landed).at(-1)).toMatchObject({
      owner_receipt: "known-receipt",
      state: "reported",
    });
    expect(reports(await f.rows(), omitted).at(-1)).toMatchObject({ delivery_pending: ["owner"] });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("three unreadable or expired lookups leave a slot for the fresh notice", async () => {
  const f = await fixture();
  try {
    const expired = await f.row();
    await f.recordPending(expired, {
      notice_source: {
        author: actor,
        path: comments,
        recipient: owner,
        keyed: true,
        attemptedAt: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString(),
      },
    });
    const unreadable = [await f.row(), await f.row()];
    const fresh = await f.row();
    f.unreadable.add(2);
    f.unreadable.add(3);
    await f.invoke("wake");
    expect(f.attempted.filter((path) => path === comments)).toHaveLength(4);
    expect(f.sent.filter(({ path }) => path === comments).map(({ key }) => key)).toEqual([
      `unknown_write:${fresh.id}`,
    ]);
    const recorded = await f.rows();
    for (const row of [expired, ...unreadable]) {
      expect(reports(recorded, row).at(-1)).toMatchObject({
        delivery_pending: ["owner"],
        state: "delivery_failed",
      });
    }
  } finally {
    f.server.stop(true);
  }
}, 120_000);

test("the age of a deferred and unsent notice does not end its eligibility", async () => {
  const f = await fixture();
  try {
    const row = await f.row({ at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString() });
    await f.recordPending(row);
    await f.invoke("wake");
    expect(f.nativeComments.map(({ body }) => body)).toEqual([unknownBody(row)]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_receipt: f.nativeComments[0]?.id,
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test.each(["stale", "missing-attribution"])(
  "%s direct and wake recovery use the same durable bytes",
  async (mode) => {
    const f = await fixture();
    try {
      const opening = await f.row(
        mode === "stale"
          ? {
              type: "stale_caught",
              state: "final",
              undo_state: "unavailable",
              reason: "Review was written after the head moved",
            }
          : { type: "sending", state: "sending", judge_session: undefined }
      );
      f.commentFaults.loseNext = true;
      await f.invoke(`finish-${mode}`, opening);
      const rows = await f.rows();
      const terminal = mode === "stale" ? opening : rows.findLast(({ type }) => type === "unknown");
      if (!terminal) throw new Error("Expected terminal act");
      const first = f.sent.find(({ path }) => path === comments);
      if (!first) throw new Error("Expected direct comment");
      expect(reports(rows, terminal).at(-1)).toMatchObject({
        owner_delivered: false,
        delivery_pending: ["owner"],
      });
      await f.invoke("wake", undefined, foreign);
      expect(f.sent.filter(({ path }) => path === comments)).toHaveLength(1);
      expect(reports(await f.rows(), terminal).at(-1)).toMatchObject({
        owner_delivered: true,
        owner_receipt: f.nativeComments[0]?.id,
      });
      const recovery = await fixture();
      try {
        await recovery.row(terminal);
        await recovery.invoke("wake");
        expect(recovery.sent.find(({ path }) => path === comments)?.bytes).toBe(first.bytes);
      } finally {
        recovery.server.stop(true);
      }
    } finally {
      f.server.stop(true);
    }
  },
  60_000
);

test("a final reversal refusal keeps its durable explanation and produces one notice", async () => {
  const f = await fixture();
  try {
    const row = await f.row({
      type: "stale_caught",
      state: "final",
      undo_state: "not_sent",
      undo_write: { path: "/release", method: "POST", body: {} },
      undo_reason: "The original attempt changed before the reversal",
      reason: "The approval was made after supersession",
    });
    await f.invoke("finish-stale", row);
    await f.invoke("wake");
    const recorded = await f.rows();
    expect(recorded.filter(({ type }) => type === "stale_caught").map(({ id }) => id)).toEqual([
      row.id,
    ]);
    expect(f.nativeComments).toHaveLength(1);
    expect(f.nativeComments[0]?.body).toContain(String(row.reason));
    expect(f.nativeComments[0]?.body).toContain(String(row.undo_reason));
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("recovery retires a pending deployment reversal without invoking the write callback", async () => {
  const f = await fixture();
  try {
    const row = await f.row({
      type: "stale_caught",
      state: "undo_pending",
      kind: "deployments",
      item: "https://github.com/example/service/actions/runs/42#environment-8",
      intent_id: "previous-release",
      undo_state: "pending",
      undo_write: { path: "/release", method: "POST", body: {} },
      source_id: "original-approval",
    });
    await f.invoke("recover-pending-reversal", row);
    await f.invoke("wake");
    const observed = (await f.rows()).findLast(({ intent_id }) => intent_id === row.intent_id);
    expect(observed).toMatchObject({
      state: "final",
      undo_state: "not_sent",
      source_id: "original-approval",
    });
    expect(f.nativeComments).toHaveLength(1);
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("wake reports a confirmed attempt discrepancy while leaving the native receipt intact", async () => {
  const f = await fixture();
  try {
    const row = await f.row({
      type: "confirmed",
      state: "confirmed",
      kind: "deployments",
      item: "https://github.com/example/service/actions/runs/12345",
      act_failure: "act_receipt_notice",
      reason: "The approval landed on attempt 2 instead of attempt 1",
      source_id: "native-deployment-receipt",
    });
    await f.invoke("wake");
    await f.invoke("act", row);
    expect(f.nativeComments).toHaveLength(1);
    expect(f.nativeComments[0]?.body).toContain(String(row.reason));
    expect((await f.rows()).find(({ id }) => id === row.id)).toEqual(row);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      failure_type: "act_receipt_notice",
      state: "reported",
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("two callers for the same keyed act record one comment and one proxy session message", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    await Promise.all([f.invoke("act", row), f.invoke("wake", undefined, foreign)]);
    expect(f.nativeComments.map(({ body }) => body)).toEqual([unknownBody(row)]);
    expect(
      f.sent
        .filter(({ path }) => path === sessionMessage)
        .map(({ bytes }) => JSON.parse(bytes).target_session)
    ).toEqual([parent]);
    expect(reports(await f.rows(), row).filter(({ state }) => state === "reported")).toHaveLength(
      1
    );
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a suppressed Envoy notice stays pending until the session receives it", async () => {
  const f = await fixture();
  try {
    const row = await f.row();
    await f.invoke("act", row, reporter, true, false);
    expect(f.nativeComments).toHaveLength(1);
    expect(f.sent.filter(({ path }) => path === sessionMessage)).toEqual([]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: true,
      delivery_pending: ["session"],
    });

    await f.invoke("wake", undefined, foreign);
    expect(f.nativeComments).toHaveLength(1);
    expect(
      f.sent
        .filter(({ path }) => path === sessionMessage)
        .map(({ bytes }) => JSON.parse(bytes).target_session)
    ).toEqual([parent]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({ delivery_pending: [] });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("keyed notice control: five direct workers share three individual POST slots", async () => {
  const f = await fixture();
  try {
    const rows = [await f.row(), await f.row(), await f.row(), await f.row(), await f.row()];
    for (const row of rows) await f.invoke("act", row);

    const individuals = f.sent
      .filter(({ path }) => path === comments)
      .map(({ key, bytes }) => ({ key, body: JSON.parse(bytes).body as string }));
    expect(individuals).toEqual(
      rows.slice(0, 3).map((row) => ({ key: `unknown_write:${row.id}`, body: unknownBody(row) }))
    );
    const saved = await f.rows();
    for (const row of rows.slice(0, 3)) {
      expect(reports(saved, row).at(-1)).toMatchObject({
        owner_delivered: true,
        owner_receipt: f.nativeComments.find(({ body }) => body === unknownBody(row))?.id,
        delivery_pending: [],
      });
    }
    for (const row of rows.slice(3)) {
      expect(reports(saved, row).at(-1)).toMatchObject({
        owner_delivered: false,
        delivery_pending: ["owner"],
      });
      expect(reports(saved, row).at(-1)?.notice_source).toBeUndefined();
    }
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("without a report issue the named owner gets an Inbox ask and the recorded parent gets a message", async () => {
  const f = await fixture(true, foreign);
  try {
    const row = await f.row();
    f.loseResponses.add(`unknown_write:${row.id}`);
    await f.invoke("act", row);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
    });
    await f.invoke("wake", undefined, foreign);
    expect(f.nativeAsks).toHaveLength(1);
    expect(f.nativeAsks[0]).toMatchObject({ asked_of: owner, question: unknownBody(row, false) });
    expect(
      f.sent
        .filter(({ path }) => path === sessionMessage || path === roleMessage)
        .map(({ bytes }) => {
          const { target_session, topic } = JSON.parse(bytes);
          return target_session ?? topic;
        })
        .sort()
    ).toEqual([parent, "notifications.role.owner-proxy-example-owner"]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_receipt: f.nativeAsks[0]?.id,
      ask_id: f.nativeAsks[0]?.id,
      delivery_pending: [],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("keyed notice control: a second worker recovers an in-flight Inbox ask", async () => {
  const f = await fixture(true);
  try {
    const row = await f.row({ token_id: noticeToken });
    const key = `unknown_write:${row.id}`;
    f.askFaults.commitOnRetry = true;
    await f.invoke("act", row);
    expect(f.nativeAsks).toHaveLength(0);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
    });

    await f.invoke("wake", undefined, foreign);
    await f.invoke("wake", undefined, foreign);

    const posts = f.sent.filter(({ path }) => path === inbox);
    expect(posts).toHaveLength(2);
    expect([...new Set(posts.map((post) => post.key))]).toEqual([key]);
    expect([...new Set(posts.map((post) => post.session))]).toEqual([reporter, foreign]);
    expect([...new Set(posts.map((post) => post.bytes))]).toHaveLength(1);
    expect(f.nativeAsks).toEqual([
      expect.objectContaining({
        author: actor,
        asked_of: owner,
        question: unknownBody(row, false),
      }),
    ]);
    expect(f.attempted).toContain(artifactEvents);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: true,
      owner_receipt: f.nativeAsks[0]?.id,
      owner_event_id: f.nativeAsks[0]?.opened_event_id,
      ask_id: f.nativeAsks[0]?.id,
      delivery_pending: [],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);

test("a legacy unkeyed Inbox notice recovers its existing opening event and sends one parent message", async () => {
  const f = await fixture(true, parent);
  try {
    const row = await f.row();
    const checkpoint = await f.recordPending(row, {
      delivery_pending: ["owner", "session", "role"],
      notice_source: {
        author: actor,
        path: inbox,
        recipient: owner,
        keyed: false,
        attemptedAt: row.at,
      },
    });
    const ask = {
      id: "legacy-ask",
      artifact_id: reportArtifact,
      issue_key: null,
      author: actor,
      asked_of: owner,
      question: unknownBody(row, false),
      opened_event_id: 73,
    };
    f.nativeAsks.push(ask);
    f.askOpened.set(73, {
      id: 73,
      type: "ask.opened",
      artifact_id: reportArtifact,
      issue_key: null,
      actor,
      payload: ask,
    });
    await f.invoke("wake");

    const posts = f.sent.filter(({ path }) => path === inbox);
    const messageTargets = f.sent
      .filter(({ path }) => path === sessionMessage)
      .map(({ bytes }) => JSON.parse(bytes).target_session);
    expect({ inboxPosts: posts.length, messageTargets }).toEqual({
      inboxPosts: 0,
      messageTargets: [parent],
    });
    expect(f.inboxRequests).toEqual([{ method: "GET", query: "?state=all" }]);
    expect(f.attempted).toContain(roleLookup);
    expect(f.nativeAsks).toHaveLength(1);
    expect(f.attempted).toContain(artifactEvents);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      report_retry_of: checkpoint.id,
      state: "reported",
      owner_delivered: true,
      owner_receipt: f.nativeAsks[0]?.id,
      owner_event_id: f.nativeAsks[0]?.opened_event_id,
      ask_id: f.nativeAsks[0]?.id,
      delivery_pending: [],
    });

    const sentCount = f.sent.length;
    await f.invoke("wake", undefined, foreign);
    expect(f.sent).toHaveLength(sentCount);
  } finally {
    f.server.stop(true);
  }
}, 120_000);

test("an ambiguous legacy unkeyed Inbox checkpoint stays pending and read-only", async () => {
  const f = await fixture(true, parent);
  try {
    const row = await f.row();
    await f.recordPending(row, {
      notice_source: {
        author: actor,
        path: inbox,
        recipient: owner,
        keyed: false,
        attemptedAt: row.at,
      },
    });
    await f.invoke("wake");
    await f.invoke("wake", undefined, foreign);
    expect(f.inboxRequests).toEqual([
      { method: "GET", query: "?state=all" },
      { method: "GET", query: "?state=all" },
    ]);
    expect(f.nativeAsks).toEqual([]);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
      notice_source: { keyed: false },
    });
  } finally {
    f.server.stop(true);
  }
}, 120_000);

test.each(["question", "asked_of", "id"])(
  "a changed Inbox row cannot replace the opening event's %s",
  async (field) => {
    const f = await fixture(true);
    try {
      const row = await f.row();
      f.loseResponses.add(`unknown_write:${row.id}`);
      await f.invoke("act", row);
      const event = f.askOpened.get(73);
      if (!event) throw new Error("No ask was committed");
      if (field === "id") event.id = 74;
      else
        event.payload = {
          ...(event.payload as Record<string, unknown>),
          [field]: "Different at opening",
        };
      await f.invoke("wake", undefined, foreign);
      expect(f.attempted).toContain(artifactEvents);
      expect(f.nativeAsks).toHaveLength(1);
      expect(reports(await f.rows(), row).at(-1)).toMatchObject({
        owner_delivered: false,
        delivery_pending: ["owner"],
        delivery_errors: [expect.stringContaining("ask.opened")],
      });
    } finally {
      f.server.stop(true);
    }
  },
  120_000
);

test("an unproved session cannot use a same-owner Inbox row as a receipt", async () => {
  const f = await fixture(true);
  try {
    const row = await f.row();
    f.identity.proveSession = false;
    f.nativeAsks.push({
      id: "unproved-ask",
      asked_of: owner,
      question: unknownBody(row, false),
      author: { kind: "session", id: reporter, owner },
    });
    await f.invoke("wake");
    expect(f.sent.filter(({ path }) => path === inbox)).toHaveLength(0);
    expect(reports(await f.rows(), row).at(-1)).toMatchObject({
      owner_delivered: false,
      delivery_pending: ["owner"],
    });
  } finally {
    f.server.stop(true);
  }
}, 60_000);
