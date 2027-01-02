import { afterEach, beforeEach, expect, test } from "bun:test";
import { HostAbiClient } from "./client";
import { type HostAbiServer, startHostAbiServer } from "./server";
import { HOST_ABI_MAJOR } from "./types";

let server: HostAbiServer;
const registration = { session: "target", major: HOST_ABI_MAJOR, capabilities: ["subscribe"] };
const { session } = registration;

beforeEach(async () => {
  server = await startHostAbiServer({ hostPid: process.ppid });
  server.register(registration);
});
afterEach(async () => {
  await server.stop();
});

function connect() {
  return new HostAbiClient({ socketPath: server.socketPath }).connect(session);
}

test("absent, standalone and unregistered sessions leave the claim for native delivery", async () => {
  let claims = 0;
  const prepare = () => ++claims;
  await expect(server.deliverPrepared(session, "a", prepare)).rejects.toMatchObject({
    code: "NO_SUBSCRIBER",
  });
  server.register({ ...registration, deliveryMode: "standalone" });
  await expect(server.deliverPrepared(session, "a", prepare)).rejects.toMatchObject({
    code: "STANDALONE",
  });
  server.unregister(session);
  await expect(server.deliverPrepared(session, "a", prepare)).rejects.toMatchObject({
    code: "NO_SUBSCRIBER",
  });
  expect(claims).toBe(0);
});

test("a disconnected or superseded subscriber cannot take the next claim", async () => {
  const conn = await connect();
  const seen = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  conn.onEvent(async ({ id }) => {
    seen.resolve();
    await release.promise;
    return { id, accepted: true };
  });
  await conn.subscribe();
  const pending = server.deliver(session, "started", { type: "ready" });
  await seen.promise;
  conn.close();
  await expect(pending).rejects.toMatchObject({ code: "SUBSCRIBER_DISCONNECTED" });
  release.resolve();
  let claims = 0;
  const prepare = () => ++claims;
  await expect(server.deliverPrepared(session, "later", prepare)).rejects.toMatchObject({
    code: "SUBSCRIBER_DISCONNECTED",
  });
  const replacement = await connect();
  await replacement.subscribe();
  server.register(registration);
  await expect(server.deliverPrepared(session, "later", prepare)).rejects.toMatchObject({
    code: "NO_SUBSCRIBER",
  });
  expect(claims).toBe(0);
  replacement.close();
});

test("the subscriber receives one prepared event and a duplicate consumes nothing", async () => {
  const conn = await connect();
  const release = Promise.withResolvers<void>();
  conn.onEvent(async ({ id, data }) => {
    await release.promise;
    return { id, accepted: true, result: data.content };
  });
  await conn.subscribe();
  let claims = 0;
  const prepare = () => ({ type: "note", content: ++claims });
  const { deliverPrepared, deliver } = server;
  const pending = deliverPrepared(session, "a", prepare);
  expect(claims).toBe(1);
  await expect(deliverPrepared(session, "a", prepare)).rejects.toMatchObject({
    code: "DUPLICATE_DELIVERY",
  });
  expect(claims).toBe(1);
  release.resolve();
  expect(await pending).toEqual({ id: "a", accepted: true, result: 1 });
  expect((await deliver(session, "b", { type: "note", content: "original" })).result).toBe(
    "original"
  );
  conn.close();
});

test("preparation and encoding failures leave no pending delivery with the same id", async () => {
  const conn = await connect();
  const received: string[] = [];
  conn.onEvent(async ({ id }) => {
    received.push(id);
    return { id, accepted: true };
  });
  await conn.subscribe();
  await expect(
    server.deliverPrepared(session, "a", () => {
      throw new Error("no claim");
    })
  ).rejects.toThrow("no claim");
  await expect(server.deliverPrepared(session, "a", () => ({ content: 1n }))).rejects.toThrow();
  expect((await server.deliver(session, "a", { type: "retry" })).accepted).toBe(true);
  expect(received).toEqual(["a"]);
  conn.close();
});

test("a receipt waits for the durable record and a second delivery cannot claim it", async () => {
  const connection = await connect();
  const received: unknown[] = [];
  connection.onEvent(async ({ id, data }) => {
    received.push(data);
    return { id, accepted: true, result: data };
  });
  await connection.subscribe();
  const saved = Promise.withResolvers<{ type: string; value: number }>();
  const pending = server.deliverPrepared(session, "a", () => saved.promise);
  await expect(server.deliverPrepared(session, "a", () => 2)).rejects.toMatchObject({ code: "DUPLICATE_DELIVERY" });
  saved.resolve({ type: "message", value: 9 });
  expect((await pending).result).toEqual({ type: "message", value: 9 });
  expect(received).toEqual([{ type: "message", value: 9 }]);
  connection.close();
});

test("a failed save releases the reservation and sends no event", async () => {
  const connection = await connect();
  const seen: string[] = [];
  connection.onEvent(async ({ id }) => { seen.push(id); return { id, accepted: true }; });
  await connection.subscribe();
  const save = Promise.withResolvers<void>();
  const pending = server.deliverPrepared(session, "a", () => save.promise);
  const failure = pending.catch((error: unknown) => error);
  save.reject(new Error("save refused"));
  expect(await failure).toMatchObject({message: "save refused"});
  await server.deliver(session, "again", { type: "message" });
  expect(seen).toEqual(["again"]);
  connection.close();
});

test("a subscriber replacement during a save cannot take the old event", async () => {
  const original = await connect();
  const received: string[] = [];
  const observe = async ({ id }: {id: string}) => { received.push(id); return {id,accepted:true}; };
  original.onEvent(observe);
  await original.subscribe();
  const saved = Promise.withResolvers<unknown>();
  const previous = server.deliverPrepared(session, "a", () => saved.promise);
  const rejected = previous.catch((error: unknown) => error);
  server.register(registration);
  const current = await connect();
  current.onEvent(observe);
  await current.subscribe();
  saved.resolve({type:"message"});
  expect(await rejected).toMatchObject({code: "SUBSCRIBER_DISCONNECTED"});
  await server.deliver(session, "after", { type:"message" });
  expect(received).toEqual(["after"]);
  current.close();
  original.close();
});
