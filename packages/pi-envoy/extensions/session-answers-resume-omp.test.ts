import { afterEach, expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import {
  createSessionAnswersFixture,
  expectPrefix,
  MINUTE,
  messagesOf,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

test.skipIf(skipped)(
  "an Envoy card keeps its delivered line after a resume, also when the resumed process writes it again before its first request",
  async () => {
    const card = [
      "envoy:",
      "  id: evt-s-card",
      "  from: rec-peer",
      "  topic: agent.rec",
      `  at: ${new Date(Date.now() - 3 * MINUTE).toISOString()}`,
      "  message: Card delivered before the restart",
    ].join("\n");
    const session = await runSession(binary(), [
      { deliver: card },
      { prompt: "First question." },
      { restart: true },
      { deliver: card, quiet: true },
      { prompt: "Second question." },
    ]);

    const [a, b, c, ...rest] = session.turns;
    if (a === undefined || b === undefined || c === undefined) throw new Error("want three turns");
    expect(rest).toEqual([]);
    const cardsOf = (request: Request): string[] =>
      messagesOf(request)
        .map(textOf)
        .filter((text) => text.includes("\n  id: evt-s-card\n"));
    const oldCard = (request: Request): string => {
      const [found] = cardsOf(request);
      if (found === undefined) throw new Error("the request carries no card");
      return found;
    };
    expectPrefix(b, c);
    const sent = oldCard(a);
    for (const request of [b, c]) expect(oldCard(request)).toBe(sent);
    expect(sent).toMatch(/^ {2}delivered: /m);
    expect(cardsOf(c)).toHaveLength(2);
  }
);
