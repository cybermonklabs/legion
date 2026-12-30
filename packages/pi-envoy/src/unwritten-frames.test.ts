import { describe, expect, test } from "bun:test";
import {
  createDeliveryDedupe,
  type DedupeIdentity,
  type DeliveryClaim,
  type DeliveryDedupe,
  type DispatchDelivery,
} from "@legion/envoy-client/delivery";
import { type CardDelivery, UnwrittenFrames, unwrittenCardKeys } from "./unwritten-frames";

const dispatchFrame = (n: number): DedupeIdentity => ({
  event_id: `event-${n}`,
  dedupe_key: `dispatch-${n}`,
  source: "dispatch",
});

const delivering = (
  id: string,
  kind: Pick<DispatchDelivery, "resource" | "direct">
): DispatchDelivery => ({
  ...kind,
  id,
  attempt: 1,
  mode: "steer",
  replyFields: {},
  issueKey: null,
  body: "Ship it.",
});

const writtenCard = (details: Record<string, string>) => ({
  role: "custom",
  customType: "envoy-message",
  content: "card",
  details,
});

interface Handed {
  readonly content: unknown;
  readonly deliverAs: CardDelivery;
  readonly identity: DedupeIdentity | undefined;
  readonly dispatchMessageId?: string;
}

function notingClaim() {
  const became: ("settled" | "released")[] = [];
  const claim: DeliveryClaim = {
    settle: () => {
      became.push("settled");
    },
    release: () => {
      became.push("released");
    },
  };
  return { claim, became };
}

function harness() {
  const dedupe: DeliveryDedupe = createDeliveryDedupe();
  const state = {
    session: "s1",
    hostSession: undefined as string | undefined,
    settled: true,
    refuseHand: false,
    refuseRecord: false,
    matched: undefined as string | undefined,
  };
  const recorded: { session: string; identity: DedupeIdentity }[] = [];
  const notShown: { session: string; identity: DedupeIdentity | undefined }[] = [];
  const handed: Handed[] = [];
  const withdrawn: [string, string][] = [];
  const handBackFailures: string[] = [];
  const notices: string[] = [];
  const noticeFailures: string[] = [];
  const noticeRecords: {
    session: string;
    id: string;
    content?: string;
    handed?: true;
  }[] = [];
  const recordFailures: string[] = [];
  const takes: { session: string; post: string; message: unknown }[] = [];
  const frames = new UnwrittenFrames({
    sessionID: () => state.session,
    hostIsOn: (id) => id === (state.hostSession ?? state.session),
    settled: () => state.settled,
    recordDelivered: async (session, identity) => {
      recorded.push({ session, identity });
    },
    handCard: (content, deliverAs, identity, dispatchMessageId) => {
      if (state.refuseHand) throw new Error("the host refused the card");
      handed.push({
        content,
        deliverAs,
        identity,
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
      });
    },
    cardNotShown: (session, identity) => notShown.push({ session, identity }),
    recordTake: (session, post, message) => takes.push({ session, post, message }),
    handNotice: (content) => {
      if (state.refuseHand) throw new Error("the host refused the notice");
      notices.push(content);
    },
    matchTurn: () => state.matched,
    turnWithdrawn: (sessionID, messageID) => withdrawn.push([sessionID, messageID]),
    handBackFailed: (identity, error) =>
      handBackFailures.push(`${identity.event_id}: ${(error as Error).message}`),
    handNoticeFailed: (error) => noticeFailures.push((error as Error).message),
    recordNotice: (id, content) => {
      if (state.refuseRecord) throw new Error("the session file refused the record");
      noticeRecords.push({ session: state.session, id, content });
    },
    noticeHanded: (id) => {
      if (state.refuseRecord) throw new Error("the session file refused the record");
      noticeRecords.push({ session: state.session, id, handed: true });
    },
    recordNoticeFailed: (error) => recordFailures.push((error as Error).message),
  });
  const claim = (identity: DedupeIdentity) => {
    const taken = dedupe.claim(identity);
    if (taken === undefined) throw new Error("the frame was claimed already");
    return taken;
  };
  const claimState = (identity: DedupeIdentity): "pending" | "settled" | "released" => {
    if (dedupe.pending(identity)) return "pending";
    const again = dedupe.claim(identity);
    if (again === undefined) return "settled";
    again.release();
    return "released";
  };
  return {
    frames,
    state,
    recorded,
    notShown,
    handed,
    notices,
    withdrawn,
    handBackFailures,
    noticeFailures,
    noticeRecords,
    recordFailures,
    takes,
    claim,
    claimState,
  };
}

