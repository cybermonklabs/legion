import { describe, expect, setSystemTime, test } from "bun:test";
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import type { RowReference } from "@legion/envoy-client/host/records";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { until } from "@legion/test-fixtures/wait";
import { decode } from "@toon-format/toon";
import { sessionMail } from "../test/confirmed-host";
import { rowProbe } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start, useNativeRows } from "../test/native-rows";
import { entryReceipt, type HandledOutcome } from "./host-records";
import { createMailHarness, type MailHarnessHost } from "./mail-harness";
import { ENVOY_MESSAGE } from "./missed-messages";
import {
  type CardDelivery,
  type HandedTurn,
  type TurnClaim,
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

const NOT_KNOWN: HandledOutcome = {
  kind: "stop-not-known",
  shown: false,
  answer: {
    kind: "dispatch-answer",
    resource: "message",
    id: "m-1",
    attempt: 1,
    target: "session:s1",
    mode: "steer",
    confirmedAt: 1,
  },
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

const REASON = "a Stop withdrew the message";
const CARD_TAG = "envoy-card:1";

const saveStop = async (): Promise<void> => undefined;

interface Handed {
  readonly content: unknown;
  readonly deliverAs: CardDelivery;
  readonly identity: HandledIdentity;
  readonly dispatchMessageId?: string;
  readonly tag?: string;
}

function notingClaim(saved: boolean | Promise<boolean> = true) {
  const became: string[] = [];
  const claim: TurnClaim = {
    settle: async (outcome) => {
      became.push(outcome.kind);
      return saved;
    },
    release: () => {
      became.push("released");
    },
    reopen: () => {
      became.push("reopened");
    },
  };
  return { claim, became };
}

const turnOf = (
  identity: HandledIdentity,
  claim: TurnClaim,
  via: HandedTurn["via"] = "typed",
  sessionID = "s1"
): HandedTurn => ({
  sessionID,
  identity,
  claim,
  via,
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
    answers: true as boolean | undefined,
    refuseHand: false,
    rejectHand: undefined as ((identity: HandledIdentity) => Promise<void> | undefined) | undefined,
    refuseWritten: false,
    refuseRecord: false,
    refuseTell: false,
    matched: undefined as string | undefined,
    takesCardsBack: false,
    refuseWithdraw: false,
    answer: "gone" as "given-back" | "taken" | "gone",
    lines: [] as readonly unknown[],
    admits: true,
    onHand: undefined as ((identity: HandledIdentity) => void) | undefined,
    refuseKeep: false,
  };
  const asked: string[] = [];
  const written: HandledIdentity[] = [];
  const notShown: { session: string; identity: HandledIdentity }[] = [];
  const handed: Handed[] = [];
  const told: (string | undefined)[] = [];
  const toldAsWithdrawn: boolean[] = [];
  const toldUnread: string[] = [];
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
  const kept: { session: string; eventId: string | undefined; text: string }[] = [];
  const frames = new UnwrittenFrames({
    sessionID: () => state.session,
    hostIsOn: (id) => id === (state.hostSession ?? state.session),
    settled: () => state.settled,
    ...(scheduleHandBack === undefined ? {} : { scheduleHandBack }),
    admitsTurns: () => state.admits,
    recordsAnswer: () => state.answers === true,
    handCard: (content, deliverAs, identity, dispatchMessageId, tag) => {
      if (state.refuseHand) throw new Error("the host refused the card");
      const rejected = state.rejectHand?.(identity);
      if (rejected !== undefined) return rejected;
      handed.push({
        content,
        deliverAs,
        identity,
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        ...(tag === undefined ? {} : { tag }),
      });
      state.onHand?.(identity);
    },
    cardNotShown: (session, identity) => notShown.push({ session, identity }),
    handNotice: ({ content }) => {
      if (state.refuseHand) throw new Error("the host refused the notice");
      notices.push(content);
    },
    cardOf: (message) => (message as { readonly card?: HandledIdentity }).card,
    matchTurn: () => state.matched,
    written: async (identity) => {
      if (state.refuseWritten) throw new Error("the journal refused the written card");
      written.push(identity);
      return SHOWN;
    },
    tellStopped: async ({ identity }, asWithdrawn) => {
      if (state.refuseTell) throw new Error("Dispatch did not answer");
      told.push(identity.eventId);
      toldAsWithdrawn.push(asWithdrawn);
      return NOT_KNOWN;
    },
    tellUnreadStopped: async ({ delivery }) => {
      if (state.refuseTell) throw new Error("Dispatch did not answer");
      toldUnread.push(handledAttemptKey(delivery.id, delivery.attempt));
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
    tellStoppedFailed: (messageID, error) =>
      failures.push(`${messageID}: ${(error as Error).message}`),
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
    keepWholeCard: (session, identity, text) => {
      if (state.refuseKeep) return undefined;
      kept.push({ session, eventId: identity.eventId, text });
      return `/kept/${identity.eventId}.txt`;
    },
  });
  return {
    frames,
    state,
    asked,
    written,
    notShown,
    handed,
    told,
    toldAsWithdrawn,
    toldUnread,
    notices,
    withdrawn,
    queued,
    failures,
    noticeFailures,
    noticeRecords,
    recordFailures,
    kept,
  };
}

describe("a message that is taken back by its tag", () => {
  test("a card that still waits in the plugin comes back without the program", () => {
    const { frames, state, handed, queued } = harness();
    state.settled = false;
    frames.sendCard("s1", "words", "inert", frameOf(1), notingClaim().claim, undefined, false, {
      tag: "t-1",
    });
    queued.add("t-1");
    expect(frames.takeBackTagged("t-1", false)).toBe("taken");
    expect(handed).toEqual([]);
    expect([...queued]).toEqual(["t-1"]);
  });

  test("a card in the program's queue comes back only if the program gives it back", () => {
    const { frames, handed, queued } = harness();
    for (const [n, tag] of ["queued", "taken"].entries()) {
      const { claim } = notingClaim();
      frames.sendCard("s1", "words", "card", frameOf(n), claim, undefined, false, { tag });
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
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, false, { tag: "t-1" });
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
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, false, { tag: "t-1" });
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
    frames.sendCard("s1", "words", "card", frameOf(1), claim, undefined, false, {
      tag: "t-1",
    });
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

  test("answered as submitting no message ends with what became of it", async () => {
    const { frames } = harness();
    const { claim, became } = notingClaim();
    const ended: HandledOutcome = { kind: "passed-over", shown: false, reason: "a command" };
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));

    await frames.turnEnded("m-1", ended);
    await frames.turnEnded("m-1", ended);
    await frames.turnEnded("m-unknown", ended);

    expect(became).toEqual(["passed-over"]);
  });

  test("sent as text is done with at the run's end, found or not; a typed one waits on", async () => {
    const { frames, written } = harness();
    const text = notingClaim();
    const typed = notingClaim();
    const elsewhere = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(1), text.claim, "text"));
    frames.awaitTurn("m-2", turnOf(frameOf(2), typed.claim));
    frames.awaitTurn("m-3", turnOf(frameOf(3, "s0"), elsewhere.claim, "text", "s0"));

    await frames.textTurnsEnded();

    expect(written).toEqual([]);
    expect(text.became).toEqual(["passed-over"]);
    expect(typed.became).toEqual([]);
    expect(elsewhere.became).toEqual([]);
  });

  test("an interrupt withdrew is released, not handed again, once it was in the host's queue, unless sent as text", async () => {
    const { frames, withdrawn, handed } = harness();
    const typed = notingClaim();
    const text = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(1), typed.claim));
    frames.awaitTurn("m-2", turnOf(frameOf(2), text.claim, "text"));
    frames.runAborted();
    await frames.textTurnsEnded();
    expect(text.became).toEqual(["passed-over"]);

    frames.handBackWithdrawn();
    expect(withdrawn).toEqual([]);
    expect(typed.became).toEqual([]);

    frames.turnSubmitted("m-1");
    frames.handBackWithdrawn();
    expect(withdrawn).toEqual([]);
    frames.handBackWithdrawn();

    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(typed.became).toEqual(["released"]);
    expect(handed).toEqual([]);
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

  test("that is a skill and that a Stop has saved is told of the Stop, and is not typed again", async () => {
    const { frames, state, asked, told, became, typings } = skillWaiting(async () => undefined);
    state.answer = "given-back";
    await frames.turnStopped("m-1", saveStop);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(asked).toEqual([]);
    expect(typings).toEqual([]);
    expect(became).toEqual(["stop-not-known"]);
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

describe("a person's turn withdrawn by Stop", () => {
  test("an accepted turn never handed to the host ends as withdrawn without awaiting a turn", async () => {
    const { frames, state, withdrawn } = harness();
    const { claim, became } = notingClaim();
    expect(await frames.withdrawUnhanded("m-1", turnOf(frameOf(1), claim), REASON, saveStop)).toBe(
      true
    );

    expect(frames.taggedTurns("s1").size).toBe(0);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["withdrawn"]);
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1" });
    frames.handBackWithdrawn();
    frames.releaseOtherSessions("s2");
    expect(became).toEqual(["withdrawn"]);
  });

  test("a possible-repeat turn is stopped as not known even before its new copy reaches Pi", async () => {
    const { frames, told, toldAsWithdrawn, withdrawn } = harness();
    const { claim, became } = notingClaim();
    expect(
      await frames.withdrawUnhanded(
        "m-1",
        { ...turnOf(frameOf(1), claim), mayBeRepeat: true },
        REASON,
        saveStop
      )
    ).toBe(false);
    expect(told).toEqual(["event-1"]);
    expect(toldAsWithdrawn).toEqual([false]);
    expect(withdrawn).toEqual([
      ["s1", "m-1"],
      ["s1", "m-1"],
    ]);
    expect(became).toEqual(["stop-not-known"]);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(became).toEqual(["stop-not-known"]);
  });

  test("a possible-repeat Stop retries its unknown-outcome notice instead of reporting a withdrawal", async () => {
    const { frames, state, failures, toldAsWithdrawn } = harness();
    const { claim, became } = notingClaim();
    state.refuseTell = true;
    expect(
      await frames.withdrawUnhanded(
        "m-1",
        { ...turnOf(frameOf(1), claim), mayBeRepeat: true },
        REASON,
        saveStop
      )
    ).toBe(false);
    expect(failures).toEqual(["m-1: Dispatch did not answer"]);
    expect(became).toEqual([]);
    state.refuseTell = false;
    frames.runAborted();
    frames.handBackWithdrawn();
    await settled();
    expect(toldAsWithdrawn).toEqual([false]);
    expect(became).toEqual(["stop-not-known"]);
  });

  for (const ownTimer of [false, true]) {
    test(`a Stop's notice that Dispatch did not take is sent again, ${ownTimer ? "on the hand-back's own timer" : "at the caller's hand-back"}`, async () => {
      let handBack: (() => void) | undefined;
      const { frames, state, told, failures } = harness(
        ownTimer
          ? (run) => {
              handBack = run;
              return () => {
                handBack = undefined;
              };
            }
          : undefined
      );
      frames.awaitTurn("m-1", { ...turnOf(frameOf(1), notingClaim().claim), mayBeRepeat: true });
      frames.turnSubmitted("m-1");
      state.refuseTell = true;
      await frames.turnWithdrawn("m-1", REASON, saveStop);
      expect(failures).toEqual(["m-1: Dispatch did not answer"]);
      expect(told).toEqual([]);

      state.refuseTell = false;
      for (let beat = 0; beat < 5; beat += 1) {
        if (ownTimer) handBack?.();
        else frames.handBackWithdrawn();
        await settled();
      }
      expect(told).toEqual(["event-1"]);
      expect(handBack).toBeUndefined();
    });
  }

  test("a withdrawal the records do not hold is not confirmed", async () => {
    const { frames } = harness();
    const unsaved = notingClaim(false);
    frames.awaitTurn("m-1", turnOf(frameOf(1), unsaved.claim));

    expect(await frames.turnWithdrawn("m-1", REASON, saveStop)).toBe(false);
    expect(await frames.turnWithdrawn("m-unknown", REASON, saveStop)).toBe(false);
  });

  test("a withdrawal that is not saved in time is told, again when Dispatch did not answer, and ends as not known", async () => {
    const { frames, state, failures, told, toldAsWithdrawn } = harness();
    const saving = Promise.withResolvers<boolean>();
    const { claim, became } = notingClaim(saving.promise);
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));
    state.refuseTell = true;
    expect(await frames.turnWithdrawn("m-1", REASON, saveStop)).toBe(false);
    await settled();
    expect(failures).toEqual(["m-1: Dispatch did not answer"]);
    expect(became).toEqual(["withdrawn", "reopened"]);

    state.refuseTell = false;
    void frames.turnStopped("m-1", saveStop);
    frames.runAborted();
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(toldAsWithdrawn).toEqual([true]);
    expect(became).toEqual(["withdrawn", "reopened", "stop-not-known"]);
    saving.resolve(true);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
  });

  test("a turn removed before a throwing abort releases once and is not withdrawn", async () => {
    const { frames, withdrawn } = harness();
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));
    frames.releaseTurn("m-1");
    frames.releaseTurn("m-1");
    expect(await frames.turnWithdrawn("m-1", REASON, saveStop)).toBe(false);
    frames.turnSubmitted("m-1");
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(frames.taggedTurns("s1").size).toBe(0);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["released"]);
  });

  test("a later submit, write or completion of a withdrawn turn changes nothing", async () => {
    const { frames, state } = harness();
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));

    expect(await frames.turnWithdrawn("m-1", REASON, saveStop)).toBe(true);
    frames.turnSubmitted("m-1");
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1", content: "late host completion" });
    await frames.turnEnded("m-1", SHOWN);
    await frames.turnWithdrawn("m-1", REASON, saveStop);
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    frames.releaseOtherSessions("s2");

    expect(frames.taggedTurns("s1").size).toBe(0);
    expect(became).toEqual(["withdrawn"]);
  });

  test("the typed turns still waiting for a session are listed, answered or not, and only that session's", async () => {
    const { frames } = harness();
    for (const [n, sessionID, via] of [
      [1, "s1", "typed"],
      [2, "s2", "typed"],
      [3, "s1", "text"],
      [4, "s1", "typed"],
      [5, "s1", "typed"],
      [6, "s1", "typed"],
    ] as const) {
      frames.awaitTurn(
        `m-${n}`,
        turnOf(frameOf(n, sessionID), notingClaim().claim, via, sessionID)
      );
    }
    frames.turnSubmitted("m-1");
    frames.turnSubmitted("m-2");
    frames.turnSubmitted("m-5");
    await frames.turnEnded("m-5", SHOWN);
    await frames.turnWithdrawn("m-6", REASON, saveStop);
    const card = frameOf(7);
    frames.sendCard(
      "s1",
      "card",
      "card",
      card,
      notingClaim().claim,
      delivering("m-7", { resource: "message" })
    );

    expect([...frames.taggedTurns("s1").keys()]).toEqual(["m-1", "m-4"]);
    expect([...frames.taggedTurns("s2").keys()]).toEqual(["m-2"]);
    expect(frames.taggedTurns("unknown").size).toBe(0);
  });
});

