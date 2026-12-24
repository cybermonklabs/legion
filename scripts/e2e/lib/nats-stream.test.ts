import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Subprocess } from "bun";
import { connect, type NatsConnection, StringCodec } from "nats";
import { subjectMessages } from "./nats-stream";

const store = mkdtempSync(join(tmpdir(), "nats-stream-"));
const codec = StringCodec();
let server: Subprocess<"ignore", "ignore", "pipe"> | undefined;
let nc: NatsConnection;

beforeAll(async () => {
  const spawned = Bun.spawn(
    [
      process.env.TESTNATS_SERVER_2_15_4 ?? "nats-server",
      "-js",
      "-a",
      "127.0.0.1",
      "-p",
      "-1",
      "-sd",
      store,
    ],
    { stdin: "ignore", stdout: "ignore", stderr: "pipe" }
  );
  server = spawned;
  const listening = Promise.withResolvers<string>();
  void (async () => {
    let said = "";
    for await (const chunk of spawned.stderr) {
      said += codec.decode(chunk);
      const address = /Listening for client connections on (127\.0\.0\.1:\d+)/.exec(said);
      if (address !== null) listening.resolve(address[1]);
    }
    listening.reject(new Error(`nats-server ended before it listened:\n${said}`));
  })();
  nc = await connect({ servers: `nats://${await listening.promise}` });
  const jsm = await nc.jetstreamManager();
  await jsm.streams.add({ name: "EVENTS", subjects: ["notifications.>"] });
  const js = nc.jetstream();
  for (const [subject, body] of [
    ["notifications.dispatch.issue.ENG.ENG-1.work.session_requested", "first"],
    ["notifications.dispatch.issue.ENG.ENG-1.comment.created", "other subject"],
    ["notifications.dispatch.issue.ENG.ENG-2.work.session_requested", "other issue"],
    ["notifications.dispatch.issue.ENG.ENG-1.work.session_requested", "second"],
  ] as const) {
    await js.publish(subject, codec.encode(body));
  }
});

afterAll(async () => {
  await nc?.close();
  server?.kill();
  await server?.exited;
  rmSync(store, { recursive: true, force: true });
});

test("the stored messages of one subject come back in stream order, and no other subject's", async () => {
  const subject = "notifications.dispatch.issue.ENG.ENG-1.work.session_requested";
  const messages = await subjectMessages(nc, "EVENTS", subject);
  expect(messages.map(({ seq, subject: on, data }) => [seq, on, codec.decode(data)])).toEqual([
    [1, subject, "first"],
    [4, subject, "second"],
  ]);
});

test("a subject the stream holds no message on reads as no message", async () => {
  expect(
    await subjectMessages(nc, "EVENTS", "notifications.dispatch.issue.ENG.ENG-3.issue.close_basis")
  ).toEqual([]);
});

test("a stream that does not exist is an error, not an empty subject", async () => {
  await expect(
    subjectMessages(nc, "MISSING", "notifications.dispatch.issue.ENG.ENG-1.work.session_requested")
  ).rejects.toThrow();
});

test("reading a subject leaves no consumer on the stream", async () => {
  const jsm = await nc.jetstreamManager();
  await subjectMessages(nc, "EVENTS", "notifications.>");
  const consumers = await jsm.consumers.list("EVENTS").next();
  expect(consumers).toEqual([]);
});
