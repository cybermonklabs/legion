import { afterAll, expect, test } from "bun:test";
import type { SessionAnswer } from "@legion/contracts";
import {
  isSessionAnswersText,
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
} from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import {
  answer,
  bare,
  createSessionAnswersFixture,
  expectPrefixes,
  FAILURE_MARKER,
  lastListOf,
  listOf,
  listsOf,
  messagesOf,
  REPLACES,
  sentList,
  textOf,
  UPDATE,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture("host");
afterAll(dispose);

const NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

test.skipIf(skipped)(
  "(h) a change in the list leaves the cached prefix byte for byte, and the list carries no cache anchor",
  async () => {
    const older = answer("ask_h1", "The first answer.", 3);
    const newer = answer("ask_h2", "A second answer, after turn 1.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [older] } },
      { prompt: "First question." },
      { route: { kind: "list", items: [newer, older] } },
      { prompt: "Second question." },
    ]);

    const [n, next, ...rest] = session.turns;
    if (n === undefined || next === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    expectPrefixes([n, next]);
    const [placed] = listsOf(n);
    if (placed === undefined) throw new Error("request N carries no list");
    expect(placed.index).toBe(messagesOf(n).length - 1);
    const lists = listsOf(next);
    expect(lists.map(({ index }) => index)).toEqual([placed.index, messagesOf(next).length - 1]);
    expect(textOf(messagesOf(next)[placed.index - 1])).toBe("First question.");
    for (const { index } of lists) {
      expect(messagesOf(next)[index]).toMatchObject({ role: "user" });
      expect(JSON.stringify(messagesOf(next)[index])).not.toContain("cache_control");
    }
    const olderList = sentList(renderSessionAnswers([older], { now: Date.now() }).text);
    expect(lastListOf(n)).toBe(olderList);
    expect(lists.map(({ text }) => text)).toEqual([
      olderList,
      `${renderSessionAnswers([newer], { now: Date.now() }).text}\n${UPDATE}`,
    ]);
    const messages = messagesOf(n);
    const anchor = messages.findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThanOrEqual(0);
    expect(anchor).toBeLessThan(messages.length - 1);
    const cached = bare(messages.slice(0, anchor + 1));
    const kept = messagesOf(next).slice(0, anchor + 1);
    expect(bare(kept)).toBe(cached);
    const keptText = JSON.stringify(kept);
    expect(keptText).toContain('"First question."');
    const broken: unknown[] = JSON.parse(
      keptText.replace('"First question."', '"First question!"')
    );
    expect(bare(broken)).not.toBe(cached);
    console.log(
      `(h) request N+1's last two messages: ${JSON.stringify(messagesOf(next).slice(-2))}`
    );
  }
);

test.skipIf(skipped)(
  "(o) a list with nothing new stays where it first went: later requests end with their own message and cache through it",
  async () => {
    const item = answer("ask_o", "Ship the first way.", 2);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
    ]);

    const [first, second, third, ...rest] = session.turns;
    if (first === undefined || second === undefined || third === undefined) {
      throw new Error("want three turns");
    }
    expect(rest).toEqual([]);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(lastListOf(first)).toBe(expected);
    const listAt = (request: Request) =>
      messagesOf(request).findIndex((message) => isSessionAnswersText(textOf(message)));
    for (const [request, prompt] of [
      [second, "Second question."],
      [third, "Third question."],
    ] as const) {
      expect(listOf(request)).toBe(expected);
      expect(textOf(messagesOf(request).at(-1))).toBe(prompt);
      expect(textOf(messagesOf(request)[listAt(request) - 1])).toBe("First question.");
    }
    const anchor = messagesOf(second).findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThan(listAt(second));
    expect(bare(messagesOf(third).slice(0, anchor + 1))).toBe(
      bare(messagesOf(second).slice(0, anchor + 1))
    );
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(p) after a compaction, a new answer, an edit and two retractions each go after the last message, and every request begins with the one before it",
  async () => {
    const first = answer("ask_p1", "Take the first way.", 3);
    const second = answer("ask_p2", "Keep the old flag too.", 2);
    const edited: SessionAnswer = {
      ...first,
      text: "Take the first way, behind the flag.",
      edited_at: new Date().toISOString(),
    };
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [first] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
      { compact: true },
      { prompt: "Fourth question." },
      { prompt: "Fifth question." },
      { route: { kind: "list", items: [second, first] } },
      { prompt: "Sixth question." },
      { route: { kind: "list", items: [second, edited] } },
      { prompt: "Seventh question." },
      { route: { kind: "list", items: [second] } },
      { prompt: "Eighth question." },
      { route: { kind: "list", items: [] } },
      { prompt: "Ninth question." },
      { prompt: "Tenth question." },
    ]);

    expect(session.turns).toHaveLength(10);
    const turns = session.turns.slice(3);
    const messages = turns.map(messagesOf);
    expect(JSON.stringify(messages[0])).not.toContain("First question.");
    expect(JSON.stringify(messages[0])).toContain(session.summary);
    expectPrefixes(turns);
    const lists = turns.map(listsOf);
    expect(lists.map((sent) => sent.length)).toEqual([1, 1, 2, 3, 4, 5, 5]);
    expect(
      turns.map((request, index) => lists[index]?.at(-1)?.index === messagesOf(request).length - 1)
    ).toEqual([true, false, true, true, true, true, false]);
    expect(textOf(messages[1]?.at(-1))).toBe("Fifth question.");
    expect(lists[6]).toEqual(lists[5]);
    expect(textOf(messages[6]?.at(-1))).toBe("Tenth question.");

    const now = Date.now();
    expect(lists[6]?.map(({ text }) => text)).toEqual([
      sentList(renderSessionAnswers([first], { now }).text),
      `${renderSessionAnswers([second], { now }).text}\n${UPDATE}`,
      `${renderSessionAnswers([edited], { now }).text}\n${UPDATE}`,
      `${SESSION_ANSWERS_MARKER}\n\nNo new or changed items were shown.\n${UPDATE}\nItems no longer in the latest read: dispatch://LEGION-1/ask/ask_p1.`,
      `${NO_ITEM}\n${REPLACES}`,
    ]);
  }
);

