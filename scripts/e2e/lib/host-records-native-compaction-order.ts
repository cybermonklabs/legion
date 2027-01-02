import { strict as assert } from "node:assert";
import { join } from "node:path";
import { A_LOSS, judged, lossesIn, type NativeSession, relayFrames, told } from "./host-records-native-checks";
import { entriesOf, lateIn, steady } from "./host-records-native-server-stops";
import { marker, servicesOf } from "./host-records-pi-real-native";
import { type Json, Refusal, record, until } from "./host-records-runtime";

const LOG = "ENVOY_NOTIFICATIONS";
const ROUNDS = 8;
const DURING = 3;
const AFTER = Number(process.env.HOST_RECORDS_SENDS_AFTER ?? "24");
const DURING_EVERY_MS = 150;
const AFTER_EVERY_MS = Number(process.env.HOST_RECORDS_SENDS_EVERY_MS ?? "40");
/** Long enough for the last message of the hold to reach the program on either path. */
const SETTLES_MS = 2_500;
const SHOWN_MS = 90_000;
const LONGEST_HOLD_MS = 15_000;
const LATE_COPIES_MS = 100_000;

export interface Compaction {
  /** Lets the summary of the model come, which ends the compaction. */
  readonly goesOn: () => void;
}

export interface Compacts {
  /** Ends a turn whose conversation is too long, and gives the compaction that the program itself has begun then, with its summary held. */
  readonly begins: (round: string) => Promise<Compaction>;
  /** When the conversation got the line of each compaction. */
  readonly ended: () => Promise<readonly number[]>;
  /** When the plugin handed each message with these words to the program, when it entered the conversation, and how the program was then. */
  readonly handedOver: (words: RegExp) => Promise<readonly { readonly words: string; readonly at: number; readonly entered: number; readonly as: string }[]>;
  /** The messages of each request to the model that names the words, in the order of the requests. */
  readonly read: (words: string) => readonly string[];
  /** Whether no turn runs and nothing waits. */
  readonly rests: () => Promise<boolean>;
}

/**
 * In each round the program compacts its conversation once at the end of a turn. Some messages come during the compaction, and more follow from the
 * moment that it may end. No server stops and no turn is cut. Each message shows once and in the log's order, and the model reads them in that order.
 */
