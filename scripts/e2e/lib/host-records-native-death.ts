import { strict as assert } from "node:assert";
import { AFTER_A_KILL_MS, ANY_LOSS, arrives, asks, judged, lossesIn, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, storesOf, told, waitsUnread } from "./host-records-native-checks";
import { LATE_COPY_MS, marker, rolesTo, servicesOf } from "./host-records-pi-real-native";
import { claimedRole } from "./host-records-role";
import { type Json, Refusal, until } from "./host-records-runtime";

const ROLE_MOVES_MS = 5 * 60_000;

const aged = (): Promise<void> => Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));

/**
 * The session holds a role, and two messages wait behind its turn: one of its own and one of the role. The person clears, and the plugin's server dies
 * before it has heard of the new conversation. The person starts the server again, or all of the program dies and the person resumes the new conversation.
 */
export async function diesInTheClear(session: NativeSession, how: "server" | "all"): Promise<void> {
  const services = servicesOf(session);
  const { relay, rig, diesInTheClear: dies } = session;
  if (dies === undefined) throw new Refusal("This host has no server of its own that can die");
  if (services.nativeServers !== undefined) throw new Refusal("This case needs HOST_RECORDS_SERVER_SETS=one: the role service takes one set");
  await rolesTo(services, "service");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const handled = marker("handled-before-the-clear");
  await arrives(session, handled);
  const role = await claimedRole({ id: old, prompt: session.prompt, kill: session.kill, capture: session.capture }, relay, rig.listener);
  const before = await role.send("before-the-clear");
  await shows(session, before, MAIL_MS);
  await aged();
  const goesOn = await session.heldTurn();
  const unread = marker("unread-at-the-clear");
  let death: Json;
  let toTheRole: string;
  try {
    await waitsUnread(session, stores, unread);
    toTheRole = await role.send("unread-at-the-clear");
    await until("the role's mailbox to hold the message", async () => ((await stores.entries("ENVOY_ROLE_MAILBOXES", toTheRole)).length > 0 ? true : undefined), 120_000);
    death = await dies(goesOn, how);
  } finally {
    goesOn();
  }
  const fresh = session.id();
  const from = Date.now();
  const heldAfterMs = await until("the new session to hold the role", () => role.heldBy(fresh).then(() => Date.now() - from, () => undefined), ROLE_MOVES_MS, session.log).catch(() => null);
  const isShown = async (words: string): Promise<number | null> => shows(session, words, AFTER_A_KILL_MS).catch(() => null);
  const shownAfterMs = { unread: await isShown(unread), toTheRole: await isShown(toTheRole) };
  const own = marker("for-the-new-conversation");
  await relay.publish(fresh, own);
  await shows(session, own, MAIL_MS);
  const later = await role.send("after-the-clear");
  await isShown(later);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const counted = async (words: string): Promise<Json> => ({ inTheOld: await rowsWith(session, old, words), inTheNew: await rowsWith(session, fresh, words), read: session.requests(words) });
  const counts = { handled: await counted(handled), before: await counted(before), unread: await counted(unread), toTheRole: await counted(toTheRole), own: await counted(own), later: await counted(later) };
  const losses = lossesIn(ANY_LOSS, await told(session, fresh));
  const frames = relayFrames(session, [old, fresh], [handled, before, unread, toTheRole, own, later]);
  judged(session, "death.jsonl", "native-dies-in-the-clear", { how, old, fresh, death, heldAfterMs, shownAfterMs, counts, losses, frames });
  assert(heldAfterMs !== null, "The new session does not hold the role of the one before");
  const inTheNew = ({ inTheOld, inTheNew: here }: Json): readonly unknown[] => [inTheOld, here];
  assert.deepEqual(inTheNew(counts.unread), [0, 1], "The unread message does not show once in the new conversation alone");
  assert.deepEqual(inTheNew(counts.toTheRole), [0, 1], "The role's unread message does not show once in the new conversation alone");
  assert.deepEqual([inTheNew(counts.handled), inTheNew(counts.before)], [[1, 0], [1, 0]], "A message that the old session handled shows again");
  assert.deepEqual([inTheNew(counts.own), inTheNew(counts.later)], [[0, 1], [0, 1]], "A message to the new session or to its role does not show once there");
  assert([counts.unread, counts.toTheRole, counts.own, counts.later].every(({ read }) => Number(read) > 0), "No request to the model holds a message that the conversation shows");
  assert.deepEqual(losses, [], "The new session is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}

/** A message waits behind a turn, and the person opens two new conversations, one right after the other. The message shows once, in the last one. */
export async function clearsTwice(session: NativeSession): Promise<void> {
  const { relay, clearTwice } = session;
  if (clearTwice === undefined) throw new Refusal("This host has no way to two new conversations at once");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const handled = marker("handled-before-the-clears");
  await arrives(session, handled);
  await aged();
  const goesOn = await session.heldTurn();
  const unread = marker("unread-at-the-clears");
  let clears: Json;
  try {
    await waitsUnread(session, stores, unread);
    clears = await clearTwice();
  } finally {
    goesOn();
  }
  const last = session.id();
  const all = [old, String(clears.between), last];
  const rowsInAll = (words: string): Promise<readonly number[]> => Promise.all(all.map((each) => rowsWith(session, each, words)));
  const from = Date.now();
  const shownAfterMs = await until("a conversation to show the unread message", async () => ((await rowsInAll(unread)).some((count) => count > 0) ? Date.now() - from : undefined), MAIL_MS, session.log).catch(() => null);
  const own = marker("for-the-last-conversation");
  await relay.publish(last, own);
  await shows(session, own, MAIL_MS);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const counts = { handled: await rowsInAll(handled), unread: await rowsInAll(unread), own: await rowsInAll(own) };
  const losses = lossesIn(ANY_LOSS, await told(session, last));
  const copies = (await stores.entries("ENVOY_MAILBOXES", unread)).length;
  const frames = relayFrames(session, all, [handled, unread, own]);
  judged(session, "clears-twice.jsonl", "native-clears-twice", { all, clears, shownAfterMs, counts, read: session.requests(unread), copies, losses, frames });
  assert.deepEqual(counts.unread, [0, 0, 1], "The unread message does not show once in the last conversation alone");
  assert(session.requests(unread) > 0, "The agent never read the unread message");
  assert.deepEqual([counts.handled, counts.own], [[1, 0, 0], [0, 0, 1]], "Another message does not show once in its own conversation");
  assert.deepEqual(losses, [], "The last session is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}
