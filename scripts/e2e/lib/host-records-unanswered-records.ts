import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import {
  closeSync,
  existsSync,
  openSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, until } from "./host-records-runtime";

const TOLD_AFTER_MS = 60_000;
const QUIET_MS = 75_000;
const STAYS_MS = 20_000;
const READS_WITHIN_MS = 30_000;
/** A save on a slow disk ends within this time after its last write. */
const SAVED_AFTER_MS = 5_000;
export const BEGAN = "Envoy cannot use this session's message records";
export const ENDED = "Envoy can use this session's message records again";

interface Mail {
  readonly words: string;
  readonly delivery: Json;
}

/** A running session of one host, whose records the schedule takes away and gives back. */
export interface RecordsHost {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly recordsFile: string;
  readonly tag: (label: string) => string;
  /** Sends a message, and waits until the conversation shows it and its delivery is settled. */
  readonly handle: (label: string) => Promise<Mail>;
  /** The text of each row that the conversation shows the agent, in order. */
  readonly rows: () => Promise<readonly string[]>;
  /** The notices that the host has queued for the agent. */
  readonly queued: () => string | Promise<string>;
  /** Where a notice waits for a tool call or the next prompt, so that an idle agent has not read it yet. */
  readonly noticesWait?: true;
  /** Brings the agent to the point where it reads the queued notices. */
  readonly agentReads: () => Promise<void>;
  /** How often the host has asked its records to do `operation`. */
  readonly asked: (operation: "read" | "append") => Promise<number>;
  /** Makes each `operation` of the records fail, or everything work again, also while the host is stopped. */
  readonly silence: (operation: "read" | "append" | undefined) => void;
  /** Asks the agent to follow `topic`, and does not wait for the end of that turn. */
  readonly askToFollow: (topic: string) => Promise<unknown>;
  readonly follows: (topic: string) => Promise<boolean>;
  readonly stop: () => Promise<void>;
  /** Starts the session again, and does not wait for its registration. */
  readonly start: () => Promise<void>;
  readonly capture: (label: string) => Promise<void>;
}

interface Withheld {
  readonly reason: string;
  readonly giveBack: () => void;
}

/** Takes the records away from the session that has handled `old`. */
type Withhold = (session: RecordsHost, old: Mail) => Withheld | Promise<Withheld>;

const silent: Withhold = (session) => {
  session.silence("read");
  return {
    reason: "Proof control holds read unavailable",
    giveBack: () => session.silence(undefined),
  };
};

function writeByte(file: string, at: number, byte: string): void {
  const open = openSync(file, "r+");
  try {
    writeSync(open, byte, at);
  } finally {
    closeSync(open);
  }
}

/** Damages the file only once no save is under way: the end of a save would hide the damage from the host. */
export const damaged: Withhold = async ({ recordsFile }, { delivery }) => {
  await until("the last save of the records to end", async () =>
    Date.now() - statSync(recordsFile).mtimeMs > SAVED_AFTER_MS ? true : undefined
  );
  const { event_id: eventId } = JSON.parse(delivery.data);
  const lines = readFileSync(recordsFile, "utf8").split("\n");
  const index = lines.findIndex(
    (line) => line.includes('"kind":"completion"') && line.includes(eventId)
  );
  assert(index >= 0, "The handled message has no completion to damage");
  const at = Buffer.byteLength(lines.slice(0, index).join("\n")) + (index === 0 ? 0 : 1);
  writeByte(recordsFile, at, "x");
  return {
    reason: "Invalid complete host record JSON",
    giveBack: () => writeByte(recordsFile, at, "{"),
  };
};

/** What the notice says once the file is gone: only a restart helps then, so the session is told again. */
const GONE = "The record is gone while the session runs";

const holding = (texts: readonly string[], words: string): number =>
  texts.filter((text) => text.includes(words)).length;

async function notices(session: RecordsHost, words: string): Promise<number> {
  const queued = (await session.queued()).split(words).length - 1;
  return queued + holding(await session.rows(), words);
}

