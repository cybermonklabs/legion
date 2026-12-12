// The two steps a proof of Envoy's fresh consumer naming mode (ENVOY_CONSUMER_NAMES=fresh) takes on
// its own throwaway server, which asks for no credential: the selection bucket made as the
// operator's create-bucket makes it, and a session's current consumer read from its selection
// record. packages/envoy/scripts/e2e-local.sh imports both, and scripts/e2e/envoy-session-delivery.sh
// runs them as commands.
//
//   bun scripts/e2e/lib/nats-stream.ts session-bucket <nats-url> <stream> <seconds>
//     waits up to <seconds> for <stream> to exist, then makes the session consumers' selection
//     bucket and its sentinel (createSessionBucket) and prints the sentinel's JSON
//   bun scripts/e2e/lib/nats-stream.ts current <nats-url> <session-id>
//     prints the consumer the session's selection record names now (readCurrent), or an empty
//     line when it names none
import {
  JetStreamApiCodes,
  JetStreamApiError,
  jetstreamManager,
  StorageType,
  type StoredMsg,
  type StreamInfo,
} from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  natsDialFailure,
  natsServersForLog,
} from "../../../packages/envoy-client/src/nats-connection";

function refuse(message: string): never {
  process.stderr.write(`nats-stream: ${message}\n`);
  process.exit(2);
}

// The fresh naming mode's selection bucket of the session consumers, and the key of its sentinel
// (consumernames.SessionBucket and consumernames.SentinelKey, packages/envoy/consumernames/kv.go).
export const sessionBucket = "envoy_session_consumers";
export const sentinelKey = "envoy.bucket";

/** The JetStream API's code of the error this step reads, `undefined` for any other error: a
 *  stream that does not exist is `JetStreamApiCodes.StreamNotFound`. */
function apiErrorCode(error: unknown): number | undefined {
  return error instanceof JetStreamApiError ? error.code : undefined;
}

/**
 * The sentinel the session bucket is made with (consumernames.StoreState), keyed by its own key and
 * naming the session family.
 */
export interface SessionBucketState {
  key: typeof sentinelKey;
  family: "session";
  cutover: "done";
  boundary: number;
}

/**
 * Makes the session consumers' selection bucket as the operator's create-bucket makes it
 * (consumernames.CreateSessionBucket): it waits up to `seconds` for `stream`, the stream the
 * session consumers read, to exist, reads its first sequence, then creates the bucket with one
 * value a key, on file storage, at the stream's own replica count, and writes the sentinel
 * {"key":"envoy.bucket","family":"session","cutover":"done","boundary":B} with B = max(1, that
 * first sequence) as the key's first write. The listener reads only a sentinel that names its own
 * key and a family.
 * A bucket that exists already is refused, as create-bucket refuses it. Answers the sentinel.
 */
export async function createSessionBucket(
  nc: NatsConnection,
  stream: string,
  seconds: number
): Promise<SessionBucketState> {
  const jsm = await jetstreamManager(nc);
  const deadline = Date.now() + Math.ceil(seconds * 1000);
  let info: StreamInfo | undefined;
  while (info === undefined) {
    try {
      info = await jsm.streams.info(stream);
    } catch (error) {
      if (apiErrorCode(error) !== JetStreamApiCodes.StreamNotFound) throw error;
      if (Date.now() >= deadline)
        throw new Error(`the stream ${stream} did not exist within ${seconds} s`);
      await Bun.sleep(250);
    }
  }
  const state: SessionBucketState = {
    key: sentinelKey,
    family: "session",
    cutover: "done",
    boundary: Math.max(1, info.state.first_seq),
  };
  const exists = await jsm.streams.info(`KV_${sessionBucket}`).then(
    () => true,
    (error: unknown) => {
      if (apiErrorCode(error) === JetStreamApiCodes.StreamNotFound) return false;
      throw error;
    }
  );
  if (exists) throw new Error(`the bucket ${sessionBucket} exists already`);
  const kv = await new Kvm(nc).create(sessionBucket, {
    description: "Envoy session consumers' selection records: each session's current consumer name",
    history: 1,
    storage: StorageType.File,
    replicas: info.config.num_replicas,
  });
  await kv.create(sentinelKey, JSON.stringify(state));
  return state;
}

