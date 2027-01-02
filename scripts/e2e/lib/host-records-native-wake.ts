import { strict as assert } from "node:assert";
import { AFTER_A_KILL_MS, arrives, inTheMailbox, judged, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, storesOf } from "./host-records-native-checks";
import { isOnTheRelay } from "./host-records-native-moves";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const REACHES_MS = 10_000;
const WAKES_MS = 120_000;
/** Longer than the longest time that a start of Oh My Pi waits before it wakes the agent. */
const STAYS_QUIET_MS = 75_000;
const WAKE = /(\d+) Envoy messages? above arrived with no turn to read/g;

/** The stand-in model, which holds each request that has these words. */
interface Model {
  readonly hold: (words: string) => void;
  readonly release: (words: string) => void;
}

/**
 * Messages wait behind a running turn while the program is stopped in order, so it saves them as it ends. The next start wakes the agent once for them.
 * A start after that turn wakes nobody. A program that is stopped again inside that turn, before the model has answered, wakes the agent once more.
 */
export async function wakesOnce(session: NativeSession, model: Model, onRelay: boolean): Promise<void> {
  const { relay } = session;
  const first = marker("handled-before-the-stop");
  if (onRelay) session.onRelay(true);
  await session.begin();
  const id = session.id();
  if (onRelay) {
    await isOnTheRelay(session);
    await relay.agent(id, first);
    await shows(session, first, MAIL_MS);
  } else await arrives(session, first);
  const wakes = async (): Promise<readonly number[]> => (await session.rows(id)).flatMap((row) => [...row.matchAll(WAKE)].map(([, count]) => Number(count)));
  const turns = (words: readonly string[]): readonly number[] => words.map((each) => session.requests(each));

  /** Each message reaches the program behind a turn, and the program then ends at SIGTERM and saves it. */
  const stopsWith = async (words: readonly string[]): Promise<Json> => {
    const goesOn = await session.heldTurn();
    try {
      for (const each of words) {
        const from = relay.deliveries.length;
        await relay.agent(id, each);
        if (onRelay) await relay.delivery(id, each, from);
        else await inTheMailbox(await storesOf(session), each);
      }
      await Bun.sleep(REACHES_MS);
      for (const each of words) if ((await rowsWith(session, id, each)) + session.requests(each) > 0) throw new Refusal(`A message does not wait behind the turn: ${each}`);
      const queued = await session.held?.(words[0]!).catch(String);
      const stopped = await session.stopInOrder();
      const rows = await Promise.all(words.map((each) => rowsWith(session, id, each)));
      if (rows.some((count) => count !== 1) || turns(words).some((count) => count > 0)) throw new Refusal(`The program did not save each waiting message as it stopped, so the next start has none to wake for: ${JSON.stringify({ rows, asked: turns(words), queued })}`);
      return { queued, stopped, rows };
    } finally {
      goesOn();
    }
  };
  const isWoken = (words: string, count: number): Promise<number | null> => {
    const from = Date.now();
    return until("the start to wake the agent", () => (session.requests(words) >= count ? Date.now() - from : undefined), WAKES_MS, session.log).catch(() => null);
  };

  const one = marker("unread-at-the-stop");
  const atTheStop = await stopsWith([one]);
  await session.resume();
  const wokenAfterMs = await isWoken(one, 1);
  await Bun.sleep(STAYS_QUIET_MS);
  const ofTheStart = { wokenAfterMs, turns: turns([one]), wakes: await wakes() };
  await session.capture("after-the-wake");
  await session.stopInOrder();
  await session.resume();
  await Bun.sleep(STAYS_QUIET_MS);
  const ofOneMoreStart = { turns: turns([one]), wakes: await wakes() };

  const two = [marker("unread-at-the-second-stop"), marker("unread-beside-it")];
  const atTheSecondStop = await stopsWith(two);
  const before = await wakes();
  let insideTheWake: Json;
  model.hold(two[0]!);
  try {
    await session.resume();
    insideTheWake = { wokenAfterMs: await isWoken(two[0]!, 1), wakes: await wakes() };
    insideTheWake.stopped = await session.stopInOrder();
  } finally {
    model.release(two[0]!);
  }
  const turnsInside = turns(two);
  await session.resume();
  const wokenAgainAfterMs = await isWoken(two[0]!, (turnsInside[0] ?? 0) + 1);
  await Bun.sleep(STAYS_QUIET_MS);
  const ofTheSecondWake = { wokenAgainAfterMs, turns: turns(two), wakes: await wakes() };
  await session.kill();
  await session.resume();
  await Bun.sleep(STAYS_QUIET_MS);
  const atTheEnd = { turns: turns(two), wakes: await wakes() };
  const late = marker("after-the-last-start");
  await relay.agent(id, late);
  await shows(session, late, AFTER_A_KILL_MS);
  await until("the agent to read the last message", () => (session.requests(late) > 0 ? true : undefined), MAIL_MS, session.log);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const all = [first, one, ...two, late];
  const rows = await Promise.all(all.map((each) => rowsWith(session, id, each)));
  const frames = relayFrames(session, [id], all);
  judged(session, "wake-verdict.jsonl", "native-wakes-once", { onRelay, atTheStop, ofTheStart, ofOneMoreStart, atTheSecondStop, before, insideTheWake, turnsInside, ofTheSecondWake, atTheEnd, rows, frames });
  assert.deepEqual(rows, all.map(() => 1), "A message does not show once");
  assert.deepEqual(ofTheStart.turns, [1], "The start does not wake the agent once for the message that it had no time to read");
  assert.deepEqual(ofTheStart.wakes, [1], "The agent is not told once which messages are unread");
  assert.deepEqual(ofOneMoreStart, { turns: [1], wakes: [1] }, "One more start wakes the agent for a message that it has read");
  assert.deepEqual(turnsInside, [1, 1], "The start does not wake the agent with both messages in one turn");
  assert.deepEqual(ofTheSecondWake.turns, [2, 2], "The start after a stop inside that turn does not wake the agent once more");
  assert.equal(ofTheSecondWake.wakes.at(-1), 2, "The last wake does not name both messages");
  assert.deepEqual(atTheEnd, { turns: ofTheSecondWake.turns, wakes: ofTheSecondWake.wakes }, "A start after the kill wakes the agent for messages that it has read");
  assert.equal(frames > 0, onRelay, onRelay ? "The relay carried no message" : "The relay carried a message");
}
