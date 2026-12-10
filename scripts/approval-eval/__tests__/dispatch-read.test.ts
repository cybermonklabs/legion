import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type CommentReply,
  DispatchRefusedError,
  DispatchStoredFileError,
  dispatchRepliesOf,
  readJson,
  resetRetryWaitUnitForTests,
  setRetryWaitUnitForTests,
} from "../dispatch-read";

/**
 * `dispatchRepliesOf`, which the one-claim-run rule (`claimRunOf` in `reserve.ts`) reads its
 * replies from, against a fake Dispatch that serves `GET /api/v1/comments/<id>` in the shape the
 * real route answers: `{comment, replies}`, the replies oldest first. And `readJson` against the
 * same fake's document versions: two that store a file, which Dispatch answers as the file's bytes
 * with `Content-Disposition: attachment` whatever they hold, and one that is an empty document.
 */

const TOKEN = "fake-bearer";
const CLAIM = "3f1c2a4b-5d6e-4f70-8a9b-0c1d2e3f4a5b";
const QUIET = "9e8d7c6b-5a4f-4e3d-8c2b-1a0f9e8d7c6b";

const REPLIES: CommentReply[] = [
  {
    id: "a1b2c3d4-0000-4000-8000-000000000001",
    body: "approval-eval claim run starts",
    created_at: "2026-11-20T10:00:00.000001Z",
    edited_at: null,
  },
  {
    id: "a1b2c3d4-0000-4000-8000-000000000002",
    body: "approval-eval claim run starts, again",
    created_at: "2026-11-20T10:00:05Z",
    edited_at: "2026-11-20T10:01:00Z",
  },
];

/** The document versions the fake answers as a stored file's bytes: a JSON file shaped like a
 *  version's answer, and bytes that are no JSON, its header in capitals with no space. */
const STORED_FILES: Record<string, { body: string; type: string; disposition: string }> = {
  "/api/v1/artifacts/json-file/versions/1": {
    body: JSON.stringify({ markdown: "A stored file's bytes, shaped as a version.", number: 1 }),
    type: "application/json",
    disposition: 'attachment; filename="plan.json"',
  },
  "/api/v1/artifacts/byte-file/versions/1": {
    body: "\u0089PNG\r\n\u001a\n",
    type: "image/png",
    disposition: "ATTACHMENT;filename=plan.png",
  },
};

const seen: { path: string; authorization: string | null }[] = [];

let server: { stop(closeActiveConnections?: boolean): void | Promise<void> } | undefined;
let directory: string | undefined;
const before = {
  url: process.env.DISPATCH_URL,
  tokenFile: process.env.DISPATCH_TOKEN_FILE,
};

beforeAll(async () => {
  const started = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      seen.push({ path: url.pathname, authorization: request.headers.get("authorization") });
      if (request.headers.get("authorization") !== `Bearer ${TOKEN}`) {
        return new Response("no bearer", { status: 401 });
      }
      if (url.pathname === `/api/v1/comments/${CLAIM}`) {
        return Response.json({ comment: { id: CLAIM, body: "the claim" }, replies: REPLIES });
      }
      if (url.pathname === `/api/v1/comments/${QUIET}`) {
        return Response.json({ comment: { id: QUIET, body: "no reply yet" }, replies: [] });
      }
      const file = STORED_FILES[url.pathname];
      if (file !== undefined) {
        return new Response(file.body, {
          headers: { "content-type": file.type, "content-disposition": file.disposition },
        });
      }
      if (url.pathname === "/api/v1/artifacts/empty/versions/1") {
        return Response.json({ markdown: "", number: 1 });
      }
      return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
    },
  });
  server = started;
  directory = await mkdtemp(join(tmpdir(), "approval-eval-dispatch-read-"));
  const tokenFile = join(directory, "token");
  await writeFile(tokenFile, `${TOKEN}\n`);
  process.env.DISPATCH_URL = `http://127.0.0.1:${started.port}`;
  process.env.DISPATCH_TOKEN_FILE = tokenFile;
});

afterAll(async () => {
  await server?.stop(true);
  if (before.url === undefined) delete process.env.DISPATCH_URL;
  else process.env.DISPATCH_URL = before.url;
  if (before.tokenFile === undefined) delete process.env.DISPATCH_TOKEN_FILE;
  else process.env.DISPATCH_TOKEN_FILE = before.tokenFile;
  if (directory !== undefined) await rm(directory, { recursive: true, force: true });
});

describe("dispatchRepliesOf", () => {
  test("reads the comment's thread with the bearer and hands back its replies in order", async () => {
    seen.length = 0;
    expect(await dispatchRepliesOf(CLAIM)).toEqual(REPLIES);
    expect(seen).toEqual([{ path: `/api/v1/comments/${CLAIM}`, authorization: `Bearer ${TOKEN}` }]);
  });

  test("a thread with no reply yet is an empty list", async () => {
    expect(await dispatchRepliesOf(QUIET)).toEqual([]);
  });

  test("an id is sent as one path segment, never as a route of its own", async () => {
    seen.length = 0;
    await expect(dispatchRepliesOf(`${CLAIM}/../../issues`)).rejects.toThrow(DispatchRefusedError);
    expect(seen.map((one) => one.path)).toEqual([
      `/api/v1/comments/${encodeURIComponent(`${CLAIM}/../../issues`)}`,
    ]);
  });

  test("a comment Dispatch does not hold is refused at once, not read as no reply", async () => {
    seen.length = 0;
    const refused = dispatchRepliesOf("00000000-0000-4000-8000-000000000000");
    await expect(refused).rejects.toThrow(DispatchRefusedError);
    await expect(refused).rejects.toMatchObject({ status: 404 });
    expect(seen).toHaveLength(1);
  });
});

describe("readJson", () => {
  // Without the refusal, the bytes that are no JSON would be tried again: each wait is a
  // millisecond here, so that read ends as DispatchUnreachableError at once.
  beforeAll(() => setRetryWaitUnitForTests(1));
  afterAll(() => resetRetryWaitUnitForTests());

  test.each([
    ["JSON shaped like a document version", "json-file"],
    ["bytes that are no JSON", "byte-file"],
  ])("a 2xx attachment, %s, is a stored file refused at once and never decoded", async (_, id) => {
    seen.length = 0;
    const path = `/api/v1/artifacts/${id}/versions/1`;
    const refused = readJson(path);
    await expect(refused).rejects.toThrow(DispatchStoredFileError);
    await expect(refused).rejects.toThrow(
      `GET ${path}: 200 a stored file's bytes (Content-Disposition: attachment), not JSON`
    );
    expect(seen.map((one) => one.path)).toEqual([path]);
  });

  test("a version answered with no attachment is read as its JSON, an empty one too", async () => {
    seen.length = 0;
    expect(await readJson<unknown>("/api/v1/artifacts/empty/versions/1")).toEqual({
      markdown: "",
      number: 1,
    });
    expect(seen).toHaveLength(1);
  });
});
