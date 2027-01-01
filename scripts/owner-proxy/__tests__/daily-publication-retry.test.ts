import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { readDailyAskReceiptId } from "../../../skills/owner-proxy/scripts/lib/daily-review-dispatch.ts";
import type {
  PublicationAction,
  PublicationWorkerData,
  PublicationWorkerReply,
} from "./fixtures/daily-publication-worker.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const issue = "FIXTURE-7";
const recipient = "owner@example.test";
const session = "review-publisher";
const day = "2026-11-06";
const entryId = "01KAA000000000000000000001";
const heading = `## Review ${entryId}`;
const markdown = `${heading}\n\nA decision to review.`;
const reviewName = `owner-proxy-review-${day}.md`;
const reviewSlug = `owner-proxy-review-${day}-md`;
const api = `/api/v1/issues/${issue}`;
const documentId = "review-document";
const fixtureTime = Date.parse("2026-11-06T12:01:00Z");

type Interruption =
  | "503 before any write"
  | "write accepted but response lost"
  | "first request in flight"
  | "committed without a receipt"
  | "native refusal";

const operations = {
  "daily review ask": {
    path: `${api}/asks`,
    lookup: `${api}/asks`,
    action: { ask: { key: `daily-review-${day}`, question: "Read the isolated review." } },
    result: { id: "item-1", link: `dispatch://${issue}/ask/item-1` },
  },
  "review document": {
    path: `${api}/artifacts`,
    lookup: `${api}/artifacts/${reviewSlug}`,
    action: { review: { day, markdown } },
    result: {
      document: `dispatch://${issue}/artifact/${reviewSlug}`,
      sections: { section: entryId },
    },
  },
  "daily report": {
    path: `${api}/comments`,
    lookup: `${api}/comments`,
    action: { report: { key: `daily-report-${day}`, body: "The isolated report." } },
    result: { link: `dispatch://${issue}/comment/item-1` },
  },
  "mode hold ask": {
    path: `${api}/asks`,
    lookup: `${api}/asks`,
    action: {
      ask: {
        key: "mode-hold-fixture",
        question: "Resume decide?",
        options: ["Resume decide", "Keep shadow"],
        recoverUnknown: true,
      },
    },
    result: { id: "item-1", link: `dispatch://${issue}/ask/item-1` },
  },
  "mode hold notice": {
    path: `${api}/comments`,
    lookup: `${api}/comments`,
    action: {
      report: {
        key: "mode-hold-fixture",
        body: `Answer the mode hold ask at dispatch://${issue}/ask/hold`,
      },
    },
    result: { link: `dispatch://${issue}/comment/item-1` },
  },
} satisfies Record<
  string,
  { path: string; lookup: string; action: PublicationAction; result: object }
>;
type Operation = keyof typeof operations;

interface Attempt {
  key: string | null;
  body: string;
}