describe("a card handed to the host", () => {
  test("waits under its event id and its dedupe key, and is recorded once written under either", async () => {
    const { frames, recorded, handed, claim, claimState } = harness();
    const frame = dispatchFrame(1);

    expect(frames.sendCard("s1", "card", "aside", frame, claim(frame))).toBe("queued");
    expect(handed).toEqual([{ content: "card", deliverAs: "aside", identity: frame }]);
    expect(frames.waitsOnCard({ dedupe_key: "dispatch-1", source: "dispatch" })).toBe(true);
    expect(claimState(frame)).toBe("pending");

    await frames.written(writtenCard({ dedupe_key: "dispatch-1" }));

    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
    expect(frames.waitsOnCard(frame)).toBe(false);
    await frames.written(writtenCard({ event_id: "event-1" }));
    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
  });

  // If this test fails because it is brittle, delete it.
  test("that delivers a mention records its take with the written card, once; a direct message's or post's card is that record itself", async () => {
    const { frames, takes, handed, claim } = harness();
    const cards = [
      delivering("mention-1", { resource: "comment" }),
      delivering("message-1", { resource: "message" }),
      delivering("post-1", { resource: "comment", direct: true }),
    ];
    for (const [n, delivery] of cards.entries()) {
      const frame = dispatchFrame(n + 1);
      frames.sendCard("s1", "card", "card", frame, claim(frame), delivery);
    }
    const card = writtenCard({ event_id: "event-1" });
    await frames.written(card);
    await frames.written(writtenCard({ event_id: "event-2" }));
    await frames.written(writtenCard({ event_id: "event-3" }));
    await frames.written(card);

    expect(takes).toEqual([{ session: "s1", post: "mention-1", message: card }]);
    expect(handed.map(({ dispatchMessageId }) => dispatchMessageId)).toEqual([
      undefined,
      "message-1",
      "post-1",
    ]);
  });

  test("does not wait when the ledger keeps nothing of its frame, and settles its claim at once", () => {
    const { frames, recorded, handed } = harness();
    const frame: DedupeIdentity = { dedupe_key: "content-hash", source: "mcp" };
    const { claim, became } = notingClaim();

    expect(unwrittenCardKeys({})).toEqual([]);
    expect(frames.sendCard("s1", "card", "card", frame, claim)).toBe("shown");
    expect(frames.sendCard("s1", "notice", "card", undefined, undefined)).toBe("shown");
    expect(handed).toHaveLength(2);
    expect(frames.waitsOnCard(frame)).toBe(false);
    expect(became).toEqual(["settled"]);
    expect(recorded).toEqual([]);
  });

  test("leaves nothing waiting and releases its claim when the host refuses it", () => {
    const { frames, state, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    const unkept = notingClaim();
    state.refuseHand = true;

    expect(() => frames.sendCard("s1", "card", "card", frame, claim(frame))).toThrow(
      "the host refused the card"
    );
    expect(() =>
      frames.sendCard("s1", "card", "card", { dedupe_key: "content-hash" }, unkept.claim)
    ).toThrow("the host refused the card");
    expect(frames.waitsOnCard(frame)).toBe(false);
    expect(claimState(frame)).toBe("released");
    expect(unkept.became).toEqual(["released"]);
  });

  test("written once the host is on another session is recorded for the session it was shown in", async () => {
    const { frames, state, recorded, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "card", frame, claim(frame));

    state.session = "s2";
    await frames.written(writtenCard({ event_id: "event-1" }));

    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
  });

  test("for a session that is not the one open here is handed to nobody, its claim released", () => {
    const { frames, state, handed, notShown, claim, claimState } = harness();
    const frame = dispatchFrame(1);

    expect(frames.sendCard("s2", "card", "card", frame, claim(frame))).toBe("closed");

    expect(handed).toEqual([]);
    expect(notShown).toEqual([{ session: "s2", identity: frame }]);
    expect(frames.waitsOnCard(frame)).toBe(false);
    expect(claimState(frame)).toBe("released");

    state.session = "s2";
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);
  });

  test("carded into the session the host moved to asks for its record under that session", async () => {
    const { frames, state, recorded, handed, claim, claimState } = harness();
    const frame: DedupeIdentity = {
      event_id: "event-1",
      dedupe_key: "relay-1",
      source: "github",
    };
    state.hostSession = "s2";

    expect(frames.sendCard("s2", "card", "card", frame, claim(frame))).toBe("queued");
    expect(handed).toEqual([{ content: "card", deliverAs: "card", identity: frame }]);

    await frames.written(writtenCard({ event_id: "event-1" }));

    expect(recorded).toEqual([{ session: "s2", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
  });
});

describe("a card the host withdrew unwritten", () => {
  test("is handed again, as it was and under its claim, only once a host moment passed", () => {
    const { frames, state, handed, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "aside", frame, claim(frame));

    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
    state.settled = false;
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
    state.settled = true;
    frames.handBackWithdrawn();

    expect(handed).toEqual([
      { content: "card", deliverAs: "aside", identity: frame },
      { content: "card", deliverAs: "aside", identity: frame },
    ]);
    expect(claimState(frame)).toBe("pending");
    expect(frames.waitsOnCard(frame)).toBe(true);
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(2);
  });

  test("is handed again after a run that ended aborted", () => {
    const { frames, handed, claim } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "card", frame, claim(frame));

    frames.runAborted();
    frames.handBackWithdrawn();

    expect(handed).toHaveLength(2);
  });

  test("of another session is not handed back", () => {
    const { frames, state, handed, claim } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "card", frame, claim(frame));

    state.session = "s2";
    frames.runAborted();
    frames.handBackWithdrawn();

    expect(handed).toHaveLength(1);
  });

  test("that cannot be handed again is reported and still waits, to be handed at the next moment", () => {
    const { frames, state, handed, handBackFailures, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "card", frame, claim(frame));
    frames.runAborted();

    state.refuseHand = true;
    frames.handBackWithdrawn();
    expect(handBackFailures).toEqual(["event-1: the host refused the card"]);
    expect(frames.waitsOnCard(frame)).toBe(true);
    expect(claimState(frame)).toBe("pending");

    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(2);
  });
});

describe("an inert card", () => {
  test("sent while the host is not settled is held, and handed once at the first settled moment", () => {
    const { frames, state, handed, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    state.settled = false;

    expect(frames.sendCard("s1", "card", "inert", frame, claim(frame))).toBe("queued");
    expect(handed).toEqual([]);
    expect(frames.waitsOnCard(frame)).toBe(true);
    expect(claimState(frame)).toBe("pending");

    frames.handBackWithdrawn();
    expect(handed).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
    expect(claimState(frame)).toBe("pending");

    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
  });

  test("sent while the host is settled is handed at once", () => {
    const { frames, handed, claim } = harness();
    const frame = dispatchFrame(1);

    expect(frames.sendCard("s1", "card", "inert", frame, claim(frame))).toBe("queued");

    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
  });

  test("held, that cannot be handed at a settled moment, is reported and handed at the next", () => {
    const { frames, state, handed, handBackFailures, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    state.settled = false;
    frames.sendCard("s1", "card", "inert", frame, claim(frame));

    state.settled = true;
    state.refuseHand = true;
    frames.handBackWithdrawn();
    expect(handBackFailures).toEqual(["event-1: the host refused the card"]);
    expect(handed).toEqual([]);
    expect(frames.waitsOnCard(frame)).toBe(true);
    expect(claimState(frame)).toBe("pending");

    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
  });

  test("held when the host moves to another session is dropped, its claim released", () => {
    const { frames, state, handed, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    state.settled = false;
    frames.sendCard("s1", "card", "inert", frame, claim(frame));

    state.session = "s2";
    frames.releaseOtherSessions("s2");
    expect(frames.waitsOnCard(frame)).toBe(false);
    expect(claimState(frame)).toBe("released");

    state.settled = true;
    frames.handBackWithdrawn();
    state.session = "s1";
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);
  });

  test("whose frame the ledger keeps nothing of, sent while the host is busy, is not handed and its claim is released", () => {
    const { frames, state, handed } = harness();
    const frame: DedupeIdentity = { dedupe_key: "content-hash", source: "mcp" };
    const { claim, became } = notingClaim();
    state.settled = false;

    frames.sendCard("s1", "card", "inert", frame, claim);

    expect(handed).toEqual([]);
    expect(frames.waitsOnCard(frame)).toBe(false);
    expect(became).toEqual(["released"]);
  });

  test("held, is handed naming the Dispatch message it delivers, as one handed at once is", () => {
    const { frames, state, handed, claim } = harness();
    const held = dispatchFrame(1);
    const atOnce = dispatchFrame(2);
    state.settled = false;
    const message = { resource: "message" } as const;
    frames.sendCard("s1", "late BTW", "inert", held, claim(held), delivering("message-1", message));
    expect(handed).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    frames.sendCard("s1", "card", "card", atOnce, claim(atOnce), delivering("message-2", message));

    expect(handed).toEqual([
      {
        content: "late BTW",
        deliverAs: "inert",
        identity: held,
        dispatchMessageId: "message-1",
      },
      {
        content: "card",
        deliverAs: "card",
        identity: atOnce,
        dispatchMessageId: "message-2",
      },
    ]);
  });
});

describe("a replay notice", () => {
  test("sent while the host is not settled is held, and handed once at the first settled moment", () => {
    const { frames, state, notices, handed } = harness();
    state.settled = false;

    frames.sendNotice("stream recreated");
    frames.sendNotice("retention gap");
    expect(notices).toEqual([]);
    frames.handBackWithdrawn();
    expect(notices).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["stream recreated", "retention gap"]);

    frames.handBackWithdrawn();
    expect(notices).toEqual(["stream recreated", "retention gap"]);
    expect(handed).toEqual([]);
  });

  test("held during a turn is handed once at the turn's end, which hands no waiting card again", () => {
    const { frames, state, notices, handed, claim } = harness();
    const frame = dispatchFrame(1);
    frames.sendCard("s1", "card", "aside", frame, claim(frame));
    state.settled = false;
    frames.sendNotice("retention gap");
    frames.handNotices();
    expect(notices).toEqual([]);

    state.settled = true;
    frames.handNotices();
    frames.handNotices();
    expect(notices).toEqual(["retention gap"]);

    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
  });

  test("sent while the host is settled is handed at once", () => {
    const { frames, notices } = harness();

    frames.sendNotice("retention gap");

    expect(notices).toEqual(["retention gap"]);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["retention gap"]);
  });

  test("that cannot be handed is reported and held, in order, for the next settled moment", () => {
    const { frames, state, notices, noticeFailures } = harness();
    state.refuseHand = true;

    frames.sendNotice("stream recreated");
    expect(noticeFailures).toEqual(["the host refused the notice"]);
    state.settled = false;
    frames.sendNotice("retention gap");
    expect(notices).toEqual([]);

    state.settled = true;
    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["stream recreated", "retention gap"]);
    expect(noticeFailures).toHaveLength(1);
  });

  test("held when the host moves to another session is dropped", () => {
    const { frames, state, notices } = harness();
    state.settled = false;
    frames.sendNotice("retention gap");

    state.session = "s2";
    frames.releaseOtherSessions("s2");
    state.settled = true;
    frames.handBackWithdrawn();
    state.session = "s1";
    frames.handBackWithdrawn();

    expect(notices).toEqual([]);
  });

  test("held while the host is not settled is recorded in the transcript of its session", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;

    frames.sendNotice("stream recreated");
    frames.sendNotice("retention gap");

    expect(notices).toEqual([]);
    expect(noticeRecords).toEqual([
      { session: "s1", id: expect.any(String), content: "stream recreated" },
      { session: "s1", id: expect.any(String), content: "retention gap" },
    ]);
    expect(noticeRecords[0]?.id).not.toBe(noticeRecords[1]?.id);
  });

  test("held, then handed at a settled moment, is recorded handed under the id it was held by", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;
    frames.sendNotice("retention gap");
    const id = noticeRecords[0]?.id;

    state.settled = true;
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([
      { session: "s1", id: expect.any(String), content: "retention gap" },
      { session: "s1", id, handed: true },
    ]);
  });

  test("is answered stored only once the session file holds it", () => {
    const { frames, state } = harness();
    expect(frames.sendNotice("handed at once")).toBeUndefined();

    state.settled = false;
    expect(frames.sendNotice("held and recorded")).toBe("stored");

    state.refuseRecord = true;
    expect(frames.sendNotice("held in memory alone")).toBeUndefined();
  });

  test("handed at once records nothing", () => {
    const { frames, notices, noticeRecords } = harness();

    frames.sendNotice("retention gap");
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([]);
  });

  test("the host refused at once is held and recorded", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.refuseHand = true;
    frames.sendNotice("retention gap");
    expect(noticeRecords).toEqual([
      { session: "s1", id: expect.any(String), content: "retention gap" },
    ]);

    state.refuseHand = false;
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords[1]).toEqual({
      session: "s1",
      id: noticeRecords[0]?.id,
      handed: true,
    });
  });

  test("whose record the session file refuses is reported and still held in this process", () => {
    const { frames, state, notices, noticeRecords, recordFailures } = harness();
    state.settled = false;
    state.refuseRecord = true;
    frames.sendNotice("retention gap");
    expect(recordFailures).toEqual(["the session file refused the record"]);

    state.settled = true;
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([]);
    expect(recordFailures).toHaveLength(1);
  });

  test("requeued from the transcript by its id is handed once, however often it is requeued", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;
    frames.sendNotice("stream recreated");
    const recordedHeld = noticeRecords.length;
    const held = [{ id: "notice-1", content: "retention gap" }];

    frames.requeueNotices(held);
    frames.requeueNotices(held);
    expect(noticeRecords).toHaveLength(recordedHeld);
    state.settled = true;
    frames.handBackWithdrawn();
    frames.requeueNotices(held);
    frames.handBackWithdrawn();

    expect(notices).toEqual(["stream recreated", "retention gap"]);
    expect(noticeRecords.slice(recordedHeld)).toEqual([
      { session: "s1", id: noticeRecords[0]?.id, handed: true },
      { session: "s1", id: "notice-1", handed: true },
    ]);
  });

  test("held for a session, then requeued from a fork's copy of its entry, is handed once in the fork", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;
    frames.sendNotice("retention gap");
    const id = noticeRecords[0]?.id ?? "";
    const held = [{ id, content: "retention gap" }];

    state.session = "s2";
    frames.requeueNotices(held);
    frames.requeueNotices(held);
    frames.releaseOtherSessions("s2");
    state.settled = true;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["retention gap"]);
    frames.requeueNotices(held);
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([
      { session: "s1", id, content: "retention gap" },
      { session: "s2", id, handed: true },
    ]);
  });
});

