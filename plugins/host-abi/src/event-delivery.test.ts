import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { once } from "node:events";
import { mkdtempSync, readFileSync } from "node:fs";
import { createConnection, createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiConnection, HostAbiError } from "./client";
import { type HostAbiServer, startHostAbiServer } from "./server";
import type { HostAbiDisposition, HostAbiEvent } from "./types";
import { HOST_ABI_MAJOR, HostAbiDeliveryError } from "./types";

function readPpid(): number {
  const stat = readFileSync(`/proc/${process.pid}/stat`, "utf8");
  const closeParen = stat.lastIndexOf(")");
  const fields = stat.slice(closeParen + 2).split(" ");
  return Number(fields[1]);
}

let sessionCounter = 0;
function uniqueSession(prefix: string): string {
  return `${prefix}-${++sessionCounter}`;
}

describe("event delivery over host-abi", () => {
  let server: HostAbiServer;
  const socketDir = mkdtempSync(join(tmpdir(), "host-abi-event-"));

  function registerSession(name: string): string {
    server.register({
      session: name,
      major: HOST_ABI_MAJOR,
      capabilities: ["publish", "subscribe"],
    });
    return name;
  }

  beforeAll(async () => {
    server = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir,
    });

    server.onMethod("ping", async () => "pong");
    server.onMethod("echo", async (_session, params) => params);
  });

  afterAll(async () => {
    await server.stop();
  });

  test("subscribe and receive a typed event with disposition", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      return { id: event.id, accepted: true, result: `handled:${event.data.content}` };
    });
    await conn.subscribe();

    const disposition = await server.deliver(session, "msg-1", {
      type: "dispatch.message",
      messageId: "msg-1",
      identity: "user-abc",
      session,
      mode: "ask",
      content: "hello from envoy",
      conversation: "conv-001",
    });
    expect(disposition.id).toBe("msg-1");
    expect(disposition.accepted).toBe(true);
    expect(disposition.result).toBe("handled:hello from envoy");

    conn.close();
  });

  test("deliver to absent subscriber rejects with NO_SUBSCRIBER", async () => {
    const session = registerSession(uniqueSession("no-sub"));
    try {
      await server.deliver(session, "evt-absent", { type: "noop" });
      expect.unreachable("should have thrown");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }
  });

  test("interleave method calls and event delivery on two sessions", async () => {
    const envoy = registerSession(uniqueSession("envoy"));
    const dispatch = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const dispatchConn = await client.connect(dispatch);
    const envoyConn = await client.connect(envoy);

    const events: string[] = [];
    dispatchConn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      events.push(event.id);
      return { id: event.id, accepted: true, result: event.data };
    });
    await dispatchConn.subscribe();

    const [pingResult, disposition] = await Promise.all([
      envoyConn.call("ping"),
      server.deliver(dispatch, "evt-interleave", {
        type: "dispatch.message",
        messageId: "evt-interleave",
        identity: "user-x",
        session: dispatch,
        mode: "tell",
        content: "concurrent",
        conversation: "conv-002",
      }),
    ]);

    expect(pingResult).toBe("pong");
    expect(disposition.accepted).toBe(true);
    expect(events).toEqual(["evt-interleave"]);

    const echoAfter = await dispatchConn.call("ping");
    expect(echoAfter).toBe("pong");

    dispatchConn.close();
    envoyConn.close();
  });

  test("handler makes ordinary call on the same socket without deadlock", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      const pong = await conn.call("ping");
      return { id: event.id, accepted: true, result: pong };
    });
    await conn.subscribe();

    const disposition = await server.deliver(session, "evt-reentrant", {
      type: "dispatch.message",
      messageId: "evt-reentrant",
      identity: "user-y",
      session,
      mode: "ask",
      content: "can I call?",
      conversation: "conv-003",
    });
    expect(disposition.accepted).toBe(true);
    expect(disposition.result).toBe("pong");

    conn.close();
  });

  test("pending method response is not affected by concurrent event", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      return { id: event.id, accepted: false, result: "refused" };
    });
    await conn.subscribe();

    server.onMethod("slow", async () => {
      await server.deliver(session, "evt-during-call", {
        type: "dispatch.notification",
        messageId: "evt-during-call",
        identity: "system",
        session,
        mode: "tell",
        content: "mid-call",
        conversation: "conv-004",
      });
      return "slow-done";
    });

    const callResult = await conn.call("slow");
    expect(callResult).toBe("slow-done");

    conn.close();
  });

  test("subscriber disconnect rejects pending delivery", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      conn.close();
      return { id: event.id, accepted: true };
    });
    await conn.subscribe();

    try {
      await server.deliver(session, "evt-disconnect", { type: "noop" });
      expect.unreachable("should have thrown on disconnect");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }
  });

  test("handler rejection (thrown error) rejects the delivery promise", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (): Promise<HostAbiDisposition> => {
      throw new Error("handler crashed");
    });
    await conn.subscribe();

    const disposition = await server.deliver(session, "evt-throw", { type: "noop" });
    expect(disposition.accepted).toBe(false);
    expect(disposition.result).toContain("handler crashed");

    conn.close();
  });

  test("refused disposition is delivered to server", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      return { id: event.id, accepted: false, result: "not-wanted" };
    });
    await conn.subscribe();

    const disposition = await server.deliver(session, "evt-refuse", {
      type: "dispatch.message",
      messageId: "evt-refuse",
      identity: "user-z",
      session,
      mode: "ask",
      content: "unwanted",
      conversation: "conv-005",
    });
    expect(disposition.accepted).toBe(false);
    expect(disposition.result).toBe("not-wanted");

    conn.close();
  });

  test("second subscribe on same session is refused", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn1 = await client.connect(session);
    const conn2 = await client.connect(session);

    conn1.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await conn1.subscribe();

    conn2.onEvent(async (e) => ({ id: e.id, accepted: true }));
    try {
      await conn2.subscribe();
      expect.unreachable("second subscribe should fail");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
    }

    conn1.close();
    conn2.close();
  });

  test("subscribe requires bound connection", async () => {
    const { promise, resolve } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolve(raw));
    const sock = await promise;
    const conn = new HostAbiConnection(sock);

    try {
      await conn.subscribe();
      expect.unreachable("subscribe without bind should fail");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    conn.close();
  });

  test("ordinary calls still work after subscriber disconnects", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const sub = await client.connect(session);
    sub.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await sub.subscribe();
    sub.close();

    const conn = await client.connect(session);
    const result = await conn.call("ping");
    expect(result).toBe("pong");
    conn.close();
  });

  test("duplicate in-flight delivery of same ID is rejected", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
      await gate;
      return { id: event.id, accepted: true, result: "first" };
    });
    await conn.subscribe();

    const first = server.deliver(session, "evt-dup", { type: "noop" });

    try {
      await server.deliver(session, "evt-dup", { type: "noop" });
      expect.unreachable("duplicate in-flight ID should reject");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("DUPLICATE_DELIVERY");
    }

    openGate();
    const disposition = await first;
    expect(disposition.accepted).toBe(true);
    expect(disposition.result).toBe("first");

    conn.close();
  });

  test("same event ID allowed after re-register (new attempt)", async () => {
    const session = uniqueSession("dispatch");
    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true, result: "gen1" }));
    await conn1.subscribe();
    const d1 = await server.deliver(session, "reused-id", { type: "noop" });
    expect(d1.result).toBe("gen1");
    conn1.close();

    server.unregister(session);
    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "gen2" }));
    await conn2.subscribe();
    const d2 = await server.deliver(session, "reused-id", { type: "noop" });
    expect(d2.result).toBe("gen2");
    conn2.close();
  });

  test("same event ID on two different sessions does not collide", async () => {
    const sessionA = registerSession(uniqueSession("dispatch-a"));
    const sessionB = registerSession(uniqueSession("dispatch-b"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const connA = await client.connect(sessionA);
    const connB = await client.connect(sessionB);

    connA.onEvent(async (e) => ({ id: e.id, accepted: true, result: "from-a" }));
    connB.onEvent(async (e) => ({ id: e.id, accepted: true, result: "from-b" }));
    await connA.subscribe();
    await connB.subscribe();

    const [dA, dB] = await Promise.all([
      server.deliver(sessionA, "shared-id", { type: "noop" }),
      server.deliver(sessionB, "shared-id", { type: "noop" }),
    ]);

    expect(dA.result).toBe("from-a");
    expect(dB.result).toBe("from-b");

    connA.close();
    connB.close();
  });

  test("replacement subscriber while delivery is pending rejects old delivery", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn1.onEvent(async (e) => {
      await gate;
      return { id: e.id, accepted: true, result: "conn1" };
    });
    await conn1.subscribe();

    const delivery1 = server.deliver(session, "evt-replace", { type: "noop" });
    delivery1.catch(() => {});

    conn1.close();
    openGate();

    try {
      await delivery1;
      expect.unreachable("old delivery should have been rejected");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "conn2" }));
    await conn2.subscribe();

    const d2 = await server.deliver(session, "evt-replace-2", { type: "noop" });
    expect(d2.result).toBe("conn2");

    conn2.close();
  });

  test("disposition from a superseded connection is rejected", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await conn1.subscribe();

    conn1.close();

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "conn2" }));
    await conn2.subscribe();

    const disposition = await server.deliver(session, "evt-supersede", { type: "noop" });
    expect(disposition.result).toBe("conn2");

    conn2.close();
  });

  test("stop rejects pending deliveries and closes subscriber sockets", async () => {
    const socketDir2 = mkdtempSync(join(tmpdir(), "host-abi-stop-"));
    const server2 = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir: socketDir2,
    });
    server2.onMethod("ping", async () => "pong");
    const session = uniqueSession("dispatch");
    server2.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    const client = new HostAbiClient({ socketPath: server2.socketPath });
    const conn = await client.connect(session);

    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn.onEvent(async (e) => {
      await gate;
      return { id: e.id, accepted: true };
    });
    await conn.subscribe();

    const delivery = server2.deliver(session, "evt-stop", { type: "noop" });
    delivery.catch(() => {});

    await server2.stop();
    openGate();

    try {
      await delivery;
      expect.unreachable("delivery should have been rejected on stop");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }
  });

  test("rebind to different session cannot take another session pending delivery", async () => {
    const sessionA = registerSession(uniqueSession("dispatch-a"));
    const sessionB = registerSession(uniqueSession("dispatch-b"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const connA = await client.connect(sessionA);
    connA.onEvent(async (e) => ({ id: e.id, accepted: true, result: "a-handled" }));
    await connA.subscribe();

    const connB = await client.connect(sessionB);
    connB.onEvent(async (e) => ({ id: e.id, accepted: true, result: "b-handled" }));
    await connB.subscribe();

    const dA = await server.deliver(sessionA, "cross-id", { type: "noop" });
    expect(dA.result).toBe("a-handled");

    const dB = await server.deliver(sessionB, "cross-id", { type: "noop" });
    expect(dB.result).toBe("b-handled");

    connA.close();
    connB.close();
  });

  test("stop drains bare bound (non-subscribed) connections", async () => {
    const socketDir2 = mkdtempSync(join(tmpdir(), "host-abi-bare-"));
    const server2 = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir: socketDir2,
    });
    server2.onMethod("ping", async () => "pong");
    const session = uniqueSession("bare");
    server2.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: [],
    });

    const client = new HostAbiClient({ socketPath: server2.socketPath });
    const conn = await client.connect(session);
    const pong = await conn.call("ping");
    expect(pong).toBe("pong");

    await server2.stop();
  });

  test("single-socket rebind retires old session subscription and pending", async () => {
    const sessionA = registerSession(uniqueSession("dispatch-a"));
    const sessionB = registerSession(uniqueSession("dispatch-b"));

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    await conn.bind(sessionA, HOST_ABI_MAJOR);

    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn.onEvent(async (e) => {
      await gate;
      return { id: e.id, accepted: true, result: "a-late" };
    });
    await conn.subscribe();

    const deliveryA = server.deliver(sessionA, "evt-rebind", { type: "noop" });
    deliveryA.catch(() => {});

    await conn.bind(sessionB, HOST_ABI_MAJOR);

    openGate();
    try {
      await deliveryA;
      expect.unreachable("old delivery should have been rejected");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    conn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "b-handled" }));
    await conn.subscribe();

    const deliveryB = await server.deliver(sessionB, "evt-rebind-b", { type: "noop" });
    expect(deliveryB.result).toBe("b-handled");

    try {
      await server.deliver(sessionA, "evt-after-rebind", { type: "noop" });
      expect.unreachable("old session should have no subscriber");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    conn.close();
  });

  test("unregister clears subscription and rejects pending delivery", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn.onEvent(async (e) => {
      await gate;
      return { id: e.id, accepted: true };
    });
    await conn.subscribe();

    const delivery = server.deliver(session, "evt-unreg", { type: "noop" });
    delivery.catch(() => {});

    server.unregister(session);
    openGate();

    try {
      await delivery;
      expect.unreachable("delivery should have been rejected on unregister");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    try {
      await server.deliver(session, "evt-after-unreg", { type: "noop" });
      expect.unreachable("should have no subscriber after unregister");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }

    conn.close();
  });

  test("unregister blocks event ID reuse from stale socket", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true, result: "first" }));
    await conn1.subscribe();

    const d1 = await server.deliver(session, "reuse-id", { type: "noop" });
    expect(d1.result).toBe("first");

    server.unregister(session);
    conn1.close();

    server.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "second" }));
    await conn2.subscribe();

    const d2 = await server.deliver(session, "reuse-id", { type: "noop" });
    expect(d2.result).toBe("second");

    conn2.close();
  });

  test("call and subscribe fail after unregister; re-register does not resurrect stale subscription", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "stale" }));
    await conn.subscribe();

    server.unregister(session);

    try {
      await conn.call("echo", "after-unregister");
      expect.unreachable("call should fail after unregister");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    try {
      await conn.subscribe();
      expect.unreachable("subscribe should fail after unregister");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    server.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    try {
      await server.deliver(session, "ghost-evt", { type: "noop" });
      expect.unreachable("stale subscription should not receive events after re-register");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "fresh" }));
    await conn2.subscribe();

    const d = await server.deliver(session, "fresh-evt", { type: "noop" });
    expect(d.result).toBe("fresh");

    conn.close();
    conn2.close();
  });

  test("out-of-order server responses are attributed to the correct request", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();

    server.onMethod("slow-echo", async (_session, params) => {
      await gate;
      return params;
    });

    const slow = conn.call("slow-echo", "control1");
    const fast = conn.call("echo", "control2");

    const fastResult = await fast;
    expect(fastResult).toBe("control2");

    openGate();
    const slowResult = await slow;
    expect(slowResult).toBe("control1");

    conn.close();
  });

  test("event handler can call host method reentrantly without deadlock", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    let reentrantResult: unknown;
    conn.onEvent(async (event) => {
      reentrantResult = await conn.call("echo", "from-handler");
      return { id: event.id, accepted: true, result: "event-done" };
    });
    await conn.subscribe();

    const disposition = await server.deliver(session, "reentrant-evt", { type: "noop" });
    expect(disposition.accepted).toBe(true);
    expect(disposition.result).toBe("event-done");
    expect(reentrantResult).toBe("from-handler");

    conn.close();
  });

  test("mismatched disposition id fails that event without settling a different one", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const { promise: gateA, resolve: openA } = Promise.withResolvers<void>();
    const { promise: gateB, resolve: openB } = Promise.withResolvers<void>();
    let callCount = 0;

    conn.onEvent(async (event) => {
      callCount++;
      if (event.id === "evt-a") {
        await gateA;
        return { id: "evt-b", accepted: true, result: "wrong-id" };
      }
      await gateB;
      return { id: event.id, accepted: true, result: "b-correct" };
    });
    await conn.subscribe();

    const deliverA = server.deliver(session, "evt-a", { type: "noop" });
    const deliverB = server.deliver(session, "evt-b", { type: "noop" });

    openA();
    openB();

    const resultA = await deliverA;
    expect(resultA.accepted).toBe(false);
    expect(typeof resultA.result).toBe("string");
    expect(resultA.result as string).toContain("evt-b");
    expect(resultA.result as string).toContain("evt-a");

    const resultB = await deliverB;
    expect(resultB.accepted).toBe(true);
    expect(resultB.result).toBe("b-correct");

    expect(callCount).toBe(2);

    conn.close();
  });

  test("stale connection cannot call or subscribe after re-register; fresh bind delivers", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const staleConn = await client.connect(session);

    staleConn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "stale" }));
    await staleConn.subscribe();

    server.unregister(session);

    server.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    try {
      await staleConn.call("echo", "stale-call");
      expect.unreachable("stale call after re-register should fail");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    try {
      await staleConn.subscribe();
      expect.unreachable("stale subscribe after re-register should fail");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    const freshConn = await client.connect(session);
    freshConn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "fresh" }));
    await freshConn.subscribe();

    const d = await server.deliver(session, "reused-id", { type: "noop" });
    expect(d.result).toBe("fresh");

    staleConn.close();
    freshConn.close();
  });

  test("rebind after unregister+re-register: stale dispose cannot settle new delivery with same event ID", async () => {
    const session = uniqueSession("dispatch");
    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const { promise: gateOld, resolve: openOld } = Promise.withResolvers<void>();
    conn.onEvent(async (event) => {
      await gateOld;
      return { id: event.id, accepted: true, result: "old-handler" };
    });
    await conn.subscribe();

    const retired = server.deliver(session, "reused", { type: "noop" });
    retired.catch(() => {});

    server.unregister(session);
    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    await conn.bind(session, HOST_ABI_MAJOR);

    const { promise: gateNew, resolve: openNew } = Promise.withResolvers<void>();
    conn.onEvent(async (event) => {
      await gateNew;
      return { id: event.id, accepted: true, result: "new-handler" };
    });
    await conn.subscribe();

    const current = server.deliver(session, "reused", { type: "noop" });

    openOld();

    const echoBarrier = await conn.call("echo", "sync1");
    expect(echoBarrier).toBe("sync1");

    openNew();

    const echoBarrier2 = await conn.call("echo", "sync2");
    expect(echoBarrier2).toBe("sync2");

    try {
      await retired;
      expect.unreachable("retired delivery should have been rejected");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    const result = await current;
    expect(result.accepted).toBe(true);
    expect(result.result).toBe("new-handler");

    conn.close();
  });

  test("register without unregister retires old subscriber; old handler ignored", async () => {
    const session = uniqueSession("dispatch");
    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn1 = await client.connect(session);

    conn1.onEvent(async (e) => ({ id: e.id, accepted: true, result: "old" }));
    await conn1.subscribe();

    const oldDelivery = server.deliver(session, "pre-replace", { type: "noop" });
    oldDelivery.catch(() => {});

    server.register({ session, major: HOST_ABI_MAJOR, capabilities: ["subscribe"] });

    try {
      await oldDelivery;
      expect.unreachable("old delivery should be rejected on re-register");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    try {
      await server.deliver(session, "post-replace", { type: "noop" });
      expect.unreachable("no subscriber after re-register until fresh bind+subscribe");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "new" }));
    await conn2.subscribe();

    const d = await server.deliver(session, "post-replace", { type: "noop" });
    expect(d.result).toBe("new");

    conn1.close();
    conn2.close();
  });

  test("old socket cannot re-subscribe after another subscriber takes over", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true, result: "conn1" }));
    await conn1.subscribe();

    conn1.close();

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "conn2" }));
    await conn2.subscribe();

    const conn3 = await client.connect(session);
    try {
      await conn3.subscribe();
      expect.unreachable("third concurrent subscriber should fail");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("INVALID_REQUEST");
    }

    const d = await server.deliver(session, "active", { type: "noop" });
    expect(d.result).toBe("conn2");

    conn2.close();
    conn3.close();
  });

  test("two differently named sessions on same socket via rebind", async () => {
    const sessionA = registerSession(uniqueSession("dispatch-a"));
    const sessionB = registerSession(uniqueSession("dispatch-b"));

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    await conn.bind(sessionA, HOST_ABI_MAJOR);
    conn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "a-result" }));
    await conn.subscribe();

    const dA = await server.deliver(sessionA, "evt-a", { type: "noop" });
    expect(dA.result).toBe("a-result");

    await conn.bind(sessionB, HOST_ABI_MAJOR);
    conn.onEvent(async (e) => ({ id: e.id, accepted: true, result: "b-result" }));
    await conn.subscribe();

    try {
      await server.deliver(sessionA, "evt-a2", { type: "noop" });
      expect.unreachable("session A should have no subscriber after rebind to B");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    const dB = await server.deliver(sessionB, "evt-b", { type: "noop" });
    expect(dB.result).toBe("b-result");

    conn.close();
  });

  test("dispose from wrong connection is ignored; real handler reply settles", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    let capturedAttempt = 0;
    const { promise: entered, resolve: signalEntry } = Promise.withResolvers<void>();
    const { promise: gate, resolve: openGate } = Promise.withResolvers<void>();
    conn.onEvent(async (event) => {
      capturedAttempt = event.attempt;
      signalEntry();
      await gate;
      return { id: event.id, accepted: true, result: "real-handler" };
    });
    await conn.subscribe();

    const delivery = server.deliver(session, "guarded-evt", { type: "noop" });

    await entered;

    const spoofSession = registerSession(uniqueSession("spoof"));
    const { promise: spoofReady, resolve: spoofOk } = Promise.withResolvers<Socket>();
    const spoofRaw = createConnection(server.socketPath, () => spoofOk(spoofRaw));
    const spoofSock = await spoofReady;
    const spoofConn = new HostAbiConnection(spoofSock);
    await spoofConn.bind(spoofSession, HOST_ABI_MAJOR);

    spoofSock.write(
      `${JSON.stringify({ dispose: { id: "guarded-evt", attempt: capturedAttempt, accepted: true, result: "wrong-connection" } })}\n`
    );

    await spoofConn.call("echo", "roundtrip");

    openGate();
    const result = await delivery;
    expect(result.accepted).toBe(true);
    expect(result.result).toBe("real-handler");

    conn.close();
    spoofConn.close();
  });

  test("missing-id response rejects pending calls instead of hanging", async () => {
    const session = registerSession(uniqueSession("dispatch"));

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    await conn.bind(session, HOST_ABI_MAJOR);

    const callPromise = conn.call("echo", "test");
    callPromise.catch(() => {});

    sock.write('{"ok":true,"result":"no-id-reply"}\n');

    try {
      await callPromise;
      expect.unreachable("call should fail on missing-id response");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("INVALID_REQUEST");
      expect((err as HostAbiError).message).toContain("missing numeric id");
    }

    conn.close();
  });

  test("server error response without id rejects pending calls", async () => {
    const session = registerSession(uniqueSession("dispatch"));

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    await conn.bind(session, HOST_ABI_MAJOR);

    const callPromise = conn.call("echo", "test");
    callPromise.catch(() => {});

    sock.write("not valid json\n");

    try {
      await callPromise;
      expect.unreachable("call should fail when server returns no-id response");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("INVALID_REQUEST");
      expect((err as HostAbiError).message).toContain("missing numeric id");
    }

    conn.close();
  });

  test("incompatible major version is explicitly rejected on bind", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    try {
      await conn.bind(session, HOST_ABI_MAJOR + 1);
      expect.unreachable("wrong major should reject");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("MAJOR_MISMATCH");
    }

    conn.close();
  });

  test("stop with outstanding call and delivery rejects both", async () => {
    const socketDir2 = mkdtempSync(join(tmpdir(), "host-abi-stopout-"));
    const server2 = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir: socketDir2,
    });

    const { promise: callGate, resolve: openCallGate } = Promise.withResolvers<void>();
    server2.onMethod("slow", async () => {
      await callGate;
      return "late";
    });
    server2.onMethod("echo", async (_session, params) => params);

    const session = uniqueSession("dispatch");
    server2.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    const client = new HostAbiClient({ socketPath: server2.socketPath });
    const conn = await client.connect(session);

    const { promise: evtGate, resolve: openEvtGate } = Promise.withResolvers<void>();
    conn.onEvent(async (e) => {
      await evtGate;
      return { id: e.id, accepted: true };
    });
    await conn.subscribe();

    const slowCall = conn.call("slow");
    slowCall.catch(() => {});
    const delivery = server2.deliver(session, "evt-stop", { type: "noop" });
    delivery.catch(() => {});

    await server2.stop();
    openCallGate();
    openEvtGate();

    try {
      await slowCall;
      expect.unreachable("outstanding call should fail on stop");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }

    try {
      await delivery;
      expect.unreachable("outstanding delivery should fail on stop");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }
  });

  test("client decodes split multi-byte UTF-8 from server correctly", async () => {
    const socketPath = join(mkdtempSync(join(tmpdir(), "host-abi-utf8c-")), "sock");
    const { promise: serverSockReady, resolve: resolveServerSock } =
      Promise.withResolvers<Socket>();
    const mockServer = createServer((sock) => {
      resolveServerSock(sock);
    });
    const { promise: listening, resolve: onListening } = Promise.withResolvers<void>();
    mockServer.listen(socketPath, () => onListening());
    await listening;

    const { promise: connReady, resolve: onConnect } = Promise.withResolvers<Socket>();
    const raw = createConnection(socketPath, () => onConnect(raw));
    const clientSock = await connReady;
    const serverSock = await serverSockReady;
    const conn = new HostAbiConnection(clientSock);

    const bindReq = conn.bind("utf8-sess", 1);
    const frame = JSON.stringify({ id: 1, ok: true, result: { text: "世界" } });
    const buf = Buffer.from(`${frame}\n`, "utf8");
    const splitAt = buf.indexOf(0xe4);
    expect(splitAt).toBeGreaterThan(0);
    serverSock.write(buf.subarray(0, splitAt + 1));
    await once(clientSock, "data");
    serverSock.write(buf.subarray(splitAt + 1));
    await bindReq;

    const callReq = conn.call("echo", "test");
    const callFrame = JSON.stringify({
      id: 2,
      ok: true,
      result: "世界",
    });
    const callBuf = Buffer.from(`${callFrame}\n`, "utf8");
    const callSplit = callBuf.indexOf(0xe4);
    serverSock.write(callBuf.subarray(0, callSplit + 1));
    await once(clientSock, "data");
    serverSock.write(callBuf.subarray(callSplit + 1));
    const callResult = await callReq;
    expect(callResult).toBe("世界");

    const wholeBuf = Buffer.from(
      `${JSON.stringify({ id: 3, ok: true, result: "世界" })}\n`,
      "utf8"
    );
    const wholeReq = conn.call("echo", "control");
    serverSock.write(wholeBuf);
    const wholeResult = await wholeReq;
    expect(wholeResult).toBe("世界");

    conn.close();
    mockServer.close();
  });

  test("server decodes split multi-byte UTF-8 from client correctly", async () => {
    const session = registerSession(uniqueSession("dispatch"));

    const proxyPath = join(mkdtempSync(join(tmpdir(), "host-abi-utf8p-")), "sock");
    const { promise: serverSideReady, resolve: resolveServerSide } =
      Promise.withResolvers<Socket>();
    const proxy = createServer((clientSide) => {
      const upstream = createConnection(server.socketPath, () => {
        resolveServerSide(upstream);
      });
      clientSide.on("data", (chunk) => upstream.write(chunk));
      upstream.on("data", (chunk) => clientSide.write(chunk));
      clientSide.on("close", () => upstream.end());
      upstream.on("close", () => clientSide.end());
    });
    const { promise: proxyListening, resolve: onProxy } = Promise.withResolvers<void>();
    proxy.listen(proxyPath, () => onProxy());
    await proxyListening;

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(proxyPath, () => resolveConn(raw));
    const sock = await connPromise;
    const serverSide = await serverSideReady;

    function readResponse(): Promise<unknown> {
      const { promise, resolve } = Promise.withResolvers<unknown>();
      let respBuf = "";
      const onChunk = (chunk: Buffer) => {
        respBuf += chunk.toString("utf8");
        const nl = respBuf.indexOf("\n");
        if (nl >= 0) {
          sock.removeListener("data", onChunk);
          resolve(JSON.parse(respBuf.slice(0, nl)));
        }
      };
      sock.on("data", onChunk);
      return promise;
    }

    const bindResp = readResponse();
    sock.write(`${JSON.stringify({ id: 1, bind: { session, major: HOST_ABI_MAJOR } })}\n`);
    const bind = await bindResp;
    expect(bind).toEqual(expect.objectContaining({ id: 1, ok: true }));

    const frame = JSON.stringify({
      id: 2,
      call: { method: "echo", params: "世界" },
    });
    const buf = Buffer.from(`${frame}\n`, "utf8");
    const splitAt = buf.indexOf(0xe4);
    expect(splitAt).toBeGreaterThan(0);

    const splitResp = readResponse();
    serverSide.write(buf.subarray(0, splitAt + 1));
    await new Promise((r) => setImmediate(r));
    serverSide.write(buf.subarray(splitAt + 1));
    const resp = await splitResp;
    expect(resp).toEqual(expect.objectContaining({ id: 2, ok: true, result: "世界" }));

    const wholeResp = readResponse();
    serverSide.write(
      Buffer.from(
        `${JSON.stringify({ id: 3, call: { method: "echo", params: "世界" } })}\n`,
        "utf8"
      )
    );
    const whole = await wholeResp;
    expect(whole).toEqual(expect.objectContaining({ id: 3, ok: true, result: "世界" }));

    sock.end();
    proxy.close();
  });

  test("null JSON response rejects pending instead of TypeError", async () => {
    const session = registerSession(uniqueSession("dispatch"));

    const { promise: connPromise, resolve: resolveConn } = Promise.withResolvers<Socket>();
    const raw = createConnection(server.socketPath, () => resolveConn(raw));
    const sock = await connPromise;
    const conn = new HostAbiConnection(sock);

    await conn.bind(session, HOST_ABI_MAJOR);

    const callPromise = conn.call("echo", "test");
    callPromise.catch(() => {});

    sock.write("null\n");

    try {
      await callPromise;
      expect.unreachable("null response should reject pending");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("INVALID_REQUEST");
    }

    conn.close();
  });

  test("coalesced frames in one chunk are all processed", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    const results = await Promise.all([
      conn.call("echo", "first"),
      conn.call("echo", "second"),
      conn.call("echo", "third"),
    ]);

    expect(results).toEqual(["first", "second", "third"]);
    conn.close();
  });

  test("onClose fires after pending calls are rejected", async () => {
    const socketDir2 = mkdtempSync(join(tmpdir(), "host-abi-onclose-"));
    const server2 = await startHostAbiServer({
      hostPid: readPpid(),
      socketDir: socketDir2,
    });
    server2.onMethod("echo", async (_session, params) => params);

    const session = uniqueSession("dispatch");
    server2.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });
    const client = new HostAbiClient({ socketPath: server2.socketPath });
    const conn = await client.connect(session);

    let closeFired = false;
    const { promise: closed, resolve: onClosed } = Promise.withResolvers<void>();

    conn.onClose(() => {
      closeFired = true;
      onClosed();
    });

    await server2.stop();
    await closed;

    expect(closeFired).toBe(true);

    try {
      await conn.call("echo", "post-close");
      expect.unreachable("call after close should reject");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("NOT_CONNECTED");
    }
  });

  test("truly standalone session returns NO_SUBSCRIBER", async () => {
    const session = registerSession(uniqueSession("dispatch"));

    try {
      await server.deliver(session, "evt-standalone", { type: "noop" });
      expect.unreachable("standalone session should reject");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }
  });

  test("subscriber loss returns SUBSCRIBER_DISCONNECTED", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);
    conn.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await conn.subscribe();

    const { promise: closed, resolve: onClosed } = Promise.withResolvers<void>();
    conn.onClose(() => onClosed());
    conn.close();
    await closed;

    try {
      await server.deliver(session, "evt-after-loss", { type: "noop" });
      expect.unreachable("lost subscriber should reject");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }
  });

  test("reconnect on same session after disconnect returns SUBSCRIBER_DISCONNECTED then recovers", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true, result: "first" }));
    await conn1.subscribe();

    const { promise: closed1, resolve: onClosed1 } = Promise.withResolvers<void>();
    conn1.onClose(() => onClosed1());
    conn1.close();
    await closed1;

    try {
      await server.deliver(session, "evt-mid-reconnect", { type: "noop" });
      expect.unreachable("should be SUBSCRIBER_DISCONNECTED between connections");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED");
    }

    const conn2 = await client.connect(session);
    conn2.onEvent(async (e) => ({ id: e.id, accepted: true, result: "reconnected" }));
    await conn2.subscribe();

    const d = await server.deliver(session, "evt-reconnected", { type: "noop" });
    expect(d.result).toBe("reconnected");

    conn2.close();
  });

  test("generation replacement resets everSubscribed to NO_SUBSCRIBER", async () => {
    const session = uniqueSession("dispatch");
    server.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const conn1 = await client.connect(session);
    conn1.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await conn1.subscribe();

    const { promise: closed1, resolve: onClosed1 } = Promise.withResolvers<void>();
    conn1.onClose(() => onClosed1());
    conn1.close();
    await closed1;

    server.register({
      session,
      major: HOST_ABI_MAJOR,
      capabilities: ["subscribe"],
    });

    try {
      await server.deliver(session, "evt-after-regen", { type: "noop" });
      expect.unreachable("new generation without subscriber should be NO_SUBSCRIBER");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }
  });

  test("no subscriber leakage across sessions", async () => {
    const sessionA = registerSession(uniqueSession("dispatch-a"));
    const sessionB = registerSession(uniqueSession("dispatch-b"));
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const connA = await client.connect(sessionA);
    connA.onEvent(async (e) => ({ id: e.id, accepted: true }));
    await connA.subscribe();

    try {
      await server.deliver(sessionB, "evt-b-standalone", { type: "noop" });
      expect.unreachable("session B should be standalone");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }

    connA.close();
  });

  test("setup failure returns NO_SUBSCRIBER not SUBSCRIBER_DISCONNECTED", async () => {
    const session = registerSession(uniqueSession("dispatch"));
    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect(session);

    conn.close();

    try {
      await server.deliver(session, "evt-never-subscribed", { type: "noop" });
      expect.unreachable("connected but never subscribed should be NO_SUBSCRIBER");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError);
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
    }
  });
});
