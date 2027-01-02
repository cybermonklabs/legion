import { describe, expect, test } from "bun:test";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import type { RowReference } from "@legion/envoy-client/host/records";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { entryReceipt, type HandledOutcome } from "./host-records";
import { ENVOY_MESSAGE } from "./missed-messages";
import {
  type CardDelivery,
  type HandedTurn,
  type FrameClaim,
  UnwrittenFrames,
} from "./unwritten-frames";

const frameOf = (n: number, sessionId = "s1"): HandledIdentity => ({
  sessionId,
  source: "dispatch",
  eventId: `event-${n}`,
  dedupeKey: `dispatch-${n}`,
});

const ROW: RowReference = {
  binding: { sessionId: "s1", journalId: "s1" },
  journal: { journalId: "s1", incarnation: "s1" },
  location: { kind: "entry", entryId: "row-1", ordinal: 0 },
};

const SHOWN: HandledOutcome = {
  kind: "conversation",
  shown: true,
  effect: { kind: "conversation", row: ROW, receipt: entryReceipt(ROW), confirmedAt: 1 },
};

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

const CARD_TAG = "envoy-card:1";

interface Handed {
  readonly content: unknown;
  readonly deliverAs: CardDelivery;
  readonly identity: HandledIdentity;
  readonly dispatchMessageId?: string;
  readonly tag?: string;
}

function notingClaim(saved: boolean | Promise<boolean> = true) {
  const became: string[] = [];
  const claim: FrameClaim = {
    settle: async (outcome) => {
      became.push(outcome.kind);
      return saved;
    },
    release: () => {
      became.push("released");
    },
  };
  return { claim, became };
}

const turnOf = (
  identity: HandledIdentity,
  claim: FrameClaim,
  sessionID = "s1"
): HandedTurn => ({
  sessionID,
  identity,
  claim,
  delivery: delivering("m-1", { resource: "message" }),
});

async function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  await promise;
}

function harness(scheduleHandBack?: (run: () => void) => () => void) {
  const state = {
    session: "s1",
    hostSession: undefined as string | undefined,
    settled: true,
    answers: true,
    refuseHand: false,
    refuseRecord: false,
    matched: undefined as string | undefined,
    takesCardsBack: false,
    refuseWithdraw: false,
    answer: "gone" as "given-back" | "taken" | "gone",
    lines: [] as readonly unknown[],
    admits: true,
  };
  const asked: string[] = [];
  const written: HandledIdentity[] = [];
  const notShown: { session: string; identity: HandledIdentity }[] = [];
  const handed: Handed[] = [];
  const withdrawn: [string, string][] = [];
  const queued = new Set<string>();
  const failures: string[] = [];
  const notices: string[] = [];
  const noticeFailures: string[] = [];
  const noticeRecords: {
    session: string;
    id: string;
    content?: string;
    once?: true;
    handed?: true;
  }[] = [];
  const recordFailures: string[] = [];
  const frames = new UnwrittenFrames({
    sessionID: () => state.session,
    hostIsOn: (id) => id === (state.hostSession ?? state.session),
    settled: () => state.settled,
    ...(scheduleHandBack === undefined ? {} : { scheduleHandBack }),
    admitsTurns: () => state.admits,
    recordsAnswer: () => state.answers,
    handCard: (content, deliverAs, identity, dispatchMessageId, tag) => {
      if (state.refuseHand) throw new Error("the host refused the card");
      handed.push({
        content,
        deliverAs,
        identity,
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        ...(tag === undefined ? {} : { tag }),
      });
    },
    cardNotShown: (session, identity) => notShown.push({ session, identity }),
    handNotice: ({ content }) => {
      if (state.refuseHand) throw new Error("the host refused the notice");
      notices.push(content);
    },
    cardOf: (message) => (message as { readonly card?: HandledIdentity }).card,
    matchTurn: () => state.matched,
    written: async (identity) => {
      written.push(identity);
      return SHOWN;
    },
    takesCardsBack: () => state.takesCardsBack,
    cardTag: () => (state.takesCardsBack ? CARD_TAG : undefined),
    withdraw: (tag) => {
      if (state.refuseWithdraw) throw new Error("the host did not answer");
      asked.push(tag);
      return queued.delete(tag) ? "given-back" : state.answer;
    },
    linesUnder: () => state.lines,
    turnWithdrawn: (sessionID, messageID) => withdrawn.push([sessionID, messageID]),
    handBackFailed: (identity, error) =>
      failures.push(`${identity.eventId}: ${(error as Error).message}`),
    handNoticeFailed: (error) => noticeFailures.push((error as Error).message),
    recordNotice: ({ id, content, once }) => {
      if (state.refuseRecord) throw new Error("the session file refused the record");
      noticeRecords.push({ session: state.session, id, content, ...(once ? { once } : {}) });
    },
    noticeHanded: (id) => {
      if (state.refuseRecord) throw new Error("the session file refused the record");
      noticeRecords.push({ session: state.session, id, handed: true });
    },
    recordNoticeFailed: (error) => recordFailures.push((error as Error).message),
  });
  return {
    frames,
    state,
    asked,
    written,
    notShown,
    handed,
    notices,
    withdrawn,
    queued,
    failures,
    noticeFailures,
    noticeRecords,
    recordFailures,
  };
}

