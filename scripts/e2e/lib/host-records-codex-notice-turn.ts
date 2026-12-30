import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { CodexHost } from "./host-records-codex-host";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { record, until } from "./host-records-runtime";
import { BEGAN, damaged, ENDED } from "./host-records-unanswered-records";

const TOLD_WITHIN_MS = 150_000;
const STAYS_IDLE_MS = 10_000;

const times = (text: string, words: string): number => text.split(words).length - 1;

function toolCalls(host: CodexHost): number {
  return host
    .rollouts()
    .flatMap(({ rows }) => rows)
    .filter(({ row }) => String(row.payload?.type ?? "").endsWith("_call")).length;
}

/**
 * An idle agent reads that its records give no answer, and that they answer again, in its next turn, though that turn
 * calls no tool. Each notice shows once, whether a prompt or a tool call comes first, and starts no turn of its own.
 */
export async function noticeWithoutATool(
  scenarios: CodexScenarios,
  host: CodexHost
): Promise<void> {
  const { model, relay } = scenarios;
  const session = scenarios.recordsOf(host);
  const shows = async (words: string): Promise<number> =>
    (await session.rows()).filter((text) => text.includes(words)).length;
  const note = (step: string, facts: object = {}): void =>
    record(join(host.dir, "notice-without-a-tool.jsonl"), { at: Date.now(), step, ...facts });

  const turnWithoutATool = async (label: string): Promise<string> => {
    const words = session.tag(label);
    const from = model.requests.length;
    const calls = toolCalls(host);
    await host.prompt(words);
    const read = model.requests
      .slice(from)
      .filter(({ thread, whole }) => thread === host.thread && whole.includes(words));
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
  const heldBeforeATool = async (): Promise<() => Promise<void>> => {
    const words = session.tag("held-before-a-tool");
    const calls = toolCalls(host);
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
    };
  };

  const outage = async (label: string) => {
    const withheld = damaged(session, old);
    const words = session.tag(label);
    await relay.publish(host.id, words);
    const turns = model.requests.length;
    await until(
      `the notice about the records to wait for the agent: ${label}`,
      () => (host.waitingItems().includes(BEGAN) ? true : undefined),
      TOLD_WITHIN_MS
    );
    await Bun.sleep(STAYS_IDLE_MS);
    assert.equal(model.requests.length, turns, "The notice about the records started a turn");
    return { words, withheld };
  };

  const repaired = async ({ words, withheld }: Awaited<ReturnType<typeof outage>>) => {
    withheld.giveBack();
    await until(
      "the message that waited for the records to be settled",
      () => relay.answered(host.id, words),
      180_000
    );
    await host.idle();
    assert.equal(await shows(words), 1, "The message that waited for the records did not show once");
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
  assert.equal(await shows(first.words), 0, "A message showed while the records gave no answer");
  await turnWithoutATool("calls-no-tool-again");
  await session.agentReads();
  assert.equal(await shows(BEGAN), 1, "A later turn showed the same notice again");
  await host.capture("told-without-a-tool");

  await repaired(first);
  await toldThatItEnded(1);
  await turnWithoutATool("after-the-repair");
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
  await letGo();
  assert.equal(await shows(BEGAN), 2, "A tool call did not show the notice of the second outage once");
  await turnWithoutATool("after-the-tool-call");
  assert.equal(await shows(BEGAN), 2, "A prompt showed again what a tool call had shown");
  await repaired(second);
  await toldThatItEnded(2);
  await turnWithoutATool("after-the-second-repair");
  assert.equal(await shows(ENDED), 2, "The agent was not told once that the second outage has ended");
  assert.equal(await shows(old.words), 1, "The handled message showed again");
  await host.capture("told-twice-in-two-outages");
}