describe("a notice with an async host", () => {
  function asyncHarness() {
    const notices: string[] = [];
    const noticeFailures: string[] = [];
    const noticeRecords: {
      session: string;
      id: string;
      content?: string;
      handed?: true;
    }[] = [];
    const recordFailures: string[] = [];
    const state = {
      session: "s1",
      hostSession: undefined as string | undefined,
      settled: true,
      refuseHand: false,
      asyncResult: undefined as
        | {
            resolve: () => void;
            reject: (error: Error) => void;
            promise: Promise<void>;
          }
        | undefined,
    };
    const frames = new UnwrittenFrames({
      sessionID: () => state.session,
      hostIsOn: (id) => id === (state.hostSession ?? state.session),
      settled: () => state.settled,
      recordDelivered: async () => undefined,
      handCard: () => undefined,
      cardNotShown: () => undefined,
      handNotice: (content): void | PromiseLike<void> => {
        if (state.refuseHand) throw new Error("the host refused the notice");
        notices.push(content);
        if (state.asyncResult !== undefined) return state.asyncResult.promise;
      },
      matchTurn: () => undefined,
      turnWithdrawn: () => undefined,
      handBackFailed: () => undefined,
      handNoticeFailed: (error) => noticeFailures.push((error as Error).message),
      recordTake: () => undefined,
      recordNotice: (id, content) => {
        noticeRecords.push({ session: state.session, id, content });
      },
      noticeHanded: (id) => {
        noticeRecords.push({ session: state.session, id, handed: true });
      },
      recordNoticeFailed: (error) => recordFailures.push((error as Error).message),
    });
    const deferHand = () => {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      state.asyncResult = { promise, resolve, reject };
    };
    return {
      frames,
      state,
      notices,
      noticeFailures,
      noticeRecords,
      recordFailures,
      deferHand,
    };
  }

  test("a sync throw leaves the notice in the queue and retries on handBackWithdrawn", () => {
    const { frames, state, notices, noticeFailures } = asyncHarness();
    state.refuseHand = true;
    frames.sendNotice("withheld topics");
    expect(notices).toEqual([]);
    expect(noticeFailures).toHaveLength(1);

    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
  });

  test("an async rejection keeps the notice for retry and reports the failure", async () => {
    const { frames, state, notices, noticeFailures, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);
    expect(noticeFailures).toEqual([]);

    state.asyncResult!.reject(new Error("the display failed"));
    await Promise.resolve();
    expect(noticeFailures).toEqual(["the display failed"]);

    state.asyncResult = undefined;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics", "withheld topics"]);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics", "withheld topics"]);
  });

  test("a delayed async resolution hands and records the notice", async () => {
    const { frames, state, notices, noticeRecords, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);
    expect(noticeRecords.filter((r) => r.content !== undefined)).toHaveLength(1);
    expect(noticeRecords.filter((r) => r.handed === true)).toEqual([]);

    state.asyncResult!.resolve();
    await Promise.resolve();
    expect(noticeRecords.filter((r) => r.handed === true)).toHaveLength(1);

    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
  });

  test("no unhandled rejection when the notice is removed before the promise settles", async () => {
    const { frames, state, notices, noticeFailures, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);

    state.session = "s2";
    frames.releaseOtherSessions("s2");

    state.asyncResult!.reject(new Error("late failure"));
    await Promise.resolve();
    expect(noticeFailures).toEqual([]);
  });

  test("a pending async notice is skipped during handBackWithdrawn and not double-handed", async () => {
    const { frames, state, notices, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);

    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);

    state.asyncResult!.resolve();
    await Promise.resolve();

    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
  });

  test("session switch before async completion prevents noticeHanded on wrong session", async () => {
    const { frames, state, notices, noticeRecords, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);
    const recorded = noticeRecords.filter((r) => r.content !== undefined);
    expect(recorded).toHaveLength(1);
    expect(recorded[0]!.session).toBe("s1");

    state.session = "s2";

    state.asyncResult!.resolve();
    await Promise.resolve();
    expect(noticeRecords.filter((r) => r.handed === true)).toEqual([]);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
  });

  test("switch-back replays the pending notice on the original session", async () => {
    const { frames, state, notices, noticeRecords, noticeFailures, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);

    state.asyncResult!.reject(new Error("display failed"));
    await Promise.resolve();
    expect(noticeFailures).toEqual(["display failed"]);

    state.session = "s2";
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);

    state.session = "s1";
    state.asyncResult = undefined;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics", "withheld topics"]);
    expect(noticeRecords.filter((r) => r.handed === true)).toHaveLength(1);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics", "withheld topics"]);
  });

  test("late A success while B is the real host does not deliver noticeHanded", async () => {
    const { frames, state, notices, noticeRecords, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);
    const recorded = noticeRecords.filter((r) => r.content !== undefined);
    expect(recorded).toHaveLength(1);
    expect(recorded[0]!.session).toBe("s1");

    state.hostSession = "s2";

    state.asyncResult!.resolve();
    await Promise.resolve();
    expect(noticeRecords.filter((r) => r.handed === true)).toEqual([]);
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics"]);
  });

  test("late A rejection while B is the real host keeps the notice for retry", async () => {
    const { frames, state, notices, noticeFailures, noticeRecords, deferHand } = asyncHarness();
    deferHand();
    frames.sendNotice("withheld topics");
    expect(notices).toEqual(["withheld topics"]);

    state.hostSession = "s2";

    state.asyncResult!.reject(new Error("display failed in transit"));
    await Promise.resolve();
    expect(noticeFailures).toEqual(["display failed in transit"]);

    state.hostSession = undefined;
    state.asyncResult = undefined;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["withheld topics", "withheld topics"]);
    expect(noticeRecords.filter((r) => r.handed === true)).toHaveLength(1);
  });

  test("real host order: releaseOtherSessions drops A's pending, requeueNotices restores B's, no duplicate on return", async () => {
    const { frames, state, notices, noticeRecords, noticeFailures, deferHand } = asyncHarness();

    deferHand();
    frames.sendNotice("A's withheld warning");
    expect(notices).toEqual(["A's withheld warning"]);
    const aRecords = noticeRecords.filter((r) => r.content !== undefined);
    expect(aRecords).toHaveLength(1);

    state.hostSession = "s2";

    state.asyncResult!.resolve();
    await Promise.resolve();
    expect(noticeRecords.filter((r) => r.handed === true)).toEqual([]);

    state.session = "s2";
    state.hostSession = undefined;

    frames.releaseOtherSessions("s2");

    frames.requeueNotices([{ id: "b-notice-1", content: "B's warning" }]);

    state.asyncResult = undefined;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["A's withheld warning", "B's warning"]);
    const bHanded = noticeRecords.filter((r) => r.handed === true && r.session === "s2");
    expect(bHanded).toHaveLength(1);

    state.hostSession = "s1";
    state.session = "s1";
    state.hostSession = undefined;
    frames.releaseOtherSessions("s1");
    frames.handBackWithdrawn();
    expect(notices).toEqual(["A's withheld warning", "B's warning"]);
    expect(noticeFailures).toEqual([]);
  });
});

