import { strict as assert } from "node:assert";
import { AFTER_A_KILL_MS, arrives, asks, HANDLED_ELSEWHERE, inTheMailbox, judged, MAIL_MS, MAY_BE_A_REPEAT, type NativeSession, QUIET_MS, relayFrames, rowsWith, shows, storesOf, waitsUnread } from "./host-records-native-checks";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const MESSAGES = 6;
const LINES = 12;

interface Long {
  readonly from: string;
  readonly to: string;
  readonly text: string;
}

function long(name: string): Long {
  const from = marker(`${name}-from-here`);
  const to = marker(`${name}-to-here`);
  const between = Array.from({ length: LINES }, (_, line) => `${name}, line ${line + 1}: words that fill a card, so that a card that is cut short does not hold its last line.`);
  return { from, to, text: [from, ...between, to].join("\n") };
}

/**
 * The new conversation handles six messages that the old one never read. The person goes back to the old one and works there while the same six come.
 * Each is a card there that says so and starts no turn. With `isKilled` the program dies while they wait behind the running turn.
 */
export async function quietCardsOnNative(session: NativeSession, isKilled: boolean): Promise<void> {
  const { relay, resumeLeft } = session;
  if (resumeLeft === undefined) throw new Refusal("This host cannot go back to the conversation that the person left");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const first = marker("handled-before-the-clear");
  await arrives(session, first);
  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const all = Array.from({ length: MESSAGES }, (_, number) => long(`quiet-${number + 1}`));
  const last = marker("unread-and-last");

  let goesOn = await session.heldTurn();
  let fresh: string;
  try {
    for (const { from, text } of all) {
      await relay.agent(old, text);
      await inTheMailbox(stores, from);
    }
    await waitsUnread(session, stores, last);
    for (const { from } of all) if ((await rowsWith(session, old, from)) > 0 || session.requests(from) > 0) throw new Refusal("The old conversation took a message before the clear, so the new one does not handle it");
    fresh = (await session.clear(goesOn)).session;
  } finally {
    goesOn();
  }
  const isInTheNew = async (): Promise<true | undefined> => ((await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)))).every((count) => count > 0) ? true : undefined);
  await until("the new conversation to show the six messages", isInTheNew, AFTER_A_KILL_MS, session.log);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const inTheNew = await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)));
  const inTheNewWhole = (await session.rows(fresh)).flatMap((row) => row.split(/^envoy:$/m)).filter((card) => all.some(({ from, to }) => card.includes(from) && card.includes(to))).length;
  if (inTheNewWhole < MESSAGES) throw new Refusal(`The new conversation does not hold the six messages whole, so a short card in the old one would show nothing: ${inTheNewWhole}`);
  const readBefore = all.map(({ from }) => session.requests(from));
  const listsBefore = (await stores.lists()).length;

  await session.kill();
  await resumeLeft();
  goesOn = await session.heldTurn();
  let shownBehindTheTurn: readonly number[];
  try {
    await until("the old conversation to have its list again", async () => ((await stores.lists()).length > listsBefore ? true : undefined), AFTER_A_KILL_MS, session.log);
    await Bun.sleep(LATE_COPY_MS);
    shownBehindTheTurn = await Promise.all(all.map(({ from }) => rowsWith(session, old, from)));
    if (isKilled) await session.kill();
  } finally {
    goesOn();
  }
  if (isKilled) await session.resume();
  const isInTheOld = async (): Promise<true | undefined> => ((await Promise.all(all.map(({ from }) => rowsWith(session, old, from)))).every((count) => count > 0) ? true : undefined);
  const cameByItself = await until("the old conversation to show the six messages", isInTheOld, MAIL_MS, session.log).catch(() => false);
  await Bun.sleep(LATE_COPY_MS);
  const turnsOfTheirOwn = all.map(({ from }, number) => session.requests(from) - readBefore[number]!);
  const own = marker("for-the-conversation-left-before");
  await relay.agent(old, own);
  await shows(session, own, MAIL_MS);
  await Bun.sleep(QUIET_MS);
  await asks(session);
  await session.capture("before-the-last-start");
  await session.kill();
  await session.resume();
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-left");
  const cards = (await session.rows(old)).flatMap((row) => row.split(/^envoy:$/m));
  const inTheOld = all.map(({ from, to }) => cards.filter((card) => card.includes(from)).map((card) => ({ isWhole: card.includes(to), says: card.includes(HANDLED_ELSEWHERE) ? "handled" : card.includes(MAY_BE_A_REPEAT) ? "maybe" : "nothing" })));
  const frames = relayFrames(session, [old, fresh], [first, last, own, ...all.map(({ from }) => from)]);
  const found: Json = { isKilled, old, fresh, inTheNew, shownBehindTheTurn, cameByItself, turnsOfTheirOwn, inTheOld, own: await rowsWith(session, old, own), first: await rowsWith(session, old, first), frames };
  judged(session, "quiet-cards.jsonl", "native-quiet-cards", found);
  assert.deepEqual(inTheNew, all.map(() => 1), "The new conversation does not show each message once");
  if (inTheOld.every((each) => each.length === 0)) throw new Refusal(`The old conversation shows none of the six, so this run shows nothing about such cards: ${JSON.stringify(found)}`);
  assert.deepEqual(inTheOld.map((each) => each.length), all.map(() => 1), "The old conversation does not show each message once");
  assert(inTheOld.flat().every(({ isWhole }) => isWhole), "A card in the old conversation is cut short");
  assert(inTheOld.flat().every(({ says }) => says !== "nothing"), "A card in the old conversation does not say that another session has, or may have, handled it");
  if (inTheOld.flat().every(({ says }) => says === "handled")) assert.deepEqual(turnsOfTheirOwn, all.map(() => 0), "A message that another session has handled starts a turn");
  assert.deepEqual([found.own, found.first], [1, 1], "Another message of the old conversation does not show once");
  assert.equal(frames, 0, "The relay carried a message");
}
