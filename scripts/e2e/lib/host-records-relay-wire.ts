import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, statSync } from "node:fs";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import { type NatsConnection, headers as natsHeaders, nkeyAuthenticator } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import type { Host, Rig } from "./host-records-host";
import { type Json, record, until } from "./host-records-runtime";

const HELD_TURN_MS = 1_000;
const WALKED_LIFE_MS = 20_000;
const STREAM = "ENVOY_NOTIFICATIONS";
const MAIL_HOLD_MS = 600_000;
const MAIL = "ENVOY_MAILBOXES";
const RECORDS = "KV_envoy_session_records";

/** What a case reads and changes of the servers' streams, each on the servers where it stands. */
export interface StreamsOfTheRig {
  readonly streams: Pick<Awaited<ReturnType<typeof jetstreamManager>>["streams"], "delete" | "getMessage" | "info" | "update">;
  /** Every stream and consumer of each set of servers that lacks a leader or whose copies are not all up to date, and how many were asked. */
  notWhole(): Promise<{ readonly asked: number; readonly behind: readonly string[] }>;
}

async function behindIn(managers: readonly Awaited<ReturnType<typeof jetstreamManager>>[]): Promise<{ readonly asked: number; readonly behind: readonly string[] }> {
  let asked = 0;
  const behind: string[] = [];
  const judge = (name: string, copies: number, cluster: Json | undefined, mostBehind: number): void => {
    asked += 1;
    const others: Json[] = cluster?.replicas ?? [];
    if (!cluster?.leader || others.length !== copies - 1 || others.some((each) => each.current !== true || each.offline === true || (each.lag ?? 0) > mostBehind)) behind.push(name);
  };
  for (const [place, manager] of managers.entries()) {
    const before = asked;
    for await (const name of await manager.streams.names()) {
      const stream = (await manager.streams.info(name)) as unknown as Json;
      const copies = stream.config.num_replicas as number;
      if (copies > 1) judge(name, copies, stream.cluster, 0);
      const heard = new Set<string>();
      for await (const each of manager.consumers.list(name)) {
        const consumer = each as unknown as Json;
        heard.add(consumer.name);
        const own = consumer.config.num_replicas || (consumer.config.durable_name ? copies : 1);
        if (own > 1) judge(`${name}/${consumer.name}`, own, consumer.cluster, Number.POSITIVE_INFINITY);
      }
      if (heard.size < (stream.state.consumer_count ?? 0)) behind.push(`${name}: ${heard.size} of ${stream.state.consumer_count} consumers answered`);
    }
    if (asked === before) behind.push(`no store of the account ${place + 1} answered`);
  }
  return { asked, behind };
}

const connectAs = (servers: string, seedFile?: string): Promise<NatsConnection> =>
  connect({
    servers: servers.split(","),
    name: "host-records-proof",
    timeout: 10_000,
    ...(seedFile === undefined ? {} : { authenticator: nkeyAuthenticator(new TextEncoder().encode(readFileSync(seedFile, "utf8").trim())) }),
  });
export type ReceiptObserver = {
  delivery(frame: Json): void;
  reply(answer: Json): void;
  turn(row: Json): void;
};
interface RecordFile {
  readonly session: () => string;
  /** Undefined where the records are in the session database. */
  readonly path: () => string | undefined;
}

