import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import type { Subprocess } from "bun";
import { mkdtempSync } from "node:fs";
import { createConnection } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiError } from "../../src/client";
import { startHostAbiServer, type HostAbiServer } from "../../src/server";
import { HOST_ABI_MAJOR } from "../../src/types";

const FIXTURE = join(import.meta.dir, "..", "fixtures", "client-call.ts");

/** Read the first line from a ReadableStream without consuming the rest. */
async function readFirstLine(stream: ReadableStream<Uint8Array>): Promise<string> {
  const reader = stream.getReader();
  let text = "";
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      text += new TextDecoder().decode(value);
      const nl = text.indexOf("\n");
      if (nl >= 0) return text.slice(0, nl);
    }
  } finally {
    reader.releaseLock();
  }
  return text;
}

describe("caller validation (SO_PEERCRED)", () => {
  const SESSION = "caller-test-session";

  describe("authorized caller", () => {
    let server: HostAbiServer;
    const socketDir = mkdtempSync(join(tmpdir(), "host-abi-caller-auth-"));

    beforeAll(async () => {
      server = await startHostAbiServer({
        hostPid: process.pid,
        socketDir,
      });
      server.onMethod("ping", async () => "pong");
      server.register({
        session: SESSION,
        major: HOST_ABI_MAJOR,
        capabilities: [],
      });
    });

    afterAll(async () => {
      await server.stop();
    });

    test("child process of the host is accepted", async () => {
      const result = await callFromChild(server.socketPath, SESSION);
      expect(result.ok).toBe(true);
      expect(result.result).toBe("pong");
    });
  });

  describe("unauthorized caller (real foreign host)", () => {
    // Start a real foreign host process so the host PID is genuine.
    // Our test process and its children are NOT descendants of the foreign host.
    let server: HostAbiServer;
    let foreignHost: Subprocess;
    const socketDir = mkdtempSync(join(tmpdir(), "host-abi-caller-unauth-"));
    const PARENT_FIXTURE = join(import.meta.dir, "..", "fixtures", "parent-host.ts");

    beforeAll(async () => {
      // Start a real host process whose PID we will use.
      foreignHost = Bun.spawn(["bun", "run", PARENT_FIXTURE], {
        env: {
          ...process.env,
          HOST_ABI_DIR: mkdtempSync(join(tmpdir(), "host-abi-foreign-pid-")),
          HOST_ABI_SESSION: SESSION,
        },
        stdout: "pipe",
        stderr: "pipe",
        stdin: "pipe",
      });
      const infoText = await readFirstLine(foreignHost.stdout as ReadableStream<Uint8Array>);
      const info = JSON.parse(infoText) as { hostPid: number };

      // Now create our own server using the foreign host's real PID.
      // Our test process (and its children) are NOT descendants of this PID.
      server = await startHostAbiServer({
        hostPid: info.hostPid,
        socketDir,
      });
      server.onMethod("ping", async () => "pong");
      server.register({
        session: SESSION,
        major: HOST_ABI_MAJOR,
        capabilities: [],
      });
    });

    afterAll(async () => {
      await server.stop();
      const stdin = foreignHost.stdin;
      if (typeof stdin === "object" && stdin !== null && "end" in stdin) stdin.end();
      await foreignHost.exited;
    });

    test("child process outside the host tree is refused by kernel peer check", async () => {
      // The child's real PID (from SO_PEERCRED) is not a descendant of the foreign host
      const result = await callFromChild(server.socketPath, SESSION);
      expect(result.ok).toBe(false);
      expect(result.code).toBe("UNAUTHORIZED_CALLER");
      expect(result.error).toBeDefined();
    });

    test("in-process client outside host tree is refused", async () => {
      const client = new HostAbiClient({
        socketPath: server.socketPath,
      });
      try {
        await client.call("ping", SESSION);
        expect.unreachable("should have thrown");
      } catch (error) {
        expect(error).toBeInstanceOf(HostAbiError);
        const e = error as HostAbiError;
        expect(e.code).toBe("UNAUTHORIZED_CALLER");
        expect(e.message).toContain("not a descendant of host pid");
      }
    });

    test("SO_PEERCRED reports the real PID, not the caller's claim", async () => {
      // With SO_PEERCRED, the kernel reads the real PID of the connecting process.
      // The error must name the actual peer PID (a real, live PID),
      // proving the kernel read it.
      const result = await callFromChild(server.socketPath, SESSION);
      expect(result.ok).toBe(false);
      expect(result.code).toBe("UNAUTHORIZED_CALLER");
      expect(result.error).toMatch(/pid \d+/);
    });

    test("raw socket bind gets UNAUTHORIZED_CALLER from kernel peer check", async () => {
      const { promise: connPromise, resolve: connResolve, reject: connReject } =
        Promise.withResolvers<void>();
      const sock = createConnection(server.socketPath, () => connResolve());
      sock.once("error", connReject);
      await connPromise;
      sock.removeListener("error", connReject);

      const { promise: respPromise, resolve: respResolve } =
        Promise.withResolvers<string>();
      let buf = "";
      sock.on("data", (chunk) => {
        buf += chunk.toString("utf8");
        const nl = buf.indexOf("\n");
        if (nl >= 0) respResolve(buf.slice(0, nl));
      });
      sock.write(
        JSON.stringify({ bind: { session: SESSION, major: HOST_ABI_MAJOR } }) + "\n",
      );
      const line = await respPromise;
      const resp = JSON.parse(line);
      expect(resp.ok).toBe(false);
      expect(resp.code).toBe("UNAUTHORIZED_CALLER");
      sock.end();
    });
  });

  describe("session-credential isolation", () => {
    let server: HostAbiServer;
    const socketDir = mkdtempSync(join(tmpdir(), "host-abi-caller-cred-"));
    const SESSION_A = "cred-session-a";
    const SESSION_B = "cred-session-b";

    beforeAll(async () => {
      server = await startHostAbiServer({
        hostPid: process.pid,
        socketDir,
      });
      server.onMethod("ping", async (session) => `pong-${session}`);
      server.register({
        session: SESSION_A,
        major: HOST_ABI_MAJOR,
        capabilities: [],
      });
      server.register({
        session: SESSION_B,
        major: HOST_ABI_MAJOR,
        capabilities: [],
      });
    });

    afterAll(async () => {
      await server.stop();
    });

    test("child process with session A credential reaches A", async () => {
      const result = await callFromChild(server.socketPath, SESSION_A);
      expect(result.ok).toBe(true);
      expect(result.result).toBe("pong-" + SESSION_A);
    });

    test("child process with session B credential reaches B", async () => {
      const result = await callFromChild(server.socketPath, SESSION_B);
      expect(result.ok).toBe(true);
      expect(result.result).toBe("pong-" + SESSION_B);
    });

    test("child process with unknown credential is refused", async () => {
      const result = await callFromChild(server.socketPath, "session-unknown-999");
      expect(result.ok).toBe(false);
      expect(result.code).toBe("UNKNOWN_SESSION");
    });

    test("per-connection binding: A's connection delivers A's session to handler", async () => {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const connA = await client.connect(SESSION_A);
      const connB = await client.connect(SESSION_B);

      const resultA = await connA.call("ping");
      const resultB = await connB.call("ping");

      expect(resultA).toBe("pong-" + SESSION_A);
      expect(resultB).toBe("pong-" + SESSION_B);

      connA.close();
      connB.close();
    });

    test("reconnect to same session works (new connection, same credential)", async () => {
      const client = new HostAbiClient({ socketPath: server.socketPath });

      // First connection
      const first = await client.call("ping", SESSION_B);
      expect(first).toBe("pong-" + SESSION_B);

      // Reconnect
      const second = await client.call("ping", SESSION_B);
      expect(second).toBe("pong-" + SESSION_B);
    });
  });

  describe("two distinct Claude host processes (real PIDs)", () => {
    // Two real parent processes, each with its own host PID.
    // Each parent starts a host-abi server with hostPid = its own PID.
    // Each parent's child is a genuine descendant only of that parent.
    const HOST_FIXTURE = join(import.meta.dir, "..", "fixtures", "host-with-child.ts");
    const dirA = mkdtempSync(join(tmpdir(), "host-abi-realA-"));
    const dirB = mkdtempSync(join(tmpdir(), "host-abi-realB-"));

    async function runHost(env: Record<string, string>): Promise<{
      hostPid: number;
      childPid: number;
      socketPath: string;
      childResult: { ok: boolean; result?: unknown; error?: string; code?: string };
    }> {
      const proc = Bun.spawn(["bun", "run", HOST_FIXTURE], {
        env: { ...process.env, ...env },
        stdout: "pipe",
        stderr: "pipe",
      });
      const text = await new Response(proc.stdout).text();
      await proc.exited;
      return JSON.parse(text);
    }

    test("child reaches its own real host's server", async () => {
      const result = await runHost({
        HOST_ABI_DIR: dirA,
        HOST_ABI_SESSION: "session-A",
      });
      expect(result.hostPid).toBeGreaterThan(0);
      expect(result.childPid).toBeGreaterThan(0);
      expect(result.childResult.ok).toBe(true);
      expect(result.childResult.result).toBe("pong-session-A");
    });

    test("child of host A is refused by host B's real server", async () => {
      // Start host B first so we have its socket path.
      // Host B starts and writes its socket, then exits.
      // We need B running while A's child tries to connect.
      // Use parent-host.ts (stays alive) for B, then run A's child against B's socket.
      const PARENT_FIXTURE = join(import.meta.dir, "..", "fixtures", "parent-host.ts");

      // Start host B as a long-lived process
      const hostB = Bun.spawn(["bun", "run", PARENT_FIXTURE], {
        env: {
          ...process.env,
          HOST_ABI_DIR: dirB,
          HOST_ABI_SESSION: "session-B",
        },
        stdout: "pipe",
        stderr: "pipe",
        stdin: "pipe",
      });
      const bInfoText = await readFirstLine(hostB.stdout as ReadableStream<Uint8Array>);
      const bInfo = JSON.parse(bInfoText) as { socketPath: string; hostPid: number };
      expect(bInfo.hostPid).toBeGreaterThan(0);

      try {
        // Now run host A, whose child tries to connect to B's socket.
        // A's child is a descendant of A (not B), so B's server must refuse it.
        const result = await runHost({
          HOST_ABI_DIR: mkdtempSync(join(tmpdir(), "host-abi-realA2-")),
          HOST_ABI_SESSION: "session-A",
          HOST_ABI_CALL_SOCKET: bInfo.socketPath,
          HOST_ABI_CALL_SESSION: "session-B",
        });

        // Verify the PIDs are genuinely different process trees
        expect(result.hostPid).not.toBe(bInfo.hostPid);
        expect(result.childResult.ok).toBe(false);
        expect(result.childResult.code).toBe("UNAUTHORIZED_CALLER");
      } finally {
        // Stop host B
        const stdinB = hostB.stdin;
        if (typeof stdinB === "object" && stdinB !== null && "end" in stdinB) stdinB.end();
        await hostB.exited;
      }
    });

    test("actual ABI method dispatch through real peer-checked connection", async () => {
      const result = await runHost({
        HOST_ABI_DIR: mkdtempSync(join(tmpdir(), "host-abi-dispatch-")),
        HOST_ABI_SESSION: "session-dispatch",
        HOST_ABI_METHOD: "whoami",
      });
      expect(result.childResult.ok).toBe(true);
      expect(result.childResult.result).toEqual({
        session: "session-dispatch",
        hostPid: result.hostPid,
      });
    });

    test("peer PID provenance: host PID and child PID are in same process tree", async () => {
      const result = await runHost({
        HOST_ABI_DIR: mkdtempSync(join(tmpdir(), "host-abi-prov-")),
        HOST_ABI_SESSION: "session-provenance",
      });
      // The child PID must be a real process that existed
      expect(result.childPid).toBeGreaterThan(0);
      // The host PID must be different from the child PID (separate process)
      expect(result.hostPid).not.toBe(result.childPid);
      // Both must be different from the test runner PID
      expect(result.hostPid).not.toBe(process.pid);
      // The call succeeded, proving SO_PEERCRED accepted the real PID ancestry
      expect(result.childResult.ok).toBe(true);
    });
  });

  describe("Codex app server: one process, multiple threads", () => {
    // On Codex, one app server process (the host) serves all threads.
    // The app server starts the host-abi server with its own PID.
    // Any process descended from the app server can bind any registered thread.
    let server: HostAbiServer;
    const socketDir = mkdtempSync(join(tmpdir(), "host-abi-codex-"));
    const THREAD_1 = "thread-codex-001";
    const THREAD_2 = "thread-codex-002";
    const THREAD_3 = "thread-codex-003";

    beforeAll(async () => {
      server = await startHostAbiServer({
        hostPid: process.pid,
        socketDir,
      });
      server.onMethod("ping", async (session) => `pong-${session}`);
      server.onMethod("lookup-thread", async (session) => ({
        thread_id: session,
        host: "codex-app-server",
      }));
      server.register({ session: THREAD_1, major: HOST_ABI_MAJOR, capabilities: ["dispatch"] });
      server.register({ session: THREAD_2, major: HOST_ABI_MAJOR, capabilities: ["dispatch"] });
      server.register({ session: THREAD_3, major: HOST_ABI_MAJOR, capabilities: ["dispatch"] });
    });

    afterAll(async () => {
      await server.stop();
    });

    test("same child process can bind different threads", async () => {
      // On Codex, dispatch plugin processes are children of the app server
      // and can legitimately serve any thread.
      const r1 = await callFromChild(server.socketPath, THREAD_1);
      expect(r1.ok).toBe(true);
      expect(r1.result).toBe("pong-" + THREAD_1);

      const r2 = await callFromChild(server.socketPath, THREAD_2);
      expect(r2.ok).toBe(true);
      expect(r2.result).toBe("pong-" + THREAD_2);
    });

    test("in-process connections to multiple threads work simultaneously", async () => {
      const client = new HostAbiClient({ socketPath: server.socketPath });
      const conn1 = await client.connect(THREAD_1);
      const conn2 = await client.connect(THREAD_2);
      const conn3 = await client.connect(THREAD_3);

      const [r1, r2, r3] = await Promise.all([
        conn1.call("ping"),
        conn2.call("ping"),
        conn3.call("ping"),
      ]);

      expect(r1).toBe("pong-" + THREAD_1);
      expect(r2).toBe("pong-" + THREAD_2);
      expect(r3).toBe("pong-" + THREAD_3);

      conn1.close();
      conn2.close();
      conn3.close();
    });

    test("lookup-thread dispatches to the correct thread", async () => {
      const result = await callFromChild(server.socketPath, THREAD_2, {
        HOST_ABI_METHOD: "lookup-thread",
      });
      expect(result.ok).toBe(true);
      expect(result.result).toEqual({
        thread_id: THREAD_2,
        host: "codex-app-server",
      });
    });

    test("unregistered thread is refused", async () => {
      const result = await callFromChild(server.socketPath, "thread-nonexistent");
      expect(result.ok).toBe(false);
      expect(result.code).toBe("UNKNOWN_SESSION");
    });

    test("process outside app server is refused (real foreign host)", async () => {
      // Start a real foreign host process -- NOT a fake PID.
      // The foreign host has its own real PID. Our child (spawned from
      // this test process) is NOT a descendant of the foreign host.
      const PARENT_FIXTURE = join(import.meta.dir, "..", "fixtures", "parent-host.ts");
      const foreignDir = mkdtempSync(join(tmpdir(), "host-abi-foreign-codex-"));

      const foreignHost = Bun.spawn(["bun", "run", PARENT_FIXTURE], {
        env: {
          ...process.env,
          HOST_ABI_DIR: foreignDir,
          HOST_ABI_SESSION: THREAD_1,
        },
        stdout: "pipe",
        stderr: "pipe",
        stdin: "pipe",
      });
      const infoText = await readFirstLine(foreignHost.stdout as ReadableStream<Uint8Array>);
      const info = JSON.parse(infoText) as { socketPath: string; hostPid: number };
      expect(info.hostPid).toBeGreaterThan(0);
      expect(info.hostPid).not.toBe(process.pid);

      try {
        // Our child is a descendant of process.pid (the test runner),
        // not of info.hostPid (the foreign host). SO_PEERCRED reports
        // the real child PID, and ancestry check fails.
        const result = await callFromChild(info.socketPath, THREAD_1);
        expect(result.ok).toBe(false);
        expect(result.code).toBe("UNAUTHORIZED_CALLER");
      } finally {
        const stdinF = foreignHost.stdin;
        if (typeof stdinF === "object" && stdinF !== null && "end" in stdinF) stdinF.end();
        await foreignHost.exited;
      }
    });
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
