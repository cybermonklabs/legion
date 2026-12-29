import { existsSync, type FSWatcher, watch } from "node:fs";
import { basename, dirname } from "node:path";

const cmdOverride = process.env.CODEX_DRIVER_CMD;

const codexBin = process.env.CODEX_BIN;
if (!cmdOverride && (!codexBin || !existsSync(codexBin))) {
  process.stdout.write(
    `${JSON.stringify({ error: `CODEX_BIN missing or not found: ${codexBin}` })}\n`
  );
  process.exit(1);
}

const codexHome = process.env.CODEX_HOME;
if (!codexHome) {
  process.stdout.write(`${JSON.stringify({ error: "CODEX_HOME required" })}\n`);
  process.exit(1);
}

const timeoutMs = Number(process.env.CODEX_DRIVER_TIMEOUT_MS ?? "4000");
const expectedFiles = (process.env.CODEX_DRIVER_EXPECTED_FILES ?? "").split(",").filter(Boolean);
const deadline = Date.now() + timeoutMs;

const spawnCmd: string[] = cmdOverride
  ? cmdOverride.split(",")
  : [codexBin ?? "", "app-server", "--stdio"];

const proc = Bun.spawn(spawnCmd, {
  env: {
    ...process.env,
    CODEX_HOME: codexHome,
    OPENAI_API_KEY: process.env.OPENAI_API_KEY ?? "sk-test-fixture",
  },
  stdin: "pipe",
  stdout: "pipe",
  stderr: "pipe",
});

const codexPid = proc.pid;

/* ── response handling ──────────────────────────────────────────────── */

interface JsonRpcResponse {
  id: number | string;
  result?: unknown;
  error?: { code: number; message: string; data?: unknown };
}

const responses = new Map<string, JsonRpcResponse>();
const responseWaiters = new Map<string, () => void>();

const decoder = new TextDecoder();
let stdoutBuf = "";

function processStdout(chunk: string): void {
  stdoutBuf += chunk;
  let nl = stdoutBuf.indexOf("\n");
  while (nl >= 0) {
    const line = stdoutBuf.slice(0, nl).trim();
    stdoutBuf = stdoutBuf.slice(nl + 1);
    if (line.length > 0) {
      try {
        const msg = JSON.parse(line) as JsonRpcResponse;
        if (msg.id !== undefined) {
          const key = String(msg.id);
          responses.set(key, msg);
          const waiter = responseWaiters.get(key);
          if (waiter) {
            responseWaiters.delete(key);
            waiter();
          }
        }
      } catch {}
    }
    nl = stdoutBuf.indexOf("\n");
  }
}

/* ── stream readers ─────────────────────────────────────────────────── */

let exited = false;
const exitWaiters: Array<() => void> = [];

const stdoutReader = proc.stdout.getReader();
const readLoop = (async () => {
  while (true) {
    const { done, value } = await stdoutReader.read();
    if (done) break;
    processStdout(decoder.decode(value));
  }
})();

const stderrReader = (proc.stderr as ReadableStream<Uint8Array>).getReader();
const stderrLoop = (async () => {
  while (true) {
    const { done } = await stderrReader.read();
    if (done) break;
  }
})();

proc.exited.then(() => {
  exited = true;
  for (const w of exitWaiters) w();
  exitWaiters.length = 0;
  // wake any pending response waiters
  for (const [, w] of responseWaiters) w();
  responseWaiters.clear();
});

/* ── helpers ────────────────────────────────────────────────────────── */

function send(msg: Record<string, unknown>): void {
  proc.stdin.write(`${JSON.stringify(msg)}\n`);
  proc.stdin.flush();
}

function remainingMs(): number {
  return Math.max(0, deadline - Date.now());
}

class DriverError extends Error {
  constructor(
    message: string,
    public readonly rpcError?: JsonRpcResponse["error"]
  ) {
    super(message);
  }
}

/**
 * Wait for a JSON-RPC response by id and validate it.
 * Returns the result field on success.
 * Throws on timeout, early exit, or JSON-RPC error response.
 */
