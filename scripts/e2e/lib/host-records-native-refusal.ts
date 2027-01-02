import { strict as assert } from "node:assert";
import { A_LOSS, judged, lossesIn, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, told } from "./host-records-native-checks";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const LATER = 5;
const REFUSES_MS = 60_000;
/** Longer than the library's wait after a "not now", so a session that waits for the other one's mail is seen. */
const OTHER_MAX_MS = 10_000;
const COMES_MS = 300_000;

export interface SaveRefusal {
  /** How often the store has refused it so far. */
  readonly tries: () => Promise<number>;
  readonly end: () => Promise<void>;
}

/**
 * The store of one session's conversation refuses one message for a minute, so the session refuses it too. Later messages come for that session
 * and for another one. No later one reaches the agent before the refused one, each shows once, and the other session waits for nothing.
 * `firstRead` gives the first request to the model that held the words.
 */
export async function keepsItsOrderAtARefusal(
  session: NativeSession,
  other: NativeSession,
  path: "native" | "relay",
  refuses: (words: string) => Promise<SaveRefusal>,
  firstRead: (words: string) => string | undefined
): Promise<void> {
  servicesOf(session);
  const isOnNative = path === "native";
  const { relay } = session;
  for (const each of [session, other]) {
    if (!isOnNative) each.onRelay(true);
    await each.begin();
    const words = marker("handled-before-the-refusal");
    await relay.publish(each.id(), words);
    await shows(each, words, MAIL_MS);
  }
  const id = session.id();
  const named = (name: string): readonly string[] => Array.from({ length: LATER }, (_, number) => marker(`${name}-${number + 1}`));
  const refused = marker("refused-for-a-while");
  const [later, ofTheOther] = [named("behind-it"), named("for-another-session")];
  const mine = [refused, ...later];
  const places = new Map<string, number>();
  const sends = async (to: string, words: string): Promise<void> => void places.set(words, Number((await relay.publish(to, words)).ack.seq));
  const seen = async (): Promise<Json> => ({
    shown: await Promise.all(mine.map((words) => rowsWith(session, id, words))),
    read: mine.map((words) => session.requests(words)),
  });
  const fault = await refuses(refused);
  const otherWaitedMs: number[] = [];
  let tries = 0;
  let whileRefused: Json = {};
  const from = Date.now();
  try {
    await sends(id, refused);
    await until("the store to refuse the message", async () => ((await fault.tries()) > 0 ? true : undefined), 120_000, session.log).catch((error: unknown) => {
      throw new Refusal(`The session never tried to save the message: ${String(error).slice(0, 600)}`);
    });
    for (const [number, words] of later.entries()) {
      await sends(id, words);
      await sends(other.id(), ofTheOther[number]!);
      otherWaitedMs.push(await shows(other, ofTheOther[number]!, MAIL_MS).catch(() => MAIL_MS));
    }
    await Bun.sleep(Math.max(0, from + REFUSES_MS - Date.now()));
    whileRefused = await seen();
    tries = await fault.tries();
  } finally {
    await fault.end();
  }
  const endedAt = Date.now();
  await until("the agent to read every message", async () => ((await Promise.all(mine.map((words) => rowsWith(session, id, words)))).every((count) => count > 0) && mine.every((words) => session.requests(words) > 0) ? true : undefined), COMES_MS, session.log).catch(() => undefined);
  const allAfterMs = Date.now() - endedAt;
  await Bun.sleep(LATE_COPY_MS);
  for (const each of [session, other]) await each.capture("final-native");
  const rows = (await session.rows(id)).join("\n");
  const inTheConversation = mine.filter((words) => rows.includes(words)).sort((left, right) => rows.indexOf(left) - rows.indexOf(right));
  const byTheLog = [...mine].sort((left, right) => places.get(left)! - places.get(right)!);
  const counts = (await seen()) as { readonly shown: readonly number[]; readonly read: readonly number[] };
  const readBeforeIt = later.filter((words) => firstRead(words)?.includes(refused) === false);
  const lines = await told(session, id);
  const found = {
    path,
    tries,
    refusedForMs: endedAt - from,
    whileRefused,
    allAfterMs,
    counts,
    order: inTheConversation.map((words) => mine.indexOf(words)),
    wanted: byTheLog.map((words) => mine.indexOf(words)),
    readBeforeIt: readBeforeIt.map((words) => mine.indexOf(words)),
    otherWaitedMs,
    otherShown: await Promise.all(ofTheOther.map((words) => rowsWith(other, other.id(), words))),
    frames: relayFrames(session, [id, other.id()], [...mine, ...ofTheOther]),
    losses: lossesIn(A_LOSS, lines),
    otherLines: lines.filter((line) => !A_LOSS.test(line)).map((line) => line.slice(0, 300)),
  };
  judged(session, "refused-for-a-while.jsonl", "native-refused-for-a-while", found);
  assert.equal(found.frames > 0, !isOnNative, isOnNative ? "The relay carried a message" : "The relay carried no message");
  assert(found.tries > 1, `The session tried the refused message ${found.tries} times in ${REFUSES_MS} ms, so it did not come again while it was refused`);
  assert(counts.read.every((count) => count > 0), `The agent never read some of the messages: ${JSON.stringify(counts)}`);
  assert.deepEqual(found.readBeforeIt, [], `The agent read ${readBeforeIt.length} later messages before the refused one`);
  assert.deepEqual(found.order, found.wanted, "The conversation does not show the messages in the order of the log");
  assert(counts.shown.every((count) => count === 1), `A message does not show once: ${JSON.stringify(counts.shown)}`);
  assert(otherWaitedMs.every((ms) => ms < OTHER_MAX_MS), `The other session waited: ${JSON.stringify(otherWaitedMs)}`);
}
