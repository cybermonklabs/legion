import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startHostAbiServer, type HostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const FIXTURE = join(import.meta.dir, "..", "fixtures", "client-call.ts");

describe("one-connection", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "host-abi-one-conn-"));
  const SESSION_A = "one-conn-session-a";
  const SESSION_B = "one-conn-session-b";

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });
    server.onMethod("ping", async () => "pong");
    server.register({
      session: SESSION_A,
      major: HOST_ABI_MAJOR,
      capabilities: ["publish", "subscribe"],
    });
    server.register({
      session: SESSION_B,
      major: HOST_ABI_MAJOR,
      capabilities: ["publish", "subscribe"],
    });
  });

  afterAll(async () => {
    await server.stop();
  });

  test("session A reaches the server from a child process", async () => {
    const result = await callFromChild(server.socketPath, SESSION_A);
    expect(result.ok).toBe(true);
    expect(result.result).toBe("pong");
  });

  test("session B reaches the server from a child process", async () => {
    const result = await callFromChild(server.socketPath, SESSION_B);
    expect(result.ok).toBe(true);
    expect(result.result).toBe("pong");
  });

  test("two sessions connect independently", async () => {
    const [a, b] = await Promise.all([
      callFromChild(server.socketPath, SESSION_A),
      callFromChild(server.socketPath, SESSION_B),
    ]);
    expect(a.ok).toBe(true);
    expect(b.ok).toBe(true);
    expect(a.result).toBe("pong");
    expect(b.result).toBe("pong");
  });

  test("two calls from one session both succeed", async () => {
    const [first, second] = await Promise.all([
      callFromChild(server.socketPath, SESSION_A),
      callFromChild(server.socketPath, SESSION_A),
    ]);
    expect(first.ok).toBe(true);
    expect(second.ok).toBe(true);
  });
});

async function callFromChild(
  socketPath: string,
  session: string,
  extra?: Record<string, string>,
): Promise<{ ok: boolean; result?: unknown; error?: string; code?: string }> {
  const proc = Bun.spawn(["bun", "run", FIXTURE], {
    env: {
      ...process.env,
      HOST_ABI_SOCKET: socketPath,
      HOST_ABI_SESSION: session,
      ...extra,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const text = await new Response(proc.stdout).text();
  await proc.exited;
  return JSON.parse(text);
}
