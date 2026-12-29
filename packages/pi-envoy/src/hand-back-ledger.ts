import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type EnvoyClient,
  isBusUnanswered,
  isInterestOrderSuperseded,
  stopHandBack,
} from "@legion/envoy-client/transport";
import { obligationKey, type RoleAuthorityEffect } from "./role-authority";

export type HandBackOutcome = "handed back" | "superseded" | "failed";

export interface HandBackLedger {
  readonly release: (
    effect: Extract<RoleAuthorityEffect, { kind: "release" }>
  ) => Promise<HandBackOutcome>;
  readonly handBackAll: (
    effect: Extract<RoleAuthorityEffect, { kind: "handBackAll" }>,
    warn?: (message: string, context: Record<string, unknown>) => void
  ) => Promise<void>;
  readonly releasing: () => readonly string[];
}

export interface HandBackLedgerDeps {
  readonly client: () => EnvoyClient;
  readonly clientInstanceID: string;
  readonly warn: (message: string, context: Record<string, unknown>) => void;
  readonly started: (instance: string) => (outcome: HandBackOutcome) => void;
}

export function createHandBackLedger(deps: HandBackLedgerDeps): HandBackLedger {
  const flights = new Map<string, Promise<HandBackOutcome>>();
  const address = (instance: string, role?: string) => {
    const key = obligationKey(instance);
    const at = key.lastIndexOf("@");
    return { topic: ROLE_TOPIC_PREFIX + (role ?? key.slice(0, at)), sessionID: key.slice(at + 1) };
  };
  return {
    releasing: () => [...flights.keys()],
    release: (effect) => {
      const existing = flights.get(effect.key);
      if (existing !== undefined) return existing;
      const { topic, sessionID } = address(effect.key, effect.role);
      const answered = deps.started(effect.key);
      const sending = deps.client().unsubscribe({
        sessionID,
        topics: [topic],
        clientInstanceID: deps.clientInstanceID,
      }).then(
        (): HandBackOutcome => {
          answered("handed back");
          return "handed back";
        },
        (error: unknown): HandBackOutcome => {
          const superseded = isInterestOrderSuperseded(error);
          answered(superseded ? "superseded" : "failed");
          deps.warn(
            superseded
              ? "envoy: the listener refused the hand-back of a role this process gave up, as a newer call of the session stands; nothing sends it again before the stop"
              : isBusUnanswered(error)
                ? "envoy: the listener's message bus did not answer the hand-back of a role this process gave up. The listener may already have freed the claim. The registry may already be without the role's topic."
                : "envoy: a role this process gave up was not handed back",
            { ...(effect.warningRole === undefined ? { topic } : { role: effect.warningRole }),
              sessionID, error: messageFor(error) }
          );
          return superseded ? "superseded" : "failed";
        }
      ).finally(() => {
        if (flights.get(effect.key) === sending) flights.delete(effect.key);
      });
      flights.set(effect.key, sending);
      return sending;
    },
    handBackAll: async (effect, warn = deps.warn) => {
      const bySession = new Map<string, Set<string>>();
      for (const key of [...effect.keys, ...flights.keys()]) {
        const { topic, sessionID } = address(key, effect.roles?.[obligationKey(key)]);
        let topics = bySession.get(sessionID);
        if (topics === undefined) {
          topics = new Set();
          bySession.set(sessionID, topics);
        }
        topics.add(topic);
      }
      const send = stopHandBack(deps.client());
      await Promise.all([...bySession].map(async ([sessionID, topics]) => {
        try {
          await send({ sessionID, topics: [...topics], clientInstanceID: deps.clientInstanceID });
        } catch (error) {
          for (const topic of topics)
            warn(
              isBusUnanswered(error)
                ? "envoy: the listener's message bus did not answer the stop's hand-back of a role this process held. The listener may already have freed the claim. The registry may already be without the role's topic."
                : "envoy: the stop did not hand back a role this process held",
              { topic, sessionID, error: messageFor(error) }
            );
        }
      }));
    },
  };
}
