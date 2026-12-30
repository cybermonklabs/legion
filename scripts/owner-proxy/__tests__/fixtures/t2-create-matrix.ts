import { expect } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { sendFailure } from "../../../../skills/owner-proxy/scripts/lib/failure-delivery.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  runWake,
  type WakeRuntime,
} from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";
import { DispatchDocuments } from "./dispatch-documents.ts";

export type MatrixFault = "503" | "malformed" | "lost response" | "at deadline";
export type MatrixCreate = "failure comment" | "project ledger document";

const at = "2026-12-30T09:00:00.000Z";
const day = "2026-12-30";
const dayName = "owner-proxy-record-2026-12-30.md";
const daySlug = "owner-proxy-record-2026-12-30-md";
const reportPath = "/api/v1/issues/PROBE-1/comments";
const artifactPath = "/api/v1/projects/PROBE/artifacts";
const owner = "3c55c086-ef39-4d7c-921e-d2aec6d4fe04";
const replacement = "8f92c95b-4a68-4054-b00d-f539928ffc0d";

const fakeDispatch = `#!${process.execPath}
const [command, ...args] = Bun.argv.slice(2);
const flag = (name) => args[args.indexOf(name) + 1];
const option = (name) => args.includes(name) ? flag(name) : undefined;
let path = option("--path");
let method = option("--method") ?? "GET";
let body;
if (command === "api" && method === "POST") body = JSON.parse(await Bun.stdin.text());
if (command === "comment") {
  path = ${JSON.stringify(reportPath)};
  method = "POST";
  body = { body: await Bun.stdin.text() };
}
if (command === "artifact") {
  path = ${JSON.stringify(artifactPath)};
  method = "POST";
  body = { name: flag("--name"), content: flag("--content") };
}
if (command === "doc-edit") {
  path = "/fixture/document-edit";
  method = "PUT";
  body = { ops: JSON.parse(await Bun.stdin.text()), match: JSON.parse(flag("--precondition-json")) };
}
if (!path) process.exit(88);
const key = option("--idempotency-key");
const headers = new Headers();
if (key) headers.set("Idempotency-Key", key);
if (body) headers.set("Content-Type", "application/json");
if (args.includes("--keyed-outcome")) headers.set("X-Fixture-Keyed-Outcome", "true");
const response = await fetch(process.env.DISPATCH_URL + path, {
  method, headers, body: body ? JSON.stringify(body) : undefined,
});
const text = await response.text();
if (response.status >= 400) {
  console.error("dispatch: status: " + response.status);
  console.log(text);
  process.exit(1);
}
console.log(text);
`;

