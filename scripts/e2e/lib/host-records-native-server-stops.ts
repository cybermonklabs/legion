import { strict as assert } from "node:assert";
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { A_LOSS, judged, lossesIn, type NativeSession, relayFrames, told } from "./host-records-native-checks";
import { SESSION_RECORDS } from "./host-records-native-loss";
import { marker, servicesOf } from "./host-records-pi-real-native";
import type { StreamsOfTheRig } from "./host-records-relay-wire";
import { type Json, Refusal, record, until } from "./host-records-runtime";

const LOG = "ENVOY_NOTIFICATIONS";
const MAIL = "ENVOY_MAILBOXES";
const ROUNDS = 8;
/** The sender writes its next message this long after the log has taken the one before: close together around the stop, and then less so. */
const DENSE_MS = 10;
const SPARSE_MS = 120;
const BEFORE_THE_STOP_MS = 1_500;
const IS_AWAY_MS = 10_000;
const GOES_ON_MS = 3_000;
const SHOWN_MS = 240_000;
const LOOK_EVERY_MS = 400;
const STORED_WHILE_AWAY_MIN = 10;

interface Entry {
  readonly words: string;
  readonly seq: number;
  readonly at: number;
}

/** A read that a stopped server may refuse for a time. */
const steady = <T>(what: string, read: () => Promise<T>, ms = 90_000): Promise<T> => {
  let last: unknown;
  return until(what, () => read().then((value) => ({ value }), (error: unknown) => void (last = error)), ms, () => String(last).slice(0, 400)).then(({ value }) => value);
};

