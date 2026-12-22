import { afterEach, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { createConnection } from "node:net";
import { dirname, join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { processRunning } from "@legion/test-fixtures/process-end";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { COMMAND_GUARD_MS } from "../../test/command-guard";

const driver = join(import.meta.dir, "claude-client.ts");
const peer = join(import.meta.dir, "fixtures", "mcp-peer.ts");
const initialize = {
  method: "initialize",
  result: {
    protocolVersion: "2025-06-18",
    capabilities: {},
    serverInfo: { name: "peer", version: "0" },
  },
};
const whoami = {
  method: "tools/call",
  name: "envoy_whoami",
  result: { content: [{ type: "text", text: '{"session_id":"fixture-session"}' }] },
};
const starting = { code: -32603, message: "Envoy channel server is still starting: registering" };

const running: Array<() => Promise<void>> = [];
afterEach(async () => {
  for (const close of running.splice(0)) await close();
});
const scratch = temporaryDirectories("claude-client", {
  root: socketRoot("claude-client", (root) =>
    socketPathRefusal(join(root, "claude-client-XXXXXX", "inbox"))
  ),
});
// The MCP peer runs in the state directory and waits on its gate with fs.watch there, and Bun's
// fs.watch, like its module loader, reads a `\` in a path as a separator: so only the state
// directory goes under the root Bun loads modules from.
const states = temporaryDirectories("claude-client-state", { root: bunModuleRoot() });

// Every row starts the driver and, under it, the MCP peer: two Bun processes, whose starts on a
// loaded machine take longer than Bun's 5000 ms default, and the bounded teardown's row waits out the
// driver's 10 s stop allowance by design. So every row takes the command's guard.

function start(
  replies: readonly unknown[],
  options: { readonly startupStage?: "transport-initialized"; readonly inbox?: boolean } = {}
) {
  const directory = scratch();
  const state = states();
  const inbox = join(directory, "inbox");
  // The driver's standard error goes to a file the peer can read too: a peer that ignores TERM
  // records there what the driver had reported when TERM reached it (fixtures/mcp-peer.ts).
  const driverStderr = join(state, "driver.stderr");
  writeFileSync(join(state, "replies.json"), JSON.stringify(replies));
  const child = Bun.spawn(
    [
      process.execPath,
      driver,
      "--server",
      peer,
      "--session",
      "fixture-session",
      "--state-dir",
      state,
      "--config-dir",
      directory,
      "--heartbeat-ms",
      "3600000",
      ...(options.startupStage === undefined ? [] : ["--startup-stage", options.startupStage]),
      ...(options.inbox === true ? ["--inbox", inbox] : []),
    ],
    {
      cwd: import.meta.dir,
      env: {
        ...bunCacheOff,
        PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: directory,
        TMPDIR: directory,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: Bun.file(driverStderr),
    }
  );
  const answers: Record<string, unknown>[] = [];
  let outputEnded = false;
  const stderr = () => readFileSync(driverStderr, "utf8");
  const output = (async () => {
    let buffered = "";
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
      buffered += chunk;
      for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
        answers.push(JSON.parse(buffered.slice(0, newline)) as Record<string, unknown>);
        buffered = buffered.slice(newline + 1);
      }
    }
    outputEnded = true;
  })();
  running.push(async () => {
    // A driver that exited by itself has reaped its peer, whose pid another process may hold by now.
    if (child.exitCode === null) {
      child.kill("SIGKILL");
      try {
        const pid = Number(readFileSync(join(state, "peer.pid"), "utf8"));
        if (Number.isSafeInteger(pid) && pid > 0) process.kill(pid, "SIGKILL");
      } catch (error) {
        const { code } = error as NodeJS.ErrnoException;
        if (code !== "ENOENT" && code !== "ESRCH") throw error;
      }
    }
    await settled("the driver and its output to close", Promise.all([child.exited, output]));
  });
  return {
    child,
    answers,
    state,
    inbox,
    stderr,
    reported: (text: string, what: string) =>
      until(what, () => {
        // Read before stderr: a driver that had exited by then has written all it will.
        const ended = child.exitCode !== null || child.signalCode !== null;
        if (stderr().includes(text)) return true;
        if (ended) {
          throw new Error(
            `the driver exited ${child.exitCode ?? child.signalCode} without ${text} on stderr: ${stderr()}`
          );
        }
        return false;
      }),
    requests: () => {
      try {
        return completeLines(readFileSync(join(state, "requests.jsonl"), "utf8")).map(
          (line) => JSON.parse(line) as Record<string, unknown>
        );
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
        throw error;
      }
    },
    next: () =>
      until("the driver's next answer", () => {
        const answer = answers.shift();
        if (answer !== undefined) return answer;
        if (outputEnded) throw new Error(`the driver closed stdout: ${stderr()}`);
        return undefined;
      }),
    send: async (command: Record<string, unknown>) => {
      child.stdin.write(`${JSON.stringify(command)}\n`);
      await child.stdin.flush();
    },
    end: async () => {
      child.stdin.end();
      return settled("the driver to exit", child.exited);
    },
  };
}

test(
  "ready waits for identity after the explicit channel-starting refusal",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start([
      initialize,
      { ...whoami, result: undefined, error: starting },
      { ...whoami, gate: "release-ready" },
    ]);
    await until("the retried readiness probe to reach its response barrier", () => {
      if (client.answers.some((answer) => answer.ready === true)) {
        throw new Error("the driver reported ready before the successful readiness response");
      }
      return client.requests().length === 3;
    });
    expect(client.answers).toEqual([]);
    writeFileSync(join(client.state, "release-ready"), "go\n");
    expect(await client.next()).toEqual({
      ready: true,
      pid: client.child.pid,
      serverPid: Number(readFileSync(join(client.state, "peer.pid"), "utf8")),
      session: "fixture-session",
    });
    expect(client.requests().map((request) => request.method)).toEqual([
      "initialize",
      "tools/call",
      "tools/call",
    ]);
    expect(await client.end()).toBe(0);
  },
  COMMAND_GUARD_MS
);

