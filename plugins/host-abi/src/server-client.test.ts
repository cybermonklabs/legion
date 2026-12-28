import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { createConnection, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiConnection, HostAbiError } from "./client";
import { startHostAbiServer, type HostAbiServer } from "./server";
import { HOST_ABI_MAJOR } from "./types";

describe("host-abi server and client", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "host-abi-test-"));
  const SESSION_A = "session-a-001";
  const SESSION_B = "session-b-002";

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir,
    });

    server.onMethod("ping", async () => "pong");
    server.onMethod("echo", async (_session, params) => params);

    server.register({
      session: SESSION_A,
      major: HOST_ABI_MAJOR,
      capabilities: ["publish", "subscribe"],
    });
  });

  afterAll(async () => {
    await server.stop();
  });

  test("registered session can call a method", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = await client.call("ping", SESSION_A);
    expect(result).toBe("pong");
  });

  test("echo returns the params", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = await client.call("echo", SESSION_A, { hello: "world" });
    expect(result).toEqual({ hello: "world" });
  });

  test("unknown session is refused at bind time", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    try {
      await client.call("ping", "nonexistent-session");
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      const e = error as HostAbiError;
      expect(e.code).toBe("UNKNOWN_SESSION");
      expect(e.message).toContain("nonexistent-session");
      expect(e.message).toContain("not registered");
    }
  });

  test("major mismatch is refused at bind time with both majors named", async () => {
    const client = new HostAbiClient({
      socketPath: server.socketPath,
      major: HOST_ABI_MAJOR + 1,
    });
    try {
      await client.call("ping", SESSION_A);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      const e = error as HostAbiError;
      expect(e.code).toBe("MAJOR_MISMATCH");
      expect(e.message).toContain(String(HOST_ABI_MAJOR));
      expect(e.message).toContain(String(HOST_ABI_MAJOR + 1));
    }
  });

  test("connection bound to session A does not carry session B context", async () => {
    server.register({
      session: SESSION_B,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });
    const client = new HostAbiClient({ socketPath: server.socketPath });

    // Connection to A works
    const connA = await client.connect(SESSION_A);
    const resultA = await connA.call("ping");
    expect(resultA).toBe("pong");

    // Connection to B works
    const connB = await client.connect(SESSION_B);
    const resultB = await connB.call("ping");
    expect(resultB).toBe("pong");

    // A's connection still only serves A's context
    const echoA = await connA.call("echo", { from: "A" });
    expect(echoA).toEqual({ from: "A" });

    connA.close();
    connB.close();
    server.unregister(SESSION_B);
  });

  test("session unregistered after bind, then new bind fails", async () => {
    server.register({
      session: SESSION_B,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const result = await client.call("ping", SESSION_B);
    expect(result).toBe("pong");

    server.unregister(SESSION_B);
    try {
      await client.call("ping", SESSION_B);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      expect((error as HostAbiError).code).toBe("UNKNOWN_SESSION");
    }
  });

  test("caller from outside the host process tree is refused", async () => {
    const foreignServer = await startHostAbiServer({
      hostPid: 999_999_999,
    });
    foreignServer.register({
      session: SESSION_A,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });
    foreignServer.onMethod("ping", async () => "pong");
    const client = new HostAbiClient({
      socketPath: foreignServer.socketPath,
    });
    try {
      await client.call("ping", SESSION_A);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      expect((error as HostAbiError).code).toBe("UNAUTHORIZED_CALLER");
    } finally {
      await foreignServer.stop();
    }
  });

  test("unknown method is refused", async () => {
    const client = new HostAbiClient({ socketPath: server.socketPath });
    try {
      await client.call("nonexistent_method", SESSION_A);
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      expect((error as HostAbiError).message).toContain("nonexistent_method");
    }
  });

  test("session ID is the credential: unknown ID is refused", async () => {
    // In production, each child process knows only its own session ID.
    // A process that guesses a wrong ID gets UNKNOWN_SESSION.
    const client = new HostAbiClient({ socketPath: server.socketPath });
    try {
      await client.call("ping", "session-that-nobody-registered");
      expect.unreachable("should have thrown");
    } catch (error) {
      expect(error).toBeInstanceOf(HostAbiError);
      expect((error as HostAbiError).code).toBe("UNKNOWN_SESSION");
    }
  });

  test("any descendant with the right session ID can bind and rebind", async () => {
    server.register({
      session: SESSION_B,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });
    const client = new HostAbiClient({ socketPath: server.socketPath });

    // First connection
    const first = await client.call("ping", SESSION_B);
    expect(first).toBe("pong");

    // Reconnect (new connection, same session)
    const second = await client.call("ping", SESSION_B);
    expect(second).toBe("pong");

    server.unregister(SESSION_B);
  });

  test("call without binding is refused with NOT_CONNECTED", async () => {
    // Open a raw connection without binding
    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const sock = createConnection(server.socketPath, () => resolve(sock));
    sock.once("error", reject);
    const rawSock = await promise;
    rawSock.removeListener("error", reject);

    // Send a call without a prior bind
    const { promise: respPromise, resolve: respResolve } = Promise.withResolvers<string>();
    let buf = "";
    rawSock.on("data", (chunk) => {
      buf += chunk.toString("utf8");
      const nl = buf.indexOf("\n");
      if (nl >= 0) respResolve(buf.slice(0, nl));
    });
    rawSock.write(JSON.stringify({ call: { method: "ping" } }) + "\n");
    const resp = JSON.parse(await respPromise);
    expect(resp.ok).toBe(false);
    expect(resp.code).toBe("NOT_CONNECTED");
    rawSock.end();
  });

  test("malformed JSON returns INVALID_REQUEST", async () => {
    // Send bytes that are not valid JSON to exercise the parse-error path.
    const { promise, resolve, reject } = Promise.withResolvers<Socket>();
    const sock = createConnection(server.socketPath, () => resolve(sock));
    sock.once("error", reject);
    const rawSock = await promise;
    rawSock.removeListener("error", reject);

    const { promise: respPromise, resolve: respResolve } = Promise.withResolvers<string>();
    let buf = "";
    rawSock.on("data", (chunk) => {
      buf += chunk.toString("utf8");
      const nl = buf.indexOf("\n");
      if (nl >= 0) respResolve(buf.slice(0, nl));
    });
    rawSock.write("{not valid json\n");
    const resp = JSON.parse(await respPromise);
    expect(resp.ok).toBe(false);
    expect(resp.code).toBe("INVALID_REQUEST");
    rawSock.end();
  });
});

function readPpid(): number {
  const { readPpid: rp } = require("./peer-check");
  return rp(process.pid) ?? process.ppid;
}