/** Every message of this case that a stream holds from a place on, in the order of the stream. */
async function entriesOf({ streams }: StreamsOfTheRig, stream: string, from: number, pattern: RegExp, prefix: string): Promise<readonly Entry[]> {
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
function lateIn(order: readonly string[], placeOf: ReadonlyMap<string, number>): readonly Json[] {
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
  const services = servicesOf(session) as ReturnType<typeof servicesOf> & { readonly stopsServers?: boolean };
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
  const clusterOf = async (stream: string): Promise<Json> => ((await streams.info(stream)) as unknown as Json).cluster ?? {};
  const areAllCurrent = async (): Promise<true | undefined> => {
    for (const stream of [LOG, MAIL, SESSION_RECORDS]) {
      const { leader, replicas = [] } = await clusterOf(stream);
      if (!leader || replicas.length !== 2 || replicas.some((each: Json) => each.current !== true || each.offline === true)) return undefined;
    }
    return true;
  };
  const allCurrent = (): Promise<true> =>
    until("each store to have its three copies", () => areAllCurrent().catch(() => undefined), 240_000).catch((error: unknown) => {
      throw new Refusal(`The servers did not come back whole: ${String(error).slice(0, 600)}`);
    });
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
  const cards = async (): Promise<readonly string[]> => (await session.rows(id)).flatMap((row) => row.split(/^envoy:$/m));
  const shownIn = async (round: string): Promise<readonly string[]> => (await cards()).flatMap((card) => card.match(pattern(round))?.[0] ?? []);

  await allCurrent();
  const rounds: Json[] = [];
  for (let number = 1; number <= ROUNDS; number += 1) {
    const round = `r${String(number).padStart(2, "0")}`;
    const signal = number % 2 === 1 ? "KILL" : "TERM";
    const leader = String((await steady("the leader", () => clusterOf(target))).leader);
    const from = (await steady("the end of the log", () => streams.info(LOG))).state.last_seq + 1;
    const mailFrom = (await steady("the end of the mailboxes", () => streams.info(MAIL))).state.last_seq + 1;
    const failed: Json[] = [];
    const firstSeen = new Map<string, number>();
    let isOver = false;
    let isDense = true;
    let isWatching = true;
    const sends = async (): Promise<number> => {
      let sent = 0;
      for (; !isOver; sent += 1) {
        for (let attempt = 1; ; attempt += 1) {
          const words = `${mark}-${round}-n${String(sent + 1).padStart(4, "0")}-t${attempt}`;
          const at = Date.now();
          const isTaken = await relay.publish(id, words).then(() => true, (error: unknown) => {
            failed.push({ words, at, ms: Date.now() - at, error: String(error).slice(0, 200) });
            return false;
          });
          if (isTaken) break;
          if (failed.length > 500) throw new Refusal(`The log takes no message any more: ${JSON.stringify(failed.at(-1))}`);
          await Bun.sleep(50);
        }
        await Bun.sleep(isDense ? DENSE_MS : SPARSE_MS);
      }
      return sent;
    };
    const watches = async (): Promise<void> => {
      while (isWatching) {
        for (const words of await shownIn(round)) if (!firstSeen.has(words)) firstSeen.set(words, Date.now());
        await Bun.sleep(LOOK_EVERY_MS);
      }
    };
    const watching = watches();
    const sending = sends();
    sending.catch(() => undefined);
    watching.catch(() => undefined);
    let found: Json;
    try {
      await Bun.sleep(BEFORE_THE_STOP_MS);
      const [signalledAt, goneAt] = await asksTheRig("stop", `${leader} ${signal}`);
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
        const shown = new Set(await shownIn(round));
        return entries.every(({ words }) => shown.has(words)) ? true : undefined;
      }, SHOWN_MS).catch(() => undefined);
      await Bun.sleep(LOOK_EVERY_MS * 2);
      const shown = await shownIn(round);
      const copies = isOnNative ? await entriesOf(manager, MAIL, mailFrom, pattern(round), `notifications.envoy.mailbox.session.${id}.`) : [];
      const placeOf = new Map(entries.map(({ words, seq }) => [words, seq]));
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
        inTheLog: entries.length,
        storedBefore: entries.filter(({ at }) => at < signalledAt).length,
        storedWhileAway: entries.filter(({ at }) => at > goneAt && at < startedAt).length,
        storedAgain: entries.filter(({ words }) => !words.endsWith("-t1")).length,
        copies: copies.length,
        copiedLate: lateIn(copies.map(({ words }) => words), placeOf),
        shown: shown.length,
        missing: entries.filter(({ words }) => !shown.includes(words)).map(({ words }) => words),
        twice: [...new Set(shown.filter((words, place) => shown.indexOf(words) !== place))],
        notInTheLog: shown.filter((words) => !placeOf.has(words)),
        late: lateIn(shown, placeOf),
        longestWaits: waits.slice(0, 3),
        medianWaitMs: waits[Math.floor(waits.length / 2)]?.ms ?? null,
      };
      record(join(session.dir, "server-stops-order.jsonl"), { round, entries, copies, shown });
    } finally {
      isOver = true;
      isWatching = false;
      await watching.catch(() => undefined);
      await sending.catch(() => undefined);
    }
    rounds.push(found);
    record(join(session.dir, "server-stops-rounds.jsonl"), { at: Date.now(), ...found });
    console.log(`native-server-stops-round ${JSON.stringify({ ...found, firstFailures: undefined })}`);
    if (found.storedBefore < STORED_WHILE_AWAY_MIN || found.storedWhileAway < STORED_WHILE_AWAY_MIN) throw new Refusal(`Too few messages flowed around the stop: ${JSON.stringify(found).slice(0, 900)}`);
    await allCurrent();
  }

  await session.capture("final-native");
  const lines = await told(session, id);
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
    failedSends: sum((each) => each.failed),
    storedAgain: sum((each) => each.storedAgain),
    longestWaitMs: Math.max(...rounds.map((each) => each.longestWaits[0]?.ms ?? 0)),
    frames: relayFrames(session, [id], [mark]),
    losses: lossesIn(A_LOSS, lines),
    otherLines: lines.filter((line) => !A_LOSS.test(line)).map((line) => line.slice(0, 300)),
  };
  judged(session, "server-stops.jsonl", "native-server-stops", found);
  assert.equal(found.frames > 0, !isOnNative, isOnNative ? "The relay carried a message" : "The relay carried no message");
  assert.deepEqual([found.missing, found.notInTheLog], [0, 0], `The conversation lacks ${found.missing} messages of the log, and shows ${found.notInTheLog} that the log does not hold`);
  assert.equal(found.late, 0, `${found.late} messages came after a later one of the log, in ${found.roundsWithALateOne.length} of ${found.rounds} rounds`);
  assert.equal(found.twice, 0, `${found.twice} messages show more than once`);
}