for (const row of [
  {
    name: "initialize JSON-RPC error",
    replies: [{ method: "initialize", error: starting }],
    id: 1,
  },
  {
    name: "unrelated readiness JSON-RPC error mentioning still starting",
    replies: [
      initialize,
      {
        ...whoami,
        result: undefined,
        error: { code: -32601, message: "unsupported tool: still starting" },
      },
    ],
    id: 2,
  },
  {
    name: "readiness refusal with a different JSON-RPC code",
    replies: [initialize, { ...whoami, result: undefined, error: { ...starting, code: -32601 } }],
    id: 2,
  },
  {
    name: "readiness refusal with the channel-starting code and an unrelated message",
    replies: [
      initialize,
      {
        ...whoami,
        result: undefined,
        error: { code: -32603, message: "internal error: identity lookup failed" },
      },
    ],
    id: 2,
  },
  {
    name: "readiness refusal outside JSON-RPC 2.0",
    replies: [initialize, { ...whoami, result: undefined, error: starting, jsonrpc: "1.0" }],
    id: 2,
  },
  {
    name: "readiness MCP isError with the channel-starting text",
    replies: [
      initialize,
      { ...whoami, result: { isError: true, content: [{ type: "text", text: starting.message }] } },
    ],
    id: 2,
  },
  {
    name: "readiness response with neither result nor error",
    replies: [initialize, { ...whoami, result: undefined }],
    id: 2,
  },
  {
    name: "transport-only initialize response with neither result nor error",
    replies: [{ ...initialize, result: undefined }],
    id: 1,
    startupStage: "transport-initialized" as const,
  },
]) {
  test(
    `${row.name} fails startup without a retry or ready:true`,
    async () => {
      useRowGuard(COMMAND_GUARD_MS);
      const client = start(row.replies, { startupStage: row.startupStage });
      const response = await client.next();
      const reply = row.replies.at(-1);
      expect(response).toMatchObject({
        ready: false,
        ok: false,
        result: {
          jsonrpc: reply !== undefined && "jsonrpc" in reply ? reply.jsonrpc : "2.0",
          id: row.id,
          ...(reply !== undefined && "error" in reply
            ? { error: reply.error }
            : reply?.result && { result: reply.result }),
        },
      });
      await client.reported(
        JSON.stringify(response),
        "the startup refusal details to reach stderr"
      );
      expect(await settled("the refused startup to exit", client.child.exited)).toBe(1);
      expect(client.requests()).toHaveLength(row.id);
      expect(client.answers.some((answer) => answer.ready === true)).toBe(false);
      expect(response.transportInitialized).toBeUndefined();
      expect(client.answers.some((answer) => answer.transportInitialized === true)).toBe(false);
    },
    COMMAND_GUARD_MS
  );
}