async function nothingShown(
  session: RecordsHost,
  old: Mail,
  waiting: readonly string[]
): Promise<void> {
  const rows = await session.rows();
  assert.equal(
    holding(rows, old.words),
    1,
    "A handled message showed again while the records gave no answer"
  );
  for (const words of waiting) {
    assert.equal(holding(rows, words), 0, "A message showed while the records gave no answer");
    assert.equal(
      session.relay.answered(session.id, words),
      undefined,
      "A message was settled while the records gave no answer"
    );
  }
}

async function toldOnce(
  session: RecordsHost,
  { reason }: Withheld,
  since: number,
  old: Mail,
  waiting: readonly string[]
): Promise<number> {
  const before = await notices(session, ENDED);
  const told = await until(
    "the notice that the records give no answer",
    async () => {
      await nothingShown(session, old, waiting);
      return (await notices(session, BEGAN)) > before ? Date.now() : undefined;
    },
    TOLD_AFTER_MS + 90_000
  );
  assert(
    told - since > TOLD_AFTER_MS,
    `The agent was told after ${told - since} ms that its records give no answer`
  );
  await session.agentReads();
  await until(`the agent to read why its records give no answer: ${reason}`, async () =>
    (await session.rows()).some((text) => text.includes(BEGAN) && text.includes(reason))
      ? true
      : undefined
  );
  await Bun.sleep(STAYS_MS);
  await nothingShown(session, old, waiting);
  assert.deepEqual(
    { began: await notices(session, BEGAN), ended: await notices(session, ENDED) },
    { began: before + 1, ended: before },
    "The agent was not told exactly once that its records give no answer"
  );
  return told - since;
}

async function allShown(session: RecordsHost, waiting: readonly string[]): Promise<void> {
  for (const words of waiting)
    await until(
      "a message that waited for the records to be settled",
      () => session.relay.answered(session.id, words),
      180_000
    );
  const rows = await session.rows();
  assert.deepEqual(
    waiting.map((words) => holding(rows, words)),
    waiting.map(() => 1),
    "A message that waited for the records did not show once"
  );
  const places = waiting.map((words) => rows.findIndex((text) => text.includes(words)));
  assert.deepEqual(
    places,
    places.toSorted((left, right) => left - right),
    "The messages that waited for the records did not show in stored order"
  );
}

/** The agent follows a topic while no save works, so the records are asked and refuse, and no message waits. */
async function withNoneWaiting(session: RecordsHost, old: Mail): Promise<void> {
  const topic = `notifications.team.host-records-quiet-${randomUUID()}`;
  const from = await session.asked("append");
  session.silence("append");
  await session.askToFollow(topic);
  await Bun.sleep(QUIET_MS);
  const failedSaves = (await session.asked("append")) - from;
  await nothingShown(session, old, []);
  const told = [await notices(session, BEGAN), await notices(session, ENDED)];
  session.silence(undefined);
  await until("the follow whose record had to wait", async () =>
    (await session.follows(topic)) ? true : undefined
  );
  await session.handle("after-the-quiet-outage");
  record(join(session.dir, "unanswered-records.jsonl"), {
    at: Date.now(),
    step: "none-waiting",
    failedSaves,
  });
  assert(
    failedSaves > 1,
    "No save was tried again while no message waited, so nothing was refused"
  );
  assert.deepEqual(
    [...told, await notices(session, BEGAN), await notices(session, ENDED)],
    [0, 0, 0, 0],
    "An agent with no message waiting was told of its records"
  );
}

export async function withSomeWaiting(
  session: RecordsHost,
  withhold: Withhold,
  old: Mail,
  isStart: boolean
): Promise<void> {
  const { relay } = session;
  const step = isStart ? "before-a-start" : "running";
  const waiting = ["first", "second"].map((each) => session.tag(`${step}-${each}`));
  const past = await notices(session, ENDED);
  if (isStart) await session.stop();
  const withheld = await withhold(session, old);
  const sent = Date.now();
  for (const words of waiting) {
    await relay.publish(session.id, words);
    if (!isStart) await relay.delivery(session.id, words);
  }
  const since = isStart ? Date.now() : sent;
  if (isStart) await session.start();
  const copy = isStart ? undefined : await relay.redeliver(old.delivery);
  const toldAfterMs = await toldOnce(session, withheld, since, old, waiting);
  if (copy !== undefined) relay.assertHeld(copy);
  await session.capture(`${step}-held`);
  withheld.giveBack();
  await allShown(session, waiting);
  await relay.done(copy ?? (await relay.redeliver(old.delivery)));
  await session.handle(`${step}-after`);
  await session.agentReads();
  const rows = await session.rows();
  record(join(session.dir, "unanswered-records.jsonl"), {
    at: Date.now(),
    step,
    reason: withheld.reason,
    toldAfterMs,
  });
  assert.deepEqual(
    { old: holding(rows, old.words), began: holding(rows, BEGAN), ended: holding(rows, ENDED) },
    { old: 1, began: past + 1, ended: past + 1 },
    "After the records answered, the conversation does not hold each notice and the handled message once"
  );
  await session.capture(`${step}-answered`);
}

