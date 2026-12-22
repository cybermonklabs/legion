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

/** The answers request whose read a Messages request waited on: the last one before it. */
function answersBefore(seen: readonly Seen[], request: Seen): Seen {
  const before = seen.filter(
    (other) => other.path.endsWith("/answers") && other.index < request.index
  );
  const last = before.at(-1);
  if (last === undefined) throw new Error("no answers request came before the Messages request");
  return last;
}

/** How long the session says it waited on Dispatch before it gave up, read off the failure line
 *  or the cached list's reason a request carries, or the warning it logged for a read the kept
 *  bytes hide (`hiddenFailure`): the product's own record of the deadline it armed (`Dispatch did
 *  not answer within N ms`). */
function deadlineNamed(text: string): number {
  const named = /Dispatch did not answer within (\d+) ms/.exec(text);
  if (named?.[1] === undefined) throw new Error(`the request names no deadline:\n${text}`);
  return Number(named[1]);
}

/** The warning the extension logged when a request kept the answers messages sent over a read
 *  that failed (`readFailed`). The extension logs it once per failure episode, which runs until a
 *  read answers, so the session's log holds exactly one. */
async function hiddenFailure(home: string): Promise<string> {
  const warned = await logged(home, "envoy: people's answers could not be read");
  expect(warned).toHaveLength(1);
  return warned[0] as string;
}

// A Dispatch that never answers holds no request past the session's own deadline. The route holds
// every answers request until the case ends, so a Messages request that reaches the stand-in at all
// went out while the read it waited on was still held, which only the session's own deadline ends:
// that is the order of events each case reads. How long the session waited is its own record: the
// failure line, the cached list's reason, or, where a request keeps the bytes placed before over
// the failed read, the warning the session logs for that read, names the deadline it armed
// (`SESSION_ANSWERS_DEADLINE_MS`), which is under the second the row allows. No clock of this
// test's decides it, so a slow scheduling moment on the pod has nothing to move. Each case is a
// session of its own.
test.skipIf(skipped)(
  "(f) a stalled answers route holds no top-level request for a second and is not read by a subagent",
  async () => {
    const deadline = `Dispatch did not answer within ${SESSION_ANSWERS_DEADLINE_MS} ms`;
    /** The request went out while the answers read it waited on was still held, which the route
     *  lets go of only once the case ends, and the session's record of that read (`record`) names
     *  the deadline the session waited, under a second. The wait itself is the session's own
     *  record of each wait it armed (R4: the bound the session chose and what ended it, read
     *  across the process boundary, not a clock): each was armed for under a second, and exactly
     *  one ended at its deadline. Once one has, the read is overdue, and every later request of
     *  the session answers at once without arming a wait (`readSessionAnswers`), so a request
     *  that waited twice, or a wait armed longer than the line it writes, shows here whatever the
     *  line says. */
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

    // Turn 1, with no list ever read: the failure line.
    const cold = await runSession(
      binary(),
      [{ route: { kind: "hang" } }, { prompt: "First question." }],
      { warm: true }
    );
    const [coldFirst] = cold.turns;
    if (coldFirst === undefined) throw new Error("no turn 1");
    expect(listOf(coldFirst)).toBe(sessionAnswersFailureLine(deadline));
    heldNoLonger(cold, coldFirst, listOf(coldFirst));

    // Turn 2 after a good read: the read hangs and answers from the cache, which shows the same
    // item, so the list keeps the place turn 1 gave it and the bytes it was placed with, not the
    // cached read's header (`As read at …; this read failed: …`), whose changed bytes would cost
    // the request behind them a prompt-cache miss.
    const item = answer("ask_f", "Read before Dispatch hung.", 1);
    const cached = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { route: { kind: "hang" } },
        { prompt: "Second question." },
      ],
      { warm: true }
    );
    const [cachedFirst, cachedSecond] = cached.turns;
    if (cachedFirst === undefined || cachedSecond === undefined) throw new Error("no turn 2");
    const placed = listOf(cachedFirst);
    expect(placed).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
    expect(listOf(cachedSecond)).toBe(placed);
    expect(textOf(messagesOf(cachedSecond).at(-1))).toBe("Second question.");
    // Turn 2 sends turn 1's bytes again, which name no deadline, so the deadline the session
    // waited is read from its own record of the read those bytes hide: the warning the extension
    // logs for it (`readFailed`), which gives that read's reason.
    heldNoLonger(cached, cachedSecond, await hiddenFailure(cached.home));

    // The subagent does not start an answers read even when the route hangs.
    const { reply, subagent } = delegating("Delegate it.", (setRoute) =>
      setRoute({ kind: "hang" })
    );
    const sub = await runSession(
      binary(),
      [{ route: { kind: "list", items: [item] } }, { prompt: "Delegate it." }],
      { reply, until: subagent, config: ["async:", "  enabled: false"], warm: true }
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
