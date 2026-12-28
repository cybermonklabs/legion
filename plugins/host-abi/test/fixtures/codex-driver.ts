import { existsSync } from "node:fs";

const codexBin = process.env["CODEX_BIN"];
if (!codexBin || !existsSync(codexBin)) {
  process.stdout.write(
    JSON.stringify({ error: `CODEX_BIN missing or not found: ${codexBin}` }) +
      "\n",
  );
  process.exit(1);
}

const codexHome = process.env["CODEX_HOME"];
if (!codexHome) {
  process.stdout.write(
    JSON.stringify({ error: "CODEX_HOME required" }) + "\n",
  );
  process.exit(1);
}

const timeoutMs = Number(
  process.env["CODEX_DRIVER_TIMEOUT_MS"] ?? "15000",
);

const proc = Bun.spawn([codexBin, "app-server", "--stdio"], {
  env: {
    ...process.env,
    CODEX_HOME: codexHome,
    OPENAI_API_KEY: process.env["OPENAI_API_KEY"] ?? "sk-test-fixture",
  },
  stdin: "pipe",
  stdout: "pipe",
  stderr: "pipe",
});

const codexPid = proc.pid;
const responses: Record<string, unknown> = {};

const decoder = new TextDecoder();
let stdoutBuf = "";

function processStdout(chunk: string): void {
  stdoutBuf += chunk;
  let nl: number;
  while ((nl = stdoutBuf.indexOf("\n")) >= 0) {
    const line = stdoutBuf.slice(0, nl).trim();
    stdoutBuf = stdoutBuf.slice(nl + 1);
    if (line.length === 0) continue;
    try {
      const msg = JSON.parse(line);
      if (msg.id !== undefined) {
        responses[String(msg.id)] = msg;
      }
    } catch {
    }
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

function send(msg: Record<string, unknown>): void {
  proc.stdin.write(JSON.stringify(msg) + "\n");
  proc.stdin.flush();
}

async function waitForResponse(
  id: number,
  maxWaitMs: number,
): Promise<unknown> {
  const start = Date.now();
  while (Date.now() - start < maxWaitMs) {
    if (responses[String(id)] !== undefined) return responses[String(id)];
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 100);
    await promise;
  }
  return undefined;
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

  const initResp = await waitForResponse(1, 5000);
  if (!initResp) {
    throw new Error("initialize timed out");
  }

  send({
    jsonrpc: "2.0",
    id: 2,
    method: "thread/start",
    params: { ephemeral: true },
  });

  const threadResp = await waitForResponse(2, 5000);

  const { promise: waitPromise, resolve: waitResolve } =
    Promise.withResolvers<void>();
  setTimeout(waitResolve, 5000);
  await waitPromise;

  process.stdout.write(
    JSON.stringify({
      codexPid,
      initResponse: initResp,
      threadResponse: threadResp,
      responses,
    }) + "\n",
  );
} catch (error) {
  process.stdout.write(
    JSON.stringify({
      codexPid,
      error: error instanceof Error ? error.message : String(error),
      responses,
    }) + "\n",
  );
} finally {
  proc.kill();
  await proc.exited;
}
