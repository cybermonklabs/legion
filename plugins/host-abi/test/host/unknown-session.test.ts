import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiError } from "../../src/client";
import { startHostAbiServer, type HostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const FIXTURE = join(import.meta.dir, "..", "fixtures", "client-call.ts");

describe("unknown session", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "host-abi-unknown-"));
  const REGISTERED = "registered-session";

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });
    server.onMethod("ping", async () => "pong");
    server.register({
      session: REGISTERED,
      major: HOST_ABI_MAJOR,
      capabilities: ["publish"],
    });
  });

  afterAll(async () => {
    await server.stop();
  });

  test("registered session succeeds", async () => {
    const result = await callFromChild(server.socketPath, REGISTERED);
    expect(result.ok).toBe(true);
    expect(result.result).toBe("pong");
  });

  test("unregistered session is refused with its name", async () => {
    const result = await callFromChild(server.socketPath, "ghost-session");
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNKNOWN_SESSION");
    expect(result.error).toContain("ghost-session");
    expect(result.error).toContain("not registered");
  });

  test("empty session name is refused", async () => {
    const result = await callFromChild(server.socketPath, "");
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNKNOWN_SESSION");
  });

  test("in-process client gets HostAbiError for unknown session", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    try {
      await client.call("ping", "not-here");
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      const e = error as HostAbiError;
      expect(e.code).toBe("UNKNOWN_SESSION");
      expect(e.message).toContain("not-here");
    }
  });

  test("session unregistered after registration is refused", async () => {
    const TEMP = "temp-session";
    server.register({
      session: TEMP,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    const before = await callFromChild(server.socketPath, TEMP);
    expect(before.ok).toBe(true);

    server.unregister(TEMP);

    const after = await callFromChild(server.socketPath, TEMP);
    expect(after.ok).toBe(false);
    expect(after.code).toBe("UNKNOWN_SESSION");
    expect(after.error).toContain(TEMP);
  });

  test("Codex thread ID as session key works when registered", async () => {
    const THREAD = "thread-abc123";
    server.register({
      session: THREAD,
      major: HOST_ABI_MAJOR,
      capabilities: ["dispatch"],
    });
    const result = await callFromChild(server.socketPath, THREAD);
    expect(result.ok).toBe(true);
    server.unregister(THREAD);
  });

  test("unregistered Codex thread ID is refused", async () => {
    const result = await callFromChild(server.socketPath, "thread-unknown");
    expect(result.ok).toBe(false);
    expect(result.code).toBe("UNKNOWN_SESSION");
    expect(result.error).toContain("thread-unknown");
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
