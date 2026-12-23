import { afterEach, expect, test } from "bun:test";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import {
  createSessionAnswersFixture,
  expectPrefix,
  MINUTE,
  messagesOf,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** This file as a timing driver names its rows, from the repository's root. A timed case hands
 * `observeAction` its own title, the full name the driver selects it by, and its `runSession`,
 * whose record it asserts on once the action's time is recorded. */
const THIS_FILE = "packages/pi-envoy/extensions/session-answers-resume-omp.test.ts";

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
    const ompBinary = binary();
    const session = await observeAction(
      {
        file: THIS_FILE,
        name: "an Envoy card keeps its delivered line after a resume, also when the resumed process writes it again before its first request",
      },
      () =>
        runSession(ompBinary, [
          { deliver: card },
          { prompt: "First question." },
          { restart: true },
          { deliver: card, quiet: true },
          { prompt: "Second question." },
        ])
    );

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