export async function assertCreateFault(operation: MatrixCreate, fault: MatrixFault) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-create-matrix-"));
  const docs = new DispatchDocuments();
  const posts: { key: string; body: unknown }[] = [];
  const commits: { id: string; body: unknown }[] = [];
  const attempts = new Map<string, (typeof commits)[number]>();
  const lateRequests: string[] = [];
  let elapsed = 0;
  let visible = false;
  const target = operation === "failure comment" ? reportPath : artifactPath;
  const response = (body: unknown, status = 200) => Response.json(body, { status });
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      if (elapsed >= 240_000) lateRequests.push(`${request.method} ${pathname}`);
      if (request.method === "POST" && pathname === target) {
        const key = request.headers.get("Idempotency-Key") ?? "";
        const body = await request.json();
        posts.push({ key, body });
        if (posts.length === 1 && fault === "503") {
          return new Response("UNAVAILABLE: fixture rejected the first POST", { status: 503 });
        }
        const existing = key ? attempts.get(key) : undefined;
        const receipt = existing ?? { id: `receipt-${posts.length}`, body };
        if (!existing) {
          commits.push(receipt);
          if (key) attempts.set(key, receipt);
          if (operation === "project ledger document" && commits.length === 1) {
            const doc = body as { name: string; content: string };
            docs.put("PROBE", doc.name, doc.content);
          }
        }
        if (posts.length === 1 && fault === "at deadline") elapsed = 240_000;
        if (posts.length === 1 && fault === "lost response") {
          return new Response("Connection lost after commit", { status: 503 });
        }
        if (posts.length === 1 && fault === "malformed") return response({ id: null }, 201);
        visible = true;
        return request.headers.has("X-Fixture-Keyed-Outcome")
          ? response({ status: existing ? "replayed" : "created", receipt: { id: receipt.id } })
          : response({ id: receipt.id }, 201);
      }
      if (request.method === "GET" && pathname === reportPath) {
        return response(
          visible ? [null, ...commits.map(({ id, body }) => ({ id, ...(body as object) }))] : []
        );
      }
      if (request.method === "GET" && pathname === artifactPath && search === "?unlinked=true") {
        return response(visible ? [null, { kind: "doc", name: dayName }] : []);
      }
      if (request.method === "GET" && pathname === `${artifactPath}/${daySlug}` && !visible) {
        return new Response(`ARTIFACT_NOT_FOUND: document ${daySlug} not found by slug`, {
          status: 404,
        });
      }
      if (request.method === "PUT" && pathname === "/fixture/document-edit") {
        const { ops, match } = (await request.json()) as {
          ops: { after: string; markdown: string }[];
          match: { document: string };
        };
        const patch = ops[0];
        if (!patch) return response({}, 422);
        const edit = await docs.docEdit({
          project: "PROBE",
          slug: daySlug,
          token: match.document,
          ...patch,
        });
        return edit.ok ? response({ ok: true }) : new Response(edit.text, { status: 409 });
      }
      const read = docs.answer(`${pathname}${search}`);
      return read ? response(read.body, read.status) : response({ path: pathname }, 404);
    },
  });
  const env = {
    ...attestDispatchFixture(directory, server.url.origin),
    PATH: `${directory}:${process.env.PATH}`,
    XDG_STATE_HOME: directory,
    OMP_SESSION_ID: owner,
  };
  const previous = Object.fromEntries(Object.keys(env).map((key) => [key, process.env[key]]));
  const entry = newEntry({ kind: "proxy", type: "wake", session: owner, actor: owner, at });
  const ledger = openLedger("dispatch://PROBE");
  const comment = {
    channel: "comment" as const,
    issue: "dispatch://PROBE-1",
    key: "matrix:report:source",
    body: "Owner proxy found an unreadable source for item PROBE-1.",
  };
  const operationUnderTest = () =>
    operation === "failure comment" ? sendFailure(comment) : ledger.append(entry);
  const wake = () => {
    const runtime: WakeRuntime = {
      ...{ deadlineMs: 240_000, monotonicNow: () => elapsed },
      now: new Date(at),
      records: [{ kind: "proxy", type: "start", id: "start", at }],
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 0, items: [] }),
          full: async () => ({ ok: true, count: 0, items: [] }),
        },
      ],
      append: async (fields) => ({ ...fields, id: "wake", at }),
      alwaysAsk: [],
      report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
      beforeWork: async () => {
        await operationUnderTest();
      },
    };
    return runWake(runtime);
  };
  try {
    Object.assign(process.env, env);
    await writeFile(join(directory, "dispatch"), fakeDispatch, { mode: 0o700 });
    const firstWake = await wake().catch((error: unknown) => error);
    expect(posts).toHaveLength(1);
    if (fault === "at deadline") {
      expect(firstWake).toMatchObject({ deadline_exceeded: true, work: [] });
      expect(lateRequests).toEqual([]);
    }
    elapsed = 0;
    process.env.OMP_SESSION_ID = replacement;
    expect(await wake()).toMatchObject({ wake: "wake" });
    const hasLedgerReceipt = operation === "project ledger document" && fault === "at deadline";
    expect(posts).toHaveLength(hasLedgerReceipt ? 1 : 2);
    expect(posts[0]?.key).toBeTruthy();
    if (!hasLedgerReceipt) expect(posts[0]).toEqual(posts[1]);
    expect(commits).toHaveLength(1);
    if (operation === "project ledger document")
      expect(await ledger.readDays(day, day)).toEqual([entry]);
  } finally {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    server.stop(true);
    await rm(directory, { recursive: true, force: true });
  }
}
