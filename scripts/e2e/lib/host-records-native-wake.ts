import { strict as assert } from "node:assert";
import { A_LOSS, AFTER_A_KILL_MS, arrives, follows, inTheMailbox, judged, lossesIn, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, storesOf, told } from "./host-records-native-checks";
import { isOnTheRelay } from "./host-records-native-moves";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const REACHES_MS = 10_000;
const WAKES_MS = 120_000;
/** Longer than the longest time that a start of Oh My Pi waits before it wakes the agent. */
const STAYS_QUIET_MS = 75_000;
/** The last user message of the turn that the wake starts. The stand-in model holds a request by that message alone. */
const WAKES_FOR_TWO = "2 Envoy messages above arrived";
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
      if (rows.some((count) => count === 0)) throw new Refusal(`The program did not save each waiting message as it stopped, so the next start has none to wake for: ${JSON.stringify({ rows, asked: turns(words), queued })}`);
      assert.deepEqual(rows, words.map(() => 1), "A message that waited at the stop does not stand once in the saved conversation");
      if (turns(words).some((count) => count > 0)) throw new Refusal(`The model got a waiting message before the stop: ${JSON.stringify(turns(words))}`);
      return { queued, stopped, rows, wakes: await wakes() };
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
  // The first message of an idle session gets such a line too, so only the lines after the stop count.
  const earlier = (atTheStop.wakes as number[]).length;
  const newWakes = async (from: number): Promise<readonly number[]> => (await wakes()).slice(from);
  const ofTheStart = { wokenAfterMs, turns: turns([one]), wakes: await newWakes(earlier) };
  await session.capture("after-the-wake");
  await session.stopInOrder();
  await session.resume();
  await Bun.sleep(STAYS_QUIET_MS);
  const ofOneMoreStart = { turns: turns([one]), wakes: await newWakes(earlier) };

  const two = [marker("unread-at-the-second-stop"), marker("unread-beside-it")];
  const atTheSecondStop = await stopsWith(two);
  const before = (atTheSecondStop.wakes as number[]).length;
  let insideTheWake: Json;
  model.hold(WAKES_FOR_TWO);
  try {
    await session.resume();
    insideTheWake = { wokenAfterMs: await isWoken(two[0]!, 1), wakes: await newWakes(before) };
    if (insideTheWake.wokenAfterMs !== null && (await session.isInATurn?.()) !== true) throw new Refusal("The turn of the wake ended before the stop, so the next start has nothing to wake for");
    insideTheWake.stopped = await session.stopInOrder();
  } finally {
    model.release(WAKES_FOR_TWO);
  }
  const turnsInside = turns(two);
  await session.resume();
  const wokenAgainAfterMs = await isWoken(two[0]!, (turnsInside[0] ?? 0) + 1);
  await Bun.sleep(STAYS_QUIET_MS);
  const ofTheSecondWake = { wokenAgainAfterMs, turns: turns(two), wakes: await newWakes(before) };
  await session.kill();
  await session.resume();
  await Bun.sleep(STAYS_QUIET_MS);
  const atTheEnd = { turns: turns(two), wakes: await newWakes(before) };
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
  assert.deepEqual(ofTheSecondWake.wakes, [2, 2], "The two wakes do not each name both messages once");
  assert.deepEqual(atTheEnd, { turns: ofTheSecondWake.turns, wakes: ofTheSecondWake.wakes }, "A start after the kill wakes the agent for messages that it has read");
  assert.equal(frames > 0, onRelay, onRelay ? "The relay carried no message" : "The relay carried a message");
}

/** Longer than a wake that only waits some seconds more. */
const SLOW_START_MS = 12_000;

/**
 * A message waits behind a running turn while the program is stopped in order. Then `omp --print` resumes the conversation, and its start takes long.
 * No wake comes before its prompt: the prompt runs, the agent reads the message in that turn, and the run ends without an error.
 */
