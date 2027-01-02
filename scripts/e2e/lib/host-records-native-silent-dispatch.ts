import { strict as assert } from "node:assert";
import { A_LOSS, judged, lossesIn, MAIL_MS, type NativeSession, relayFrames, shows, told } from "./host-records-native-checks";
import { attemptsOf } from "./host-records-native-moves";
import { entriesOf, lateIn, steady } from "./host-records-native-server-stops";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const LOG = "ENVOY_NOTIFICATIONS";
const LATER = 6;
const LATER_EVERY_MS = 3_000;
const OF_THE_OTHER = 12;
const OTHER_EVERY_MS = 5_000;
const OF_A_PERSON = 3;
const LOOK_EVERY_MS = 250;
/** The spec's minute, which begins when the message reaches the host, and some time for the card to be written. */
const MINUTE_MS = 60_000;
const MARGIN_MS = 15_000;
const OTHER_MAX_MS = 10_000;
const WATCHED_MS = 150_000;

export interface SilentDispatch {
  /** From now on no request of the session to Dispatch gets an answer, until `speaks`. The other session reaches Dispatch by its own route. */
  readonly isSilent: () => void;
  readonly speaks: () => void;
  /** When the session asked Dispatch for the turn of this message. */
  readonly askedFor: (message: string) => readonly number[];
  /** The messages of each request to the model that names the words, in the order of the requests. */
  readonly read: (words: string) => readonly string[];
}

/**
 * A person sends the session a command from Dispatch, and Dispatch does not answer the session for it. Later messages come for that session and for
 * another one. On native the command waits for a minute at most, the later ones wait behind it, and then it shows as a card and does not run.
 */
