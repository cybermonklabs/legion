import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { CodexHost } from "./host-records-codex-host";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { record, until } from "./host-records-runtime";
import { BEGAN, damaged, ENDED } from "./host-records-unanswered-records";

const TOLD_WITHIN_MS = 150_000;
const STAYS_IDLE_MS = 20_000;
/** From here on the second notice was there in time for the turn of the message that waited. */
const CLEARLY_EARLIER_MS = 2_000;
const SETTLES_MS = 5_000;

const times = (text: string, words: string): number => text.split(words).length - 1;

function toolCalls(host: CodexHost): number {
  return host
    .rollouts()
    .flatMap(({ rows }) => rows)
    .filter(({ row }) => String(row.payload?.type ?? "").endsWith("_call")).length;
}

function turnsBegun(host: CodexHost): number {
  return host
    .rollouts()
    .flatMap(({ rows }) => rows)
    .filter(({ row }) => row.type === "event_msg" && row.payload?.type === "task_started").length;
}

/**
 * An idle agent reads that its records give no answer, and that they answer again, in its next turn, though that turn
 * calls no tool. Each notice shows once and starts no turn of its own. Of the notice that they give no answer, this
 * holds whether a prompt or a tool call comes first. The mail that waits here is another agent's.
 */
export async function noticeWithoutATool(
  scenarios: CodexScenarios,
  host: CodexHost
): Promise<void> {
  const { model, relay } = scenarios;
  const session = scenarios.recordsOf(host);
  const shows = async (words: string): Promise<number> =>
    times((await session.rows()).join("\n"), words);
  /** How many entries of the conversation hold a message's words. One card can hold them more than once. */
  const cards = async (words: string): Promise<number> =>
    (await session.rows()).filter((text) => text.includes(words)).length;
  /** What the model was asked in this conversation. Codex asks it for a title in a thread of its own. */
  const asked = () => model.requests.filter(({ thread }) => thread === host.thread);
  const note = (step: string, facts: object = {}): void =>
    record(join(host.dir, "notice-without-a-tool.jsonl"), { at: Date.now(), step, ...facts });

  const turnWithoutATool = async (label: string): Promise<string> => {
    const words = session.tag(label);
    const from = asked().length;
    const calls = toolCalls(host);
    const turns = turnsBegun(host);
    await host.prompt(words);
    await Bun.sleep(SETTLES_MS);
    await host.idle();
    assert.equal(turnsBegun(host), turns + 1, `Another turn began with or after the turn ${label}`);
    const read = asked()
      .slice(from)
      .filter(({ latest }) => latest.includes(words));
    assert(read.length > 0, `The model got no request for the turn ${label}`);
    assert.equal(toolCalls(host), calls, `The turn ${label} called a tool, so it proves nothing`);
    const last = read.at(-1)!.whole;
    note(label, {
      requests: read.length,
      began: times(last, BEGAN),
      ended: times(last, ENDED),
      shownBegan: await shows(BEGAN),
      shownEnded: await shows(ENDED),
      waiting: { began: times(host.waitingItems(), BEGAN), ended: times(host.waitingItems(), ENDED) },
    });
    return last;
  };

  const toldThatItEnded = (count: number) =>
    until(
      "the notice that the records answer again",
      async () =>
        times(host.waitingItems(), ENDED) + (await shows(ENDED)) >= count ? true : undefined,
      60_000
    );

  /** A turn that runs, and calls a tool once it is let go. */
  const heldBeforeATool = async (): Promise<() => Promise<string>> => {
    const words = session.tag("held-before-a-tool");
    const calls = toolCalls(host);
    const turns = turnsBegun(host);
    model.hold(words);
    await host.type(`${words} HOST-RECORDS-TOOL:${randomUUID()}:1`);
    await until("the held turn to reach the model", () =>
      model.requests.some(({ latest }) => latest.includes(words)) ? true : undefined
    );
    return async () => {
      model.release(words);
      await until("the turn to call its tool", () =>
        toolCalls(host) > calls ? true : undefined
      );
      await host.idle();
      await Bun.sleep(STAYS_IDLE_MS);
      await host.idle();
      assert.equal(turnsBegun(host), turns + 1, "The notice started a turn after the tool call");
      const last = asked().findLast(({ latest }) => latest.includes(words));
      assert(last, "The model got no request for the held turn");
      return last.whole;
    };
  };

  const outage = async (label: string) => {
    assert.equal(times(host.waitingItems(), BEGAN), 0, "An earlier notice still waits");
    const withheld = await damaged(session, old);
    const words = session.tag(label);
    await relay.publish(host.id, words);
    const turns = asked().length;
    await until(
      `the notice about the records to wait for the agent: ${label}`,
      () => (host.waitingItems().includes(BEGAN) ? true : undefined),
      TOLD_WITHIN_MS
    );
    await Bun.sleep(STAYS_IDLE_MS);
    assert.equal(asked().length, turns, "The notice about the records started a turn");
    return { words, withheld };
  };

  const repaired = async (
    { words, withheld }: Awaited<ReturnType<typeof outage>>,
    ended: number
  ) => {
    assert.equal(await cards(words), 0, "A message showed while the records gave no answer");
    const from = asked().length;
    const turns = turnsBegun(host);
    let endedAt: number | undefined;
    withheld.giveBack();
    await until(
      "the message that waited for the records to be settled",
      () => {
        if (host.waitingItems().includes(ENDED)) endedAt ??= Date.now();
        return relay.answered(host.id, words);
      },
      180_000
    );
    await host.idle();
    await toldThatItEnded(ended);
    await Bun.sleep(STAYS_IDLE_MS);
    await host.idle();
    assert.equal(await cards(words), 1, "The message that waited for the records did not show once");
    const others = asked()
      .slice(from)
      .filter(({ latest }) => !latest.includes(words));
    assert.deepEqual(
      others.map(({ latest }) => latest.slice(0, 200)),
      [],
      "The notice that the records answer again started a turn"
    );
    assert.equal(turnsBegun(host), turns + 1, "More than the waiting message started a turn");
    const own = asked()
      .slice(from)
      .filter(({ latest }) => latest.includes(words));
    assert(own.length > 0, "The model got no request for the message that waited");
    const inItsTurn = times(own.at(-1)!.whole, ENDED);
    const earlierMs = endedAt === undefined ? undefined : own[0]!.at - endedAt;
    note("the message that waited", { ended, inItsTurn, earlierMs });
    if (earlierMs !== undefined && earlierMs > CLEARLY_EARLIER_MS)
      assert.equal(
        inItsTurn,
        ended,
        "The second notice waited before the message's turn began, and that turn did not show it"
      );
  };

  const old = await session.handle("before");

  const first = await outage("waits-for-the-records");
  assert.equal(await shows(BEGAN), 0, "The agent had the notice before its next turn");
  const read = await turnWithoutATool("calls-no-tool");
  assert.equal(
    times(read, BEGAN),
    1,
    "The next turn called no tool, and the model did not get the notice once that the records do not answer"
  );
  assert.equal(await shows(BEGAN), 1, "The conversation does not hold the notice once");
  assert.equal(await cards(first.words), 0, "A message showed while the records gave no answer");
  await turnWithoutATool("calls-no-tool-again");
  await session.agentReads();
  assert.equal(await shows(BEGAN), 1, "A later turn showed the same notice again");
  await host.capture("told-without-a-tool");

  await repaired(first, 1);
  assert.equal(
    times(await turnWithoutATool("after-the-repair"), ENDED),
    1,
    "The next turn called no tool, and the model did not get the notice once that the records answer again"
  );
  assert.equal(
    await shows(ENDED),
    1,
    "No turn called a tool, and the agent was not told once that the records answer again"
  );
  await session.agentReads();
  assert.equal(await shows(ENDED), 1, "A later tool call showed the second notice again");

  const letGo = await heldBeforeATool();
  const second = await outage("waits-for-the-records-again");
  assert.equal(await shows(BEGAN), 1, "The second notice showed before the running turn called a tool");
  assert.equal(
    times(await letGo(), BEGAN),
    2,
    "The model did not get the notice of the second outage after its tool call"
  );
  assert.equal(await shows(BEGAN), 2, "A tool call did not show the notice of the second outage once");
  await turnWithoutATool("after-the-tool-call");
  assert.equal(await shows(BEGAN), 2, "A prompt showed again what a tool call had shown");
  await repaired(second, 2);
  assert.equal(
    times(await turnWithoutATool("after-the-second-repair"), ENDED),
    2,
    "The model did not get the notice once that the second outage has ended"
  );
  assert.equal(await shows(ENDED), 2, "The agent was not told once that the second outage has ended");
  await relay.done(await relay.redeliver(old.delivery));
  await session.agentReads();
  assert.equal(await cards(old.words), 1, "The handled message showed again");
  assert.deepEqual(
    {
      began: await shows(BEGAN),
      ended: await shows(ENDED),
      first: await cards(first.words),
      second: await cards(second.words),
    },
    { began: 2, ended: 2, first: 1, second: 1 },
    "After one more tool call, a notice or a message does not show exactly once for each outage"
  );
  await host.capture("told-twice-in-two-outages");
}
