import { afterEach, expect, test } from "bun:test";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import { observeAction } from "@legion/test-fixtures/action-observation";
import {
  answer,
  carriesList,
  createSessionAnswersFixture,
  isRemoteCompaction,
  listOf,
  messagesOf,
  type Seen,
  sentList,
  textOf,
  withoutList,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** This file as a timing driver names its rows, from the repository's root. A timed case hands
 * `observeAction` its own title, the full name the driver selects it by, and its `runSession`,
 * whose record it asserts on once the action's time is recorded. */
const THIS_FILE = "packages/pi-envoy/extensions/session-answers-compaction-omp.test.ts";

function shapeOf(messages: readonly unknown[]): [unknown, string][] {
  return messages.map((message) => [
    typeof message === "object" && message !== null && "role" in message ? message.role : null,
    textOf(message),
  ]);
}

test.skipIf(skipped)(
  "(k) a remote compaction's request ends at its cut with no list, and the turn after it carries the list",
  async () => {
    const item = answer("ask_k", "Compact it remotely.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { prompt: "Second question." },
        { prompt: "Third question." },
        { compact: true },
        { prompt: "Fourth question." },
      ],
      {
        methodOrder: "[remote, soft]",
        model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
      }
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [, , third, fourth, ...rest] = session.turns;
    if (third === undefined || fourth === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toBe("Third question.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(third)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(third)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(m) a remote compaction cut right after a delivered message ends at it with no list, and keeps no message past it",
  async () => {
    const item = answer("ask_m", "Compact after the delivery.", 1);
    const ompBinary = binary();
    const session = await observeAction(
      {
        file: THIS_FILE,
        name: "(m) a remote compaction cut right after a delivered message ends at it with no list, and keeps no message past it",
      },
      () =>
        runSession(
          ompBinary,
          [
            { route: { kind: "list", items: [item] } },
            { prompt: "First question." },
            { prompt: "Second question." },
            { deliver: "ENVOY-DELIVERY: CI finished." },
            { compact: true },
            { prompt: "Fourth question." },
          ],
          {
            methodOrder: "[remote, soft]",
            model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
          }
        )
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [, , delivered, fourth, ...rest] = session.turns;
    if (delivered === undefined || fourth === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toContain("ENVOY-DELIVERY: CI finished.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(delivered)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(delivered)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(n) a remote compaction that keeps no tail carries no list, and the turn after it carries the list",
  async () => {
    const item = answer("ask_n", "Compact it all.", 1);
    const ompBinary = binary();
    const session = await observeAction(
      {
        file: THIS_FILE,
        name: "(n) a remote compaction that keeps no tail carries no list, and the turn after it carries the list",
      },
      () =>
        runSession(
          ompBinary,
          [
            { route: { kind: "list", items: [item] } },
            { prompt: "First question." },
            { deliver: "QUIET-ONE: a notice.", quiet: true },
            { deliver: "QUIET-TWO: another notice.", quiet: true },
            { compact: true },
            { prompt: "Second question." },
          ],
          {
            methodOrder: "[remote, soft]",
            model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
          }
        )
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [first, second, ...rest] = session.turns;
    if (first === undefined || second === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toContain("QUIET-TWO: another notice.");
    expect(JSON.stringify(compacted)).toContain("QUIET-ONE: a notice.");
    expect(JSON.stringify(compacted)).toContain("First question.");
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(first)).toBe(expected);
    expect(listOf(second)).toBe(expected);
  }
);
