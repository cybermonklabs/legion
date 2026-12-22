import { afterEach, expect, test } from "bun:test";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import {
  answer,
  bare,
  createSessionAnswersFixture,
  isHandoff,
  isSideTurn,
  listOf,
  messagesOf,
  type Seen,
  sentList,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** A request's messages exactly as the binary sent them, the host's date/cwd reminders included:
 *  what a prefix comparison reads, since a reminder that differs changes the cached prefix too. */
function sentMessagesOf(request: Request): unknown[] {
  const { body } = request;
  if (typeof body !== "object" || body === null || !("messages" in body)) return [];
  return Array.isArray(body.messages) ? body.messages : [];
}

/**
 * Checks that `later` begins with every message `earlier` sent, the same content once the cache
 * anchors are set aside (`bare`), the date/cwd reminders included: the prefix `later` reads from
 * the provider's cache. The control: the same comparison fails when one reminder differs, so the
 * check cannot pass a prefix whose reminder changed.
 */
function expectRepeats(earlier: readonly unknown[], later: readonly unknown[]): void {
  expect(earlier.length).toBeGreaterThan(0);
  const kept = later.slice(0, earlier.length);
  expect(bare(kept)).toBe(bare(earlier));
  const keptText = JSON.stringify(kept);
  const reminder = /Today: \d{4}-\d{2}-\d{2}/.exec(keptText)?.[0];
  expect(reminder).toBeDefined();
  const changed: unknown[] = JSON.parse(keptText.replace(reminder as string, "Today: 1999-01-01"));
  expect(bare(changed)).not.toBe(bare(earlier));
}

// Oh My Pi runs a `context` handler on every conversion of messages for a model, not only on the
// main loop's requests. A side turn (`AgentSession.runEphemeralTurn`, which a Dispatch BTW, the
// stop-time self-check and `/btw` all reach) converts
// `[...this.messages, {role: "developer", content: [{type: "text", text: ND}], attribution:
// "agent"}, ...history, {role: "user", content: [{type: "text", text: promptText}], attribution:
// "agent"}]` (`#jr`), and must end with its prompt. It goes out over the conversation the main
// loop sent, so it carries the list that loop placed, where it went, and reads the main loop's
// request from the provider's cache (INFRA-9360).
test.skipIf(skipped)(
  "(i) a /btw side turn keeps its prompt last, carries the list the turn before it sent where it went, and starts no read; the turns around it carry the list",
  async () => {
    const item = answer("ask_i", "Side turns stay as they were.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        // A read for the side turn would hang here, and hold its request for the whole deadline.
        { route: { kind: "hang" } },
        { btw: "What is up?" },
        { route: { kind: "list", items: [item] } },
        { prompt: "Second question." },
      ],
      { warm: true }
    );

    const sides = session.seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isSideTurn(request)
    );
    expect(sides).toHaveLength(1);
    const side = sides[0] as Seen;
    const messages = messagesOf(side);
    expect(textOf(messages.at(-1))).toContain("Question:\nWhat is up?\n</btw>");
    expect(textOf(messages.at(-2))).toContain("Ephemeral side-channel turn");
    // The list the first turn sent, where it sent it: the side turn repeats that request's messages,
    // the same content once the anchors are set aside (`bare`), which it reads from the cache.
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(side)).toBe(expected);
    const [first, second, ...rest] = session.turns;
    expectRepeats(sentMessagesOf(first as Seen), sentMessagesOf(side));
    // The dispatch-first skill is on it as on every request.
    expect(JSON.stringify(messages)).toContain(DISPATCH_FIRST_MARKER);
    // No answers request between the /btw and its side turn: it read nothing and waited on nothing.
    // A read would have hung here, and a wait on it would end in the deadline's failure line or a
    // cached list after the side turn's last message, which it does not carry (above).
    const btwSent = session.sentAfter[1] as number;
    expect(
      session.answers.filter((read) => read.index >= btwSent && read.index < side.index)
    ).toEqual([]);

    // The main loop's turns on both sides carry the list, read fresh: no read was left hanging.
    expect(rest).toEqual([]);
    expect(listOf(first as Seen)).toBe(expected);
    expect(listOf(second as Seen)).toBe(expected);
    // And waited on nothing by the session's own record (R4): one wait for each main turn's read,
    // each ended by its answer, and none for the side turn, so no side turn awaited a timer of
    // the read's.
    expect(session.waits.map((wait) => wait.endedBy)).toEqual(["answered", "answered"]);
  }
);

// The handoff converts `[...this.#e.agent.state.messages, {role: "user", content: [{type: "text",
// text: b}], attribution: "agent", ...}]`, `b` the host's handoff prompt, and must end with it. It
// carries the list the main loop placed, where it went, as a side turn does (INFRA-9360).
test.skipIf(skipped)(
  "(j) the handoff prompt stays last and carries the list the turn before it sent where it went; the turn after the handoff carries it",
  async () => {
    const item = answer("ask_j", "Hand it over as it is.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { handoff: true },
      { prompt: "Second question." },
    ]);

    const handoffs = session.seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isHandoff(request)
    );
    expect(handoffs).toHaveLength(1);
    const handoff = handoffs[0] as Seen;
    expect(textOf(messagesOf(handoff).at(-1))).toStartWith(
      "<critical>\nWrite a handoff document for another instance of yourself."
    );
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(handoff)).toBe(expected);
    const [first, second, ...rest] = session.turns;
    expectRepeats(sentMessagesOf(first as Seen), sentMessagesOf(handoff));
    const answersBetween = session.answers.filter(
      (read) => read.index >= (session.sentAfter[1] as number) && read.index < handoff.index
    );
    expect(answersBetween).toEqual([]);

    expect(rest).toEqual([]);
    expect(listOf(first as Seen)).toBe(expected);
    expect(listOf(second as Seen)).toBe(expected);
  }
);
