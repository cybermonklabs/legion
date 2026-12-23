import { afterEach, expect, test } from "bun:test";
import type { SessionAnswer } from "@legion/contracts";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import {
  answer,
  carriesList,
  createSessionAnswersFixture,
  delegating,
  isMainTurn,
  isSubagentTurn,
  lastListOf,
  listOf,
  MINUTE,
  messagesOf,
  REPLACES,
  type Seen,
  sentList,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

test.skipIf(skipped)(
  "(a) a person's answer that appears after turn 1 is in turn 2, word for word",
  async () => {
    const item = answer("ask_a", 'Go the *second* way.\nKeep `retry` at 3, and say "done".', 2);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Second question." },
    ]);

    const [first, second, ...rest] = session.turns;
    expect(rest).toEqual([]);
    expect(carriesList(first as Seen)).toBe(false);
    // Compared after JSON parsing: the text the model reads, not its escaped bytes.
    const list = lastListOf(second as Seen);
    expect(list).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
    expect(list).toContain(item.text);
  }
);

test.skipIf(skipped)(
  "(b) an answer that appears after a manual compaction is in the next turn",
  async () => {
    const item = answer("ask_b", "Compaction or not, ship it.", 1);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { prompt: "Second question." },
      { compact: true },
      { route: { kind: "list", items: [item] } },
      { prompt: "Third question." },
    ]);

    const [first, second, third, ...rest] = session.turns;
    expect(rest).toEqual([]);
    expect(carriesList(first as Seen)).toBe(false);
    expect(carriesList(second as Seen)).toBe(false);
    // The third turn is sent over the compacted history, with the list as its last message.
    const third_ = JSON.stringify(messagesOf(third as Seen));
    expect(third_).not.toContain("First question.");
    expect(third_).toContain(session.summary);
    expect(listOf(third as Seen)).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );
  }
);

test.skipIf(skipped)("(c) a task subagent does not receive its parent's answers", async () => {
  const item = answer("ask_c", "The parent alone should hear this.", 1);
  const { reply, subagent } = delegating("Delegate it.");
  const session = await runSession(
    binary(),
    [
      { prompt: "First question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Delegate it." },
    ],
    { reply, until: subagent }
  );

  const parent = session.turns.find((request) => isMainTurn(request) && carriesList(request));
  if (parent === undefined) throw new Error("the parent sent no Messages request");
  expect(listOf(parent)).toContain(item.text);
  const first = session.turns.find(isSubagentTurn);
  if (first === undefined) throw new Error("the subagent sent no Messages request");
  expect(carriesList(first)).toBe(false);
  expect(JSON.stringify(messagesOf(first))).not.toContain(item.text);
});

test.skipIf(skipped)(
  "(d) an answer, a reply to its comment, a comment on its document and a message to it are each in the list word for word",
  async () => {
    const items: SessionAnswer[] = [
      answer("ask_d", "Answer: use the **new** schema.", 1),
      {
        kind: "comment",
        relation: "replied_in_a_comment_thread",
        id: "comment_reply",
        at: new Date(Date.now() - 2 * MINUTE).toISOString(),
        author: { kind: "user", id: "bob" },
        text: "Reply: that paragraph is wrong;\n- fix the date\n- keep the link",
        owner: { issue: { key: "LEGION-1", title: "The work" } },
        ref: "dispatch://LEGION-1/comment/comment_reply",
        href: "/issues/LEGION-1#comment-comment_reply",
      },
      {
        kind: "comment",
        relation: "commented_on_a_document",
        id: "comment_doc",
        at: new Date(Date.now() - 3 * MINUTE).toISOString(),
        author: { kind: "user", id: "carol" },
        text: "Document comment: the table needs a total row.",
        owner: { document: { project: "LEGION", slug: "runbook", name: "Runbook" } },
        ref: "dispatch://LEGION/artifact/runbook/comment/comment_doc",
        href: "/projects/LEGION/documents/runbook#comment-comment_doc",
      },
      {
        kind: "message",
        relation: "sent_you_a_message",
        id: "message_1",
        at: new Date(Date.now() - 4 * MINUTE).toISOString(),
        author: { kind: "user", id: "dave" },
        text: "Message: pause after the migration — I'll check the numbers.",
        owner: null,
        ref: null,
        href: "/agents/session/live",
      },
    ];
    const session = await runSession(binary(), [
      { route: { kind: "list", items } },
      { prompt: "First question." },
    ]);

    const [first, ...rest] = session.turns;
    expect(rest).toEqual([]);
    const list = listOf(first as Seen);
    expect(list).toBe(sentList(renderSessionAnswers(items, { now: Date.now() }).text));
    for (const item of items) expect(list).toContain(item.text);
  }
);

test.skipIf(skipped)(
  "(e) twelve items past 8,000 characters: the newest prefix and the left-out line with its count",
  async () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      answer(
        `ask_e${index}`,
        `Item ${index}: ${"word ".repeat(180)}end of item ${index}.`,
        index + 1
      )
    );
    expect(items.reduce((sum, item) => sum + item.text.length, 0)).toBeGreaterThan(8_000);
    const session = await runSession(binary(), [
      { route: { kind: "list", items } },
      { prompt: "First question." },
    ]);

    const carried = listOf(session.turns[0] as Seen);
    // The cap is the list's, the first block's: the sentence comes after the list.
    expect(carried.endsWith(`\n${REPLACES}`)).toBe(true);
    const list = carried.slice(0, -`\n${REPLACES}`.length);
    expect(list.length).toBeLessThan(8_000);
    // Shown items are the newest, a strict prefix: the first left out ends the list.
    const shown = items.map((item) => list.includes(item.text));
    const count = shown.indexOf(false);
    expect(count).toBeGreaterThan(0);
    expect(shown.slice(count).every((included) => !included)).toBe(true);
    const leftOut = items.length - count;
    expect(
      list.endsWith(
        `\n\n${leftOut} older items left out to stay under 8,000 characters: run \`dispatch answers\` to read every one in full.`
      )
    ).toBe(true);
    expect(carried).toBe(sentList(renderSessionAnswers(items, { now: Date.now() }).text));
  }
);

test.skipIf(skipped)(
  "(g) a Dispatch with no answers route: no line on the request, and no answers request on the next turn",
  async () => {
    const session = await runSession(binary(), [
      { route: { kind: "missing" } },
      { prompt: "First question." },
      { prompt: "Second question." },
    ]);

    const [first, second, ...rest] = session.turns;
    expect(rest).toEqual([]);
    // `dispatch answers` fails against that Dispatch too, so neither request names it.
    for (const turn of [first as Seen, second as Seen]) {
      expect(carriesList(turn)).toBe(false);
      expect(JSON.stringify(messagesOf(turn))).not.toContain("dispatch answers");
    }
    expect(textOf(messagesOf(first as Seen).at(-1))).toContain("First question.");
    expect(textOf(messagesOf(second as Seen).at(-1))).toContain("Second question.");
    expect(session.answers).toHaveLength(1);
    expect((session.answers[0] as Seen).index).toBeLessThan((first as Seen).index);
  }
);
