import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type EnvoyClient,
  isBusUnanswered,
  listenerRoleKey,
  stopHandBack,
} from "@legion/envoy-client/transport";

export interface HandBackLedger {
  readonly handBack: (topic: string, id: string, leftBy?: string) => Promise<void>;
  readonly owes: (topic: string, id: string) => boolean;
  readonly handBackOrAbandon: (
    topic: string,
    id: string,
    logFields: Record<string, unknown>
  ) => Promise<void>;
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
  /** Envoy's program beside the agent holds the role at the listener, so nothing is this process's to give back. */
  readonly programBeside: boolean;
  readonly warn: (message: string, context: Record<string, unknown>) => void;
}

export function createHandBackLedger(deps: HandBackLedgerDeps): HandBackLedger {
  const pending = new Map<string, Hold>();
  const abandoned = new Map<string, Hold & { readonly lastSeen?: number }>();

  const keyOf = (topic: string, id: string): string => `${topic}@${id}`;

  const handBack = async (
    topic: string,
    id: string,
    leftBy = deps.clientInstanceID
  ): Promise<void> => {
    if (deps.programBeside) return;
    await deps.client().unsubscribe({ sessionID: id, topics: [topic], clientInstanceID: leftBy });
  };

  const warnRefused = (error: unknown, logFields: Record<string, unknown>): void => {
    deps.warn(
      isBusUnanswered(error)
        ? "envoy: the listener's message bus did not answer the hand-back of a role this process gave up. The listener may already have freed the claim. The registry may already be without the role's topic."
        : "envoy: a role this process gave up was not handed back",
      { ...logFields, error: messageFor(error) }
    );
  };

  return {
    handBack,

    owes: (topic, id) => pending.has(keyOf(topic, id)) || abandoned.has(keyOf(topic, id)),

    handBackOrAbandon: (topic, id, logFields) =>
      handBack(topic, id).catch((error: unknown) => {
        abandoned.set(keyOf(topic, id), { topic, id });
        warnRefused(error, logFields);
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
        await handBack(hold.topic, hold.id).catch((error: unknown) => {
          failed.push(hold);
          warnRefused(error, { topic: hold.topic, sessionID: hold.id });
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
      if (deps.programBeside) return;
      const owed = new Map<string, Hold>();
      if (held !== undefined) owed.set(keyOf(held.topic, held.id), held);
      for (const [key, hold] of pending) owed.set(key, hold);
      for (const [key, hold] of abandoned) owed.set(key, { topic: hold.topic, id: hold.id });
      const handBackForStop = stopHandBack(deps.client());
      await Promise.all(
        [...owed.values()].map((hold) =>
          handBackForStop({
            sessionID: hold.id,
            topics: [hold.topic],
            clientInstanceID: deps.clientInstanceID,
          }).catch((error: unknown) =>
            warn(
              isBusUnanswered(error)
                ? "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic."
                : "envoy: the stop did not hand back a role this process held",
              { topic: hold.topic, sessionID: hold.id, error: messageFor(error) }
            )
          )
        )
      );
    },
  };
}