/** The records of a session give no answer: with no message waiting, with two waiting, and at a start. */
export async function silentRecords(session: RecordsHost): Promise<void> {
  const old = await session.handle("before");
  await withNoneWaiting(session, old);
  await withSomeWaiting(session, silent, old, false);
  await withSomeWaiting(session, silent, old, true);
}

/** The record of a handled message is damaged and then whole again: with two messages waiting, and at a start. */
export async function damagedRecords(session: RecordsHost): Promise<void> {
  const old = await session.handle("before");
  await withSomeWaiting(session, damaged, old, false);
  await withSomeWaiting(session, damaged, old, true);
}

/** The agent follows the notice of a damaged record file: it removes the named file while the session runs, and restarts the session. */
export async function removedRecords(session: RecordsHost): Promise<void> {
  const { recordsFile, relay } = session;
  const old = await session.handle("before");
  const waiting = ["first", "second"].map((each) => session.tag(`removed-${each}`));
  const withheld = await damaged(session, old);
  const since = Date.now();
  const deliveries: Json[] = [];
  for (const words of waiting) {
    await relay.publish(session.id, words);
    deliveries.push(await relay.delivery(session.id, words));
  }
  const toldAfterMs = await toldOnce(session, withheld, since, old, waiting);
  const notice = (await session.rows()).find((text) => text.includes(BEGAN));
  const named = notice?.match(/\((\/[^)]+)\)/)?.[1];
  assert(named !== undefined, "The notice names no file to remove");
  assert.equal(realpathSync(named), realpathSync(recordsFile), "The notice names another file");
  rmSync(named);
  const copy = await relay.redeliver(old.delivery);
  await Bun.sleep(STAYS_MS);
  relay.assertHeld(copy);
  await nothingShown(session, old, waiting);
  await session.capture("removed-while-running");
  if (session.noticesWait !== true) {
    await session.agentReads();
    // The prompt is only typed when that returns. The notice stands in the conversation once its turn has begun.
    for (const end = Date.now() + READS_WITHIN_MS; Date.now() < end && holding(await session.rows(), GONE) === 0; ) await Bun.sleep(500);
  }
  const goneShown = holding(await session.rows(), GONE);
  const goneWaits =
    session.noticesWait === true ? (await session.queued()).split(GONE).length - 1 : 0;
  await session.stop();
  const isGone = !existsSync(recordsFile);
  await session.start();
  await allShown(session, waiting);
  for (const delivery of [old.delivery, ...deliveries]) await relay.done(await relay.redeliver(delivery));
  await session.handle("removed-after");
  await session.agentReads();
  const rows = await session.rows();
  record(join(session.dir, "removed-records.jsonl"), {
    at: Date.now(),
    toldAfterMs,
    isGone,
    began: holding(rows, BEGAN),
    gone: holding(rows, GONE),
    goneShown,
    goneWaits,
    ended: holding(rows, ENDED),
    records: readFileSync(recordsFile, "utf8").split("\n").length - 1,
  });
  assert.equal(
    goneShown + goneWaits,
    1,
    "The conversation was not told once, before the restart, that the record is gone"
  );
  assert(isGone, "The running session wrote its removed record file again before the restart");
  assert.deepEqual(
    {
      old: holding(rows, old.words),
      waiting: waiting.map((words) => holding(rows, words)),
      began: holding(rows, BEGAN),
    },
    { old: 1, waiting: [1, 1], began: 1 + goneShown },
    "After the restart, the conversation does not hold each message, the notice of the damage and that of the loss once"
  );
  await session.capture("made-again");
}