describe("a person's turn a Stop found neither queued nor written", () => {
  const stopped = async (frames: UnwrittenFrames, claim: TurnClaim): Promise<void> => {
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));
    frames.turnSubmitted("m-1");
    await frames.turnStopped("m-1", saveStop);
    frames.runAborted();
  };

  test("is told as not known once the host is settled, and is never released", async () => {
    const { frames, state, told, withdrawn } = harness();
    const { claim, became } = notingClaim();
    await stopped(frames, claim);
    state.settled = false;
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual([]);

    state.settled = true;
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(withdrawn).toEqual([["s1", "m-1"]]);
    expect(became).toEqual(["stop-not-known"]);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
  });

  test("is neither told nor released while its Stop is being saved", async () => {
    const { frames, told } = harness();
    const { claim, became } = notingClaim();
    const saving = Promise.withResolvers<void>();
    frames.awaitTurn("m-1", turnOf(frameOf(1), claim));
    frames.turnSubmitted("m-1");
    const saved = frames.turnStopped("m-1", () => saving.promise);
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual([]);
    expect(became).toEqual([]);

    saving.resolve();
    await saved;
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(became).toEqual(["stop-not-known"]);
  });

  test("asks Dispatch again at the next settled moment when it did not answer", async () => {
    const { frames, state, failures } = harness();
    const { claim, became } = notingClaim();
    await stopped(frames, claim);
    state.refuseTell = true;
    frames.handBackWithdrawn();
    await settled();
    expect(failures).toEqual(["m-1: Dispatch did not answer"]);
    expect(became).toEqual([]);

    state.refuseTell = false;
    frames.handBackWithdrawn();
    await settled();
    expect(became).toEqual(["stop-not-known"]);
  });

  test("ends as shown when the host writes it before then", async () => {
    const { frames, state, told } = harness();
    const { claim, became } = notingClaim();
    await stopped(frames, claim);
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1" });
    frames.handBackWithdrawn();
    await settled();

    expect(became).toEqual(["conversation"]);
    expect(told).toEqual([]);
  });

  test("keeps an unknown Stop for retry when saving its answered outcome fails", async () => {
    const { frames, failures, told } = harness();
    const became: string[] = [];
    let saves = 0;
    const claim: TurnClaim = {
      ...notingClaim().claim,
      settle: async (outcome) => {
        saves++;
        if (saves === 1) throw new Error("the completion was not saved");
        became.push(outcome.kind);
        return true;
      },
    };
    await stopped(frames, claim);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(failures).toEqual(["m-1: the completion was not saved"]);
    expect(became).toEqual([]);
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(became).toEqual(["stop-not-known"]);
  });
});

describe("a card under a tag of the plugin's own at a Stop", () => {
  const waiting = (isPersons: boolean) => {
    const held = harness();
    held.state.takesCardsBack = true;
    const delivery = delivering("m-1", { resource: "message" });
    const { claim, became } = notingClaim();
    held.frames.sendCard("s1", "card", "card", frameOf(1), claim, delivery, isPersons);
    expect(held.handed.map(({ tag }) => tag)).toEqual([CARD_TAG]);
    return { ...held, became };
  };

  test("is left alone where it is an agent's", () => {
    const { frames, asked, told, became } = waiting(false);
    expect(frames.taggedTurns("s1").size).toBe(0);
    expect(frames.cardsStopped("s1", saveStop)).toEqual([]);
    expect(asked).toEqual([]);
    expect(told).toEqual([]);
    expect(became).toEqual([]);
  });

  test("is told as not known where it is a person's, and is not taken back", async () => {
    const { frames, asked, told, toldAsWithdrawn, became } = waiting(true);
    expect(frames.taggedTurns("s1").size).toBe(0);
    await Promise.all(frames.cardsStopped("s1", saveStop));
    expect(asked).toEqual([]);
    expect(told).toEqual(["event-1"]);
    expect(toldAsWithdrawn).toEqual([false]);
    expect(became).toEqual(["stop-not-known"]);
  });
});

describe("a person's card that waits at a Stop", () => {
  test("is told as not known once, is handed again and keeps the message's typed Retry", async () => {
    const { frames, handed, told, toldAsWithdrawn, withdrawn } = harness();
    const { claim, became } = notingClaim();
    const delivery = delivering("m-1", { resource: "message" });
    frames.sendCard("s1", "card", "card", frameOf(1), claim, delivery, true);
    frames.sendCard("s1", "mention", "card", frameOf(2), notingClaim().claim, delivery);

    await Promise.all(frames.cardsStopped("s1", saveStop));
    expect(told).toEqual(["event-1"]);
    expect(toldAsWithdrawn).toEqual([false]);
    expect(withdrawn).toEqual([]);
    expect(became).toEqual(["stop-not-known"]);

    frames.runAborted();
    frames.handBackWithdrawn();
    expect(handed.map(({ content }) => content)).toEqual(["card", "mention", "card", "mention"]);
    expect(frames.cardsStopped("s1", saveStop)).toEqual([]);
    await frames.written({ card: frameOf(1) });
    expect(told).toEqual(["event-1"]);
    expect(became).toEqual(["stop-not-known"]);
  });
});

describe("two copies of one attempt that a Stop took back", () => {
  const copies = () => {
    const first = notingClaim();
    const second = notingClaim();
    const turns = [first, second].map(({ claim }, index) => ({
      ...turnOf(frameOf(index + 1), claim),
      mayBeRepeat: true,
    }));
    return { turns, became: () => [first.became, second.became] };
  };

  test("share one report, which is tried again for both where Dispatch refused it", async () => {
    const { frames, state, told, failures } = harness();
    const { turns, became } = copies();
    state.refuseTell = true;
    for (const turn of turns) await frames.tellWithdrawn("m-1", turn);
    expect(failures).toEqual(["m-1: Dispatch did not answer", "m-1: Dispatch did not answer"]);
    expect(became()).toEqual([[], []]);

    state.refuseTell = false;
    frames.runAborted();
    frames.handBackWithdrawn();
    await settled();
    expect(told).toEqual(["event-1"]);
    expect(became()).toEqual([["stop-not-known"], ["stop-not-known"]]);
  });

  test("end on one report, where the second comes after Dispatch took it", async () => {
    const { frames, told } = harness();
    const { turns, became } = copies();
    for (const turn of turns) await frames.tellWithdrawn("m-1", turn);
    expect(told).toEqual(["event-1"]);
    expect(became()).toEqual([["stop-not-known"], ["stop-not-known"]]);
  });

  test("do not take the report of another attempt", async () => {
    const { frames, told } = harness();
    const { turns, became } = copies();
    for (const [index, turn] of turns.entries()) {
      const delivery = { ...turn.delivery, attempt: index + 1 };
      await frames.tellWithdrawn("m-1", { ...turn, delivery });
    }
    expect(told).toEqual(["event-1", "event-2"]);
    expect(became()).toEqual([["stop-not-known"], ["stop-not-known"]]);
  });
});

