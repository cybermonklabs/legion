import { afterEach, expect, test } from "bun:test";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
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

// A pod's process ends at its idle release, and its next life resumes the session from the
// session file, with no memory of where a list went: the session holds it.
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

// Every request shows each Envoy card with `delivered:`, the time the session got it
// (src/card-age.ts). The session records that time when it first uses it, so a process that resumes
// the session shows the card with the bytes the process before it sent. A resumed process can also
// write the same card again before its first request, as it replays a card whose ledger record the
// process before it never wrote: that write takes the time the session records, and the card
// already sent keeps its text. The duplicate is written quiet, with no turn, so its `message_end`
// comes before the resumed process's first request; a duplicate that starts a turn is written after
// that request's `context` handler has fixed the card's time. The restart, a whole process's exit
// and the next one's start, puts the duplicate's write more than a second past the first, in
// another second of the line.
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
    const session = await runSession(binary(), [
      { deliver: card },
      { prompt: "First question." },
      { restart: true },
      // The same card, its event id and text, written again by the resumed process before its
      // first request.
      { deliver: card, quiet: true },
      { prompt: "Second question." },
    ]);

    const [a, b, c, ...rest] = session.turns;
    if (a === undefined || b === undefined || c === undefined) throw new Error("want three turns");
    expect(rest).toEqual([]);
    /** The texts of the request's card messages, in order: the first is the card the first
     *  process wrote. */
    const cardsOf = (request: Request): string[] =>
      messagesOf(request)
        .map(textOf)
        .filter((text) => text.includes("\n  id: evt-s-card\n"));
    const oldCard = (request: Request): string => {
      const [found] = cardsOf(request);
      if (found === undefined) throw new Error("the request carries no card");
      return found;
    };
    // Printed whether or not the case passes, so a failure shows the line in every request.
    const lines = [a, b, c].map(
      (request) => /^ {2}delivered: .*$/m.exec(oldCard(request))?.[0] ?? "(no delivered line)"
    );
    // The resumed process writes the card again only after it was sent there, once it has
    // started, and the first process fixed its time before request A: in the order the stand-in
    // saw them, the duplicate went out after request A.
    console.log(
      `(s) the old card's delivered line in requests A, B and C: ${JSON.stringify(lines)}; ` +
        `the card went to the resumed process again once ${session.sentAfter[2]} requests had ` +
        `arrived, request A being request ${a.index}`
    );

    expectPrefixes([b, c]);
    const sent = oldCard(a);
    for (const request of [b, c]) expect(oldCard(request)).toBe(sent);
    expect(sent).toMatch(/^ {2}delivered: /m);
    // The resumed process wrote the card again before C.
    expect(cardsOf(c)).toHaveLength(2);
  }
);
