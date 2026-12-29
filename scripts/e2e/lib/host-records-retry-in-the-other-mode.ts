import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { watchForRow } from "./host-records-kill-at-the-row";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, rowText, until } from "./host-records-runtime";

const IN_THE_TURN_MS = 5_000;
const QUIET_MS = 5_000;
const KILLS = 12;
const CARD = /^envoy:$/m;
const CARD_ATTEMPT = /^ *attempt: (\d+)$/m;
const STAYS_HIDDEN = /before its plugin was updated/;

/** A running session of one host, whose agent the model can keep at work. */
export interface RetrySession {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly tag: (label: string) => string;
  /** Starts a turn that the model holds until the returned function is called. */
  readonly works: () => Promise<() => void>;
  /** The text of each row that shows the words, in order. */
  readonly rows: (words: string) => Promise<readonly string[]>;
  /** Kills the host and starts it again on the same session. */
  readonly restart: () => Promise<void>;
  readonly capture: (label: string) => Promise<void>;
}
/** A session that began on the released build. */
export type UpgradedSession = Omit<RetrySession, "works">;
/** A person's message that the released build showed, with the mode that it was not sent in. */
export interface ShownInOneMode {
  readonly words: string;
  readonly id: string;
  readonly other: "steer" | "aside";
}

interface SentTwice {
  readonly words: string;
  /** The attempt that Dispatch gave the session, which is the person's own line. */
  readonly taken: number;
  /** The message and its Retry, in this order. */
  readonly deliveries: readonly [Json, Json];
}

interface Retried extends SentTwice {
  readonly shown: readonly string[];
}

function sentAs({ data }: Json): { readonly attempt: number; readonly mode: string } {
  const { payload } = JSON.parse(data) as Json;
  const { delivery } = (typeof payload === "string" ? JSON.parse(payload) : payload) as Json;
  return { attempt: delivery.attempt, mode: delivery.mode };
}

function attemptAt(
  { relay, id: target }: UpgradedSession,
  words: string,
  attempt: number
): Promise<Json> {
  return until(`attempt ${attempt} of the message at the session`, () =>
    relay.deliveries.find(
      (row) => row.session === target && row.data.includes(words) && sentAs(row).attempt === attempt
    )
  );
}

async function takenAttempt(relay: Relay, messageId: string): Promise<number | undefined> {
  const { message } = await relay.messageThread(messageId);
  return (message.deliveries as Json[]).find((each) => each.accepted_at !== null)?.attempt;
}

async function shownOnce(
  session: RetrySession,
  words: string,
  taken: number
): Promise<readonly string[]> {
  const rows = await session.rows(words);
  const cards = rows.filter((text) => CARD.test(text));
  assert.equal(
    rows.length - cards.length,
    1,
    `The person's own words did not show once: ${rows.length - cards.length} times`
  );
  assert(cards.length <= 1, `The other attempt came as ${cards.length} cards`);
  for (const card of cards)
    assert.notEqual(
      Number(CARD_ATTEMPT.exec(card)?.[1]),
      taken,
      "A card shows the attempt that already stands as the person's line"
    );
  return rows;
}

/** Sends a message and its Retry to an agent at work. The returned function ends the agent's turn. */
async function sentInTheTurn(
  session: RetrySession,
  first: string,
  other: string,
  waitsForTheFirst = false
): Promise<SentTwice & { readonly release: () => void }> {
  const { relay, id: target } = session;
  const words = session.tag(`${first}-then-${other}`);
  const release = await session.works();
  const { id } = await relay.person(target, words, first);
  const original = await attemptAt(session, words, 1);
  if (waitsForTheFirst)
    await until("Dispatch to give the session the first attempt", () => takenAttempt(relay, id));
  const { attempt } = await relay.retryPerson(id, other);
  const retry = await attemptAt(session, words, attempt);
  assert.deepEqual([original, retry].map(sentAs), [
    { attempt: 1, mode: first },
    { attempt, mode: other },
  ]);
  const taken = await until("Dispatch to give the session an attempt", () =>
    takenAttempt(relay, id)
  );
  await Bun.sleep(IN_THE_TURN_MS);
  return { words, taken, deliveries: [original, retry], release };
}