export async function keepsItsOrderAtACompaction(session: NativeSession, path: "native" | "relay", compacts: Compacts): Promise<void> {
  servicesOf(session);
  const isOnNative = path === "native";
  if (!isOnNative) session.onRelay(true);
  await session.begin();
  const id = session.id();
  const { relay } = session;
  const manager = await relay.manager();
  const mark = marker("at-a-compaction").slice(0, -28);
  const rounds: Json[] = [];
  const entriesIn = new Map<string, Awaited<ReturnType<typeof entriesOf>>>();
  const pattern = (round: string): RegExp => new RegExp(`${mark}-${round}-n\\d{2}x`, "g");
  const namesIn = (words: string, round: string): readonly string[] => [...words.matchAll(pattern(round))].map((found) => found[0]);
  const shownIn = async (round: string): Promise<readonly string[]> =>
    (await session.rows(id)).flatMap((row) => row.split(/^envoy:$/m)).flatMap((card) => [...new Set(namesIn(card, round))]);
  const judgedRound = async (round: string): Promise<Json> => {
    const entries = entriesIn.get(round)!;
    const placeOf = new Map(entries.map(({ words, seq }) => [words, seq]));
    const shown = await shownIn(round);
    const requests = compacts.read(`${mark}-${round}-`).map((messages) => [...new Set(namesIn(messages, round))]);
    const late = lateIn(shown, placeOf);
    /** The request that held each message first. A later compaction takes messages out of the requests after it, and that says nothing of their order. */
    const firstRead = new Map<string, number>();
    for (const [place, names] of requests.entries()) for (const words of names) if (!firstRead.has(words)) firstRead.set(words, place);
    // A Map keeps the order of its first entries, which is the order of the requests and of the places in each.
    const readLate = lateIn([...firstRead.keys()], placeOf);
    const readTwice = [...firstRead.keys()].filter((words) => compacts.read(words).some((messages) => messages.split(words).length > 2));
    return {
      shown: shown.length,
      missing: entries.filter(({ words }) => !shown.includes(words)).map(({ words }) => words),
      twice: [...new Set(shown.filter((words, place) => shown.indexOf(words) !== place))],
      late,
      readLate,
      readTwice: readTwice.length,
      requests: requests.filter((names) => names.length > 0).length,
      unread: entries.filter(({ words }) => !requests.some((names) => names.includes(words))).map(({ words }) => words),
    };
  };
  const plays = async (number: number): Promise<void> => {
    const round = `r${String(number).padStart(2, "0")}`;
    const from = (await steady("the end of the log", () => manager.streams.info(LOG))).state.last_seq + 1;
    const earlier = (await compacts.ended()).length;
    let before = earlier;
    let sent = 0;
    const sends = async (count: number, everyMs: number): Promise<void> => {
      for (const last = sent + count; sent < last; ) {
        sent += 1;
        await relay.publish(id, `${mark}-${round}-n${String(sent).padStart(2, "0")}x`);
        await Bun.sleep(everyMs);
      }
    };
    const compaction = await compacts.begins(round);
    const beganAt = Date.now();
    let releasedAt = 0;
    let whileHeld: Json = {};
    try {
      // The program may also compact before the long prompt's turn. That one has ended before a message of the round is sent.
      before = (await compacts.ended()).length;
      await sends(DURING, DURING_EVERY_MS);
      await Bun.sleep(SETTLES_MS);
      whileHeld = { compactions: (await compacts.ended()).length - before, shown: (await shownIn(round)).length };
      releasedAt = Date.now();
    } finally {
      compaction.goesOn();
    }
    await sends(AFTER, AFTER_EVERY_MS);
    entriesIn.set(round, await entriesOf(manager, LOG, from, new RegExp(pattern(round).source), `notifications.agent.${id}`));
    const wanted = entriesIn.get(round)!;
    await until("the conversation to show every message of the log", async () => {
      const shown = new Set(await shownIn(round).catch(() => []));
      return wanted.every(({ words }) => shown.has(words)) && (await compacts.rests().catch(() => false)) ? true : undefined;
    }, SHOWN_MS).catch(() => undefined);
    const ended = (await compacts.ended()).slice(before);
    const handed = await compacts.handedOver(pattern(round));
    const inTheHold = handed.filter(({ at }) => at >= beganAt && at < releasedAt);
    const storedInTheHold = wanted.filter(({ at }) => at >= beganAt && at < releasedAt).length;
    const compactedAt = ended.at(-1) ?? releasedAt;
    /** Until the compaction's end the program has a reason to hold a message. */
    const heldByTheProgramMs = Math.max(0, ...handed.map(({ at, entered }) => entered - Math.max(at, compactedAt)));
    const found = { heldByTheProgramMs, round, sent, inTheLog: wanted.length, compactionsAhead: before - earlier, compactions: ended.length, heldMs: releasedAt - beganAt, whileHeld, endedAfterMs: ended.map((at) => at - releasedAt), storedInTheHold, handedInTheHold: inTheHold.length, handedAs: handed.slice(0, DURING + 4).map(({ at, as }) => `${as} ${at - releasedAt}`), ...(await judgedRound(round)) };
    rounds.push(found);
    record(join(session.dir, "compaction-order-rounds.jsonl"), { at: Date.now(), ...found, entries: wanted, rows: await shownIn(round) });
    console.log(`native-compaction-order-round ${JSON.stringify(found)}`);
    if (ended.length !== 1 || found.whileHeld.compactions !== 0 || storedInTheHold !== DURING || sent !== wanted.length) throw new Refusal(`The round has not one compaction that was held: ${JSON.stringify(found).slice(0, 900)}`);
  };
  let endedBy: unknown;
  for (let number = 1; number <= ROUNDS && endedBy === undefined; number += 1) await plays(number).catch((error: unknown) => void (endedBy = error ?? "unknown"));
  if (rounds.length === 0) throw endedBy;
  await Bun.sleep(LATE_COPIES_MS);
  const inAll = (await compacts.ended()).length;
  for (const each of rounds) Object.assign(each, { unreadAtFirst: each.unread, ...(await judgedRound(each.round)) });
  await session.capture("final-native");
  const lines = await told(session, id);
  const sum = (of: (each: Json) => number): number => rounds.reduce((all, each) => all + of(each), 0);
  const found = {
    path,
    rounds: rounds.length,
    compactions: sum((each) => each.compactions),
    heldByTheProgramMs: Math.max(...rounds.map((each) => each.heldByTheProgramMs)),
    compactionsAhead: sum((each) => each.compactionsAhead),
    compactionsInAll: inAll,
    requests: sum((each) => each.requests),
    unreadAtFirst: sum((each) => each.unreadAtFirst.length),
    readTwice: sum((each) => each.readTwice),
    inTheLog: sum((each) => each.inTheLog),
    shown: sum((each) => each.shown),
    late: sum((each) => each.late.length),
    readLate: sum((each) => each.readLate.length),
    roundsWithALateOne: rounds.filter((each) => each.late.length + each.readLate.length > 0).map((each) => each.round),
    missing: sum((each) => each.missing.length),
    unread: sum((each) => each.unread.length),
    twice: sum((each) => each.twice.length),
    frames: relayFrames(session, [id], [mark]),
    losses: lossesIn(A_LOSS, lines),
    endedBy: endedBy === undefined ? null : String(endedBy).slice(0, 600),
  };
  judged(session, "compaction-order.jsonl", "native-compaction-order", found);
  assert.equal(found.frames > 0, !isOnNative, isOnNative ? "The relay carried a message" : "The relay carried no message");
  assert.deepEqual([found.missing, found.unread], [0, 0], `The conversation lacks ${found.missing} messages, and the model never read ${found.unread}`);
  assert.equal(found.twice, 0, `${found.twice} messages show more than once`);
  assert.deepEqual([found.late, found.readLate], [0, 0], `${found.late} messages stand behind a later one, and the model read ${found.readLate} after a later one, in ${found.roundsWithALateOne.length} of ${found.rounds} rounds`);
  assert.deepEqual([found.unreadAtFirst, found.readTwice], [0, 0], `${found.unreadAtFirst} messages were not read in their own round, and ${found.readTwice} stand twice in a request`);
  assert(found.heldByTheProgramMs < LONGEST_HOLD_MS, `The program held a message for ${found.heldByTheProgramMs} ms after its compaction`);
  assert.deepEqual(found.losses, [], "The agent was told of a loss");
  if (endedBy !== undefined) throw endedBy;
  if (inAll !== ROUNDS + found.compactionsAhead) throw new Refusal(`The program compacted ${inAll} times in ${ROUNDS} rounds, with ${found.compactionsAhead} before a long turn`);
}
