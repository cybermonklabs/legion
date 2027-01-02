import { describe, expect, test } from "bun:test";
import type { HeldReplayNotice } from "./missed-messages";
import { UnwrittenFrames, type UnwrittenFramesHost } from "./unwritten-frames";

function createHost(overrides: Partial<UnwrittenFramesHost> = {}): UnwrittenFramesHost & {
  readonly stored: HeldReplayNotice[];
  readonly handed: string[];
  readonly failures: unknown[];
  currentSession: string;
} {
  const stored: HeldReplayNotice[] = [];
  const handed: string[] = [];
  const failures: unknown[] = [];
  let currentSession = "ses_a";
  const host: UnwrittenFramesHost & {
    readonly stored: HeldReplayNotice[];
    readonly handed: string[];
    readonly failures: unknown[];
    currentSession: string;
  } = {
    get currentSession() {
      return currentSession;
    },
    set currentSession(value: string) {
      currentSession = value;
    },
    stored,
    handed,
    failures,
    sessionID: () => currentSession,
    hostIsOn: (id) => id === currentSession,
    settled: () => true,
    recordsAnswer: () => true,
    handCard: () => {},
    cardNotShown: () => {},
    handNotice: () => {},
    cardOf: () => undefined,
    matchTurn: () => undefined,
    written: async () => ({ kind: "passed-over" as const, shown: false, reason: "test" }),
    tellStopped: async () => ({ kind: "passed-over" as const, shown: false, reason: "test" }),
    tellUnreadStopped: async () => {},
    takesCardsBack: () => false,
    cardTag: () => undefined,
    keepWholeCard: () => undefined,
    withdraw: () => "gone",
    linesUnder: () => [],
    turnWithdrawn: () => {},
    handBackFailed: () => {},
    tellStoppedFailed: () => {},
    handNoticeFailed: (error) => {
      failures.push(error);
    },
    recordNotice: (notice) => {
      stored.push(notice);
    },
    noticeHanded: (id) => {
      handed.push(id);
    },
    recordNoticeFailed: () => {},
    ...overrides,
  };
  return host;
}

const tick = () => new Promise<void>((r) => setImmediate(r));

