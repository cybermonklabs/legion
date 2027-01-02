import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  createRoleHandBacks,
  type RoleHandBack,
  type RoleHandBacks,
  roleRelease,
} from "@legion/envoy-client/host/removals";
import type { RoleClaimAnswer, SessionRegistry } from "@legion/envoy-client/host/session-registry";
import {
  isBusUnanswered,
  listenerRoleKey,
  roleClaimMayLand,
  roleHeldBy,
  stopHandBack,
} from "@legion/envoy-client/transport";

export interface HandBackLedger {
  readonly handBack: (hold: Hold, leftBy?: string) => Promise<void>;
  readonly settleUnanswered: RoleHandBacks["settle"];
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
  readonly handBackAll: (
    held: Hold | undefined,
    claimsEnded: Promise<void>,
    warn: (message: string, context: Record<string, unknown>) => void
  ) => Promise<void>;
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

  const underWay = new Set<RoleHandBack>();
  const claimNumbers = new Map<
    string,
    { readonly sessionID: string; readonly epoch: number | undefined }
  >();

  const handBacks = createRoleHandBacks((release) => deps.client().unsubscribe(release));

  const keyOf = (topic: string, id: string): string => `${topic}@${id}`;
  const roleOf = (topic: string): string => topic.slice(ROLE_TOPIC_PREFIX.length);
  const numberOf = (role: string, sessionID: string): number | undefined => {
    const granted = claimNumbers.get(listenerRoleKey(role));
    return granted?.sessionID === sessionID ? granted.epoch : undefined;
  };
  const forgetNumber = (role: string, sessionID: string): void => {
    const key = listenerRoleKey(role);
    if (claimNumbers.get(key)?.sessionID === sessionID) claimNumbers.delete(key);
  };
  const handBackOf = ({ topic, id }: Hold, leftBy?: string): RoleHandBack => ({
    role: roleOf(topic),
    sessionID: id,
    leftBy: leftBy ?? deps.clientInstanceID,
    epoch: leftBy === undefined ? numberOf(roleOf(topic), id) : undefined,
  });

  const endOpenClaims = (topic: string): void => {
    const role = listenerRoleKey(roleOf(topic));
    for (const [key, hold] of openClaims) {
      if (listenerRoleKey(roleOf(hold.topic)) === role) pending.set(key, hold);
    }
  };
  const settleClaim = ({ topic, id }: Hold): void => {
    openClaims.delete(keyOf(topic, id));
  };

  const handBack = async (hold: Hold, leftBy?: string): Promise<void> => {
    const sent = handBackOf(hold, leftBy);
    underWay.add(sent);
    try {
      await handBacks.send(sent);
    } finally {
      underWay.delete(sent);
    }
    settleClaim(hold);
    pending.delete(keyOf(hold.topic, hold.id));
    const { role, sessionID, epoch } = sent;
    if (numberOf(role, sessionID) === epoch) forgetNumber(role, sessionID);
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

    claim: async (hold, send) => {
      const role = roleOf(hold.topic);
      forgetNumber(role, hold.id);
      openClaims.set(keyOf(hold.topic, hold.id), hold);
      const result = await send().catch((error: unknown) => {
        if (!roleClaimMayLand(error)) settleClaim(hold);
        throw error;
      });
      if (!result.claimed) settleClaim(hold);
      else {
        claimNumbers.set(listenerRoleKey(role), { sessionID: hold.id, epoch: result.holderEpoch });
      }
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

    handBackAll: async (held, claimsEnded, warn) => {
      const holds = [...pending.values(), ...abandoned.values(), ...(held ? [held] : [])];
      const owed = new Map(
        [...underWay, ...holds.map((hold) => handBackOf(hold))].map((sent) => [
          `${sent.role}@${sent.sessionID}`,
          sent,
        ])
      );
      const handBackForStop = stopHandBack(deps.client());
      const give = (sent: RoleHandBack): Promise<void> =>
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
        );
      const claims = [...openClaims.values()];
      await Promise.all([
        ...[...owed.values()].map(give),
        claimsEnded.then(() => Promise.all(claims.map((hold) => give(handBackOf(hold))))),
      ]);
    },
  };
}
