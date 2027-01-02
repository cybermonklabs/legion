import { writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import {
  agentStreamControlSubject,
  agentStreamFramesSubject,
  parseRoleClaimKey,
  SESSION_HEARTBEAT_MS,
} from "@legion/contracts";
import type { NativeBuild } from "@legion/envoy-client/host/native-build";
import type {
  RoleName,
  SessionMailOpening,
  TopicChange,
} from "@legion/envoy-client/host/session-transport";
import type { NatsToken } from "@legion/envoy-client/nats-credential";
import { pathToken } from "@legion/envoy-client/test/path-token";
import { type RoleAnswer, StandInLibrary } from "@legion/envoy-client/test/stand-in-library";
import { listenerRoleKey } from "@legion/envoy-client/transport";
import {
  STAND_IN_ANSWERS,
  STAND_IN_END,
  STAND_IN_ROLES,
  STAND_IN_SESSION,
  STAND_IN_TOKEN,
  STAND_IN_TOPICS,
  type StandInMail,
  standInMailSubject,
  standInRoleSubject,
} from "@legion/pi-shared/test/omp-native-mail";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";

const ASK_AGAIN_MS = 250;
const nats = process.env.ENVOY_NATS_URL;

const tell = (route: string, body: object, signal?: AbortSignal): Promise<Response> =>
  fetch(new URL(route, process.env.ENVOY_URL), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
    ...(signal === undefined ? {} : { signal }),
  });

const tellOnly = (route: string, body: object): void => {
  void tell(route, body).catch(() => undefined);
};

const roleAnswerIn = (said: unknown): RoleAnswer =>
  typeof said === "object" && said !== null && "kind" in said
    ? (said as RoleAnswer)
    : { kind: "held" };

class OmpLibrary extends StandInLibrary {
  readonly #topics: Set<string>;
  #bus: NatsConnection | undefined;
  #words = 0;
  #beat: ReturnType<typeof setInterval> | undefined;

  constructor(options: SessionMailOpening, topics: Set<string>) {
    super(options);
    this.#topics = topics;
    void this.signedIn.then(() => this.#serve());
  }

  get #session(): string {
    return this.options.session;
  }