/**
 * The "current command": the consumer the fresh naming mode's selection record of `sessionId`
 * names now, the record's `current` (consumernames.Record) under the key `sessionId` in
 * sessionBucket, read as the listener reads it (the key's last message, from the bucket stream's
 * leader). "" when the record names none, as after the session's clean stop, which leaves the
 * record with no current, and when the bucket holds no record of the session at all. A key whose
 * last message is a delete or purge marker is thrown, as the listener refuses such a session, and
 * so are a value that is not the session's own record (its `key` is another) and a bucket that
 * does not exist.
 */
export async function readCurrent(nc: NatsConnection, sessionId: string): Promise<string> {
  const jsm = await jetstreamManager(nc);
  // nats.js answers a get that found no message (the JetStream API's NoMessageFound) with none.
  const message: StoredMsg | null = await jsm.streams.getMessage(`KV_${sessionBucket}`, {
    last_by_subj: `$KV.${sessionBucket}.${sessionId}`,
  });
  if (message === null) return "";
  const operation = message.header?.get("KV-Operation");
  if (operation === "DEL" || operation === "PURGE")
    throw new Error(
      `the selection record of ${sessionId} in ${sessionBucket} is gone: its last message is a ${operation} marker`
    );
  const record = message.json<{ key?: unknown; current?: unknown }>();
  if (record.key !== sessionId)
    throw new Error(
      `the key ${sessionId} of ${sessionBucket} holds no record of its own: its key is ${JSON.stringify(record.key)}`
    );
  const current = record.current ?? "";
  if (typeof current !== "string")
    throw new Error(
      `the selection record of ${sessionId} in ${sessionBucket} holds a current that is no name: ${JSON.stringify(current)}`
    );
  return current;
}

const usage =
  "usage: session-bucket <nats-url> <stream> <seconds>, or current <nats-url> <session-id>";

async function main(): Promise<void> {
  const [command, url, operand, seconds] = process.argv.slice(2);
  if (command === "current") {
    if (!url || !operand) refuse(usage);
    await withConnection(url, async (nc) => {
      process.stdout.write(`${await readCurrent(nc, operand)}\n`);
    });
  } else if (command === "session-bucket") {
    if (!url || !operand || !seconds) refuse(usage);
    const wait = Number(seconds);
    if (!Number.isFinite(wait) || wait <= 0)
      refuse(`seconds must be a positive number, not ${seconds}`);
    await withConnection(url, async (nc) => {
      process.stdout.write(`${JSON.stringify(await createSessionBucket(nc, operand, wait))}\n`);
    });
  } else {
    refuse(command ? `unknown command ${command}` : usage);
  }
}

// withConnection connects to url, a throwaway server that asks for no credential, runs run on the
// connection and closes it.
async function withConnection(
  url: string,
  run: (nc: NatsConnection) => Promise<void>
): Promise<void> {
  // A failed connect is named, and nats.js's own error left uncaught would print the URL it was
  // given, a credential in it included (a malformed URL's `input`): the line names the server by
  // its argument and the reason as a log may (natsDialFailure), and the error goes no further.
  let nc: NatsConnection;
  try {
    nc = await connect({ servers: url, timeout: 10_000, name: "legion-e2e-nats-stream" });
  } catch (error) {
    process.stderr.write(
      `nats-stream: ${natsDialFailure(natsServersForLog("<nats-url>", 1), error)}\n`
    );
    process.exit(1);
  }
  try {
    await run(nc);
  } finally {
    await nc.close();
  }
}

if (import.meta.main) await main();
