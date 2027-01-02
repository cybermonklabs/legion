import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { SessionContext as HostSessionContext, PiApi } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { REPLAY_NOTICE_ENTRY } from "../src/missed-messages";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  type PassClock,
  plainIntervals,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
} from "./extension-harness";
import {
  natsState,
  noCheckIns,
  pushNatsStatus,
  response,
  rowCheck,
  stillOn,
} from "./listener-stand-in";
import type { SessionContext } from "./stand-in-host";

type HostContextMembers = Pick<HostSessionContext, "hasPendingMessages" | "runEphemeralTurn">;

const DISPATCH_TOKEN = fixtureSecret("dsp");
export const WRITTEN_DISPATCH_TOKEN = fixtureSecret("written");

export const SESSION = "ses_delivery";
export const AGENT = `notifications.agent.${SESSION}`;
export const RELAY = `notifications.envoy.deliver.${SESSION}`;
export const STREAM = "stream-1";

export function peer(label: string): string {
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_event_id: `source-${label}`,
    source_session: "ses_peer",
    topic: AGENT,
    dedupe_key: `agent.ses_peer.${createHash("sha256").update(label).digest("hex").slice(0, 32)}`,
    issued_at: 1,
    payload_summary: `peer message ${label}`,
    trace_id: `trace-${label}`,
  });
}

export function removal(issue: string, topic: string): string {
  const by = { kind: "user", id: "alice" };
  return JSON.stringify({
    controller_delivery: "deliberate",
    event_id: `dispatch-${issue}`,
    source: "dispatch",
    source_event_id: issue,
    topic: AGENT,
    dedupe_key: `dispatch-${issue}`,
    issued_at: 1,
    payload_summary: `unsubscribed from ${issue}`,
    trace_id: `trace-dispatch-${issue}`,
    payload: JSON.stringify({
      issue_key: issue,
      type: "subscription.removed",
      created_at: new Date().toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: SESSION, by, topics: [topic] },
    }),
  });
}

export interface Registration {
  readonly topics: readonly string[];
  readonly delivery?: {
    readonly consumer: boolean;
    readonly epoch: string;
    readonly resume?: { readonly stream_id: string; readonly seq: number };
  };
  readonly relaySubscribed: boolean;
}

export interface InterestEntry {
  readonly topics: Set<string>;
  readonly releases: string[][];
  refusing: boolean;
}

export const interestEntry = (): InterestEntry => ({
  topics: new Set(),
  releases: [],
  refusing: false,
});

interface SentCard {
  readonly content: string;
  readonly customType?: string;
  readonly display?: boolean;
  readonly details?: { readonly event_id?: string };
}