describe("UnwrittenFrames notice display", () => {
  test("a synchronous handNotice removes the notice immediately", () => {
    let shown = 0;
    const host = createHost({
      handNotice: () => {
        shown += 1;
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    frames.handNotices();
    expect(shown).toBe(1);
  });

  test("a synchronous throw allows retry on the next handNotices call", () => {
    let throws = true;
    let shown = 0;
    const host = createHost({
      handNotice: () => {
        if (throws) throw new Error("refused");
        shown += 1;
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(0);
    expect(host.failures).toHaveLength(1);

    throws = false;
    frames.handNotices();
    expect(shown).toBe(1);
  });

  test("deferred success: a resolved promise completes the notice", async () => {
    let shown = 0;
    const gates: { resolve: () => void; reject: (e: Error) => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    expect(host.stored).toHaveLength(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();

    frames.handNotices();
    expect(shown).toBe(1);
    expect(host.handed).toHaveLength(1);
  });

  test("deferred rejection: a rejected promise allows retry", async () => {
    let shown = 0;
    let rejects = true;
    const host = createHost({
      handNotice: () => {
        shown += 1;
        if (rejects) return Promise.reject(new Error("display failed"));
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    await tick();
    expect(host.failures).toHaveLength(1);

    rejects = false;
    frames.handNotices();
    expect(shown).toBe(2);
  });

  test("tick while unsettled: handNotices does not re-hand a pending notice", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    frames.handNotices();
    expect(shown).toBe(1);

    frames.handNotices();
    expect(shown).toBe(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();

    frames.handNotices();
    expect(shown).toBe(1);
  });

  test("later retry after rejection succeeds on the next handNotices", async () => {
    let attempts = 0;
    let rejects = true;
    const host = createHost({
      handNotice: () => {
        attempts += 1;
        if (rejects) return Promise.reject(new Error("display failed"));
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(attempts).toBe(1);

    await tick();
    expect(host.failures).toHaveLength(1);

    frames.handNotices();
    expect(attempts).toBe(2);
    await tick();
    expect(host.failures).toHaveLength(2);

    rejects = false;
    frames.handNotices();
    expect(attempts).toBe(3);

    frames.handNotices();
    expect(attempts).toBe(3);
  });

  test("session switch: a late resolve after releaseOtherSessions does not mark the new session's record", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    host.currentSession = "ses_b";
    frames.releaseOtherSessions("ses_b");

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();

    expect(host.handed).toHaveLength(0);

    let newShown = 0;
    host.handNotice = () => {
      newShown += 1;
    };
    frames.sendNotice("new missing events");
    expect(newShown).toBe(1);
  });

  test("session switch: a late rejection after releaseOtherSessions does not call handNoticeFailed", async () => {
    const host = createHost({
      handNotice: () => Promise.reject(new Error("display failed")),
    });
    const frames = new UnwrittenFrames(host);
    frames.sendNotice("missing events");

    host.currentSession = "ses_b";
    frames.releaseOtherSessions("ses_b");

    await tick();

    expect(host.failures).toHaveLength(0);
  });

  test("second outage: after first notice completes, a second sendNotice produces a new notice", async () => {
    let shown = 0;
    const host = createHost({
      handNotice: () => {
        shown += 1;
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    frames.sendNotice("missing events");
    expect(shown).toBe(2);
  });

  test("second outage with deferred success: after first resolves, second is accepted", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    let deferred = true;
    const host = createHost({
      handNotice: () => {
        shown += 1;
        if (deferred) {
          const gate = Promise.withResolvers<void>();
          gates.push(gate);
          return gate.promise;
        }
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();

    deferred = false;
    frames.sendNotice("missing events again");
    expect(shown).toBe(2);
  });

  test("control: without async handling, a rejected sendMessage promise would silently lose the notice", async () => {
    let attempts = 0;
    let failOnce = true;
    const host = createHost({
      handNotice: () => {
        attempts += 1;
        if (failOnce) {
          failOnce = false;
          return Promise.reject(new Error("sendMessage rejected"));
        }
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events");
    expect(attempts).toBe(1);

    await tick();
    expect(host.failures).toHaveLength(1);
    expect((host.failures[0] as Error).message).toBe("sendMessage rejected");

    frames.handNotices();
    expect(attempts).toBe(2);
    frames.handNotices();
    expect(attempts).toBe(2);
  });

  test("once notice: deferred success leaves the notice for the written path", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events", "github_withheld");
    expect(shown).toBe(1);
    expect(host.stored).toHaveLength(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();

    frames.handNotices();
    expect(shown).toBe(1);
  });

  test("once notice: deferred rejection clears the pending state for retry", async () => {
    let shown = 0;
    let rejects = true;
    const host = createHost({
      handNotice: () => {
        shown += 1;
        if (rejects) return Promise.reject(new Error("display failed"));
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events", "github_withheld");
    expect(shown).toBe(1);

    await tick();
    expect(host.failures).toHaveLength(1);

    rejects = false;
    frames.handNotices();
    expect(shown).toBe(2);
  });

  test("once notice: re-sending the same onceAs while pending does not duplicate", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events", "github_withheld");
    expect(shown).toBe(1);

    frames.sendNotice("missing events", "github_withheld");
    expect(shown).toBe(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();
  });

  test("handBackWithdrawn calls handNotices which skips pending notices", async () => {
    let shown = 0;
    const gates: { resolve: () => void }[] = [];
    const host = createHost({
      handNotice: () => {
        shown += 1;
        const gate = Promise.withResolvers<void>();
        gates.push(gate);
        return gate.promise;
      },
    });
    const frames = new UnwrittenFrames(host);

    frames.sendNotice("missing events");
    expect(shown).toBe(1);

    frames.handBackWithdrawn();
    expect(shown).toBe(1);

    expect(gates).toHaveLength(1);
    gates[0].resolve();
    await tick();
  });
});
