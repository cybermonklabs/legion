import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { processEnded } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";

const running: { child: Subprocess; peerPidFile: string }[] = [];

afterEach(async () => {
  for (const { child, peerPidFile } of running.splice(0)) {
    child.kill("SIGKILL");
    await settled("the Claude driver to exit", child.exited);
    let text: string;
    try {
      text = readFileSync(peerPidFile, "utf8").trim();
    } catch {
      continue;
    }
    const pid = Number(text);
    if (!Number.isInteger(pid) || pid <= 0) continue;
    try {
      process.kill(pid, "SIGKILL");
    } catch {
      // The peer normally exits when the driver's stdin pipe closes.
    }
    await processEnded(pid);
  }
});

const directory = temporaryDirectories("claude-driver");
const startupError = "Envoy channel server is still starting: it registers this session with Envoy";
const toolError = "role reviewer is held by ses_owner\nthe holder is still live";

// A stateful MCP peer, not a replacement for the driver: every row starts claude-client.ts itself.
// Its startup gate and single-failure role calls make early readiness and retries observable.
const peerSource = `
import { appendFileSync, writeFileSync } from "node:fs";
writeFileSync(settings.peerPidFile, String(process.pid));
let probes = 0;
let roleCalls = 0;
let started = settings.mode !== "startup";
function answer(id, fields) {
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id, ...fields }) + "\\n");
}
function protocolError(id, message) {
  answer(id, { error: { code: -32603, message } });
}
for await (const line of console) {
  const request = JSON.parse(line);
  if (request.id === undefined) continue;
  if (request.method === "initialize") {
    if (settings.mode === "initialize-error") {
      protocolError(request.id, "the MCP protocol version was refused");
    } else {
      answer(request.id, { result: {
        protocolVersion: "2025-06-18",
        capabilities: { tools: {} },
        serverInfo: { name: "controlled-channel", version: "0" }
      } });
    }
    continue;
  }
  if (request.method !== "tools/call") {
    protocolError(request.id, "unsupported MCP request");
    continue;
  }
  if (request.params.name === "envoy_whoami") {
    probes += 1;
    if (settings.mode === "probe-error") {
      protocolError(request.id, "the channel session was refused");
      continue;
    }
    if (settings.mode === "probe-tool-error") {
      answer(request.id, { result: {
        isError: true,
        content: [{ type: "text", text: settings.startupError }]
      } });
      continue;
    }
    if (settings.mode === "startup" && probes === 1) {
      protocolError(request.id, settings.startupError);
      continue;
    }
    if (!started) {
      await fetch(settings.gateURL);
      started = true;
    }
    answer(request.id, { result: {
      content: [{ type: "text", text: "session ses_driver" }],
      structuredContent: { session_id: "ses_driver" }
    } });
    continue;
  }
  if (request.params.name === "envoy_role_set") {
    roleCalls += 1;
    appendFileSync(settings.callsFile, "envoy_role_set\\n");
    if (!started || (settings.mode === "role-protocol-error" && roleCalls === 1)) {
      protocolError(request.id, settings.startupError);
    } else if (settings.mode === "role-tool-error" && roleCalls === 1) {
      answer(request.id, { result: {
        isError: true,
        content: settings.toolError.split("\\n").map((text) => ({ type: "text", text }))
      } });
    } else {
      answer(request.id, { result: {
        content: [{ type: "text", text: "role assigned" }],
        structuredContent: { role: "reviewer", holder: "ses_driver" }
      } });
    }
    continue;
  }
  protocolError(request.id, "unsupported Envoy tool");
}
`;

interface DriverLine {
  readonly id?: string;
  readonly ready?: boolean;
  readonly ok?: boolean;
  readonly error?: string;
  readonly result?: unknown;
}

