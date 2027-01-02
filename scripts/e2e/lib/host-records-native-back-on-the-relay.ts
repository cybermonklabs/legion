import { strict as assert } from "node:assert";
import { A_LOSS, AFTER_A_KILL_MS, arrives, asks, inTheMailbox, judged, lossesIn, type NativeSession, relayFrames, rowsWith, shows, storesOf, type Switches, told } from "./host-records-native-checks";
import { AFTER_A_MOVE_MS, comesByTheRelay, isOnTheRelay, moves } from "./host-records-native-moves";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { DeadlineError, type Json, Refusal, until } from "./host-records-runtime";

/** Envoy hands over an older conversation's mail only once it has looked for its end, which it does once a minute. */
const WATCH_MS = Number(process.env.HOST_RECORDS_WATCH_MS ?? "600000");

/**
 * Each new session starts on the relay, in a program that can go native. The person clears, and the newer conversation is on the relay too. Another program opens the older one again, and the operator
 * moves it to native. Then the operator moves the newer one too, and its opening there is the first to tell Envoy whom it replaced. The older one's mail never shows in the newer one.
 */
export async function goesBackOnTheRelay(session: NativeSession): Promise<void> {
  const { relay } = session;
  const services = servicesOf(session);
  const terminal: Switches | undefined = session.terminal ?? session.switches;
  const opensAnew = terminal?.opensAnew;
  if (terminal === undefined || opensAnew === undefined) throw new Refusal("This host opens no conversation in a new program here");
  const toNative = async (which: string): Promise<number> => {
    const moved = await moves(session, services, "native", false)
      .then(({ moving }) => moving)
      .catch((error: unknown) => {
        throw new Refusal(`The move of the ${which} conversation to native did not run: ${String(error).slice(0, 2_500)}`);
      });
    if (moved.code !== 0) throw new Refusal(`The ${which} conversation did not move to native: ${JSON.stringify(moved).slice(0, 2_500)}`);
    return moved.tookMs;
  };
  const byTheRelay = async (label: string): Promise<string> => {
    const words = marker(label);
    try {
      await isOnTheRelay(session);
      await relay.agent(session.id(), words);
      await comesByTheRelay(session, words);
    } catch (error) {
      throw new Refusal(`The conversation does not get its mail by the relay at ${label}: ${String(error).slice(0, 900)}`);
    }
    await asks(session);
    return words;
  };
  if (!(WATCH_MS >= 600_000)) throw new Refusal(`The watch of ${WATCH_MS} ms is shorter than ten minutes`);
  if (process.env.HOST_RECORDS_NEW_SESSION_PATH !== "legacy") throw new Refusal("The servers start a new session on native, so the newer conversation would not be on the relay");
  await session.begin();
  const old = session.id();
  const onTheRelay = await byTheRelay("for-the-older-one-on-the-relay");
  const cleared = await terminal.goesTo("/clear");
  if (cleared.source !== "clear") throw new Refusal(`The /clear opened no new conversation: ${JSON.stringify(cleared)}`);
  const newer = cleared.session;
  await session.prompt(marker("typed-after-the-clear"));
  await terminal.registers(newer);
  const ofTheNewer = await byTheRelay("for-the-newer-one-on-the-relay");
  await session.stopInOrder();
  await opensAnew(old);
  const again = await byTheRelay("for-the-older-one-again");
  const olderMovedMs = await toNative("older");
  const onNative = marker("for-the-older-one-on-native");
  await arrives(session, onNative, AFTER_A_MOVE_MS).catch((error: unknown) => {
    throw new Refusal(`The older conversation gets no mail on native after its move: ${String(error).slice(0, 900)}`);
  });
  await asks(session);
  await session.stopInOrder();
  const waits = marker("waits-for-the-older-one");
  await relay.publish(old, waits);
  await inTheMailbox(await storesOf(session, old), waits);
  await opensAnew(newer);
  const beforeTheMove = await byTheRelay("for-the-newer-one-before-its-move");
  const listedBefore = { ofTheOlder: await (await storesOf(session, old)).lists(), ofTheNewer: await (await storesOf(session, newer)).lists() };
  if (listedBefore.ofTheOlder.length === 0 || listedBefore.ofTheNewer.length > 0) throw new Refusal(`Envoy's native side does not know the older one alone before the newer one's move: ${JSON.stringify(listedBefore).slice(0, 1_500)}`);
  const newerMovedMs = await toNative("newer");
  const own = marker("for-the-newer-one-on-native");
  await arrives(session, own, AFTER_A_MOVE_MS).catch((error: unknown) => {
    throw new Refusal(`The newer conversation gets no mail on native after its move: ${String(error).slice(0, 900)}`);
  });
  const openedAt = Date.now();
  const comesLater = marker("comes-later-for-the-older-one");
  await relay.publish(old, comesLater);
  const ofTheOlder = [waits, comesLater];
  const cameInTheNewerAfterMs = await until(
    "the older conversation's mail to come in the newer one",
    async () => {
      const counts = await Promise.all(ofTheOlder.map(async (words) => session.requests(words) + (await rowsWith(session, newer, words))));
      if (counts.some((count) => count > 0)) return Date.now() - openedAt;
      await Bun.sleep(1_000);
      return undefined;
    },
    WATCH_MS
  ).catch((error: unknown) => {
    if (error instanceof DeadlineError) return null;
    throw error;
  });
  const watchedMs = Date.now() - openedAt;
  const afterTheWatch = marker("for-the-newer-one-after-the-watch");
  await arrives(session, afterTheWatch).catch((error: unknown) => {
    throw new Refusal(`The newer conversation gets no mail after the watch, so the watch proves nothing: ${String(error).slice(0, 900)}`);
  });
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  const all: Readonly<Record<string, string>> = { onTheRelay, again, onNative, waits, comesLater, ofTheNewer, beforeTheMove, own, afterTheWatch };
  const places = async (): Promise<Record<string, readonly number[]>> =>
    Object.fromEntries(
      await Promise.all(
        Object.entries(all).map(async ([name, words]) => {
          const held = (await Promise.all([old, newer].map(async (id) => (await session.heldLines?.(id)) ?? []))).map((notes) => notes.filter((each) => each.includes(words)).length);
          return [name, [(await rowsWith(session, old, words)) + held[0]!, (await rowsWith(session, newer, words)) + held[1]!]] as const;
        })
      )
    );
  const inTheNewer = await places();
  const readInTheNewer = ofTheOlder.map((words) => session.requests(words));
  const stores = await storesOf(session, newer);
  const copiesForTheNewer = await Promise.all(ofTheOlder.map(async (words) => (await stores.copies(words)).length));
  const handovers = (await (await storesOf(session, old)).lists().catch(() => [])).filter(({ isHandover }) => isHandover === true).map(({ seq, at }) => ({ seq, at }));
  const ofTheOlderInTheNewersRecord = (await session.records(newer)).map((row) => JSON.stringify(row)).filter((row) => row.includes(old)).map((row) => row.slice(0, 700));
  await session.capture("in-the-newer-one");
  await session.stopInOrder();
  await opensAnew(old);
  const shownAfterMs: (number | null)[] = [];
  for (const words of ofTheOlder) shownAfterMs.push(await shows(session, words, AFTER_A_KILL_MS).catch(() => null));
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const atTheEnd = await places();
  const readAtHome = ofTheOlder.map((words) => session.requests(words) > 0);
  const said = { inTheOlder: await told(session, old), inTheNewer: await told(session, newer) };
  const found: Json = { old, newer, olderMovedMs, newerMovedMs, cameInTheNewerAfterMs, watchedMs, listsOfTheNewer: (await stores.lists()).map(({ seq, at, isHandover, text }) => ({ seq, at, isHandover, text })), inTheNewer, readInTheNewer, copiesForTheNewer, handovers, ofTheOlderInTheNewersRecord, shownAfterMs, atTheEnd, readAtHome, lossesInTheOlder: lossesIn(A_LOSS, said.inTheOlder), lossesInTheNewer: lossesIn(A_LOSS, said.inTheNewer), framesOfTheOlder: relayFrames(session, [old], ofTheOlder), said };
  judged(session, "goes-back-on-the-relay.jsonl", "native-goes-back-on-the-relay", found);
  assert.equal(cameInTheNewerAfterMs, null, "Mail of the older conversation comes in the newer one after the person went back");
  assert(readInTheNewer.every((count) => count === 0), `The newer conversation read mail of the older one: ${JSON.stringify(readInTheNewer)}`);
  assert.deepEqual(copiesForTheNewer, [0, 0], "Envoy put mail of the older conversation into the newer one's mailbox");
  assert.deepEqual(atTheEnd, { onTheRelay: [1, 0], again: [1, 0], onNative: [1, 0], waits: [1, 0], comesLater: [1, 0], ofTheNewer: [0, 1], beforeTheMove: [0, 1], own: [0, 1], afterTheWatch: [0, 1] }, "A message does not show once, in its own conversation");
  assert(readAtHome.every(Boolean), "The older conversation shows its mail, and no request to the model holds it");
  assert.deepEqual(lossesIn(A_LOSS, said.inTheOlder, said.inTheNewer), [], "An agent reads of a loss although nothing was lost");
}