describe("a message that is taken back by its tag", () => {
  test("a card that still waits in the plugin comes back without the program", () => {
    const { frames, state, handed, queued } = harness();
    state.settled = false;
    frames.sendCard("s1", "words", "inert", frameOf(1), notingClaim().claim, undefined, "t-1");
    queued.add("t-1");
    expect(frames.takeBackTagged("t-1", false)).toBe("taken");
    expect(handed).toEqual([]);
    expect([...queued]).toEqual(["t-1"]);
  });

  test("a card in the program's queue comes back only if the program gives it back", () => {
    const { frames, handed, queued } = harness();
    for (const [n, tag] of ["queued", "taken"].entries()) {
      const { claim } = notingClaim();
      frames.sendCard("s1", "words", "card", frameOf(n), claim, undefined, tag);
    }
    expect(handed.map(({ tag }) => tag)).toEqual(["queued", "taken"]);
    queued.add("queued");
    expect(frames.takeBackTagged("queued", false)).toBe("taken");
    expect(frames.takeBackTagged("taken", false)).toBe("not-known");
    expect(frames.takeBackTagged("queued", false)).toBe("seen");
  });

  test("a card that a run of the program has is kept until the program no longer has it", () => {
    const { frames, state, handed } = harness();
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, "t-1");
    state.answer = "taken";
    expect(frames.takeBackTagged("t-1", false)).toBe("not-known");
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    expect(became).toEqual([]);

    state.answer = "gone";
    frames.handBackWithdrawn();
    expect(became).toEqual(["released"]);
    expect(handed).toHaveLength(1);
  });

  test("a card whose line the session has already ends as written, not as given back", async () => {
    const { frames, state, handed, written } = harness();
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, "t-1");
    expect(frames.takeBackTagged("t-1", false)).toBe("not-known");
    state.lines = [{ card: frameOf(1) }];
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    await settled();
    expect(written).toEqual([frameOf(1)]);
    expect(became).toEqual([SHOWN.kind]);
    expect(handed).toHaveLength(1);
  });

  test("a card that the program kept is not handed to it again", () => {
    const { frames, handed } = harness();
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, "t-1");
    expect(frames.takeBackTagged("t-1", true)).toBe("not-known");
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
    expect(became).toEqual(["released"]);
  });

  test("a typed turn comes back once, and its typing is withdrawn", () => {
    const { frames, queued, withdrawn } = harness();
    frames.awaitTurn("m-1", turnOf(frameOf(1), notingClaim().claim));
    expect(frames.takeBackTagged("m-1", false)).toBe("not-known");
    queued.add("m-1");
    expect(frames.takeBackTagged("m-1", false)).toBe("taken");
    expect(frames.takeBackTagged("m-1", false)).toBe("seen");
    expect(withdrawn).toEqual([["s1", "m-1"]]);
  });
});

