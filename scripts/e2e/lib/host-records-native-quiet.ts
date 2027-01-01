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
 * Each is a card there that says so and starts no turn. While they wait behind the running turn, the turn just goes on, the program dies, or the person
 * clears once more, and then each card shows in the one or in the other conversation.
 */
export async function quietCardsOnNative(session: NativeSession, then: "goes-on" | "dies" | "clears"): Promise<void> {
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
  const took = await Promise.all(all.map(({ from }) => rowsWith(session, old, from)));
  if (took.some((count) => count > 0)) throw new Refusal(`The old conversation took some of the six as its turn ended, so the new one does not handle them all: ${JSON.stringify(took)}`);
  const isInTheNew = async (): Promise<true | undefined> => ((await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)))).every((count) => count > 0) ? true : undefined);
  await until("the new conversation to show the six messages", isInTheNew, AFTER_A_KILL_MS, session.log);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const inTheNew = await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)));
  const inTheNewWhole = (await session.rows(fresh)).flatMap((row) => row.split(/^envoy:$/m)).filter((card) => all.some(({ from, to }) => card.includes(from) && card.includes(to))).length;
  if (inTheNewWhole < MESSAGES) throw new Refusal(`The new conversation does not hold the six messages whole, so a short card in the old one would show nothing: ${inTheNewWhole}`);
  const read = (): readonly number[] => all.map(({ from }) => session.requests(from));
  const listsBefore = (await stores.lists()).length;

  await session.kill();
  await resumeLeft();
  goesOn = await session.heldTurn();
  let shownBehindTheTurn: readonly number[];
  let third: string | undefined;
  let readBefore: readonly number[];
  try {
    await until("the old conversation to have its list again", async () => ((await stores.lists()).length > listsBefore ? true : undefined), AFTER_A_KILL_MS, session.log);
    await Bun.sleep(LATE_COPY_MS);
    shownBehindTheTurn = await Promise.all(all.map(({ from }) => rowsWith(session, old, from)));
    if (then !== "goes-on" && shownBehindTheTurn.some((count) => count > 0)) throw new Refusal(`The six do not wait behind the running turn: ${JSON.stringify(shownBehindTheTurn)}`);
    readBefore = read();
    if (then === "dies") await session.kill();
    if (then === "clears") third = (await session.clear(goesOn)).session;
  } finally {
    goesOn();
  }
  if (then === "dies") {
    // A host that starts with a word of the driver reads the whole conversation in that turn, so the count begins after it.
    await session.resume();
    readBefore = read();
  }
  const ofTheSix = async (): Promise<readonly string[]> => {
    const rows = [...(await session.rows(old)), ...(third === undefined ? [] : await session.rows(third))];
    return rows.flatMap((row) => row.split(/^envoy:$/m)).filter((card) => all.some(({ from }) => card.includes(from)));
  };
  const areShown = async (): Promise<true | undefined> => {
    const cards = await ofTheSix();
    return all.every(({ from }) => cards.some((card) => card.includes(from))) ? true : undefined;
  };
  const cameByItself = await until("the six messages to show again", areShown, then === "dies" ? AFTER_A_KILL_MS : MAIL_MS, session.log).catch(() => false);
  await Bun.sleep(LATE_COPY_MS);
  const since = (from: readonly number[]): readonly number[] => read().map((count, number) => count - from[number]!);
  const turnsOfTheirOwn = since(readBefore);
  const own = marker("for-the-conversation-left-before");
  const atTheEnd = third ?? old;
  await relay.agent(atTheEnd, own);
  await shows(session, own, then === "dies" ? AFTER_A_KILL_MS : MAIL_MS);
  await Bun.sleep(QUIET_MS);
  await asks(session);
  await session.capture("before-the-last-start");
  const afterTheStart = marker("after-one-more-start");
  let turnsAfterTheLastStart: readonly number[] = all.map(() => 0);
  // The adapters start the first conversation again and no cleared one.
  if (third === undefined) {
    await session.kill();
    await session.resume();
    const from = read();
    await Bun.sleep(QUIET_MS);
    turnsAfterTheLastStart = since(from);
    await relay.agent(old, afterTheStart);
    await shows(session, afterTheStart, AFTER_A_KILL_MS);
    await Bun.sleep(LATE_COPY_MS);
  }
  await session.capture("final-left");
  const cards = await ofTheSix();
  const again = all.map(({ from, text }) => cards.filter((card) => card.includes(from)).map((card) => ({ isWhole: text.split("\n").every((line) => card.includes(line)), says: card.includes(HANDLED_ELSEWHERE) ? "handled" : card.includes(MAY_BE_A_REPEAT) ? "maybe" : "nothing" })));
  const frames = relayFrames(session, [old, fresh, ...(third === undefined ? [] : [third])], [first, last, own, ...all.map(({ from }) => from)]);
  const found: Json = { then, old, fresh, third: third ?? null, inTheNew, shownBehindTheTurn, cameByItself, turnsOfTheirOwn, turnsAfterTheLastStart, again, own: await rowsWith(session, atTheEnd, own), first: await rowsWith(session, old, first), frames };
  judged(session, "quiet-cards.jsonl", "native-quiet-cards", found);
  assert.deepEqual(inTheNew, all.map(() => 1), "The new conversation does not show each message once");
  if (again.every((each) => each.length === 0)) throw new Refusal(`No conversation shows one of the six again, so this run shows nothing about such cards: ${JSON.stringify(found)}`);
  assert.deepEqual(again.map((each) => each.length), all.map(() => 1), "The six messages do not each show once more");
  assert(again.flat().every(({ isWhole }) => isWhole), "A card is cut short");
  assert(again.flat().every(({ says }) => says !== "nothing"), "A card does not say that another session has, or may have, handled it");
  if (again.flat().some(({ says }) => says === "maybe")) throw new Refusal("Envoy did not say of each message that another session has handled it, so the turns show nothing about quiet cards");
  assert.deepEqual([turnsOfTheirOwn, turnsAfterTheLastStart], [all.map(() => 0), all.map(() => 0)], "A message that another session has handled starts a turn");
  assert.deepEqual([found.own, found.first], [1, 1], "Another message does not show once");
  assert.equal(frames, 0, "The relay carried a message");
}
