import { type LegionDaemonClient, withBound } from "./daemon-client";
import { TURN_ASK_BOUND_MS, type TurnAskGate } from "./turn-ask";

export interface TurnAskClaim {
  readonly sessionID: string;
  readonly claimToken: string;
  readonly secret: string;
}

export function daemonTurnAsk(deps: {
  readonly session: string;
  readonly daemon: () => LegionDaemonClient;
  readonly claim: () => TurnAskClaim | undefined | Promise<TurnAskClaim | undefined>;
  readonly boundMs?: number;
}): TurnAskGate {
  const send = async (ask: string, forget: boolean): Promise<boolean | undefined> => {
    const claim = await deps.claim();
    if (claim === undefined) return undefined;
    const answer = await withBound(
      (signal) =>
        deps.daemon().turnAsk(
          {
            claimToken: claim.claimToken,
            sessionId: claim.sessionID,
            secret: claim.secret,
            ask,
            ...(forget ? { forget: true as const } : {}),
          },
          { signal }
        ),
      deps.boundMs ?? TURN_ASK_BOUND_MS
    );
    return answer.start;
  };
  return {
    session: deps.session,
    askTurn: async (ask) => (await send(ask, false)) ?? true,
    forgetTurn: async (ask) => {
      await send(ask, true);
    },
  };
}