export class Relay {
  readonly deliveries: Json[] = [];
  readonly replies: Json[] = [];
  readonly turns: Json[] = [];
  readonly gaps: Json[] = [];
  readonly replySubjects = new Set<string>();
  /** Each session's local file of records, whose size is noted when the session says `done`. A session can get its id after its start. */
  readonly recordFiles: RecordFile[] = [];
  failure?: Error;
  private directSeq = 900_000;
  private receiptObserver?: ReceiptObserver;
  private streamsOfTheRig?: Promise<StreamsOfTheRig>;
  private readonly further: NatsConnection[] = [];
  private ofNativeTurns?: NatsConnection;
  private constructor(
    readonly rig: Rig,
    readonly connection: NatsConnection,
    readonly evidence: string
  ) {}
  static async open(rig: Rig, evidence: string): Promise<Relay> {
    const relay = new Relay(
      rig,
      await connectAs(rig.localNats, rig.realServices ? JSON.parse(readFileSync(rig.realServices, "utf8")).seedFile : undefined),
      evidence
    );
    relay.connection.subscribe("notifications.envoy.deliver.*", {
      callback(error, message) {
        if (error) {
          relay.failure = error;
          return;
        }
        const row = {
          at: Date.now(),
          session: message.subject.slice("notifications.envoy.deliver.".length),
          data: message.string(),
          reply: message.reply,
          headers: Object.fromEntries(message.headers ?? []),
        };
        if (relay.receiptObserver) {
          relay.receiptObserver.delivery(row);
          return;
        }
        relay.deliveries.push(row);
        if (message.reply) relay.replySubjects.add(message.reply);
        record(evidence, { kind: "delivery", ...row });
      },
    });
    for (const subject of ["notifications.envoy.relayreply.>", "_INBOX.*.*.>"])
      relay.connection.subscribe(subject, {
        callback(error, message) {
          if (error) {
            relay.failure = error;
            return;
          }
          if (!relay.receiptObserver && !relay.replySubjects.has(message.subject)) return;
          const data = message.string();
          const recordBytes =
            data === "done" && !relay.receiptObserver
              ? relay.recordBytes(message.subject)
              : undefined;
          const row = { at: Date.now(), subject: message.subject, data, recordBytes };
          if (relay.receiptObserver) {
            relay.receiptObserver.reply(row);
            return;
          }
          relay.replies.push(row);
          record(evidence, { kind: "reply", ...row });
        },
      });
    const followsTurns = (of: NatsConnection, isOnNative: boolean): void => void of.subscribe("agentstream.*.frames", {
      callback(error, message) {
        if (error) {
          relay.failure = error;
          return;
        }
        const row = {
          at: Date.now(),
          session: message.subject.split(".")[1],
          frame: message.json<Json>(),
          isOnNative,
        };
        if (relay.receiptObserver) {
          relay.receiptObserver.turn(row);
          return;
        }
        relay.turns.push(row);
        record(evidence, { kind: "host-frame", ...row });
      },
    });
    followsTurns(relay.connection, false);
    const services: Json = rig.realServices ? JSON.parse(readFileSync(rig.realServices, "utf8")) : {};
    if (services.nativeServers && services.clientsSeedFile) {
      // A session on native shows its turns on the native servers alone.
      relay.ofNativeTurns = await connectAs(services.nativeServers, services.clientsSeedFile);
      relay.further.push(relay.ofNativeTurns);
      followsTurns(relay.ofNativeTurns, true);
      await relay.ofNativeTurns.flush();
    }
    await relay.connection.flush();
    return relay;
  }
  private recordBytes(reply: string): number | undefined {
    const session = this.deliveries.findLast((row) => row.reply === reply)?.session;
    const file = this.recordFiles.findLast((each) => each.session() === session)?.path();
    return file !== undefined && existsSync(file) ? statSync(file).size : undefined;
  }
  /** Fails unless the record was in the session's file when its `done` came. */
  assertRecordedFirst(delivery: Json, recordId: string): void {
    const records = this.recordFiles.findLast((each) => each.session() === delivery.session);
    assert(records, `The driver does not know where session ${delivery.session} keeps its records`);
    const file = records.path();
    if (file === undefined) return;
    const answer = this.answers(delivery).find(({ data }) => data === "done");
    const saved = readFileSync(file);
    const end = saved.indexOf(10, saved.indexOf(recordId)) + 1;
    assert(
      saved.includes(recordId) && end <= answer?.recordBytes,
      `The relay was answered before the completion was in the file: it ended at ${end}, and the file had ${answer?.recordBytes} bytes`
    );
  }
  observeReceipts(observer: ReceiptObserver): () => void {
    assert(this.receiptObserver === undefined, "A receipt observer is already active");
    this.receiptObserver = observer;
    return () => {
      this.receiptObserver = undefined;
    };
  }
  heldTurn({ id, launchedAt }: Pick<Host, "id" | "launchedAt">): Promise<Json> {
    return until("the held turn", () => {
      const latest = this.turns.findLast(
        (row) => row.session === id && row.at >= launchedAt && row.frame.kind === "turn"
      );
      const settled = latest !== undefined && Date.now() - latest.at >= HELD_TURN_MS;
      return settled && latest.frame.running === true && latest.frame.stoppable === true
        ? latest
        : undefined;
    });
  }
  async post(base: string, path: string, body: Json, person = false): Promise<Json> {
    const response = await fetch(`${base}${path}`, {
      method: "POST",
      headers: {
        "content-type": "application/json",
        ...(person ? { "X-Dispatch-User": "host-records-proof" } : {}),
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(30_000),
    });
    const raw = await response.text();
    record(this.evidence, {
      kind: "http",
      at: Date.now(),
      path,
      status: response.status,
      request: body,
      response: raw,
    });
    assert(response.ok, `${path}: HTTP ${response.status}: ${raw}`);
    return JSON.parse(raw);
  }
  async get(base: string, path: string, person = false, tries = 12): Promise<Json> {
    const response = await fetch(`${base}${path}`, {
      headers: person ? { "X-Dispatch-User": "host-records-proof" } : {},
      signal: AbortSignal.timeout(30_000),
    });
    const raw = await response.text();
    record(this.evidence, {
      kind: "http-get",
      at: Date.now(),
      path,
      status: response.status,
      response: raw,
    });
    // The listener asks for another try while the role service does not answer it.
    if (response.status === 503 && raw.includes("Try again in") && tries > 1) {
      await Bun.sleep(5_000);
      return this.get(base, path, person, tries - 1);
    }
    assert(response.ok, `GET ${path}: HTTP ${response.status}: ${raw}`);
    return JSON.parse(raw);
  }
  agent(session: string, marker: string, sender = "host-records-driver"): Promise<Json> {
    return this.post(this.rig.listener, "/v1/messages/send", {
      target_session: session,
      source: "agent",
      source_session: sender,
      message: marker,
    });
  }
  /** Waits until the listener lists the session as one that takes a person's messages in `mode`. A session that it does not list at all is not waited for. */
  async offers(session: string, mode: string): Promise<void> {
    await until(`the session to offer ${mode}`, async () => {
      const response = await fetch(`${this.rig.listener}/v1/registry/${session}`, {
        signal: AbortSignal.timeout(10_000),
      });
      if (response.status === 404) return true;
      // The listener asks the caller to try again while the service of the roles does not answer.
      if (response.status === 503) return undefined;
      if (!response.ok) throw new Error(`GET /v1/registry/${session}: HTTP ${response.status}: ${await response.text()}`);
      const { capabilities } = (await response.json()) as Json;
      return capabilities?.includes(mode) ? true : undefined;
    });
  }
  async person(session: string, body: string, mode = "steer"): Promise<Json> {
    await this.offers(session, mode);
    const sent = await this.post(
      this.rig.dispatch,
      `/api/v1/agents/${session}/messages`,
      { body, delivery: mode },
      true
    );
    const refused = (sent.deliveries as Json[]).find(({ state }) => state === "failed");
    assert(refused === undefined, `Dispatch did not send the person's message: ${refused?.error}`);
    return sent;
  }
  retryPerson(messageId: string, mode = "steer"): Promise<Json> {
    return this.post(
      this.rig.dispatch,
      `/api/v1/messages/${messageId}/deliveries`,
      { delivery: mode },
      true
    );
  }
  laterAttempt(rawEnvelope: string, attempt: number): string {
    const envelope = JSON.parse(rawEnvelope) as Json;
    const encoded = typeof envelope.payload === "string";
    const payload = encoded ? (JSON.parse(envelope.payload) as Json) : (envelope.payload as Json);
    assert(payload?.delivery, "The person's frame carries no delivery to number");
    payload.delivery.attempt = attempt;
    return JSON.stringify({
      ...envelope,
      event_id: randomUUID(),
      source_event_id: randomUUID(),
      payload: encoded ? JSON.stringify(payload) : payload,
    });
  }
  async retryDirectly(
    session: string,
    messageId: string,
    delivery: Json,
    mode = "steer"
  ): Promise<{ attempt: number; delivery: Json }> {
    const { attempt } = await this.retryPerson(messageId, mode);
    return {
      attempt,
      delivery: await this.deliverDirectly(session, this.laterAttempt(delivery.data, attempt)),
    };
  }
  messageThread(messageId: string): Promise<Json> {
    return this.get(this.rig.dispatch, `/api/v1/messages/${messageId}`, true);
  }
  async repliesTo(messageId: string): Promise<string[]> {
    const { replies = [] } = await this.messageThread(messageId);
    return (replies as Json[]).map(({ body }) => body);
  }
  async commandOutcome(session: string, messageId: string): Promise<string | undefined> {
    const { items } = await this.get(
      this.rig.dispatch,
      `/api/v1/agents/${session}/answers?command_outcomes=true`,
      true
    );
    const item = items.find(({ id }: Json) => id === messageId);
    assert(item, `Dispatch does not list message ${messageId} among the answers of ${session}`);
    return item.command_outcome;
  }
  interrupt(session: string, turnId: string): Promise<Json> {
    return this.post(
      this.rig.dispatch,
      `/api/v2/agents/${session}/interrupts`,
      { turn_id: turnId },
      true
    );
  }
  async ensureIssue(projectKey: string, title: string): Promise<string> {
    const created = await fetch(`${this.rig.dispatch}/api/v1/projects`, {
      method: "POST",
      headers: { "content-type": "application/json", "X-Dispatch-User": "host-records-proof" },
      body: JSON.stringify({ key: projectKey, name: `Host records ${projectKey}` }),
      signal: AbortSignal.timeout(30_000),
    });
    assert(created.ok || created.status === 409, `POST /api/v1/projects: HTTP ${created.status}`);
    const issue = await this.post(
      this.rig.dispatch,
      "/api/v1/issues",
      { project: projectKey, title, force: true },
      true
    );
    return issue.key;
  }
  commentIssue(issueKey: string, body: string): Promise<Json> {
    return this.post(this.rig.dispatch, `/api/v1/issues/${issueKey}/comments`, { body }, true);
  }
  watchTurns(session: string): () => void {
    const ping = () => {
      for (const each of [this.connection, this.ofNativeTurns])
        each?.publish(`agentstream.${session}.control`, JSON.stringify({ v: 1, type: "watch" }));
    };
    ping();
    const timer = setInterval(ping, 5_000);
    return () => clearInterval(timer);
  }
  async publish(
    session: string,
    marker: string,
    additions: Json = {},
    topic = `notifications.agent.${session}`
  ): Promise<Json> {
    const id = randomUUID();
    const envelope = {
      event_id: id,
      source: "agent",
      source_session: "host-records-driver",
      source_event_id: id,
      topic,
      dedupe_key: `host-records-${id}`,
      issued_at: Date.now(),
      payload_summary: marker,
      trace_id: id,
      ...additions,
    };
    const ack = await jetstream(this.connection).publish(topic, JSON.stringify(envelope));
    record(this.evidence, { kind: "published", at: Date.now(), envelope, ack });
    return { envelope, ack };
  }
  async deliverDirectly(
    session: string,
    rawEnvelope: string,
    options: { subject?: string; streamId?: string; streamSeq?: number; storedAt?: string } = {}
  ): Promise<Json> {
    const reply = `_INBOX.hostrecords.${session}.${randomUUID()}`;
    this.replySubjects.add(reply);
    const hdr = natsHeaders();
    hdr.set("Envoy-Subject", options.subject ?? `notifications.agent.${session}`);
    hdr.set("Envoy-Stream-Seq", String(options.streamSeq ?? ++this.directSeq));
    hdr.set("Envoy-Stream-Id", options.streamId ?? "direct-host-delivery");
    hdr.set("Envoy-Delivered", "1");
    hdr.set("Envoy-Stored-At", options.storedAt ?? new Date().toISOString());
    const floor = this.deliveries.length;
    this.connection.publish(`notifications.envoy.deliver.${session}`, rawEnvelope, {
      reply,
      headers: hdr,
    });
    await this.connection.flush();
    record(this.evidence, {
      kind: "direct-to-host",
      at: Date.now(),
      session,
      reply,
      subject: hdr.get("Envoy-Subject"),
      streamSeq: hdr.get("Envoy-Stream-Seq"),
    });
    return until("the direct relay frame to reach the host", () =>
      this.deliveries.slice(floor).find((row) => row.reply === reply)
    );
  }
  /** Sends a delivery to its session once more, at its own place in the stream, as the listener does without an answer. */
  redeliver(delivery: Json): Promise<Json> {
    const header = (name: string): string => [delivery.headers[name]].flat()[0];
    return this.deliverDirectly(delivery.session, delivery.data, {
      subject: header("Envoy-Subject"),
      streamId: header("Envoy-Stream-Id"),
      streamSeq: Number(header("Envoy-Stream-Seq")),
      storedAt: header("Envoy-Stored-At"),
    });
  }
  /** Publishes the message once more, at a new place in the stream, and waits until the session has settled the copy from that place. */
  async replay(delivery: Json, target = delivery.session): Promise<void> {
    const floor = this.deliveries.length;
    const ack = await jetstream(this.connection).publish(
      `notifications.agent.${target}`,
      delivery.data
    );
    record(this.evidence, {
      kind: "replayed-new-sequence",
      at: Date.now(),
      original: delivery,
      ack,
    });
    await this.done(await this.copyAt(target, ack.seq, floor));
  }
  /** The copy that came to a session since `floor` from one place in the stream. */
  copyAt(session: string, sequence: number, floor: number): Promise<Json> {
    return until(`the copy at sequence ${sequence} to reach the session`, () => {
      if (this.failure) throw this.failure;
      return this.deliveries
        .slice(floor)
        .find(
          (row) =>
            row.session === session &&
            Number([row.headers["Envoy-Stream-Seq"]].flat()[0]) === sequence
        );
    });
  }
  /** Waits until a session has settled a copy of the message that came since `floor`. */
  settled(session: string, words: string, floor = 0, ms = 120_000): Promise<Json> {
    return until(`a done answer for ${words}`, () => this.answered(session, words, floor), ms);
  }
  async holdMail(session: string): Promise<() => Promise<void>> {
    const { consumers } = await jetstreamManager(this.connection);
    const names: string[] = [];
    for await (const { name, config } of consumers.list(STREAM)) {
      const subjects = config.filter_subjects ?? [config.filter_subject];
      if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${session}`))
        names.push(name);
    }
    assert(names.length > 0, `No consumer of ${STREAM} reads the mail of ${session}`);
    const until = new Date(Date.now() + MAIL_HOLD_MS);
    for (const name of names) await consumers.pause(STREAM, name, until);
    record(this.evidence, { kind: "mail-held", at: Date.now(), session, consumers: names });
    return async () => {
      for (const name of names) await consumers.resume(STREAM, name);
      record(this.evidence, { kind: "mail-released", at: Date.now(), session, consumers: names });
    };
  }
  async storedMail(session: string, marker: string): Promise<void> {
    const { streams } = await jetstreamManager(this.connection);
    await until(`Envoy to store ${marker}`, async () => {
      const last = await streams
        .getMessage(STREAM, { last_by_subj: `notifications.agent.${session}` })
        .catch((error: unknown) => {
          if (String(error).includes("no message found")) return undefined;
          throw error;
        });
      return last?.string().includes(marker) ? true : undefined;
    });
  }
  async deleteInterestRow(session: string): Promise<void> {
    const kv = await new Kvm(this.connection).open("envoy_interests");
    await kv.purge(session);
    record(this.evidence, { kind: "interest-purged", at: Date.now(), session });
  }
  /** The mail and the sessions' records stand on the native servers, where the rig has a set of them, and every other stream beside the log. */
  manager(): Promise<StreamsOfTheRig> {
    this.streamsOfTheRig ??= (async () => {
      const ofToday = await jetstreamManager(this.connection);
      const { streams: today } = ofToday;
      const services: Json = this.rig.realServices ? JSON.parse(readFileSync(this.rig.realServices, "utf8")) : {};
      if (!services.nativeServers) return { streams: today, notWhole: () => behindIn([ofToday]) };
      const as = async (seedFile: string): Promise<typeof ofToday> => {
        const connection = await connectAs(services.nativeServers, seedFile);
        this.further.push(connection);
        return jetstreamManager(connection);
      };
      const [ofMail, ofRecords] = [await as(services.mailSeedFile), await as(services.recordsSeedFile)];
      const [mail, records] = [ofMail.streams, ofRecords.streams];
      const of = (stream: string): typeof today => (stream === MAIL ? mail : stream === RECORDS ? records : today);
      return {
        streams: {
          delete: (stream) => of(stream).delete(stream),
          getMessage: (stream, query) => of(stream).getMessage(stream, query),
          info: (stream, options) => of(stream).info(stream, options),
          update: (stream, config) => of(stream).update(stream, config),
        },
        notWhole: () => behindIn([ofToday, ofMail, ofRecords]),
      };
    })();
    return this.streamsOfTheRig;
  }
  async expireStreamThrough(streamName: string, throughSeq: number): Promise<void> {
    await this.shortenedLife(streamName, throughSeq, true);
  }
  /** Gives other names to topics in what the listener stores of a session, as another program of the session could have left it. */
  async renameTopics(session: string, names: ReadonlyMap<string, string>): Promise<string[]> {
    const { streams } = await jetstreamManager(this.connection);
    const store = jetstream(this.connection);
    const wrote: string[] = [];
    for (const bucket of ["envoy_interests", "envoy_known_sessions"]) {
      const subject = `$KV.${bucket}.${session}`;
      const stored = await streams
        .getMessage(`KV_${bucket}`, { last_by_subj: subject })
        .catch((error: unknown) => {
          if (String(error).includes("no message found")) return null;
          throw error;
        });
      const row = stored?.data.length ? stored.json<Json>() : undefined;
      if (!Array.isArray(row?.topics) || !row.topics.some((topic: string) => names.has(topic)))
        continue;
      const topics = row.topics.map((topic: string) => names.get(topic) ?? topic);
      await store.publish(subject, JSON.stringify({ ...row, topics }));
      wrote.push(bucket);
    }
    return wrote;
  }
  /** `lifeMs` is the age at which an entry goes, so that younger ones can stay. */
  async expireUnread(streamName: string, throughSeq: number, lifeMs = 1_000): Promise<void> {
    await this.shortenedLife(streamName, throughSeq, false, lifeMs);
  }
  private async shortenedLife(
    streamName: string,
    throughSeq: number,
    read: boolean,
    lifeMs = 1_000
  ): Promise<void> {
    const { streams } = await this.manager();
    const { config: original } = await streams.info(streamName);
    const live = async (ms: number): Promise<void> => {
      const { config } = await streams.info(streamName);
      const maxAge = Math.round(ms * 1_000_000);
      await streams.update(streamName, {
        ...config,
        max_age: maxAge,
        duplicate_window: Math.min(original.duplicate_window || maxAge, maxAge),
      });
    };
    const walked = async (): Promise<number> => {
      const place = await streams
        .getMessage("KV_envoy_known_sessions", {
          last_by_subj: "$KV.envoy_known_sessions.expiry.walk",
        })
        .catch((error: unknown) => {
          if (String(error).includes("no message found")) return undefined;
          throw error;
        });
      return place == null ? 0 : place.json<Json>().through;
    };
    try {
      if (read)
        await until(
          `the listener's walk to read ${streamName} through ${throughSeq}`,
          async () => {
            const place = await walked();
            if (place >= throughSeq) return true;
            const { state } = await streams.info(streamName);
            const next = await streams.getMessage(streamName, {
              seq: Math.max(place + 1, state.first_seq),
            });
            if (next === null) return undefined;
            await live(Math.max(WALKED_LIFE_MS, (Date.now() - next.time.getTime()) * 1.3));
            await Bun.sleep(1_000);
            return undefined;
          },
          300_000
        );
      const { state: reached } = await streams.info(streamName);
      const last =
        read && reached.first_seq <= throughSeq
          ? await streams.getMessage(streamName, { seq: throughSeq })
          : undefined;
      await live(Math.max(lifeMs, last == null ? 0 : Date.now() - last.time.getTime()));
      await until(
        `JetStream ${streamName} first_seq > ${throughSeq}`,
        async () => {
          const { state } = await streams.info(streamName);
          return state.first_seq > throughSeq || state.messages === 0 ? true : undefined;
        },
        30_000
      );
    } finally {
      const { config } = await streams.info(streamName);
      await streams.update(streamName, {
        ...config,
        max_age: original.max_age,
        duplicate_window: original.duplicate_window,
      });
    }
  }
  delivery(session: string, marker: string, since = 0, ms?: number): Promise<Json> {
    return until(
      `the actual relay frame for ${marker}`,
      () => {
        if (this.failure) throw this.failure;
        return this.deliveries
          .slice(since)
          .find((row) => row.session === session && row.data.includes(marker));
      },
      ms
    );
  }
  answers(delivery: Json): Json[] {
    return this.replies.filter((row) => row.subject === delivery.reply);
  }
  /** A copy of the message since `floor` that its session answered with `done`, if there is one. */
  answered(session: string, words: string, floor = 0): Json | undefined {
    if (this.failure) throw this.failure;
    return this.deliveries
      .slice(floor)
      .find(
        (row) =>
          row.session === session &&
          row.data.includes(words) &&
          this.answers(row).some(({ data }) => data === "done")
      );
  }
  async done(delivery: Json): Promise<Json> {
    return until(
      "durable relay settlement",
      () => {
        if (this.failure) throw this.failure;
        const answers = this.answers(delivery);
        assert(
          !answers.some((row) => row.data === "nak"),
          "A store outage reached the relay failure/give-up path"
        );
        return answers.find((row) => row.data === "done");
      },
      120_000
    );
  }
  assertHeld(delivery: Json): void {
    assert(
      !this.answers(delivery).some((row) => row.data === "done" || row.data === "nak"),
      "The relay settled before durable evidence"
    );
  }
  async close(): Promise<void> {
    await this.connection.flush();
    for (const connection of this.further) await connection.close();
    await this.connection.close();
  }
}
