import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import type { HostWord } from "@legion/envoy-client/host/session-transport";
import type { SessionContext as HostSessionContext, PiApi } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  plainIntervals,
  rowEnvoy,
  rowSessionShutdown,
  sessionContext,
  settle,
} from "./extension-harness";
import {
  brokerTrade,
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

interface SentCard {
  readonly content: string;
  readonly customType?: string;
  readonly display?: boolean;
  readonly tag?: string;
  readonly details?: { readonly event_id?: string };
}

interface Given {
  word: HostWord | undefined;
}

export async function bootSession(
  query: string,
  options: {
    readonly entries?: readonly unknown[];
    readonly turn?: "idle" | "streaming";
    readonly runEphemeralTurn?: HostContextMembers["runEphemeralTurn"];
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
    readonly dispatch?: (
      url: URL,
      init?: RequestInit
    ) => Response | undefined | Promise<Response | undefined>;
    readonly hostSessionID?: () => string;
    readonly refuseCard?: (message: SentCard) => boolean;
    readonly dispatchCredential?: "broker" | "written";
  } = {}
) {
  const ownRow = rowCheck();
  stillOn(ownRow, "booting a session");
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
  const dispatchReplies: string[] = [];
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(input.toString());
    if (url.pathname.endsWith("/reply")) dispatchReplies.push(url.pathname);
    return (
      (await options.dispatch?.(url, init)) ?? noCheckIns(url) ?? brokerTrade(url) ?? response({})
    );
  }) as typeof fetch;
  const events: string[] = [];
  const { default: envoyExtension }: EnvoyModule = await import(`../extensions/envoy.ts?${query}`);
  stillOn(ownRow, "starting the session");
  const fixture = createPi();
  const intervals: (() => void)[] = [];
  const written: unknown[] = [];
  const held: SentCard[] = [];
  let turn = options.turn ?? "idle";
  const write = async (message: SentCard) => {
    await Promise.resolve();
    const { content, details } = message;
    written.push({ type: "custom_message", ...message });
    events.push(`written ${details?.event_id ?? content}`);
    await fixture.handlers.get("message_end")?.(
      { message: { role: "custom", ...message, timestamp: Date.now() } },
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
    sendMessage: (message: SentCard, sendOptions: unknown) => {
      if (options.refuseCard?.(message) === true) throw new Error("the host refused the card");
      fixture.pi.sendMessage(message, sendOptions);
      if (turn === "idle") void write(message);
      else held.push(message);
      return options.sendResult?.(message);
    },
  } as unknown as PiApi);
  const prior = options.entries ?? [];
  const base = sessionContext(SESSION);
  const entries = () => [...prior, ...fixture.entries, ...written];
  const context: SessionContext & HostContextMembers = {
    ...base,
    ...(options.mode === undefined ? {} : { mode: options.mode }),
    ...(options.setTimeout === undefined ? {} : { setTimeout: options.setTimeout }),
    sessionManager: {
      ...base.sessionManager,
      getBranch: entries,
      ...(options.directReplies === undefined
        ? {}
        : { getSessionFile: () => options.directReplies?.sessionFile }),
      getEntries: entries,
      ...(options.hostSessionID !== undefined && { getSessionId: options.hostSessionID }),
    },
    setInterval: (callback) => {
      intervals.push(callback);
    },
    isIdle: () => turn === "idle",
    hasPendingMessages: () => held.length > 0,
    withdrawQueued: (tags) => {
      const withdrawn = held.filter(({ tag }) => tag !== undefined && tags.includes(tag));
      for (const card of withdrawn) held.splice(held.indexOf(card), 1);
      return { withdrawn: withdrawn.map(({ tag = "" }) => ({ tag })), taken: [] };
    },
    ...(options.runEphemeralTurn !== undefined && { runEphemeralTurn: options.runEphemeralTurn }),
    ...(options.pendingWork !== undefined && { pendingWork: options.pendingWork }),
  };
  const stop = rowSessionShutdown(fixture, context);
  await fixture.handlers.get("session_start")?.({}, context);
  await settle();
  const envoy = rowEnvoy.current;
  if (envoy === undefined) throw new Error("this row has no stand-in Envoy");
  return {
    fixture,
    context,
    envoy,
    events,
    dispatchReplies,
    entries,
    cards: (text: string) =>
      fixture.deliveries.filter(
        (delivery) => delivery.customType === "envoy-message" && delivery.content.includes(text)
      ),
    give: (sequence: number, data: string, message: { readonly subject?: string } = {}): Given => {
      stillOn(ownRow, `giving message ${sequence}`);
      const given: Given = { word: undefined };
      const answered = envoy.library.give(`message-${sequence}`, data, {
        mail: {
          log_seq: BigInt(sequence),
          origin_subject: message.subject ?? AGENT,
        },
      });
      void answered.then((word) => {
        given.word = word;
        events.push(`${word} ${sequence}`);
      });
      return given;
    },
    beat: async () => {
      stillOn(ownRow, "ticking the session's heartbeat");
      for (const interval of [...intervals, ...plainIntervals()]) interval();
      await settle();
    },
    reconnect: async () => {
      stillOn(ownRow, "reporting a reconnect");
      pushNatsStatus("reconnect");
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
    follow: (topic: string) => {
      stillOn(ownRow, `following ${topic}`);
      return fixture.tools
        .find((tool) => tool.name === "envoy_subscribe")
        ?.execute("", { topics: [topic] });
    },
    stop,
  };
}