export async function printsWithUnreadMail(session: NativeSession, prints: (words: string, slowMs: number) => Promise<Json>): Promise<void> {
  const { relay } = session;
  const first = marker("handled-before-the-stop");
  const unread = marker("unread-at-the-stop");
  const asked = marker("asked-by-the-print-run");
  await session.begin();
  const id = session.id();
  await arrives(session, first);
  const wakes = async (): Promise<readonly number[]> => (await session.rows(id)).flatMap((row) => [...row.matchAll(WAKE)].map(([, count]) => Number(count)));
  const goesOn = await session.heldTurn();
  let stopped: Json;
  try {
    await relay.agent(id, unread);
    await inTheMailbox(await storesOf(session), unread);
    await Bun.sleep(REACHES_MS);
    if ((await rowsWith(session, id, unread)) + session.requests(unread) > 0) throw new Refusal("The message does not wait behind the turn");
    stopped = await session.stopInOrder();
  } finally {
    goesOn();
  }
  const atTheStop = { rows: await rowsWith(session, id, unread), requests: session.requests(unread), wakes: (await wakes()).length };
  if (atTheStop.rows !== 1 || atTheStop.requests !== 0) throw new Refusal(`The program did not save the message unread as it stopped: ${JSON.stringify(atTheStop)}`);
  const ran = await prints(asked, SLOW_START_MS);
  const steps = ran.steps as readonly { readonly step: string; readonly at: number }[];
  const startedAt = steps.find(({ step }) => step === "from")?.at;
  if (startedAt === undefined) throw new Refusal(`The start of the run was not made long: ${JSON.stringify(ran)}`);
  const agentAfterMs = steps.filter(({ step }) => step === "agent").map(({ at }) => at - startedAt);
  const inTheRun = { asked: session.requests(asked), unread: session.requests(unread), wakes: (await wakes()).slice(atTheStop.wakes) };
  await session.capture("after-the-print-run");
  await session.resume();
  await Bun.sleep(STAYS_QUIET_MS);
  const ofOneMoreStart = { unread: session.requests(unread), wakes: (await wakes()).slice(atTheStop.wakes) };
  await session.capture("final-native");
  const frames = relayFrames(session, [id], [first, unread]);
  const rows = await Promise.all([first, unread, asked].map((each) => rowsWith(session, id, each)));
  judged(session, "print-verdict.jsonl", "native-prints-with-unread-mail", { stopped, atTheStop, ran, agentAfterMs, inTheRun, ofOneMoreStart, rows, frames });
  assert.equal(ran.exited, 0, "The run does not end without an error");
  assert.ok(String(ran.out).includes("HOST-RECORDS-MODEL-ACK"), "The run does not print the answer to its prompt");
  assert.deepEqual(inTheRun, { asked: 1, unread: 1, wakes: [] }, "The run does not have one turn, of its prompt, in which the agent reads the message");
  if (!((agentAfterMs[0] ?? 0) > 3_000)) throw new Refusal(`The prompt did not wait for the long start, so no wake had time to come first: ${JSON.stringify(steps)}`);
  assert.deepEqual(rows, [1, 1, 1], "A message does not show once");
  assert.deepEqual(ofOneMoreStart, { unread: 1, wakes: [] }, "One more start wakes the agent for a message that it has read");
  assert.equal(frames, 0, "The relay carried a message");
}

/** Oh My Pi in a terminal, on the same conversation. */
interface Terminal {
  readonly starts: () => Promise<void>;
  /** The person types `/clear`. Ends once the conversation has the line that it leaves there. */
  readonly clears: () => Promise<Json>;
  /** The next start is behind the RPC again. */
  readonly isOver: () => void;
}

/**
 * The wake's turn ends in an error of the model, so its message stays unread, and the person types Oh My Pi's own `/clear`. The session goes on, with
 * what it follows. The model no longer sees the message, so no later start wakes the agent for it. Without the `/clear` the next start does.
 */