describe("a person's card under a Stop", () => {
  const TAG = handledAttemptKey("m-1", 2);

  const carding = (mayBeRepeat = false) => {
    const held = harness();
    const { claim, became } = notingClaim();
    const turn: HandedTurn = {
      ...turnOf(frameOf(2), claim, "card"),
      delivery: { ...delivering("m-1", { resource: "message" }), attempt: 2 },
      mayBeRepeat,
    };
    held.frames.sendCard("s1", "card", "aside", turn.identity, claim, turn.delivery, true, turn);
    return { ...held, became };
  };

  const twoMoments = async (frames: UnwrittenFrames): Promise<void> => {
    frames.runAborted();
    frames.handBackWithdrawn();
    frames.handBackWithdrawn();
    await settled();
  };

  const twoVersions = (mayBeRepeat = false) => {
    const held = harness();
    const became = [2, 3].map((event) => {
      const noting = notingClaim();
      const turn: HandedTurn = {
        ...turnOf(frameOf(event), noting.claim, "card"),
        delivery: { ...delivering("m-1", { resource: "message" }), attempt: 2 },
        mayBeRepeat: mayBeRepeat && event === 3,
      };
      const { identity, claim, delivery } = turn;
      held.frames.sendCard("s1", `card ${event}`, "aside", identity, claim, delivery, true, turn);
      return noting.became;
    });
    return { ...held, became };
  };

  test("and its corrected version are both saved as withdrawn, and neither is handed again", async () => {
    const { frames, handed, told, became } = twoVersions();

    expect(await frames.turnWithdrawn(TAG, REASON, saveStop)).toBe(true);
    await twoMoments(frames);

    expect(became).toEqual([["withdrawn"], ["withdrawn"]]);
    expect(handed).toHaveLength(2);
    expect(told).toEqual([]);
  });

  test("and its corrected version are told once as not known where one may be a repeat", async () => {
    const { frames, handed, told, toldAsWithdrawn, became } = twoVersions(true);

    expect(await frames.turnWithdrawn(TAG, REASON, saveStop)).toBe(false);
    await twoMoments(frames);

    expect(told).toHaveLength(1);
    expect(toldAsWithdrawn).toEqual([false]);
    expect(became).toEqual([["stop-not-known"], ["stop-not-known"]]);
    expect(handed).toHaveLength(2);
  });

  test("and its corrected version, both written and unread at a Stop, are told once", async () => {
    const { frames, toldUnread } = twoVersions();
    for (const event of [2, 3]) await frames.written({ card: frameOf(event) });

    frames.unreadStopped("s1");
    await settled();

    expect(toldUnread).toEqual([TAG]);
  });

  test("is handed and listed under its attempt, apart from a typed one and from a card of nobody", () => {
    const { frames, handed } = carding();
    const post = delivering("post-1", { resource: "comment", direct: true });
    frames.sendCard("s1", "card", "card", frameOf(3), notingClaim().claim, post);
    frames.awaitTurn("m-1", turnOf(frameOf(1), notingClaim().claim));

    expect(handed.map(({ tag }) => tag)).toEqual([TAG, undefined]);
    expect(
      [...frames.taggedTurns("s1")]
        .map(([tag, { delivery }]) => [tag, delivery.attempt] as const)
        .toSorted()
    ).toEqual([
      [TAG, 2],
      ["m-1", 1],
    ]);
  });

  test("that it took back is saved as withdrawn, never handed again, and leaves the typed attempt", async () => {
    const { frames, handed, told, withdrawn, became } = carding();
    const typed = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(1), typed.claim));

    expect(await frames.turnWithdrawn(TAG, REASON, saveStop)).toBe(true);
    await twoMoments(frames);

    expect(became).toEqual(["withdrawn"]);
    expect(handed).toHaveLength(1);
    expect(told).toEqual([]);
    expect(withdrawn).toEqual([]);
    expect(typed.became).toEqual([]);
  });

  test("that may be a repeat is told as not known and never handed again", async () => {
    const { frames, handed, told, toldAsWithdrawn, became } = carding(true);

    expect(await frames.turnWithdrawn(TAG, REASON, saveStop)).toBe(false);
    await twoMoments(frames);

    expect(told).toEqual(["event-2"]);
    expect(toldAsWithdrawn).toEqual([false]);
    expect(became).toEqual(["stop-not-known"]);
    expect(handed).toHaveLength(1);
  });

  test("that a run has is told as not known once its Stop is saved, and never handed again", async () => {
    const { frames, state, handed, told, withdrawn, became } = carding();
    const saving = Promise.withResolvers<void>();
    const saved = frames.turnStopped(TAG, () => saving.promise);
    await twoMoments(frames);
    expect(told).toEqual([]);

    saving.resolve();
    await saved;
    state.answers = false;
    state.refuseTell = true;
    await twoMoments(frames);
    expect(became).toEqual([]);

    state.refuseTell = false;
    await twoMoments(frames);
    await twoMoments(frames);
    expect(told).toEqual(["event-2"]);
    expect(became).toEqual(["stop-not-known"]);
    expect(handed).toHaveLength(1);
    expect(withdrawn).toEqual([]);
  });

  test("that a run has ends as shown when its line comes before that", async () => {
    const { frames, told, became } = carding();
    await frames.turnStopped(TAG, saveStop);
    await frames.written({ card: frameOf(2) });
    await twoMoments(frames);

    expect(became).toEqual(["conversation"]);
    expect(told).toEqual([]);
  });

  test("is asked for under its attempt, and stays with a run of the host that has it", () => {
    const { frames, state, asked, handed } = carding();
    Object.assign(state, { takesCardsBack: true, answer: "taken" });
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual([TAG]);
    expect(handed.map(({ tag }) => tag)).toEqual([TAG]);

    state.answer = "given-back";
    frames.handBackWithdrawn();
    expect(asked).toEqual([TAG, TAG]);
    expect(handed.map(({ tag }) => tag)).toEqual([TAG, TAG]);
  });

  test("and its corrected version are asked for together, and each is handed again once", () => {
    const { frames, state, asked, handed } = twoVersions();
    state.answer = "given-back";
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual([TAG]);
    expect(handed.map(({ content }) => content)).toEqual(["card 2", "card 3", "card 2", "card 3"]);
  });

  test("that has its line is settled, and its corrected version without one is handed again", () => {
    const { frames, state, handed, written } = twoVersions();
    state.lines = [{ card: frameOf(2) }];
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(written).toEqual([frameOf(2)]);
    expect(handed.map(({ content }) => content)).toEqual(["card 2", "card 3", "card 3"]);
  });

  test("whose abort failed waits as before and is handed again", async () => {
    const { frames, handed, became } = carding();
    frames.releaseTurn(TAG);
    await twoMoments(frames);

    expect(handed.map(({ tag }) => tag)).toEqual([TAG, TAG]);
    expect(became).toEqual([]);
  });
});

describe("a person's card in the conversation at a Stop", () => {
  const TAG = handledAttemptKey("m-1", 2);

  const standing = async (settled = true, scheduleHandBack?: Parameters<typeof harness>[0]) => {
    const held = harness(scheduleHandBack);
    const { claim } = notingClaim();
    const turn: HandedTurn = {
      ...turnOf(frameOf(2), claim, "card"),
      delivery: { ...delivering("m-1", { resource: "message" }), attempt: 2 },
    };
    held.frames.sendCard("s1", "card", "aside", turn.identity, claim, turn.delivery, true, turn);
    held.state.settled = settled;
    await held.frames.written({ card: turn.identity });
    held.state.settled = true;
    return held;
  };

  test("is told as not known, once, only by a Stop of its own session", async () => {
    const { frames, toldUnread } = await standing();
    frames.requestSent("s2");
    frames.unreadStopped("s2");
    expect(toldUnread).toEqual([]);
    frames.unreadStopped("s1");
    frames.unreadStopped("s1");
    expect(toldUnread).toEqual([TAG]);
  });

  test("is told nothing once a request has carried it", async () => {
    const { frames, toldUnread } = await standing();
    frames.requestSent("s1");
    frames.unreadStopped("s1");
    expect(toldUnread).toEqual([]);
  });

  test("is told nothing where a run wrote it", async () => {
    const { frames, toldUnread } = await standing(false);
    frames.unreadStopped("s1");
    expect(toldUnread).toEqual([]);
  });

  test("is told at a later heartbeat after a failure, and not once the session has changed", async () => {
    for (const next of ["s1", "s2"]) {
      let handBack: (() => void) | undefined;
      const { frames, state, toldUnread, failures } = await standing(true, (run) => {
        handBack = run;
        return () => {
          handBack = undefined;
        };
      });
      expect(handBack).toBeUndefined();
      state.refuseTell = true;
      frames.unreadStopped("s1");
      await settled();
      expect(failures).toEqual(["m-1: Dispatch did not answer"]);
      state.refuseTell = false;
      state.session = next;
      frames.releaseOtherSessions(next);
      state.session = "s1";
      handBack?.();
      await settled();
      expect(toldUnread).toEqual(next === "s1" ? [TAG] : []);
      expect(handBack).toBeUndefined();
    }
  });
});

