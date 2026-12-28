import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiError } from "../../src/client";
import { startHostAbiServer, type HostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const FIXTURE = join(import.meta.dir, "..", "fixtures", "client-call.ts");

describe("mixed major versions", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "host-abi-major-"));
  const SESSION = "major-test-session";
  const SERVER_MAJOR = HOST_ABI_MAJOR;
  const WRONG_MAJOR = HOST_ABI_MAJOR + 1;

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir,
    });
    server.onMethod("ping", async () => "pong");
    server.register({
      session: SESSION,
      major: SERVER_MAJOR,
      capabilities: ["publish"],
    });
  });

  afterAll(async () => {
    await server.stop();
  });

  test("matching major succeeds", async () => {
    const result = await callFromChild(server.socketPath, SESSION, {
      HOST_ABI_MAJOR: String(SERVER_MAJOR),
    });
    expect(result.ok).toBe(true);
    expect(result.result).toBe("pong");
  });

  test("wrong major is refused with both majors named", async () => {
    const result = await callFromChild(server.socketPath, SESSION, {
      HOST_ABI_MAJOR: String(WRONG_MAJOR),
    });
    expect(result.ok).toBe(false);
    expect(result.code).toBe("MAJOR_MISMATCH");
    expect(result.error).toContain(String(SERVER_MAJOR));
    expect(result.error).toContain(String(WRONG_MAJOR));
  });

  test("in-process client with wrong major is refused", async () => {
    const client = new HostAbiClient({
      socketPath: server.socketPath,
      major: WRONG_MAJOR,
    });
    try {
      await client.call("ping", SESSION);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      const e = error as HostAbiError;
      expect(e.code).toBe("MAJOR_MISMATCH");
      expect(e.message).toContain(String(SERVER_MAJOR));
      expect(e.message).toContain(String(WRONG_MAJOR));
    }
  });

  test("major 0 sent by caller is refused", async () => {
    const result = await callFromChild(server.socketPath, SESSION, {
      HOST_ABI_MAJOR: "0",
    });
    expect(result.ok).toBe(false);
    expect(result.code).toBe("MAJOR_MISMATCH");
    expect(result.error).toContain(String(SERVER_MAJOR));
    expect(result.error).toContain("0");
  });

  test("very large major is refused with both named", async () => {
    const bigMajor = 999;
    const result = await callFromChild(server.socketPath, SESSION, {
      HOST_ABI_MAJOR: String(bigMajor),
    });
    expect(result.ok).toBe(false);
    expect(result.code).toBe("MAJOR_MISMATCH");
    expect(result.error).toContain(String(SERVER_MAJOR));
    expect(result.error).toContain(String(bigMajor));
  });

  test("session registered at different major is refused", async () => {
    const MIXED_SESSION = "mixed-session";
    server.register({
      session: MIXED_SESSION,
      major: 42,
      capabilities: [],
    });
    const result = await callFromChild(server.socketPath, MIXED_SESSION, {
      HOST_ABI_MAJOR: String(HOST_ABI_MAJOR),
    });
    expect(result.ok).toBe(false);
    expect(result.code).toBe("MAJOR_MISMATCH");
    expect(result.error).toContain("42");
    expect(result.error).toContain(String(HOST_ABI_MAJOR));
    server.unregister(MIXED_SESSION);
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
