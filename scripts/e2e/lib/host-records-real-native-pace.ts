import assert from "node:assert/strict";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import type { Host } from "./host-records-host";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, matching, Refusal, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const PROJECT = "NAT";
const MESSAGES = 200;
const LIMIT_MS = 2_000;
const LATE_MAX = MESSAGES / 100;
const CONFIRMED_WITHIN_MS = 120_000;
const LOOK_EVERY_MS = 20;
const SAVED_LOOK_EVERY = 10;
const LATE_COPY_MS = 90_000;
const LOG = "ENVOY_NOTIFICATIONS";
const RECORDS = "envoy_session_records";

interface Stored {
  readonly seq: number;
  readonly at: number;
  readonly text: string;
}

type Manager = Awaited<ReturnType<typeof jetstreamManager>>;

/** The newest message of a subject, or undefined where the stream holds none. */
export async function newestOf(manager: Manager, stream: string, subject: string): Promise<Stored | undefined> {
  const found = await manager.streams.getMessage(stream, { last_by_subj: subject }).catch((error: unknown) => {
    if (/no message found|10037/i.test(String(error))) return null;
    throw error;
  });
  return found ? { seq: found.seq, at: found.time.getTime(), text: new TextDecoder().decode(found.data) } : undefined;
}

/** The last message of the log that the session has confirmed, and when the servers stored that. */
export async function confirmedPlace(manager: Manager, session: string): Promise<{ readonly seq: number; readonly at: number } | undefined> {
  const saved = await newestOf(manager, `KV_${RECORDS}`, `$KV.${RECORDS}.session.${session}`);
  if (saved === undefined || saved.text === "") return undefined;
  const seq: unknown = JSON.parse(saved.text).place?.log_seq;
  return Number.isSafeInteger(seq) ? { seq: seq as number, at: saved.at } : undefined;
}

interface Paced {
  readonly host: Host;
  readonly relay: PiScenarios["relay"];
  readonly rows: () => Promise<readonly string[]>;
  readonly isFree: (words: string) => Promise<boolean>;
}

/**
 * A free session on native that gets its topic's messages one by one, each once Envoy has saved that the one before is confirmed. Both
 * times are the servers' own: when the log stored the message, and when the read service wrote the session's confirmed place.
 */
async function paced({ host, relay, rows, isFree }: Paced): Promise<void> {
  const manager = await jetstreamManager(relay.connection);
  const last = (stream: string, subject: string): Promise<Stored | undefined> => newestOf(manager, stream, subject);
  const issue = await relay.ensureIssue(PROJECT, "A topic of a free session on native");
  const topic = `notifications.dispatch.issue.${PROJECT}.${issue}.comment.created`;
  const followed = await host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`);
  await until(
    `the list of ${host.id} to name ${topic}`,
    async () => ((await last(LOG, `notifications.envoy.list.${host.id}`).catch(() => undefined))?.text.includes(issue) ? true : undefined),
    120_000
  );
  await followed();
  const place = (): ReturnType<typeof confirmedPlace> => confirmedPlace(manager, host.id);
  await place();
  const times: { readonly words: string; readonly seq: number; readonly confirmedMs: number }[] = [];
  const inDatabase: boolean[] = [];
  const mark = `HOST-RECORDS-paced-${host.id}`;
  for (let number = 1; number <= MESSAGES; number += 1) {
    await until(`the agent to be free before message ${number}`, async () => ((await isFree(times.at(-1)?.words ?? topic)) ? true : undefined), 60_000);
    const words = `${mark}-${String(number).padStart(3, "0")}`;
    await relay.commentIssue(issue, words);
    const stored = await until(
      `the log to hold ${words}`,
      async () => {
        const newest = await last(LOG, topic).catch(() => undefined);
        return newest?.text.includes(words) ? newest : undefined;
      },
      60_000
    );
    const from = Date.now();
    let unread: unknown;
    const look = (known: Awaited<ReturnType<typeof place>>): ReturnType<typeof place> =>
      place().then(
        (read) => {
          unread = undefined;
          return read;
        },
        (error: unknown) => {
          unread = error;
          return known;
        }
      );
    let now = await look(undefined);
    while (now === undefined || now.seq < stored.seq) {
      if (unread !== undefined && Date.now() - from >= CONFIRMED_WITHIN_MS) throw new Refusal(`The servers did not say the session's place: ${String(unread)}`);
      assert(Date.now() - from < CONFIRMED_WITHIN_MS, `${words} at place ${stored.seq} is not confirmed after ${CONFIRMED_WITHIN_MS} ms; the saved place is ${now?.seq}`);
      await Bun.sleep(LOOK_EVERY_MS);
      now = await look(now);
    }
    const timed = { words, seq: stored.seq, confirmedMs: now.at - stored.at };
    times.push(timed);
    const isSaved = number % SAVED_LOOK_EVERY === 0 ? (await rows()).some((text) => text.includes(words)) : undefined;
    if (isSaved !== undefined) inDatabase.push(isSaved);
    record(join(host.dir, "paced.jsonl"), { at: Date.now(), ...timed, storedAt: stored.at, confirmedAt: now.at, isSaved });
  }
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  const sorted = times.map(({ confirmedMs }) => confirmedMs).sort((left, right) => left - right);
  const shown = await rows();
  const counts = times.map(({ words }) => shown.filter((text) => text.includes(words)).length);
  const summary = {
    messages: times.length,
    relayFrames: relay.deliveries.filter((row) => row.session === host.id && String(row.data).includes(mark)).length,
    over: sorted.filter((ms) => ms > LIMIT_MS).length,
    medianMs: sorted[Math.floor(sorted.length / 2)],
    p99Ms: sorted[Math.ceil(sorted.length * 0.99) - 1],
    longestMs: sorted.at(-1),
    shownOnce: counts.filter((count) => count === 1).length,
    notShown: counts.filter((count) => count === 0).length,
    inTheDatabaseSoonAfter: `${inDatabase.filter(Boolean).length} of ${inDatabase.length}`,
  };
  record(join(host.dir, "paced-summary.jsonl"), { at: Date.now(), ...summary });
  console.log(`native-paced ${JSON.stringify(summary)}`);
  assert.equal(summary.relayFrames, 0, "The relay carried a message to a session on native");
  assert(sorted.every((ms) => ms >= 0), "A confirmation is older than its message");
  assert.equal(summary.shownOnce, MESSAGES, `The conversation shows ${summary.shownOnce} of ${MESSAGES} messages once`);
  assert(inDatabase.every(Boolean), `The session database held ${summary.inTheDatabaseSoonAfter} messages soon after they were confirmed`);
  assert(summary.over <= LATE_MAX, `${summary.over} of ${MESSAGES} messages were confirmed after more than ${LIMIT_MS} ms`);
}