async function expectResponse(id: number, label: string): Promise<unknown> {
  // Check if response already arrived
  const existing = responses.get(String(id));
  if (existing) {
    if (existing.error) {
      throw new DriverError(
        `${label}: server error ${existing.error.code}: ${existing.error.message}`,
        existing.error
      );
    }
    return existing.result;
  }

  // Event-driven wait: resolve when processStdout stores response or process exits
  while (Date.now() < deadline) {
    if (exited && !responses.has(String(id))) {
      throw new DriverError(`${label}: codex exited before responding`);
    }
    const resp = responses.get(String(id));
    if (resp) {
      if (resp.error) {
        throw new DriverError(
          `${label}: server error ${resp.error.code}: ${resp.error.message}`,
          resp.error
        );
      }
      return resp.result;
    }
    // Wait for either the response or a timeout
    await new Promise<void>((resolve) => {
      const key = String(id);
      let timer: ReturnType<typeof setTimeout> | undefined;
      const done = () => {
        clearTimeout(timer);
        responseWaiters.delete(key);
        resolve();
      };
      responseWaiters.set(key, done);
      timer = setTimeout(done, Math.min(remainingMs(), 200));
    });
  }

  throw new DriverError(`${label}: timed out after ${timeoutMs}ms`);
}

/**
 * Wait for a file to appear using fs.watch with an initial check.
 * Handles already-written files and partial writes.
 */
async function waitForFile(filePath: string): Promise<void> {
  // Initial check: file may already exist
  if (existsSync(filePath)) return;

  const dir = dirname(filePath);
  const base = basename(filePath);

  // The directory might not exist yet; wait for it
  while (!existsSync(dir) && Date.now() < deadline && !exited) {
    await new Promise<void>((resolve) => {
      const t = setTimeout(resolve, 50);
      if (exited) {
        clearTimeout(t);
        resolve();
      }
    });
  }
  if (!existsSync(dir)) return;

  // Recheck after directory appeared
  if (existsSync(filePath)) return;

  return new Promise<void>((resolve) => {
    let watcher: FSWatcher | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const cleanup = () => {
      if (watcher) {
        watcher.close();
        watcher = undefined;
      }
      if (timer) {
        clearTimeout(timer);
        timer = undefined;
      }
      resolve();
    };

    watcher = watch(dir, (_, filename) => {
      if (filename === base && existsSync(filePath)) {
        cleanup();
      }
    });
    watcher.on("error", cleanup);

    // Also register for exit notification
    exitWaiters.push(cleanup);

    // Deadline fallback
    timer = setTimeout(cleanup, remainingMs());

    // Post-watch read: file may have appeared between our check and watch setup
    if (existsSync(filePath)) {
      cleanup();
    }
  });
}

function emit(result: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(result)}\n`);
}

/* ── main sequence ──────────────────────────────────────────────────── */

try {
  send({
    jsonrpc: "2.0",
    id: 1,
    method: "initialize",
    params: {
      clientInfo: {
        name: "host-abi-test",
        title: null,
        version: "0.0.1",
      },
      capabilities: {
        experimentalApi: false,
        requestAttestation: false,
      },
    },
  });

  await expectResponse(1, "initialize");

  send({
    jsonrpc: "2.0",
    id: 2,
    method: "thread/start",
    params: { ephemeral: true },
  });

  const threadResult = await expectResponse(2, "thread/start");

  if (threadResult === null || threadResult === undefined) {
    throw new DriverError("thread/start: response has no result");
  }

  // Wait for expected files via fs.watch
  const missing: string[] = [];
  for (const filePath of expectedFiles) {
    await waitForFile(filePath);
    if (!existsSync(filePath)) {
      missing.push(filePath);
    }
  }

  emit({
    codexPid,
    initResponse: responses.get("1"),
    threadResponse: responses.get("2"),
    missingFiles: missing.length > 0 ? missing : undefined,
  });
} catch (error) {
  const driverError = error instanceof DriverError ? error : undefined;
  emit({
    codexPid,
    error: error instanceof Error ? error.message : String(error),
    rpcError: driverError?.rpcError,
  });
} finally {
  proc.kill();
  await proc.exited;
  await Promise.allSettled([readLoop, stderrLoop]);
}
