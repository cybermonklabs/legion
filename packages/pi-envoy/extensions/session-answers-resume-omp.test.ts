import { afterEach, expect, test } from "bun:test";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import {
  answer,
  createSessionAnswersFixture,
  expectPrefixes,
  listsOf,
  MINUTE,
  messagesOf,
  sentList,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** This file as a timing driver names its rows, from the repository's root. A timed case hands
 * `observeAction` its own title, the full name the driver selects it by, and its `runSession`,
 * whose record it asserts on once the action's time is recorded. */
const THIS_FILE = "packages/pi-envoy/extensions/session-answers-resume-omp.test.ts";

test.skipIf(skipped)(
  "(r) a list placed, then a restart: the resumed process's first request carries it at its old place with its bytes",
  async () => {
    const item = answer("ask_r", "Pick it up where you left it.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
      { restart: true },
      { prompt: "Fourth question." },
    ]);

    const [, , before, resumed, ...rest] = session.turns;
    if (before === undefined || resumed === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    expectPrefixes([before, resumed]);
    const [placed] = listsOf(before);
    if (placed === undefined) throw new Error("the request before the restart carries no list");
    expect(listsOf(resumed)).toEqual([placed]);
    expect(textOf(messagesOf(before)[placed.index - 1])).toBe("First question.");
    expect(textOf(messagesOf(resumed)[placed.index - 1])).toBe("First question.");
    expect(textOf(messagesOf(resumed).at(-1))).toBe("Fourth question.");

    expect(placed.text).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
  }
);

test.skipIf(skipped)(
  "(s) an Envoy card keeps its delivered line after a resume, also when the resumed process writes it again before its first request",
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
        name: "(s) an Envoy card keeps its delivered line after a resume, also when the resumed process writes it again before its first request",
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
    const lines = [a, b, c].map(
      (request) => /^ {2}delivered: .*$/m.exec(oldCard(request))?.[0] ?? "(no delivered line)"
    );
    console.log(
      `(s) the old card's delivered line in requests A, B and C: ${JSON.stringify(lines)}; ` +
        `the card went to the resumed process again once ${session.sentAfter[2]} requests had ` +
        `arrived, request A being request ${a.index}`
    );

    expectPrefixes([b, c]);
    const sent = oldCard(a);
    for (const request of [b, c]) expect(oldCard(request)).toBe(sent);
    expect(sent).toMatch(/^ {2}delivered: /m);
    expect(cardsOf(c)).toHaveLength(2);
  }
);