async function fixture(
  operation: Operation,
  interruption: Interruption,
  receiptOverride?: Record<string, unknown>
) {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-publication-"));
  const { path, lookup, action } = operations[operation];
  const attempts: Attempt[] = [];
  const rows: Record<string, unknown>[] = [];
  let pending: Attempt | undefined;
  let hideRead = false;
  let hideCommitted = interruption === "committed without a receipt";
  let inFlightReplays = 0;
  const write = (attempt: Attempt) => {
    const input = JSON.parse(attempt.body);
    const id = operation === "review document" ? documentId : `item-${rows.length + 1}`;
    const row = { ...input, id, issue_key: issue, author: { kind: "session", id: session } };
    rows.push(row);
    return row;
  };
  const unavailable = () => Response.json({ code: "UNAVAILABLE" }, { status: 503 });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET" && url.pathname === lookup) {
        const visible = hideRead || hideCommitted ? [] : rows;
        hideRead = false;
        if (operation !== "review document") {
          return Response.json(
            receiptOverride ? visible.map((row) => ({ ...row, ...receiptOverride })) : visible
          );
        }
        const artifact = visible[0];
        return artifact
          ? Response.json({ id: artifact.id, kind: "doc", created_by: artifact.author })
          : new Response("ARTIFACT_NOT_FOUND: fixture", { status: 404 });
      }
      if (request.method === "GET" && url.pathname === `/api/v1/artifacts/${documentId}/text`) {
        if (!rows[0]) return new Response(null, { status: 404 });
        return Response.json({
          markdown: rows[0].content,
          token: "fixture-document-token",
          blocks: [{ id: "section", type: "heading", from: 0, to: Buffer.byteLength(heading) }],
        });
      }
      if (request.method !== "POST" || url.pathname !== path) {
        return new Response(null, { status: 404 });
      }
      const attempted = { key: request.headers.get("Idempotency-Key"), body: await request.text() };
      attempts.push(attempted);
      if (attempts.length === 1) {
        if (interruption === "503 before any write") return unavailable();
        if (interruption === "native refusal") {
          return Response.json({ code: "FORBIDDEN" }, { status: 403 });
        }
        if (interruption === "committed without a receipt") {
          write(attempted);
          return Response.json({ code: "KEY_COMMITTED_NO_RECEIPT" }, { status: 409 });
        }
        if (interruption === "write accepted but response lost") {
          write(attempted);
          hideRead = receiptOverride === undefined;
          return unavailable();
        }
        pending = attempted;
        // The source holds the first write even after the CLI loses its reply.
        return new Response(new ReadableStream({ start: (stream) => stream.enqueue(" ") }), {
          headers: { "x-fixture-in-flight": "1" },
        });
      }
      if (pending && attempted.key && attempted.key === pending.key) {
        inFlightReplays++;
        return Response.json({ code: "KEY_IN_FLIGHT" }, { status: 409 });
      }
      if (attempted.key && attempted.key === attempts[0]?.key && rows[0]) {
        return Response.json(rows[0], {
          status: 201,
          headers: { "x-fixture-replayed": "1" },
        });
      }
      return Response.json(write(attempted), { status: 201 });
    },
  });
  const environment = attestDispatchFixture(directory, server.url.origin);
  return {
    attempts,
    rows,
    get inFlightReplays() {
      return inFlightReplays;
    },
    revealCommitted() {
      hideCommitted = false;
    },
    finishPending() {
      if (!pending) throw new Error("Fixture first write is not pending");
      write(pending);
      pending = undefined;
    },
    async publish(publisher = session, exhaustBudget = false, at = fixtureTime) {
      const child = new Worker(new URL("./fixtures/daily-publication-worker.ts", import.meta.url), {
        env: {
          ...process.env,
          ...environment,
          XDG_STATE_HOME: directory,
          OMP_SESSION_ID: publisher,
        },
        workerData: { issue, recipient, action, exhaustBudget, at } satisfies PublicationWorkerData,
      });
      const reply = Promise.withResolvers<PublicationWorkerReply>();
      child.once("message", reply.resolve);
      child.once("error", reply.reject);
      child.once("exit", (code) =>
        reply.reject(new Error(`Publisher worker exited ${code} before replying`))
      );
      child.unref();
      try {
        return await reply.promise;
      } finally {
        await child.terminate();
      }
    },
    async close() {
      await server.stop(true);
      await rm(directory, { recursive: true, force: true });
    },
  };
}

const interruptions = [
  "503 before any write",
  "write accepted but response lost",
  "first request in flight",
] as const satisfies readonly Interruption[];
const cases = (Object.keys(operations) as Operation[]).flatMap((operation) =>
  interruptions.map((interruption) => [operation, interruption] as const)
);

test.concurrent.each(cases)(
  "%s recovers exactly one write after %s",
  async (operation, interruption) => {
    const f = await fixture(operation, interruption);
    try {
      expect(await f.publish()).toMatchObject({ error: expect.any(String) });
      if (interruption === "first request in flight") {
        expect(await f.publish()).toMatchObject({ error: expect.any(String) });
        expect(await f.publish()).toMatchObject({ error: expect.any(String) });
        expect(f.inFlightReplays).toBe(2);
        expect(f.rows).toHaveLength(0);
        f.finishPending();
      }
      expect(await f.publish()).toEqual(operations[operation].result);
      expect(f.rows).toHaveLength(1);
      const first = f.attempts[0];
      expect(first?.key).toBeTruthy();
      expect(f.attempts).toEqual(Array(f.attempts.length).fill(first));
      if (operation === "review document") {
        expect(JSON.parse(first?.body ?? "{}")).toEqual({ name: reviewName, content: markdown });
      }
      const expectedAttempts = {
        "503 before any write": 2,
        "write accepted but response lost": 1,
        "first request in flight": 3,
      };
      expect(f.attempts).toHaveLength(expectedAttempts[interruption]);
    } finally {
      await f.close();
    }
  }
);

