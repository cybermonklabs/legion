// The served rows' Dispatch proxy passes bytes unchanged both ways: a stand-in Dispatch records
// each request it gets, and each exchange made directly and through the proxy must reach it with
// the same method, path, query, headers and body, and give the caller the same status, headers and
// body, for a JSON body, a streamed answer and an error answer. The streamed answer's first chunk
// must come through before the stand-in has sent the rest. Then the proxy's rules: a refusal in
// Dispatch's error shape, a drop, a hold released both ways, and a hold across a kill of the
// server it holds.
import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { until } from "@legion/test-fixtures/wait";
import { DispatchProxy } from "./served-rows-dispatch-proxy";

interface Received {
  method: string;
  path: string;
  headers: Record<string, string>;
  body: string;
}

const received: Received[] = [];
let streamGate = Promise.withResolvers<void>();
const directory = mkdtempSync(join(tmpdir(), "dispatch-proxy-"));
// Headers a hop sets for itself, which the comparison leaves out.
const HOP = ["host", "connection", "content-length", "transfer-encoding", "keep-alive", "date"];

const dispatch = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  idleTimeout: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const headers: Record<string, string> = {};
    request.headers.forEach((value, name) => {
      if (!HOP.includes(name)) headers[name] = value;
    });
    received.push({
      method: request.method,
      path: url.pathname + url.search,
      headers,
      body: Buffer.from(await request.arrayBuffer()).toString("base64"),
    });
    if (url.pathname === "/api/v2/messages/m1/deliveries/1/held-reports")
      return Response.json(
        { held_reason: "record_unsaved", answered: false, echo: headers["x-row"] ?? null },
        { status: 201, headers: { "x-dispatch": "kept" } }
      );
    if (url.pathname === "/api/v1/stream") {
      const gate = streamGate.promise;
      return new Response(
        new ReadableStream<Uint8Array>({
          async start(controller) {
            controller.enqueue(new TextEncoder().encode("event: first\ndata: {}\n\n"));
            await gate;
            for (let i = 0; i < 4; i++) controller.enqueue(new Uint8Array([0, 255, i, 10]));
            controller.close();
          },
        }),
        { headers: { "content-type": "text/event-stream" } }
      );
    }
    return Response.json(
      { code: "MESSAGE_NOT_FOUND", error: "no message m2" },
      { status: 404, headers: { "x-dispatch": "refused" } }
    );
  },
});
const upstream = `http://127.0.0.1:${dispatch.port}`;
const proxy = new DispatchProxy(upstream, join(directory, "dispatch.jsonl"), () => ({ tree: [] }));

beforeAll(async () => {
  await proxy.start();
});

afterAll(() => {
  proxy.stop();
  dispatch.stop(true);
  rmSync(directory, { recursive: true, force: true });
});

interface Answer {
  status: number;
  headers: Record<string, string>;
  body: string;
}

async function exchange(base: string, path: string, init: RequestInit): Promise<Answer> {
  const answer = await fetch(`${base}${path}`, init);
  const headers: Record<string, string> = {};
  answer.headers.forEach((value, name) => {
    if (!HOP.includes(name)) headers[name] = value;
  });
  return {
    status: answer.status,
    headers,
    body: Buffer.from(await answer.arrayBuffer()).toString("base64"),
  };
}

/** The same exchange directly and through the proxy: what Dispatch received of each, and what
 *  each caller got. */
async function both(path: string, init: RequestInit) {
  const before = received.length;
  const direct = await exchange(upstream, path, init);
  const proxied = await exchange(proxy.url, path, init);
  const [directReceived, proxiedReceived] = received.slice(before);
  return { direct, proxied, directReceived, proxiedReceived };
}

test("a JSON body and its answer pass through the proxy byte for byte", async () => {
  const body = JSON.stringify({ held_reason: "record_unsaved", words: "naïve – ✓", n: 1 });
  const seen = await both("/api/v2/messages/m1/deliveries/1/held-reports?session=s1", {
    method: "POST",
    headers: { "content-type": "application/json", authorization: "Bearer t", "x-row": "r1" },
    body,
  });
  expect(seen.proxiedReceived).toEqual(seen.directReceived);
  expect(Buffer.from(seen.proxiedReceived?.body ?? "", "base64").toString("utf8")).toBe(body);
  expect(seen.proxied).toEqual(seen.direct);
  expect(seen.proxied.status).toBe(201);
  const record = proxy.exchanges.at(-1);
  expect(record?.path).toBe("/api/v2/messages/m1/deliveries/1/held-reports");
  expect(record?.body).toBe(body);
  // The test process sent it, and no session's process.
  expect(record?.caller).toMatchObject({ role: "other", pid: process.pid });
});

test("an error answer passes through the proxy byte for byte, with its code recorded", async () => {
  const seen = await both("/api/v1/messages/m2/reply", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: "{}",
  });
  expect(seen.proxiedReceived).toEqual(seen.directReceived);
  expect(seen.proxied).toEqual(seen.direct);
  expect(seen.proxied.status).toBe(404);
  expect(proxy.exchanges.at(-1)).toMatchObject({ status: 404, code: "MESSAGE_NOT_FOUND" });
});

