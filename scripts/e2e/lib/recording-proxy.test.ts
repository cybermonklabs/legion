import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { messageAsEvents, startProxy } from "./recording-proxy";

type Seen = { path: string; key: string | null; auth: string | null; body: string };
type Entry = Record<string, unknown> & { request_headers: Record<string, string> };

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
});

/** A stand-in provider that records what reached it and answers a fixed Messages response, as a
 * stream when the request asks for one. */
function upstream(seen: Seen[], streamEnd?: Promise<void>) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body = await request.text();
      seen.push({
        path: url.pathname + url.search,
        key: request.headers.get("x-api-key"),
        auth: request.headers.get("authorization"),
        body,
      });
      const message = {
        id: "msg_1",
        type: "message",
        role: "assistant",
        content: [{ type: "text", text: "pong" }],
        usage: { input_tokens: 3, output_tokens: 1 },
      };
      if (JSON.parse(body || "{}").stream === true) {
        const events = messageAsEvents(message);
        const stream = streamEnd
          ? new ReadableStream<Uint8Array>({
              async start(controller) {
                controller.enqueue(new TextEncoder().encode(events));
                await streamEnd;
                controller.close();
              },
            })
          : events;
        return new Response(stream, {
          headers: { "content-type": "text/event-stream" },
        });
      }
      return Response.json(message);
    },
  });
  cleanups.push(() => server.stop(true));
  return server;
}

/** A proxy in front of the stand-in provider, its record and hold files in a scratch directory;
 * `recorded` resolves with the first entry the proxy appends, and `holding` once a request waits on
 * its hold file. */
function rig(seen: Seen[], options: { apiKeyAsBearer?: boolean; streamEnd?: Promise<void> } = {}) {
  const dir = mkdtempSync(join(tmpdir(), "recording-proxy-test."));
  const { streamEnd, ...proxyOptions } = options;
  const provider = upstream(seen, streamEnd);
  let entered: (entry: Entry) => void = () => {};
  let waiting: (label: string) => void = () => {};
  const recorded = new Promise<Entry>((resolve) => {
    entered = resolve;
  });
  const holding = new Promise<string>((resolve) => {
    waiting = resolve;
  });
  const proxy = startProxy({
    port: 0,
    upstream: `http://127.0.0.1:${provider.port}`,
    record: join(dir, "record.jsonl"),
    holdDir: dir,
    standInDir: dir,
    ...proxyOptions,
    onRecord: (entry) => entered(entry as Entry),
    onHold: (label) => waiting(label),
  });
  cleanups.push(() => {
    proxy.stop(true);
    rmSync(dir, { recursive: true, force: true });
  });
  return { dir, base: `http://127.0.0.1:${proxy.port}`, recorded, holding };
}

const post = (url: string, body: unknown) =>
  fetch(url, {
    method: "POST",
    headers: { "content-type": "application/json", "x-api-key": "sk-secret-value" },
    body: JSON.stringify(body),
  });