describe("a card handed to the host", () => {
  test("waits under its event id and its dedupe key, and ends once written under either", async () => {
    const { frames, written, handed } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();

    expect(frames.sendCard("s1", "card", "aside", frame, claim)).toBe("queued");
    expect(handed).toEqual([{ content: "card", deliverAs: "aside", identity: frame }]);
    expect(became).toEqual([]);

    await frames.written({
      card: { sessionId: "s1", source: "dispatch", dedupeKey: "dispatch-1" },
    });

    expect(written).toEqual([frame]);
    expect(became).toEqual(["conversation"]);
    await frames.written({ card: { sessionId: "s1", source: "dispatch", eventId: "event-1" } });
    expect(became).toEqual(["conversation"]);
  });

  // If this test fails because it is brittle, delete it.
  test("that delivers a mention settles its frame with the written card, once, as a direct message's or post's does; only those two name the message they deliver", async () => {
    const { frames, written, handed } = harness();
    const cards = [
      delivering("mention-1", { resource: "comment" }),
      delivering("message-1", { resource: "message" }),
      delivering("post-1", { resource: "comment", direct: true }),
    ].map((delivery, index) => ({ delivery, card: frameOf(index + 1), ...notingClaim() }));
    for (const { delivery, card, claim } of cards) {
      frames.sendCard("s1", "card", "card", card, claim, delivery);
    }
    for (const { card } of [...cards, ...cards]) await frames.written({ card });

    expect(written).toEqual(cards.map(({ card }) => card));
    expect(cards.map(({ became }) => became)).toEqual([
      ["conversation"],
      ["conversation"],
      ["conversation"],
    ]);
    expect(handed.map(({ dispatchMessageId }) => dispatchMessageId)).toEqual([
      undefined,
      "message-1",
      "post-1",
    ]);
  });

  test("leaves nothing waiting and releases its claim when the host refuses it", () => {
    const { frames, state, handed } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    state.refuseHand = true;

    expect(() => frames.sendCard("s1", "card", "card", frame, claim)).toThrow(
      "the host refused the card"
    );
    expect(became).toEqual(["released"]);

    state.refuseHand = false;
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);
  });

  test("for a session that is not the one open here is handed to nobody, its claim released", () => {
    const { frames, state, handed, notShown } = harness();
    const frame = frameOf(1, "s2");
    const { claim, became } = notingClaim();

    expect(frames.sendCard("s2", "card", "card", frame, claim)).toBe("closed");

    expect(handed).toEqual([]);
    expect(notShown).toEqual([{ session: "s2", identity: frame }]);
    expect(became).toEqual(["released"]);

    state.session = "s2";
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);
  });
});

