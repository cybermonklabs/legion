import { existsSync } from "node:fs";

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

const proc = Bun.spawn([codexBin, "app-server", "--stdio"], {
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
const responses: Record<string, unknown> = {};
const stderrChunks: string[] = [];
let exited = false;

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
        const msg = JSON.parse(line);
        if (msg.id !== undefined) {
          responses[String(msg.id)] = msg;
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
    const { done, value } = await stderrReader.read();
    if (done) break;
    stderrChunks.push(new TextDecoder().decode(value));
  }
})();

proc.exited.then(() => {
  exited = true;
});

function send(msg: Record<string, unknown>): void {
  proc.stdin.write(`${JSON.stringify(msg)}\n`);
  proc.stdin.flush();
}

async function waitForResponse(id: number): Promise<unknown> {
  while (Date.now() < deadline) {
    if (responses[String(id)] !== undefined) return responses[String(id)];
    if (exited) return undefined;
    await new Promise((r) => setTimeout(r, 50));
  }
  return undefined;
}

function emit(result: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify({ ...result, stderr: stderrChunks.join("") })}\n`);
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

  const initResp = await waitForResponse(1);
  if (!initResp) {
    throw new Error(exited ? "codex exited before initialize response" : "initialize timed out");
  }

  send({
    jsonrpc: "2.0",
    id: 2,
    method: "thread/start",
    params: { ephemeral: true },
  });

  const threadResp = await waitForResponse(2);
  if (!threadResp) {
    throw new Error(
      exited ? "codex exited before thread/start response" : "thread/start timed out"
    );
  }

  const missing: string[] = [];
  for (const filePath of expectedFiles) {
    while (Date.now() < deadline) {
      if (existsSync(filePath)) break;
      if (exited) break;
      await new Promise((r) => setTimeout(r, 50));
    }
    if (!existsSync(filePath)) {
      missing.push(filePath);
    }
  }

  emit({
    codexPid,
    initResponse: initResp,
    threadResponse: threadResp,
    missingFiles: missing.length > 0 ? missing : undefined,
    responses,
  });
} catch (error) {
  emit({
    codexPid,
    error: error instanceof Error ? error.message : String(error),
    responses,
  });
} finally {
  proc.kill();
  await proc.exited;
  await Promise.allSettled([readLoop, stderrLoop]);
}
