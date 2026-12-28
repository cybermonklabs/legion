import type { RefusalClass } from "@legion/envoy-client/consumer-delivery";
import { messageFor } from "@legion/envoy-client/errors";

export interface TurnAskGate {
  readonly session: string;
  readonly askTurn: (ask: string) => Promise<boolean>;
  readonly forgetTurn: (ask: string) => Promise<void>;
}

export const TURN_ASK_BOUND_MS = 5_000;

export const TURN_ASK_REASK_MS = 10_000;

export interface AskedTurn {
  readonly gate: TurnAskGate;
  readonly ask: string;
}

export const TURN_ASK_REFUSAL = "startup_deferral" satisfies RefusalClass;

export interface TurnAsker {
  readonly ask: (gate: TurnAskGate, ask: string) => Promise<boolean>;
  readonly notStarted: (gate: TurnAskGate, ask: string) => void;
}

export function createTurnAsker(options: {
  readonly warn: (line: string) => void;
  readonly boundMs?: number;
}): TurnAsker {
  const boundMs = options.boundMs ?? TURN_ASK_BOUND_MS;
  const flights = new Map<string, Promise<boolean>>();

  const notStarted = (gate: TurnAskGate, ask: string): void => {
    void Promise.resolve()
      .then(() => gate.forgetTurn(ask))
      .catch((error: unknown) => {
        options.warn(
          `the daemon was not told that the turn ${ask} did not start; its hold of the session ends at its own bound: ${messageFor(error)}`
        );
      });
  };

  const answer = async (gate: TurnAskGate, ask: string): Promise<boolean> => {
    const late = Promise.withResolvers<boolean>();
    const timer = setTimeout(
      () => late.reject(new Error(`the daemon gave no answer within ${boundMs} ms`)),
      boundMs
    );
    try {
      return await Promise.race([Promise.resolve().then(() => gate.askTurn(ask)), late.promise]);
    } catch (error) {
      options.warn(
        `the turn ${ask} waits: the daemon's turn ask failed, so the session starts no turn now and asks again later: ${messageFor(error)}`
      );
      notStarted(gate, ask);
      return false;
    } finally {
      clearTimeout(timer);
    }
  };

  return {
    ask: async (gate, ask) => {
      const flying = flights.get(ask);
      if (flying !== undefined) {
        await flying;
        return false;
      }
      const flight = answer(gate, ask);
      flights.set(ask, flight);
      try {
        return await flight;
      } finally {
        if (flights.get(ask) === flight) flights.delete(ask);
      }
    },
    notStarted,
  };
}