describe("a card the host withdrew unwritten", () => {
  test("schedules handback only while a card is owed and clears it once written", async () => {
    let handBack: (() => void) | undefined;
    const { frames, handed } = harness((run) => {
      handBack = run;
      return () => {
        handBack = undefined;
      };
    });
    expect(handBack).toBeUndefined();

    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "card", "aside", frame, claim);
    expect(handBack).toBeDefined();
    frames.runAborted();
    handBack?.();
    expect(handed.map(({ deliverAs }) => deliverAs)).toEqual(["aside", "aside"]);
    expect(became).toEqual([]);

    await frames.written({ card: frame });
    expect(became).toEqual(["conversation"]);
    expect(handBack).toBeUndefined();
  });

  test("is handed again, as it was and under its claim, only once a host moment passed", () => {
    const { frames, state, handed } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "card", "aside", frame, claim);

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
    expect(became).toEqual([]);
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(2);
  });

  test("is handed again after a run that ended aborted", () => {
    const { frames, handed } = harness();
    frames.sendCard("s1", "card", "card", frameOf(1), notingClaim().claim);

    frames.runAborted();
    frames.handBackWithdrawn();

    expect(handed).toHaveLength(2);
  });

  test("under a tag is asked for by it, and handed again where the host gives it back", () => {
    const { frames, state, asked, handed } = harness();
    Object.assign(state, { takesCardsBack: true, answer: "given-back" });
    frames.sendCard("s1", "card", "card", frameOf(1), notingClaim().claim);
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual([CARD_TAG]);
    expect(handed.map(({ tag }) => tag)).toEqual([CARD_TAG, CARD_TAG]);
  });

  test("whose line the session has already is settled as written, and not handed again", async () => {
    const { frames, state, asked, handed, written } = harness();
    Object.assign(state, { takesCardsBack: true, lines: [{ card: frameOf(1) }] });
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "card", "card", frameOf(1), claim);
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    await settled();
    expect(asked).toEqual([CARD_TAG]);
    expect(written).toEqual([frameOf(1)]);
    expect(became).toEqual([SHOWN.kind]);
    expect(handed).toHaveLength(1);
  });

  test("that a run of the host took and then dropped is handed again", () => {
    const { frames, state, handed } = harness();
    Object.assign(state, { takesCardsBack: true, answer: "taken" });
    frames.sendCard("s1", "card", "card", frameOf(1), notingClaim().claim);
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);

    state.answer = "gone";
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(2);
  });

  test("is not asked for at a moment that could not hand it again", () => {
    const { frames, state, asked } = harness();
    state.takesCardsBack = true;
    frames.sendCard("s1", "card", "card", frameOf(1), notingClaim().claim);
    frames.runAborted();

    state.answers = false;
    frames.handBackWithdrawn();
    state.answers = true;
    state.settled = false;
    frames.handBackWithdrawn();
    expect(asked).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    expect(asked).toEqual([CARD_TAG]);
  });

  test("of another session is not handed back", () => {
    const { frames, state, handed } = harness();
    frames.sendCard("s1", "card", "card", frameOf(1), notingClaim().claim);

    state.session = "s2";
    frames.runAborted();
    frames.handBackWithdrawn();

    expect(handed).toHaveLength(1);
  });

  test("that cannot be handed again is reported and still waits, to be handed at the next moment", () => {
    const { frames, state, handed, failures } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "card", "card", frame, claim);
    frames.runAborted();

    state.refuseHand = true;
    frames.handBackWithdrawn();
    expect(failures).toEqual(["event-1: the host refused the card"]);
    expect(became).toEqual([]);

    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(2);
  });
});

