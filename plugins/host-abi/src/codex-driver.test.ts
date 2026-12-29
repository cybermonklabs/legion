import { afterEach, describe, expect, test } from "bun:test";
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { processExists } from "./peer-check";

const DRIVER = join(import.meta.dir, "..", "test", "fixtures", "codex-driver.ts");

interface DriverResult {
  codexPid: number;
  initResponse?: unknown;
  threadResponse?: unknown;
  missingFiles?: string[];
  error?: string;
  rpcError?: { code: number; message: string };
}

function writeFake(
  dir: string,
  behavior: {
    responses?: Record<string, unknown>;
    files?: Record<string, string>;
    exitEarly?: boolean;
    fileDelayMs?: number;
    spawnChild?: { pidFile: string };
    exitCode?: number;
    stderrBytes?: number;
    defaultSignal?: boolean;
    selfKill?: string;
  }
): string {
  const binPath = join(dir, "fake-codex");
  const responseMap = behavior.responses ?? {};
  const filesToWrite = behavior.files ?? {};
  const exitEarly = behavior.exitEarly ?? false;
  const fileDelayMs = behavior.fileDelayMs ?? 0;
  const spawnChild = behavior.spawnChild ? JSON.stringify(behavior.spawnChild) : "null";
  const exitCode = behavior.exitCode ?? 0;
  const stderrBytes = behavior.stderrBytes ?? 0;
  const defaultSignal = behavior.defaultSignal ?? false;
  const selfKill = behavior.selfKill ?? "";

  const script = `#!/usr/bin/env bun
import { writeFileSync, mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { spawn } from "node:child_process";

const responses = ${JSON.stringify(responseMap)};
const filesToWrite = ${JSON.stringify(filesToWrite)};
const spawnChild = ${spawnChild};
const stderrBytes = ${JSON.stringify(stderrBytes)};
const exitCode = ${JSON.stringify(exitCode)};
const selfKill = ${JSON.stringify(selfKill)};

if (stderrBytes > 0) {
  const chunk = "x".repeat(Math.min(stderrBytes, 8192));
  let written = 0;
  while (written < stderrBytes) {
    const remaining = stderrBytes - written;
    process.stderr.write(remaining >= chunk.length ? chunk : chunk.slice(0, remaining));
    written += Math.min(chunk.length, remaining);
  }
}

if (${JSON.stringify(exitEarly)}) {
  process.exit(exitCode);
}

let childProc;
if (spawnChild) {
  childProc = spawn("sleep", ["60"], { stdio: "ignore", detached: false });
  mkdirSync(dirname(spawnChild.pidFile), { recursive: true });
  writeFileSync(spawnChild.pidFile, String(childProc.pid));
  childProc.unref();
}

if (!${JSON.stringify(defaultSignal)}) {
  process.on("SIGTERM", () => {
    if (childProc) {
      childProc.kill("SIGTERM");
      childProc.on("exit", () => process.exit(exitCode));
    } else {
      process.exit(exitCode);
    }
  });
}

let responded = 0;
let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buffer += chunk;
  let nl = buffer.indexOf("\\n");
  while (nl >= 0) {
    const line = buffer.slice(0, nl).trim();
    buffer = buffer.slice(nl + 1);
    if (line.length > 0) {
      try {
        const msg = JSON.parse(line);
        const id = String(msg.id);
        if (responses[id] !== undefined) {
          process.stdout.write(JSON.stringify(responses[id]) + "\\n");
          responded++;
          if (id === "2" && Object.keys(filesToWrite).length > 0) {
            const writeFiles = () => {
              for (const [path, content] of Object.entries(filesToWrite)) {
                mkdirSync(dirname(path), { recursive: true });
                writeFileSync(path, content);
              }
            };
            if (${JSON.stringify(fileDelayMs)} > 0) {
              setTimeout(writeFiles, ${JSON.stringify(fileDelayMs)});
            } else {
              writeFiles();
            }
          }
          if (responded >= Object.keys(responses).length) {
            if (selfKill) {
              process.kill(process.pid, selfKill);
            } else if (exitCode !== 0) {
              process.exit(exitCode);
            }
          }
        }
      } catch {}
    }
    nl = buffer.indexOf("\\n");
  }
});
process.stdin.resume();
`;
  writeFileSync(binPath, script);
  chmodSync(binPath, 0o755);
  return binPath;
}

