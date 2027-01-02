import { connect } from "@nats-io/transport-node";
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type EnvoyStack,
  startStoppableEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack";
import {
  type Block,
  type Cleanup,
  call,
  isSummarization,
  messageStream,
  newestMessage,
  ompRoot,
  pluginCall,
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";

import { startStallProxy } from "@legion/envoy-client/test/stall-proxy";
import { useRowGuard } from "@legion/test-fixtures/deadline";

const { LEGION_TEST_OMP: binary = "" } = process.env;
const envoyExtension = path.join(import.meta.dir, "envoy.ts");
const HEARTBEAT = 700;
const LIMIT = 170_000;
const wait = (ms: number): Promise<void> => new Promise((done) => setTimeout(done, ms));
const seen = (row: string, what: unknown): void =>
  console.log(`SEEN ${row} ${JSON.stringify(what)}`);

async function until<T>(what: string, ready: () => T | Promise<T>, ms = 30_000): Promise<T> {
  const from = Date.now();
  for (;;) {
    const got = await ready();
    if (got) return got;
    if (Date.now() - from > ms) throw new Error(`TIMED OUT (${ms} ms): ${what}`);
    await wait(30);
  }
}
const within = (what: string, ready: () => unknown, ms: number): Promise<number> => {
  const from = Date.now();
  return until(what, ready, ms).then(
    () => Date.now() - from,
    () => -1
  );
};

const work = useEnvoyStackDirectory();
let stack: EnvoyStack;
let stopStack: () => Promise<void> = async () => undefined;
beforeAll(async () => {
  const start = startStoppableEnvoyStack({ work });
  stopStack = start.stop;
  stack = await start.started;
}, 200_000);
afterAll(() => stopStack(), 60_000);

interface Call {
  readonly at: number;
  readonly path: string;
  readonly body: Record<string, unknown>;
  status: number;
}
interface Omp {
  readonly calls: Call[];
  readonly id: () => Promise<string>;
  readonly file: () => Promise<string>;
  readonly tool: (name: string, input: Record<string, unknown>) => Promise<string>;
  readonly start: (name: string, input: Record<string, unknown>) => void;
  readonly ask: (name: string, input: Record<string, unknown>) => Promise<string>;
  readonly command: (command: Record<string, unknown>) => Promise<Record<string, unknown>>;
  readonly settle: () => Promise<void>;
  readonly shown: (marker: string) => Promise<Record<string, number>>;
  readonly down: (isDown: boolean) => void;
  readonly hold: (
    match: (call: Call) => boolean,
    isAfter?: boolean
  ) => { readonly held: () => number; go(): void };
  readonly sub: {
    readonly waits: () => number;
    readonly step: () => void;
    readonly leave: (topic: string) => void;
    readonly finish: () => void;
    readonly saw: (marker: string) => number;
  };
  readonly spawnSub: (topic: string) => Promise<void>;
  readonly end: () => Promise<number>;
  readonly kill: () => void;
  readonly sessions: string;
  readonly restart: (fails?: (call: Call) => boolean) => Promise<Omp>;
  readonly fail: (match: ((call: Call) => boolean) | undefined) => void;
}

const textOf = (words: string): Block => ({ type: "text", text: words });

async function omp(
  cleanup: Cleanup,
  kept?: Awaited<ReturnType<typeof ompRoot>>,
  extra: Record<string, string> = {},
  fails?: (call: Call) => boolean
): Promise<Omp> {
  const root = kept ?? (await ompRoot(binary, "switch-", cleanup));
  const { home, sessions, workspace } = root;
  const calls: Call[] = [];
  const frames: { at: number; frame: object }[] = [];
  const holds: {
    match: (call: Call) => boolean;
    isAfter: boolean;
    gate: PromiseWithResolvers<void>;
    held: number;
  }[] = [];
  let isDown = false;
  let isFailing = fails;
  const proxy = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    idleTimeout: 120,
    async fetch(request) {
      const url = new URL(request.url);
      const body = await request.text();
      const made: Call = {
        at: Date.now(),
        path: `${request.method} ${url.pathname}`,
        body: body.startsWith("{") ? JSON.parse(body) : {},
        status: 0,
      };
      calls.push(made);
      for (const hold of holds) {
        if (hold.isAfter || !hold.match(made)) continue;
        hold.held += 1;
        await hold.gate.promise;
      }
      if (isDown || isFailing?.(made) === true) {
        made.status = 503;
        return new Response("down", { status: 503 });
      }
      const headers = new Headers(request.headers);
      headers.delete("host");
      const answer = await fetch(`${stack.envoyUrl}${url.pathname}${url.search}`, {
        method: request.method,
        headers,
        ...(body === "" ? {} : { body }),
      });
      made.status = answer.status;
      for (const hold of holds) {
        if (!hold.isAfter || !hold.match(made)) continue;
        hold.held += 1;
        await hold.gate.promise;
      }
      const out = new Headers(answer.headers);
      out.delete("content-encoding");
      out.delete("content-length");
      return new Response(await answer.text(), { status: answer.status, headers: out });
    },
  });
  cleanup.push(async () => void proxy.stop(true));

  const results = new Map<string, PromiseWithResolvers<string>>();
  const subWaits: { request: Request; reply: PromiseWithResolvers<Block> }[] = [];
  const subRequests: Request[] = [];
  let subTopic = "";
  let turn = 0;
  const answerOf = async (request: Request): Promise<Block | Block[]> => {
    if (isSummarization(request)) return textOf("summary");
    const all = JSON.stringify(request.body.messages ?? null);
    if (all.includes("SUBAGENT-ASSIGNMENT") && !all.includes("START-SUBAGENT")) {
      subRequests.push(request);
      if (toolResultsIn(request).length === 0)
        return pluginCall(request, "envoy_subscribe", { topics: [subTopic] });
      const reply = Promise.withResolvers<Block>();
      subWaits.push({ request, reply });
      return await reply.promise;
    }
    const newest = newestMessage(request.body);
    const order = /DO-([0-9a-f-]{36}) (\w+) ([A-Za-z0-9+/=]+) END/.exec(newest);
    if (order !== null && !newest.includes('"tool_result"')) {
      const [, , name = "", input = ""] = order;
      const given = JSON.parse(Buffer.from(input, "base64").toString()) as Record<string, unknown>;
      if (name === "roles")
        return (given.roles as string[]).map((role) => pluginCall(request, "envoy_role_set", { role }));
      return name === "task" ? call("task", given) : pluginCall(request, name, given);
    }
    if (newest.includes('"tool_result"')) {
      const last = [...all.matchAll(/DO-([0-9a-f-]{36}) /g)].at(-1)?.[1] ?? "";
      const result = toolResultsIn(request).at(-1);
      results.get(last)?.resolve(`${result?.is_error ? "ERROR " : ""}${result?.text ?? ""}`);
      return textOf("The step is done.");
    }
    return textOf("I read it.");
  };
  const { base } = serveStandin(
    cleanup,
    async (url, body) => {
      if (url.pathname !== "/anthropic/v1/messages") return Response.json({ data: [] });
      turn += 1;
      const block = await answerOf({ path: url.pathname, body });
      return new Response(messageStream([block].flat(), `msg_${turn}`), {
        headers: { "content-type": "text/event-stream" },
      });
    },
    { idleTimeout: 200 }
  );
  await writeStandinProfile(home, base);

  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  const rpc = spawnRpc(
    binary,
    {
      env: {
        ENVOY_NATS_URL: stack.natsUrl,
        ENVOY_URL: `http://127.0.0.1:${proxy.port}`,
        ENVOY_HEARTBEAT_MS: String(HEARTBEAT),
        ...extra,
      },
      extensions: [envoyExtension],
      home,
      sessions,
      workspace,
      onFrame: (frame) => {
        frames.push({ at: Date.now(), frame });
        if ("type" in frame && frame.type === "response" && "id" in frame)
          responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
      },
    },
    cleanup
  );
  const command = async (sent: Record<string, unknown>): Promise<Record<string, unknown>> => {
    const id = randomUUID();
    const response = Promise.withResolvers<Record<string, unknown>>();
    responses.set(id, response);
    rpc.send({ ...sent, id });
    const answer = await Promise.race([
      response.promise,
      rpc.closed,
      wait(45_000).then(() => {
        throw new Error(`no answer to ${JSON.stringify(sent)}`);
      }),
    ]);
    if (answer.success !== true) throw new Error(`omp refused: ${JSON.stringify(answer)}`);
    return (answer.data ?? {}) as Record<string, unknown>;
  };
  const state = (): Promise<Record<string, unknown>> => command({ type: "get_state" });
  const settle = async (): Promise<void> => {
    await until("the turn to settle", async () => (await state()).isSettled === true);
  };
  const order = (name: string, input: Record<string, unknown>): { id: string; words: string } => {
    const id = randomUUID();
    return {
      id,
      words: `DO-${id} ${name} ${Buffer.from(JSON.stringify(input)).toString("base64")} END`,
    };
  };
  const files = async (): Promise<string[]> =>
    (await readdir(sessions, { recursive: true }).catch(() => [])).filter((file) =>
      file.endsWith(".jsonl")
    );
  const waitsNow = () => subWaits.length;
  return {
    frames,
    calls,
    sessions,
    command,
    settle,
    async id() {
      return String((await state()).sessionId);
    },
    async file() {
      return String((await state()).sessionFile);
    },
    async tool(name, input) {
      const { id, words } = order(name, input);
      const result = Promise.withResolvers<string>();
      results.set(id, result);
      await command({ type: "prompt", message: words });
      const text = await Promise.race([
        result.promise,
        wait(40_000).then(() => {
          throw new Error(`no result of ${name}`);
        }),
      ]);
      await settle();
      return text;
    },
    async ask(name, input) {
      const { id, words } = order(name, input);
      const result = Promise.withResolvers<string>();
      results.set(id, result);
      await command({ type: "prompt", message: words });
      const text = await Promise.race([result.promise, wait(40_000).then(() => "NO RESULT")]);
      await until("the turn to end", async () => (await state()).isStreaming === false);
      return text;
    },
    start(name, input) {
      const { words } = order(name, input);
      void command({ type: "prompt", message: words }).catch(() => undefined);
    },
    async shown(marker) {
      const found: Record<string, number> = {};
      for (const file of await files()) {
        const lines = (await readFile(path.join(sessions, file), "utf8")).split("\n");
        const count = lines.filter((line) => {
          if (!line.includes(marker)) return false;
          const type = /"type":"([a-z_]+)"/.exec(line)?.[1];
          return type === "custom_message" || type === "message";
        }).length;
        if (count > 0) found[path.basename(file, ".jsonl").split("_").at(-1) ?? file] = count;
      }
      return found;
    },
    down(now) {
      isDown = now;
    },
    hold(match, isAfter = false) {
      const hold = { match, isAfter, gate: Promise.withResolvers<void>(), held: 0 };
      holds.push(hold);
      return {
        held: () => hold.held,
        go() {
          hold.match = () => false;
          hold.gate.resolve();
        },
      };
    },
    sub: {
      waits: waitsNow,
      step() {
        const next = subWaits.shift();
        next?.reply.resolve(pluginCall(next.request, "envoy_whoami", {}));
      },
      leave(topic) {
        const next = subWaits.shift();
        next?.reply.resolve(pluginCall(next.request, "envoy_unsubscribe", { topics: [topic] }));
      },
      finish() {
        for (const next of subWaits.splice(0)) next.reply.resolve(textOf("The subagent is done."));
      },
      saw: (marker) =>
        subRequests.filter((request) => JSON.stringify(request.body.messages).includes(marker))
          .length,
    },
    async spawnSub(topic) {
      subTopic = topic;
      const { words } = order("task", {
        context: "It has its own conversation.",
        tasks: [
          {
            name: "Worker",
            task: "SUBAGENT-ASSIGNMENT: follow the topic and wait.",
            solutionSpace: "one step",
          },
        ],
      });
      await command({ type: "prompt", message: `START-SUBAGENT ${words}` });
      await until("the subagent to follow its topic", () => waitsNow() > 0);
    },
    async end() {
      void rpc.end().catch(() => undefined);
      return await rpc.exited;
    },
    kill() {
      try {
        process.kill(rpc.pid, "SIGKILL");
      } catch {}
    },
    restart: (failing) => omp(cleanup, root, extra, failing),
    fail(match) {
      isFailing = match;
    },
  };
}