async function startDriver(mode: string, gateURL?: string, extraArgs: readonly string[] = []) {
  const home = directory();
  const peer = join(home, "peer.ts");
  const peerPidFile = join(home, "peer.pid");
  const callsFile = join(home, "role-calls");
  const stdout = join(home, "driver.stdout");
  const stderr = join(home, "driver.stderr");
  const settings = { mode, gateURL, peerPidFile, callsFile, startupError, toolError };
  await Bun.write(peer, `const settings = ${JSON.stringify(settings)};\n${peerSource}`);
  const child = Bun.spawn(
    [
      process.execPath,
      join(import.meta.dir, "claude-client.ts"),
      "--server",
      peer,
      "--session",
      "ses_driver",
      "--state-dir",
      home,
      "--config-dir",
      home,
      "--heartbeat-ms",
      "600000",
      ...extraArgs,
    ],
    {
      cwd: home,
      env: {
        ...bunCacheOff,
        PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: home,
        TMPDIR: home,
      },
      stdin: "pipe",
      stdout: Bun.file(stdout),
      stderr: Bun.file(stderr),
    }
  );
  running.push({ child, peerPidFile });
  const lines = (): DriverLine[] =>
    completeLines(readFileSync(stdout, "utf8")).map((line) => JSON.parse(line) as DriverLine);
  const diagnostic = (): string => readFileSync(stderr, "utf8");
  const line = (what: string, matches: (answer: DriverLine) => boolean) =>
    until(what, () => {
      const found = lines().find(matches);
      if (found !== undefined) return found;
      if (child.exitCode !== null) {
        throw new Error(`the Claude driver exited ${child.exitCode}: ${diagnostic()}`);
      }
      return undefined;
    });
  return {
    child,
    lines,
    diagnostic,
    ready: () => line("the Claude driver's readiness", (answer) => answer.ready === true),
    reply: (id: string) => line(`the Claude driver's reply to ${id}`, (answer) => answer.id === id),
    send(command: Record<string, unknown>) {
      child.stdin.write(`${JSON.stringify(command)}\n`);
      child.stdin.flush();
    },
    roleCalls: () => completeLines(readFileSync(callsFile, "utf8")),
    async finish() {
      child.stdin.end();
      return settled("the Claude driver to close its MCP peer and exit", child.exited);
    },
  };
}

test("readiness holds through startup before a queued role command can run", async () => {
  let held = false;
  const release = Promise.withResolvers<void>();
  const gate = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async () => {
      held = true;
      await release.promise;
      return new Response("the channel can answer tools");
    },
  });
  try {
    const driver = await startDriver("startup", gate.url.href);
    driver.send({ id: "claim", op: "tool", name: "envoy_role_set", args: { role: "reviewer" } });
    await until("the retry's successful tool response to be held without readiness", () => {
      const output = driver.lines();
      if (output.length !== 0) {
        throw new Error(
          `the driver answered before the channel could serve tools: ${JSON.stringify(output)}`
        );
      }
      if (driver.child.exitCode !== null) throw new Error(driver.diagnostic());
      return held;
    });
    expect(driver.lines()).toEqual([]);
    release.resolve();
    expect(await driver.ready()).toMatchObject({ ready: true, session: "ses_driver" });
    expect(await driver.reply("claim")).toEqual({
      id: "claim",
      ok: true,
      result: {
        jsonrpc: "2.0",
        id: expect.any(Number),
        result: {
          content: [{ type: "text", text: "role assigned" }],
          structuredContent: { role: "reviewer", holder: "ses_driver" },
        },
      },
    });
    expect(driver.roleCalls()).toEqual(["envoy_role_set"]);
    expect(await driver.finish()).toBe(0);
  } finally {
    release.resolve();
    gate.stop(true);
  }
});

test("skip-startup-wait reports ready after initialize without retrying role errors", async () => {
  const release = Promise.withResolvers<void>();
  const gate = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async () => {
      await release.promise;
      return new Response("the channel can answer tools");
    },
  });
  try {
    const driver = await startDriver("startup", gate.url.href, ["--skip-startup-wait", "true"]);
    expect(await driver.ready()).toMatchObject({ ready: true, session: "ses_driver" });
    driver.send({ id: "claim", op: "tool", name: "envoy_role_set", args: { role: "reviewer" } });
    expect(await driver.reply("claim")).toEqual({ id: "claim", ok: false, error: startupError });
    expect(driver.roleCalls()).toEqual(["envoy_role_set"]);
    expect(await driver.finish()).toBe(0);
  } finally {
    release.resolve();
    gate.stop(true);
  }
});

for (const [mode, error] of [
  ["initialize-error", "the MCP protocol version was refused"],
  ["probe-error", "the channel session was refused"],
  ["probe-tool-error", startupError],
] as const) {
  test(`${mode} exits without readiness and keeps the server's error`, async () => {
    const driver = await startDriver(mode);
    expect(await settled("the refused Claude driver to exit", driver.child.exited)).not.toBe(0);
    expect(driver.lines()).toEqual([]);
    expect(driver.diagnostic()).toContain(error);
  });
}

for (const [mode, error] of [
  ["role-protocol-error", startupError],
  ["role-tool-error", toolError],
] as const) {
  test(`${mode} answers outer ok:false without retrying the role operation`, async () => {
    const driver = await startDriver(mode);
    await driver.ready();
    driver.send({ id: "claim", op: "tool", name: "envoy_role_set", args: { role: "reviewer" } });
    expect(await driver.reply("claim")).toEqual({ id: "claim", ok: false, error });
    driver.send({ id: "after", op: "tool", name: "envoy_whoami" });
    expect(await driver.reply("after")).toMatchObject({ id: "after", ok: true });
    expect(driver.roleCalls()).toEqual(["envoy_role_set"]);
    expect(await driver.finish()).toBe(0);
  });
}