function needsNative(realServices: string | undefined): void {
  if (!realServices || process.env.HOST_RECORDS_NATIVE_SERVERS !== "real")
    throw new Refusal("This case needs HOST_RECORDS_REAL_SERVICES=yes and HOST_RECORDS_NATIVE_SERVERS=real");
}

export async function piPacedOnNative(scenarios: PiScenarios, dir: string): Promise<void> {
  needsNative(scenarios.rig.realServices);
  const host = scenarios.pi(dir, { storage: "sql" });
  await host.start(false, undefined, false);
  await (await host.promptStarted("HOST-RECORDS-START-1"))();
  await paced({
    host,
    relay: scenarios.relay,
    rows: async () => (await scenarios.rows(host, "HOST-RECORDS-paced-")).map((row) => JSON.stringify(row)),
    isFree: async (words) => {
      if (scenarios.door.requests(words).length === 0) return false;
      const { streaming, settled, queued } = await host.state();
      return streaming === false && settled === true && queued === 0;
    },
  });
}

/** A session in a terminal, since one under Legion's bridge never takes the native path. Legion's launcher keeps it in the session database. */
export async function claudePacedOnNative(scenarios: Scenarios, dir: string): Promise<void> {
  needsNative(scenarios.rig.realServices);
  const host = scenarios.host(dir, true);
  host.localKeeper = true;
  await host.start(false, undefined, false);
  const isOver = async (words: string): Promise<boolean> => {
    const conversation = jsonl(await host.file("transcript"));
    const from = conversation.findIndex((row) => JSON.stringify(row).includes(words));
    return from >= 0 && conversation.slice(from).some((row) => row.subtype === "turn_duration");
  };
  await host.prompt("HOST-RECORDS-START-1");
  await until("the first turn to end", async () => ((await isOver("HOST-RECORDS-START-1")) ? true : undefined), 120_000);
  await paced({
    host,
    relay: scenarios.relay,
    rows: async () => matching(await host.stored("transcript"), host.id, "HOST-RECORDS-paced-").map((row: Json) => JSON.stringify(row)),
    isFree: isOver,
  });
  const stores = jsonl(await host.stored("records")).flatMap((row) => row.payload?.outcome?.effect?.receipt?.fence?.kind ?? []);
  const keeper = stores.filter((kind) => kind === "keeper").length;
  console.log(`native-paced-records ${JSON.stringify({ keeper, other: stores.length - keeper })}`);
  assert(keeper > 0 && keeper === stores.length, "The session's records name another store than the one that Legion's launcher keeps");
}
