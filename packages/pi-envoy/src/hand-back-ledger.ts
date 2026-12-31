import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  createRoleHandBacks,
  type RoleHandBack,
  type RoleHandBacks,
  roleRelease,
} from "@legion/envoy-client/host/removals";
import {
  type EnvoyClient,
  isBusUnanswered,
  listenerRoleKey,
  stopHandBack,
} from "@legion/envoy-client/transport";

export interface HandBackLedger {
  readonly handBack: (hold: Hold, leftBy?: string) => Promise<void>;
  readonly settleUnanswered: RoleHandBacks["settle"];
  readonly owed: (topic: string, id: string) => Hold | undefined;
  readonly handBackOrAbandon: (hold: Hold, logFields: Record<string, unknown>) => Promise<void>;
  readonly settleEnded: (
    acting: () => boolean,
    isWanted: (hold: Hold) => boolean,
    adopt: (hold: Hold) => void
  ) => Promise<boolean>;
  readonly adoptFor: (sessionID: string) => void;
  readonly recordEndedHold: (topic: string, id: string, epoch?: number) => void;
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
  readonly epoch?: number | undefined;
}

export interface HandBackLedgerDeps {
  readonly client: () => EnvoyClient;
  readonly clientInstanceID: string;
  readonly warn: (message: string, context: Record<string, unknown>) => void;
}

export function createHandBackLedger(deps: HandBackLedgerDeps): HandBackLedger {
  const pending = new Map<string, Hold>();
  const abandoned = new Map<string, Hold & { readonly lastSeen?: number }>();

  const underWay = new Set<RoleHandBack>();

  const handBacks = createRoleHandBacks((release) => deps.client().unsubscribe(release));

  const keyOf = (topic: string, id: string): string => `${topic}@${id}`;
  const roleOf = (topic: string): string => topic.slice(ROLE_TOPIC_PREFIX.length);
  const handBackOf = (hold: Hold, leftBy = deps.clientInstanceID): RoleHandBack => ({
    role: roleOf(hold.topic),
    sessionID: hold.id,
    leftBy,
    epoch: hold.epoch,
  });

  const handBack = async (hold: Hold, leftBy?: string): Promise<void> => {
    const sent = handBackOf(hold, leftBy);
    underWay.add(sent);
    try {
      await handBacks.send(sent);
    } finally {
      underWay.delete(sent);
    }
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

    settleUnanswered: handBacks.settle,

    owed: (topic, id) => pending.get(keyOf(topic, id)) ?? abandoned.get(keyOf(topic, id)),

    handBackOrAbandon: (hold, logFields) =>
      handBack(hold).catch((error: unknown) => {
        abandoned.set(keyOf(hold.topic, hold.id), hold);
        warnRefused(error, logFields);
      }),

    settleEnded: async (acting, isWanted, adopt) => {
      let restored = false;
      const failed: Hold[] = [];
      for (const [key, hold] of pending) {
        if (!acting()) break;
        const isBack = isWanted(hold);
        if (isBack && handBacks.isUnanswered(roleOf(hold.topic), hold.id)) continue;
        pending.delete(key);
        if (isBack) {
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
        pending.set(key, { topic: hold.topic, id: sessionID, epoch: hold.epoch });
      }
    },

    recordEndedHold: (topic, id, epoch) => {
      pending.set(keyOf(topic, id), { topic, id, epoch });
    },

    forgetHoldsOf: (topic) => {
      const role = listenerRoleKey(roleOf(topic));
      for (const [key, hold] of abandoned) {
        if (listenerRoleKey(roleOf(hold.topic)) === role) abandoned.delete(key);
      }
      for (const [key, hold] of pending) {
        if (listenerRoleKey(roleOf(hold.topic)) === role) pending.delete(key);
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
      abandoned.set(key, { ...hold, lastSeen: seen });
      return true;
    },

    handBackAll: async (held, warn) => {
      const holds = [...pending.values(), ...abandoned.values(), ...(held ? [held] : [])];
      const owed = new Map(
        [...underWay, ...holds.map((hold) => handBackOf(hold))].map((sent) => [
          `${sent.role}@${sent.sessionID}`,
          sent,
        ])
      );
      const handBackForStop = stopHandBack(deps.client());
      await Promise.all(
        [...owed.values()].map((sent) =>
          handBackForStop(roleRelease(sent)).catch((error: unknown) =>
            warn(
              isBusUnanswered(error)
                ? "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic."
                : "envoy: the stop did not hand back a role this process held",
              {
                topic: ROLE_TOPIC_PREFIX + sent.role,
                sessionID: sent.sessionID,
                error: messageFor(error),
              }
            )
          )
        )
      );
    },
  };
}