describe("recording proxy", () => {
  test("forwards the request under its label's path and records both bodies with the key redacted", async () => {
    const seen: Seen[] = [];
    const { base, recorded } = rig(seen);
    const answer = await post(`${base}/tag/daemon/v1/messages?beta=true`, {
      model: "m",
      messages: [],
    });
    expect(await answer.json()).toMatchObject({ content: [{ text: "pong" }] });
    expect(seen).toEqual([
      {
        path: "/v1/messages?beta=true",
        key: "sk-secret-value",
        auth: null,
        body: '{"model":"m","messages":[]}',
      },
    ]);
    const entry = await recorded;
    expect(entry).toMatchObject({
      label: "daemon",
      path: "/v1/messages",
      query: "?beta=true",
      mode: "forwarded",
      status: 200,
      request_body: { model: "m", messages: [] },
      response_body: { content: [{ type: "text", text: "pong" }] },
    });
    expect(entry.request_headers["x-api-key"]).toBe("<redacted>");
    expect(JSON.stringify(entry)).not.toContain("sk-secret-value");
  });

  test("keeps a streamed answer as the text it streamed, and the client gets the same stream", async () => {
    const seen: Seen[] = [];
    const { base, recorded } = rig(seen);
    const answer = await post(`${base}/tag/agent/v1/messages`, { stream: true });
    const streamed = await answer.text();
    expect(streamed).toContain('"text":"pong"');
    expect((await recorded).response_body).toBe(streamed);
  });

  test("marks a streamed exchange as started before the response ends and its record is written", async () => {
    const { promise: streamEnd, resolve: finish } = Promise.withResolvers<void>();
    const { dir, base, recorded } = rig([], { streamEnd });
    const answer = await post(`${base}/tag/agent/v1/messages`, { stream: true });
    try {
      expect(readFileSync(join(dir, "record.jsonl.agent.started"), "utf8")).toBe("1\n");
      expect(() => readFileSync(join(dir, "record.jsonl"))).toThrow("ENOENT");
    } finally {
      finish();
    }
    expect(await answer.text()).toContain('"text":"pong"');
    expect(await recorded).toMatchObject({ label: "agent", ordinal: 1 });
  });

  test("answers from the label's stand-in file without reaching the provider", async () => {
    const seen: Seen[] = [];
    const { dir, base, recorded } = rig(seen);
    writeFileSync(
      join(dir, "loop.json"),
      JSON.stringify({
        type: "message",
        content: [{ type: "text", text: "not json" }],
        stop_reason: "end_turn",
        usage: { output_tokens: 2 },
      })
    );
    const answer = await post(`${base}/tag/loop/v1/messages`, { stream: false });
    expect(await answer.json()).toMatchObject({ content: [{ text: "not json" }] });
    expect(seen).toEqual([]);
    expect(await recorded).toMatchObject({ label: "loop", mode: "stand-in", status: 200 });
  });

  test("a Messages stand-in can cut a reply JSON delta, but cannot replace a server search", async () => {
    const seen: Seen[] = [];
    const { dir, base } = rig(seen);
    const partial = '{"kind":"answered","te';
    writeFileSync(
      join(dir, "loop.json"),
      JSON.stringify({
        type: "message",
        content: [
          { type: "tool_use", name: "reply", id: "toolu_a12_length", partial_input: partial },
        ],
        stop_reason: "max_tokens",
      })
    );
    const endpoint = `${base}/tag/loop/v1/messages`;
    const reply = await post(endpoint, { stream: true });
    const stream = await reply.text();
    expect(stream).toContain(`"partial_json":${JSON.stringify(partial)}`);
    expect(stream).toContain('"stop_reason":"max_tokens"');
    expect(seen).toHaveLength(0);
    await post(endpoint, { tools: [{ name: "web_search", type: "web_search_20250305" }] });
    expect(seen.map(({ path }) => path)).toEqual(["/v1/messages"]);
  });

  test("holds a labelled request above the released ordinal, naming it in the .held file", async () => {
    const seen: Seen[] = [];
    const { dir, base, recorded, holding } = rig(seen);
    writeFileSync(join(dir, "held"), "");
    const pending = post(`${base}/tag/held/v1/messages`, {});
    expect(await holding).toBe("held");
    expect(seen).toEqual([]);
    expect(readFileSync(join(dir, "held.held"), "utf8")).toBe("1\n");
    expect(readFileSync(join(dir, "record.jsonl.held.started"), "utf8")).toBe("1\n");
    expect(() => readFileSync(join(dir, "record.jsonl"))).toThrow("ENOENT");
    writeFileSync(join(dir, "held"), "1");
    await (await pending).json();
    expect(seen).toHaveLength(1);
    expect(await recorded).toMatchObject({ held: true, ordinal: 1 });
  });

  test("lets every request through once the hold file is removed", async () => {
    const seen: Seen[] = [];
    const { dir, base, holding } = rig(seen);
    writeFileSync(join(dir, "gone"), "0");
    const pending = post(`${base}/tag/gone/v1/messages`, {});
    await holding;
    unlinkSync(join(dir, "gone"));
    await (await pending).json();
    expect(seen).toHaveLength(1);
  });

  test("sends the x-api-key upstream as Authorization: Bearer with --api-key-as-bearer, and records neither", async () => {
    const seen: Seen[] = [];
    const { base, recorded } = rig(seen, { apiKeyAsBearer: true });
    await post(`${base}/tag/daemon/v1/messages`, { model: "m" });
    expect(seen).toEqual([
      {
        path: "/v1/messages",
        key: null,
        auth: "Bearer sk-secret-value",
        body: '{"model":"m"}',
      },
    ]);
    const entry = await recorded;
    expect(entry.request_headers["x-api-key"]).toBe("<redacted>");
    expect(JSON.stringify(entry)).not.toContain("sk-secret-value");
  });

  test("the command line takes --api-key-as-bearer with no value of its own", async () => {
    const seen: Seen[] = [];
    const provider = upstream(seen);
    const dir = mkdtempSync(join(tmpdir(), "recording-proxy-cli."));
    const child = Bun.spawn(
      [
        "bun",
        join(import.meta.dir, "recording-proxy.ts"),
        "--port",
        "0",
        "--api-key-as-bearer",
        "--upstream",
        `http://127.0.0.1:${provider.port}`,
        "--record",
        join(dir, "record.jsonl"),
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    cleanups.push(() => {
      child.kill();
      rmSync(dir, { recursive: true, force: true });
    });
    const first = Promise.withResolvers<string>();
    void (async () => {
      const decoder = new TextDecoder();
      let text = "";
      for await (const chunk of child.stdout) {
        text += decoder.decode(chunk, { stream: true });
        const end = text.indexOf("\n");
        if (end !== -1) return first.resolve(text.slice(0, end));
      }
      first.resolve(text);
    })();
    const port = /listening on 127\.0\.0\.1:(\d+)/.exec(await first.promise)?.[1];
    expect(port).toBeDefined();
    await post(`http://127.0.0.1:${port}/tag/agents/v1/messages`, { model: "m" });
    expect(seen.map((s) => [s.key, s.auth])).toEqual([[null, "Bearer sk-secret-value"]]);
  });
});
