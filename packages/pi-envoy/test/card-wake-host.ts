import { type EnvoyPluginInterface, LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";

import {
  type CardDelivery,
  CardWake,
  type CardWakeContext,
  type CardWakeStep,
  unreadCards,
} from "../src/card-wake";

type HostMessage = { readonly role: string } & Record<string, unknown>;

interface Sent {
  readonly message: unknown;
  readonly options: unknown;
}

interface SentCard {
  readonly delivery: CardDelivery;
  readonly message: HostMessage;
  readonly entry: unknown;
}

export const interrupted = { stopReason: "aborted", errorMessage: "Interrupted by user" };
export const aside = { deliverAs: "aside", triggerTurn: true } as const;
export const followUp = { deliverAs: "followUp", triggerTurn: false } as const;
const OWN_SESSION = "ses_own";

export const oneCard =
  "1 Envoy message above arrived with no turn to read it: read it and act on it.";
export const twoCards =
  "2 Envoy messages above arrived with no turn to read them: read them and act on them.";

export type CardWakeHarness = ReturnType<typeof cardWakeHarness>;

export function cardWakeHarness(
  options: {
    readonly reportsIdle?: boolean;
    readonly mode?: NonNullable<SessionContext["mode"]> | null;
    readonly partial?: boolean;
    readonly record?: boolean;
    readonly startupTurnCapMs?: number;
  } = {}
) {
  let clock = 1_000;
  let idle = false;
  const sent: Sent[] = [];
  const records: CardWakeStep[] = [];
  let mark: EnvoyPluginInterface["startupTurn"];
  const load = Promise.withResolvers<void>();
  let historyLoaded = options.partial !== true;
  const loadHistory = (): void => {
    historyLoaded = true;
    load.resolve();
  };
  const wake = new CardWake({
    unreadCards: (host, cards, owed) => {
      const read = () => unreadCards(host.sessionManager.getBranch?.() ?? [], cards, owed);
      return historyLoaded ? read() : load.promise.then(read);
    },
    now: () => clock,
    sendMessage: (message, sendOptions) => {
      sent.push({ message, options: sendOptions });
    },
    startupTurn: () => mark,
    isOwnSession: (session) => session === OWN_SESSION,
    startupTurnCapMs: options.startupTurnCapMs,
    record: options.record ? (record) => records.push(record) : undefined,
  });
  const branch: unknown[] = [];
  const timers: (() => void | Promise<void>)[] = [];
  const delays: number[] = [];
  const mode = options.mode === undefined ? "rpc" : options.mode;
  const context: CardWakeContext = {
    ...(options.reportsIdle !== false && { isIdle: () => idle }),
    ...(mode !== null && { mode }),
    setTimeout: (callback, delayMs) => {
      timers.push(callback);
      delays.push(delayMs);
    },
    sessionManager: {
      getBranch: () => branch,
      getEntries: () => branch,
      getSessionId: () => OWN_SESSION,
    },
  };
  let step = 0;
  const card = (label: string, targeted = false): SentCard => {
    const delivery = wake.deliveryFor(targeted, context);
    const fields = {
      customType: "envoy-message",
      content: label,
      display: true,
      details: delivery.details,
    };
    step += 1;
    return {
      delivery,
      message: { role: "custom", ...fields, timestamp: step },
      entry: { type: "custom_message", id: `entry-${label}`, ...fields },
    };
  };
  const message = (record: HostMessage, persisted = true): void => {
    if (persisted) {
      step += 1;
      branch.push(
        record.role === "custom"
          ? { type: "custom_message", id: `entry-${step}`, ...record }
          : { type: "message", id: `entry-${step}`, message: record }
      );
    }
    wake.messageEnd(record, context);
  };
  const reply = (fields: Record<string, unknown> = {}): HostMessage => ({
    role: "assistant",
    content: [{ type: "text", text: "done" }],
    stopReason: "stop",
    ...fields,
  });
  const fire = async (): Promise<void> => {
    for (const timer of timers.splice(0)) await timer();
  };
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    clock: () => clock,
    branch,
    card,
    context,
    delays,
    fire,
    message,
    reply,
    records,
    sent,
    wake,
    loadHistory,
    setIdle: (value: boolean) => {
      idle = value;
    },
    fold: (...cards: SentCard[]) => {
      idle = true;
      for (const folded of cards) {
        branch.push(folded.entry);
        wake.messageEnd(folded.message, context);
      }
    },
    endStartup: async (): Promise<void> => {
      const was = idle;
      idle = true;
      const startup = card("startup");
      message(startup.message);
      message(reply());
      await fire();
      idle = was;
    },
    run: () => wake.agentStart(),
    end: () => wake.agentEnd(context),
    event: (idleThere: boolean) => {
      const was = idle;
      idle = idleThere;
      wake.noteIfIdle(context);
      idle = was;
    },
    markUnsent: (session = OWN_SESSION) => {
      mark = { session, sentAt: undefined };
    },
    markSent: (sentAt: number, session = OWN_SESSION) => {
      mark = { session, sentAt };
    },
    clearMark: () => {
      mark = undefined;
    },
    startTurn: () => {
      idle = false;
      wake.agentStart();
      mark = undefined;
      message({ role: "user", content: "start" });
      message(reply());
      idle = true;
      wake.agentEnd(context);
    },
  };
}

export const wakeMessage = (content: unknown) => ({
  message: {
    content,
    customType: "envoy-message",
    details: LOCAL_ENVOY_NOTICE,
    display: false,
  },
  options: { deliverAs: "nextTurn", triggerTurn: true },
});

export const contentOf = (sent: Sent | undefined): string => {
  const message = sent?.message;
  if (typeof message !== "object" || message === null || !("content" in message)) return "";
  return String(message.content);
};
