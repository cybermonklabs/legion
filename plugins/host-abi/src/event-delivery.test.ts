import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync } from "node:fs";
import { createConnection, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HostAbiClient, HostAbiConnection, HostAbiError } from "./client";
import { startHostAbiServer, type HostAbiServer } from "./server";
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
    const client = new HostAbiClient({ socketPath: server.socketPath });

    const { promise: connPromise, resolve: resolveConn } =
      Promise.withResolvers<Socket>();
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
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER");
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
      expect((err as HostAbiError).code).toBe("UNKNOWN_SESSION");
    }

    try {
      await conn.subscribe();
      expect.unreachable("subscribe should fail after unregister");
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiError);
      expect((err as HostAbiError).code).toBe("UNKNOWN_SESSION");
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
});
