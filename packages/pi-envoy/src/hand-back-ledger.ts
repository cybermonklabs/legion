import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { RoleClaimAnswer, SessionRegistry } from "@legion/envoy-client/host/session-registry";
import { listenerRoleKey, roleHeldBy } from "@legion/envoy-client/transport";

export interface HandBackLedger {
  readonly handBack: (hold: Hold) => Promise<void>;
  readonly claim: (hold: Hold, send: () => Promise<RoleClaimAnswer>) => Promise<RoleClaimAnswer>;
  readonly settleClaim: (hold: Hold) => void;
  readonly owed: (topic: string, id: string) => Hold | undefined;
  readonly handBackOrAbandon: (hold: Hold, logFields: Record<string, unknown>) => Promise<void>;
  readonly settleEnded: (
    acting: () => boolean,
    isWanted: (hold: Hold) => boolean,
    adopt: (hold: Hold) => void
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
}

export interface Hold {
  readonly topic: string;
  readonly id: string;
}

export interface HandBackLedgerDeps {
  readonly client: () => SessionRegistry;
  readonly clientInstanceID: string;
  readonly warn: (message: string, context: Record<string, unknown>) => void;
}

export function createHandBackLedger(deps: HandBackLedgerDeps): HandBackLedger {
  const pending = new Map<string, Hold>();
  const abandoned = new Map<string, Hold>();
  const openClaims = new Map<string, Hold>();

  const keyOf = (topic: string, id: string): string => `${topic}@${id}`;
  const roleOf = (topic: string): string => topic.slice(ROLE_TOPIC_PREFIX.length);
  const endOpenClaims = (topic: string): void => {
    const role = listenerRoleKey(roleOf(topic));
    for (const [key, hold] of openClaims) {
      if (listenerRoleKey(roleOf(hold.topic)) === role) pending.set(key, hold);
    }
  };
  const settleClaim = ({ topic, id }: Hold): void => {
    openClaims.delete(keyOf(topic, id));
  };

  const handBack = async (hold: Hold): Promise<void> => {
    await deps.client().unsubscribe({ sessionID: hold.id, topics: [hold.topic] });
    settleClaim(hold);
    pending.delete(keyOf(hold.topic, hold.id));
  };

  const warnRefused = (error: unknown, logFields: Record<string, unknown>): void => {
    deps.warn("envoy: a role this process gave up was not handed back", {
      ...logFields,
      error: messageFor(error),
    });
  };

  return {
    handBack,

    claim: async (hold, send) => {
      openClaims.set(keyOf(hold.topic, hold.id), hold);
      const result = await send().catch((error: unknown) => {
        settleClaim(hold);
        throw error;
      });
      if (!result.claimed) settleClaim(hold);
      return result;
    },

    settleClaim,

    owed: (topic, id) => pending.get(keyOf(topic, id)) ?? abandoned.get(keyOf(topic, id)),

    handBackOrAbandon: (hold, logFields) => {
      endOpenClaims(hold.topic);
      return handBack(hold).catch((error: unknown) => {
        abandoned.set(keyOf(hold.topic, hold.id), hold);
        warnRefused(error, logFields);
      });
    },

    settleEnded: async (acting, isWanted, adopt) => {
      let restored = false;
      const failed: Hold[] = [];
      for (const [key, hold] of pending) {
        if (!acting()) break;
        pending.delete(key);
        if (isWanted(hold)) {
          adopt(hold);
          restored = true;
          continue;
        }
        await handBack(hold).catch((error: unknown) => {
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
        pending.set(key, hold);
      }
    },

    recordEndedHold: (topic, id) => {
      endOpenClaims(topic);
      pending.set(keyOf(topic, id), { topic, id });
    },

    forgetHoldsOf: (topic) => {
      const role = listenerRoleKey(roleOf(topic));
      for (const kept of [abandoned, pending, openClaims]) {
        for (const [key, hold] of kept) {
          if (listenerRoleKey(roleOf(hold.topic)) === role) kept.delete(key);
        }
      }
    },

    observeAbandonedHold: async (topic, role, holder, live) => {
      if (holder === undefined) return false;
      const key = keyOf(topic, holder);
      if (!abandoned.has(key)) return false;
      const { clientInstanceID } = deps;
      const isTaken = await deps
        .client()
        .getRole(role)
        .then(
          (info) =>
            info.holder === holder &&
            info.handed_back !== true &&
            !roleHeldBy(info, holder, clientInstanceID),
          () => false
        );
      if (!live() || !isTaken) return true;
      abandoned.delete(key);
      return false;
    },
  };
}
