import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { createLegionDaemonClient } from "./daemon-client";
import {
  envoyPluginInterface,
  publishEnvoyPluginInterface,
  resetEnvoyPluginInterfaceForTests,
} from "./interface";
import { createTurnAsker, TURN_ASK_REFUSAL, type TurnAskGate } from "./turn-ask";
import { daemonTurnAsk } from "./turn-ask-daemon";
import { publishTurnAsk, turnAskFor, withdrawTurnAsk } from "./turn-ask-gate";

const CLAIM_SECRET = fixtureSecret("claim");

function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

async function hops(count: number): Promise<void> {
  for (let hop = 0; hop < count; hop += 1) await Promise.resolve();
}

interface DaemonModel {
  readonly gate: TurnAskGate;
  readonly asks: string[];
  readonly forgets: string[];
}

function daemonModel(answer: (ask: string, count: number) => Promise<boolean>): DaemonModel {
  const asks: string[] = [];
  const forgets: string[] = [];
  return {
    asks,
    forgets,
    gate: {
      session: "ses_worker",
      askTurn: (ask) => {
        asks.push(ask);
        return answer(ask, asks.length);
      },
      forgetTurn: async (ask) => {
        forgets.push(ask);
      },
    },
  };
}

describe("the turn asker", () => {
  test("passes the daemon's start and hold through, and forgets nothing it was answered", async () => {
    const warned: string[] = [];
    const asker = createTurnAsker({ warn: (line) => warned.push(line) });
    const daemon = daemonModel(async (ask) => ask === "evt-start");

    await expect(asker.ask(daemon.gate, "evt-start")).resolves.toBeTrue();
    await expect(asker.ask(daemon.gate, "evt-hold")).resolves.toBeFalse();
    expect(daemon.asks).toEqual(["evt-start", "evt-hold"]);
    expect(daemon.forgets).toEqual([]);
    expect(warned).toEqual([]);
    expect(TURN_ASK_REFUSAL).toBe("startup_deferral");
  });

  test("an ask that fails, or gets no answer within its bound, holds the turn and tells the daemon to forget it", async () => {
    const warned: string[] = [];
    const asker = createTurnAsker({ warn: (line) => warned.push(line), boundMs: 20 });
    const refused = daemonModel(async () => {
      throw Object.assign(new Error("Unable to connect"), { code: "ConnectionRefused" });
    });
    const silent = daemonModel(() => new Promise<boolean>(() => undefined));

    await expect(asker.ask(refused.gate, "evt-refused")).resolves.toBeFalse();
    jest.useFakeTimers();
    try {
      const waiting = asker.ask(silent.gate, "evt-silent");
      await hops(3);
      jest.advanceTimersByTime(20);
      await expect(waiting).resolves.toBeFalse();
    } finally {
      jest.useRealTimers();
    }
    await hops(3);

    expect(refused.forgets).toEqual(["evt-refused"]);
    expect(silent.forgets).toEqual(["evt-silent"]);
    expect(warned).toHaveLength(2);
    expect(warned[0]).toContain("evt-refused");
    expect(warned[1]).toContain("no answer within 20 ms");
  });

  test("a turn the daemon let start and that did not start is forgotten, and a failed forget is only a warning", async () => {
    const warned: string[] = [];
    const asker = createTurnAsker({ warn: (line) => warned.push(line) });
    const daemon = daemonModel(async () => true);
    const broken: TurnAskGate = {
      ...daemon.gate,
      forgetTurn: async () => {
        throw new Error("the daemon is restarting");
      },
    };

    asker.notStarted(daemon.gate, "evt-unstarted");
    asker.notStarted(broken, "evt-unforgotten");
    await hops(3);

    expect(daemon.forgets).toEqual(["evt-unstarted"]);
    expect(warned).toHaveLength(1);
    expect(warned[0]).toContain("evt-unforgotten");
  });

  test("P4: asks of one id in flight together share one daemon ask and start at most one turn, whether the answer is lost or doubled", async () => {
    for (let seed = 1; seed <= 200; seed += 1) {
      const random = seeded(seed);
      const asker = createTurnAsker({ warn: () => undefined, boundMs: 1_000 });
      const recorded: string[] = [];
      const daemon = daemonModel(async (ask) => {
        recorded.push(ask);
        await hops(Math.floor(random() * 6));
        if (random() < 0.3)
          throw new Error("the daemon's answer was lost after it recorded the start");
        return true;
      });
      let started = 0;
      for (let round = 0; round < 4 && started === 0; round += 1) {
        const copies = 1 + Math.floor(random() * 4);
        const answers = await Promise.all(
          Array.from({ length: copies }, async (_, copy) => {
            await hops(copy === 0 ? 0 : Math.floor(random() * 6));
            return asker.ask(daemon.gate, "evt-copied");
          })
        );
        const starts = answers.filter(Boolean).length;
        expect(starts, `seed ${seed} round ${round}: ${copies} copies`).toBeLessThanOrEqual(1);
        started += starts;
      }
      expect(started, `seed ${seed}`).toBeLessThanOrEqual(1);
    }
  });
});