async function retried(session: RetrySession, first: string, other: string): Promise<Retried> {
  const { relay } = session;
  const { words, taken, deliveries, release } = await sentInTheTurn(session, first, other);
  const answersInTheTurn = deliveries.map((delivery) => relay.answers(delivery).at(-1)?.data);
  release();
  for (const delivery of deliveries) await relay.done(delivery);
  await Bun.sleep(QUIET_MS);
  const shown = await shownOnce(session, words, taken);
  record(join(session.dir, "retry-in-the-other-mode.jsonl"), {
    at: Date.now(),
    taken,
    first,
    other,
    answersInTheTurn,
    cards: shown.length - 1,
  });
  return { words, taken, deliveries, shown };
}

/** The agent works, a person sends a message, and sends it again in the other mode before the turn ends. */
export async function retriedInTheOtherMode(session: RetrySession): Promise<void> {
  const sent = [await retried(session, "steer", "aside"), await retried(session, "aside", "steer")];
  await session.capture("retried");
  await session.restart();
  for (const { deliveries } of sent)
    for (const delivery of deliveries)
      await session.relay.done(await session.relay.redeliver(delivery));
  await Bun.sleep(QUIET_MS);
  for (const { words, shown } of sent)
    assert.deepEqual(
      await session.rows(words),
      shown,
      "After a restart the message or its Retry showed again"
    );
  await session.capture("restarted");
}

/** Sends one message as a Send and one as an Aside, and returns them once the running build has shown them. */
export async function shownInEachMode(
  session: UpgradedSession
): Promise<readonly ShownInOneMode[]> {
  const { relay, id: target, tag, rows } = session;
  const sent: ShownInOneMode[] = [];
  for (const [mode, other] of [
    ["steer", "aside"],
    ["aside", "steer"],
  ] as const) {
    const words = tag(`shown-as-${mode}`);
    const { id } = await relay.person(target, words, mode);
    await relay.done(await attemptAt(session, words, 1));
    await until(
      `the released build to show the ${mode}`,
      async () => ((await rows(words)).length === 1 ? true : undefined),
      120_000
    );
    sent.push({ words, id, other });
  }
  return sent;
}

/** What Dispatch tells the person of a message: the word on an attempt, and each reply. */
async function toldOf(relay: Relay, id: string): Promise<readonly Json[]> {
  const { message, replies = [] } = await relay.messageThread(id);
  return [
    ...(message.deliveries as Json[])
      .filter(({ error }) => typeof error === "string" && error !== "")
      .map(({ attempt, error }) => ({ attempt, words: error })),
    ...(replies as Json[])
      .filter(({ in_reply_to }) => in_reply_to === id)
      .map(({ body }) => ({ words: body })),
  ];
}

/** After the upgrade the person sends each message again in its other mode. It stays hidden, and Dispatch says so exactly once. */
export async function hiddenAndToldOnce(
  session: UpgradedSession,
  sent: readonly ShownInOneMode[]
): Promise<void> {
  const { relay, dir, rows } = session;
  const retries: Json[] = [];
  for (const { words, id, other } of sent) {
    const { attempt } = await relay.retryPerson(id, other);
    const retry = await attemptAt(session, words, attempt);
    await relay.done(retry);
    retries.push(retry);
  }
  const check = async (step: string): Promise<void> => {
    for (const { words, id } of sent) {
      const told = await toldOf(relay, id);
      const shown = (await rows(words)).length;
      record(join(dir, "hidden-retries.jsonl"), { step, words, shown, told });
      assert.equal(shown, 1, "A message that the released build showed did not stay hidden");
      assert(told.length > 0, "The person was not told that the Retry stays hidden");
      assert.equal(told.length, 1, `The person was told ${told.length} times of a hidden Retry`);
      assert.match(told[0]!.words, STAYS_HIDDEN, "The person was told something else");
    }
  };
  await Bun.sleep(QUIET_MS);
  await check("sent-again");
  await session.restart();
  for (const retry of retries) await relay.done(await relay.redeliver(retry));
  await Bun.sleep(QUIET_MS);
  await check("restarted");
}