describe("an inert card", () => {
  test("sent while the host is not settled is held, and handed once at the first settled moment", () => {
    const { frames, state, handed } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    state.settled = false;

    expect(frames.sendCard("s1", "card", "inert", frame, claim)).toBe("queued");
    expect(handed).toEqual([]);

    frames.handBackWithdrawn();
    expect(handed).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
    expect(became).toEqual([]);

    frames.handBackWithdrawn();
    expect(handed).toHaveLength(1);
  });

  test("held is not handed while the session's records do not answer, and a held notice is", () => {
    const { frames, state, handed, notices } = harness();
    const frame = frameOf(1);
    state.settled = false;
    frames.sendCard("s1", "card", "inert", frame, notingClaim().claim);
    frames.sendNotice("notice");

    state.settled = true;
    state.answers = false;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["notice"]);
    expect(handed).toEqual([]);

    state.answers = true;
    frames.handBackWithdrawn();
    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
  });

  test("sent while the host is settled is handed at once", () => {
    const { frames, handed } = harness();
    const frame = frameOf(1);

    expect(frames.sendCard("s1", "card", "inert", frame, notingClaim().claim)).toBe("queued");

    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
  });

  test("held, that cannot be handed at a settled moment, is reported and handed at the next", () => {
    const { frames, state, handed, failures } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    state.settled = false;
    frames.sendCard("s1", "card", "inert", frame, claim);

    state.settled = true;
    state.refuseHand = true;
    frames.handBackWithdrawn();
    expect(failures).toEqual(["event-1: the host refused the card"]);
    expect(handed).toEqual([]);
    expect(became).toEqual([]);

    state.refuseHand = false;
    frames.handBackWithdrawn();
    expect(handed).toEqual([{ content: "card", deliverAs: "inert", identity: frame }]);
  });

  test("held when the host moves to another session is dropped, its claim released", () => {
    const { frames, state, handed } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    state.settled = false;
    frames.sendCard("s1", "card", "inert", frame, claim);

    state.session = "s2";
    frames.releaseOtherSessions("s2");
    expect(became).toContain("released");

    state.settled = true;
    frames.handBackWithdrawn();
    state.session = "s1";
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);
  });

  test("held, is handed naming the Dispatch message it delivers, as one handed at once is", () => {
    const { frames, state, handed } = harness();
    const held = frameOf(1);
    const atOnce = frameOf(2);
    state.settled = false;
    const message = { resource: "message" } as const;
    frames.sendCard(
      "s1",
      "late BTW",
      "inert",
      held,
      notingClaim().claim,
      delivering("message-1", message)
    );
    expect(handed).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    frames.sendCard(
      "s1",
      "card",
      "card",
      atOnce,
      notingClaim().claim,
      delivering("message-2", message)
    );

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

function noticeRow(eventId: string, mark: object = LOCAL_ENVOY_NOTICE) {
  const envoyIdentity = { sessionId: "s1", source: "envoy", sender: "envoy", eventId };
  return {
    role: "custom",
    customType: ENVOY_MESSAGE,
    details: { ...mark, envoyIdentity },
    card: envoyIdentity,
  };
}

describe("a replay notice", () => {
  const LOSS = "loss-of-stream-1-at-7";
  const NEXT_LOSS = "loss-of-stream-1-at-8";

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
    const { frames, state, notices, handed } = harness();
    frames.sendCard("s1", "card", "aside", frameOf(1), notingClaim().claim);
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

    expect(frames.sendNotice("retention gap")).toBe("handed");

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
    expect(frames.sendNotice("handed at once")).toBe("handed");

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
    expect(frames.sendNotice("retention gap")).toBe("stored");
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
    expect(frames.sendNotice("retention gap")).toBeUndefined();
    expect(recordFailures).toEqual(["the session file refused the record"]);

    state.settled = true;
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([]);
    expect(recordFailures).toHaveLength(1);
  });

  test("restored from the transcript by its id is handed once, however often it is restored", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;
    frames.sendNotice("stream recreated");
    const recordedHeld = noticeRecords.length;
    const held = [{ id: "notice-1", content: "retention gap", once: false }];

    frames.restoreNotices({ held, handed: new Set() });
    frames.restoreNotices({ held, handed: new Set() });
    expect(noticeRecords).toHaveLength(recordedHeld);
    state.settled = true;
    frames.handBackWithdrawn();
    frames.restoreNotices({ held, handed: new Set() });
    frames.handBackWithdrawn();

    expect(notices).toEqual(["stream recreated", "retention gap"]);
    expect(noticeRecords.slice(recordedHeld)).toEqual([
      { session: "s1", id: noticeRecords[0]?.id, handed: true },
      { session: "s1", id: "notice-1", handed: true },
    ]);
  });

  test("of one loss is saved before it is handed, is handed once however often the loss is named, and counts as handed once its row is written", async () => {
    const { frames, state, notices, noticeRecords } = harness();
    const saved = { session: "s1", id: LOSS, content: "retention gap", once: true } as const;
    state.settled = false;
    frames.sendNotice("retention gap", LOSS);
    frames.sendNotice("retention gap", LOSS);
    state.settled = true;
    frames.handBackWithdrawn();
    frames.sendNotice("retention gap", LOSS);
    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([saved]);

    await frames.written(noticeRow(LOSS, {}));
    expect(noticeRecords).toEqual([saved]);
    await frames.written(noticeRow(LOSS));
    await frames.written(noticeRow(LOSS));
    expect(frames.sendNotice("another gap", NEXT_LOSS)).toBe("stored");
    expect(notices).toEqual(["retention gap", "another gap"]);
    expect(noticeRecords).toEqual([
      saved,
      { session: "s1", id: LOSS, handed: true },
      { session: "s1", id: NEXT_LOSS, content: "another gap", once: true },
    ]);
  });

  test("of one loss whose session was left before its line is handed again on the return, until its line is written", async () => {
    const { frames, state, notices } = harness();
    const held = [{ id: LOSS, content: "retention gap", once: true }];
    const leaveAndReturn = () => {
      for (const session of ["s2", "s1"]) {
        state.session = session;
        frames.releaseOtherSessions(session);
      }
      frames.restoreNotices({ held, handed: new Set() });
      frames.handBackWithdrawn();
    };
    frames.sendNotice("retention gap", LOSS);
    expect(notices).toEqual(["retention gap"]);

    leaveAndReturn();
    expect(notices).toEqual(["retention gap", "retention gap"]);

    await frames.written(noticeRow(LOSS));
    leaveAndReturn();
    expect(notices).toEqual(["retention gap", "retention gap"]);
  });

  test("of one loss that the session file refused is saved at the next word of the loss", () => {
    const { frames, state, noticeRecords } = harness();
    state.settled = false;
    state.refuseRecord = true;
    expect(frames.sendNotice("retention gap", LOSS)).toBeUndefined();

    state.refuseRecord = false;
    expect(frames.sendNotice("retention gap", LOSS)).toBe("stored");
    expect(noticeRecords).toEqual([
      { session: "s1", id: LOSS, content: "retention gap", once: true },
    ]);
  });

  test("of one loss that is restored from its entry waits for its row again, whatever its id looks like", async () => {
    const { frames, notices, noticeRecords } = harness();
    const saved = { id: LOSS, content: "retention gap", once: true };
    frames.restoreNotices({ held: [saved], handed: new Set() });
    frames.handBackWithdrawn();
    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([]);
  });

  test("held for a session, then restored from a fork's copy of its entry, is handed once in the fork", () => {
    const { frames, state, notices, noticeRecords } = harness();
    state.settled = false;
    frames.sendNotice("retention gap");
    const id = noticeRecords[0]?.id ?? "";
    const held = [{ id, content: "retention gap", once: false }];

    state.session = "s2";
    frames.restoreNotices({ held, handed: new Set() });
    frames.restoreNotices({ held, handed: new Set() });
    frames.releaseOtherSessions("s2");
    state.settled = true;
    frames.handBackWithdrawn();
    expect(notices).toEqual(["retention gap"]);
    frames.restoreNotices({ held, handed: new Set() });
    frames.handBackWithdrawn();

    expect(notices).toEqual(["retention gap"]);
    expect(noticeRecords).toEqual([
      { session: "s1", id, content: "retention gap" },
      { session: "s2", id, handed: true },
    ]);
  });
});