test(
  "startup refusal reports stderr before bounded teardown kills a peer that ignores TERM",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start([{ method: "initialize", error: starting, ignoreTerm: true }]);
    const response = await client.next();
    expect(response).toMatchObject({ ready: false, ok: false });
    const report = JSON.stringify(response);
    const pid = Number(readFileSync(join(client.state, "peer.pid"), "utf8"));
    expect(await settled("the driver to finish its bounded shutdown", client.child.exited)).toBe(1);
    // Read from what the peer recorded as it happened, never from whether it still runs when this
    // row looks: a busy machine can hold this row past the driver's 10 s allowance. A peer held off
    // the CPU for most of that allowance still fails the row, as no record can help while the row
    // proves the driver's bound.
    expect(processRunning(pid), "the peer outlived the driver").toBe(false);
    expect(existsSync(join(client.state, "peer.term")), "the peer received TERM").toBe(true);
    const alive = join(client.state, "peer.alive");
    expect(existsSync(alive), "the driver let the peer run a second past TERM").toBe(true);
    expect(readFileSync(alive, "utf8"), "the driver's stderr before it killed the peer").toContain(
      report
    );
    expect(
      existsSync(join(client.state, "peer.exit")),
      "the peer ended other than by the driver's kill"
    ).toBe(false);
    expect(client.requests()).toHaveLength(1);
    expect(client.answers.some((answer) => answer.ready === true)).toBe(false);
  },
  COMMAND_GUARD_MS
);

test(
  "transport initialization waits for the handshake but permits seedless commands and inbox delivery",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start(
      [
        { ...initialize, gate: "release-initialize" },
        { ...whoami, result: undefined, error: starting },
      ],
      { startupStage: "transport-initialized", inbox: true }
    );
    await until("initialize to reach its response barrier", () => {
      if (client.answers.length !== 0) {
        throw new Error("the driver signaled startup before the MCP handshake succeeded");
      }
      return client.requests().length === 1;
    });
    expect(client.answers).toEqual([]);
    writeFileSync(join(client.state, "release-initialize"), "go\n");
    expect(await client.next()).toEqual({
      transportInitialized: true,
      pid: client.child.pid,
      serverPid: Number(readFileSync(join(client.state, "peer.pid"), "utf8")),
      session: "fixture-session",
    });
    await client.send({ id: "identity", op: "tool", name: "envoy_whoami" });
    expect(await client.next()).toMatchObject({
      id: "identity",
      ok: false,
      result: { jsonrpc: "2.0", id: 2, error: starting },
    });
    await client.send({ id: "clear", op: "clear", session: "fixture-next" });
    const handoff = join(client.state, "sessions", String(client.child.pid), "session-id");
    expect(await client.next()).toEqual({ id: "clear", ok: true, handoff });
    expect(readFileSync(handoff, "utf8")).toBe("fixture-next\n");
    await client.send({ id: "before", op: "deliveries" });
    expect(await client.next()).toEqual({ id: "before", ok: true, deliveries: [] });

    const accepted = Promise.withResolvers<Record<string, unknown>>();
    const connection = createConnection(client.inbox);
    let buffered = "";
    connection.on("error", accepted.reject);
    connection.on("data", (chunk) => {
      buffered += chunk.toString("utf8");
      const newline = buffered.indexOf("\n");
      if (newline !== -1) {
        accepted.resolve(JSON.parse(buffered.slice(0, newline)) as Record<string, unknown>);
      }
    });
    try {
      connection.write(`${JSON.stringify({ id: "delivery", content: "fixture delivery" })}\n`);
      expect(await settled("the transport-only driver's inbox answer", accepted.promise)).toEqual({
        id: "delivery",
        ok: true,
      });
    } finally {
      connection.destroy();
    }
    await client.send({ id: "after", op: "deliveries" });
    expect(await client.next()).toEqual({
      id: "after",
      ok: true,
      deliveries: ["fixture delivery"],
    });
    expect(client.requests().map((request) => request.method)).toEqual([
      "initialize",
      "tools/call",
    ]);
    expect(client.answers.some((answer) => answer.ready === true)).toBe(false);
    expect(await client.end()).toBe(0);
  },
  COMMAND_GUARD_MS
);

