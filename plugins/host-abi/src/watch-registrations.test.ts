import { afterEach, beforeEach, expect, test } from "bun:test";
import { HostAbiClient } from "./client";
import { type HostAbiServer, startHostAbiServer } from "./server";
import { HOST_ABI_MAJOR, type HostAbiRegistrationEvent } from "./types";

let server: HostAbiServer;
let client: HostAbiClient;
const registration = { major: HOST_ABI_MAJOR, capabilities: ["person-turn"] };

beforeEach(async () => {
  server = await startHostAbiServer({ hostPid: process.ppid });
  client = new HostAbiClient({ socketPath: server.socketPath });
});
afterEach(async () => {
  await server.stop();
});

test("discovery includes current sessions and follows helpers, adoption and replacement in order", async () => {
  const first = server.register({ ...registration, session: "old" });
  const events: HostAbiRegistrationEvent[] = [];
  const ended = Promise.withResolvers<void>();
  const watch = await client.watchRegistrations((event) => {
    events.push(event);
    if (event.type === "unregistered" && event.session === "old") ended.resolve();
  });
  expect(events).toEqual([{ type: "registered", session: "old", generation: first }]);
  const added = server.register({ ...registration, session: "helper" });
  const renewed = server.register({ ...registration, session: "helper" });
  const next = server.register({ ...registration, session: "adopted" });
  server.unregister("old");
  await ended.promise;
  expect(events.slice(1)).toEqual([
    { type: "registered", session: "helper", generation: added },
    { type: "generation_replaced", session: "helper", generation: renewed },
    { type: "registered", session: "adopted", generation: next },
    { type: "unregistered", session: "old", generation: first },
  ]);
  await expect(watch.bind("helper", HOST_ABI_MAJOR)).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  await expect(watch.call("ping")).rejects.toMatchObject({ code: "NOT_CONNECTED" });
  await expect(watch.subscribe()).rejects.toMatchObject({ code: "NOT_CONNECTED" });
  await expect(watch.watch("helper", HOST_ABI_MAJOR)).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  watch.close();
});

test("an empty registration watch receives a later session and cancellation closes it", async () => {
  const stop = new AbortController();
  const seen = Promise.withResolvers<HostAbiRegistrationEvent>();
  const watch = await client.watchRegistrations(seen.resolve, stop.signal);
  const generation = server.register({
    ...registration,
    session: "late",
    deliveryMode: "standalone",
  });
  expect(await seen.promise).toEqual({
    type: "registered",
    session: "late",
    generation,
    deliveryMode: "standalone",
  });
  const closed = Promise.withResolvers<void>();
  watch.onClose(closed.resolve);
  stop.abort();
  await closed.promise;
  await expect(client.watchRegistrations(() => {}, stop.signal)).rejects.toMatchObject({
    code: "NOT_CONNECTED",
  });
});

test("a subscriber socket cannot also discover registrations", async () => {
  server.register({ ...registration, session: "owner" });
  const bound = await client.connect("owner");
  await expect(bound.watchRegistrations(HOST_ABI_MAJOR)).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  bound.close();
  const { connection } = await client.watchSession("owner", () => {});
  await expect(connection.watchRegistrations(HOST_ABI_MAJOR)).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  connection.close();
});

test("an unrelated process or incompatible protocol sees no registered sessions", async () => {
  const other = await startHostAbiServer({ hostPid: 2147483647 });
  const events: HostAbiRegistrationEvent[] = [];
  try {
    other.register({ ...registration, session: "foreign" });
    server.register({ ...registration, session: "home" });
    const remote = new HostAbiClient({ socketPath: other.socketPath });
    const wrong = new HostAbiClient({ socketPath: server.socketPath, major: HOST_ABI_MAJOR + 1 });
    await expect(remote.watchRegistrations((event) => events.push(event))).rejects.toMatchObject({
      code: "UNAUTHORIZED_CALLER",
    });
    await expect(wrong.watchRegistrations((event) => events.push(event))).rejects.toMatchObject({
      code: "MAJOR_MISMATCH",
    });
    expect(events).toEqual([]);
  } finally {
    await other.stop();
  }
});
