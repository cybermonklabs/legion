import { afterEach, expect, test } from "bun:test";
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

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** The list a request appends when an item of the newest list sent was withdrawn and the read
 *  has no list to give: its first block. */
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
    // N+1 begins with every message of N, N's list included, so a change appends a list after
    // N+1's last message rather than move or edit the one N sent, which stays right after the
    // message it followed.
    expectPrefixes([n, next]);
    const [placed] = listsOf(n);
    if (placed === undefined) throw new Error("request N carries no list");
    expect(placed.index).toBe(messagesOf(n).length - 1);
    const lists = listsOf(next);
    expect(lists.map(({ index }) => index)).toEqual([placed.index, messagesOf(next).length - 1]);
    expect(textOf(messagesOf(next)[placed.index - 1])).toBe("First question.");
    // Neither list carries a cache anchor.
    for (const { index } of lists) {
      expect(messagesOf(next)[index]).toMatchObject({ role: "user" });
      expect(JSON.stringify(messagesOf(next)[index])).not.toContain("cache_control");
    }
    // Each list shows a new item, so each went after its request's last message, and they differ.
    const olderList = sentList(renderSessionAnswers([older], { now: Date.now() }).text);
    expect(lastListOf(n)).toBe(olderList);
    expect(lists.map(({ text }) => text)).toEqual([
      olderList,
      `${renderSessionAnswers([newer], { now: Date.now() }).text}\n${UPDATE}`,
    ]);
    // N's messages through its last cache_control-bearing one are N+1's first, the same content
    // once the anchors are set aside (`bare`), as in (o): that is the prefix N+1 reads from the
    // cache. The anchor itself need not come back. The pinned build sends a per-call message that
    // repeats at its place in the request before as history (`RepeatedPerCallMessages`,
    // packages/agent/src/repeated-per-call-messages.ts at the pinned tag), so N's list no longer
    // holds N+1's anchor on "First question.", and N+1 anchors its own last message. Measured
    // through the model gateway on 2026-11-25 with claude-sonnet-5-5 and claude-opus-5-5, in this
    // test's shapes: N+1 read every token N wrote at N's anchor (9,976 of 9,976 and 9,977 of 9,977)
    // with "First question." sent as a string and no anchor, as it did with the anchor kept; with
    // one character of "First question." changed it read 0.
    const messages = messagesOf(n);
    const anchor = messages.findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThanOrEqual(0);
    expect(anchor).toBeLessThan(messages.length - 1);
    const cached = bare(messages.slice(0, anchor + 1));
    const kept = messagesOf(next).slice(0, anchor + 1);
    expect(bare(kept)).toBe(cached);
    // The control: the same comparison fails for a prefix one character away, as the provider's
    // cache did in the measurement above, so setting the anchors aside cannot pass a broken prefix.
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

// A list that shows nothing new is no new turn: on the turns after the one it first went on, it
// stays right after the message it followed there, each request ends with its own last message,
// and the list's bytes are inside the prefix the next request reads from the cache.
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
    // Turn 2's messages through its last cache anchor, which comes after the list, are turn 3's
    // first, the same content once the anchors are set aside (`bare`).
    const anchor = messagesOf(second).findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThan(listAt(second));
    expect(bare(messagesOf(third).slice(0, anchor + 1))).toBe(
      bare(messagesOf(second).slice(0, anchor + 1))
    );
  }
);

// What people wrote reaches a request without changing a byte an earlier request sent: every
// answers message a request carried stays where it went, with its bytes, and a change goes after
// the last message as a list of its own, with the sentence saying the newest list is the current
// one. Each case checks the prefix and the places first, and the texts after, so a build that
// moves or takes out a list sent fails on the bytes at that list's place.
test.skipIf(skipped)(
  "(p) after a compaction, a new answer, an edit and two retractions each go after the last message, and every request begins with the one before it",
  async () => {
    const first = answer("ask_p1", "Take the first way.", 3);
    const second = answer("ask_p2", "Keep the old flag too.", 2);
    // The first answer changed by its author: Dispatch keeps its id and time and stamps the edit.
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
      // Each retraction leaves the read while the answer's time is inside the window.
      { route: { kind: "list", items: [second] } },
      { prompt: "Eighth question." },
      { route: { kind: "list", items: [] } },
      { prompt: "Ninth question." },
      { prompt: "Tenth question." },
    ]);

    expect(session.turns).toHaveLength(10);
    // The turns after the compaction, which summarized the message the first list followed.
    const turns = session.turns.slice(3);
    const messages = turns.map(messagesOf);
    expect(JSON.stringify(messages[0])).not.toContain("First question.");
    expect(JSON.stringify(messages[0])).toContain(session.summary);
    expectPrefixes(turns);
    // The fourth question's request ends with a list and the fifth's with its prompt; each change
    // adds one list after the last message; the turn with no change adds none.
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

// The model reads that a read failed only when the read has no list to give: the failure line,
// appended once and kept as a list is. A recovery to an empty window has nothing new to say, and a
// failed read that gives the cached list with the same items keeps the list sent.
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
    // The first failed read, with nothing cached that renders, puts the failure line after the
    // last message; the second failure and the recovery to an empty window add nothing and end
    // with their prompts; the list goes after the last message, the failure line kept at its place.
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
    // The failure line alone, with no sentence after it.
    expect(failure.text).toEndWith("); run `dispatch answers`.]");
    expect(lists[5]?.[1]?.text).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );

    // A failed read that gives the cached list, with the same item, keeps the list sent where it
    // went, with its bytes, and adds nothing.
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