describe("the daemon's turn ask", () => {
  const claim = {
    sessionID: "ses_implementer_208",
    claimToken: "legion-legion-legion-208-implementer",
    secret: CLAIM_SECRET,
  };

  test("asks the daemon with the claim's credentials, and forgets with forget: true", async () => {
    const bodies: unknown[] = [];
    const daemon = createLegionDaemonClient("http://daemon.test", {
      pluginContract: 60,
      fetch: (async (_input: string | URL | Request, init?: RequestInit) => {
        const body = JSON.parse(init?.body?.toString() ?? "{}") as { forget?: true };
        bodies.push(body);
        return Response.json({ start: body.forget !== true });
      }) as typeof fetch,
    });
    const gate = daemonTurnAsk({
      session: claim.sessionID,
      daemon: () => daemon,
      claim: () => claim,
    });

    expect(gate.session).toBe(claim.sessionID);
    await expect(gate.askTurn("evt-208-card")).resolves.toBeTrue();
    await expect(gate.forgetTurn("evt-208-card")).resolves.toBeUndefined();
    expect(bodies).toEqual([
      {
        claimToken: claim.claimToken,
        sessionId: claim.sessionID,
        secret: CLAIM_SECRET,
        ask: "evt-208-card",
      },
      {
        claimToken: claim.claimToken,
        sessionId: claim.sessionID,
        secret: CLAIM_SECRET,
        ask: "evt-208-card",
        forget: true,
      },
    ]);
  });

  test("with no claim it asks nothing and lets the turn start, as a session with no claim does", async () => {
    let requests = 0;
    const daemon = createLegionDaemonClient("http://daemon.test", {
      pluginContract: 60,
      fetch: (async (_input, _init) => {
        requests += 1;
        return Response.json({ start: false });
      }) as typeof fetch,
    });
    const gate = daemonTurnAsk({
      session: claim.sessionID,
      daemon: () => daemon,
      claim: () => undefined,
    });

    await expect(gate.askTurn("evt-208-card")).resolves.toBeTrue();
    await expect(gate.forgetTurn("evt-208-card")).resolves.toBeUndefined();
    expect(requests).toBe(0);
  });

  test("an ask the daemon does not answer within its bound rejects, so the asker holds the turn", async () => {
    const daemon = createLegionDaemonClient("http://daemon.test", {
      pluginContract: 60,
      fetch: ((_input: string | URL | Request, init?: RequestInit) => {
        const answer = Promise.withResolvers<Response>();
        init?.signal?.addEventListener("abort", () => answer.reject(init.signal?.reason));
        return answer.promise;
      }) as typeof fetch,
    });
    const gate = daemonTurnAsk({
      session: claim.sessionID,
      daemon: () => daemon,
      claim: () => claim,
      boundMs: 20,
    });

    jest.useFakeTimers();
    try {
      const asked = gate.askTurn("evt-208-card");
      await hops(3);
      jest.advanceTimersByTime(20);
      await expect(asked).rejects.toThrow("no answer within 20ms");
    } finally {
      jest.useRealTimers();
    }
  });
});

describe("the turn ask on the plugin interface", () => {
  beforeEach(() => {
    resetEnvoyPluginInterfaceForTests();
  });
  afterEach(() => {
    resetEnvoyPluginInterfaceForTests();
  });

  const gateOf = (session: string): TurnAskGate => ({
    session,
    askTurn: async () => true,
    forgetTurn: async () => undefined,
  });

  test("C1: a session reads only the gate its own claim published, and none before pi-envoy publishes", () => {
    const gate = gateOf("ses_claimed");
    publishTurnAsk(gate);
    expect(turnAskFor("ses_claimed")).toBeUndefined();

    publishEnvoyPluginInterface("file:///plugins/pi-envoy/dist/envoy.js");
    expect(turnAskFor("ses_claimed")).toBe(gate);
    expect(turnAskFor("ses_unclaimed")).toBeUndefined();
    expect(turnAskFor("")).toBeUndefined();
  });

  test("a withdrawal of another session leaves the gate, and its own session's withdrawal removes it", () => {
    publishEnvoyPluginInterface("file:///plugins/pi-envoy/dist/envoy.js");
    const gate = gateOf("ses_claimed");
    publishTurnAsk(gate);

    withdrawTurnAsk("ses_other");
    expect(envoyPluginInterface().turnAsk).toBe(gate);
    withdrawTurnAsk("ses_claimed");
    expect(envoyPluginInterface().turnAsk).toBeUndefined();
    expect(turnAskFor("ses_claimed")).toBeUndefined();
  });
});
