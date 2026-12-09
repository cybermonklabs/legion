import { expect, test } from "bun:test";
import type { DeliveryClaim } from "@legion/envoy-client/delivery";
import { SESSION_ANSWERS_WINDOW_MS } from "@legion/envoy-client/session-answers";
import { awaitingTake, messageWritten, untakenMessages } from "./untaken-messages";

/** A Dispatch session id of the case's own: the record is process-wide. */
function sessionOf(name: string): string {
  return `ses_untaken_${name}_${crypto.randomUUID()}`;
}

/** A claim that notes what became of it, in order. */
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

// Messages as Oh My Pi hands them to a `context` handler: the session's task, its reply, the
// person's turn that took a Send, and the card that took a direct message.
const ask = { role: "user", content: [{ type: "text", text: "Fix the bug." }], timestamp: 1 };
const reply = {
  role: "assistant",
  content: [{ type: "text", text: "Fixed." }],
  stopReason: "stop",
  timestamp: 2,
};
const turn = {
  role: "user",
  content: [{ type: "text", text: "Also check the docs." }],
  timestamp: 3,
};
const card = {
  role: "custom",
  customType: "envoy-message",
  content: "envoy:\n  message: Keep the old name.",
  display: true,
  timestamp: 4,
};
const later = {
  role: "assistant",
  content: [{ type: "text", text: "Checked the docs." }],
  stopReason: "stop",
  timestamp: 5,
};

test("a message waits from its claim until the claim settles", () => {
  const session = sessionOf("settle");
  const { claim, became } = notingClaim();
  const held = awaitingTake(session, "m-1", claim);

  expect([...untakenMessages(session, [ask])]).toEqual(["m-1"]);
  // Another session's list is its own.
  expect([...untakenMessages(sessionOf("other"), [ask])]).toEqual([]);

  held.settle();
  expect(became).toEqual(["settled"]);
  expect([...untakenMessages(session, [ask])]).toEqual([]);
});

test("a released claim leaves the message waiting until a redelivery's claim settles", () => {
  const session = sessionOf("release");
  const first = notingClaim();
  awaitingTake(session, "m-1", first.claim).release();

  expect(first.became).toEqual(["released"]);
  expect([...untakenMessages(session, [ask])]).toEqual(["m-1"]);

  const again = notingClaim();
  awaitingTake(session, "m-1", again.claim).settle();
  expect(again.became).toEqual(["settled"]);
  expect([...untakenMessages(session, [ask])]).toEqual([]);
});

test("a stale delivery's late settle leaves its redelivery waiting", () => {
  const session = sessionOf("stale");
  const stale = notingClaim();
  const staleHeld = awaitingTake(session, "m-1", stale.claim);
  const redelivered = notingClaim();
  const held = awaitingTake(session, "m-1", redelivered.claim);

  staleHeld.settle();
  expect(stale.became).toEqual(["settled"]);
  expect([...untakenMessages(session, [ask])]).toEqual(["m-1"]);

  held.settle();
  expect([...untakenMessages(session, [ask])]).toEqual([]);
});

test("a written message is left out while it is among the request's new input, and listed once a reply follows it", () => {
  const session = sessionOf("written");
  const sent = awaitingTake(session, "m-send", notingClaim().claim);
  const direct = awaitingTake(session, "m-direct", notingClaim().claim);
  messageWritten(session, "m-send", turn);
  messageWritten(session, "m-direct", card);
  sent.settle();
  direct.settle();

  // The new input is what follows the last reply, or the whole request when it has none.
  expect([...untakenMessages(session, [ask, reply, turn, card])]).toEqual(["m-send", "m-direct"]);
  expect([...untakenMessages(session, [turn])]).toEqual(["m-send"]);
  expect([...untakenMessages(session, [ask, reply, turn, card, later])]).toEqual([]);
  // A `task` subagent's request holds none of its parent's conversation.
  expect([...untakenMessages(session, [ask])]).toEqual([]);
});

test("a delivery claimed before the list's window is dropped", () => {
  const session = sessionOf("window");
  const claimedAt = Date.now();
  awaitingTake(session, "m-1", notingClaim().claim, claimedAt);

  expect([...untakenMessages(session, [ask], claimedAt + SESSION_ANSWERS_WINDOW_MS)]).toEqual([
    "m-1",
  ]);
  expect([...untakenMessages(session, [ask], claimedAt + SESSION_ANSWERS_WINDOW_MS + 1)]).toEqual(
    []
  );
  // Dropped, not only passed over.
  expect([...untakenMessages(session, [ask], claimedAt)]).toEqual([]);
});