export async function keepsItsOrderAtASilentDispatch(session: NativeSession, other: NativeSession, path: "native" | "relay", dispatch: SilentDispatch): Promise<void> {
  servicesOf(session);
  const isOnNative = path === "native";
  const { relay, command } = session;
  if (command === undefined) throw new Refusal("This host has no command");
  const atRestMs: number[] = [];
  for (const each of [session, other]) {
    if (!isOnNative) each.onRelay(true);
    await each.begin();
    const words = marker("handled-before-the-silence");
    await relay.publish(each.id(), words);
    atRestMs.push(await shows(each, words, MAIL_MS));
  }
  const id = session.id();
  const [control, waits] = command.marks;
  await relay.person(id, command.text(control), "steer");
  await until("a person's command to run while Dispatch answers", () => (command.ran(control) === 1 ? true : undefined), MAIL_MS, session.log).catch((error: unknown) => {
    throw new Refusal(`The control's command did not run: ${String(error).slice(0, 600)}`);
  });
  await Bun.sleep(5_000);
  const manager = await relay.manager();
  const from = (await steady("the end of the log", () => manager.streams.info(LOG))).state.last_seq + 1;
  /** A person's command stands in the log under Dispatch's own form of the subject, and a message of a session under the session's. */
  const inTheLogOnce = async (words: RegExp): Promise<Awaited<ReturnType<typeof entriesOf>>> => {
    const all = await entriesOf(manager, LOG, from, words, "notifications.");
    return all.filter((entry, place) => all.findIndex((each) => each.words === entry.words) === place);
  };
  const firstShown = new Map<string, number>();
  let isWatching = true;
  const watches = async (of: NativeSession, all: () => readonly string[]): Promise<void> => {
    while (isWatching) {
      const rows = await of.rows(of.id()).catch(() => []);
      for (const words of all()) if (!firstShown.has(words) && rows.some((row) => row.includes(words))) firstShown.set(words, Date.now());
      await Bun.sleep(LOOK_EVERY_MS);
    }
  };
  const later: string[] = [];
  const ofTheOther: string[] = [];
  const sentAt = new Map<string, number>();
  const sends = async (to: string, name: string, into: string[], count: number, everyMs: number): Promise<void> => {
    for (let number = 1; number <= count; number += 1) {
      const words = marker(`${name}-${number}`);
      into.push(words);
      // One of the later ones is a person's plain message, which needs Dispatch's word too. Its minute runs beside the command's.
      if (into === later && number === OF_A_PERSON) await relay.person(to, words, "steer");
      else await relay.publish(to, words);
      sentAt.set(words, Date.now());
      await Bun.sleep(everyMs);
    }
  };
  dispatch.isSilent();
  const silentAt = Date.now();
  const watching = Promise.all([watches(session, () => [waits, ...later]), watches(other, () => ofTheOther)]);
  watching.catch(() => undefined);
  let sent: Json = {};
  let places: Awaited<ReturnType<typeof entriesOf>> = [];
  let whileSilent: Json = {};
  let silentMs = 0;
  let speaksAt = 0;
  const nameOf = (words: string): string => (words === waits ? "the-command" : words.replace(/^HOST-RECORDS-/, "").slice(0, -37));
  const inOrder = (): readonly string[] => places.map(({ words }) => words);
  const pattern = (): RegExp => new RegExp([waits, ...later].join("|"));
  try {
    sent = await relay.person(id, command.text(waits), "steer");
    sentAt.set(waits, Date.now());
    await until("the log to hold the command", async () => ((await inTheLogOnce(new RegExp(waits))).length > 0 ? true : undefined), MAIL_MS).catch((error: unknown) => {
      throw new Refusal(`Dispatch did not give Envoy the command: ${String(error).slice(0, 600)}`);
    });
    await Promise.all([sends(id, "behind-the-command", later, LATER, LATER_EVERY_MS), sends(other.id(), "for-another-session", ofTheOther, OF_THE_OTHER, OTHER_EVERY_MS)]);
    await until("each message to show", () => ([waits, ...later, ...ofTheOther].every((words) => firstShown.has(words)) ? true : undefined), WATCHED_MS).catch(() => undefined);
    places = await inTheLogOnce(pattern());
    whileSilent = { ran: command.ran(waits), askedFor: dispatch.askedFor(String(sent.id)).map((at) => at - sentAt.get(waits)!), notShown: [waits, ...later].filter((words) => !firstShown.has(words)).map(nameOf) };
  } catch (error) {
    isWatching = false;
    throw error;
  } finally {
    speaksAt = Date.now();
    silentMs = speaksAt - silentAt;
    dispatch.speaks();
  }
  const messageId = String(sent.id);
  await until("each message to show once Dispatch answers", () => ([waits, ...later].every((words) => firstShown.has(words)) ? true : undefined), MAIL_MS).catch(() => undefined);
  const toldThePerson = await until("the person to read that the command did not run", async () => {
    const { attempts, replies } = await attemptsOf(session, messageId).catch(() => ({ attempts: [], replies: [] }));
    return /did not run|not run|before it ran/i.test(JSON.stringify([attempts.map(({ error }) => error ?? null), replies])) ? { attempts, replies } : undefined;
  }, MAIL_MS).catch(async () => ({ ...(await attemptsOf(session, messageId)), isMissing: true }));
  await Bun.sleep(LATE_COPY_MS);
  isWatching = false;
  await watching;
  const placeOf = new Map(places.map(({ words, seq }) => [words, seq]));
  const rows = (await session.rows(id)).flatMap((row) => row.split(/^envoy:$/m)).flatMap((card) => [...new Set(card.match(new RegExp(pattern().source, "g")) ?? [])]);
  const isACard = (await session.rows(id)).some((row) => /^envoy:$/m.test(row) && row.includes(waits));
  const firstRead = new Map<string, number>();
  for (const words of [waits, ...later]) {
    const [request] = dispatch.read(words);
    if (request === undefined) continue;
    const all = dispatch.read("HOST-RECORDS");
    firstRead.set(words, all.indexOf(request) * 1e7 + request.indexOf(words));
  }
  const readOrder = [...firstRead].sort(([, left], [, right]) => left - right).map(([words]) => words);
  const waited = (words: string): number | null => (firstShown.has(words) ? firstShown.get(words)! - sentAt.get(words)! : null);
  await session.capture("final-native");
  const found = {
    path,
    silentMs,
    inTheLog: inOrder().map(nameOf),
    rows: rows.map(nameOf),
    readOrder: readOrder.map(nameOf),
    late: lateIn(rows, placeOf).length,
    readLate: lateIn(readOrder, placeOf).length,
    commandWaitedMs: waited(waits),
    laterWaitedMs: later.map(waited),
    otherWaitedMs: ofTheOther.map(waited),
    isACard,
    /** How long after the command each later one showed. Less than nothing is before it. */
    laterAfterTheCommandMs: later.map((words) => (firstShown.has(words) && firstShown.has(waits) ? firstShown.get(words)! - firstShown.get(waits)! : null)),
    commandAfterDispatchSpoke: firstShown.has(waits) ? firstShown.get(waits)! - speaksAt : null,
    atRestMs,
    whileSilent,
    ran: command.ran(waits),
    controlRan: command.ran(control),
    toldThePerson,
    outcome: (await relay.commandOutcome(id, messageId).catch((error: unknown) => `unread: ${String(error).slice(0, 200)}`)) ?? null,
    frames: relayFrames(session, [id], [waits, ...later]),
    losses: lossesIn(A_LOSS, await told(session, id)),
  };
  judged(session, "silent-dispatch.jsonl", "native-silent-dispatch", found);
  if (found.inTheLog[0] !== "the-command" || found.inTheLog.length !== LATER + 1) throw new Refusal(`The log does not hold the command before the later ones: ${JSON.stringify(found.inTheLog)}`);
  if (found.whileSilent.askedFor.length === 0) throw new Refusal("The session did not ask Dispatch for the command, so its silence held nothing back");
  if (atRestMs.some((ms) => ms > OTHER_MAX_MS / 2)) throw new Refusal(`A message needs ${Math.max(...atRestMs)} ms at rest, so a wait says nothing`);
  assert.equal(found.frames > 0, !isOnNative, isOnNative ? "The relay carried a message" : "The relay carried no message");
  assert.equal(found.ran, 0, "The command ran although Dispatch had not answered within its minute");
  assert.deepEqual([found.rows.length, found.readOrder.length], [LATER + 1, LATER + 1], `The conversation shows ${found.rows.length} of ${LATER + 1} messages, and the model read ${found.readOrder.length}`);
  assert(otherInTime(found.otherWaitedMs), `The other session waited: ${JSON.stringify(found.otherWaitedMs)}`);
  // The relay may show later mail before the command, which is an approved limit. An order as good as native's is no fault there.
  if (!isOnNative) return;
  assert.deepEqual([found.late, found.readLate], [0, 0], `${found.late} messages stand behind a later one, and ${found.readLate} were read after a later one: ${JSON.stringify(found.rows)}`);
  assert.equal(found.whileSilent.notShown.length, 0, "Messages waited until Dispatch answered again");
  assert(found.commandWaitedMs! < MINUTE_MS + MARGIN_MS, `The command waited ${found.commandWaitedMs} ms`);
  assert(found.laterWaitedMs.every((ms) => ms !== null && ms < MINUTE_MS + MARGIN_MS), `A later message waited longer than the minute, so the waits add up: ${JSON.stringify(found.laterWaitedMs)}`);
  assert(found.laterAfterTheCommandMs.every((ms) => ms !== null && ms > -2 * LOOK_EVERY_MS), `A later message showed before the command: ${JSON.stringify(found.laterAfterTheCommandMs)}`);
  assert.equal(isACard, true, "The command shows, and not as a card");
  assert(!("isMissing" in toldThePerson), "The person does not read that the command did not run");
  assert(/send it again/i.test(JSON.stringify(toldThePerson)), `The person does not read that the command runs if they send it again: ${JSON.stringify(toldThePerson)}`);
  assert.deepEqual(found.losses, [], "The agent was told of a loss");
  assert.notEqual(found.outcome, "ran", "Dispatch says that the command ran");
}

const otherInTime = (waited: readonly (number | null)[]): boolean => waited.every((ms) => ms !== null && ms < OTHER_MAX_MS);