test(
  "transport-only startup still rejects a failed MCP handshake",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start([{ method: "initialize", error: starting }], {
      startupStage: "transport-initialized",
    });
    const response = await client.next();
    expect(response).toMatchObject({
      ready: false,
      ok: false,
      result: { jsonrpc: "2.0", id: 1, error: starting },
    });
    await client.reported(
      JSON.stringify(response),
      "the handshake refusal details to reach stderr"
    );
    expect(await settled("the failed handshake to exit", client.child.exited)).toBe(1);
    expect(client.requests()).toHaveLength(1);
    expect(response.transportInitialized).toBeUndefined();
    expect(
      client.answers.some((answer) => answer.ready === true || answer.transportInitialized === true)
    ).toBe(false);
  },
  COMMAND_GUARD_MS
);

for (const row of [
  {
    name: "JSON-RPC error",
    error: { code: -32602, message: "invalid role", data: { role: "fixture" } },
  },
  { name: "channel-starting JSON-RPC error from a role write", error: starting },
  {
    name: "MCP isError",
    result: {
      isError: true,
      content: [{ type: "text", text: "role claim refused" }],
      detail: { status: 409 },
    },
  },
  { name: "response with neither result nor error", result: undefined },
]) {
  test(
    `${row.name} produces ok:false with the complete response and no tool retry`,
    async () => {
      useRowGuard(COMMAND_GUARD_MS);
      const client = start([
        initialize,
        whoami,
        { ...row, method: "tools/call", name: "envoy_role_set" },
      ]);
      expect(await client.next()).toMatchObject({ ready: true });
      await client.send({
        id: "claim",
        op: "tool",
        name: "envoy_role_set",
        args: { role: "fixture" },
      });
      const response = await client.next();
      const envelope = {
        jsonrpc: "2.0",
        id: 3,
        ...("error" in row ? { error: row.error } : row.result && { result: row.result }),
      };
      expect(response).toMatchObject({ id: "claim", ok: false, result: envelope });
      expect(response.error).toContain(JSON.stringify(envelope));
      await client.send({ id: "barrier", op: "deliveries" });
      expect(await client.next()).toEqual({ id: "barrier", ok: true, deliveries: [] });
      expect(client.requests()).toHaveLength(3);
      expect(await client.end()).toBe(0);
    },
    COMMAND_GUARD_MS
  );
}

const subscribe = {
  method: "tools/call",
  name: "envoy_subscribe",
  result: { content: [{ type: "text", text: '{"topics":["fixture"]}' }] },
};

