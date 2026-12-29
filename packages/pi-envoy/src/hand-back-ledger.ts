import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type EnvoyClient,
  EnvoyStoppingError,
  isBusUnanswered,
  isInterestOrderSuperseded,
  stopHandBack,
} from "@legion/envoy-client/transport";
import { listenerRoleKey } from "./listener-role-name";

export type HandBackOutcome = "handed back" | "superseded" | "failed";

export interface HandBackLedger {
  readonly handBackOrAbandon: (
    topic: string,
    id: string,
    logFields: Record<string, unknown>
  ) => Promise<HandBackOutcome>;
  readonly settleEnded: (acting: () => boolean, adopt: (hold: Hold) => boolean) => Promise<boolean>;
  readonly adoptFor: (sessionID: string) => void;
  readonly recordEndedHold: (topic: string, id: string) => void;
  readonly forgetHoldsOf: (topic: string) => void;
  readonly observeAbandonedHold: (
    topic: string,
    role: string,
    holder: string | undefined,
    live: () => boolean
  ) => Promise<boolean>;
  readonly handBackAll: (
    held: Hold | undefined,
    warn: (message: string, context: Record<string, unknown>) => void
  ) => Promise<void>;
}

export interface Hold {
  readonly topic: string;
  readonly id: string;
}

export interface HandBackLedgerDeps {
  readonly client: () => EnvoyClient;
  readonly clientInstanceID: string;
  readonly warn: (message: string, context: Record<string, unknown>) => void;
}

export function createHandBackLedger(deps: HandBackLedgerDeps): HandBackLedger {
  const pending = new Map<string, Hold>();
  const abandoned = new Map<string, Hold & { readonly lastSeen?: number }>();
  const handingBack = new Map<string, Hold>();
  const superseded = new Map<string, Hold>();
  const namedByStop = new Set<string>();

  const keyOf = (topic: string, id: string): string => `${topic}@${id}`;

  const handBack = async (
    hold: Hold,
    logFields: Record<string, unknown>,
    abandon: (hold: Hold) => void
  ): Promise<HandBackOutcome> => {
    const key = keyOf(hold.topic, hold.id);
    handingBack.set(key, hold);
    try {
      await deps.client().unsubscribe({
        sessionID: hold.id,
        topics: [hold.topic],
        clientInstanceID: deps.clientInstanceID,
      });
      return "handed back";
    } catch (error) {
      if (error instanceof EnvoyStoppingError && namedByStop.has(key)) return "failed";
      if (isInterestOrderSuperseded(error)) {
        superseded.set(key, hold);
        deps.warn(
          "envoy: the listener refused the hand-back of a role this process gave up, as a newer call of the session stands; nothing sends it again before the stop",
          { ...logFields, error: messageFor(error) }
        );
        return "superseded";
      }
      abandon(hold);
      deps.warn(
        isBusUnanswered(error)
          ? "envoy: the listener's message bus did not answer the hand-back of a role this process gave up. The listener may already have freed the claim. The registry may already be without the role's topic."
          : "envoy: a role this process gave up was not handed back",
        { ...logFields, error: messageFor(error) }
      );
      return "failed";
    } finally {
      handingBack.delete(key);
    }
  };

  return {
    handBackOrAbandon: (topic, id, logFields) =>
      handBack({ topic, id }, logFields, (hold) => {
        abandoned.set(keyOf(hold.topic, hold.id), hold);
      }),

    settleEnded: async (acting, adopt) => {
      let restored = false;
      const failed: Hold[] = [];
      for (const [key, hold] of pending) {
        if (!acting()) break;
        pending.delete(key);
        if (adopt(hold)) {
          restored = true;
          continue;
        }
        await handBack(hold, { topic: hold.topic, sessionID: hold.id }, (refused) => {
          failed.push(refused);
        });
      }
      for (const hold of failed) abandoned.set(keyOf(hold.topic, hold.id), hold);
      return restored;
    },

    adoptFor: (sessionID) => {
      for (const [key, hold] of abandoned) {
        if (hold.id !== sessionID) continue;
        abandoned.delete(key);
        pending.set(key, { topic: hold.topic, id: sessionID });
      }
    },

    recordEndedHold: (topic, id) => {
      pending.set(keyOf(topic, id), { topic, id });
    },

    forgetHoldsOf: (topic) => {
      const role = listenerRoleKey(topic.slice(ROLE_TOPIC_PREFIX.length));
      for (const [key, hold] of abandoned) {
        if (listenerRoleKey(hold.topic.slice(ROLE_TOPIC_PREFIX.length)) === role)
          abandoned.delete(key);
      }
      for (const [key, hold] of pending) {
        if (listenerRoleKey(hold.topic.slice(ROLE_TOPIC_PREFIX.length)) === role)
          pending.delete(key);
      }
      for (const [key, hold] of superseded) {
        if (listenerRoleKey(hold.topic.slice(ROLE_TOPIC_PREFIX.length)) === role)
          superseded.delete(key);
      }
    },

    observeAbandonedHold: async (topic, role, holder, live) => {
      if (holder === undefined) return false;
      const key = keyOf(topic, holder);
      const hold = abandoned.get(key);
      if (hold === undefined) return false;
      const seen = await deps
        .client()
        .getRole(role)
        .then(
          (info) => (info.holder === holder ? info.last_seen : undefined),
          () => undefined
        );
      if (!live() || seen === undefined) return true;
      if (hold.lastSeen !== undefined && seen !== hold.lastSeen) {
        abandoned.delete(key);
        return false;
      }
      abandoned.set(key, { topic, id: hold.id, lastSeen: seen });
      return true;
    },

    handBackAll: async (held, warn) => {
      for (const key of handingBack.keys()) namedByStop.add(key);
      const bySession = new Map<string, Set<string>>();
      const owe = ({ topic, id }: Hold): void => {
        const topics = bySession.get(id);
        if (topics === undefined) bySession.set(id, new Set([topic]));
        else topics.add(topic);
      };
      if (held !== undefined) owe(held);
      for (const holds of [pending, abandoned, handingBack, superseded]) {
        for (const hold of holds.values()) owe(hold);
      }
      const handBackForStop = stopHandBack(deps.client());
      await Promise.all(
        [...bySession].map(([sessionID, topics]) =>
          handBackForStop({
            sessionID,
            topics: [...topics],
            clientInstanceID: deps.clientInstanceID,
          }).catch((error: unknown) => {
            for (const topic of topics) {
              warn(
                isBusUnanswered(error)
                  ? "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic."
                  : "envoy: the stop did not hand back a role this process held",
                { topic, sessionID, error: messageFor(error) }
              );
            }
          })
        )
      );
    },
  };
}
