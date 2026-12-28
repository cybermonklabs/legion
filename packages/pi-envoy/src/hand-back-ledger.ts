import { messageFor } from "@legion/envoy-client/errors";
import { type EnvoyClient, isBusUnanswered, stopHandBack } from "@legion/envoy-client/transport";
import { listenerRoleTopicKey } from "./listener-role-name";

export interface HandBackLedger {
  readonly handBackOrAbandon: (
    topic: string,
    id: string,
    logFields: Record<string, unknown>
  ) => Promise<void>;
  readonly settleEnded: (
    acting: () => boolean,
    dispose: (hold: Hold) => "adopt" | "drop" | "defer" | "release"
  ) => Promise<boolean>;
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

interface Hold {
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
  const releasing = new Set<Hold>();

  const keyOf = (topic: string, id: string): string => `${listenerRoleTopicKey(topic)}@${id}`;

  const handBack = async (topic: string, id: string): Promise<void> => {
    await deps
      .client()
      .unsubscribe({ sessionID: id, topics: [topic], clientInstanceID: deps.clientInstanceID });
  };

  const warnRefused = (error: unknown, logFields: Record<string, unknown>): void => {
    deps.warn(
      isBusUnanswered(error)
        ? "envoy: the listener's message bus did not answer the hand-back of a role this process gave up. The listener may already have freed the claim. The registry may already be without the role's topic."
        : "envoy: a role this process gave up was not handed back",
      { ...logFields, error: messageFor(error) }
    );
  };

  const release = async (
    key: string,
    hold: Hold,
    logFields: Record<string, unknown>
  ): Promise<void> => {
    releasing.add(hold);
    try {
      await handBack(hold.topic, hold.id);
      if (pending.get(key) === hold) pending.delete(key);
    } catch (error) {
      if (pending.get(key) === hold) {
        pending.delete(key);
        abandoned.set(key, hold);
      }
      warnRefused(error, logFields);
    } finally {
      releasing.delete(hold);
    }
  };

  return {
    handBackOrAbandon: (topic, id, logFields) => {
      const key = keyOf(topic, id);
      const hold = { topic, id };
      abandoned.delete(key);
      pending.set(key, hold);
      return release(key, hold, logFields);
    },

    settleEnded: async (acting, dispose) => {
      let restored = false;
      for (const [key, hold] of pending) {
        if (!acting()) break;
        if (releasing.has(hold)) continue;
        const disposition = dispose(hold);
        if (disposition === "defer") continue;
        if (disposition === "drop") {
          pending.delete(key);
          continue;
        }
        if (disposition === "adopt") {
          pending.delete(key);
          restored = true;
          continue;
        }
        await release(key, hold, { topic: hold.topic, sessionID: hold.id });
      }
      return restored;
    },

    adoptFor: (sessionID) => {
      for (const [key, hold] of abandoned) {
        if (hold.id !== sessionID) continue;
        abandoned.delete(key);
        if (!pending.has(key)) pending.set(key, { topic: hold.topic, id: sessionID });
      }
    },

    recordEndedHold: (topic, id) => {
      const key = keyOf(topic, id);
      abandoned.delete(key);
      pending.set(key, { topic, id });
    },

    forgetHoldsOf: (topic) => {
      const role = listenerRoleTopicKey(topic);
      for (const [key, hold] of abandoned) {
        if (listenerRoleTopicKey(hold.topic) === role) abandoned.delete(key);
      }
      for (const [key, hold] of pending) {
        if (listenerRoleTopicKey(hold.topic) === role) pending.delete(key);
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
      if (!live() || seen === undefined || abandoned.get(key) !== hold) return true;
      if (hold.lastSeen !== undefined && seen !== hold.lastSeen) {
        abandoned.delete(key);
        return false;
      }
      abandoned.set(key, { topic: hold.topic, id: hold.id, lastSeen: seen });
      return true;
    },

    handBackAll: async (held, warn) => {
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