const json = async (route: string): Promise<Record<string, unknown>> => {
  const answer = await fetch(`${stack.envoyUrl}${route}`);
  return answer.ok ? ((await answer.json()) as Record<string, unknown>) : { status: answer.status };
};
const row = async (session: string): Promise<readonly string[]> =>
  ((await json(`/v1/interests/${session}`)).topics as string[] | undefined) ?? [];
const holder = async (role: string): Promise<string> => {
  const got = await json(`/v1/roles/${role}`);
  return String(got.holder ?? "nobody");
};
const publish = async (topic: string, message: string): Promise<void> => {
  if (topic.startsWith("notifications.dispatch.")) {
    const bus = await connect({ servers: stack.natsUrl });
    const id = randomUUID();
    bus.publish(
      topic,
      JSON.stringify({
        event_id: id,
        source_event_id: id,
        topic,
        dedupe_key: `tester-${id}`,
        issued_at: Math.floor(Date.now() / 1000),
        source: "agent",
        source_session: "ses_peer",
        payload_summary: message,
      })
    );
    await bus.flush();
    await bus.close();
    return;
  }
  const answer = await fetch(`${stack.envoyUrl}/v1/messages/publish`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ topic, message, source: "agent" }),
  });
  if (!answer.ok) throw new Error(`publish ${answer.status} ${await answer.text()}`);
};
const roleTopic = (role: string): string => `notifications.role.${role}`;
const isClaim = (made: Call): boolean => made.path === "POST /v1/roles/set";