test.concurrent.each([
  ["daily review ask", "missing author", { author: undefined }],
  ["mode hold ask", "missing ID", { id: undefined }],
  ["mode hold notice", "missing author", { author: undefined }],
  ["mode hold ask", "wrong recipient", { asked_of: "someone-else@example.test" }],
  ["mode hold notice", "wrong issue", { issue_key: "OTHER-7" }],
  ["daily report", "wrong writer", { author: { kind: "session", id: "other-session" } }],
] as const)(
  "%s does not resend when readback has a %s",
  async (operation, _fault, receiptOverride) => {
    const f = await fixture(operation, "write accepted but response lost", receiptOverride);
    try {
      expect(await f.publish()).toMatchObject({ error: expect.any(String) });
      expect(f.rows).toHaveLength(1);
      const retry = await f.publish("replacement-publisher");
      expect(f.attempts).toHaveLength(1);
      expect(retry).toMatchObject({ error: expect.any(String) });
    } finally {
      await f.close();
    }
  }
);

test.concurrent("a pending Inbox ask requires its exact issue, ID, recipient and writer", () => {
  const key = `daily-review-${day}`;
  const path = "/api/v1/asks/expected-ask";
  const row = {
    id: "expected-ask",
    issue_key: issue,
    author: { kind: "session", id: session },
    asked_of: recipient,
    question: `Please review.\n\n<!-- owner-proxy:${key} -->`,
  };
  const read = (...rows: unknown[]) =>
    readDailyAskReceiptId(rows, key, recipient, new Set([session]), path, {
      id: row.id,
      issue,
    });

  expect(read(row)).toBe(row.id);
  expect(
    read({ ...row, question: `An ordinary request mentions <!-- owner-proxy:${key} -->` })
  ).toBeUndefined();
  for (const fault of [
    { author: undefined },
    { author: { kind: "session", id: "different-session" } },
    { id: "different-ask" },
    { issue_key: "OTHER-7" },
    { issue_key: undefined },
    { artifact_id: "different-scope" },
    { asked_of: "someone-else@example.test" },
    { question: undefined },
  ]) {
    expect(() => read({ ...row, ...fault })).toThrow("incomplete publication receipt");
    expect(read({ ...row, ...fault }, row)).toBe(row.id);
  }
});

test.concurrent("a verified review ask receipt wins over an incomplete matching row", async () => {
  const operation = "daily review ask";
  const f = await fixture(operation, "write accepted but response lost");
  try {
    expect(await f.publish()).toMatchObject({ error: expect.any(String) });
    expect(f.rows).toHaveLength(1);
    f.rows.unshift(
      { ...f.rows[0], id: "incomplete", author: undefined },
      { ...f.rows[0], id: "wrong-writer", author: { kind: "session", id: "other-session" } }
    );
    expect(await f.publish("replacement-publisher")).toEqual(operations[operation].result);
    expect(f.attempts).toHaveLength(1);
  } finally {
    await f.close();
  }
});

test.concurrent.each(Object.keys(operations) as Operation[])(
  "%s reads back a committed write with no receipt without sending another POST",
  async (operation) => {
    const f = await fixture(operation, "committed without a receipt");
    try {
      expect(await f.publish()).toMatchObject({ error: expect.any(String) });
      expect(f.rows).toHaveLength(1);
      const pending = await f.publish("replacement-publisher");
      expect(f.attempts).toHaveLength(1);
      expect(pending).toMatchObject({ error: expect.any(String) });
      f.revealCommitted();
      expect(await f.publish("replacement-publisher")).toEqual(operations[operation].result);
      expect(f.attempts).toHaveLength(1);
    } finally {
      await f.close();
    }
  }
);

test.concurrent.each(Object.keys(operations) as Operation[])(
  "%s keeps a typed native refusal terminal across publishers",
  async (operation) => {
    const f = await fixture(operation, "native refusal");
    try {
      const first = await f.publish();
      const restarted = await f.publish("replacement-publisher", false, fixtureTime + 300_000);
      expect(f.attempts).toHaveLength(1);
      expect(f.attempts[0]?.key).toBeTruthy();
      expect(f.rows).toHaveLength(0);
      expect(first).toEqual({ error: expect.stringContaining("FORBIDDEN") });
      expect(restarted).toEqual(first);
    } finally {
      await f.close();
    }
  }
);

test.concurrent("a daily review ask is delivered while the R13 notice budget is exhausted", async () => {
  const f = await fixture("daily review ask", "503 before any write");
  try {
    expect(await f.publish(session, true)).toMatchObject({ error: expect.any(String) });
    expect(f.attempts).toHaveLength(1);
    const result = await f.publish("replacement-publisher", true, fixtureTime + 300_000);
    expect(result).toEqual(operations["daily review ask"].result);
    expect(f.attempts).toHaveLength(2);
    expect(f.attempts[1]).toEqual(f.attempts[0]);
    expect(f.rows).toHaveLength(1);
  } finally {
    await f.close();
  }
});
