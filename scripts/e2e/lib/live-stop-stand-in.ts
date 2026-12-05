// Two of these register as real listener clients. They acknowledge Envoy relay messages without
// running them. The driver decides which turn frames to publish and how to answer Stop.
import { readFileSync } from "node:fs";
import { clearInterval, setInterval } from "node:timers";
import {
  type JetStreamManager,
  type NatsConnection,
  NatsError,
  StringCodec,
  type Subscription,
} from "nats";
import {
  type AgentStreamFrame,
  type AgentStreamInterruptAnswer,
  type AgentStreamReplay,
  type AgentStreamTurnFrame,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  parseAgentStreamInterrupt,
  AGENT_STREAM_PROTOCOL as v,
} from "../../../packages/contracts/src/agent-stream";
import { DELIVERY_CAPABILITIES } from "../../../packages/contracts/src/dispatch-api-constants";
import { AGENT_TOPIC_PREFIX, legacyAgentSubject } from "../../../packages/contracts/src/subject";
import { bearerCredential } from "../../../packages/envoy-client/src/bearer";
import { RelayHeader } from "../../../packages/envoy-client/src/relay-frame";
import { createEnvoyClient } from "../../../packages/envoy-client/src/transport";

const STREAM = "ENVOY_NOTIFICATIONS";
const codec = StringCodec();
const received = codec.encode("received");
const done = codec.encode("done");

interface StoredSend {
  id: string;
  body: string;
  sequence: number;
}

interface StandInRig {
  work: string;
  envoyUrl: string;
  envoyTokenFile: string;
}

type TurnState<Frame = AgentStreamTurnFrame> = Frame extends AgentStreamTurnFrame
  ? Omit<Frame, "kind" | "seq" | "v">
  : never;

export class StandIn {
  readonly id = crypto.randomUUID();
  readonly #subscriptions: Subscription[] = [];
  readonly #messages: AgentStreamFrame[] = [];
  #seq = 0;
  #turn: AgentStreamTurnFrame = {
    kind: "turn",
    running: false,
    seq: ++this.#seq,
    stoppable: true,
    v,
  };
  #refresh: NodeJS.Timeout | undefined;
  #error: Error | undefined;
  #firstStored = 0;
  interrupt: (turnId: string) => AgentStreamInterruptAnswer = () => ({
    outcome: "nothing_to_stop",
    v,
  });

  private constructor(
    private readonly connection: NatsConnection,
    private readonly js: JetStreamManager
  ) {}

  static async start(
    rig: StandInRig,
    connection: NatsConnection,
    js: JetStreamManager,
    control: boolean
  ): Promise<StandIn> {
    const standIn = new StandIn(connection, js);
    const client = createEnvoyClient({
      baseUrl: rig.envoyUrl,
      credential: bearerCredential(readFileSync(rig.envoyTokenFile, "utf8").trim()),
      fetch: (url, init) => fetch(url, init),
    });
    const epoch = crypto.randomUUID();
    const register = () =>
      client.subscribe({
        capabilities: DELIVERY_CAPABILITIES,
        delivery: { consumer: true, epoch },
        directory: rig.work,
        driving: true,
        plugin: { name: "@legion/live-stop-stand-in", version: "1.0.0" },
        port: 0,
        selfSubscribed: true,
        sessionID: standIn.id,
        title: control ? "Live Stop stand-in" : "Silent Stop stand-in",
        topics: [legacyAgentSubject(standIn.id)],
      });
    try {
      const { delivery } = await register();
      standIn.#subscriptions.push(
        connection.subscribe(delivery.subject, {
          callback(error, message) {
            if (error) {
              standIn.#error = error;
              return;
            }
            if (message.headers?.get(RelayHeader.probe) !== "1") message.respond(received);
            message.respond(done);
          },
        })
      );
      if (control) standIn.#listen();
      await connection.flush();
      standIn.#firstStored = (await js.streams.info(STREAM)).state.last_seq + 1;
      standIn.#refresh = setInterval(() => {
        void register().catch((error: unknown) => {
          standIn.#error = error instanceof Error ? error : new Error(String(error));
        });
      }, 15_000);
      return standIn;
    } catch (error) {
      standIn.close();
      throw error;
    }
  }

  #listen(): void {
    this.#subscriptions.push(
      this.connection.subscribe(agentStreamControlSubject(this.id), {
        callback: (error, message) => {
          if (error) {
            this.#error = error;
            return;
          }
          if (!message.reply) return; // Watch does not ask for an answer.
          const body = JSON.parse(codec.decode(message.data));
          if (body?.type === "replay" && body.v === v) {
            const replay: AgentStreamReplay = {
              frames: [...this.#messages, this.#turn],
              session_id: this.id,
              v,
            };
            message.respond(codec.encode(JSON.stringify(replay)));
            return;
          }
          const stop = parseAgentStreamInterrupt(body);
          if (stop !== null)
            message.respond(codec.encode(JSON.stringify(this.interrupt(stop.turnId))));
        },
      })
    );
  }

  async turn(state: TurnState, publish = true): Promise<void> {
    this.#turn = { ...state, kind: "turn", seq: ++this.#seq, v };
    if (publish) await this.#publish(this.#turn);
  }

  async say(text: string): Promise<void> {
    const frame: AgentStreamFrame = {
      kind: "message",
      message: {
        at: Date.now(),
        id: crypto.randomUUID(),
        parts: [{ text, type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: ++this.#seq,
      v,
    };
    this.#messages.push(frame);
    await this.#publish(frame);
  }

  async #publish(frame: AgentStreamFrame): Promise<void> {
    this.connection.publish(agentStreamFramesSubject(this.id), codec.encode(JSON.stringify(frame)));
    await this.connection.flush();
  }

  /** Count the actual stored frames, not the possibly redelivered copies from the relay. */
  async stored(): Promise<StoredSend[]> {
    if (this.#error) throw this.#error;
    const found: StoredSend[] = [];
    const last = (await this.js.streams.info(STREAM)).state.last_seq;
    for (let seq = this.#firstStored; seq <= last; seq += 1) {
      const message = await this.js.streams.getMessage(STREAM, { seq }).catch((error: unknown) => {
        if (error instanceof NatsError && error.code === "404") return undefined; // Removed by JetStream.
        throw error;
      });
      if (message === undefined) continue;
      // A Session target can use the one-token legacy inbox or a project-scoped inbox.
      if (
        !message.subject.startsWith(AGENT_TOPIC_PREFIX) ||
        !message.subject.endsWith(`.${this.id}`)
      )
        continue;
      const envelope = JSON.parse(codec.decode(message.data));
      if (envelope.source !== "dispatch" || typeof envelope.payload !== "string") continue;
      const { event } = JSON.parse(envelope.payload);
      if (
        event?.type === "message.created" &&
        typeof event.payload?.id === "string" &&
        typeof event.payload.body === "string"
      ) {
        found.push({ body: event.payload.body, id: event.payload.id, sequence: seq });
      }
    }
    return found;
  }

  close(): void {
    clearInterval(this.#refresh);
    for (const sub of this.#subscriptions) sub.unsubscribe();
  }
}