describe("a person's turn handed to the host", () => {
  test("ends once the host writes the message it is found as", async () => {
    const { frames, state, written } = harness();
    const frame = frameOf(1);
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", turnOf(frame, claim));

    await frames.written({ role: "user", content: "other" });
    expect(became).toEqual([]);

    state.matched = "m-1";
    await frames.written({ role: "user", content: "hello" });

    expect(written).toEqual([frame]);
    expect(became).toEqual(["conversation"]);
  });

  const waiting = (takesCardsBack: boolean, isCommand: boolean) => {
    const held = harness();
    held.state.takesCardsBack = takesCardsBack;
    const { claim, became } = notingClaim();
    held.frames.awaitTurn("m-1", { ...turnOf(frameOf(1), claim), isCommand });
    held.frames.turnSubmitted("m-1");
    held.frames.runAborted();
    return { ...held, became };
  };

  test("that a run of the host has taken is released only once the host no longer has it", () => {
    const { frames, state, asked, withdrawn, became } = waiting(true, false);
    state.answer = "taken";
    frames.handBackWithdrawn();
    expect(asked).toEqual(["m-1"]);
    expect(withdrawn).toEqual([]);
    expect(became).toEqual([]);

    state.answer = "given-back";
    frames.handBackWithdrawn();
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["released"]);
  });

  test.each([
    { what: "that is a command other than a skill", takesCardsBack: true, isCommand: true },
    { what: "in a host that takes no card back", takesCardsBack: false, isCommand: false },
  ])("$what is released without asking the host", ({ takesCardsBack, isCommand }) => {
    const { frames, state, asked, withdrawn, became } = waiting(takesCardsBack, isCommand);
    state.answer = "taken";
    frames.handBackWithdrawn();
    expect(asked).toEqual([]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["released"]);
  });

  const skillWaiting = (type: () => Promise<void>) => {
    const held = waiting(true, true);
    const typings: Promise<void>[] = [];
    const typeAgain = (): Promise<void> => {
      const typing = type().then(() => held.frames.turnSubmitted("m-1", typeAgain));
      typings.push(typing);
      return typing;
    };
    held.frames.turnSubmitted("m-1", typeAgain);
    held.frames.runAborted();
    return { ...held, typings };
  };

  test("that is a skill is typed again as soon as the host gives it back, and is asked for again only once the host has it", async () => {
    const taken = Promise.withResolvers<void>();
    const { frames, state, asked, withdrawn, became, typings } = skillWaiting(() => taken.promise);
    state.answer = "given-back";
    frames.handBackWithdrawn();
    expect(typings).toHaveLength(1);
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    expect(asked).toEqual(["m-1"]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);

    taken.resolve();
    await settled();
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual(["m-1", "m-1"]);
    expect(typings).toHaveLength(2);
    expect(became).toEqual([]);
  });

  test.each([
    { answer: "taken", what: "stays where a run of the host has taken it", ends: [] },
    { answer: "gone", what: "is released where the host no longer has it", ends: ["released"] },
  ] as const)("that is a skill $what", ({ answer, ends }) => {
    const { frames, state, asked, became, typings } = skillWaiting(async () => undefined);
    state.answer = answer;
    frames.handBackWithdrawn();
    expect(asked).toEqual(["m-1"]);
    expect(typings).toEqual([]);
    expect(became).toEqual([...ends]);
  });

  test("that is a skill is released where the host does not take it again", async () => {
    const { frames, state, asked, failures, became, typings } = skillWaiting(async () => {
      throw new Error("the host took no input");
    });
    state.answer = "given-back";
    frames.handBackWithdrawn();
    await settled();
    expect(failures).toEqual(["event-1: the host took no input"]);
    expect(became).toEqual([]);

    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual(["m-1"]);
    expect(typings).toHaveLength(1);
    expect(became).toEqual(["released"]);
  });

  test("that the host fails to answer for stays until the next heartbeat", () => {
    const { frames, state, failures, became } = waiting(true, false);
    state.refuseWithdraw = true;
    frames.handBackWithdrawn();
    expect(failures).toEqual(["event-1: the host did not answer"]);
    expect(became).toEqual([]);

    state.refuseWithdraw = false;
    frames.handBackWithdrawn();
    expect(became).toEqual(["released"]);
  });
});

