import { afterEach, expect, test } from "bun:test";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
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

/** A request's messages as role and text, cache anchors aside. */
function shapeOf(messages: readonly unknown[]): [unknown, string][] {
  return messages.map((message) => [
    typeof message === "object" && message !== null && "role" in message ? message.role : null,
    textOf(message),
  ]);
}

// Anthropic remote compaction (`buildLiveProviderContext`) converts the conversation up to its cut,
// counts the result, and keeps that many messages of the whole conversation's conversion:
//   const ve = (await this.convertMessagesToLlm(Se, ce, pe)).length;
//   const Re = await this.agent.buildSideRequestContext(await this.convertMessagesToLlm([...Se, ...le], ce, pe));
//   ... return { ...Re, messages: Re.messages.slice(0, Le) };
// A list on the first conversion would make the request keep the first message past the cut. The
// binary runs it for a model with `compat.supportsServerCompaction` that it takes for a
// first-party endpoint (`i4`): `if (e.compat.bedrockMessagesApi === true && (jre(r) || r ===
// _f(e.baseUrl))) return true;`, so the stand-in model sets both, and its compaction request is
// the Messages request that carries `compaction`. The stand-in answers it with no compaction
// block, so the binary goes on to summarize locally, as on a failed remote compaction.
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
    // The cut falls between the third question and its answer: the compaction request is the third
    // turn's request without its list, message for message, and carries none.
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toBe("Third question.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(third)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(third)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

// The same compaction with its cut right after a delivered message, which is what every Envoy
// delivery with `triggerTurn` is: the branch holds it as a `custom_message` entry, and the
// compaction's conversion makes of it `{role: "custom", ..., timestamp: new Date(s).getTime()}`
// (`yu`). The cut search (`qge`) cuts where the role changes between assistant and not, so with
// the newest turn kept the cut comes between the delivery and its reply.
test.skipIf(skipped)(
  "(m) a remote compaction cut right after a delivered message ends at it with no list, and keeps no message past it",
  async () => {
    const item = answer("ask_m", "Compact after the delivery.", 1);
    const session = await runSession(
      binary(),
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
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [, , delivered, fourth, ...rest] = session.turns;
    if (delivered === undefined || fourth === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    // The delivery's turn ends at the delivery, then its list; the compaction request is that
    // turn's request without its list, message for message: nothing of the reply after the cut.
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toContain("ENVOY-DELIVERY: CI finished.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(delivered)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(delivered)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

// A remote compaction that keeps no tail: two delivered messages with no turn after a turn, the
// newest kept, and no role change from assistant to not past the cut, so `qge` returns the whole
// conversation's length and `buildLiveProviderContext` gets an empty tail. Its two conversions,
// `convert(Se)` and `convert([...Se, ...[]])`, then hold the same messages, both ending at the
// branch's last message, while the session compacts (`isCompacting`, the manual compaction's
// controller set).
test.skipIf(skipped)(
  "(n) a remote compaction that keeps no tail carries no list, and the turn after it carries the list",
  async () => {
    const item = answer("ask_n", "Compact it all.", 1);
    const session = await runSession(
      binary(),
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
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [first, second, ...rest] = session.turns;
    if (first === undefined || second === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    // The whole conversation, ending at the newest delivered message, with no list.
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
