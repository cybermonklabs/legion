import assert from "node:assert/strict";
import { join } from "node:path";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, rowText, until } from "./host-records-runtime";

const IN_THE_TURN_MS = 5_000;
const QUIET_MS = 5_000;
const CARD = /^envoy:$/m;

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

interface Retried {
  readonly words: string;
  readonly deliveries: readonly Json[];
  readonly shown: readonly string[];
}

function sentAs({ data }: Json): { readonly attempt: number; readonly mode: string } {
  const { payload } = JSON.parse(data) as Json;
  const { delivery } = (typeof payload === "string" ? JSON.parse(payload) : payload) as Json;
  return { attempt: delivery.attempt, mode: delivery.mode };
}

async function shownOnce(session: RetrySession, words: string): Promise<readonly string[]> {
  const rows = await session.rows(words);
  const cards = rows.filter((text) => CARD.test(text));
  assert.equal(
    rows.length - cards.length,
    1,
    `The person's own words did not show once: ${rows.length - cards.length} times`
  );
  assert(cards.length <= 1, `The Retry came as ${cards.length} cards`);
  return rows;
}

async function retried(session: RetrySession, first: string, other: string): Promise<Retried> {
  const { relay, id: target } = session;
  const words = session.tag(`${first}-then-${other}`);
  const attemptOf = (attempt: number): Promise<Json> =>
    until(`attempt ${attempt} of the message at the session`, () =>
      relay.deliveries.find(
        (row) =>
          row.session === target && row.data.includes(words) && sentAs(row).attempt === attempt
      )
    );
  const release = await session.works();
  const { id } = await relay.person(target, words, first);
  const original = await attemptOf(1);
  const { attempt } = await relay.retryPerson(id, other);
  const retry = await attemptOf(attempt);
  assert.deepEqual([original, retry].map(sentAs), [
    { attempt: 1, mode: first },
    { attempt, mode: other },
  ]);
  await Bun.sleep(IN_THE_TURN_MS);
  const answersInTheTurn = [original, retry].map(
    (delivery) => relay.answers(delivery).at(-1)?.data
  );
  release();
  for (const delivery of [original, retry]) await relay.done(delivery);
  await Bun.sleep(QUIET_MS);
  const shown = await shownOnce(session, words);
  record(join(session.dir, "retry-in-the-other-mode.jsonl"), {
    at: Date.now(),
    first,
    other,
    answersInTheTurn,
    cards: shown.length - 1,
  });
  return { words, deliveries: [original, retry], shown };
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

export async function piRetriedInTheOtherMode(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const unwatch = scenarios.relay.watchTurns(host.id);
  try {
    await retriedInTheOtherMode({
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
