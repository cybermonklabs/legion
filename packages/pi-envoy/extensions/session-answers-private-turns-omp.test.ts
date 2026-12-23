import { afterAll, expect, test } from "bun:test";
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

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture("host");
afterAll(dispose);

function sentMessagesOf(request: Request): unknown[] {
  const { body } = request;
  if (typeof body !== "object" || body === null || !("messages" in body)) return [];
  return Array.isArray(body.messages) ? body.messages : [];
}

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

test.skipIf(skipped)(
  "(i) a /btw side turn keeps its prompt last, carries the list the turn before it sent where it went, and starts no read; the turns around it carry the list",
  async () => {
    const item = answer("ask_i", "Side turns stay as they were.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { route: { kind: "hang" } },
      { btw: "What is up?" },
      { route: { kind: "list", items: [item] } },
      { prompt: "Second question." },
    ]);

    const sides = session.seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isSideTurn(request)
    );
    expect(sides).toHaveLength(1);
    const side = sides[0] as Seen;
    const messages = messagesOf(side);
    expect(textOf(messages.at(-1))).toContain("Question:\nWhat is up?\n</btw>");
    expect(textOf(messages.at(-2))).toContain("Ephemeral side-channel turn");
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(side)).toBe(expected);
    const [first, second, ...rest] = session.turns;
    expectRepeats(sentMessagesOf(first as Seen), sentMessagesOf(side));
    expect(JSON.stringify(messages)).toContain(DISPATCH_FIRST_MARKER);
    const btwSent = session.sentAfter[1] as number;
    expect(
      session.answers.filter((read) => read.index >= btwSent && read.index < side.index)
    ).toEqual([]);

    expect(rest).toEqual([]);
    expect(listOf(first as Seen)).toBe(expected);
    expect(listOf(second as Seen)).toBe(expected);
    expect(session.waits.map((wait) => wait.endedBy)).toEqual(["answered", "answered"]);
  }
);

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
