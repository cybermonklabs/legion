import {
  AckPolicy,
  connect,
  DeliverPolicy,
  type NatsConnection,
  type NatsError,
  StorageType,
  type StoredMsg,
  type StreamInfo,
} from "nats";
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

const streamNotFound = 10059;
const noMessageFound = 10037;

function apiErrorCode(error: unknown): number | undefined {
  return (error as Partial<NatsError> | undefined)?.api_error?.err_code;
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
  const jsm = await nc.jetstreamManager();
  const deadline = Date.now() + Math.ceil(seconds * 1000);
  let info: StreamInfo | undefined;
  while (info === undefined) {
    try {
      info = await jsm.streams.info(stream);
    } catch (error) {
      if (apiErrorCode(error) !== streamNotFound) throw error;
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
      if (apiErrorCode(error) === streamNotFound) return false;
      throw error;
    }
  );
  if (exists) throw new Error(`the bucket ${sessionBucket} exists already`);
  const kv = await nc.jetstream().views.kv(sessionBucket, {
    description: "Envoy session consumers' selection records: each session's current consumer name",
    history: 1,
    storage: StorageType.File,
    replicas: info.config.num_replicas,
  });
  await kv.create(sentinelKey, JSON.stringify(state));
  return state;
}

export async function readCurrent(nc: NatsConnection, sessionId: string): Promise<string> {
  const jsm = await nc.jetstreamManager();
  let message: StoredMsg;
  try {
    message = await jsm.streams.getMessage(`KV_${sessionBucket}`, {
      last_by_subj: `$KV.${sessionBucket}.${sessionId}`,
    });
  } catch (error) {
    if (apiErrorCode(error) === noMessageFound) return "";
    throw error;
  }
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

export interface StoredSubjectMessage {
  subject: string;
  seq: number;
  data: Uint8Array;
}

export async function subjectMessages(
  nc: NatsConnection,
  stream: string,
  subject: string
): Promise<StoredSubjectMessage[]> {
  const jsm = await nc.jetstreamManager();
  const consumer = await jsm.consumers.add(stream, {
    filter_subject: subject,
    ack_policy: AckPolicy.None,
    deliver_policy: DeliverPolicy.All,
  });
  try {
    const messages: StoredSubjectMessage[] = [];
    const pending = consumer.num_pending;
    if (pending === 0) return messages;
    const reader = await nc.jetstream().consumers.get(stream, consumer.name);
    for await (const message of await reader.fetch({ max_messages: pending })) {
      messages.push({ subject: message.subject, seq: message.seq, data: message.data });
      if (messages.length === pending) break;
    }
    if (messages.length !== pending)
      throw new Error(
        `the stream ${stream} held ${pending} messages on ${subject}, and ${messages.length} were read`
      );
    return messages;
  } finally {
    await jsm.consumers.delete(stream, consumer.name);
  }
}

const usage =
  "usage: session-bucket <nats-url> <stream> <seconds>, current <nats-url> <session-id>, or subject <nats-url> <stream> <subject>";

async function main(): Promise<void> {
  const [command, url, operand, last] = process.argv.slice(2);
  if (command === "current") {
    if (!url || !operand) refuse(usage);
    await withConnection(url, async (nc) => {
      process.stdout.write(`${await readCurrent(nc, operand)}\n`);
    });
  } else if (command === "session-bucket") {
    if (!url || !operand || !last) refuse(usage);
    const wait = Number(last);
    if (!Number.isFinite(wait) || wait <= 0)
      refuse(`seconds must be a positive number, not ${last}`);
    await withConnection(url, async (nc) => {
      process.stdout.write(`${JSON.stringify(await createSessionBucket(nc, operand, wait))}\n`);
    });
  } else if (command === "subject") {
    if (!url || !operand || !last) refuse(usage);
    await withConnection(url, async (nc) => {
      const decoder = new TextDecoder();
      for (const { subject, seq, data } of await subjectMessages(nc, operand, last)) {
        process.stdout.write(`${JSON.stringify({ subject, seq, data: decoder.decode(data) })}\n`);
      }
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
