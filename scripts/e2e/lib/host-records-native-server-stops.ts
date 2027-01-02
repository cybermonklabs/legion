import { strict as assert } from "node:assert";
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { watchesTheAnswers } from "./host-records-native-answers";
import { A_LOSS, judged, lossesIn, type NativeSession, relayFrames, told } from "./host-records-native-checks";
import { marker, servicesOf } from "./host-records-pi-real-native";
import type { StreamsOfTheRig } from "./host-records-relay-wire";
import { type Json, Refusal, record, until } from "./host-records-runtime";

const LOG = "ENVOY_NOTIFICATIONS";
const MAIL = "ENVOY_MAILBOXES";
const ROUNDS = 8;
/** The sender writes its next message this long after the log has taken the one before: close together around the stop, and then less so. A set pace holds for the whole round. */
const PACE_MS = Number(process.env.HOST_RECORDS_SENDS_EVERY_MS ?? 0);
/** A session that gets few messages rarely asks for its mail, and then a stop meets no open call. A burst up to a second after the stop makes it ask. */
const BURSTS = process.env.HOST_RECORDS_BURST_AT_THE_STOP === "1";
const DENSE_MS = BURSTS ? 10 : PACE_MS || 10;
const SPARSE_MS = PACE_MS || 120;
const BEFORE_THE_STOP_MS = 1_500;
/** Longer than the bar of 15 seconds, so that no wait ends only because the server is back. */
const IS_AWAY_MS = PACE_MS > 100 ? 45_000 : 10_000;
const GOES_ON_MS = 3_000;
const SETTLES_MS = 15_000;
const SHOWN_MS = 240_000;
const LOOK_EVERY_MS = 400;
const STORED_BEFORE_MIN = PACE_MS > 100 ? 1 : 10;
const STORED_WHILE_AWAY_MIN = PACE_MS > 100 ? 0 : 10;
const TAKES_NOTHING_MS = 120_000;
/** Longer than the longest time after which a path gives a message again whose answer was lost. */
const LATE_COPIES_MS = 100_000;

interface Entry {
  readonly words: string;
  readonly seq: number;
  readonly at: number;
}

/** A read that a stopped server may refuse for a time. */
export const steady = <T>(what: string, read: () => Promise<T>, ms = 90_000): Promise<T> => {
  let last: unknown;
  return until(what, () => read().then((value) => ({ value }), (error: unknown) => void (last = error)), ms, () => String(last).slice(0, 400)).then(
    ({ value }) => value,
    (error: unknown) => {
      throw new Refusal(`The servers did not answer: ${String(error).slice(0, 600)}`);
    }
  );
};

/** Every message of this case that a stream holds from a place on, in the order of the stream. */
export async function entriesOf({ streams }: StreamsOfTheRig, stream: string, from: number, pattern: RegExp, prefix: string): Promise<readonly Entry[]> {
  const { state } = await steady(`the state of ${stream}`, () => streams.info(stream));
  const found: Entry[] = [];
  for (let seq = from; seq <= state.last_seq; seq += 1) {
    const stored = await steady(`message ${seq} of ${stream}`, () =>
      streams.getMessage(stream, { seq }).catch((error: unknown) => {
        if (/no message found|10037/i.test(String(error))) return null;
        throw error;
      })
    );
    if (!stored?.subject.startsWith(prefix)) continue;
    const words = new TextDecoder().decode(stored.data).match(pattern)?.[0];
    if (words !== undefined) found.push({ words, seq, at: stored.time.getTime() });
  }
  return found;
}

/** Those that come after one with a higher place, each with the place that had come before it. */
export function lateIn(order: readonly string[], placeOf: ReadonlyMap<string, number>): readonly Json[] {
  let newest = 0;
  const late: Json[] = [];
  for (const words of new Set(order)) {
    const seq = placeOf.get(words);
    if (seq === undefined) continue;
    if (seq < newest) late.push({ words, seq, comesAfter: newest });
    else newest = seq;
  }
  return late;
}

/**
 * One sender writes to the session without a pause, and the server that leads a store stops in the middle and comes back later. The log's order is the
 * measure: where the sender has to send again, its second message is a message of its own. Each message of the log shows once, and in the log's order.
 */
export async function keepsItsOrder(session: NativeSession, path: "native" | "relay", store: "mailboxes" | "log"): Promise<void> {
  const watches: (() => Promise<Json>)[] = [];
  try {
    await playsTheStops(session, path, store, watches);
  } finally {
    for (const ends of watches.splice(0)) await ends();
  }
}

