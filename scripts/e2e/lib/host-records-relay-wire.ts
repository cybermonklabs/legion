import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { connect, StringCodec, type NatsConnection } from "nats";
import { record, until, type Json } from "./host-records-runtime";
import type { Rig } from "./host-records-host";

const codec = StringCodec();
export class Relay {
  readonly deliveries: Json[] = [];
  readonly replies: Json[] = [];
  readonly turns: Json[] = [];
  readonly gaps: Json[] = [];
  readonly replySubjects = new Set<string>();
  failure?: Error;
  private constructor(readonly rig: Rig, readonly connection: NatsConnection, readonly evidence: string) {}
  static async open(rig: Rig, evidence: string): Promise<Relay> {
    const relay = new Relay(rig, await connect({ servers: rig.localNats, name: "host-records-proof", timeout: 10_000 }), evidence);
    relay.connection.subscribe("notifications.envoy.deliver.*", { callback(error, message) {
      if (error) { relay.failure = error; return; }
      const row = { at: Date.now(), session: message.subject.slice("notifications.envoy.deliver.".length), data: codec.decode(message.data), reply: message.reply, headers: Object.fromEntries(message.headers ?? []) };
      relay.deliveries.push(row); if (message.reply) relay.replySubjects.add(message.reply); record(evidence, { kind: "delivery", ...row });
    } });
    for (const subject of ["notifications.envoy.relayreply.>", "_INBOX.>"]) relay.connection.subscribe(subject, { callback(error, message) {
      if (error) { relay.failure = error; return; }
      if (!relay.replySubjects.has(message.subject)) return;
      const row = { at: Date.now(), subject: message.subject, data: codec.decode(message.data) };
      relay.replies.push(row); record(evidence, { kind: "reply", ...row });
    } });
    relay.connection.subscribe("agentstream.*.frames", { callback(error, message) {
      if (error) { relay.failure = error; return; }
      const row = { at: Date.now(), session: message.subject.split(".")[1], frame: JSON.parse(codec.decode(message.data)) };
      relay.turns.push(row); record(evidence, { kind: "host-frame", ...row });
    } });
    await relay.connection.flush();
    return relay;
  }
  async post(base: string, path: string, body: Json, person = false): Promise<Json> {
    const response = await fetch(`${base}${path}`, { method: "POST", headers: { "content-type": "application/json", ...(person ? { "X-Dispatch-User": "host-records-proof" } : {}) }, body: JSON.stringify(body), signal: AbortSignal.timeout(30_000) });
    const raw = await response.text();
    record(this.evidence, { kind: "http", at: Date.now(), path, status: response.status, request: body, response: raw });
    assert(response.ok, `${path}: HTTP ${response.status}: ${raw}`);
    return JSON.parse(raw);
  }
  agent(session: string, marker: string, sender = "host-records-driver"): Promise<Json> {
    return this.post(this.rig.listener, "/v1/messages/send", { target_session: session, source: "agent", source_session: sender, message: marker });
  }
  person(session: string, body: string, mode = "steer"): Promise<Json> {
    return this.post(this.rig.dispatch, `/api/v1/agents/${session}/messages`, { body, delivery: mode }, true);
  }
  async publish(session: string, marker: string, additions: Json = {}, topic = `notifications.agent.${session}`): Promise<Json> {
    const id = randomUUID();
    const envelope = { event_id: id, source: "agent", source_session: "host-records-driver", source_event_id: id, topic, dedupe_key: `host-records-${id}`, issued_at: Date.now(), payload_summary: marker, trace_id: id, ...additions };
    const ack = await this.connection.jetstream().publish(topic, codec.encode(JSON.stringify(envelope)));
    record(this.evidence, { kind: "published", at: Date.now(), envelope, ack });
    return { envelope, ack };
  }
  async replay(delivery: Json, target = delivery.session): Promise<Json> {
    const ack = await this.connection.jetstream().publish(`notifications.agent.${target}`, codec.encode(delivery.data));
    record(this.evidence, { kind: "replayed-new-sequence", at: Date.now(), original: delivery, ack });
    return ack;
  }
  delivery(session: string, marker: string, since = 0): Promise<Json> {
    return until(`the actual relay frame for ${marker}`, () => {
      if (this.failure) throw this.failure;
      return this.deliveries.slice(since).find((row) => row.session === session && row.data.includes(marker));
    });
  }
  answers(delivery: Json): Json[] { return this.replies.filter((row) => row.subject === delivery.reply); }
  async done(delivery: Json): Promise<Json> {
    return until("durable relay settlement", () => {
      if (this.failure) throw this.failure;
      const answers = this.answers(delivery);
      assert(!answers.some((row) => row.data === "nak"), "A store outage reached the relay failure/give-up path");
      return answers.find((row) => row.data === "done");
    }, 120_000);
  }
  assertHeld(delivery: Json): void { assert(!this.answers(delivery).some((row) => row.data === "done" || row.data === "nak"), "The relay settled before durable evidence"); }
  async close(): Promise<void> { await this.connection.flush(); await this.connection.close(); }
}