describe("two attempts of one message under one Stop", () => {
  const attemptOf = (attempt: number, claim: TurnClaim): HandedTurn => {
    const turn = turnOf(frameOf(attempt), claim);
    return { ...turn, delivery: { ...turn.delivery, attempt } };
  };

  const tellingRefused = async (first: "withdrawn" | "unplaced") => {
    const held = harness();
    const { frames, state } = held;
    const unsaved = Promise.withResolvers<boolean>().promise;
    const attempts = [
      notingClaim(first === "withdrawn" ? unsaved : true),
      notingClaim(unsaved),
    ] as const;
    state.refuseTell = true;
    frames.awaitTurn("m-1", attemptOf(1, attempts[0].claim));
    frames.turnSubmitted("m-1");
    if (first === "unplaced") void frames.turnStopped("m-1", saveStop);
    await Promise.all([
      first === "withdrawn" ? frames.turnWithdrawn("m-1", REASON, saveStop) : undefined,
      frames.withdrawUnhanded("m-1", attemptOf(2, attempts[1].claim), REASON, saveStop),
    ]);
    frames.runAborted();
    frames.handBackWithdrawn();
    await settled();
    return { ...held, attempts };
  };

  test.each(["withdrawn", "unplaced"] as const)(
    "are both told once Dispatch answers, the first one %s",
    async (first) => {
      const { frames, state, told, attempts } = await tellingRefused(first);
      state.refuseTell = false;
      frames.handBackWithdrawn();
      frames.handBackWithdrawn();
      await settled();

      expect(told.toSorted()).toEqual(["event-1", "event-2"]);
      expect(attempts.map(({ became }) => became.at(-1))).toEqual([
        "stop-not-known",
        "stop-not-known",
      ]);
    }
  );

  test("keep their own ends when the host writes the first and the other was withdrawn", async () => {
    const { frames, state, told, written, attempts } = await tellingRefused("unplaced");
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1" });
    state.refuseTell = false;
    frames.handBackWithdrawn();
    await settled();

    expect(written).toEqual([frameOf(1)]);
    expect(told).toEqual(["event-2"]);
    expect(attempts.map(({ became }) => became.at(-1))).toEqual(["conversation", "stop-not-known"]);
  });

  test("leave its line to a Retry that Dispatch let the session take meanwhile", async () => {
    const { frames, state, told, written, attempts } = await tellingRefused("withdrawn");
    const taken = notingClaim();
    frames.awaitTurn("m-1", attemptOf(3, taken.claim));
    state.matched = "m-1";
    await frames.written({ role: "user", tag: "m-1" });
    state.refuseTell = false;
    frames.handBackWithdrawn();
    await settled();

    expect(written).toEqual([frameOf(3)]);
    expect(taken.became).toEqual(["conversation"]);
    expect(told.toSorted()).toEqual(["event-1", "event-2"]);
    expect(attempts.map(({ became }) => became.at(-1))).toEqual([
      "stop-not-known",
      "stop-not-known",
    ]);
  });

  test("are both released when the session changes before Dispatch answers", async () => {
    const { frames, state, attempts } = await tellingRefused("withdrawn");
    state.session = "s2";
    frames.releaseOtherSessions("s2");
    state.refuseTell = false;
    frames.handBackWithdrawn();
    await settled();

    expect(attempts.map(({ became }) => became.at(-1))).toEqual(["released", "released"]);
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

  test("returns a turn withdrawn before the close to the relay", () => {
    const { frames, state } = harness();
    const { claim, became } = notingClaim();
    frames.awaitTurn("m-1", turnOf(frameOf(3), claim, "text"));
    expect(frames.waiting()).toBe(1);
    frames.runAborted();
    state.admits = false;
    frames.handBackWithdrawn();
    expect(became).toEqual(["released"]);
    expect(frames.waiting()).toBe(0);
  });
});

describe("the room that Envoy cards take in a context", () => {
  const CARD_MAX = 65_536;
  const STUB_MAX = 2_048;
  const UNWRITTEN_MAX = 131_072;
  const RESET = { type: "reset_boundary" };

  const githubOf = (n: number): HandledIdentity => ({
    sessionId: "s1",
    source: "github",
    eventId: `gh-${n}`,
    dedupeKey: `github-${n}`,
  });

  const bytesOf = (content: unknown): number =>
    typeof content === "string"
      ? Buffer.byteLength(content)
      : (content as readonly { readonly type: string; readonly text?: string }[]).reduce(
          (sum, block) => sum + (block.type === "text" ? Buffer.byteLength(block.text ?? "") : 0),
          0
        );

  const eventCard = (n: number, bytes: number): string => {
    const lines = [
      `envoy:\n  from: github\n  id: gh-${n}\n  summary: "checks settled on pull request ${n}"\n  message:\n`,
    ];
    let size = Buffer.byteLength(lines[0] ?? "");
    for (let row = 0; size < bytes; row += 1) {
      const line = `    "job-${row} (linux, shard ${row})",${90_000_000_000 + row},success,15368\n`;
      lines.push(line);
      size += Buffer.byteLength(line);
    }
    return lines.join("");
  };

  const unwrittenBytes = (handed: readonly Handed[], writtenCount: number): number =>
    handed.slice(writtenCount).reduce((sum, { content }) => sum + bytesOf(content), 0);

  const sendEvents = (frames: UnwrittenFrames, count: number, bytes: number): void => {
    for (let n = 0; n < count; n += 1) {
      frames.sendCard("s1", eventCard(n, bytes), "aside", githubOf(n), notingClaim().claim);
    }
  };

  test("a card over 65,536 bytes is handed as a stub that keeps its head and names the file with the whole card", () => {
    const { frames, handed, kept } = harness();
    const whole = eventCard(1, 100_000);
    frames.sendCard("s1", whole, "aside", githubOf(1), notingClaim().claim);
    expect(handed).toHaveLength(1);
    const shown = handed[0]?.content as string;
    expect(Buffer.byteLength(shown)).toBeLessThanOrEqual(STUB_MAX);
    const { envoy } = decode(shown) as { envoy: { preview: string; note: string } };
    expect(whole.startsWith(envoy.preview)).toBe(true);
    expect(envoy.preview).toContain('summary: "checks settled on pull request 1"');
    expect(envoy.note).toContain(`of ${Buffer.byteLength(whole)} bytes`);
    expect(envoy.note).toContain("/kept/gh-1.txt");
    expect(kept).toEqual([{ session: "s1", eventId: "gh-1", text: whole }]);
  });

  test("people's oversized cards go whole and bypass the event queue", () => {
    const { frames, handed } = harness();
    sendEvents(frames, 70, CARD_MAX);
    const before = handed.length;
    const large = eventCard(1, 70_000);
    const identities = ["dispatch", "human", "slack", "whatsapp", "ghostwispr"];
    for (const [n, source] of identities.entries()) {
      frames.sendCard(
        "s1",
        large,
        "aside",
        { ...githubOf(100 + n), source },
        notingClaim().claim,
        undefined,
        false,
        { byPerson: source === "dispatch" }
      );
    }
    frames.sendCard("s1", large, "aside", githubOf(999), notingClaim().claim, undefined, true);
    expect(handed.slice(before).map(({ content }) => content === large)).toEqual(
      Array(identities.length + 1).fill(true)
    );
  });

  test("an oversized agent message still becomes a stub", () => {
    const { frames, handed } = harness();
    frames.sendCard(
      "s1",
      "m".repeat(CARD_MAX + 1),
      "aside",
      { ...githubOf(1), source: "agent" },
      notingClaim().claim
    );
    expect(bytesOf(handed[0]?.content)).toBeLessThanOrEqual(STUB_MAX);
  });

  test("a giant sender label cannot crowd the ID and topic out of a stub header", () => {
    const { frames, handed } = harness();
    const content = `envoy:\n  from: "${"a".repeat(CARD_MAX)}"\n  id: gh-1\n`;
    frames.sendCard("s1", content, "aside", githubOf(1), notingClaim().claim, undefined, false, {
      topic: "notifications.github.sample",
    });
    const stub = handed[0]?.content as string;
    expect(stub).toStartWith("envoy:\n  id: gh-1\n  topic: notifications.github.sample\n");
    expect(decode(stub)).toMatchObject({
      envoy: { id: "gh-1", topic: "notifications.github.sample" },
    });
    expect(Buffer.byteLength(stub)).toBeLessThanOrEqual(STUB_MAX);
  });

  test("a stub whose whole card could not be saved says so", () => {
    const { frames, state, handed, kept } = harness();
    state.refuseKeep = true;
    frames.sendCard("s1", eventCard(1, 100_000), "aside", githubOf(1), notingClaim().claim);
    expect(handed[0]?.content as string).toContain("could not be saved");
    expect(handed[0]?.content as string).toContain("id: gh-1");
    expect(kept).toEqual([]);
  });

  test("event cards past 65,536 unwritten bytes are handed as stubs, and past 131,072 bytes they wait in the plugin", () => {
    const { frames, handed } = harness();
    sendEvents(frames, 200, 30_000);
    const sizes = handed.map(({ content }) => bytesOf(content));
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    expect(sizes.slice(0, 2).every((size) => size >= 30_000)).toBe(true);
    expect(sizes.slice(2).every((size) => size <= STUB_MAX)).toBe(true);
    expect(handed.length).toBeGreaterThan(20);
    expect(handed.length).toBeLessThan(200);
    expect(frames.waiting()).toBe(200);
  });

  test("a waiting card is handed in order once the host writes the cards before it, and no card is lost", async () => {
    const { frames, handed, written } = harness();
    const claims = Array.from({ length: 200 }, () => notingClaim());
    for (const [n, { claim }] of claims.entries()) {
      frames.sendCard("s1", eventCard(n, 30_000), "aside", githubOf(n), claim);
    }
    let writtenCount = 0;
    while (writtenCount < handed.length) {
      await frames.written({ card: handed[writtenCount]?.identity });
      writtenCount += 1;
      expect(unwrittenBytes(handed, writtenCount)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    }
    expect(handed.map(({ identity }) => identity.eventId)).toEqual(
      Array.from({ length: 200 }, (_, n) => `gh-${n}`)
    );
    expect(written).toHaveLength(200);
    expect(claims.every(({ became }) => became.join() === "conversation")).toBe(true);
    expect(frames.waiting()).toBe(0);
  });

  test("a person's card and an agent's message are handed whole at once while event cards wait", () => {
    const { frames, handed } = harness();
    sendEvents(frames, 200, 30_000);
    const before = handed.length;
    const person = eventCard(1000, 10_000);
    frames.sendCard("s1", person, "aside", frameOf(1000), notingClaim().claim, undefined, true);
    const mail = eventCard(1001, 10_000);
    const agent: HandledIdentity = {
      sessionId: "s1",
      source: "agent",
      sessionMail: true,
      sender: "a peer",
      eventId: "mail-1",
    };
    frames.sendCard("s1", mail, "aside", agent, notingClaim().claim);
    expect(handed.slice(before).map(({ content }) => content)).toEqual([person, mail]);
  });

  test("a small event card sent after waiting ones waits behind them", () => {
    const { frames, handed } = harness();
    sendEvents(frames, 200, 30_000);
    const before = handed.length;
    frames.sendCard("s1", "small", "aside", githubOf(999), notingClaim().claim);
    expect(handed).toHaveLength(before);
  });

  test("a thousand 100 KB event cards sent while the host writes nothing leave at most 131,072 bytes of unwritten cards with the host", () => {
    const { frames, handed } = harness();
    const card = eventCard(0, 100_000);
    for (let n = 0; n < 1_000; n += 1) {
      frames.sendCard("s1", card, "aside", githubOf(n), notingClaim().claim);
    }
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    expect(handed.length).toBeGreaterThan(0);
    expect(frames.waiting()).toBe(1_000);
    expect(handed.every(({ content }) => bytesOf(content) <= CARD_MAX)).toBe(true);
  });

  test("hand-back gives back only returned tags, keeps their order and honors the queue budget", async () => {
    const { frames, state, handed, asked, queued } = harness();
    const claims = Array.from({ length: 80 }, () => notingClaim());
    state.takesCardsBack = true;
    state.answer = "taken";
    for (const [n, { claim }] of claims.entries()) {
      frames.sendCard("s1", eventCard(n, 30_000), "aside", githubOf(n), claim, undefined, false, {
        tag: `t-${n}`,
      });
    }
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    const before = handed.length;
    expect(before).toBeLessThan(claims.length);
    queued.add("t-0");
    queued.add("t-1");
    frames.runAborted();
    frames.handBackWithdrawn();
    expect(asked).toEqual(Array.from({ length: before }, (_, n) => `t-${n}`));
    const retried = handed.slice(before).map(({ tag }) => tag);
    expect(retried.slice(0, 2)).toEqual(["t-0", "t-1"]);
    expect(retried.slice(2)).toEqual(
      Array.from({ length: retried.length - 2 }, (_, n) => `t-${before + n}`)
    );
    expect(unwrittenBytes(handed, 2)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    await frames.written({ card: githubOf(0) });
    await frames.written({ card: githubOf(1) });
    expect(claims.slice(0, 2).map(({ became }) => became)).toEqual([
      ["conversation"],
      ["conversation"],
    ]);
  });

  test("a records outage holds deferred event cards until the store answers again", async () => {
    const { frames, state, handed } = harness();
    sendEvents(frames, 200, 30_000);
    const before = handed.length;
    state.answers = false;
    await frames.written({ card: handed[0]?.identity });
    state.answer = "taken";
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(before);
    state.answers = true;
    frames.handBackWithdrawn();
    expect(handed.length).toBeGreaterThan(before);
  });

  test("a written event from the old session cannot refill the new host's queue", async () => {
    const { frames, state, handed } = harness();
    sendEvents(frames, 200, 30_000);
    const before = handed.length;
    state.hostSession = "s2";
    await frames.written({ card: handed[0]?.identity });
    expect(handed).toHaveLength(before);
    state.session = "s2";
    frames.releaseOtherSessions("s2");
    frames.handBackWithdrawn();
    expect(frames.waiting()).toBe(0);
  });

  test("a Stop that withdraws a card cannot enqueue another card before the abort", () => {
    const { frames, state, handed, queued } = harness();
    const person = frameOf(1);
    frames.sendCard(
      "s1",
      "p".repeat(CARD_MAX),
      "card",
      person,
      notingClaim().claim,
      undefined,
      true,
      {
        tag: "person",
      }
    );
    queued.add("person");
    sendEvents(frames, 200, 30_000);
    const before = handed.length;
    expect(frames.takeBackTagged("person", true)).toBe("taken");
    expect(handed).toHaveLength(before);
    state.answer = "taken";
    frames.handBackWithdrawn();
    expect(handed.length).toBeGreaterThan(before);
  });

  test("a queue refill cannot hide a person's written but unread card from Stop", async () => {
    const { frames, state, toldUnread } = harness();
    const { claim } = notingClaim();
    const person = turnOf(frameOf(1), claim, "card");
    frames.sendCard(
      "s1",
      "p".repeat(CARD_MAX),
      "aside",
      person.identity,
      claim,
      person.delivery,
      true,
      person
    );
    sendEvents(frames, 200, 30_000);
    state.onHand = () => {
      state.settled = false;
    };
    await frames.written({ card: person.identity });
    expect(state.settled).toBe(false);
    frames.unreadStopped("s1");
    expect(toldUnread).toEqual([handledAttemptKey(person.delivery.id, person.delivery.attempt)]);
  });

  test("a host that writes reentrantly receives each waiting card only once", async () => {
    const { frames, state, handed } = harness();
    for (let n = 0; n < 68; n++) {
      frames.sendCard("s1", "a".repeat(CARD_MAX), "aside", githubOf(n), notingClaim().claim);
    }
    const before = handed.length;
    expect(before).toBeLessThan(68);
    state.onHand = (identity) => {
      void frames.written({ card: identity });
    };
    await frames.written({ card: handed[0]?.identity });
    expect(handed.map(({ identity }) => identity.eventId)).toEqual(
      Array.from({ length: 68 }, (_, n) => `gh-${n}`)
    );
  });

  test("an oversized replay notice is stubbed while preserving the saved notice", () => {
    const { frames, state, notices, noticeRecords } = harness();
    const original = "x".repeat(CARD_MAX + 1);
    state.settled = false;
    frames.sendNotice(original, "loss-at-1000");
    expect(noticeRecords[0]?.content).toBe(original);
    state.settled = true;
    frames.handNotices();
    expect(bytesOf(notices[0])).toBeLessThanOrEqual(STUB_MAX);
    expect(notices[0]).toContain("loss-at-1000");
  });

  test("a pending write can free its reservation on a busy heartbeat when the line exists", async () => {
    const { frames, state, handed, asked } = harness();
    state.settled = false;
    state.takesCardsBack = true;
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "a".repeat(CARD_MAX), "aside", githubOf(1000), claim, undefined, false, {
      tag: "saved",
    });
    sendEvents(frames, 70, CARD_MAX);
    const before = handed.length;
    state.lines = [{ card: githubOf(1000) }];
    frames.runAborted();
    frames.handBackWithdrawn();
    await settled();
    expect(became).toEqual(["conversation"]);
    expect(handed.length).toBeGreaterThan(before);
    expect(asked).toEqual([]);
  });

  test.each(["busy", "idle"] as const)(
    "a %s legacy host reconciles an untagged journal line before spending the freed bytes",
    async (host) => {
      const { frames, state, handed, asked, written } = harness();
      const occupying = { ...githubOf(0), source: "human" };
      const following = githubOf(1);
      const { claim, became } = notingClaim();
      frames.sendCard("s1", "p".repeat(UNWRITTEN_MAX), "aside", occupying, claim);
      frames.sendCard("s1", "waiting event", "aside", following, notingClaim().claim);
      state.settled = false;
      state.lines = [{ card: { ...occupying, source: "slack" } }];
      frames.runAborted();
      frames.handBackWithdrawn();
      expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-0"]);
      expect(became).toEqual([]);

      state.settled = host === "idle";
      state.lines = [{ card: occupying }];
      frames.handBackWithdrawn();
      await settled();
      expect(became).toEqual(["conversation"]);
      expect(written).toEqual([occupying]);
      expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-0", "gh-1"]);
      expect(asked).toEqual([]);
    }
  );

  test("a rejected asynchronous handoff is retried at its original position on a busy heartbeat", async () => {
    const { frames, state, handed, failures } = harness();
    const sending = Promise.withResolvers<void>();
    void sending.promise.catch(() => undefined);
    state.settled = false;
    state.rejectHand = (identity) => (identity.eventId === "gh-0" ? sending.promise : undefined);
    sendEvents(frames, 70, CARD_MAX);
    const before = handed.length;
    sending.reject(new Error("asynchronous send failed"));
    await settled();
    expect(failures).toEqual(["gh-0: asynchronous send failed"]);
    state.rejectHand = undefined;
    frames.handBackWithdrawn();
    expect(handed[before]?.identity.eventId).toBe("gh-0");
  });

  test("a refused handoff is logged and retried under the adopted claim", async () => {
    const { frames, state, handed, failures } = harness();
    const identity = githubOf(1);
    const original = notingClaim();
    const adopted = notingClaim();
    const sending = Promise.withResolvers<void>();
    state.rejectHand = () => sending.promise;

    frames.sendCard("s1", "event words", "aside", identity, original.claim, undefined, false, {
      tag: "original",
    });
    expect(frames.adopt(identity, adopted.claim, "replacement")).toBe("original");
    sending.reject(new Error("the host refused the adopted card"));
    await settled();
    expect(failures).toEqual(["gh-1: the host refused the adopted card"]);

    state.rejectHand = undefined;
    frames.handBackWithdrawn();
    expect(handed.map(({ identity: placed }) => placed.eventId)).toEqual(["gh-1"]);
    await frames.written({ card: identity });
    await frames.written({ card: identity });
    expect(adopted.became).toEqual(["conversation"]);
    expect(original.became).toEqual([]);
  });

  test("an asynchronous refusal cannot put a deferred event behind its successor in the transcript", async () => {
    const { frames, state, written, failures } = harness();
    const occupying = { ...githubOf(0), source: "human" };
    const first = githubOf(1);
    const second = githubOf(2);
    const person = { ...githubOf(3), source: "human" };
    const agent = {
      ...githubOf(4),
      source: "agent",
      sessionMail: true as const,
      sender: "ses_sender",
      wordsDigest: "agent-mail",
    };
    const sending = Promise.withResolvers<void>();
    state.settled = false;
    frames.sendCard("s1", "p".repeat(UNWRITTEN_MAX), "aside", occupying, notingClaim().claim);
    frames.sendCard("s1", "first event", "aside", first, notingClaim().claim);
    frames.sendCard("s1", "second event", "aside", second, notingClaim().claim);
    state.rejectHand = (identity) => (identity === first ? sending.promise : undefined);
    state.onHand = (identity) => void frames.written({ card: identity });

    await frames.written({ card: occupying });
    frames.sendCard("s1", "person's words", "aside", person, notingClaim().claim);
    frames.sendCard("s1", "agent mail", "aside", agent, notingClaim().claim);
    const beforeRefusal = written.map(({ eventId }) => eventId);
    sending.reject(new Error("the first attempt was refused"));
    await settled();
    expect(failures).toEqual(["gh-1: the first attempt was refused"]);
    state.rejectHand = undefined;
    frames.handBackWithdrawn();
    await settled();
    expect(written.map(({ eventId }) => eventId)).toEqual(["gh-0", "gh-3", "gh-4", "gh-1", "gh-2"]);
    expect(beforeRefusal).toEqual(["gh-0", "gh-3", "gh-4"]);
  });

  test.each(["send accepted", "line written"] as const)(
    "the next event can be handed when the pending send has its %s confirmation",
    async (confirmation) => {
      const { frames, state, handed, asked, failures } = harness();
      const first = githubOf(1);
      const sending = Promise.withResolvers<void>();
      state.takesCardsBack = true;
      state.rejectHand = (identity) => (identity === first ? sending.promise : undefined);
      state.onHand = (identity) => {
        if (identity.eventId === "gh-3") void frames.written({ card: identity });
      };
      frames.sendCard("s1", "first event", "aside", first, notingClaim().claim);
      frames.sendCard("s1", "second event", "aside", githubOf(2), notingClaim().claim);
      frames.sendCard("s1", "inert event", "inert", githubOf(3), notingClaim().claim);
      frames.runAborted();
      frames.handBackWithdrawn();
      expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-3"]);
      expect(asked).toEqual([]);

      if (confirmation === "send accepted") {
        sending.resolve();
        await settled();
      } else {
        await frames.written({ card: first });
      }
      expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-3", "gh-2"]);

      if (confirmation === "line written") {
        sending.reject(new Error("late refusal after the journal line"));
        await settled();
        expect(failures).toEqual(["gh-1: late refusal after the journal line"]);
        expect(frames.waiting()).toBe(1);
      }
    }
  );

  test("a pending event from a closed relay releases its claim and lets its replacement deliver", async () => {
    const { frames, state, written } = harness();
    const stale = githubOf(1);
    const fresh = githubOf(2);
    const oldClaim = notingClaim();
    const newClaim = notingClaim();
    const sending = Promise.withResolvers<void>();
    const attempted: string[] = [];
    let oldRelayOpen = true;
    state.rejectHand = (identity) => {
      attempted.push(identity.eventId ?? "");
      return identity === stale ? sending.promise : undefined;
    };
    state.onHand = (identity) => void frames.written({ card: identity });
    frames.sendCard("s1", "old event", "aside", stale, oldClaim.claim, undefined, false, {
      isCurrent: () => oldRelayOpen,
    });
    oldRelayOpen = false;
    frames.sendCard("s1", "fresh event", "aside", fresh, newClaim.claim, undefined, false, {
      isCurrent: () => true,
    });
    const atReplacement = attempted.slice();
    for (let beat = 0; beat < 12; beat++) frames.handBackWithdrawn();
    await settled();

    expect(attempted).toEqual(["gh-1", "gh-2"]);
    expect(atReplacement).toEqual(["gh-1", "gh-2"]);
    expect(written).toEqual([fresh]);
    expect(oldClaim.became).toEqual(["released"]);
    expect(newClaim.became).toEqual(["conversation"]);
    expect(frames.waiting()).toBe(0);
  });

  test.each(["accepted", "refused"] as const)(
    "a closed relay's pending event keeps its bytes charged until the retired send is %s",
    async (end) => {
      const { frames, state, handed, written } = harness();
      const stale = githubOf(1000);
      const oldClaim = notingClaim();
      const sending = Promise.withResolvers<void>();
      void sending.promise.catch(() => undefined);
      let oldRelayOpen = true;
      state.settled = false;
      state.rejectHand = (identity) => (identity === stale ? sending.promise : undefined);
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "aside",
        stale,
        oldClaim.claim,
        undefined,
        false,
        {
          isCurrent: () => oldRelayOpen,
        }
      );
      oldRelayOpen = false;
      sendEvents(frames, 100, 65_000);
      expect(oldClaim.became).toEqual(["released"]);
      expect(handed.length).toBeGreaterThan(0);
      expect(unwrittenBytes(handed, 0) + CARD_MAX).toBeLessThanOrEqual(UNWRITTEN_MAX);
      const before = handed.length;

      if (end === "accepted") sending.resolve();
      else sending.reject(new Error("the retired host refused the card"));
      await settled();
      frames.handBackWithdrawn();
      if (end === "accepted") {
        expect(handed).toHaveLength(before);
        await frames.written({ card: stale });
      }
      expect(handed.length).toBeGreaterThan(before);
      expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
      expect(written).toEqual([]);
      expect(oldClaim.became).toEqual(["released"]);
      frames.releaseOtherSessions("s2");
    }
  );

  test("a closed relay's accepted send on an untagged host keeps its bytes charged until its line is seen", async () => {
    const { frames, state, handed, written } = harness();
    const stale = githubOf(1000);
    const oldClaim = notingClaim();
    const sending = Promise.withResolvers<void>();
    let oldRelayOpen = true;
    state.rejectHand = (identity) => (identity === stale ? sending.promise : undefined);
    frames.sendCard("s1", "a".repeat(CARD_MAX), "aside", stale, oldClaim.claim, undefined, false, {
      isCurrent: () => oldRelayOpen,
    });
    oldRelayOpen = false;
    Object.assign(state, { takesCardsBack: true, answer: "taken" });
    sendEvents(frames, 100, 65_000);
    const before = handed.length;
    expect(unwrittenBytes(handed, 0) + CARD_MAX).toBeLessThanOrEqual(UNWRITTEN_MAX);

    sending.resolve();
    await settled();
    for (let beat = 0; beat < 3; beat++) frames.handBackWithdrawn();
    await settled();
    expect(handed).toHaveLength(before);

    state.lines = [{ card: stale }];
    frames.handBackWithdrawn();
    expect(handed.length).toBeGreaterThan(before);
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    expect(written).toEqual([]);
    expect(oldClaim.became).toEqual(["released"]);
    frames.releaseOtherSessions("s2");
  });

  test.each([false, true])(
    "a closed relay's lone send accepted on a host that tags cards %p keeps its bytes through idle heartbeats",
    async (takesCardsBack) => {
      const { frames, state, handed } = harness();
      const stale = githubOf(1000);
      const oldClaim = notingClaim();
      const sending = Promise.withResolvers<void>();
      let oldRelayOpen = true;
      Object.assign(state, { takesCardsBack, answer: "taken" });
      state.rejectHand = (identity) => (identity === stale ? sending.promise : undefined);
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "aside",
        stale,
        oldClaim.claim,
        undefined,
        false,
        {
          isCurrent: () => oldRelayOpen,
        }
      );
      oldRelayOpen = false;
      frames.handBackWithdrawn();
      expect(oldClaim.became).toEqual(["released"]);
      sending.resolve();
      await settled();
      for (let beat = 0; beat < 3; beat++) frames.handBackWithdrawn();
      sendEvents(frames, 100, 65_000);
      expect(handed.length).toBeGreaterThan(0);
      expect(unwrittenBytes(handed, 0) + CARD_MAX).toBeLessThanOrEqual(UNWRITTEN_MAX);
      frames.releaseOtherSessions("s2");
    }
  );

  test("a context clear frees the room of retired sends an untagged host accepted and dropped", async () => {
    const { frames, state, handed } = harness();
    const sending = Promise.withResolvers<void>();
    const claims = Array.from({ length: 33 }, () => notingClaim());
    state.rejectHand = (identity) => (identity.eventId === "gh-1" ? undefined : sending.promise);
    for (const [n, { claim }] of claims.entries()) {
      let relayOpen = true;
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "aside",
        githubOf(1000 + n),
        claim,
        undefined,
        false,
        {
          isCurrent: () => relayOpen,
        }
      );
      relayOpen = false;
      frames.handBackWithdrawn();
    }
    sending.resolve();
    await settled();
    for (let beat = 0; beat < 3; beat++) {
      frames.handBackWithdrawn();
      frames.requestSent("s1");
    }
    frames.sendCard("s1", "b".repeat(CARD_MAX), "aside", githubOf(1), notingClaim().claim);
    frames.handBackWithdrawn();
    expect(handed).toEqual([]);

    state.lines = [RESET];
    frames.contextCleared("s1");
    expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-1"]);
    expect(claims.every(({ became }) => became.join() === "released")).toBe(true);
    expect(frames.waiting()).toBe(1);
  });

  test("a context clear gives a current card the host accepted and dropped back to be handed again", () => {
    const { frames, state, handed, asked } = harness();
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "event words", "aside", githubOf(1), claim);
    expect(handed).toHaveLength(1);

    state.lines = [RESET];
    frames.contextCleared("s2");
    expect(handed).toHaveLength(1);
    frames.contextCleared("s1");
    expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-1", "gh-1"]);
    expect(became).toEqual([]);
    expect(asked).toEqual([]);
    expect(frames.waiting()).toBe(1);
  });

  test.each([
    ["the host tags cards", { takesCardsBack: true }, {}, "after", githubOf(1)],
    ["the clear was written before the card was handed", {}, {}, "before", githubOf(1)],
    [
      "the session admits no turn",
      {},
      { admits: false },
      "after",
      { sessionId: "s1", source: "agent", eventId: "mail-1", sender: "ses_peer" },
    ],
    ["the journal has no reset entry", {}, {}, "never", githubOf(1)],
  ] as const)(
    "a context clear gives back no accepted card when %s",
    (_what, host, later, reset, card) => {
      const { frames, state, handed, asked } = harness();
      Object.assign(state, host);
      const { claim, became } = notingClaim();
      if (reset === "before") state.lines = [RESET];
      frames.sendCard("s1", "event words", "aside", card, claim);
      expect(handed).toHaveLength(1);
      Object.assign(state, later);

      if (reset === "after") state.lines = [RESET];
      frames.contextCleared("s1");
      expect(handed).toHaveLength(1);
      expect(became).toEqual([]);
      expect(asked).toEqual([]);
      expect(frames.waiting()).toBe(1);
    }
  );

  test.each([
    ["before", 2],
    ["after", 1],
  ] as const)(
    "a context clear places a card handed in its reset entry's millisecond by the journal: one handed %s the entry is handed %d times",
    (when, handoffs) => {
      const { frames, state, handed } = harness();
      const { claim, became } = notingClaim();
      const resetAt = Date.now();
      const reset = { ...RESET, timestamp: new Date(resetAt).toISOString() };
      setSystemTime(resetAt);
      try {
        if (when === "after") state.lines = [reset];
        frames.sendCard("s1", "event words", "aside", githubOf(1), claim);
        if (when === "before") state.lines = [reset];
        frames.contextCleared("s1");
      } finally {
        setSystemTime();
      }
      expect(handed).toHaveLength(handoffs);
      expect(became).toEqual([]);
      expect(frames.waiting()).toBe(1);
    }
  );

  const JOURNAL = Array.from({ length: 13 }, (_, n) => ({ type: "message", id: `row-${n}` }));
  const ROLLED_BACK = [...JOURNAL.slice(0, 5), { ...RESET, id: "reset-after-rollback" }];

  test.each([
    ["before a journal rollback that the clear's reset entry follows", JOURNAL, 2],
    ["after the clear's reset entry that follows a rollback", ROLLED_BACK, 1],
  ] as const)(
    "a context clear places a card handed %s by the entry itself",
    (_what, lines, handoffs) => {
      const { frames, state, handed } = harness();
      const { claim, became } = notingClaim();
      state.lines = lines;
      frames.sendCard("s1", "event words", "aside", githubOf(1), claim);
      state.lines = ROLLED_BACK;
      frames.contextCleared("s1");

      expect(handed).toHaveLength(handoffs);
      expect(became).toEqual([]);
      expect(frames.waiting()).toBe(1);
    }
  );

  test("a context clear frees the room of retired sends accepted before a journal rollback", async () => {
    const { frames, state, handed } = harness();
    const sending = Promise.withResolvers<void>();
    const claims = Array.from({ length: 33 }, () => notingClaim());
    state.lines = JOURNAL;
    state.rejectHand = (identity) => (identity.eventId === "gh-1" ? undefined : sending.promise);
    for (const [n, { claim }] of claims.entries()) {
      let relayOpen = true;
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "aside",
        githubOf(1000 + n),
        claim,
        undefined,
        false,
        {
          isCurrent: () => relayOpen,
        }
      );
      relayOpen = false;
      frames.handBackWithdrawn();
    }
    sending.resolve();
    await settled();
    state.lines = ROLLED_BACK;
    frames.contextCleared("s1");
    frames.sendCard("s1", "b".repeat(CARD_MAX), "aside", githubOf(1), notingClaim().claim);

    expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-1"]);
    expect(bytesOf(handed[0]?.content)).toBe(CARD_MAX);
    expect(claims.every(({ became }) => became.join() === "released")).toBe(true);
  });

  test("a context clear frees the room of retired sends the untagged host accepts only after it", async () => {
    const { frames, state, handed } = harness();
    const sending = Promise.withResolvers<void>();
    const claims = Array.from({ length: 33 }, () => notingClaim());
    state.rejectHand = (identity) => (identity.eventId === "gh-1" ? undefined : sending.promise);
    for (const [n, { claim }] of claims.entries()) {
      let relayOpen = true;
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "aside",
        githubOf(1000 + n),
        claim,
        undefined,
        false,
        {
          isCurrent: () => relayOpen,
        }
      );
      relayOpen = false;
      frames.handBackWithdrawn();
    }
    state.lines = [RESET];
    frames.contextCleared("s1");
    sending.resolve();
    await settled();
    const fresh = notingClaim();
    state.onHand = (identity) => {
      state.lines = [...state.lines, { card: identity }];
    };
    frames.sendCard("s1", "b".repeat(CARD_MAX), "aside", githubOf(1), fresh.claim);
    for (let beat = 0; beat < 40; beat++) {
      frames.requestSent("s1");
      frames.handBackWithdrawn();
    }
    await settled();

    expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-1"]);
    expect(bytesOf(handed[0]?.content)).toBe(CARD_MAX);
    expect(claims.every(({ became }) => became.join() === "released")).toBe(true);
    expect(fresh.became).toEqual(["conversation"]);
    expect(frames.waiting()).toBe(0);
  });

  test.each([
    ["the untagged host accepts only after it", false],
    ["the untagged host accepted before it", true],
  ] as const)(
    "a context clear frees the inert room of retired sends %s before the next request",
    async (_what, acceptedFirst) => {
      const { frames, state, handed } = harness();
      const sending = Promise.withResolvers<void>();
      const fresh = githubOf(1);
      state.rejectHand = (identity) => (identity === fresh ? undefined : sending.promise);
      const claims = Array.from({ length: 33 }, () => notingClaim());
      for (const [n, { claim }] of claims.entries()) {
        let relayOpen = true;
        frames.sendCard(
          "s1",
          "a".repeat(CARD_MAX),
          "inert",
          githubOf(1000 + n),
          claim,
          undefined,
          false,
          { isCurrent: () => relayOpen }
        );
        relayOpen = false;
        frames.handBackWithdrawn();
      }
      if (acceptedFirst) {
        sending.resolve();
        await settled();
      }
      state.lines = [RESET];
      frames.contextCleared("s1");
      sending.resolve();
      await settled();
      frames.sendCard("s1", "b".repeat(CARD_MAX), "inert", fresh, notingClaim().claim);

      expect(handed.map(({ identity }) => identity)).toEqual([fresh]);
      expect(bytesOf(handed[0]?.content)).toBe(CARD_MAX);
      expect(claims.every(({ became }) => became.join() === "released")).toBe(true);
      expect(frames.waitingForRequest()).toEqual([]);
    }
  );

  test("a context clear keeps the inert room of retired sends whose lines the journal holds", async () => {
    const { frames, state, handed } = harness();
    const fresh = githubOf(1);
    const retired = Array.from({ length: 33 }, (_, n) => githubOf(1000 + n));
    state.rejectHand = (identity) => (identity === fresh ? undefined : Promise.resolve());
    for (const identity of retired) {
      let relayOpen = true;
      frames.sendCard(
        "s1",
        "a".repeat(CARD_MAX),
        "inert",
        identity,
        notingClaim().claim,
        undefined,
        false,
        { isCurrent: () => relayOpen }
      );
      relayOpen = false;
      frames.handBackWithdrawn();
    }
    await settled();
    state.lines = [...retired.map((card) => ({ card })), RESET];
    frames.contextCleared("s1");
    frames.sendCard("s1", "b".repeat(CARD_MAX), "inert", fresh, notingClaim().claim);

    expect(handed.map(({ identity }) => identity)).toEqual([]);
    expect(frames.waitingForRequest().map(({ identity }) => identity)).toEqual([fresh]);
  });

  test.each([
    ["has no line, is handed again", "after", false, ["gh-1"], [], 1],
    ["has its line, ends as written", "after", true, [], ["conversation"], 0],
    ["was handed after the reset entry, stays with the host", "before", false, [], [], 1],
  ] as const)(
    "a current card whose send the untagged host accepts only after a context clear %s",
    async (_what, reset, hasLine, handedAgain, ends, waiting) => {
      const { frames, state, handed } = harness();
      const card = githubOf(1);
      const { claim, became } = notingClaim();
      const sending = Promise.withResolvers<void>();
      let sends = 0;
      state.rejectHand = () => (sends++ === 0 ? sending.promise : undefined);
      if (reset === "before") state.lines = [RESET];
      frames.sendCard("s1", "event words", "aside", card, claim);
      state.lines = [RESET];
      frames.contextCleared("s1");
      if (hasLine) state.lines = [RESET, { card }];
      sending.resolve();
      await settled();

      expect(handed.map(({ identity }) => identity.eventId)).toEqual([...handedAgain]);
      expect(became).toEqual([...ends]);
      expect(frames.waiting()).toBe(waiting);
    }
  );

  test("a card whose send the untagged host takes into its new queue only after a context clear comes twice, settles once, and is not lost", async () => {
    const { frames, state } = harness();
    const card = githubOf(1);
    const { claim, became } = notingClaim();
    const sending = Promise.withResolvers<void>();
    const hostQueue: HandledIdentity[] = [];
    let sends = 0;
    state.rejectHand = () => (sends++ === 0 ? sending.promise : undefined);
    state.onHand = (identity) => hostQueue.push(identity);
    frames.sendCard("s1", "event words", "aside", card, claim);
    state.lines = [RESET];
    frames.contextCleared("s1");
    state.settled = false;
    hostQueue.push(card);
    sending.resolve();
    await settled();

    expect(hostQueue).toEqual([card, card]);
    expect(became).toEqual([]);
    for (const queued of hostQueue) {
      state.lines = [...state.lines, { card: queued }];
      await frames.written({ card: queued });
    }
    expect(became).toEqual(["conversation"]);
    expect(frames.waiting()).toBe(0);
  });

  test("an inert card whose send the untagged host takes into its new queue only after a context clear comes twice, and the inert total counts one card fewer until the next request", async () => {
    const { frames, state, handed } = harness();
    const card = githubOf(1);
    const fresh = githubOf(2);
    const sending = Promise.withResolvers<void>();
    const hostQueue: HandledIdentity[] = [];
    let sends = 0;
    state.rejectHand = () => (sends++ === 0 ? sending.promise : undefined);
    state.onHand = (identity) => hostQueue.push(identity);
    frames.sendCard("s1", "a".repeat(CARD_MAX), "inert", card, notingClaim().claim);
    state.lines = [RESET];
    frames.contextCleared("s1");
    hostQueue.push(card);
    sending.resolve();
    await settled();
    frames.sendCard("s1", "b".repeat(CARD_MAX), "inert", fresh, notingClaim().claim);

    expect(hostQueue).toEqual([card, card, fresh]);
    expect(bytesOf(handed[0]?.content)).toBe(CARD_MAX);
    expect(bytesOf(handed[1]?.content)).toBeLessThanOrEqual(STUB_MAX);
    expect(frames.waitingForRequest()).toEqual([]);
  });

  test("a card a context clear gives back while admission is closed keeps its place before a later card", async () => {
    const { frames, state, handed } = harness();
    const first = githubOf(1);
    const second = githubOf(2);
    const firstClaim = notingClaim();
    const sending = Promise.withResolvers<void>();
    let sends = 0;
    state.rejectHand = (identity) =>
      identity === first && sends++ === 0 ? sending.promise : undefined;
    frames.sendCard("s1", "a".repeat(CARD_MAX), "aside", first, firstClaim.claim);
    frames.sendCard("s1", "b".repeat(CARD_MAX), "aside", second, notingClaim().claim);
    state.admits = false;
    state.lines = [RESET];
    frames.contextCleared("s1");
    sending.resolve();
    await settled();
    expect(handed).toEqual([]);

    state.admits = true;
    frames.handBackWithdrawn();

    expect(handed.map(({ identity }) => identity.eventId)).toEqual(["gh-1", "gh-2"]);
    expect(bytesOf(handed[0]?.content)).toBe(CARD_MAX);
    expect(firstClaim.became).toEqual([]);
  });

  test.each(["aside", "inert"] as const)(
    "an unresolved %s send stops holding up its queue after two heartbeats and keeps its byte charge",
    async (deliverAs) => {
      const { frames, state, handed, asked } = harness();
      const first = githubOf(1);
      const second = githubOf(2);
      const firstClaim = notingClaim();
      const sending = Promise.withResolvers<void>();
      state.settled = deliverAs === "inert";
      state.rejectHand = (identity) => (identity === first ? sending.promise : undefined);
      frames.sendCard("s1", "x".repeat(CARD_MAX), deliverAs, first, firstClaim.claim);
      frames.sendCard("s1", "y".repeat(CARD_MAX), deliverAs, second, notingClaim().claim);

      frames.handBackWithdrawn();
      expect(handed).toEqual([]);
      frames.handBackWithdrawn();
      expect(handed.map(({ identity }) => identity)).toEqual([second]);
      expect(bytesOf(handed[0]?.content)).toBeLessThanOrEqual(STUB_MAX);
      expect(firstClaim.became).toEqual([]);
      expect(asked).toEqual([]);

      await frames.written({ card: first });
      expect(firstClaim.became).toEqual(["conversation"]);
    }
  );

  test("a deferred card remains first when the host throws during its first handoff", async () => {
    const { frames, state, handed, failures } = harness();
    sendEvents(frames, 70, CARD_MAX);
    const firstWaiting = handed.length;
    state.refuseHand = true;
    await frames.written({ card: githubOf(0) });
    expect(failures).toEqual([`gh-${firstWaiting}: the host refused the card`]);
    state.refuseHand = false;
    await frames.written({ card: githubOf(1) });
    expect(
      handed.slice(firstWaiting, firstWaiting + 2).map(({ identity }) => identity.eventId)
    ).toEqual([`gh-${firstWaiting}`, `gh-${firstWaiting + 1}`]);
  });

  test("a matching write cannot settle a card that still waits in the plugin", async () => {
    const { frames, handed } = harness();
    sendEvents(frames, 70, CARD_MAX);
    const next = githubOf(999);
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "x".repeat(CARD_MAX), "aside", next, claim);
    const before = handed.length;
    await frames.written({ card: next });
    expect(became).toEqual([]);
    expect(handed).toHaveLength(before);
  });

  test("a journal rejection releases the written card to its delivery owner", async () => {
    const { frames, state } = harness();
    const { claim, became } = notingClaim();
    frames.sendCard("s1", "words", "aside", githubOf(1), claim);
    state.refuseWritten = true;
    await expect(frames.written({ card: githubOf(1) })).rejects.toThrow(
      "the journal refused the written card"
    );
    expect(became).toEqual(["released"]);
  });

  test("withdrawing a tagged person's card after abort refills the event budget", async () => {
    const { frames, handed } = harness();
    const person = turnOf(frameOf(1), notingClaim().claim, "card");
    frames.sendCard(
      "s1",
      "p".repeat(CARD_MAX),
      "card",
      person.identity,
      person.claim,
      person.delivery,
      true,
      person
    );
    sendEvents(frames, 70, CARD_MAX);
    const before = handed.length;
    frames.runAborted();
    await frames.turnWithdrawn(
      handledAttemptKey(person.delivery.id, person.delivery.attempt),
      REASON,
      saveStop
    );
    expect(handed.length).toBeGreaterThan(before);
  });

  test("native mail preserves the topic and caps a burst until its cards are written", async () => {
    const { frames, handed } = harness();
    const subject = "notifications.github.sample";
    const content = eventCard(1, 60_000);
    const host = createMailHarness({
      sessionId: "s1",
      unwritten: frames,
      received: () => undefined,
      controllerWord: async () => undefined,
      prepareCard: async () => ({ content, pictures: [] }),
      picturesShown: () => undefined,
    } as Partial<MailHarnessHost> as MailHarnessHost);
    const cards = Array.from({ length: 70 }, (_, n) => {
      const identity = githubOf(n);
      const rendered = renderInbound(
        JSON.stringify({ event_id: identity.eventId, source: "github", topic: subject }),
        "s1",
        subject
      );
      const placed = host.show(
        { identity, rendered, subject, lines: [], startsTurn: true },
        async () => {}
      );
      void placed.effect.catch(() => undefined);
      return placed;
    });
    await Promise.all(cards.map(({ admitted }) => admitted));
    expect(handed.length).toBeLessThan(cards.length);
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(UNWRITTEN_MAX);
    expect(handed[0]?.content).toBe(content);
    expect(decode(String(handed[1]?.content))).toMatchObject({
      envoy: { id: "gh-1", topic: subject },
    });
    await frames.written({ card: githubOf(0) });
    await expect(cards[0]?.effect).resolves.toEqual(SHOWN.effect);
    expect(handed.length).toBeGreaterThan(3);
    frames.releaseOtherSessions("s2");
  });

  test("taking back a head that waits for bytes immediately frees its small successor", async () => {
    const { frames, state, handed, asked } = harness();
    state.takesCardsBack = true;
    frames.sendCard(
      "s1",
      "p".repeat(131_056),
      "aside",
      frameOf(1),
      notingClaim().claim,
      undefined,
      true
    );
    frames.sendCard(
      "s1",
      "x".repeat(4_096),
      "aside",
      githubOf(1),
      notingClaim().claim,
      undefined,
      false,
      { tag: "head" }
    );
    frames.sendCard("s1", "small", "aside", githubOf(2), notingClaim().claim, undefined, false, {
      tag: "tail",
    });
    expect(handed).toHaveLength(1);
    expect(frames.takeBackTagged("head", false)).toBe("taken");
    expect(asked).toEqual([]);
    expect(handed[1]?.tag).toBe("tail");
    expect(frames.takeBackTagged("head", false)).toBe("seen");
    await frames.written({ card: frameOf(1) });
    expect(handed.some(({ tag }) => tag === "head")).toBe(false);
  });

  test("a session switch releases a full queue once and ignores its late writes", async () => {
    const { frames, state, handed } = harness();
    const claims = Array.from({ length: 70 }, () => notingClaim());
    const content = "x".repeat(65_500);
    for (const [n, { claim }] of claims.entries()) {
      frames.sendCard("s1", content, "aside", githubOf(n), claim);
    }
    expect(handed.length).toBeLessThan(claims.length);
    const before = handed.length;
    state.session = "s2";
    frames.releaseOtherSessions("s2");
    frames.releaseOtherSessions("s2");
    expect(claims.map(({ became }) => became)).toEqual(claims.map(() => ["released"]));
    const next = notingClaim();
    const inSessionTwo = { ...githubOf(0), sessionId: "s2" };
    frames.sendCard("s2", content, "aside", inSessionTwo, next.claim);
    expect(handed[before]?.content).toBe(content);
    await frames.written({ card: githubOf(0) });
    expect(next.became).toEqual([]);
    await frames.written({ card: inSessionTwo });
    expect(next.became).toEqual(["conversation"]);
    state.session = "s1";
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(before + 1);
  });

  test("person and session-mail cards are immediate and still use the unwritten budget", async () => {
    const { frames, handed } = harness();
    const person = frameOf(1);
    const mail = { ...githubOf(2), sessionMail: true, sender: "peer", wordsDigest: "mail-2" };
    const whole = "p".repeat(65_536);
    frames.sendCard("s1", whole, "card", person, notingClaim().claim);
    frames.sendCard("s1", whole, "aside", mail, notingClaim().claim);
    frames.sendCard("s1", "pending event", "aside", githubOf(3), notingClaim().claim);
    expect(handed.map(({ content }) => content)).toEqual([whole, whole]);
    await frames.written({ card: person });
    expect(handed[2]?.content).toBe("pending event");
  });

  test("a scheduled hand-back drains a waiting card when records first answer without a new arrival", () => {
    let beat: (() => void) | undefined;
    const { frames, state, handed } = harness((run) => {
      beat = run;
      return () => {
        beat = undefined;
      };
    });
    state.answers = undefined;
    frames.sendCard("s1", "event before records open", "aside", githubOf(1), notingClaim().claim);
    expect(beat).toBeDefined();
    beat?.();
    expect(handed).toHaveLength(0);
    state.answers = true;
    beat?.();
    expect(handed.map(({ content }) => content)).toEqual(["event before records open"]);
  });

  test("a replacement relay cannot send the old relay's deferred event into the same session", async () => {
    const { frames, handed } = harness();
    const person = frameOf(1);
    frames.sendCard(
      "s1",
      "p".repeat(131_072),
      "card",
      person,
      notingClaim().claim,
      undefined,
      true
    );
    const { claim, became } = notingClaim();
    let relayOpen = true;
    frames.sendCard("s1", "pending event", "aside", githubOf(1), claim, undefined, false, {
      tag: "old",
      isCurrent: () => relayOpen,
    });
    expect(handed).toHaveLength(1);
    relayOpen = false;
    await frames.written({ card: person });
    expect(handed).toHaveLength(1);
    expect(became).toEqual(["released"]);
  });

  test("a native take-over does not adopt a card the old relay never handed", () => {
    const { frames } = harness();
    frames.sendCard(
      "s1",
      "p".repeat(131_072),
      "card",
      frameOf(1),
      notingClaim().claim,
      undefined,
      true
    );
    const identity = githubOf(1);
    const { claim, became } = notingClaim();
    let relayOpen = true;
    frames.sendCard("s1", "pending event", "aside", identity, claim, undefined, false, {
      tag: "old",
      isCurrent: () => relayOpen,
    });
    relayOpen = false;
    expect(frames.adopt(identity, notingClaim().claim, "new")).toBeUndefined();
    expect(became).toEqual(["released"]);
  });

  const receiveInertBurst = async () => {
    const held = harness();
    const { frames, state } = held;
    state.onHand = (identity) => {
      void frames.written({ card: identity });
    };
    const subject = "notifications.github.sample";
    const host = createMailHarness({
      sessionId: "s1",
      unwritten: frames,
      received: () => undefined,
      controllerWord: async () => undefined,
      prepareCard: async ({ rendered }) => ({ content: rendered.content, pictures: [] }),
      picturesShown: () => undefined,
    } as Partial<MailHarnessHost> as MailHarnessHost);
    const cards = Array.from({ length: 100 }, (_, n) => {
      const identity = githubOf(n);
      const rendered = renderInbound(
        JSON.stringify({
          event_id: identity.eventId,
          source_event_id: identity.eventId,
          source: "github",
          topic: subject,
          payload: JSON.stringify("x".repeat(64_000)),
        }),
        "s1",
        subject
      );
      const placed = host.show(
        { identity, rendered, subject, lines: [], startsTurn: false },
        async () => {}
      );
      void placed.effect.catch(() => undefined);
      return { identity, placed };
    });
    await Promise.all(cards.map(({ placed }) => placed.admitted));
    await settled();
    return { ...held, cards };
  };

  test("one hundred inert native GitHub cards cannot add more than 131,072 bytes before a run starts", async () => {
    const { frames, handed, written } = await receiveInertBurst();
    expect(unwrittenBytes(handed, 0)).toBeLessThanOrEqual(131_072);
    expect(handed.length).toBeGreaterThan(1);
    expect(handed.length).toBeLessThan(100);
    expect(bytesOf(handed[0]?.content)).toBeGreaterThan(64_000);
    expect(bytesOf(handed[1]?.content)).toBeLessThanOrEqual(2_048);
    expect(handed.every(({ deliverAs }) => deliverAs === "inert")).toBe(true);
    expect(written).toHaveLength(handed.length);
    frames.releaseOtherSessions("s2");
  });

  test("inert cards resume in order after a provider request and once the host settles", async () => {
    const { frames, state, handed, cards } = await receiveInertBurst();
    const firstBatch = handed.length;
    expect(firstBatch).toBeLessThan(cards.length);
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(firstBatch);
    for (let run = 0; run < 2; run++) {
      state.settled = false;
      frames.runAborted();
      frames.handBackWithdrawn();
      state.settled = true;
      frames.handBackWithdrawn();
      await settled();
    }
    expect(handed).toHaveLength(firstBatch);
    for (let run = 0; handed.length < cards.length && run < 5; run++) {
      const before = handed.length;
      state.settled = false;
      frames.requestSent("s1");
      frames.handBackWithdrawn();
      expect(handed).toHaveLength(before);
      state.settled = true;
      frames.handBackWithdrawn();
      expect(handed.length).toBeGreaterThan(before);
      expect(unwrittenBytes(handed, before)).toBeLessThanOrEqual(131_072);
      await settled();
    }
    expect(handed.map(({ identity }) => identity.eventId)).toEqual(
      cards.map(({ identity }) => identity.eventId)
    );
    await expect(Promise.all(cards.map(({ placed }) => placed.effect))).resolves.toEqual(
      cards.map(() => SHOWN.effect)
    );
    expect(frames.waiting()).toBe(0);
  });

  test("inert cards that wait for a model request are listed with their claims and identities", async () => {
    const { frames, state, handed, cards } = await receiveInertBurst();
    const waiting = cards.slice(handed.length).map(({ identity }) => identity);
    expect(frames.waitingForRequest().map(({ identity }) => identity)).toEqual(waiting);
    expect(frames.waiting()).toBe(waiting.length);
    const notice = { settle: async () => true, release: () => undefined };
    frames.sendCard("s1", "failure notice", "inert", githubOf(500), notice);
    const listed = frames.waitingForRequest();
    expect(listed).toHaveLength(waiting.length + 1);
    expect(listed.at(-1)).toEqual({ claim: notice, identity: githubOf(500) });

    state.settled = false;
    frames.requestSent("s1");
    expect(frames.waitingForRequest()).toEqual([]);
    frames.releaseOtherSessions("s2");
  });

  test("a full inert budget leaves a person's inert words whole and can still start a normal event turn", async () => {
    const { frames, handed } = await receiveInertBurst();
    const before = handed.length;
    const words = "p".repeat(95_000);
    frames.sendCard(
      "s1",
      words,
      "inert",
      { ...frameOf(200), source: "human" },
      notingClaim().claim
    );
    const event = eventCard(201, 64_000);
    frames.sendCard("s1", event, "aside", githubOf(201), notingClaim().claim);
    expect(handed.slice(before).map(({ content }) => content)).toEqual([words, event]);
    frames.releaseOtherSessions("s2");
  });

  test("closing the session returns a budget-held inert card without a written outcome", async () => {
    const { frames, handed, cards } = await receiveInertBurst();
    const last = cards.at(-1);
    if (last === undefined) throw new Error("expected the last replay card");
    const before = handed.length;
    expect(handed.some(({ identity }) => identity.eventId === last.identity.eventId)).toBe(false);
    const recorded: string[] = [];
    void last.placed.effect.then(
      () => recorded.push("written"),
      () => recorded.push("returned")
    );
    await settled();
    expect(recorded).toEqual([]);
    frames.releaseOtherSessions("s2");
    await expect(last.placed.effect).rejects.toThrow("Oh My Pi gave the message back unwritten");
    expect(recorded).toEqual(["returned"]);
    frames.handBackWithdrawn();
    expect(handed).toHaveLength(before);
  });
});

