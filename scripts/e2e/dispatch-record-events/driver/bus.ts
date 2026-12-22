// The run's NATS. The recorder (the `record` phase) writes every message under
// notifications.dispatch.> to bus.jsonl, one line per message: its subject and the Dispatch event
// its envelope carries. The checks read that file, and streamCounts reads what the
// ENVOY_NOTIFICATIONS stream holds, which the event store's writer reads.
import { appendFileSync, existsSync, readFileSync } from "node:fs";

import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

import { sleep } from "./clock";
import type { Json } from "./http";
import { options } from "./options";
import { logAfter } from "./reads";
import { recordTypes } from "./records";
import { check, note } from "./report";

export interface Frame {
  subject: string;
  event: Json;
}

export function frames(): Frame[] {
  if (!existsSync(options.busFile)) return [];
  return readFileSync(options.busFile, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Frame);
}

export async function framesOf(eventId: number, want: number, waitMs = 10_000): Promise<Frame[]> {
  const deadline = Date.now() + waitMs;
  for (;;) {
    const found = frames().filter((frame) => frame.event.id === eventId);
    if (found.length >= want || Date.now() > deadline) return found;
    await sleep(200);
  }
}

export async function record(): Promise<void> {
  const nc = await connect({ name: "dispatch-record-events-recorder", servers: options.natsUrl });
  const subscription = nc.subscribe("notifications.dispatch.>");
  const stop = () => {
    subscription.unsubscribe();
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  for await (const message of subscription) {
    let envelope: Json = {};
    try {
      envelope = message.json<Json>();
    } catch {
      envelope = {};
    }
    let event: Json = {};
    try {
      event =
        typeof envelope.payload === "string"
          ? JSON.parse(envelope.payload)
          : (envelope.payload ?? {});
    } catch {
      event = {};
    }
    appendFileSync(options.busFile, `${JSON.stringify({ event, subject: message.subject })}\n`);
  }
  await nc.close();
}

export async function streamCounts(key: string): Promise<void> {
  const nc: NatsConnection = await connect({
    name: "dispatch-record-events-stream",
    servers: options.natsUrl,
  });
  const jsm = await jetstreamManager(nc);
  const records =
    (
      await jsm.streams.info("ENVOY_NOTIFICATIONS", {
        subjects_filter: "notifications.dispatch.record.>",
      })
    ).state.subjects ?? {};
  const issues =
    (
      await jsm.streams.info("ENVOY_NOTIFICATIONS", {
        subjects_filter: "notifications.dispatch.issue.>",
      })
    ).state.subjects ?? {};
  await nc.close();
  const stored = Object.values(records).reduce((sum, count) => sum + Number(count), 0);
  const onIssueSubjects = Object.entries(issues).filter(([subject]) =>
    recordTypes.some((type) => subject.endsWith(`.${type}`))
  );
  const rows = (await logAfter(0)).filter(
    (event) => recordTypes.includes(event.type) && event.payload?.issue === key
  ).length;
  note(`ENVOY_NOTIFICATIONS: ${JSON.stringify(records)}`);
  check(
    "ENVOY_NOTIFICATIONS holds one record-family message per record row, and no record under the issue subjects",
    rows > 0 && stored === rows && onIssueSubjects.length === 0,
    {
      on_issue_subjects: onIssueSubjects,
      rows,
      stored,
    }
  );
}
