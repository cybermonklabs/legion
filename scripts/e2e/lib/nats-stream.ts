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

export const sessionBucket = "envoy_session_consumers";
export const sentinelKey = "envoy.bucket";

function apiErrorCode(error: unknown): number | undefined {
  return error instanceof JetStreamApiError ? error.code : undefined;
}

export interface SessionBucketState {
  key: typeof sentinelKey;
  family: "session";
  cutover: "done";
  boundary: number;
}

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

async function withConnection(
  url: string,
  run: (nc: NatsConnection) => Promise<void>
): Promise<void> {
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