test("a streamed answer passes through the proxy byte for byte, its first chunk at once", async () => {
  const direct = fetch(`${upstream}/api/v1/stream`);
  streamGate.resolve();
  const directAnswer = await direct;
  const directBody = Buffer.from(await directAnswer.arrayBuffer());
  streamGate = Promise.withResolvers<void>();
  const proxied = await fetch(`${proxy.url}/api/v1/stream`);
  const reader = proxied.body?.getReader();
  const first = await reader?.read();
  expect(new TextDecoder().decode(first?.value)).toBe("event: first\ndata: {}\n\n");
  streamGate.resolve();
  const chunks = [Buffer.from(first?.value ?? new Uint8Array())];
  for (;;) {
    const next = await reader?.read();
    if (!next || next.done) break;
    chunks.push(Buffer.from(next.value));
  }
  expect(Buffer.concat(chunks).equals(directBody)).toBe(true);
  expect(proxied.headers.get("content-type")).toBe(directAnswer.headers.get("content-type"));
});

test("a refusal rule answers in Dispatch's error shape and nothing reaches Dispatch", async () => {
  const rule = proxy.rule({ method: "POST", path: /held-reports$/ }, { kind: "refuse" });
  const before = received.length;
  const answer = await fetch(`${proxy.url}/api/v2/agents/s1/held-reports`, {
    method: "POST",
    body: "{}",
  });
  rule.end();
  expect(answer.status).toBe(503);
  expect(await answer.json()).toMatchObject({ code: "DATABASE_UNAVAILABLE" });
  expect(received.length).toBe(before);
  expect(rule.matched).toHaveLength(1);
});

test("a drop rule closes the connection unanswered", async () => {
  const rule = proxy.rule({ path: /held-reports$/ }, { kind: "drop" });
  const before = received.length;
  const failed = await fetch(`${proxy.url}/api/v2/agents/s1/held-reports`, {
    method: "POST",
    body: "{}",
  }).then(
    () => false,
    () => true
  );
  rule.end();
  expect(failed).toBe(true);
  expect(received.length).toBe(before);
});

test("a request hold reaches Dispatch only once released forward, and never when dropped", async () => {
  const rule = proxy.rule({ path: /held-reports$/ }, { kind: "hold", at: "request" });
  const before = received.length;
  const forwarded = fetch(`${proxy.url}/api/v2/messages/m1/deliveries/1/held-reports`, {
    method: "POST",
    body: '{"held_reason":"record_unsaved"}',
  });
  await rule.whenHeld();
  expect(received.length).toBe(before);
  rule.release("forward");
  expect((await forwarded).status).toBe(201);
  expect(received.length).toBe(before + 1);
  const dropped = fetch(`${proxy.url}/api/v2/messages/m1/deliveries/1/held-reports`, {
    method: "POST",
    body: "{}",
  }).then(
    () => false,
    () => true
  );
  await rule.whenHeld();
  rule.release("drop");
  expect(await dropped).toBe(true);
  expect(received.length).toBe(before + 1);
  rule.end();
});

test("a response hold lets Dispatch take the request and keeps the answer until released", async () => {
  const rule = proxy.rule({ path: /held-reports$/ }, { kind: "hold", at: "response" });
  const before = received.length;
  const dropped = fetch(`${proxy.url}/api/v2/messages/m1/deliveries/1/held-reports`, {
    method: "POST",
    body: "{}",
  }).then(
    () => false,
    () => true
  );
  await rule.whenHeld();
  expect(received.length).toBe(before + 1);
  rule.release("drop");
  expect(await dropped).toBe(true);
  rule.end();
});

/** Sends `path` a POST from a process of its own, which ends once its request is written. The
 *  proxy serves on this thread, which the send blocks, so the proxy reads the request only after
 *  its sender has ended, as it can read a request a killed server wrote just before its kill. */
function sendAndEnd(path: string): void {
  const port = new URL(proxy.url).port;
  const request = `POST ${path} HTTP/1.1\\r\\nHost: 127.0.0.1\\r\\nContent-Length: 2\\r\\n\\r\\n{}`;
  const sent = Bun.spawnSync([
    process.execPath,
    "-e",
    `const s = require("node:net").connect(${port}, "127.0.0.1", () => s.end("${request}", () => process.exit(0)));`,
  ]);
  if (sent.exitCode !== 0) throw new Error(`the sender failed: ${sent.stderr.toString()}`);
}

test("a hold across a kill drops a request its killed server wrote that the proxy reads after the hold ended", async () => {
  const path = "/api/v2/messages/m9/deliveries/1/write-receipts";
  const held = proxy.holdForKill({ method: "POST", path: /write-receipts$/, caller: "plugin" });
  const before = received.length;
  sendAndEnd(path);
  held.drop();
  const exchange = await until("the proxy's exchange of the killed server's request", () =>
    proxy.exchanges.find((each) => each.path === path)
  );
  held.end();
  expect(exchange.caller.role).toBe("unknown");
  expect(exchange.outcome).toBe("dropped");
  expect(received.length).toBe(before);
});

test("a hold across a kill passes a live sender's request it does not hold, as a restarted server's", async () => {
  const held = proxy.holdForKill({ method: "POST", path: /write-receipts$/, caller: "plugin" });
  held.drop();
  const before = received.length;
  const answer = await fetch(`${proxy.url}/api/v2/messages/m10/deliveries/1/write-receipts`, {
    method: "POST",
    body: "{}",
  });
  held.end();
  expect(answer.status).toBe(404);
  expect(received.length).toBe(before + 1);
});