test.skipIf(skipped)(
  "(q) after a compaction, a 503, a recovery to an empty window and a list: the failure line once, nothing for the recovery, the list after the last message",
  async () => {
    const item = answer("ask_q", "Read it once Dispatch is back.", 1);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { prompt: "Second question." },
      { compact: true },
      { prompt: "Third question." },
      { prompt: "Fourth question." },
      { route: { kind: "error", status: 503 } },
      { prompt: "Fifth question." },
      { prompt: "Sixth question." },
      { route: { kind: "list", items: [] } },
      { prompt: "Seventh question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Eighth question." },
    ]);

    expect(session.turns).toHaveLength(8);
    const turns = session.turns.slice(2);
    const messages = turns.map(messagesOf);
    expect(JSON.stringify(messages[0])).not.toContain("First question.");
    expect(JSON.stringify(messages[0])).toContain(session.summary);
    expectPrefixes(turns);
    const lists = turns.map(listsOf);
    expect(lists.map((sent) => sent.length)).toEqual([0, 0, 1, 1, 1, 2]);
    const [failure] = lists[2] ?? [];
    if (failure === undefined) throw new Error("the first failed read's request carries nothing");
    expect(failure.index).toBe((messages[2]?.length ?? 0) - 1);
    expect(lists[3]).toEqual([failure]);
    expect(lists[4]).toEqual([failure]);
    expect(textOf(messages[3]?.at(-1))).toBe("Sixth question.");
    expect(textOf(messages[4]?.at(-1))).toBe("Seventh question.");
    expect(lists[5]?.[0]).toEqual(failure);
    expect(lists[5]?.[1]?.index).toBe((messages[5]?.length ?? 0) - 1);

    console.log(`(q) the failure line: ${failure.text}`);
    expect(failure.text).toStartWith(FAILURE_MARKER);
    expect(failure.text).toEndWith("); run `dispatch answers`.]");
    expect(lists[5]?.[1]?.text).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );

    const cached = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { route: { kind: "hang" } },
      { prompt: "Second question." },
    ]);
    const [read, held, ...rest] = cached.turns;
    if (read === undefined || held === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    expectPrefixes([read, held]);
    expect(listsOf(read)).toHaveLength(1);
    expect(listsOf(held)).toEqual(listsOf(read));
    expect(textOf(messagesOf(held).at(-1))).toBe("Second question.");
    expect(listsOf(read)[0]?.text).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );
  }
);