const gone = async (from: number, ms: number): Promise<void> => {
  const left = from + ms - Date.now();
  if (left > 0) await wait(left);
};
const STALLS = 1_000_000;
const logLines = async (home: string): Promise<{ at: number; text: string }[]> => {
  const directory = path.join(home, ".omp", "logs");
  const names = await readdir(directory, { recursive: true }).catch(() => []);
  const found: { at: number; text: string }[] = [];
  for (const name of names) {
    const text = await readFile(path.join(directory, name), "utf8").catch(() => "");
    for (const line of text.split("\n")) {
      if (line.trim() === "") continue;
      try {
        const made = JSON.parse(line) as { timestamp?: string; message?: string };
        found.push({ at: Date.parse(made.timestamp ?? ""), text: made.message ?? line });
      } catch {
        found.push({ at: 0, text: line });
      }
    }
  }
  return found;
};
const atSeconds = (from: number, at: number): number => Math.round((at - from) / 100) / 10;
const sceneOf = async (
  steps: (s: {
    a: Omp & { frames: { at: number; frame: Record<string, unknown> }[] };
    proxy: Awaited<ReturnType<typeof startStallProxy>>;
    topic: string;
    marker: string;
    out: Record<string, unknown>;
  }) => Promise<number>
): Promise<Record<string, unknown>> => {
  const cleanup: Cleanup = [];
  const out: Record<string, unknown> = {};
  try {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host);
    cleanup.push(() => proxy.close());
    const root = await ompRoot(binary, "conn-", cleanup);
    const a = (await omp(cleanup, root, { ENVOY_NATS_URL: proxy.url })) as Parameters<typeof steps>[0]["a"];
    const key = randomUUID().slice(0, 8);
    const topic = `notifications.team.conn-${key}`;
    const marker = `during-${key}`;
    await a.tool("envoy_subscribe", { topics: [topic] });
    await publish(topic, `before-${key}`);
    await until("the message before the loss", async () => Object.keys(await a.shown(`before-${key}`)).length > 0);
    await a.settle();
    const cut = await steps({ a, proxy, topic, marker, out });
    const lines = (await logLines(root.home)).filter(({ at }) => at >= cut - 50);
    const isOfIt = ({ text }: { text: string }) => text.includes("NATS connection");
    out.lines = lines.filter(isOfIt).map(({ at, text }) => `+${atSeconds(cut, at)}s ${text}`);
    out.other = lines
      .filter((line) => !isOfIt(line) && /envoy/i.test(line.text))
      .map(({ at, text }) => `+${atSeconds(cut, at)}s ${text.slice(0, 150)}`)
      .slice(0, 8);
    const after = a.frames.filter(({ at }) => at >= cut);
    out.notified = after
      .filter(({ frame }) => frame.type === "extension_ui_request")
      .map(({ frame }) => JSON.stringify(frame).slice(0, 200));
    out.framesAboutIt = after.filter(({ frame }) => /NATS connection/.test(JSON.stringify(frame))).length;
    const registrations: Record<string, number> = {};
    for (const made of a.calls) {
      if (made.at < cut || made.path !== "POST /v1/interests/subscribe") continue;
      registrations[made.status] = (registrations[made.status] ?? 0) + 1;
    }
    out.registrations = registrations;
  } finally {
    for (const step of cleanup.reverse()) await step().catch(() => undefined);
  }
  return out;
};
const lose = (proxy: Awaited<ReturnType<typeof startStallProxy>>): number => {
  proxy.stallNext(STALLS);
  const cut = Date.now();
  proxy.cut();
  return cut;
};
const restore = (proxy: Awaited<ReturnType<typeof startStallProxy>>): void => {
  proxy.stallNext(-STALLS);
  proxy.cut();
};
const scenes: Record<string, () => Promise<Record<string, unknown>>> = {
  lost: () =>
    sceneOf(async ({ a, proxy, topic, marker, out }) => {
      const before = proxy.connections.length;
      const cut = lose(proxy);
      await wait(4_000);
      await publish(topic, marker);
      await gone(cut, 66_000);
      out.shownDuring = await a.shown(marker);
      out.dials = proxy.connections.slice(before).map(({ acceptedAt }) => atSeconds(cut, acceptedAt));
      const calls = a.calls.length;
      restore(proxy);
      out.shownAfterMs = await within("the waiting message", async () => Object.keys(await a.shown(marker)).length > 0, 40_000);
      await wait(3_000);
      await a.settle();
      out.shown = await a.shown(marker);
      out.callsAfter = a.calls.length - calls;
      const file = await readFile(await a.file(), "utf8");
      out.toldOfIt = file.split("\n").filter((line) => /had no NATS connection|NATS connection again/.test(line)).length;
      out.exit = await a.end();
      return cut;
    }),
  short: () =>
    sceneOf(async ({ a, proxy, out }) => {
      const cut = lose(proxy);
      await gone(cut, 55_000);
      const before = proxy.connections.length;
      restore(proxy);
      await until("the connection again", () => proxy.connections.slice(before).some((c) => c.subscribedAt !== undefined));
      out.backAt = atSeconds(cut, proxy.connections.slice(before).find((c) => c.subscribedAt !== undefined)?.subscribedAt ?? 0);
      await wait(8_000);
      out.exit = await a.end();
      return cut;
    }),
  "another session during the loss": () =>
    sceneOf(async ({ a, proxy, out }) => {
      out.first = await a.id();
      const cut = lose(proxy);
      await gone(cut, 30_000);
      await a.command({ type: "new_session" });
      out.second = await a.id();
      out.movedAt = atSeconds(cut, Date.now());
      await gone(cut, 96_000);
      restore(proxy);
      await wait(14_000);
      out.exit = await a.end();
      return cut;
    }),
  "end during the loss": () =>
    sceneOf(async ({ a, proxy, out }) => {
      const cut = lose(proxy);
      await gone(cut, 30_000);
      const from = Date.now();
      out.exit = await a.end();
      out.exitMs = Date.now() - from;
      return cut;
    }),
};
describe("TESTER connection", () => {
  test(
    "TESTER every scene of a lost connection in Oh My Pi, in real time",
    async () => {
      useRowGuard(400_000);
      const failed: string[] = [];
      await Promise.all(
        Object.entries(scenes).map(async ([name, play], n) => {
          await wait(n * 1_500);
          try {
            seen(`[pi ${name}]`, await play());
          } catch (error) {
            failed.push(name);
            seen(`[pi ${name}] THREW`, String(error instanceof Error ? error.stack : error).slice(0, 900));
          }
        })
      );
      expect(failed).toEqual([]);
    },
    400_000
  );
});