describe("a session change", () => {
  test("releases what the session left was handed and has not written, and keeps the rest", async () => {
    const { frames, state, written } = harness();
    const leftCard = notingClaim();
    const leftTurn = notingClaim();
    const keptCard = notingClaim();
    frames.sendCard("s1", "card", "card", frameOf(1), leftCard.claim);
    frames.awaitTurn("m-2", turnOf(frameOf(2), leftTurn.claim));
    state.session = "s2";
    const kept = frameOf(3, "s2");
    frames.sendCard("s2", "card", "card", kept, keptCard.claim);

    frames.releaseOtherSessions("s2");

    expect(leftCard.became).toContain("released");
    expect(leftTurn.became).toEqual(["released"]);
    expect(keptCard.became).toEqual([]);
    await frames.written({ card: frameOf(1) });
    await frames.written({ card: kept });
    expect(written).toEqual([kept]);
    expect(keptCard.became).toEqual(["conversation"]);
  });
});

describe("a hand-back while turn admission is closed", () => {
  test("keeps a card that would start a turn for later and hands an inert one", () => {
    const { frames, state, handed } = harness();
    state.settled = false;
    frames.sendCard("s1", "turn card", "card", frameOf(1), notingClaim().claim);
    frames.sendCard("s1", "inert card", "inert", frameOf(2), notingClaim().claim);
    expect(handed.map(({ content }) => content)).toEqual(["turn card"]);
    frames.runAborted();
    state.settled = true;
    state.admits = false;
    frames.handBackWithdrawn();
    expect(handed.map(({ content }) => content)).toEqual(["turn card", "inert card"]);
    expect(frames.waiting()).toBe(2);
    state.admits = true;
    frames.handBackWithdrawn();
    expect(handed.map(({ content }) => content)).toEqual(["turn card", "inert card", "turn card"]);
  });

  test("releases a turn withdrawn before the close", () => {
    const { frames, state } = harness();
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(3), claim));
    frames.turnSubmitted("m-1");
    expect(frames.waiting()).toBe(1);
    frames.runAborted();
    state.admits = false;
    frames.handBackWithdrawn();
    expect(became).toEqual(["released"]);
    expect(frames.waiting()).toBe(0);
  });
});
