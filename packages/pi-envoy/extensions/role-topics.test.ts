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

interface Case {
  readonly faults: string[];
  readonly out: Record<string, unknown>;
  readonly cleanup: Cleanup;
  readonly name: (base: string) => string;
  check(is: boolean, what: string): void;
}
const play = (title: string, steps: (row: Case) => Promise<void>): void => {
  test(
    title,
    async () => {
      const cleanup: Cleanup = [];
      const faults: string[] = [];
      const out: Record<string, unknown> = {};
      const key = randomUUID().slice(0, 8);
      try {
        await steps({
          cleanup,
          faults,
          out,
          name: (base) => `${base}-${key}`,
          check: (is, what) => void (is ? undefined : faults.push(what)),
        });
      } catch (error) {
        faults.push(`THREW ${String(error).slice(0, 700)}`);
      } finally {
        seen(title.slice(0, 3), { out, faults });
        for (const step of cleanup.splice(0).reverse()) await step().catch(() => undefined);
      }
      expect(faults).toEqual([]);
    },
    LIMIT
  );
};

describe("a real Oh My Pi at a real listener", () => {
  play("0a the setup: a role, a topic and a message in one session", async (c) => {
    const a = await omp(c.cleanup);
    const topic = `notifications.team.${c.name("plain")}`;
    const role = c.name("plain");
    c.out.role = (await a.tool("envoy_role_set", { role })).slice(0, 200);
    c.out.follow = (await a.tool("envoy_subscribe", { topics: [topic] })).slice(0, 200);
    const first = await a.id();
    c.out.row = await row(first);
    await publish(topic, c.name("words"));
    c.out.took = await within("shown", async () => (await a.shown(c.name("words")))[first], 20_000);
    c.out.shown = await a.shown(c.name("words"));
    c.out.holder = (await holder(role)) === first;
    c.check((await row(first)).includes(topic), "the topic is on the row");
    c.check((await holder(role)) === first, "the session holds the role");
    c.check((await a.shown(c.name("words")))[first] === 1, "the message is shown once");
  });

  play("1a a session with a role and a topic goes to a new session", async (c) => {
    const a = await omp(c.cleanup);
    const peer = await omp(c.cleanup);
    const topic = `notifications.team.${c.name("first")}`;
    const role = c.name("first");
    await a.tool("envoy_role_set", { role });
    await a.tool("envoy_subscribe", { topics: [topic] });
    const first = await a.id();
    const file = await a.file();
    await a.command({ type: "new_session" });
    const second = await a.id();
    c.check(second !== first, "a new session");
    const taken = await peer.tool("envoy_role_set", { role });
    const peerID = await peer.id();
    c.out.taken = taken.slice(0, 220);
    c.check((await holder(role)) === peerID, `another session has the role at once (${await holder(role)})`);
    await wait(4 * HEARTBEAT);
    c.out.list = (await a.tool("envoy_list", {})).slice(0, 300);
    const rowNow = await row(second);
    c.out.rowOfNew = rowNow.length;
    c.check(rowNow.length > 0, "the new session is registered");
    c.check(!rowNow.includes(topic), "the new session has no topic of the first");
    c.check(!rowNow.includes(roleTopic(role)), "the new session has no role topic");
    c.check((await holder(role)) === peerID, "the other session keeps the role");
    c.out.rowOfFirst = (await row(first)).includes(topic);
    await publish(topic, c.name("topicwords"));
    await publish(roleTopic(role), c.name("rolewords"));
    await within("peer", async () => (await peer.shown(c.name("rolewords")))[peerID], 15_000);
    await wait(3 * HEARTBEAT);
    c.out.beforeReturn = [await a.shown(c.name("topicwords")), await a.shown(c.name("rolewords"))];
    c.check((await a.shown(c.name("topicwords")))[second] === undefined, "the new session shows no message of the first's topic");
    c.check((await a.shown(c.name("rolewords")))[second] === undefined, "the new session shows no message of the role");
    c.check((await peer.shown(c.name("rolewords")))[peerID] === 1, "the other session shows the role's message once");
    await a.command({ type: "switch_session", sessionPath: file });
    c.check((await a.id()) === first, "back in the first session");
    c.out.returned = await within("the message of the time away", async () => (await a.shown(c.name("topicwords")))[first], 40_000);
    await wait(3 * HEARTBEAT);
    c.out.afterReturn = await a.shown(c.name("topicwords"));
    c.check((await a.shown(c.name("topicwords")))[first] === 1, "after the return the first session shows it once");
    c.check((await row(first)).includes(topic), "after the return the topic is on the first's row");
    c.check((await holder(role)) === peerID, "after the return the other session still has the role");
  });

  for (const [letter, how, isTaken] of [
    ["b", "new_session", false],
    ["c", "new_session and back", false],
    ["d", "new_session", true],
    ["e", "new_session and back", true],
  ] as const) {
    play(`1${letter} ${how} while ${isTaken ? "the answer to" : ""} the claim of a role is on its way`, async (c) => {
      const a = await omp(c.cleanup);
      const peer = await omp(c.cleanup);
      const role = c.name("claim");
      await a.tool("envoy_whoami", {});
      const first = await a.id();
      const file = await a.file();
      const held = a.hold(isClaim, isTaken);
      a.start("envoy_role_set", { role });
      await until("the claim on its way", () => held.held() > 0);
      await a.command({ type: "new_session" });
      const second = await a.id();
      if (how !== "new_session") {
        await wait(300);
        await a.command({ type: "switch_session", sessionPath: file });
      }
      await wait(200);
      if (!isTaken) held.go();
      c.out.freed = await within("the role free", async () => {
        const now = await holder(role);
        return now === "nobody" && a.calls.some((made) => isClaim(made) && made.status > 0);
      }, 15_000);
      c.out.holder = await holder(role);
      const named = { [first]: "first", [second]: "second" };
      c.out.holderName = named[await holder(role)] ?? "nobody";
      c.out.trace = a.calls
        .filter((made) => /roles|unsubscribe/.test(made.path))
        .map((made) => [
          made.path.replace("/v1/", ""),
          made.status,
          named[String(made.body.session_id)] ?? made.body.session_id,
          made.body.soft,
          made.body.topics,
        ]);
      const saved = (await readFile(file, "utf8")).split("\n");
      c.out.entries = saved
        .filter((line) => line.includes(role) && !line.includes('"type":"message"'))
        .map((line) => line.slice(0, 300));
      c.out.results = saved
        .filter((line) => line.includes('"role":"toolResult"'))
        .map((line) => line.slice(0, 600));
      if (how !== "new_session") c.out.knows = (await a.tool("envoy_role_get", { role })).slice(0, 400);
      c.out.taken = (await peer.tool("envoy_role_set", { role })).slice(0, 200);
      const peerID = await peer.id();
      c.check((await holder(role)) === peerID, `another session gets the role (${named[await holder(role)] ?? (await holder(role))})`);
      await wait(4 * HEARTBEAT);
      c.check((await holder(role)) === peerID, "and keeps it");
      const rows = [await row(first), await row(second)];
      c.out.roleTopics = rows.map((topics) => topics.includes(roleTopic(role)));
      c.check(!(rows[1] ?? []).includes(roleTopic(role)), "the new session has no role topic");
    });
  }

  play("1f a role that is saved and whose claim gets no answer, then a new session", async (c) => {
    const role = c.name("saved");
    const topic = `notifications.team.${c.name("of-saved")}`;
    let a = await omp(c.cleanup, undefined, { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [topic] }) });
    await a.tool("envoy_role_set", { role });
    const first = await a.id();
    const file = await a.file();
    c.out.rowBefore = await within("the role's topic", async () => (await row(first)).includes(topic), 10_000);
    await a.end();
    a = await a.restart((made) => made.path.includes("/v1/roles"));
    await a.command({ type: "switch_session", sessionPath: file });
    c.check((await a.id()) === first, "the first session is open");
    await wait(4 * HEARTBEAT);
    c.out.rowOpened = (await row(first)).includes(topic);
    await a.command({ type: "new_session" });
    const second = await a.id();
    await wait(6 * HEARTBEAT);
    const now = await row(second);
    c.out.rowOfNew = [now.length, now.includes(topic), now.includes(roleTopic(role))];
    c.check(now.length > 0 && !now.includes(topic), "the new session has no topic of the role");
    await publish(topic, c.name("words"));
    await wait(4 * HEARTBEAT);
    a.fail(undefined);
    await wait(8 * HEARTBEAT);
    c.out.shown = await a.shown(c.name("words"));
    c.check((await a.shown(c.name("words")))[second] === undefined, "the new session shows no message of it");
    c.out.holder = (await holder(role)) === second ? "the new session" : await holder(role);
    c.check((await holder(role)) !== second, "the new session has not the role");
    c.check(!(await row(second)).includes(topic), "and no topic of the role later");
  });

  for (const isTaken of [false, true]) {
    const how = "new_session";
    play(`1${isTaken ? "i" : "g"} two roles asked for in one turn, then a ${how}, the ${isTaken ? "answers" : "claims"} late`, async (c) => {
      const roles = [c.name("one"), c.name("two")];
      const topics = roles.map((role) => `notifications.team.of-${role}`);
      const a = await omp(c.cleanup, undefined, {
        ENVOY_ROLE_TOPICS: JSON.stringify(Object.fromEntries(roles.map((role, n) => [role, [topics[n]]]))),
      });
      const peer = await omp(c.cleanup);
      await a.tool("envoy_whoami", {});
      const first = await a.id();
      const held = a.hold(isClaim, isTaken);
      a.start("roles", { roles });
      await until("the first claim on its way", () => held.held() > 0);
      await wait(300);
      c.out.held = held.held();
      await a.command({ type: how });
      const second = await a.id();
      await wait(200);
      held.go();
      await wait(8 * HEARTBEAT);
      const names = { [first]: "first", [second]: "second" };
      c.out.holders = await Promise.all(roles.map(async (role) => names[await holder(role)] ?? (await holder(role))));
      c.out.rows = [(await row(first)).filter((each) => each.includes("of-")), (await row(second)).filter((each) => each.includes("of-"))];
      c.out.claims = a.calls.filter(isClaim).map((made) => [made.status, names[String(made.body.session_id)], String(made.body.role).slice(0, 3), made.body.soft]);
      {
        c.check(!a.calls.some((made) => isClaim(made) && made.body.session_id === second), "the new session claims no role");
        for (const role of roles) c.check((await holder(role)) === "nobody", `nobody holds ${role.slice(0, 3)}`);
        c.check(!(await row(second)).some((each) => topics.includes(each)), "the new session has no topic of a role");
      }
      for (const role of roles) {
        await peer.tool("envoy_role_set", { role });
        c.check((await holder(role)) === (await peer.id()), `another session takes ${role.slice(0, 3)} at once`);
      }
    });
  }

  for (const isTaken of [false, true]) {
    const how = "new_session";
    play(`1${isTaken ? "j" : "h"} a session with a role asks for a second one, then a ${how} and the return, the ${isTaken ? "answer" : "claim"} late`, async (c) => {
      const roles = [c.name("kept"), c.name("late")];
      const topics = roles.map((role) => `notifications.team.of-${role}`);
      const a = await omp(c.cleanup, undefined, {
        ENVOY_ROLE_TOPICS: JSON.stringify(Object.fromEntries(roles.map((role, n) => [role, [topics[n]]]))),
      });
      await a.tool("envoy_role_set", { role: roles[0] });
      const first = await a.id();
      const file = await a.file();
      const held = a.hold(isClaim, isTaken);
      a.start("envoy_role_set", { role: roles[1] });
      await until("the second claim on its way", () => held.held() > 0);
      await a.command({ type: how });
      const second = await a.id();
      await wait(300);
      await a.command({ type: "switch_session", sessionPath: file });
      await wait(200);
      c.out.wentAt = Date.now() % 100_000;
      held.go();
      await wait(12 * HEARTBEAT);
      const names = { [first]: "first", [second]: "second" };
      const holders = await Promise.all(roles.map(async (role) => names[await holder(role)] ?? (await holder(role))));
      const rowOfFirst = await row(first);
      c.out.holders = holders;
      c.out.rowOfFirst = topics.map((topic) => rowOfFirst.includes(topic));
      c.out.rowOfSecond = (await row(second)).filter((each) => each.includes("of-"));
      c.out.claims = a.calls
        .filter((made) => /roles|unsubscribe/.test(made.path))
        .filter((made) => !made.path.startsWith("GET"))
        .map((made) => [made.path.replace("/v1/", ""), made.status, names[String(made.body.session_id)], String(made.body.role ?? "").slice(0, 4), made.body.soft, made.body.topics, made.at % 100_000]);
      await publish(roleTopic(roles[1] ?? ""), c.name("latemail"));
      await publish(roleTopic(roles[0] ?? ""), c.name("keptmail"));
      await within("the mail of the kept role", async () => Object.keys(await a.shown(c.name("keptmail"))).length > 0, 15_000);
      await wait(6 * HEARTBEAT);
      c.out.mail = { late: (await a.shown(c.name("latemail")))[first] ?? 0, kept: (await a.shown(c.name("keptmail")))[first] ?? 0 };
      c.out.knows = (await a.tool("envoy_role_get", { role: roles[1] })).replace(/\s+/g, " ").slice(0, 200);
      const taker = await omp(c.cleanup);
      c.out.taken = (await taker.tool("envoy_role_set", { role: roles[1] })).slice(0, 120);
      await within("the mail for the one that takes it", async () => (await taker.shown(c.name("latemail")))[await taker.id()], 15_000);
      c.out.mailOfTaker = Object.values(await taker.shown(c.name("latemail")))[0] ?? 0;
      c.check(holders.filter((each) => each === "first").length === 1, "the first session holds exactly one of both");
      c.check(!holders.includes("second"), "the session in between holds none");
      c.check(
        topics.every((topic, n) => rowOfFirst.includes(topic) === (holders[n] === "first")),
        "the first session follows the topics of the role it holds, and of no other"
      );
    });
  }

  for (const [letter, how] of [
    ["k", "new_session"],
    ["l", "switch_session"],
  ] as const) {
    for (const isTaken of [false, true]) {
      play(`1${letter} a role with a topic of its own is granted only after a ${how}, ${isTaken ? "its answer late" : "its claim late"}`, async (c) => {
        const role = c.name("late");
        const topic = `notifications.team.of-${role}`;
        const a = await omp(c.cleanup, undefined, { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [topic] }) });
        const peer = await omp(c.cleanup);
        await a.tool("envoy_whoami", {});
        const other = await a.file();
        if (how === "switch_session") {
          await a.command({ type: "new_session" });
          await a.tool("envoy_whoami", {});
        }
        const first = await a.id();
        const held = a.hold(isClaim, isTaken);
        a.start("envoy_role_set", { role });
        await until("the claim on its way", () => held.held() > 0);
        await a.command(how === "switch_session" ? { type: how, sessionPath: other } : { type: how });
        const second = await a.id();
        const since = Date.now();
        await wait(200);
        held.go();
        await wait(10 * HEARTBEAT);
        const names = { [first]: "first", [second]: "second" };
        const named = a.calls.filter(
          (made) =>
            made.at >= since &&
            made.path === "POST /v1/interests/subscribe" &&
            made.body.session_id === second &&
            (made.body.topics as string[] | undefined)?.some((each) => each === topic || each === roleTopic(role))
        ).length;
        c.out.holder = names[await holder(role)] ?? (await holder(role));
        c.out.named = named;
        c.out.rowOfSecond = (await row(second)).filter((each) => each !== `notifications.agent.${second}`);
        await publish(topic, c.name("words"));
        await wait(4 * HEARTBEAT);
        c.out.shown = names[Object.keys(await a.shown(c.name("words")))[0] ?? ""] ?? "nowhere";
        c.out.claims = a.calls.filter(isClaim).map((made) => [made.status, names[String(made.body.session_id)], made.body.soft]);
        {
          c.check(named === 0, "no registration of the other session names the role or its topic");
          c.check((await holder(role)) === "nobody", "the role is given back");
          c.check((await a.shown(c.name("words")))[second] === undefined, "the other session shows no message of it");
        }
        await peer.tool("envoy_role_set", { role });
        await wait(3 * HEARTBEAT);
        c.check((await holder(role)) === (await peer.id()), "another session gets the role and keeps it");
      });
    }
  }

  play("2a a fork takes the role and the topics along, and the return brings them back", async (c) => {
    const a = await omp(c.cleanup);
    const topic = `notifications.team.${c.name("fork")}`;
    const role = c.name("fork");
    await a.tool("envoy_role_set", { role });
    await a.tool("envoy_subscribe", { topics: [topic] });
    const first = await a.id();
    const file = await a.file();
    await a.command({ type: "fork" });
    const second = await a.id();
    c.check(second !== first, "a fork");
    c.out.roleMoved = await within("the fork holds the role", async () => (await holder(role)) === second, 20_000);
    c.check((await holder(role)) === second, "the fork holds the role");
    c.out.topicMoved = await within("the fork has the topic", async () => (await row(second)).includes(topic), 20_000);
    c.check((await row(second)).includes(topic), "the fork has the topic");
    await publish(topic, c.name("topicwords"));
    await publish(roleTopic(role), c.name("rolewords"));
    await within("both", async () => (await a.shown(c.name("topicwords")))[second] && (await a.shown(c.name("rolewords")))[second], 20_000);
    await wait(3 * HEARTBEAT);
    c.out.inFork = [await a.shown(c.name("topicwords")), await a.shown(c.name("rolewords"))];
    c.check((await a.shown(c.name("topicwords")))[second] === 1, "the fork shows the topic's message once");
    c.check((await a.shown(c.name("rolewords")))[second] === 1, "the fork shows the role's message once");
    await a.command({ type: "switch_session", sessionPath: file });
    c.check((await a.id()) === first, "back in the first session");
    c.out.roleBack = await within("the role back", async () => (await holder(role)) === first, 20_000);
    c.check((await holder(role)) === first, `after the return the first session holds the role (${await holder(role)})`);
    c.out.topicBack = await within("the topic back", async () => (await row(first)).includes(topic), 20_000);
    c.check((await row(first)).includes(topic), "after the return the topic is on the first's row");
    await publish(topic, c.name("latertopic"));
    await publish(roleTopic(role), c.name("laterrole"));
    await within("both", async () => (await a.shown(c.name("latertopic")))[first] && (await a.shown(c.name("laterrole")))[first], 20_000);
    await wait(3 * HEARTBEAT);
    c.out.afterReturn = [await a.shown(c.name("latertopic")), await a.shown(c.name("laterrole"))];
    c.check((await a.shown(c.name("latertopic")))[first] === 1, "the first session shows the topic's message once");
    c.check((await a.shown(c.name("laterrole")))[first] === 1, "the first session shows the role's message once");
    c.check((await holder(role)) === first, "the first session keeps the role");
  });

  for (const end of ["a change to another role", "a new session", "the return"] as const) {
    play(`2${end === "the return" ? "d" : end === "a new session" ? "c" : "b"} a fork whose claim of the role was taken and not answered, then ${end}`, async (c) => {
      const a = await omp(c.cleanup);
      const peer = await omp(c.cleanup);
      const role = c.name("lost");
      await a.tool("envoy_role_set", { role });
      const first = await a.id();
      const file = await a.file();
      const held = a.hold(isClaim, true);
      const forked = a.command({ type: "fork" });
      c.out.claimed = await within("the fork's claim taken", () => held.held() > 0, 20_000);
      await forked;
      const fork = await a.id();
      const names = { [first]: "first", [fork]: "fork" };
      await wait(300);
      c.out.landed = names[await holder(role)] ?? (await holder(role));
      c.check((await holder(role)) === fork, "the fork's claim is taken");
      if (end === "a new session") await a.command({ type: "new_session" });
      else if (end === "the return") await a.command({ type: "switch_session", sessionPath: file });
      held.go();
      if (end === "a change to another role")
        c.out.other = (await a.tool("envoy_role_set", { role: c.name("other") })).slice(0, 160);
      const wanted = end === "the return" ? first : "nobody";
      c.out.took = await within("the role", async () => (await holder(role)) === wanted, 15_000);
      c.out.holder = names[await holder(role)] ?? (await holder(role));
      c.out.trace = a.calls
        .filter((made) => /roles|unsubscribe/.test(made.path))
        .map((made) => [
          made.path.replace("/v1/", ""),
          made.status,
          names[String(made.body.session_id)] ?? made.body.session_id,
          made.body.soft,
          made.body.topics,
        ]);
      c.check((await holder(role)) === wanted, `${end === "the return" ? "the first session" : "nobody"} holds the role`);
      if (end !== "the return") {
        c.out.taken = (await peer.tool("envoy_role_set", { role })).slice(0, 160);
        await wait(3 * HEARTBEAT);
        c.check((await holder(role)) === (await peer.id()), "another session gets the role and keeps it");
      }
    });
  }

  for (const old of [false, true]) {
    play(`3${old ? "b" : "a"} a session${old ? " that an older plugin saved" : ""} is opened again while the listener does not answer`, async (c) => {
      let a = await omp(c.cleanup);
      const topic = `notifications.team.${c.name("down")}`;
      await a.tool("envoy_subscribe", { topics: [topic] });
      const first = await a.id();
      const file = await a.file();
      if (old) {
        a.kill();
        await wait(500);
        const lines = (await readFile(file, "utf8")).split("\n");
        const kept = lines.filter((line) => !/"customType":"envoy/.test(line));
        c.out.stripped = lines.length - kept.length;
        await writeFile(file, kept.join("\n"));
        for (const name of await readdir(path.dirname(file))) {
          if (name.includes(first) && !name.endsWith(".jsonl")) c.out.beside = name;
        }
        a = await a.restart();
        await a.id();
      } else {
        await a.command({ type: "new_session" });
      }
      const second = await a.id();
      c.check(second !== first, "another session is open");
      await wait(2 * HEARTBEAT);
      a.down(true);
      const since = Date.now();
      await a.command({ type: "switch_session", sessionPath: file });
      c.check((await a.id()) === first, "the first session is open again");
      await wait(2 * HEARTBEAT);
      await publish(topic, c.name("downwords"));
      await wait(5 * HEARTBEAT);
      c.out.during = {
        asked: a.calls.filter((made) => made.at > since && made.status === 503).length,
        row: (await row(first)).includes(topic),
        shown: await a.shown(c.name("downwords")),
      };
      c.check((await row(first)).includes(topic), "no topic is lost during the outage");
      a.down(false);
      c.out.shownAfter = await within("the message", async () => (await a.shown(c.name("downwords")))[first], 60_000);
      await wait(4 * HEARTBEAT);
      c.out.shown = await a.shown(c.name("downwords"));
      c.check((await a.shown(c.name("downwords")))[first] === 1, "the message of that time is shown once");
      c.check((await row(first)).includes(topic), "the topic is on the row afterwards");
      await publish(topic, c.name("laterwords"));
      await within("a later message", async () => (await a.shown(c.name("laterwords")))[first], 20_000);
      c.check((await a.shown(c.name("laterwords")))[first] === 1, "a later message is shown once");
    });
  }

  for (const act of ["leaves", "follows", "follows and leaves"] as const) {
    play(`3${act === "leaves" ? "c" : act === "follows" ? "d" : "e"} a session that an older plugin saved ${act} its topic while the listener does not answer`, async (c) => {
      let a = await omp(c.cleanup);
      const topic = `notifications.team.${c.name("old")}`;
      await a.tool("envoy_subscribe", { topics: [topic] });
      const first = await a.id();
      const file = await a.file();
      a.kill();
      await wait(500);
      const lines = (await readFile(file, "utf8")).split("\n");
      const kept = lines.filter((line) => !/"customType":"envoy/.test(line));
      c.out.stripped = lines.length - kept.length;
      await writeFile(file, kept.join("\n"));
      a = await a.restart();
      await a.id();
      await wait(2 * HEARTBEAT);
      a.down(true);
      await a.command({ type: "switch_session", sessionPath: file });
      c.check((await a.id()) === first, "the first session is open again");
      await wait(2 * HEARTBEAT);
      await publish(topic, c.name("downwords"));
      await wait(2 * HEARTBEAT);
      if (act === "follows and leaves")
        c.out.followed = (
          await a.tool("envoy_subscribe", { topics: [topic] }).catch((error) => `THREW ${String(error)}`)
        ).slice(0, 300);
      const tool = act === "follows" ? "envoy_subscribe" : "envoy_unsubscribe";
      const answer = await a.tool(tool, { topics: [topic] }).catch((error) => `THREW ${String(error)}`);
      c.out.answer = answer.slice(0, 400);
      if (act === "leaves") c.check(answer.replace(/\s+/g, " ").trim() !== "Unsubscribed: (none)", "the answer says more than that nothing ended");
      c.check(answer.includes("ends once it has answered") === (act === "leaves"), "the answer says when the topic ends, and only there");
      await wait(3 * HEARTBEAT);
      a.down(false);
      const has = async (): Promise<boolean> => (await row(first)).includes(topic);
      if (act === "leaves") {
        await wait(8 * HEARTBEAT);
        c.out.onRowBefore = await has();
        c.check(c.out.onRowBefore === false, "the topic goes off the row with no second unsubscribe");
      }
      if (act !== "follows") {
        c.out.off = await within("the topic off the row", async () => !(await has()), 20_000);
        await wait(8 * HEARTBEAT);
        c.out.onRow = await has();
        await publish(topic, c.name("laterwords"));
        await wait(4 * HEARTBEAT);
        c.out.later = await a.shown(c.name("laterwords"));
        c.check(!(await has()), "the topic stays off the row");
        c.check((await a.shown(c.name("laterwords")))[first] === undefined, "no later message of it is shown");
      } else {
        c.out.shownAfter = await within("the message", async () => (await a.shown(c.name("downwords")))[first], 40_000);
        await wait(4 * HEARTBEAT);
        c.out.shown = await a.shown(c.name("downwords"));
        c.check(await has(), "the topic is on the row afterwards");
        c.check((await a.shown(c.name("downwords")))[first] === 1, "the message from before the follow is shown once");
      }
    });
  }

  for (const isAnswered of [false, true, true, true, true]) {
    play(`3${isAnswered ? "g" : "f"} the agent leaves a topic while the ${isAnswered ? "answer to the " : ""}repeated read of the listener's row is on its way`, async (c) => {
      let a = await omp(c.cleanup);
      const topics = [`notifications.team.${c.name("left")}`, `notifications.team.${c.name("stays")}`];
      await a.tool("envoy_subscribe", { topics });
      const first = await a.id();
      const file = await a.file();
      a.kill();
      await wait(500);
      const lines = (await readFile(file, "utf8")).split("\n");
      await writeFile(file, lines.filter((line) => !/"customType":"envoy/.test(line)).join("\n"));
      a = await a.restart();
      await a.id();
      await wait(2 * HEARTBEAT);
      a.down(true);
      await a.command({ type: "switch_session", sessionPath: file });
      await wait(3 * HEARTBEAT);
      const held = a.hold((made) => made.path === `GET /v1/interests/${first}`, isAnswered);
      const upAt = Date.now();
      a.down(false);
      c.out.read = await within("the repeated read", () => held.held() > 0, 20_000);
      c.check(held.held() > 0, "the row is read again");
      const answering = a.tool("envoy_unsubscribe", { topics: [topics[0]] }).catch((error) => `THREW ${String(error)}`);
      await wait(1_000);
      const wentAt = Date.now() - upAt;
      held.go();
      c.out.answer = (await answering).slice(0, 60);
      await wait(6 * HEARTBEAT);
      c.out.trace = [
        `go ${wentAt}`,
        ...a.calls
          .filter((made) => made.at > upAt - 700 && made.path.includes("/v1/interests"))
          .slice(0, 24)
          .map((made) => `${made.at - upAt} ${made.path.replace("/v1/interests", "").replace(first, "ID")} ${made.status} ${JSON.stringify(made.body?.topics ?? made.body?.unsubscribe ?? "").replaceAll("notifications.", "").slice(0, 130)}`),
      ];
      await wait(10 * HEARTBEAT);
      const now = await row(first);
      c.out.row = topics.map((topic) => now.includes(topic));
      await publish(topics[0] ?? "", c.name("leftwords"));
      await publish(topics[1] ?? "", c.name("stayswords"));
      await within("the message of the other topic", async () => (await a.shown(c.name("stayswords")))[first], 20_000);
      await wait(3 * HEARTBEAT);
      c.out.shown = [(await a.shown(c.name("leftwords")))[first] ?? 0, (await a.shown(c.name("stayswords")))[first] ?? 0];
      c.check((await a.shown(c.name("stayswords")))[first] === 1, "the other topic's message is shown once");
      c.check((await row(first)).includes(topics[1] ?? ""), "the other topic stays on the row");
      c.check((await a.shown(c.name("leftwords")))[first] === undefined, "no message of the left topic is shown");
      c.check(!(await row(first)).includes(topics[0] ?? ""), "the left topic is off the row");
    });
  }

  for (const [letter, delay, isTaken] of [
    ["a", 0, false],
    ["b", 800, false],
    ["c", 1_200, true],
    ["d", 60_000, true],
  ] as const) {
    play(`4${letter} a stop right after a role was asked for, its claim ${isTaken ? "taken and " : ""}answered after ${delay} ms`, async (c) => {
      const a = await omp(c.cleanup);
      const peer = await omp(c.cleanup);
      const role = c.name("stop");
      await a.tool("envoy_whoami", {});
      await peer.tool("envoy_whoami", {});
      const first = await a.id();
      const held = a.hold(isClaim, isTaken);
      a.start("envoy_role_set", { role });
      await until("the claim on its way", () => held.held() > 0);
      const ended = a.end();
      void wait(delay).then(() => held.go());
      c.out.exit = await Promise.race([ended, wait(20_000).then(() => "still runs")]);
      await wait(500);
      c.out.holder = (await holder(role)) === first ? "the stopped session" : await holder(role);
      c.out.claims = a.calls.filter((made) => made.path.includes("/v1/roles")).map((made) => `${made.path} ${made.status}`);
      c.out.taken = (await peer.tool("envoy_role_set", { role })).slice(0, 200);
      c.check((await holder(role)) === (await peer.id()), `another session gets the role at once (${String(c.out.holder)})`);
      c.check(c.out.holder === "nobody", "nobody holds the role after the stop");
    });
  }

  for (const [letter, how] of [
    ["a", "new_session"],
    ["b", "fork"],
    ["c", "switch_session"],
  ] as const) {
  play(`5${letter} a subagent runs while its parent's process does a ${how}`, async (c) => {
    const a = await omp(c.cleanup);
    const topic = `notifications.team.${c.name("sub")}`;
    await a.tool("envoy_whoami", {});
    const other = await a.file();
    if (how === "switch_session") {
      await a.command({ type: "new_session" });
      await a.tool("envoy_whoami", {});
    }
    const first = await a.id();
    const file = await a.file();
    await a.spawnSub(topic);
    c.out.rowBefore = (await row(first)).includes(topic);
    c.check((await row(first)).includes(topic), "the subagent's topic is on the row");
    await until("the parent's turn to end", async () => (await a.command({ type: "get_state" })).isStreaming === false);
    await a.command(how === "switch_session" ? { type: how, sessionPath: other } : { type: how });
    const second = await a.id();
    await wait(3 * HEARTBEAT);
    c.out.rowOfNew = (await row(second)).includes(topic);
    if (how !== "fork") c.check(!(await row(second)).includes(topic), "the new session has not the subagent's topic");
    c.out.stillRuns = a.sub.waits();
    await publish(topic, c.name("subwords"));
    await wait(4 * HEARTBEAT);
    a.sub.step();
    await wait(1_500);
    c.out.aliveAway = a.sub.waits() > 0;
    c.out.away = { saw: a.sub.saw(c.name("subwords")), files: await a.shown(c.name("subwords")), waits: a.sub.waits() };
    await a.command({ type: "switch_session", sessionPath: file });
    c.check((await a.id()) === first, "back in the first session");
    await wait(4 * HEARTBEAT);
    a.sub.step();
    c.out.shownAfter = await within("the subagent's message", async () => Object.keys(await a.shown(c.name("subwords"))).length > 0, 30_000);
    await wait(1_000);
    a.sub.step();
    await wait(1_500);
    c.out.files = await a.shown(c.name("subwords"));
    c.out.saw = a.sub.saw(c.name("subwords"));
    c.out.rowAfter = (await row(first)).includes(topic);
    c.check((await row(first)).includes(topic), "after the return the topic is on the row");
    c.check(a.sub.saw(c.name("subwords")) > 0, "the subagent gets the message of the time away");
    c.check((await a.shown(c.name("subwords")))[first] === undefined, "its parent does not show it");
    await publish(topic, c.name("sublater"));
    await wait(1_500);
    c.out.aliveAfter = a.sub.waits() > 0;
    a.sub.step();
    await wait(2_000);
    c.out.later = await a.shown(c.name("sublater"));
    c.check(a.sub.saw(c.name("sublater")) > 0, "the subagent gets a later message");
    a.sub.finish();
  });
  }

  const unsubscribes =
    (topic: string) =>
    (made: Call): boolean =>
      made.path.endsWith("/unsubscribe") && ((made.body.topics as string[] | undefined) ?? []).includes(topic);
  const unreadList = async (c: Case, topics: string[], alsoFails: (made: Call) => boolean = () => false) => {
    let a = await omp(c.cleanup);
    await a.tool("envoy_subscribe", { topics });
    const first = await a.id();
    const file = await a.file();
    a.kill();
    await wait(500);
    const lines = (await readFile(file, "utf8")).split("\n");
    await writeFile(file, lines.filter((line) => !/"customType":"envoy/.test(line)).join("\n"));
    a = await a.restart();
    await a.id();
    await wait(2 * HEARTBEAT);
    const isRead = (made: Call): boolean => made.path === `GET /v1/interests/${first}`;
    a.fail((made) => isRead(made) || alsoFails(made));
    await a.command({ type: "switch_session", sessionPath: file });
    c.check((await a.id()) === first, "the first session is open again");
    await wait(3 * HEARTBEAT);
    return { a, first, isRead };
  };
  const ends = async (c: Case, a: Omp, first: string, given: string, stays: string, isKept: boolean): Promise<void> => {
    await wait(10 * HEARTBEAT);
    const now = await row(first);
    c.out.row = { topic: now.includes(given), stays: now.includes(stays) };
    await publish(given, c.name("topicwords"));
    await publish(stays, c.name("stayswords"));
    await within("the other topic's message", async () => (await a.shown(c.name("stayswords")))[first], 20_000);
    if (isKept) await within("the topic's message", async () => (await a.shown(c.name("topicwords")))[first], 20_000);
    await wait(4 * HEARTBEAT);
    const shown = (await a.shown(c.name("topicwords")))[first] ?? 0;
    c.out.shown = [shown, (await a.shown(c.name("stayswords")))[first] ?? 0];
    c.check((await row(first)).includes(stays), "the other topic stays on the row");
    c.check((await a.shown(c.name("stayswords")))[first] === 1, "the other topic's message is shown once");
    c.check((await row(first)).includes(given) === isKept, `the topic is ${isKept ? "on" : "off"} the row`);
    c.check(shown === (isKept ? 1 : 0), `the topic's message is ${isKept ? "shown once" : "not shown"}`);
  };

  for (const [letter, act] of [
    ["a", "is left"],
    ["b", "is left and followed again"],
    ["c", "is left, and followed again right after"],
    ["d", "is followed again and not left"],
  ] as const) {
    play(`6${letter} a topic ${act} while the read list takes another one off the row`, async (c) => {
      const [gone, topic, stays] = ["gone", "topic", "stays"].map((base) => `notifications.team.${c.name(base)}`) as [string, string, string];
      const { a, first } = await unreadList(c, [gone, topic, stays], unsubscribes(gone));
      c.out.owed = (await a.tool("envoy_unsubscribe", { topics: [gone] })).slice(0, 60);
      const held = a.hold(unsubscribes(gone), true);
      const upAt = Date.now();
      a.fail(undefined);
      await within("the removal that the list brings", () => held.held() > 0, 20_000);
      c.check(held.held() > 0, "the list is read and takes the other topic off");
      c.out.named = (await row(first)).includes(topic);
      let went = 0;
      const acts = (async () => {
        const answers: string[] = [];
        if (letter !== "d") answers.push((await a.tool("envoy_unsubscribe", { topics: [topic] })).slice(0, 90));
        c.out.leftAt = Date.now() - upAt;
        if (letter === "c") await until("the release", () => went > 0);
        if (letter !== "a") answers.push((await a.tool("envoy_subscribe", { topics: [topic] })).slice(0, 90));
        c.out.doneAt = Date.now() - upAt;
        return answers;
      })().catch((error) => [`THREW ${String(error)}`]);
      await wait(2_500);
      c.out.confirmed = !(await row(first)).includes(topic);
      went = Date.now() - upAt;
      c.out.went = went;
      held.go();
      c.out.answers = await acts;
      await ends(c, a, first, topic, stays, letter !== "a");
      c.check(!(await row(first)).includes(gone), "the topic that was left first is off the row");
      c.out.trace = a.calls
        .filter((made) => made.at > upAt && made.path.includes("/v1/interests"))
        .slice(0, 20)
        .map((made) => `${made.at - upAt} ${made.path.replace("/v1/interests", "").replace(first, "ID")} ${made.status} ${JSON.stringify(made.body.topics ?? "").replaceAll("notifications.", "")}`);
    });
  }

  const traced = (a: Omp, upAt: number, first: string): string[] =>
    a.calls
      .filter((made) => made.at >= upAt && made.path.includes("/v1/interests"))
      .slice(0, 16)
      .map((made) => `${made.at - upAt} ${made.path.replace("/v1/interests", "").replace(first, "ID")} ${made.status} ${JSON.stringify(made.body.topics ?? "").replaceAll("notifications.", "")}`);
  const withSubagent = async (a: Omp, c: Case, first: string, topic: string): Promise<void> => {
    await a.spawnSub(topic);
    await until("the parent's turn to end", async () => (await a.command({ type: "get_state" })).isStreaming === false);
    c.check((await row(first)).includes(topic), "the subagent's topic is on the row");
  };

  for (const [letter, who] of [
    ["e", "nobody else follows"],
    ["f", "its parent followed before"],
    ["g", "its parent follows afterwards"],
  ] as const) {
    play(`6${letter} a topic that ${who} is left by a subagent whose unsubscribe gets no answer, then the list is read`, async (c) => {
      const [topic, stays] = ["topic", "stays"].map((base) => `notifications.team.${c.name(base)}`) as [string, string];
      const { a, first, isRead } = await unreadList(c, [stays]);
      await withSubagent(a, c, first, topic);
      if (letter === "f") c.out.before = (await a.ask("envoy_subscribe", { topics: [topic] })).slice(0, 90);
      const isLeave = unsubscribes(topic);
      a.fail((made) => isRead(made) || isLeave(made));
      const from = a.calls.length;
      a.sub.leave(topic);
      const tried = (): number => a.calls.slice(from).filter((made) => isLeave(made) && made.status === 503).length;
      c.out.tried = await within("the subagent's unsubscribe", () => tried() > 0, letter === "f" ? 4_000 : 15_000);
      if (letter !== "f") c.check(tried() > 0, "the subagent's unsubscribe gets no answer");
      await until("the subagent to go on", () => a.sub.waits() > 0);
      if (letter === "g") c.out.after = (await a.ask("envoy_subscribe", { topics: [topic] })).slice(0, 90);
      const upAt = Date.now();
      c.out.named = (await row(first)).includes(topic);
      c.check(c.out.named === true, "the topic is on the row when the list is read");
      a.fail(isLeave);
      c.out.read = await within("the list to be read", () => a.calls.some((made) => made.at >= upAt && isRead(made) && made.status === 200), 15_000);
      await wait(4 * HEARTBEAT);
      a.fail(undefined);
      await ends(c, a, first, topic, stays, letter !== "e");
      c.out.trace = traced(a, upAt, first);
      a.sub.finish();
    });
  }

  for (const [letter, what] of [
    ["h", "its subagent leaves"],
    ["i", "its subagent leaves and its parent follows right after"],
    ["j", "a person takes off in Dispatch"],
  ] as const) {
    play(`6${letter} a topic that ${what} while the read list takes another one off the row, confirmed at once`, async (c) => {
      const [gone, team, stays] = ["gone", "topic", "stays"].map((base) => `notifications.team.${c.name(base)}`) as [string, string, string];
      const topic = letter === "j" ? `notifications.dispatch.issue.TST-${1 + Math.floor(Math.random() * 90_000)}` : team;
      const { a, first } = await unreadList(c, letter === "j" ? [gone, topic, stays] : [gone, stays], unsubscribes(gone));
      c.out.owed = (await a.tool("envoy_unsubscribe", { topics: [gone] })).slice(0, 60);
      if (letter !== "j") await withSubagent(a, c, first, topic);
      const held = a.hold(unsubscribes(gone), true);
      const upAt = Date.now();
      a.fail(undefined);
      await within("the removal that the list brings", () => held.held() > 0, 20_000);
      c.check(held.held() > 0, "the list is read and takes the other topic off");
      c.out.named = (await row(first)).includes(topic);
      if (letter === "j") {
        const bus = await connect({ servers: stack.natsUrl });
        c.cleanup.push(() => bus.close());
        const inbox = `notifications.agent.${first}`;
        const by = { kind: "user", id: "alice" };
        const event = `removal-${first}`;
        bus.publish(
          inbox,
          JSON.stringify({
            event_id: event,
            source_event_id: event,
            topic: inbox,
            dedupe_key: `tester-${event}`,
            issued_at: Math.floor(Date.now() / 1000),
            source: "dispatch",
            payload_summary: "subscription removed",
            payload: JSON.stringify({
              issue_key: topic.split(".").at(-1),
              type: "subscription.removed",
              actor: by,
              created_at: new Date().toISOString(),
              payload: { session_id: first, by, topics: [topic] },
            }),
          })
        );
        await bus.flush();
      } else a.sub.leave(topic);
      c.out.confirmed = await within("the topic off the row", async () => !(await row(first)).includes(topic), 15_000);
      c.check(Number(c.out.confirmed) >= 0, "the listener takes the topic off while the pass still runs");
      if (letter === "i") c.out.follows = (await a.ask("envoy_subscribe", { topics: [topic] })).slice(0, 90);
      c.out.went = Date.now() - upAt;
      held.go();
      await ends(c, a, first, topic, stays, letter === "i");
      c.check(!(await row(first)).includes(gone), "the topic that was left first is off the row");
      c.out.trace = traced(a, upAt, first);
      a.sub.finish();
    });
  }
});
