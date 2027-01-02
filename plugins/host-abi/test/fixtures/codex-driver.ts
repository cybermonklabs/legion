import { existsSync } from "node:fs";
import { waitForFile } from "./wait-for-file";

const codexBin = process.env.CODEX_BIN;
if (!codexBin || !existsSync(codexBin)) {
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

const proc = Bun.spawn([codexBin, "app-server", "--stdio", "--disable", "shell_snapshot"], {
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
  for (const [, w] of responseWaiters) w();
  responseWaiters.clear();
});

function send(msg: Record<string, unknown>): void {
  proc.stdin.write(`${JSON.stringify(msg)}\n`);
  proc.stdin.flush();
}

class DriverError extends Error {
  constructor(
    message: string,
    public readonly rpcError?: JsonRpcResponse["error"]
  ) {
    super(message);
  }
}

function checkResponse(id: number, label: string): { found: true; result: unknown } | undefined {
  const key = String(id);
  const resp = responses.get(key);
  if (!resp) return undefined;
  if (resp.error) {
    throw new DriverError(
      `${label}: server error ${resp.error.code}: ${resp.error.message}`,
      resp.error
    );
  }
  return { found: true, result: resp.result };
}

async function expectResponse(id: number, label: string): Promise<unknown> {
  const immediate = checkResponse(id, label);
  if (immediate) return immediate.result;

  return new Promise<unknown>((resolve, reject) => {
    const key = String(id);
    let timer: ReturnType<typeof setTimeout> | undefined;

    const trySettle = () => {
      try {
        const checked = checkResponse(id, label);
        if (checked) {
          resolve(checked.result);
          return true;
        }
      } catch (err) {
        reject(err);
        return true;
      }
      return false;
    };

    const onWake = () => {
      if (timer) {
        clearTimeout(timer);
        timer = undefined;
      }
      responseWaiters.delete(key);
      if (trySettle()) return;
      void readLoop.then(() => {
        if (trySettle()) return;
        reject(new DriverError(`${label}: codex exited before responding`));
      });
    };

    responseWaiters.set(key, onWake);

    timer = setTimeout(
      () => {
        timer = undefined;
        responseWaiters.delete(key);
        reject(new DriverError(`${label}: timed out after ${timeoutMs}ms`));
      },
      Math.max(0, deadline - Date.now())
    );
  });
}

function emit(result: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(result)}\n`);
}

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

  const initResult = await expectResponse(1, "initialize");
  if (
    initResult === null ||
    initResult === undefined ||
    typeof initResult !== "object" ||
    Array.isArray(initResult)
  ) {
    throw new DriverError("initialize: result is not an object");
  }

  send({
    jsonrpc: "2.0",
    id: 2,
    method: "thread/start",
    params: { ephemeral: true },
  });

  const threadResult = await expectResponse(2, "thread/start");
  if (
    threadResult === null ||
    threadResult === undefined ||
    typeof threadResult !== "object" ||
    Array.isArray(threadResult)
  ) {
    throw new DriverError("thread/start: result is not an object");
  }
  const thread = (threadResult as Record<string, unknown>).thread;
  if (thread === null || thread === undefined || typeof thread !== "object") {
    throw new DriverError("thread/start: missing thread in result");
  }
  const threadId = (thread as Record<string, unknown>).id;
  if (typeof threadId !== "string" || threadId.length === 0) {
    throw new DriverError("thread/start: missing thread.id in result");
  }

  const ac = new AbortController();
  proc.exited.then(() => ac.abort());
  const missing: string[] = [];
  for (const filePath of expectedFiles) {
    const found = await waitForFile(filePath, deadline, ac.signal);
    if (!found) missing.push(filePath);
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
  if (proc.exitCode !== null && proc.exitCode !== 0) {
    process.exit(proc.exitCode);
  }
  if (proc.exitCode === null && proc.signalCode !== "SIGTERM") {
    process.exit(1);
  }
}