export async function bootConsumer(
  query: string,
  options: {
    readonly gap?: boolean;
    readonly refuse?: {
      readonly status: number;
      readonly reason?: string;
      readonly error?: string;
    };
    readonly entries?: readonly unknown[];
    readonly turn?: "idle" | "streaming";
    readonly runEphemeralTurn?: HostContextMembers["runEphemeralTurn"];
    readonly sendUserInput?: PiApi["sendUserInput"];
    readonly pendingWork?: () => {
      readonly turnRunning: boolean;
      readonly backgroundJobs: number;
      readonly earliestWakeup: string | null;
    };
    readonly mode?: HostSessionContext["mode"];
    readonly setTimeout?: SessionContext["setTimeout"];
    readonly sendResult?: (message: SentCard) => void | Promise<void>;
    readonly listAgents?: false | NonNullable<PiApi["agents"]>["list"];
    readonly directReplies?: {
      readonly sessionFile: string;
      readonly agents: NonNullable<PiApi["agents"]>;
    };
    readonly registrationReply?: (
      registration: Registration
    ) => Response | undefined | Promise<Response | undefined>;
    readonly listenerClock?: () => number;
    readonly withoutRelay?: boolean;
    readonly dispatch?: (
      url: URL,
      init?: RequestInit
    ) => Response | undefined | Promise<Response | undefined>;
    readonly hostSessionID?: () => string;
    readonly refuseCard?: (message: SentCard) => boolean;
    readonly losesRow?: (message: SentCard) => boolean;
    readonly unsubscribe?: () => Response;
    readonly clock?: PassClock;
    readonly registry?: InterestEntry;
    readonly refuseEntry?: (customType: string, data: unknown) => boolean;
    readonly extensionEntry?: string;
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
    readonly dispatchCredential?: "broker" | "written";
=======
    readonly beforeStart?: () => void;
    readonly mode?: HostSessionContext["mode"];
    readonly cwd?: string;
    readonly respond?: (url: URL, init?: RequestInit) => Response | Promise<Response> | undefined;
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
  } = {}
) {
  const ownRow = rowCheck();
  stillOn(ownRow, "booting a consumer session");
  process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
  process.env.DISPATCH_URL = "http://dispatch.test";
  if (options.dispatchCredential === undefined) process.env.DISPATCH_TOKEN = DISPATCH_TOKEN;
  else delete process.env.DISPATCH_TOKEN;
  if (options.dispatchCredential === "written") {
    delete process.env.DISPATCH_URL;
    const written = {
      dispatch: { serverUrl: "http://dispatch.test", token: WRITTEN_DISPATCH_TOKEN },
    };
    writeFileSync(process.env.ENVOY_CONFIG_FILE ?? "", `${JSON.stringify(written)}\n`, {
      mode: 0o600,
    });
  }
  let refusing = options.refuse;
  let holding: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;
  const registrations: Registration[] = [];
  const dispatchReplies: string[] = [];
  const listener = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(input.toString());
    if (url.pathname.endsWith("/reply")) {
      dispatchReplies.push(url.pathname);
      const answered = await options.dispatch?.(url, init);
      if (answered !== undefined) return answered;
      return (await options.respond?.(url, init)) ?? response({});
    }
    if (url.pathname === "/v1/interests/subscribe") {
      const body = JSON.parse(init?.body?.toString() ?? "{}") as {
        readonly dir: string;
        readonly topics: readonly string[];
        readonly delivery?: Registration["delivery"];
      };
      const registration: Registration = {
        topics: body.topics,
        ...(body.delivery === undefined ? {} : { delivery: body.delivery }),
        relaySubscribed: natsState.controls.get(RELAY)?.active() === true,
      };
      registrations.push(registration);
      if (options.registrationReply !== undefined) {
        const override = await options.registrationReply(registration);
        if (override !== undefined) return override;
      }
      const held = holding;
      if (held !== undefined) await held.promise;
      const answer = options.respond?.(url, init);
      if (answer !== undefined) return answer;
      if (refusing !== undefined) {
        return new Response(
          JSON.stringify({
            error: refusing.error ?? "this session was given no durable consumer",
            reason: refusing.reason,
          }),
          { status: refusing.status }
        );
      }
      for (const topic of body.topics) options.registry?.topics.add(topic);
      return response({
        session_id: SESSION,
        machine_id: "test",
        dir: body.dir,
        topics: body.topics,
        ...(options.directReplies === undefined ? {} : { subagent_direct: true }),
        delivery: consumerDelivery(SESSION, {
          streamID: STREAM,
          gap: options.gap === true && registrations.length === 1,
        }),
      });
    }
    const answer = options.respond?.(url, init);
    if (answer !== undefined) return answer;
    if (url.pathname === "/v1/interests/unsubscribe" && options.registry !== undefined) {
      const body = JSON.parse(init?.body?.toString() ?? "{}") as {
        readonly topics: readonly string[];
      };
      options.registry.releases.push([...body.topics]);
      if (options.registry.refusing) {
        return new Response(JSON.stringify({ error: "the listener is down" }), { status: 409 });
      }
      for (const topic of body.topics) options.registry.topics.delete(topic);
      return response({});
    }
    if (url.pathname === "/v1/interests/unsubscribe" && options.unsubscribe !== undefined) {
      return options.unsubscribe();
    }
    if (url.pathname.startsWith("/v1/interests/") && url.pathname !== "/v1/interests/unsubscribe") {
      return response({
        session_id: SESSION,
        machine_id: "test",
        dir: "/tmp",
        topics: [...(options.registry?.topics ?? [])],
      });
    }
    const read = await options.dispatch?.(url, init);
    if (read !== undefined) return read;
    return noCheckIns(url.pathname) ?? response({});
  }) as typeof fetch;
  const listenerClock = options.listenerClock;
  globalThis.fetch =
    listenerClock === undefined
      ? listener
      : ((async (input: string | URL | Request, init?: RequestInit) => {
          const answer = await listener(input, init);
          const headers = new Headers(answer.headers);
          headers.set("date", new Date(listenerClock()).toUTCString());
          return new Response(answer.body, { status: answer.status, headers });
        }) as typeof fetch);
  const events: string[] = [];
  natsState.onPublish = (subject) => {
    const data = natsState.published.at(-1)?.data;
    events.push(data === undefined ? subject : `${subject} ${new TextDecoder().decode(data)}`);
  };
  const entry = options.extensionEntry ?? `../extensions/envoy.ts?${query}`;
  const { default: envoyExtension }: EnvoyModule = await import(entry);
  stillOn(ownRow, "starting the consumer session");
  const fixture = createPi();
  const intervals: (() => void)[] = [];
  const written: unknown[] = [];
  const held: SentCard[] = [];
  let turn = options.turn ?? "idle";
  const write = async (message: SentCard) => {
    await Promise.resolve();
    const { content, customType, display, details } = message;
    written.push({ type: "custom_message", customType, content, display, details });
    events.push(`written ${details?.event_id ?? content}`);
    await fixture.handlers.get("message_end")?.(
      {
        message: { role: "custom", customType, content, display, details, timestamp: Date.now() },
      },
      context
    );
  };
  const agents =
    options.directReplies?.agents ??
    (process.env.AGENT_ADMISSION_SOCKET !== undefined && options.listAgents !== false
      ? {
          list: options.listAgents ?? (() => []),
          get: () => undefined,
          ensureLive: async () => {
            throw new Error("this host has no parked agent to resume");
          },
          prompt: async () => {
            throw new Error("this host cannot prompt an agent");
          },
        }
      : undefined);
  await envoyExtension({
    ...fixture.pi,
    ...(agents === undefined ? {} : { agents }),
    ...(options.sendUserInput !== undefined && { sendUserInput: options.sendUserInput }),
    sendMessage: (message: SentCard, sendOptions: unknown) => {
      if (options.refuseCard?.(message) === true) throw new Error("the host refused the card");
      fixture.pi.sendMessage(message, sendOptions);
      events.push(`handed ${message.details?.event_id ?? message.content}`);
      if (turn !== "idle") held.push(message);
      else if (options.losesRow?.(message) !== true) void write(message);
      return options.sendResult?.(message);
    },
    appendEntry: (customType: string, data: unknown) => {
      if (options.refuseEntry?.(customType, data) === true) {
        throw new Error("the session file could not be written");
      }
      fixture.pi.appendEntry(customType, data);
    },
  } as unknown as PiApi);
  const prior = options.entries ?? [];
  const base = sessionContext(SESSION);
  const notifications: string[] = [];
  const context: SessionContext & HostContextMembers = {
    ...base,
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
    ...(options.mode === undefined ? {} : { mode: options.mode }),
    ...(options.setTimeout === undefined ? {} : { setTimeout: options.setTimeout }),
=======
    ...(options.mode !== undefined && { mode: options.mode }),
    ...(options.cwd !== undefined && { cwd: options.cwd }),
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => [...prior, ...fixture.entries, ...written],
      ...(options.directReplies === undefined
        ? {}
        : { getSessionFile: () => options.directReplies?.sessionFile }),
      getEntries: () => [...prior, ...fixture.entries, ...written],
      ...(options.hostSessionID !== undefined && { getSessionId: options.hostSessionID }),
    },
    setInterval: (callback) => {
      intervals.push(callback);
    },
    isIdle: () => turn === "idle",
    hasPendingMessages: () => held.length > 0,
    ui: { ...base.ui, notify: (message) => notifications.push(message) },
    ...(options.runEphemeralTurn !== undefined && { runEphemeralTurn: options.runEphemeralTurn }),
    ...(options.pendingWork !== undefined && { pendingWork: options.pendingWork }),
  };
  const untilFact = (what: string, fact: () => boolean, clock: PassClock | undefined) =>
    clock === undefined ? until(what, rowProbe(fact)) : clock.hold(what, fact);
  const stop = rowSessionShutdown(fixture, context);
  options.beforeStart?.();
  const started = fixture.handlers.get("session_start")?.({}, context);
  if (options.clock === undefined) await started;
  else await options.clock.stepping("the boot", started, 1_000);
  if (options.withoutRelay !== true) {
    await untilFact("the first registration", () => registrations.length > 0, options.clock);
  }
  await settle();
  let inboxes = 0;
  const session = {
    fixture,
    context,
    events,
    registrations,
    dispatchReplies,
    notifications,
    subscriptions: () => natsState.controls.open(),
    accept: () => {
      refusing = undefined;
    },
    refuse: (refusal: {
      readonly status: number;
      readonly reason?: string;
      readonly error?: string;
    }) => {
      refusing = refusal;
    },
    hold: () => {
      holding = Promise.withResolvers<void>();
    },
    release: () => {
      holding?.resolve();
      holding = undefined;
    },
    entries: () => [...prior, ...fixture.entries, ...written],
    cards: (text: string) =>
      fixture.deliveries.filter(
        (delivery) => delivery.customType === "envoy-message" && delivery.content.includes(text)
      ),
    heldNotices: (text: string) =>
      fixture.entries.filter(
        (entry) =>
          entry.customType === REPLAY_NOTICE_ENTRY && JSON.stringify(entry.data).includes(text)
      ),
    relay: (
      seq: number,
      data: string,
      frame: {
        readonly subject?: string;
        readonly delivered?: number;
        readonly storedAt?: Date;
        readonly streamID?: string;
        readonly controllerDeliveryEpoch?: string;
      } = {}
    ): string => {
      stillOn(ownRow, `relaying stored message ${seq}`);
      const controls = natsState.controls.get(RELAY);
      if (controls === undefined) throw new Error("the relay subject was never subscribed");
      inboxes += 1;
      const inbox = `_INBOX.relay.${query}.${seq}.${inboxes}`;
      controls.push(data, inbox, {
        [RelayHeader.subject]: frame.subject ?? AGENT,
        [RelayHeader.streamSeq]: String(seq),
        [RelayHeader.streamID]: frame.streamID ?? STREAM,
        [RelayHeader.delivered]: String(frame.delivered ?? 1),
        [RelayHeader.storedAt]: (frame.storedAt ?? new Date()).toISOString(),
        ...(frame.controllerDeliveryEpoch === undefined
          ? {}
          : { [RelayHeader.controllerDeliveryEpoch]: frame.controllerDeliveryEpoch }),
      });
      return inbox;
    },
    replies: (inbox: string) =>
      natsState.published
        .filter((published) => published.subject === inbox)
        .map((published) => new TextDecoder().decode(published.data)),
    tick: async (clock?: PassClock) => {
      stillOn(ownRow, "ticking the consumer session's heartbeat");
      const before = registrations.length;
      for (const interval of [...intervals, ...plainIntervals()]) interval();
      await untilFact("the heartbeat's registration", () => registrations.length > before, clock);
      await settle();
    },
    beat: () => {
      stillOn(ownRow, "ticking the consumer session's heartbeat");
      for (const interval of [...intervals, ...plainIntervals()]) interval();
    },
    tickWithoutNats: async () => {
      stillOn(ownRow, "ticking the consumer session's heartbeat");
      const dials = natsState.failConnects;
      for (const interval of [...intervals, ...plainIntervals()]) interval();
      await until(
        "the tick's NATS dial",
        rowProbe(() => natsState.failConnects < dials)
      );
      await settle();
    },
    reconnect: async () => {
      stillOn(ownRow, "reporting a reconnect");
      const before = registrations.length;
      pushNatsStatus("reconnect");
      await until(
        "the reconnect's registration",
        rowProbe(() => registrations.length > before)
      );
      await settle();
    },
    take: async () => {
      for (const message of held.splice(0)) {
        stillOn(ownRow, "writing the next held card");
        await write(message);
      }
      await settle();
    },
    interrupt: async () => {
      stillOn(ownRow, "interrupting the streaming turn");
      held.splice(0);
      turn = "idle";
      await fixture.handlers.get("agent_end")?.(
        { messages: [{ role: "assistant", stopReason: "aborted", content: [] }] },
        context
      );
      await settle();
    },
    input: (text: string) => {
      stillOn(ownRow, "sending the session a prompt");
      return fixture.handlers.get("input")?.({ text, source: "rpc" }, context);
    },
    endTurn: async (options: { readonly willContinue?: true } = {}) => {
      stillOn(ownRow, "ending the streaming turn");
      if (options.willContinue !== true) {
        setImmediate(() => {
          turn = "idle";
        });
      }
      await fixture.handlers.get("agent_end")?.(
        { ...options, messages: [{ role: "assistant", stopReason: "stop", content: [] }] },
        context
      );
      await settle();
    },
    follow: (topic: string) => {
      stillOn(ownRow, `following ${topic}`);
      return fixture.tools
        .find((tool) => tool.name === "envoy_subscribe")
        ?.execute("", { topics: [topic] });
    },
    unfollow: (topics: readonly string[]) => {
      stillOn(ownRow, `unfollowing ${topics.join(", ")}`);
      return fixture.tools
        .find((tool) => tool.name === "envoy_unsubscribe")
        ?.execute("", { topics: [...topics] });
    },
    navigate: () => {
      stillOn(ownRow, "navigating the session's tree");
      return fixture.handlers.get("session_tree")?.({}, context);
    },
    stop,
  };
  return session;
}