interface DriverRun {
  result: DriverResult;
  exitCode: number;
  stderr: string;
}

async function runDriver(env: Record<string, string>): Promise<DriverResult> {
  const run = await runDriverFull(env);
  return run.result;
}

async function runDriverFull(env: Record<string, string>): Promise<DriverRun> {
  const proc = Bun.spawn(["bun", "run", DRIVER], {
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });

  const [output, stderr] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr as ReadableStream).text(),
  ]);
  const exitCode = await proc.exited;

  return {
    result: JSON.parse(output.trim()) as DriverResult,
    exitCode,
    stderr,
  };
}
let tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = mkdtempSync(join(tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of tempDirs) {
    rmSync(dir, { recursive: true, force: true });
  }
  tempDirs = [];
});

describe("codex-driver", () => {
  test("succeeds with valid responses and expected files", async () => {
    const workDir = makeTempDir("driver-ok-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "envoy-info.json");
    const fileB = join(workDir, "dispatch-result.json");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "thread-abc", path: "/tmp/t" } } },
      },
      files: {
        [fileA]: JSON.stringify({ pid: 1, ppid: 2 }),
        [fileB]: JSON.stringify({ pid: 3, ppid: 2 }),
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "3000",
      CODEX_DRIVER_EXPECTED_FILES: [fileA, fileB].join(","),
    });

    expect(result.error).toBeUndefined();
    expect(result.codexPid).toBeGreaterThan(0);
    expect(result.missingFiles).toBeUndefined();
    const initResp = result.initResponse as { result: Record<string, unknown> };
    expect(initResp.result).toEqual({});
    const threadResp = result.threadResponse as {
      result: { thread: { id: string; path: string } };
    };
    expect(threadResp.result.thread.id).toBe("thread-abc");
    expect(threadResp.result.thread.path).toBe("/tmp/t");
  });

  test("rejects initialize error response", async () => {
    const workDir = makeTempDir("driver-initerr-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": {
          jsonrpc: "2.0",
          id: 1,
          error: { code: -32600, message: "invalid request" },
        },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("server error");
    expect(result.error).toContain("-32600");
    expect(result.rpcError).toBeDefined();
    expect(result.rpcError?.code).toBe(-32600);
  });

  test("rejects initialize with non-object result", async () => {
    const workDir = makeTempDir("driver-initbad-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: "ok" },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("not an object");
  });

  test("rejects initialize with null result", async () => {
    const workDir = makeTempDir("driver-initnull-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: null },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("not an object");
  });

  test("rejects initialize with undefined result", async () => {
    const workDir = makeTempDir("driver-initundef-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1 },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("not an object");
  });

  test("rejects initialize with array result", async () => {
    const workDir = makeTempDir("driver-initarr-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: [1, 2, 3] },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("initialize");
    expect(result.error).toContain("not an object");
  });

  test("rejects thread/start error response", async () => {
    const workDir = makeTempDir("driver-threaderr-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": {
          jsonrpc: "2.0",
          id: 2,
          error: { code: -32001, message: "thread creation failed" },
        },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("server error");
    expect(result.rpcError?.code).toBe(-32001);
  });

  test("rejects thread/start with null result", async () => {
    const workDir = makeTempDir("driver-nullthread-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: null },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("not an object");
  });

  test("rejects thread/start with missing thread.id", async () => {
    const workDir = makeTempDir("driver-noid-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { path: "/tmp/t" } } },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("thread.id");
  });

  test("rejects thread/start with empty result object", async () => {
    const workDir = makeTempDir("driver-emptythread-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: {} },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("thread/start");
    expect(result.error).toContain("missing thread");
  });

  test("reports early exit", async () => {
    const workDir = makeTempDir("driver-exit-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, { exitEarly: true });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toContain("exited");
  });

  test("reports missing files when not written", async () => {
    const workDir = makeTempDir("driver-nofiles-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "sub", "envoy-info.json");
    const fileB = join(workDir, "sub", "dispatch-result.json");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "1000",
      CODEX_DRIVER_EXPECTED_FILES: [fileA, fileB].join(","),
    });

    expect(result.error).toBeUndefined();
    expect(result.missingFiles).toBeDefined();
    expect(result.missingFiles).toContain(fileA);
    expect(result.missingFiles).toContain(fileB);
  });

  test("waits for files written after a delay", async () => {
    const workDir = makeTempDir("driver-delayed-");
    const codexHome = makeTempDir("driver-home-");
    const fileA = join(workDir, "envoy-info.json");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      files: {
        [fileA]: JSON.stringify({ delayed: true }),
      },
      fileDelayMs: 200,
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "3000",
      CODEX_DRIVER_EXPECTED_FILES: fileA,
    });

    expect(result.error).toBeUndefined();
    expect(result.missingFiles).toBeUndefined();
    expect(existsSync(fileA)).toBe(true);
  });

  test("does not expose stderr in output", async () => {
    const workDir = makeTempDir("driver-stderr-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
    });

    const result = await runDriver({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(result.error).toBeUndefined();
    expect("stderr" in result).toBe(false);
  });

  test("driver exits cleanly and direct child is gone", async () => {
    const workDir = makeTempDir("driver-childgone-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.result.codexPid).toBeGreaterThan(0);
    expect(processExists(run.result.codexPid)).toBe(false);
  });

  test("SIGTERM teardown with default signal handling exits cleanly", async () => {
    const workDir = makeTempDir("driver-defaultsig-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      defaultSignal: true,
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.result.codexPid).toBeGreaterThan(0);
    expect(run.exitCode).toBe(0);
    expect(processExists(run.result.codexPid)).toBe(false);
  });

  test("driver kills direct child and its descendant exits", async () => {
    const workDir = makeTempDir("driver-descendant-");
    const codexHome = makeTempDir("driver-home-");
    const childPidFile = join(workDir, "child.pid");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      spawnChild: { pidFile: childPidFile },
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.result.codexPid).toBeGreaterThan(0);
    expect(existsSync(childPidFile)).toBe(true);
    const childPid = Number(readFileSync(childPidFile, "utf8").trim());
    expect(childPid).toBeGreaterThan(0);
    expect(processExists(run.result.codexPid)).toBe(false);
    expect(processExists(childPid)).toBe(false);
  });

  test("nonzero exit after valid output is visible in exit code", async () => {
    const workDir = makeTempDir("driver-exitcode-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      exitCode: 1,
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.exitCode).not.toBe(0);
  });

  test("large stderr before stdout does not block output", async () => {
    const workDir = makeTempDir("driver-bigstderr-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      stderrBytes: 128 * 1024,
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "3000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.result.codexPid).toBeGreaterThan(0);
    expect(run.exitCode).toBe(0);
  });

  test("unexpected signal death is not hidden by exitCode null", async () => {
    const workDir = makeTempDir("driver-sigkill-");
    const codexHome = makeTempDir("driver-home-");

    const fakeBin = writeFake(workDir, {
      responses: {
        "1": { jsonrpc: "2.0", id: 1, result: {} },
        "2": { jsonrpc: "2.0", id: 2, result: { thread: { id: "t-1", path: "/tmp/t" } } },
      },
      selfKill: "SIGKILL",
    });

    const run = await runDriverFull({
      CODEX_BIN: fakeBin,
      CODEX_HOME: codexHome,
      CODEX_DRIVER_TIMEOUT_MS: "2000",
    });

    expect(run.result.error).toBeUndefined();
    expect(run.exitCode).not.toBe(0);
  });
});