export async function clearsInPlace(session: NativeSession, model: { readonly refuses: (isRefusing: boolean) => void; readonly sees: (words: string) => number }, terminal: Terminal): Promise<void> {
  const { relay } = session;
  await session.begin();
  const id = session.id();
  const stores = await storesOf(session);
  const issue = await follows(session);
  const wakes = async (): Promise<number> => (await session.rows(id)).flatMap((row) => [...row.matchAll(WAKE)]).length;
  const staysUnread = async (name: string, isCleared: boolean): Promise<{ readonly words: string; readonly asked: number; readonly wakes: number; readonly cleared: Json | null; readonly seen: number; readonly askedAfterTheClear: number }> => {
    const words = marker(name);
    const goesOn = await session.heldTurn();
    try {
      await relay.agent(id, words);
      await inTheMailbox(stores, words);
      await Bun.sleep(REACHES_MS);
      await session.stopInOrder();
    } finally {
      goesOn();
    }
    const atTheStop = [await rowsWith(session, id, words), session.requests(words)];
    if (atTheStop[0] !== 1 || atTheStop[1] !== 0) throw new Refusal(`The program did not save the message unread as it stopped: ${atTheStop}`);
    model.refuses(true);
    try {
      await terminal.starts();
      await until("the wake to ask the model", () => (session.requests(words) > 0 ? true : undefined), WAKES_MS, session.log).catch((error: unknown) => {
        throw new Refusal(`The start in the terminal does not wake the agent: ${String(error).slice(0, 900)}`);
      });
      await Bun.sleep(REACHES_MS);
      const askedBefore = session.requests(words);
      const cleared = isCleared ? await terminal.clears() : null;
      await Bun.sleep(REACHES_MS);
      const askedAfterTheClear = session.requests(words) - askedBefore;
      await session.stopInOrder();
      return { words, asked: session.requests(words), wakes: await wakes(), cleared, seen: model.sees(words), askedAfterTheClear };
    } finally {
      terminal.isOver();
      model.refuses(false);
    }
  };

  const kept = await staysUnread("unread-and-no-clear", false);
  await session.resume();
  const resumedAt = Date.now();
  const wokenAgain = await until("the next start to wake the agent once more", () => (session.requests(kept.words) > kept.asked ? true : undefined), WAKES_MS, session.log).catch(() => false);
  if (wokenAgain !== true) throw new Refusal(`A start after a wake that failed wakes nobody, so a /clear before it shows nothing: ${JSON.stringify(kept)}`);
  const wokenAfterMs = Date.now() - resumedAt;
  await Bun.sleep(REACHES_MS);

  const gone = await staysUnread("unread-at-the-clear", true);
  await session.resume();
  await Bun.sleep(Math.max(STAYS_QUIET_MS, 2 * wokenAfterMs));
  const afterTheClear = { wokenAfterMs, asked: session.requests(gone.words) - gone.asked, wakes: (await wakes()) - gone.wakes, session: session.id(), list: await stores.list() };
  const later = marker("after-the-clear");
  await relay.agent(id, later);
  await shows(session, later, AFTER_A_KILL_MS);
  const onTheTopic = marker("on-the-topic-after-the-clear");
  await relay.commentIssue(issue, onTheTopic);
  await shows(session, onTheTopic, MAIL_MS);
  await until("the agent to read both", () => ([later, onTheTopic].every((words) => session.requests(words) > 0) ? true : undefined), MAIL_MS, session.log).catch(() => false);
  await Bun.sleep(LATE_COPY_MS);
  // The program that ran the /clear itself hears its mail and its topic too.
  await session.stopInOrder();
  const live = marker("in-the-cleared-program");
  const liveOnTheTopic = marker("on-the-topic-in-the-cleared-program");
  try {
    await terminal.starts();
    await Bun.sleep(REACHES_MS);
    await terminal.clears();
    await relay.agent(id, live);
    await shows(session, live, AFTER_A_KILL_MS);
    await relay.commentIssue(issue, liveOnTheTopic);
    await shows(session, liveOnTheTopic, MAIL_MS);
    await until("the cleared program's agent to read both", () => ([live, liveOnTheTopic].every((words) => session.requests(words) > 0) ? true : undefined), MAIL_MS, session.log).catch(() => false);
    await Bun.sleep(LATE_COPY_MS);
    await session.stopInOrder();
  } finally {
    terminal.isOver();
  }
  const seenOfTheGone = model.sees(gone.words) - gone.seen;
  await session.capture("final-native");
  const all = [kept.words, gone.words, later, onTheTopic, live, liveOnTheTopic];
  const rows = await Promise.all(all.map((words) => rowsWith(session, id, words)));
  const read = { later: session.requests(later), onTheTopic: session.requests(onTheTopic), goneAgain: session.requests(gone.words) - gone.asked, seenOfTheGone, live: session.requests(live), liveOnTheTopic: session.requests(liveOnTheTopic) };
  const losses = lossesIn(A_LOSS, await told(session));
  const frames = relayFrames(session, [id], all);
  judged(session, "clears-in-place.jsonl", "native-clears-in-place", { kept, gone, afterTheClear, rows, read, losses, frames });
  assert.deepEqual([afterTheClear.asked, afterTheClear.wakes], [0, 0], "A start wakes the agent for a message from before a /clear");
  assert.equal(afterTheClear.list?.includes(issue), true, "The session no longer follows its topic after a /clear");
  assert.equal(gone.askedAfterTheClear, 0, "The /clear itself wakes the agent for the message before it");
  assert.deepEqual(rows, [1, 1, 1, 1, 1, 1], "A message does not show once");
  assert(read.live > 0 && read.liveOnTheTopic > 0, "The program that ran the /clear does not read its mail");
  assert(read.later > 0 && read.onTheTopic > 0, "The agent does not read a message that comes after the /clear");
  assert.deepEqual([read.goneAgain, read.seenOfTheGone], [0, 0], "The model still sees a message from before the /clear");
  assert.deepEqual(losses, [], "The agent is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}