async function playsTheStops(session: NativeSession, path: "native" | "relay", store: "mailboxes" | "log", watches: (() => Promise<Json>)[]): Promise<void> {
  const services = servicesOf(session) as ReturnType<typeof servicesOf> & { readonly stopsServers?: boolean; readonly clientsSeedFile?: string };
  if (services.nativeServers === undefined || services.stopsServers !== true) throw new Refusal("This case needs services whose NATS servers it can stop");
  const isOnNative = path === "native";
  if (!isOnNative) session.onRelay(true);
  await session.begin();
  const id = session.id();
  const { relay } = session;
  const manager = await relay.manager();
  const { streams } = manager;
  const target = store === "log" ? LOG : MAIL;
  const mark = marker("in-order").slice(0, -28);
  if (isOnNative) watches.push(await watchesTheAnswers(services, id, join(session.dir, "native-answers.jsonl"), new RegExp(`${mark}-r\\d+-n\\d{4}-t\\d+`)));
  const clusterOf = async (stream: string): Promise<Json> => ((await streams.info(stream)) as unknown as Json).cluster ?? {};
  let [looksInARow, whole, lastLook]: [number, number, string] = [0, 0, "none"];
  const areAllCurrent = async (): Promise<true | undefined> => {
    const { asked, behind } = await manager.notWhole().catch((error: unknown) => ({ asked: 0, behind: [`no answer: ${String(error).slice(0, 200)}`] }));
    lastLook = `${asked} asked, behind: ${behind.slice(0, 12).join(", ")}`;
    looksInARow = behind.length === 0 ? looksInARow + 1 : 0;
    whole = asked;
    return looksInARow >= 2 ? true : undefined;
  };
  /** A store that is not whole yet when the next server stops would be two failures at once. */
  const allCurrent = (looks = 2): Promise<true> => {
    looksInARow = 2 - looks;
    return until("each store and consumer to have its copies up to date", areAllCurrent, 240_000).catch((error: unknown) => {
      throw new Refusal(`The servers did not come back whole (${lastLook}): ${String(error).slice(0, 400)}`);
    });
  };
  const asksTheRig = async (what: "stop" | "start", words: string): Promise<readonly [number, number]> => {
    const answer = join(services.tokens, what === "stop" ? "server-stopped" : "server-started");
    const asked = join(services.tokens, `server-${what}`);
    rmSync(answer, { force: true });
    writeFileSync(`${asked}.tmp`, `${words}\n`);
    renameSync(`${asked}.tmp`, asked);
    const said = await until(`the rig to ${what} ${words}`, () => (existsSync(answer) ? readFileSync(answer, "utf8") : undefined), 90_000).catch((error: unknown) => {
      throw new Refusal(`The rig did not ${what} the server: ${String(error).slice(0, 400)}`);
    });
    const [from, to] = said.trim().split(" ").map(Number);
    return [from!, to!];
  };
  const pattern = (round: string): RegExp => new RegExp(`${mark}-${round}-n\\d{4}-t\\d+`);
  /** Each message of a round once for each card that holds it, in the order of the conversation. */
  const shownIn = async (round: string): Promise<readonly string[]> => {
    const every = new RegExp(pattern(round).source, "g");
    return (await session.rows(id)).flatMap((row) => row.split(/^envoy:$/m)).flatMap((card) => [...new Set([...card.matchAll(every)].map((found) => found[0]))]);
  };
  const judgedOrder = (entries: readonly Entry[], shown: readonly string[]): Json => {
    const placeOf = new Map(entries.map(({ words, seq }) => [words, seq]));
    return {
      shown: shown.length,
      missing: entries.filter(({ words }) => !shown.includes(words)).map(({ words }) => words),
      twice: [...new Set(shown.filter((words, place) => shown.indexOf(words) !== place))],
      notInTheLog: shown.filter((words) => !placeOf.has(words)),
      late: lateIn(shown, placeOf),
    };
  };
  const ofEachRound = new Map<string, readonly Entry[]>();

  await allCurrent();
  const rounds: Json[] = [];
  const plays = async (number: number): Promise<void> => {
    const round = `r${String(number).padStart(2, "0")}`;
    const signal = number % 2 === 1 ? "KILL" : "TERM";
    const wholeAtStart = whole;
    const leader = String((await steady("the leader", () => clusterOf(target))).leader);
    const from = (await steady("the end of the log", () => streams.info(LOG))).state.last_seq + 1;
    const mailFrom = (await steady("the end of the mailboxes", () => streams.info(MAIL))).state.last_seq + 1;
    const failed: Json[] = [];
    const taken: { readonly words: string; readonly seq: number }[] = [];
    let unwatched: string | undefined;
    const firstSeen = new Map<string, number>();
    const sends: { readonly number: number; readonly firstTry: number; readonly takenAfterMs: number; readonly tries: number }[] = [];
    let isOver = false;
    let isDense = true;
    let isWatching = true;
    const writes = async (): Promise<number> => {
      let sent = 0;
      for (; !isOver; sent += 1) {
        const firstTry = Date.now();
        for (let attempt = 1; ; attempt += 1) {
          const words = `${mark}-${round}-n${String(sent + 1).padStart(4, "0")}-t${attempt}`;
          const at = Date.now();
          const isTaken = await relay.publish(id, words).then(({ ack }) => taken.push({ words, seq: Number(ack.seq) }) > 0, (error: unknown) => {
            failed.push({ words, at, ms: Date.now() - at, error: String(error).slice(0, 200) });
            return false;
          });
          if (isTaken) {
            sends.push({ number: sent + 1, firstTry, takenAfterMs: Date.now() - firstTry, tries: attempt });
            break;
          }
          if (Date.now() - firstTry > TAKES_NOTHING_MS) throw new Refusal(`The log takes no message any more: ${JSON.stringify(failed.at(-1))}`);
          await Bun.sleep(50);
        }
        await Bun.sleep(isDense ? DENSE_MS : SPARSE_MS);
      }
      return sent;
    };
    const watches = async (): Promise<void> => {
      while (isWatching) {
        const shown = await shownIn(round).catch((error: unknown) => {
          unwatched = String(error).slice(0, 300);
          return [];
        });
        for (const words of shown) if (!firstSeen.has(words)) firstSeen.set(words, Date.now());
        await Bun.sleep(LOOK_EVERY_MS);
      }
    };
    const watching = watches();
    const sending = writes();
    sending.catch(() => undefined);
    watching.catch(() => undefined);
    let found: Json;
    try {
      await Bun.sleep(BEFORE_THE_STOP_MS);
      if (!BURSTS) await allCurrent(1);
      const leads = (await steady("the leader at the stop", () => clusterOf(target))).leader;
      if (leads !== leader) throw new Refusal(`${leads} leads ${target} at the stop, and no longer ${leader}`);
      const [signalledAt, goneAt] = await asksTheRig("stop", `${leader} ${signal}`);
      if (BURSTS) setTimeout(() => (isDense = false), 1_000);
      const nextLeader = await until("another server to lead the store", async () => {
        const now = await clusterOf(target).then((cluster) => cluster.leader, () => undefined);
        return typeof now === "string" && now !== "" && now !== leader ? now : undefined;
      }, 90_000).catch((error: unknown) => {
        throw new Refusal(`No other server leads ${target}: ${String(error).slice(0, 400)}`);
      });
      const ledAgainAt = Date.now();
      isDense = false;
      await Bun.sleep(Math.max(GOES_ON_MS, goneAt + IS_AWAY_MS - Date.now()));
      const [startedAt, backAt] = await asksTheRig("start", leader);
      await Bun.sleep(GOES_ON_MS);
      isOver = true;
      const sent = await sending;
      const entries = await entriesOf(manager, LOG, from, pattern(round), `notifications.agent.${id}`);
      await until("the conversation to show every message of the log", async () => {
        const shown = new Set(await shownIn(round).catch(() => []));
        return entries.every(({ words }) => shown.has(words)) ? true : undefined;
      }, SHOWN_MS).catch(() => undefined);
      await Bun.sleep(LOOK_EVERY_MS * 2);
      const shown = await shownIn(round);
      const copies = isOnNative ? await entriesOf(manager, MAIL, mailFrom, pattern(round), `notifications.envoy.mailbox.session.${id}.`) : [];
      ofEachRound.set(round, entries);
      const placeOf = new Map(entries.map(({ words, seq }) => [words, seq]));
      /** What the store whose leader stops took, so that the stop is seen to meet its writes. */
      const written = (target === LOG ? entries : copies).map(({ at }) => at);
      const [lastBefore, firstAfter] = [Math.max(...written.filter((at) => at <= goneAt)), Math.min(...written.filter((at) => at > goneAt))];
      const waits = entries.flatMap(({ words, at }) => (firstSeen.has(words) ? [{ words, ms: firstSeen.get(words)! - at }] : [])).sort((left, right) => right.ms - left.ms);
      found = {
        round,
        signal,
        leader,
        nextLeader,
        goneAfterMs: goneAt - signalledAt,
        ledAgainAfterMs: ledAgainAt - signalledAt,
        awayMs: startedAt - goneAt,
        backAfterMs: backAt - startedAt,
        sent,
        failed: failed.length,
        firstFailures: failed.slice(0, 3),
        wholeBefore: wholeAtStart,
        signalledAt,
        inTheLog: entries.length,
        writtenBefore: written.filter((at) => at < signalledAt).length,
        writtenWhileAway: written.filter((at) => at > goneAt && at < startedAt).length,
        lastWriteBeforeMs: goneAt - lastBefore,
        firstWriteAfterMs: firstAfter - goneAt,
        takenAndLost: taken.filter(({ words, seq }) => placeOf.get(words) !== seq),
        neverSeen: entries.filter(({ words }) => !firstSeen.has(words)).length,
        unwatched: unwatched ?? null,
        storedAgain: entries.filter(({ words }) => !words.endsWith("-t1")).length,
        copies: copies.length,
        copiedLate: lateIn(copies.map(({ words }) => words), placeOf),
        ...judgedOrder(entries, shown),
        longestWaits: waits.slice(0, 3),
        medianWaitMs: waits[Math.floor(waits.length / 2)]?.ms ?? null,
      };
      record(join(session.dir, "server-stops-order.jsonl"), { round, entries, copies, shown, sends });
    } finally {
      isOver = true;
      isWatching = false;
      await watching.catch(() => undefined);
      await sending.catch(() => undefined);
    }
    rounds.push(found);
    record(join(session.dir, "server-stops-rounds.jsonl"), { at: Date.now(), ...found });
    console.log(`native-server-stops-round ${JSON.stringify({ ...found, firstFailures: undefined })}`);
    if (found.writtenBefore < STORED_BEFORE_MIN || found.writtenWhileAway < STORED_WHILE_AWAY_MIN || (PACE_MS <= 100 && !(found.lastWriteBeforeMs < BEFORE_THE_STOP_MS))) throw new Refusal(`Too few messages flowed around the stop: ${JSON.stringify(found).slice(0, 900)}`);
    await Bun.sleep(SETTLES_MS);
    await allCurrent();
  };
  let endedBy: unknown;
  for (let number = 1; number <= ROUNDS && endedBy === undefined; number += 1) await plays(number).catch((error: unknown) => void (endedBy = error ?? "unknown"));
  if (rounds.length === 0) throw endedBy;
  await Bun.sleep(LATE_COPIES_MS);
  for (const each of rounds) {
    const entries = ofEachRound.get(each.round)!;
    Object.assign(each, { shownAtFirst: each.shown }, judgedOrder(entries, await shownIn(each.round)));
    record(join(session.dir, "server-stops-rounds.jsonl"), { at: Date.now(), isAtTheEnd: true, ...each });
  }
  await session.capture("final-native");
  const lines = await told(session, id);
  const answers = await watches.pop()?.();
  const sum = (of: (each: Json) => number): number => rounds.reduce((all, each) => all + of(each), 0);
  const found = {
    path,
    store,
    rounds: rounds.length,
    inTheLog: sum((each) => each.inTheLog),
    shown: sum((each) => each.shown),
    late: sum((each) => each.late.length),
    roundsWithALateOne: rounds.filter((each) => each.late.length > 0).map((each) => each.round),
    copiedLate: sum((each) => each.copiedLate.length),
    missing: sum((each) => each.missing.length),
    twice: sum((each) => each.twice.length),
    notInTheLog: sum((each) => each.notInTheLog.length),
    takenAndLost: sum((each) => each.takenAndLost.length),
    endedBy: endedBy === undefined ? null : String(endedBy).slice(0, 600),
    failedSends: sum((each) => each.failed),
    storedAgain: sum((each) => each.storedAgain),
    longestWaitMs: Math.max(...rounds.map((each) => each.longestWaits[0]?.ms ?? 0)),
    answers: answers ?? null,
    frames: relayFrames(session, [id], [mark]),
    losses: lossesIn(A_LOSS, lines),
    otherLines: lines.filter((line) => !A_LOSS.test(line)).map((line) => line.slice(0, 300)),
  };
  judged(session, "server-stops.jsonl", "native-server-stops", found);
  assert.equal(found.frames > 0, !isOnNative, isOnNative ? "The relay carried a message" : "The relay carried no message");
  assert.deepEqual([found.missing, found.notInTheLog], [0, 0], `The conversation lacks ${found.missing} messages of the log, and shows ${found.notInTheLog} that the log does not hold`);
  assert.equal(found.late, 0, `${found.late} messages came after a later one of the log, in ${found.roundsWithALateOne.length} of ${found.rounds} rounds`);
  assert.equal(found.twice, 0, `${found.twice} messages show more than once`);
  assert.equal(found.takenAndLost, 0, `The log has lost ${found.takenAndLost} messages that it had taken`);
  if (endedBy !== undefined) throw endedBy;
}