describe("inert event receipts on the native transport", () => {
  useNativeRows();

  test(
    "an inert event waits for the next completed run and a later waiting event is refused at shutdown",
    inRow(async () => {
      const { host, envoy } = await start("inert-event-receipts");
      let sequence = 0;
      const fill = async () => {
        for (let n = 0; n < 80; n += 1) {
          const label = `inert-receipt-${sequence++}-event`;
          const id = `evt-${label}`;
          const raw = sessionMail(label, {
            source: "github",
            source_session: undefined,
            payload: JSON.stringify("x".repeat(64_000)),
          });
          let answered = false;
          const result = envoy.library.give(label, raw, { mail: { handled_elsewhere: "yes" } });
          void result.then(() => {
            answered = true;
          });
          await until(
            `the hand-over of ${id}`,
            rowProbe(() =>
              host.journal().rows.some((row) => {
                if (row.type !== "custom") return false;
                const text = JSON.stringify(row);
                return text.includes('"kind":"hand-over"') && text.includes(JSON.stringify(id));
              })
            )
          );
          await settled();
          if (host.shown(id).length === 0) {
            expect(answered).toBe(false);
            return { id, result };
          }
          expect(await result).toBe("handled");
        }
        throw new Error("the inert event budget never held a frame");
      };

      const first = await fill();
      await host.beat();
      expect(host.shown(first.id)).toHaveLength(0);
      await host.startTurn();
      await host.beat();
      expect(host.shown(first.id)).toHaveLength(0);
      await host.endTurn();
      await host.beat();
      expect(await first.result).toBe("handled");
      expect(host.shown(first.id)).toHaveLength(1);
      expect(host.shown(first.id)[0]?.options).toMatchObject({ triggerTurn: false });

      const waiting = await fill();
      await host.shutDown();
      expect(await waiting.result).toBe("not-now");
      expect(host.shown(waiting.id)).toHaveLength(0);
    })
  );
});