  async #serve(): Promise<void> {
    if (this.isClosed) return;
    const bus = await connect({ servers: nats ?? "" });
    if (this.isClosed) return await bus.close();
    this.#bus = bus;
    bus.subscribe(standInMailSubject(this.#session), {
      callback: (_error, message) => {
        const mail: StandInMail = message.json();
        message.respond("given");
        void this.#give(mail);
      },
    });
    bus.subscribe(standInRoleSubject(this.#session), {
      callback: (_error, message) => {
        const { role, holder }: { readonly role: string; readonly holder: string } = message.json();
        this.options.host.tell(parseRoleClaimKey(listenerRoleKey(role)), { kind: "lost", holder });
        message.respond("told");
      },
    });
    bus.subscribe(agentStreamControlSubject(this.#session), {
      callback: (_error, message) => {
        void this.order(
          message.data,
          message.reply === undefined ? undefined : (answer) => message.respond(answer)
        );
      },
    });
    await bus.flush();
    this.#tellPresence();
    const heartbeatMs = Number(process.env.ENVOY_HEARTBEAT_MS) || SESSION_HEARTBEAT_MS;
    this.#beat = setInterval(() => this.#tellPresence(), heartbeatMs);
    this.#beat.unref();
    this.listStored();
  }

  #tellPresence(): void {
    tellOnly(STAND_IN_SESSION, { ...this.options.presence(), topics: [...this.#topics] });
  }

  async #give({ id, raw, seq = 1, storedAt, givenAgain = false }: StandInMail): Promise<void> {
    for (let isAgain = givenAgain; !this.isClosed; isAgain = true) {
      const word = await this.give(id, raw, {
        ...(isAgain ? { givenAgain: true } : {}),
        mail: {
          log_seq: BigInt(seq),
          ...(storedAt === undefined ? {} : { first_at: Date.parse(storedAt) }),
        },
      });
      tellOnly(STAND_IN_ANSWERS, { session_id: this.#session, id, word });
      if (word !== "not-now") return;
      await Bun.sleep(ASK_AGAIN_MS);
    }
  }

  override change(changes: readonly TopicChange[]): void {
    super.change(changes);
    for (const { kind, topic } of changes) {
      if (kind === "follow") this.#topics.add(topic);
      else this.#topics.delete(topic);
    }
    tellOnly(STAND_IN_TOPICS, {
      session_id: this.#session,
      topics: [...this.#topics],
      changes: changes.map(({ kind, topic }) => ({ kind, topic })),
    });
  }

  override followed(): ReadonlySet<string> {
    return this.#topics;
  }

  override sendFrame(frame: Uint8Array): boolean {
    if (this.#bus === undefined || this.#bus.isClosed()) return false;
    this.#bus.publish(agentStreamFramesSubject(this.#session), frame);
    return true;
  }

  async #ask(ask: "want" | "take", role: RoleName, previous?: string): Promise<void> {
    this.#words += 1;
    const word = this.#words;
    while (!this.isClosed && word === this.#words) {
      const body = { session_id: this.#session, ask, ...role, previous };
      const answer = await tell(STAND_IN_ROLES, body).catch(() => undefined);
      if (answer?.ok === true) {
        const said = roleAnswerIn(await answer.json());
        if (!this.isClosed && word === this.#words) this.options.host.tell(role, said);
        return;
      }
      await Bun.sleep(ASK_AGAIN_MS);
    }
  }

  override want(role: RoleName, previous?: string): void {
    this.wanted.push({ role: role.role, previous });
    void this.#ask("want", role, previous);
  }

  override take(role: RoleName): void {
    this.taken.push(role.role);
    void this.#ask("take", role);
  }

  override async release(
    role: RoleName,
    mode: Parameters<StandInLibrary["release"]>[1]
  ): Promise<"taken" | "going-on"> {
    this.#words += 1;
    tellOnly(STAND_IN_ROLES, { session_id: this.#session, ask: "release", ...role, mode });
    return await super.release(role, mode);
  }

  override async end(
    ...given: Parameters<StandInLibrary["end"]>
  ): ReturnType<StandInLibrary["end"]> {
    await tell(STAND_IN_END, { session_id: this.#session }).catch(() => undefined);
    return await super.end(...given);
  }

  override async close(): Promise<void> {
    clearInterval(this.#beat);
    await super.close();
    await this.#bus?.close();
  }
}

const topicsOf = new Map<string, Set<string>>();
const tokens = new Map<string, NatsToken>();
let trades = 0;

const build: NativeBuild = {
  removalRequestsAndReports: true,
  openSessionMail(options) {
    const topics = topicsOf.get(options.session) ?? new Set<string>();
    topicsOf.set(options.session, topics);
    return new OmpLibrary(options, topics);
  },
  broker: (_request, session) => ({
    async trade(signal) {
      const held = tokens.get(session);
      if (held !== undefined) return held;
      const answer = await tell(STAND_IN_TOKEN, { session_id: session }, signal);
      if (!answer.ok) throw new Error(`the broker refused the trade: ${answer.status}`);
      trades += 1;
      const token = { ...pathToken(`token-${trades}`, "native"), session };
      tokens.set(session, token);
      return token;
    },
    held: () => tokens.get(session),
    drop: () => {
      tokens.delete(session);
    },
    admitted: () => undefined,
  }),
};

export function standInNative(): NativeBuild {
  if (nats !== undefined && process.env.ENVOY_NATIVE_NATS_URL === undefined) {
    const tokenFile = join(homedir(), "stand-in-machine-token");
    writeFileSync(tokenFile, `${fixtureSecret("machine")}\n`, { mode: 0o600 });
    Object.assign(process.env, {
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      AGENT_SECRETS_URL: "http://broker.invalid",
      ENVOY_NATIVE_NATS_URL: nats,
      ENVOY_TOKEN: process.env.ENVOY_TOKEN ?? fixtureSecret("envoy"),
      NATS_AUTH: "broker",
    });
  }
  return build;
}
