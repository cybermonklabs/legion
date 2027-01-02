import { afterEach, beforeEach, expect, test } from "bun:test";
import * as api from "./index";
import { HOST_ABI_MAJOR, HostAbiClient, type HostAbiServer, startHostAbiServer } from "./index";
import type { HostSession } from "./subscriptions";

let owner: HostAbiServer;
const registration = { major: HOST_ABI_MAJOR, capabilities: ["person-turn"] };
let close: (() => void) | undefined;
beforeEach(async () => {
  owner = await startHostAbiServer({ hostPid: process.ppid });
});
afterEach(async () => {
  close?.();
  close = undefined;
  await owner.stop();
});

async function start() {
  const attached: HostSession[] = [];
  const waiting = new Map<string, ReturnType<typeof Promise.withResolvers<HostSession>>>();
  function attachment(session: string) {
    let next = waiting.get(session);
    if (!next) {
      next = Promise.withResolvers<HostSession>();
      waiting.set(session, next);
    }
    return next;
  }
  const service = await api.followHostSessions({
    resolve: async () => owner.socketPath,
    dependency: "test-envoy",
    handler: (lease) => async (event) => ({
      id: event.id,
      accepted: !lease.signal.aborted,
      result: lease.session,
    }),
    ready: (lease) => {
      attached.push(lease);
      attachment(lease.session).resolve(lease);
    },
  });
  close = service.close;
  return {
    service,
    attached,
    next: (id: string) => {
      const p = attachment(id).promise;
      return p.then((lease) => {
        waiting.delete(id);
        return lease;
      });
    },
  };
}

test("a binding for a retired generation cannot capture the new registration", async () => {
  const old = owner.register({ ...registration, session: "moving" });
  owner.register({ ...registration, session: "moving" });
  const client = new HostAbiClient({ socketPath: owner.socketPath });
  await expect(client.connect("moving", old)).rejects.toMatchObject({ code: "UNKNOWN_SESSION" });
});

test("Dispatch finds a late helper, adopts the next session and retires only the old one", async () => {
  owner.register({ ...registration, session: "old" });
  const { service, next } = await start();
  const old = await next("old");
  expect((await owner.deliver("old", "first", {})).result).toBe("old");
  owner.register({ ...registration, session: "helper" });
  const helper = await next("helper");
  owner.register({ ...registration, session: "adopted" });
  owner.unregister("old");
  const adopted = await next("adopted");
  expect(old.signal.aborted).toBe(true);
  expect(service.sessions.has("old")).toBe(false);
  expect(helper.signal.aborted).toBe(false);
  expect((await owner.deliver("helper", "same", {})).result).toBe("helper");
  expect((await owner.deliver("adopted", "same", {})).result).toBe("adopted");
  service.close();
  expect(adopted.signal.aborted).toBe(true);
  expect(helper.signal.aborted).toBe(true);
  expect(service.sessions.size).toBe(0);
});

test("only the replacement gets mail even when the previous socket closes late", async () => {
  const { service, next } = await start();
  owner.register({ ...registration, session: "home" });
  const old = await next("home");
  const generation = owner.register({ ...registration, session: "home" });
  const current = await next("home");
  old.connection.close();
  expect(old.signal.aborted).toBe(true);
  expect(current.generation).toBe(generation);
  expect(service.sessions.get("home")).toBe(current);
  expect((await owner.deliver("home", "new", {})).accepted).toBe(true);
});

test("a new owner can use the original session name and generation after a restart", async () => {
  owner.register({ ...registration, session: "home" });
  const { next } = await start();
  const prior = await next("home");
  const first = owner;
  owner = await startHostAbiServer({ hostPid: process.ppid });
  owner.register({ ...registration, session: "home" });
  await first.stop();
  const current = await next("home");
  expect(prior.signal.aborted).toBe(true);
  expect(current.generation).toBe(prior.generation);
  expect((await owner.deliver("home", "new", {})).accepted).toBe(true);
});

test("a standalone host permits commands without publishing a person-turn subscriber", async () => {
  owner.onMethod("ping", async (s) => s);
  owner.register({ ...registration, session: "solo", deliveryMode: "standalone" });
  const { next } = await start();
  const lease = await next("solo");
  expect(await lease.connection.call("ping")).toBe("solo");
  expect(lease.subscribed).toBe(false);
  await expect(owner.deliver("solo", "ignored", {})).rejects.toMatchObject({ code: "STANDALONE" });
});

test("all existing thread leases are ready at startup, including standalone threads", async () => {
  owner.register({ ...registration, session: "first" });
  owner.register({ ...registration, session: "other" });
  owner.register({ ...registration, session: "native", deliveryMode: "standalone" });
  const { service } = await start();
  expect([...service.sessions.keys()].sort()).toEqual(["first", "native", "other"]);
  expect(service.sessions.get("native")?.subscribed).toBe(false);
  expect((await owner.deliver("first", "immediate", {})).result).toBe("first");
  expect(service.sessions.has("unregistered")).toBe(false);
});

test("a second Dispatch process can run commands while only one receives each person turn", async () => {
  const received: string[] = [];
  const attached = Promise.withResolvers<void>();
  const follow = (name: string) =>
    api.followHostSessions({
      resolve: async () => owner.socketPath,
      dependency: "test-envoy",
      handler:
        (lease) =>
        async ({ id }) => {
          received.push(`${name}:${id}`);
          return { id, accepted: !lease.signal.aborted };
        },
      ready: (lease) => {
        if (name === "second" && lease.subscribed) attached.resolve();
      },
    });
  owner.onMethod("lookup-thread", async (id) => ({ session_id: id }));
  owner.register({ ...registration, session: "first-thread" });
  const first = await follow("first");
  close = first.close;
  const second = await follow("second");
  close = () => {
    first.close();
    second.close();
  };
  const session = "first-thread";
  expect(first.sessions.get(session)?.subscribed).toBe(true);
  expect(second.sessions.get(session)?.subscribed).toBe(false);
  const other = second.sessions.get(session);
  expect(await other?.connection.call("lookup-thread")).toEqual({ session_id: session });
  expect(second.sessions.has("unregistered")).toBe(false);
  expect((await owner.deliver(session, "one", {})).accepted).toBe(true);
  expect(received).toEqual(["first:one"]);
  first.close();
  await attached.promise;
  expect((await owner.deliver(session, "two", {})).accepted).toBe(true);
  expect(received).toEqual(["first:one", "second:two"]);
  owner.unregister(session);
  await expect(other?.connection.call("lookup-thread")).rejects.toBeInstanceOf(api.HostAbiError);
});