describe("a person's turn handed to the host", () => {
  test("is recorded once the host writes the message it is found as", async () => {
    const { frames, state, recorded, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: frame,
      claim: claim(frame),
      via: "typed",
    });

    await frames.written({ role: "user", content: "other" });
    expect(recorded).toEqual([]);

    state.matched = "m-1";
    await frames.written({ role: "user", content: "hello" });

    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
  });

  test("answered as submitting no message is done with at once", async () => {
    const { frames, recorded, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: frame,
      claim: claim(frame),
      via: "typed",
    });

    await frames.turnHandled("m-1");
    await frames.turnHandled("m-unknown");

    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
  });

  test("sent as text is done with at the run's end, found or not; a typed one waits on", async () => {
    const { frames, recorded, claim, claimState } = harness();
    const text = dispatchFrame(1);
    const typed = dispatchFrame(2);
    const elsewhere = dispatchFrame(3);
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: text,
      claim: claim(text),
      via: "text",
    });
    frames.awaitTurn("m-2", {
      sessionID: "s1",
      identity: typed,
      claim: claim(typed),
      via: "typed",
    });
    frames.awaitTurn("m-3", {
      sessionID: "s0",
      identity: elsewhere,
      claim: claim(elsewhere),
      via: "text",
    });

    await frames.textTurnsEnded();

    expect(recorded).toEqual([{ session: "s1", identity: text }]);
    expect(claimState(text)).toBe("settled");
    expect(claimState(typed)).toBe("pending");
    expect(claimState(elsewhere)).toBe("pending");
  });

  test("an interrupt withdrew is released, not handed again, once it was in the host's queue, unless sent as text", async () => {
    const { frames, recorded, withdrawn, handed, claim, claimState } = harness();
    const typed = dispatchFrame(1);
    const text = dispatchFrame(2);
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: typed,
      claim: claim(typed),
      via: "typed",
    });
    frames.awaitTurn("m-2", {
      sessionID: "s1",
      identity: text,
      claim: claim(text),
      via: "text",
    });
    frames.runAborted();
    await frames.textTurnsEnded();
    expect(recorded).toEqual([{ session: "s1", identity: text }]);
    expect(claimState(text)).toBe("settled");

    frames.handBackWithdrawn();
    expect(withdrawn).toEqual([]);
    expect(claimState(typed)).toBe("pending");

    frames.turnSubmitted("m-1");
    frames.handBackWithdrawn();
    expect(withdrawn).toEqual([]);
    frames.handBackWithdrawn();

    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(claimState(typed)).toBe("released");
    expect(recorded).toEqual([{ session: "s1", identity: text }]);
    expect(handed).toEqual([]);
  });

  test("of a frame with no identity settles its claim at once and waits on nothing", async () => {
    const { frames, state, recorded, withdrawn } = harness();
    const text = notingClaim();
    const typed = notingClaim();

    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: undefined,
      claim: text.claim,
      via: "text",
    });
    frames.awaitTurn("m-2", {
      sessionID: "s1",
      identity: undefined,
      claim: typed.claim,
      via: "typed",
    });
    expect(text.became).toEqual(["settled"]);
    expect(typed.became).toEqual(["settled"]);

    state.matched = "m-1";
    await frames.written({ role: "user", content: "hello" });
    await frames.textTurnsEnded();
    frames.turnSubmitted("m-2");
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    frames.releaseOtherSessions("s2");
    expect(recorded).toEqual([]);
    expect(withdrawn).toEqual([]);
    expect(text.became).toEqual(["settled"]);
    expect(typed.became).toEqual(["settled"]);
  });
});