async function withPiSession(
  scenarios: PiScenarios,
  dir: string,
  run: (host: PiHost, session: RetrySession) => Promise<void>
): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const unwatch = scenarios.relay.watchTurns(host.id);
  try {
    await run(host, {
      relay: scenarios.relay,
      id: host.id,
      dir,
      tag: piTag,
      async works() {
        const { busy } = await scenarios.busyTurn(host);
        return () => scenarios.model.release(busy);
      },
      rows: async (words) => (await scenarios.rows(host, words)).map(rowText),
      restart: () => scenarios.restart(host),
      capture: (label) => host.capture(label),
    });
  } finally {
    unwatch();
  }
}

export async function piRetriedInTheOtherMode(scenarios: PiScenarios, dir: string): Promise<void> {
  await withPiSession(scenarios, dir, (_host, session) => retriedInTheOtherMode(session));
}

/** Kills the program at the person's line, and returns whether that was before its record and with `wanted` as its attempt. */
async function killedAtTheLine(
  scenarios: PiScenarios,
  host: PiHost,
  session: RetrySession,
  wanted: 1 | 2
): Promise<boolean> {
  const { relay, dir } = session;
  const { words, taken, deliveries, release } = await sentInTheTurn(
    session,
    "aside",
    "steer",
    wanted === 1
  );
  const file = host.journalFile();
  assert(file !== undefined, "The session has no journal file");
  const { pid } = await host.state();
  const stopped = await watchForRow({
    file,
    words,
    pid,
    evidence: join(dir, `row-watch-${randomUUID()}`),
  });
  release();
  await stopped();
  const { event_id: eventId } = JSON.parse(deliveries[taken === 1 ? 0 : 1].data);
  const isRecorded = (await scenarios.records(host, "completion")).some(
    ({ payload }) => payload.identity.eventId === eventId
  );
  record(join(dir, "retry-killed-at-the-row.jsonl"), {
    at: Date.now(),
    words,
    wanted,
    taken,
    isRecorded,
  });
  await shownOnce(session, words, taken);
  await session.capture("at-the-line");
  await session.restart();
  for (const { attempt } of deliveries.map(sentAs))
    await until(
      `attempt ${attempt} of ${words} to end`,
      () =>
        relay.deliveries.some(
          (row) =>
            row.session === session.id &&
            row.data.includes(words) &&
            sentAs(row).attempt === attempt &&
            relay.answers(row).some(({ data }) => data === "done")
        ) || undefined,
      120_000
    );
  await Bun.sleep(QUIET_MS);
  const shown = await shownOnce(session, words, taken);
  for (const delivery of deliveries) await relay.done(await relay.redeliver(delivery));
  await Bun.sleep(QUIET_MS);
  assert.deepEqual(
    await session.rows(words),
    shown,
    "A copy of the message or of its Retry showed again"
  );
  await session.capture(`after-the-kill-${taken}`);
  return taken === wanted && !isRecorded;
}

/** A message and its Retry wait for the end of the turn, and the program is killed between the person's line and its record. */
export async function piRetryKilledAtTheRow(scenarios: PiScenarios, dir: string): Promise<void> {
  await withPiSession(scenarios, dir, async (host, session) => {
    for (const wanted of [1, 2] as const) {
      let isBetween = false;
      for (let count = 1; count <= KILLS && !isBetween; count += 1)
        isBetween = await killedAtTheLine(scenarios, host, session, wanted);
      assert(
        isBetween,
        `None of ${KILLS} kills came between the line of attempt ${wanted} and its record`
      );
    }
  });
}
