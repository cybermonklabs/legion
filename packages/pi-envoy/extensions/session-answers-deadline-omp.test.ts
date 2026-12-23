import { afterEach, expect, test } from "bun:test";
import {
  renderSessionAnswers,
  SESSION_ANSWERS_DEADLINE_MS,
  sessionAnswersFailureLine,
} from "@legion/envoy-client/session-answers";
import {
  type AnswersWait,
  answer,
  carriesList,
  createSessionAnswersFixture,
  delegating,
  isSubagentTurn,
  listOf,
  logged,
  messagesOf,
  type Seen,
  sentList,
  textOf,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

function answersBefore(seen: readonly Seen[], request: Seen): Seen {
  const before = seen.filter(
    (other) => other.path.endsWith("/answers") && other.index < request.index
  );
  const last = before.at(-1);
  if (last === undefined) throw new Error("no answers request came before the Messages request");
  return last;
}

function deadlineNamed(text: string): number {
  const named = /Dispatch did not answer within (\d+) ms/.exec(text);
  if (named?.[1] === undefined) throw new Error(`the request names no deadline:\n${text}`);
  return Number(named[1]);
}

async function hiddenFailure(home: string): Promise<string> {
  const warned = await logged(home, "envoy: people's answers could not be read");
  expect(warned).toHaveLength(1);
  return warned[0] as string;
}

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(f) a stalled answers route holds no top-level request for a second and is not read by a subagent",
  async () => {
    const deadline = `Dispatch did not answer within ${SESSION_ANSWERS_DEADLINE_MS} ms`;
    const heldNoLonger = (
      session: { readonly seen: Seen[]; readonly waits: readonly AnswersWait[] },
      request: Seen,
      record: string
    ): void => {
      expect(answersBefore(session.seen, request).answeredAfter).toBeUndefined();
      expect(deadlineNamed(record)).toBeLessThan(1_000);
      expect(session.waits.filter((wait) => wait.endedBy === "deadline")).toHaveLength(1);
      for (const wait of session.waits) expect(wait.armedMs).toBeLessThan(1_000);
    };

    const cold = await runSession(binary(), [
      { route: { kind: "hang" } },
      { prompt: "First question." },
    ]);
    const [coldFirst] = cold.turns;
    if (coldFirst === undefined) throw new Error("no turn 1");
    expect(listOf(coldFirst)).toBe(sessionAnswersFailureLine(deadline));
    heldNoLonger(cold, coldFirst, listOf(coldFirst));
    // Dispose before starting the next session so it can seed its extension parse cache.
    await dispose();

    const item = answer("ask_f", "Read before Dispatch hung.", 1);
    const cached = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { route: { kind: "hang" } },
      { prompt: "Second question." },
    ]);
    const [cachedFirst, cachedSecond] = cached.turns;
    if (cachedFirst === undefined || cachedSecond === undefined) throw new Error("no turn 2");
    const placed = listOf(cachedFirst);
    expect(placed).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
    expect(listOf(cachedSecond)).toBe(placed);
    expect(textOf(messagesOf(cachedSecond).at(-1))).toBe("Second question.");
    heldNoLonger(cached, cachedSecond, await hiddenFailure(cached.home));
    await dispose();

    const { reply, subagent } = delegating("Delegate it.", (setRoute) =>
      setRoute({ kind: "hang" })
    );
    const sub = await runSession(
      binary(),
      [{ route: { kind: "list", items: [item] } }, { prompt: "Delegate it." }],
      { reply, until: subagent, config: ["async:", "  enabled: false"] }
    );
    const subFirst = sub.turns.find(isSubagentTurn);
    if (subFirst === undefined) throw new Error("the subagent sent no Messages request");
    const parent = sub.turns.find((request) => !isSubagentTurn(request));
    if (parent === undefined) throw new Error("the parent sent no Messages request");
    expect(
      sub.answers.filter(
        (request) => request.index > parent.index && request.index < subFirst.index
      )
    ).toHaveLength(0);
    expect(carriesList(subFirst)).toBe(false);
  }
);
