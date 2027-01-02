import { strict as assert } from "node:assert";
import { AFTER_A_KILL_MS, arrives, asks, HANDLED_ELSEWHERE, inTheMailbox, judged, MAY_BE_A_REPEAT, type NativeSession, rowsWith, shows, storesOf } from "./host-records-native-checks";
import { AFTER_A_MOVE_MS, attemptsOf, moves } from "./host-records-native-moves";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

/** A program takes four messages at once. What comes behind them waits as a saved message, so the last two of six do. */
const MESSAGES = 6;
const REACHES_MS = 10_000;

interface Sent {
  readonly words: string;
  readonly id: string;
  readonly isCommand: boolean;
}

/**
 * The new conversation handles six messages of a person that the old one never read. The person goes back to the old one, whose program saves the last
 * of them behind a running turn. In that turn the session goes back to the relay. Then the person presses Stop, or the turn just goes on. After a Stop
 * none of the messages that still waited shows, also not after one more start. Without one, each shows once and says that another session handled it,
 * and the last one, a command, does not run.
 */
export async function savedOnTheRelay(session: NativeSession, then: "stop" | "goes-on"): Promise<void> {
  const services = servicesOf(session);
  const { relay, resumeLeft, command } = session;
  if (resumeLeft === undefined) throw new Refusal("This host cannot go back to the conversation that the person left");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const first = marker("handled-before-the-clear");
  await arrives(session, first);

  const all: Sent[] = [];
  const mark = then === "goes-on" ? command?.marks[0] : undefined;
  const ran = (): number => (mark === undefined ? 0 : command!.ran(mark));
  const inTheOld = (words: string): Promise<number> => rowsWith(session, old, words);
  let goesOn = await session.heldTurn();
  let serverGoesOn: (() => boolean) | undefined;
  let isTheSameServer = true;
  let fresh: string;
  try {
    serverGoesOn = session.terminal?.silencesTheServer();
    for (let number = 1; number <= MESSAGES; number += 1) {
      const isCommand = number === MESSAGES && mark !== undefined;
      const words = isCommand ? command!.text(mark!) : marker(`of-a-person-${number}`);
      const { id } = await relay.person(old, words, "steer");
      await inTheMailbox(stores, words);
      all.push({ words, id: String(id), isCommand });
    }
    await Bun.sleep(REACHES_MS);
    for (const { words } of all) if ((await inTheOld(words)) > 0 || session.requests(words) > 0) throw new Refusal("The old conversation took a message before the clear, so the new one does not handle it");
    fresh = (await session.clear(goesOn)).session;
  } finally {
    goesOn();
    isTheSameServer = serverGoesOn?.() ?? true;
  }
  if (!isTheSameServer) throw new Refusal("Claude Code replaced the server that stood still, so none of them went to the new conversation");
  const plain = all.filter(({ isCommand }) => !isCommand);
  await until("the new conversation to show the messages", async () => ((await Promise.all(plain.map(({ words }) => rowsWith(session, fresh, words)))).every((count) => count > 0) ? true : undefined), AFTER_A_KILL_MS, session.log);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("handled-in-the-new-one");
  const inTheNew = await Promise.all(all.map(({ words }) => rowsWith(session, fresh, words)));
  const tookItself = await Promise.all(all.map(({ words }) => inTheOld(words)));
  if (tookItself.some((count) => count > 0)) throw new Refusal(`The old conversation took some of them as its turn ended: ${JSON.stringify(tookItself)}`);
  const ranInTheNew = ran();
  const toldBefore = await Promise.all(all.map(({ id }) => attemptsOf(session, id)));
  const readInTheNew = all.map(({ words }) => session.requests(words));

  await session.kill();
  await resumeLeft();
  if (session.id() !== old) throw new Refusal(`The program did not go back to the old conversation: ${session.id()}`);
  const notes = async (): Promise<readonly string[]> => (await session.heldLines?.(old).catch(() => [])) ?? [];
  const cardsOf = async (words: string): Promise<readonly string[]> => (await session.rows(old)).flatMap((row) => row.split(/^envoy:$/m)).filter((card) => card.includes(words));
  const savedNow = async (): Promise<readonly boolean[]> => {
    const rows = (await session.records(old).catch(() => [])).map((row) => JSON.stringify(row)).filter((row) => /handledElsewhere|handled-elsewhere/.test(row));
    return all.map(({ words, id }) => rows.some((row) => row.includes(words) || row.includes(id)));
  };
  const places = async (): Promise<Json[]> => {
    const held = await notes();
    return Promise.all(all.map(async ({ words }, number) => ({ cards: await inTheOld(words), held: held.filter((line) => line.includes(words)).length, readSince: session.requests(words) - readInTheNew[number]! })));
  };
  const unwatch = relay.watchTurns(old);
  let found: Json;
  try {
    const turnFrom = Date.now();
    goesOn = await session.heldTurn();
    const { turnId } = (await relay.heldTurn({ id: old, launchedAt: turnFrom })).frame;
    await until("the program to save a message behind the turn", async () => ((await savedNow()).some(Boolean) ? true : undefined), AFTER_A_KILL_MS, session.log).catch((error: unknown) => {
      throw new Refusal(`The program saved none of the messages: ${String(error).slice(0, 900)}`);
    });
    await Bun.sleep(LATE_COPY_MS);
    const savedOnNative = await savedNow();
    const end = await (await moves(session, services, "legacy", false)).moving;
    assert.equal(end.code, 0, `The way back to the relay did not end well: ${JSON.stringify(end).slice(0, 2_500)}`);
    const probe = marker("by-the-relay-before-the-stop");
    const floor = relay.deliveries.length;
    await relay.agent(old, probe);
    const frame = await relay.delivery(old, probe, floor, AFTER_A_MOVE_MS);
    await until("the program to answer the relay", () => (relay.answers(frame).length > 0 ? true : undefined), 60_000).catch(() => {
      throw new Refusal("The program answered nothing on the relay, so the Stop would not come after its move");
    });
    await Bun.sleep(REACHES_MS);
    const before = await places();
    const waits = before.map(({ cards, readSince }, number) => savedOnNative[number] === true && cards === 0 && Number(readSince) <= 0);
    const stopped = then === "stop" ? await relay.interrupt(old, turnId) : null;
    goesOn();
    await Bun.sleep(LATE_COPY_MS);
    await asks(session);
    await Bun.sleep(LATE_COPY_MS);
    const after = await places();
    await session.capture("after-the-turn");
    await session.kill();
    await session.resume();
    const late = marker("after-one-more-start");
    await relay.agent(old, late);
    await shows(session, late, AFTER_A_MOVE_MS);
    await Bun.sleep(LATE_COPY_MS);
    await asks(session);
    await Bun.sleep(LATE_COPY_MS);
    await session.capture("final-native");
    const atTheEnd = await places();
    const says = await Promise.all(all.map(async ({ words }) => (await cardsOf(words)).map((card) => (card.includes(HANDLED_ELSEWHERE) ? "handled" : card.includes(MAY_BE_A_REPEAT) ? "maybe" : "nothing"))));
    const told = await Promise.all(all.map(({ id }) => attemptsOf(session, id)));
    const outcome = mark === undefined ? null : ((await relay.commandOutcome(old, all.at(-1)!.id).catch((error: unknown) => `unread: ${String(error).slice(0, 200)}`)) ?? null);
    found = { then, old, fresh, all, inTheNew, readInTheNew, savedOnNative, moved: { code: end.code, tookMs: end.tookMs }, before, waits, stopped, after, atTheEnd, says, ranInTheNew, ranAtTheEnd: ran(), toldBefore, told, outcome, first: await inTheOld(first), probe: await inTheOld(probe), late: await inTheOld(late) };
  } finally {
    goesOn();
    unwatch();
  }
  judged(session, "saved-on-the-relay.jsonl", "native-saved-on-the-relay", found);
  if (relay.failure) throw relay.failure;
  const waits = found.waits as boolean[];
  const atTheEnd = found.atTheEnd as { cards: number; held: number; readSince: number }[];
  if (!waits.some(Boolean)) throw new Refusal("No saved message still waited once the program was on the relay, so the run shows nothing about one");
  assert.deepEqual([found.first, found.probe, found.late], [1, 1, 1], "Another message does not show once");
  assert.equal(found.ranAtTheEnd, found.ranInTheNew, "The saved command ran in the old conversation");
  if (then === "stop") {
    assert.equal((found.stopped as Json).outcome, "stopped", JSON.stringify(found.stopped));
    const came = atTheEnd.flatMap((each, number) => (waits[number] === true && (each.cards > 0 || each.readSince > 0) ? [{ number: number + 1, ...each }] : []));
    assert.deepEqual(came, [], "A saved message shows, or the agent reads it, after the person's Stop");
    return;
  }
  assert(atTheEnd.every(({ cards }) => cards === 1), `A message does not show once: ${JSON.stringify(atTheEnd)}`);
  assert((found.says as string[][]).flat().every((each) => each !== "nothing"), `A card does not say that another session has, or may have, handled it: ${JSON.stringify(found.says)}`);
  if (mark === undefined) return;
  const words = JSON.stringify([found.told, found.outcome]);
  assert(/before it ran|did not run|not run/i.test(words), `The person is not told that the command did not run: ${words.slice(0, 2_000)}`);
}
