import { describe, expect, test } from "bun:test";
import { TURN_ASK_REASK_MS, type TurnAskGate } from "@legion/pi-shared/turn-ask";
import { publishTurnAsk } from "@legion/pi-shared/turn-ask-gate";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import {
  onPassClock,
  targetedDispatchEnvelope,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";

useExtensionHarness();

interface Session {
  readonly events: readonly string[];
  readonly replies: (inbox: string) => string[];
}

interface Daemon {
  readonly asks: string[];
  readonly forgets: string[];
  readonly gate: TurnAskGate;
}

function daemon(
  answer: (ask: string, count: number) => Promise<boolean>,
  session = SESSION
): Daemon {
  const asks: string[] = [];
  const forgets: string[] = [];
  return {
    asks,
    forgets,
    gate: {
      session,
      askTurn: (ask) => {
        asks.push(ask);
        return answer(ask, asks.filter((asked) => asked === ask).length);
      },
      forgetTurn: async (ask) => {
        forgets.push(ask);
      },
    },
  };
}

const starts = (session: Session, label: string): number =>
  session.events.filter((event) => event === `handed evt-${label}`).length;

const answered = (session: Session, inbox: string): boolean =>
  session.replies(inbox).some((reply) => reply === "done" || reply === "nak");

const frameAsks = (model: Daemon): string[] => model.asks.filter((ask) => ask.startsWith("evt-"));

const HELD = ["received", "refused:startup_deferral", "nak"];

const takenAfter = (refusals: number): unknown[] => [
  "received",
  expect.stringMatching(new RegExp(`^refusal:taken:\\d+:\\d+:${refusals}:startup_deferral$`)),
  "done",
];

describe("the turn ask before a card starts a turn", () => {
  test(
    "C1: a session whose claim published no turn ask shows the card at once, and another session's turn ask is not asked",
    inRow(async () => {
      const session = await bootConsumer("turn-ask-unclaimed");
      const other = daemon(async () => false, "ses_other_claim");
      publishTurnAsk(other.gate);
      await onPassClock(async (clock) => {
        const inbox = session.relay(1, peer("unclaimed"));
        await clock.hold("the card's answer", () => answered(session, inbox));
        expect(session.replies(inbox)).toEqual(["received", "done"]);
      });
      expect(starts(session, "unclaimed")).toBe(1);
      expect(other.asks).toEqual([]);
    })
  );

  for (const released of [true, false]) {
    test(
      `P3: a held card ${released ? "released after two holds starts exactly one turn, and a later copy starts none" : "never released starts no turn"}`,
      inRow(async () => {
        const session = await bootConsumer(`turn-ask-held-${released}`);
        const model = daemon(async (_ask, count) => released && count > 2);
        publishTurnAsk(model.gate);
        const replies: string[][] = [];
        await onPassClock(async (clock) => {
          for (const delivered of [1, 2, 3, 4]) {
            const inbox = session.relay(1, peer("held"), { delivered });
            await clock.hold(`the answer to delivery ${delivered}`, () => answered(session, inbox));
            replies.push(session.replies(inbox));
          }
        });
        if (released) {
          expect(replies).toEqual([HELD, HELD, takenAfter(2), ["received", "done"]]);
          expect(starts(session, "held")).toBe(1);
          expect(frameAsks(model)).toEqual(["evt-held", "evt-held", "evt-held"]);
        } else {
          expect(replies).toEqual([HELD, HELD, HELD, HELD]);
          expect(starts(session, "held")).toBe(0);
        }
        expect(model.forgets).toEqual([]);
      })
    );
  }

  test(
    "P4: an answer the daemon recorded and the worker lost holds the card and forgets the ask, and the next delivery starts one turn",
    inRow(async () => {
      const session = await bootConsumer("turn-ask-lost");
      const recorded: string[] = [];
      const model = daemon(async (ask, count) => {
        recorded.push(ask);
        if (count === 1) throw new Error("the answer was lost after the daemon recorded the start");
        return true;
      });
      publishTurnAsk(model.gate);
      const replies: string[][] = [];
      await onPassClock(async (clock) => {
        for (const delivered of [1, 2, 3]) {
          const inbox = session.relay(1, peer("lost"), { delivered });
          await clock.hold(`the answer to delivery ${delivered}`, () => answered(session, inbox));
          replies.push(session.replies(inbox));
        }
        await clock.hold("the forget", () => model.forgets.includes("evt-lost"));
      });
      expect(replies).toEqual([HELD, takenAfter(1), ["received", "done"]]);
      expect(starts(session, "lost")).toBe(1);
      expect(model.forgets.filter((ask) => ask.startsWith("evt-"))).toEqual(["evt-lost"]);
      expect(recorded.filter((ask) => ask.startsWith("evt-"))).toEqual(["evt-lost", "evt-lost"]);
    })
  );

  test(
    "P4: two copies of one message in flight together, both answered true, start one turn",
    inRow(async () => {
      const session = await bootConsumer("turn-ask-doubled");
      const answers: (() => void)[] = [];
      const model = daemon(() => {
        const answer = Promise.withResolvers<boolean>();
        answers.push(() => answer.resolve(true));
        return answer.promise;
      });
      publishTurnAsk(model.gate);
      await onPassClock(async (clock) => {
        const first = session.relay(1, peer("doubled"));
        const second = session.relay(2, peer("doubled"));
        await clock.hold("the first ask", () => answers.length > 0);
        for (const answer of answers) answer();
        await clock.hold(
          "both answers",
          () => answered(session, first) && answered(session, second)
        );
        const third = session.relay(1, peer("doubled"), { delivered: 2 });
        await clock.hold("a late redelivery's answer", () => answered(session, third));
      });
      expect(starts(session, "doubled")).toBe(1);
      expect(frameAsks(model)).toEqual(["evt-doubled"]);
    })
  );

  test(
    "C4: while the daemon is unreachable every message is held, and each starts exactly one turn once the daemon answers again",
    inRow(async () => {
      const session = await bootConsumer("turn-ask-outage");
      let reachable = false;
      const model = daemon(async () => {
        if (!reachable) {
          throw Object.assign(new Error("Unable to connect"), { code: "ConnectionRefused" });
        }
        return true;
      });
      publishTurnAsk(model.gate);
      const labels = ["outage-a", "outage-b", "outage-c"];
      const held: string[][] = [];
      await onPassClock(async (clock) => {
        for (const round of [1, 2, 3, 4, 5, 6]) {
          reachable = round > 4;
          for (const [index, label] of labels.entries()) {
            const inbox = session.relay(index + 1, peer(label), { delivered: round });
            await clock.hold(`${label} round ${round}`, () => answered(session, inbox));
            if (round <= 4) held.push(session.replies(inbox));
          }
        }
        await clock.hold(
          "every forget",
          () => model.forgets.filter((ask) => ask.startsWith("evt-")).length >= 12
        );
      });
      expect(held).toEqual(Array.from({ length: 12 }, () => HELD));
      for (const label of labels) expect(starts(session, label)).toBe(1);
      expect(model.forgets.filter((ask) => ask.startsWith("evt-"))).toHaveLength(12);
    })
  );

  test(
    "a give-up's notice the daemon holds is shown with no turn, and the frame is answered done",
    inRow(async () => {
      const session = await bootConsumer("turn-ask-failure-notice", {
        refuseCard: (message) =>
          message.details?.event_id === "evt-fails" &&
          !message.content.includes("message not shown"),
      });
      const model = daemon(async (ask) => !ask.startsWith("failed:"));
      publishTurnAsk(model.gate);
      let inbox = "";
      await onPassClock(async (clock) => {
        for (const delivered of [1, 2, 3]) {
          inbox = session.relay(1, peer("fails"), { delivered });
          await clock.hold(`the answer to delivery ${delivered}`, () => answered(session, inbox));
        }
      });
      expect(session.replies(inbox)).toEqual(["received", "done"]);
      expect(model.asks.filter((ask) => ask.startsWith("failed:"))).toEqual(["failed:evt-fails"]);
      const notices = session.cards("message not shown");
      expect(notices).toHaveLength(1);
      expect(notices[0]?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
      expect(notices[0]?.details).toMatchObject({ handOver: "inert" });
      expect(model.forgets).toEqual(["evt-fails", "evt-fails", "evt-fails"]);
    })
  );
});

const btwAsks = (model: Daemon): string[] => model.asks.filter((ask) => ask.startsWith("btw:"));

const settledReplies = (session: Session, inbox: string): string[] =>
  session.replies(inbox).filter((reply) => reply !== "progress");

describe("the turn ask before a BTW's side turn", () => {
  test(
    "a BTW the daemon holds is asked again in the process, never refused, and answered once the daemon lets it start",
    inRow(async () => {
      let sideTurns = 0;
      const session = await bootConsumer("turn-ask-btw-released", {
        runEphemeralTurn: async () => {
          sideTurns += 1;
          return { replyText: "the answer" };
        },
      });
      const model = daemon(async (ask, count) => !ask.startsWith("btw:") || count > 2);
      publishTurnAsk(model.gate);
      await onPassClock(async (clock) => {
        const btw = session.relay(1, targetedDispatchEnvelope("btw", "btw-held"));
        for (const count of [1, 2]) {
          await clock.hold(`ask ${count} of the BTW`, () => btwAsks(model).length === count);
          expect(settledReplies(session, btw)).toEqual(["received"]);
          expect(sideTurns).toBe(0);
          await clock.advance(TURN_ASK_REASK_MS);
        }
        await clock.hold("the BTW's done", () => session.replies(btw).includes("done"));
        expect(settledReplies(session, btw)).toEqual(["received", "done"]);
      });
      expect(sideTurns).toBe(1);
      expect(session.dispatchReplies).toHaveLength(1);
      expect(session.cards("dispatch-btw-held")).toHaveLength(0);
      expect(btwAsks(model)).toEqual([
        "btw:dispatch-btw-held",
        "btw:dispatch-btw-held",
        "btw:dispatch-btw-held",
      ]);
      expect(model.forgets).toEqual(["btw:dispatch-btw-held"]);
    })
  );

  test(
    "a BTW the daemon still holds after six asks is shown with no turn and runs no side turn, and its frame is answered done",
    inRow(async () => {
      let sideTurns = 0;
      const session = await bootConsumer("turn-ask-btw-held", {
        runEphemeralTurn: async () => {
          sideTurns += 1;
          return { replyText: "too early" };
        },
      });
      const model = daemon(async (ask) => !ask.startsWith("btw:"));
      publishTurnAsk(model.gate);
      await onPassClock(async (clock) => {
        const btw = session.relay(1, targetedDispatchEnvelope("btw", "btw-never"));
        for (const count of [1, 2, 3, 4, 5]) {
          await clock.hold(`ask ${count} of the BTW`, () => btwAsks(model).length === count);
          expect(settledReplies(session, btw)).toEqual(["received"]);
          await clock.advance(TURN_ASK_REASK_MS);
        }
        await clock.hold("the BTW's done", () => session.replies(btw).includes("done"));
        expect(settledReplies(session, btw)).toEqual(["received", "done"]);
        expect(session.replies(btw)).toContain("progress");
      });
      expect(btwAsks(model)).toHaveLength(6);
      const cards = session.cards("dispatch-btw-never");
      expect(cards).toHaveLength(1);
      expect(cards[0]?.content).toContain("held this session's turns for a pod replacement");
      expect(cards[0]?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
      expect(cards[0]?.details).toMatchObject({ handOver: "inert" });
      expect(sideTurns).toBe(0);
      expect(session.dispatchReplies).toHaveLength(0);
      expect(model.forgets).toEqual([]);
    })
  );
});
