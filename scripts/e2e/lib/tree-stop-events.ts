import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import {
  type JetStreamManager,
  type JsMsg,
  jetstream,
  jetstreamManager,
  type StoredMsg,
} from "@nats-io/jetstream";
import { headers, type NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

const stream = "ENVOY_NOTIFICATIONS";

const usage =
  "usage: tree-stop-events.ts events --nats URL --project KEY --issue KEY | capture --nats URL --seq N --issue KEY --dispatch-seq N --dispatch-event ID | withhold --nats URL --seq N | deliver --nats URL --held FILE | consumers --nats URL --project KEY";

type IssueEvent = {
  stream_seq: number;
  subject: string;
  event_id: string;
  type: string;
  dispatch_seq: number | null;
  parent: string | null;
  changed: string[];
};

function refuse(message: string): never {
  process.stderr.write(`tree-stop-events: ${message}\n`);
  process.exit(2);
}

function objectOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function dispatchFrame(data: Uint8Array) {
  try {
    const envelope = objectOf(JSON.parse(new TextDecoder().decode(data)));
    if (typeof envelope?.payload !== "string") return undefined;
    const event = objectOf(JSON.parse(envelope.payload));
    return event === undefined ? undefined : { envelope, event };
  } catch {
    return undefined;
  }
}

function issueEvent(message: JsMsg, issue: string): IssueEvent | undefined {
  const frame = dispatchFrame(message.data);
  if (frame === undefined || frame.event.issue_key !== issue) return undefined;
  const { envelope, event } = frame;
  const fields = objectOf(event.payload) ?? {};
  const changed = Array.isArray(fields.changed)
    ? fields.changed.filter((field): field is string => typeof field === "string")
    : [];
  return {
    stream_seq: message.seq,
    subject: message.subject,
    event_id: typeof envelope.event_id === "string" ? envelope.event_id : "",
    type: typeof event.type === "string" ? event.type : "",
    dispatch_seq: typeof event.seq === "number" ? event.seq : null,
    parent: typeof fields.parent === "string" ? fields.parent : null,
    changed,
  };
}

async function events(nc: NatsConnection, project: string, issue: string): Promise<IssueEvent[]> {
  const js = jetstream(nc);
  const found: IssueEvent[] = [];
  let unread = 0;
  for (const filter of [
    `notifications.dispatch.issue.${issue}.>`,
    `notifications.dispatch.issue.${project}.${issue}.>`,
  ]) {
    const consumer = await js.consumers.get(stream, { filter_subjects: filter });
    const batch = await consumer.fetch({ max_messages: 1_000, expires: 3_000 });
    let pending = 0;
    for await (const message of batch) {
      pending = message.info.pending;
      const event = issueEvent(message, issue);
      if (event === undefined) unread += 1;
      else found.push(event);
      if (pending === 0) break;
    }
    if (pending !== 0)
      throw new Error(`${filter} holds ${pending} more messages than one read of 1000 took`);
  }
  if (unread > 0)
    process.stderr.write(
      `tree-stop-events: ${unread} stored message(s) under ${issue}'s subjects are no Dispatch event of ${issue}\n`
    );
  return found.sort((left, right) => left.stream_seq - right.stream_seq);
}

type MessageCopy = {
  from_seq: number;
  subject: string;
  event_id: string;
  original_msg_id: string;
  header: [string, string][];
  data: string;
};

type CaptureIdentity = {
  issue: string;
  dispatch_seq: number;
  dispatch_event: number;
};

type WithheldMessage = MessageCopy & { withheld: boolean; stream_answer: string };
type CapturedMessage = MessageCopy &
  CaptureIdentity & { captured: true; withheld: false; stream_answer: string };
type HeldMessage = WithheldMessage | CapturedMessage;

function envelopeID(data: Uint8Array): string {
  try {
    const envelope = objectOf(JSON.parse(new TextDecoder().decode(data)));
    return typeof envelope?.event_id === "string" ? envelope.event_id : "";
  } catch {
    return "";
  }
}

async function storedAnswer(jsm: JetStreamManager, seq: number): Promise<string> {
  return (await jsm.streams.getMessage(stream, { seq })) === null ? "no message found" : "";
}

function copyMessage(stored: StoredMsg, seq: number, eventID: string): MessageCopy {
  const header: [string, string][] = [];
  let original = "";
  for (const key of stored.header.keys()) {
    const name = key.toLowerCase();
    if (name === "nats-msg-id") original = stored.header.get(key);
    if (name.startsWith("nats-")) continue;
    for (const value of stored.header.values(key)) header.push([key, value]);
  }
  return {
    from_seq: seq,
    subject: stored.subject,
    event_id: eventID,
    original_msg_id: original,
    header,
    data: Buffer.from(stored.data).toString("base64"),
  };
}

function requireCaptureIdentity(data: Uint8Array, identity: CaptureIdentity): string {
  const eventID = `dispatch-${identity.dispatch_event}`;
  const frame = dispatchFrame(data);
  if (
    frame?.envelope.source !== "dispatch" ||
    frame.envelope.event_id !== eventID ||
    frame.event.issue_key !== identity.issue ||
    frame.event.seq !== identity.dispatch_seq ||
    frame.event.id !== identity.dispatch_event
  )
    throw new Error(
      `the stream message does not carry the exact Dispatch identity ${identity.issue} seq ${identity.dispatch_seq} event ${identity.dispatch_event}`
    );
  return eventID;
}

async function capture(
  nc: NatsConnection,
  seq: number,
  identity: CaptureIdentity
): Promise<CapturedMessage> {
  const jsm = await jetstreamManager(nc);
  const stored = await jsm.streams.getMessage(stream, { seq });
  if (stored === null) throw new Error(`${stream} holds no message ${seq}`);
  const eventID = requireCaptureIdentity(stored.data, identity);
  return {
    ...copyMessage(stored, seq, eventID),
    ...identity,
    captured: true,
    withheld: false,
    stream_answer: "",
  };
}

async function withhold(nc: NatsConnection, seq: number): Promise<WithheldMessage> {
  const jsm = await jetstreamManager(nc);
  const stored = await jsm.streams.getMessage(stream, { seq });
  if (stored === null) throw new Error(`${stream} holds no message ${seq}`);
  const eventID = envelopeID(stored.data);
  if (eventID === "")
    throw new Error(
      `${stream} message ${seq} carries no event_id, so it is no Dispatch event to withhold`
    );
  if (!(await jsm.streams.deleteMessage(stream, seq)))
    throw new Error(`${stream} kept message ${seq}, which a consumer can still take`);
  const answer = await storedAnswer(jsm, seq);
  return { ...copyMessage(stored, seq, eventID), withheld: answer !== "", stream_answer: answer };
}

function heldOf(path: string): HeldMessage {
  let parsed: unknown;
  try {
    parsed = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    refuse(
      `--held ${path} is no readable JSON: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const held = objectOf(parsed);
  if (
    held === undefined ||
    (held.withheld !== true && (held.withheld !== false || held.captured !== true)) ||
    typeof held.from_seq !== "number" ||
    typeof held.subject !== "string" ||
    held.subject === "" ||
    typeof held.event_id !== "string" ||
    typeof held.original_msg_id !== "string" ||
    typeof held.data !== "string" ||
    !Array.isArray(held.header)
  )
    refuse(`--held ${path} is no capture or answer of withhold`);
  const header: [string, string][] = [];
  for (const entry of held.header) {
    if (
      !Array.isArray(entry) ||
      entry.length !== 2 ||
      typeof entry[0] !== "string" ||
      typeof entry[1] !== "string"
    )
      refuse(`--held ${path} holds a header that is no pair of a name and a value`);
    header.push([entry[0], entry[1]]);
  }
  const copy: MessageCopy = {
    from_seq: held.from_seq,
    subject: held.subject,
    event_id: held.event_id,
    original_msg_id: held.original_msg_id,
    header,
    data: held.data,
  };
  const stream_answer = typeof held.stream_answer === "string" ? held.stream_answer : "";
  if (held.withheld === true) return { ...copy, withheld: true, stream_answer };
  if (
    typeof held.issue !== "string" ||
    held.issue === "" ||
    typeof held.dispatch_seq !== "number" ||
    !Number.isSafeInteger(held.dispatch_seq) ||
    held.dispatch_seq < 1 ||
    typeof held.dispatch_event !== "number" ||
    !Number.isSafeInteger(held.dispatch_event) ||
    held.dispatch_event < 1
  )
    refuse(`--held ${path} has no exact Dispatch identity`);
  return {
    ...copy,
    issue: held.issue,
    dispatch_seq: held.dispatch_seq,
    dispatch_event: held.dispatch_event,
    captured: true,
    withheld: false,
    stream_answer,
  };
}

async function deliver(nc: NatsConnection, held: HeldMessage) {
  const jsm = await jetstreamManager(nc);
  const copied = headers();
  for (const [key, value] of held.header) copied.append(key, value);
  const data = Buffer.from(held.data, "base64");
  let captureIdentity: CaptureIdentity | undefined;
  let suffix = `.late.${Date.now()}`;
  if ("captured" in held) {
    const { issue, dispatch_seq, dispatch_event } = held;
    captureIdentity = { issue, dispatch_seq, dispatch_event };
    const original = await jsm.streams.getMessage(stream, { seq: held.from_seq });
    if (
      original === null ||
      original.subject !== held.subject ||
      !data.equals(original.data) ||
      requireCaptureIdentity(data, captureIdentity) !== held.event_id
    )
      throw new Error(`${stream} message ${held.from_seq} no longer matches the capture`);
    suffix = `.replay.${crypto.randomUUID()}`;
  }
  const msgID = `${held.original_msg_id || `seq-${held.from_seq}`}${suffix}`;
  const ack = await jetstream(nc).publish(held.subject, data, { msgID, headers: copied });
  const back = await jsm.streams.getMessage(stream, { seq: ack.seq });
  if (back === null) throw new Error(`${stream} holds no message ${ack.seq}, which it just stored`);
  return {
    ...captureIdentity,
    from_seq: held.from_seq,
    subject: held.subject,
    event_id: held.event_id,
    original_msg_id: held.original_msg_id,
    msg_id: msgID,
    stream: ack.stream,
    seq: ack.seq,
    duplicate: ack.duplicate,
    same_subject: back.subject === held.subject,
    same_data: data.equals(back.data),
  };
}

type DispatchConsumer = {
  name: string;
  filters: string[];
  ack_floor: number;
  delivered: number;
  num_pending: number;
  num_ack_pending: number;
  num_redelivered: number;
};

async function consumers(nc: NatsConnection, project: string): Promise<DispatchConsumer[]> {
  const jsm = await jetstreamManager(nc);
  const logical = `legion-go-${project}-dispatch`;
  const found: DispatchConsumer[] = [];
  for await (const info of jsm.consumers.list(stream)) {
    const named =
      info.name === logical ||
      info.name.startsWith(`${logical}~`) ||
      Object.values(info.config.metadata ?? {}).includes(logical);
    if (!named) continue;
    found.push({
      name: info.name,
      filters:
        info.config.filter_subjects ??
        (info.config.filter_subject ? [info.config.filter_subject] : []),
      ack_floor: info.ack_floor.stream_seq,
      delivered: info.delivered.stream_seq,
      num_pending: info.num_pending,
      num_ack_pending: info.num_ack_pending,
      num_redelivered: info.num_redelivered,
    });
  }
  return found;
}

function required(value: string | undefined, name: string): string {
  if (value === undefined || value === "") refuse(`${name} is required: ${usage}`);
  return value;
}

function positiveInteger(value: string | undefined, flag: string): number {
  const number = Number(required(value, flag));
  if (!Number.isSafeInteger(number) || number < 1)
    refuse(`${flag} must be a positive integer, not ${value}`);
  return number;
}

async function main(): Promise<void> {
  const { positionals, values } = (() => {
    try {
      return parseArgs({
        args: process.argv.slice(2),
        allowPositionals: true,
        options: {
          nats: { type: "string" },
          project: { type: "string" },
          issue: { type: "string" },
          seq: { type: "string" },
          "dispatch-seq": { type: "string" },
          "dispatch-event": { type: "string" },
          held: { type: "string" },
        },
      });
    } catch (error) {
      refuse(`${error instanceof Error ? error.message : String(error)}: ${usage}`);
    }
  })();
  const [command] = positionals;
  if (
    positionals.length !== 1 ||
    !["events", "capture", "withhold", "deliver", "consumers"].includes(command ?? "")
  )
    refuse(usage);
  const url = required(values.nats, "--nats");
  const seq =
    command === "withhold" || command === "capture" ? positiveInteger(values.seq, "--seq") : 0;
  const held = command === "deliver" ? heldOf(required(values.held, "--held")) : undefined;
  const project =
    command === "events" || command === "consumers" ? required(values.project, "--project") : "";
  const issue =
    command === "events" || command === "capture" ? required(values.issue, "--issue") : "";
  const identity =
    command === "capture"
      ? {
          issue,
          dispatch_seq: positiveInteger(values["dispatch-seq"], "--dispatch-seq"),
          dispatch_event: positiveInteger(values["dispatch-event"], "--dispatch-event"),
        }
      : undefined;
  const nc = await connect({
    servers: url,
    timeout: 10_000,
    name: "legion-e2e-tree-stop-events",
  });
  try {
    if (command === "events") {
      for (const event of await events(nc, project, issue)) console.log(JSON.stringify(event));
    } else if (identity !== undefined) {
      console.log(JSON.stringify(await capture(nc, seq, identity)));
    } else if (command === "withhold") {
      console.log(JSON.stringify(await withhold(nc, seq)));
    } else if (held !== undefined) {
      console.log(JSON.stringify(await deliver(nc, held)));
    } else {
      console.log(JSON.stringify(await consumers(nc, project)));
    }
  } finally {
    await nc.close();
  }
}

if (import.meta.main) {
  try {
    await main();
  } catch (error) {
    process.stderr.write(
      `tree-stop-events: ${error instanceof Error ? error.message : String(error)}\n`
    );
    process.exit(1);
  }
}
