import { afterEach, beforeAll, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { Worker } from "node:worker_threads";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const scripts = new URL("../../../skills/owner-proxy/scripts/", import.meta.url);
const cli = new URL("owner-proxy.ts", scripts).pathname;
const parent = "00000000-0000-0000-0000-000000000001";
const worker = "00000000-0000-0000-0000-000000000002";

const activeWorkers = new Set<Worker>();
afterEach(async () => {
  await Promise.all([...activeWorkers].map((worker) => worker.terminate()));
});

const bundleDirectory = temporaryDirectory("proxy-lifecycle-cli", { root: bunModuleRoot() });
const makeDirectory = temporaryDirectories("proxy-lifecycle", { root: memoryRoot() });
const bundledCli = join(bundleDirectory, "owner-proxy.js");
const preload = join(bundleDirectory, "dispatch.mjs");
const workerSource = join(bundleDirectory, "lifecycle-worker.ts");
const bundledWorker = join(bundleDirectory, "lifecycle-worker.js");

const dispatchFixture = `import { appendFileSync, existsSync } from "node:fs";

async function dispatchReply({ cmd: [, command, ...args], env = process.env, stdin }) {
  const option = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
  const path = option("--path");
  const method = option("--method") ?? "GET";
  if (command !== "api" || path !== "/api/v1/issues/ALERTS-91/comments") {
    throw new Error("Unexpected report request");
  }
  const log = env.PROXY_FIXTURE_dispatch;
  const lost = env.PROXY_FAIL_FIRST_NOTICE === "1" && !existsSync(log);
  const key = option("--idempotency-key");
  const body = method === "POST" ? JSON.parse(await stdin.text()) : undefined;
  appendFileSync(log, JSON.stringify({ method, path, key, body }) + "\\n");
  if (method === "GET") return { code: 0, stdout: "[]\\n", stderr: "" };
  if (lost) return { code: 1, stdout: "", stderr: "fixture lost the first response\\n" };
  const receipt = {
    id: "fixture-comment",
    issue_key: "ALERTS-91",
    artifact_id: null,
    body: body.body,
    author: { ...body.actor, proven: true },
  };
  return { code: 0, stdout: JSON.stringify({ status: "created", receipt }) + "\\n", stderr: "" };
}

const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const options = args[0];
  if (options.cmd?.[0] !== "dispatch") return Reflect.apply(spawn, Bun, args);
  const reply = dispatchReply(options).catch((error) => ({
    code: 1,
    stdout: "",
    stderr: String(error) + "\\n",
  }));
  function stream(channel) {
    let cancelled = false;
    return new ReadableStream({
      async pull(controller) {
        const output = (await reply)[channel];
        if (cancelled) return;
        if (output) controller.enqueue(Buffer.from(output));
        controller.close();
      },
      cancel() { cancelled = true; },
    });
  }
  return {
    exited: reply.then(({ code }) => code),
    stdout: stream("stdout"),
    stderr: stream("stderr"),
    kill() {},
  };
};
`;

const lifecycleWorker = `import { parentPort, workerData } from "node:worker_threads";
import { runCommand } from ${JSON.stringify(new URL("lib/cli.ts", scripts).pathname)};
import { registerLoopCommands } from ${JSON.stringify(new URL("lib/loop-commands.ts", scripts).pathname)};
import "./dispatch.mjs";

const spawn = Bun.spawn;
Bun.spawn = (command, options) => {
  const childOptions = Array.isArray(command) ? options : command;
  const isolated = {
    ...childOptions,
    cwd: childOptions?.cwd ?? workerData.directory,
    env: childOptions?.env ?? process.env,
  };
  return Array.isArray(command) ? spawn(command, isolated) : spawn(isolated);
};

const log = console.log;
const initialSession = process.env.OMP_SESSION_ID;
registerLoopCommands();
parentPort.on("message", async ({ action, session }) => {
  const output = [];
  process.env.OMP_SESSION_ID = session;
  process.exitCode = 0;
  console.log = (...parts) => output.push(parts.join(" "));
  try {
    await runCommand([action, "--config", workerData.configPath]);
    parentPort.postMessage({ code: process.exitCode, stdout: output.join("\\n") });
  } finally {
    console.log = log;
    process.env.OMP_SESSION_ID = initialSession;
    process.exitCode = 0;
  }
});
`;

beforeAll(async () => {
  writeFileSync(preload, dispatchFixture);
  writeFileSync(workerSource, lifecycleWorker);
  const result = await Bun.build({
    entrypoints: [cli, workerSource],
    target: "bun",
    format: "esm",
    outdir: bundleDirectory,
    naming: "[name].js",
  });
  if (!result.success)
    throw new Error(`Could not bundle lifecycle commands: ${result.logs.join("\n")}`);
});

test.each([false, true])(
  "a malformed config stops across processes (first notice fails: %s)",
  async (failNotice) => {
    const directory = makeDirectory();
    const configPath = join(directory, "owner-proxy.yaml");
    const ledger = join(directory, "ledger.md");
    const config = JSON.stringify({
      owner: { email: "owner@example.com", github: "example-owner" },
      model: "example-model",
      ledger,
      report_to: "dispatch://ALERTS-91",
      kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
    });
    const dispatchLog = join(directory, "dispatch.log");
    writeFileSync(
      join(directory, "envoy"),
      '#!/bin/sh\nprintf called >> "$PROXY_FIXTURE_envoy"\n',
      { mode: 0o700 }
    );
    const env = {
      ...process.env,
      ...bunCacheOff,
      PATH: `${directory}:${process.env.PATH}`,
      TMPDIR: directory,
      XDG_STATE_HOME: directory,
      ...attestDispatchFixture(directory, "http://127.0.0.1:32587"),
      PROXY_FIXTURE_dispatch: dispatchLog,
      PROXY_FIXTURE_envoy: join(directory, "envoy.log"),
      PROXY_FAIL_FIRST_NOTICE: failNotice ? "1" : "0",
    };
    async function wakeProcess() {
      const child = Bun.spawn(
        [
          process.execPath,
          "--no-env-file",
          "--preload",
          preload,
          bundledCli,
          "wake",
          "--config",
          configPath,
        ],
        {
          cwd: directory,
          env: { ...env, OMP_SESSION_ID: worker },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [exitCode, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (exitCode !== 0)
        throw new Error(stderr || stdout || `owner-proxy wake exited with ${exitCode}`);
      return JSON.parse(stdout);
    }
    const executor = new Worker(bundledWorker, {
      env: { ...env, OMP_SESSION_ID: parent },
      execArgv: [],
      workerData: { directory, configPath },
    });
    activeWorkers.add(executor);
    let workerError: Error | undefined;
    let rejectCommand: ((error: Error) => void) | undefined;
    executor.once("error", (error) => {
      workerError = error instanceof Error ? error : new Error(String(error));
      rejectCommand?.(workerError);
    });
    executor.once("exit", (code) => {
      activeWorkers.delete(executor);
      workerError ??= new Error(`Lifecycle worker exited with ${code}`);
      rejectCommand?.(workerError);
    });
    async function command(action: "start" | "wake" | "status", session = parent) {
      if (workerError) throw workerError;
      const { promise, resolve, reject } = Promise.withResolvers<{
        code: number;
        stdout: string;
      }>();
      rejectCommand = reject;
      executor.once("message", resolve);
      try {
        executor.postMessage({ action, session });
        const { code, stdout } = await promise;
        if (code !== 0) throw new Error(stdout || `owner-proxy ${action} exited with ${code}`);
        return JSON.parse(stdout);
      } finally {
        executor.off("message", resolve);
        rejectCommand = undefined;
      }
    }
    writeFileSync(configPath, config);
    expect(await command("start")).toMatchObject({ role: "owner-proxy-example-owner", grants: [] });
    writeFileSync(configPath, "owner: [\n");
    expect(await wakeProcess()).toMatchObject({
      stopped: true,
      error: expect.stringContaining("invalid YAML"),
    });
    const saved = readFileSync(ledger, "utf8");
    if (failNotice) {
      expect(saved).toContain('"delivery_pending":["owner"]');
      expect(saved).toContain('"owner_delivered":false');
      expect(
        readFileSync(dispatchLog, "utf8")
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line).method)
      ).toEqual(["POST", "GET"]);
    }
    expect(await wakeProcess()).toMatchObject({ stopped: true });
    const delivered = readFileSync(dispatchLog, "utf8");
    expect(await command("wake", worker)).toMatchObject({ stopped: true });
    expect(readFileSync(dispatchLog, "utf8")).toBe(delivered);
    const posts = delivered
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter(({ method }) => method === "POST");
    expect(posts).toHaveLength(failNotice ? 2 : 1);
    expect(posts[0]).toMatchObject({
      path: "/api/v1/issues/ALERTS-91/comments",
      key: expect.stringMatching(/^owner-proxy:[a-f0-9]{64}$/),
      body: {
        body: expect.stringContaining("invalid YAML"),
        actor: { kind: "session", id: worker },
      },
    });
    if (failNotice) expect(posts[1]).toEqual(posts[0]);
    expect(existsSync(join(directory, "envoy.log"))).toBe(false);
    const local = readFileSync(join(directory, "legion", "owner-proxy", "reports.jsonl"), "utf8");
    expect(
      local
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toMatchObject([
      { type: "report", failure: { type: "config_error" }, destination: "dispatch://ALERTS-91" },
    ]);
    writeFileSync(configPath, config);
    expect(await command("status")).toMatchObject({
      active: false,
      stopped: true,
      draining: false,
    });
    expect(await command("wake")).toMatchObject({ stopped: true, wake: null, work: [] });
    expect(readFileSync(dispatchLog, "utf8")).toBe(delivered);
    expect(await command("start")).toMatchObject({ role: "owner-proxy-example-owner" });
    expect(await command("status")).toMatchObject({ active: true, stopped: false });
  }
);