describe("a person's turn withdrawn by Stop", () => {
  test("an accepted turn never handed to the host is recorded and settled without awaiting a turn", async () => {
    const { frames, state, recorded, withdrawn } = harness();
    const frame = dispatchFrame(1);
    const { claim, became } = notingClaim();
    await frames.withdrawUnhanded("m-1", {
      sessionID: "s1",
      identity: frame,
      claim,
    });

    expect(frames.typedTurns("s1")).toEqual([]);
    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["settled"]);
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1" });
    frames.handBackWithdrawn();
    frames.releaseOtherSessions("s2");
    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(became).toEqual(["settled"]);
  });

  test("an unhanded withdrawal with no frame identity settles without a ledger write", async () => {
    const { frames, recorded, withdrawn } = harness();
    const { claim, became } = notingClaim();
    await frames.withdrawUnhanded("m-1", {
      sessionID: "s1",
      identity: undefined,
      claim,
    });
    expect(frames.typedTurns("s1")).toEqual([]);
    expect(recorded).toEqual([]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["settled"]);
  });

  test("a turn removed before a throwing abort releases once without recording it", async () => {
    const { frames, recorded, withdrawn } = harness();
    const frame = dispatchFrame(1);
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: frame,
      claim,
      via: "typed",
    });
    frames.releaseTurn("m-1");
    frames.releaseTurn("m-1");
    await frames.turnWithdrawn("m-1");
    frames.turnSubmitted("m-1");
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(frames.typedTurns("s1")).toEqual([]);
    expect(recorded).toEqual([]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["released"]);
  });

  test("a withdrawn turn leaves the turns it waits on, its claim settles and is never released, and the ledger records its frame", async () => {
    const { frames, recorded } = harness();
    const frame = dispatchFrame(1);
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: frame,
      claim,
      via: "typed",
    });
    frames.turnSubmitted("m-1");

    await frames.turnWithdrawn("m-1");

    expect(frames.typedTurns("s1")).toEqual([]);
    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(became).toEqual(["settled"]);
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    frames.releaseOtherSessions("s2");
    expect(became).toEqual(["settled"]);
  });

  test("a later submit, write or handled completion of a withdrawn turn changes nothing", async () => {
    const { frames, state, recorded, claim, claimState } = harness();
    const frame = dispatchFrame(1);
    frames.awaitTurn("m-1", {
      sessionID: "s1",
      identity: frame,
      claim: claim(frame),
      via: "typed",
    });

    await frames.turnWithdrawn("m-1");
    frames.turnSubmitted("m-1");
    state.matched = "m-1";
    await frames.written({
      role: "user",
      tag: "m-1",
      content: "late host completion",
    });
    await frames.turnHandled("m-1");
    await frames.turnWithdrawn("m-1");
    await frames.turnWithdrawn("unknown");
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();

    expect(frames.typedTurns("s1")).toEqual([]);
    expect(recorded).toEqual([{ session: "s1", identity: frame }]);
    expect(claimState(frame)).toBe("settled");
  });

  test("the typed turns still waiting for a session are listed, answered or not, and only that session's", async () => {
    const { frames, claim } = harness();
    for (const [n, sessionID, via] of [
      [1, "s1", "typed"],
      [2, "s2", "typed"],
      [3, "s1", "text"],
      [4, "s1", "typed"],
      [5, "s1", "typed"],
      [6, "s1", "typed"],
    ] as const) {
      const identity = dispatchFrame(n);
      frames.awaitTurn(`m-${n}`, {
        sessionID,
        via,
        identity,
        claim: claim(identity),
      });
    }
    frames.turnSubmitted("m-1");
    frames.turnSubmitted("m-2");
    frames.turnSubmitted("m-5");
    await frames.turnHandled("m-5");
    await frames.turnWithdrawn("m-6");
    const card = dispatchFrame(7);
    frames.sendCard(
      "s1",
      "card",
      "card",
      card,
      claim(card),
      delivering("m-7", { resource: "message" })
    );

    expect(frames.typedTurns("s1")).toEqual(["m-1", "m-4"]);
    expect(frames.typedTurns("s2")).toEqual(["m-2"]);
    expect(frames.typedTurns("unknown")).toEqual([]);
    expect(frames.typedTurns("s1")).toEqual(["m-1", "m-4"]);
    expect(frames.waitsOnCard(card)).toBe(true);
  });
});

describe("a session change", () => {
  test("releases what the session left was handed and has not written, and keeps the rest", async () => {
    const { frames, state, recorded, claim, claimState } = harness();
    const leftCard = dispatchFrame(1);
    const leftTurn = dispatchFrame(2);
    const keptCard = dispatchFrame(3);
    frames.sendCard("s1", "card", "card", leftCard, claim(leftCard));
    frames.awaitTurn("m-2", {
      sessionID: "s1",
      identity: leftTurn,
      claim: claim(leftTurn),
      via: "typed",
    });
    state.session = "s2";
    frames.sendCard("s2", "card", "card", keptCard, claim(keptCard));

    frames.releaseOtherSessions("s2");

    expect(claimState(leftCard)).toBe("released");
    expect(claimState(leftTurn)).toBe("released");
    expect(claimState(keptCard)).toBe("pending");
    expect(frames.waitsOnCard(leftCard)).toBe(false);
    await frames.written(writtenCard({ event_id: "event-1" }));
    await frames.written(writtenCard({ event_id: "event-3" }));
    expect(recorded).toEqual([{ session: "s2", identity: keptCard }]);
  });
});
