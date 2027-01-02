import { strict as assert } from "node:assert";
import { arrives, asks, judged, type NativeSession, rowsWith } from "./host-records-native-checks";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

/** Dispatch hears of a waiting message after ten seconds. */
const TOLD_WITHIN_MS = 90_000;
const STAYS_SILENT_MS = 20_000;

/**
 * The session's records can't be read, and then another agent sends a message, and later a person. Dispatch counts the person's message alone, for as long
 * as it waits, and no longer once it has come. Each of the two shows once.
 */
export async function tellsHowManyWait(session: NativeSession, silencesTheRecords: () => () => void): Promise<void> {
  const { relay, rig, log } = session;
  await session.begin();
  const id = session.id();
  await arrives(session, marker("handled-before-the-silence"));
  await asks(session);
  const from = Date.now();
  const seen: { afterMs: number; held: Json | null }[] = [];
  const held = async (): Promise<number> => {
    const response = await fetch(`${rig.dispatch}/api/v2/agents/states?id=${id}`, { headers: { "X-Dispatch-User": "host-records-proof" }, signal: AbortSignal.timeout(10_000) });
    const body = (await response.json()) as Json;
    if (!response.ok) throw new Error(`GET /api/v2/agents/states: HTTP ${response.status}: ${JSON.stringify(body).slice(0, 400)}`);
    const item = (body.items as Json[]).find(({ session_id }) => session_id === id);
    if (item === undefined) throw new Error("Dispatch does not list the session");
    const row = { afterMs: Date.now() - from, held: (item.held_messages as Json | null | undefined) ?? null };
    if (seen.length === 0 || JSON.stringify(seen.at(-1)!.held) !== JSON.stringify(row.held)) seen.push(row);
    return Number(row.held?.count ?? 0);
  };
  const reaches = (count: number, ms: number): Promise<number | null> => {
    const since = Date.now();
    return until(`Dispatch to say that ${count} messages wait`, async () => ((await held().catch(() => undefined)) === count ? Date.now() - since : undefined), ms, log).catch(() => null);
  };
  const now = (): Promise<number> => until("Dispatch to answer for the session", () => held().catch(() => undefined), 120_000, log);
  const before = await now();
  const ofAPerson = marker("of-a-person-in-the-silence");
  const ofAnAgent = marker("of-an-agent-in-the-silence");
  const both = [ofAPerson, ofAnAgent];
  const speaksAgain = silencesTheRecords();
  let waitsAfterMs: number | null;
  let countsTheAgents: number;
  let countAtTheEnd: number;
  let cameInTheSilence: readonly number[];
  try {
    await relay.agent(id, ofAnAgent);
    await Bun.sleep(STAYS_SILENT_MS);
    countsTheAgents = await now();
    await relay.person(id, ofAPerson);
    waitsAfterMs = await reaches(1, TOLD_WITHIN_MS);
    await Bun.sleep(STAYS_SILENT_MS);
    countAtTheEnd = await now();
    cameInTheSilence = await Promise.all(both.map(async (words) => session.requests(words) + (await rowsWith(session, id, words))));
  } finally {
    speaksAgain();
  }
  const endedAt = Date.now();
  const readAfterMs = await until("the agent to read both messages", () => (both.every((words) => session.requests(words) > 0) ? Date.now() - endedAt : undefined), 180_000, log).catch(() => null);
  const goneAfterMs = await reaches(0, 120_000);
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  const last = await now();
  const cards = await Promise.all(both.map((words) => rowsWith(session, id, words)));
  await session.capture("final-native");
  judged(session, "how-many-wait.jsonl", "native-how-many-wait", { before, countsTheAgents, waitsAfterMs, countAtTheEnd, cameInTheSilence, readAfterMs, goneAfterMs, last, seen, cards });
  if (cameInTheSilence.some((count) => count > 0)) throw new Refusal("A message came although the records could not be read, so nothing waited");
  assert.equal(before, 0, "Dispatch says that a message waits before the silence");
  assert.equal(countsTheAgents, 0, "Dispatch counts another agent's message");
  assert(waitsAfterMs !== null, "Dispatch never says that one message waits");
  assert.equal(countAtTheEnd, 1, "Dispatch no longer says that the message waits, and it still does");
  assert(seen.every((each) => Number(each.held?.count ?? 0) <= 1), "Dispatch counts the other agent's message too");
  assert(readAfterMs !== null, "The agent does not read both messages once the records can be read again");
  assert(goneAfterMs !== null && last === 0, "Dispatch still says that a message waits after it has come");
  assert.deepEqual(cards, [1, 1], "A message does not show once");
}