test(
  "repeat calls a tool one call after another until the stop, and the wait ends after the call in flight",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start([
      initialize,
      whoami,
      subscribe,
      subscribe,
      { ...subscribe, gate: "third" },
    ]);
    expect(await client.next()).toMatchObject({ ready: true });
    await client.send({
      id: "renew",
      op: "repeat",
      name: "envoy_subscribe",
      args: { topics: ["fixture"] },
      everyMs: 0,
    });
    expect(await client.next()).toEqual({ id: "renew", ok: true });
    await until("the third repeated call to reach its response barrier", () => {
      if (client.requests().length > 5) throw new Error("the repeat sent a call past its third");
      return client.requests().length === 5;
    });
    // The stop's answer says the driver has taken it while the third call is still held, so no
    // call may follow that one: the peer holds no reply for a fourth.
    await client.send({ id: "stop", op: "repeat-stop" });
    expect(await client.next()).toEqual({ id: "stop", ok: true });
    await client.send({ id: "wait", op: "repeat-wait" });
    await client.send({ id: "barrier", op: "deliveries" });
    writeFileSync(join(client.state, "third"), "go\n");
    expect(await client.next()).toEqual({ id: "wait", ok: true, calls: 3 });
    expect(await client.next()).toEqual({ id: "barrier", ok: true, deliveries: [] });
    const calls = client.requests().slice(2);
    expect(calls.map((request) => request.params)).toEqual(
      Array.from({ length: 3 }, () => ({
        name: "envoy_subscribe",
        arguments: { topics: ["fixture"] },
      }))
    );
    expect(await client.end()).toBe(0);
  },
  COMMAND_GUARD_MS
);

test(
  "a repeated call that fails ends the repeat, and the wait answers the failure",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const refused = {
      ...subscribe,
      result: { isError: true, content: [{ type: "text", text: "registration refused" }] },
    };
    const client = start([initialize, whoami, subscribe, refused]);
    expect(await client.next()).toMatchObject({ ready: true });
    await client.send({ id: "renew", op: "repeat", name: "envoy_subscribe", args: {}, everyMs: 0 });
    expect(await client.next()).toEqual({ id: "renew", ok: true });
    await until("the refused call to be sent", () => client.requests().length === 4);
    await client.send({ id: "stop", op: "repeat-stop" });
    expect(await client.next()).toEqual({ id: "stop", ok: true });
    await client.send({ id: "wait", op: "repeat-wait" });
    expect(await client.next()).toMatchObject({
      id: "wait",
      ok: false,
      calls: 1,
      result: { jsonrpc: "2.0", id: 4, result: refused.result },
    });
    await client.send({ id: "barrier", op: "deliveries" });
    expect(await client.next()).toEqual({ id: "barrier", ok: true, deliveries: [] });
    expect(client.requests()).toHaveLength(4);
    expect(await client.end()).toBe(0);
  },
  COMMAND_GUARD_MS
);

test(
  "a repeat-stop with no repeat running and a repeat-wait before the stop are refused",
  async () => {
    useRowGuard(COMMAND_GUARD_MS);
    const client = start([initialize, whoami, { ...subscribe, gate: "held" }]);
    expect(await client.next()).toMatchObject({ ready: true });
    await client.send({ id: "stop", op: "repeat-stop" });
    expect(await client.next()).toMatchObject({
      id: "stop",
      ok: false,
      error: "no repeat is running",
    });
    await client.send({ id: "renew", op: "repeat", name: "envoy_subscribe", args: {}, everyMs: 0 });
    expect(await client.next()).toEqual({ id: "renew", ok: true });
    await client.send({ id: "early", op: "repeat-wait" });
    expect(await client.next()).toMatchObject({
      id: "early",
      ok: false,
      error: "the repeat has not been stopped",
    });
    await client.send({ id: "stop", op: "repeat-stop" });
    expect(await client.next()).toEqual({ id: "stop", ok: true });
    writeFileSync(join(client.state, "held"), "go\n");
    await client.send({ id: "wait", op: "repeat-wait" });
    expect(await client.next()).toEqual({ id: "wait", ok: true, calls: 1 });
    expect(await client.end()).toBe(0);
  },
  COMMAND_GUARD_MS
);
