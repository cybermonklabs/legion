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

interface Turns {
  readonly ofEach: readonly number[];
  readonly inAll: number;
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

  const ids: string[] = [];
  let recordsBefore: readonly number[] = all.map(() => 0);
  let goesOn = await session.heldTurn();
  let fresh: string;
  // Claude Code keeps each message that the plugin gives it in a turn as a note of its own, and the note stays in the conversation that the person leaves.
  // So there the plugin's server stands still until the new conversation is there, and the six wait in Envoy alone.
  let serverGoesOn: (() => boolean) | undefined;
  let isTheSameServer = true;
  try {
    serverGoesOn = session.terminal?.silencesTheServer();
    for (const { from, text } of all) {
      ids.push(String((await relay.agent(old, text)).event_id));
      await inTheMailbox(stores, from);
    }
    await waitsUnread(session, stores, last);
    for (const { from } of all) if ((await rowsWith(session, old, from)) > 0 || session.requests(from) > 0) throw new Refusal("The old conversation took a message before the clear, so the new one does not handle it");
    fresh = (await session.clear(goesOn)).session;
  } finally {
    goesOn();
    isTheSameServer = serverGoesOn?.() ?? true;
  }
  if (!isTheSameServer) throw new Refusal("Claude Code replaced the server that stood still, so none of them went to the new conversation");
  const isUntouched = async (): Promise<void> => {
  const took = await Promise.all(all.map(({ from }) => rowsWith(session, old, from)));
  if (took.some((count) => count > 0)) throw new Refusal(`The old conversation took some of the six as its turn ended, so the new one does not handle them all: ${JSON.stringify(took)}`);
  const keptByTheProgram = ((await session.heldLines?.(old).catch(() => [])) ?? []).join("\n");
  if (all.some(({ from }) => keptByTheProgram.includes(from))) throw new Refusal("Claude Code holds one of the six as its own note, so the old conversation gets it again with its next request");
  };
  await isUntouched();
  const isInTheNew = async (): Promise<true | undefined> => ((await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)))).every((count) => count > 0) ? true : undefined);
  await until("the new conversation to show the six messages", isInTheNew, AFTER_A_KILL_MS, session.log);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  await isUntouched();
  const inTheNew = await Promise.all(all.map(({ from }) => rowsWith(session, fresh, from)));
  const theSeventh = [await rowsWith(session, old, last), await rowsWith(session, fresh, last)];
  const inTheNewWhole = (await session.rows(fresh)).flatMap((row) => row.split(/^envoy:$/m)).filter((card) => all.some(({ from, to }) => card.includes(from) && card.includes(to))).length;
  if (inTheNewWhole < MESSAGES) throw new Refusal(`The new conversation does not hold the six messages whole, so a short card in the old one would show nothing: ${inTheNewWhole}`);
  // A card's own turn is a request that holds it and that no word of the driver and no later message began. A host that starts only with a word has one turn of the driver.
  const read = (): Turns => ({ ofEach: all.map(({ from }) => session.requests(from)), inAll: session.requests("") });
  const oneOfTheDriver = session.startsWithAWord === true ? 1 : 0;
  const since = (from: Turns): Turns => {
    const now = read();
    return { ofEach: now.ofEach.map((count, number) => count - from.ofEach[number]!), inAll: now.inAll - from.inAll };
  };
  const heldNow = async (): Promise<readonly boolean[]> => {
    const places = `${JSON.stringify((await session.held?.("").catch(() => [])) ?? [])}${((await session.heldLines?.(old).catch(() => [])) ?? []).join("")}`;
    const records = (await session.records(old).catch(() => [])).map((row) => JSON.stringify(row));
    return all.map(({ from }, number) => places.includes(from) || records.filter((row) => row.includes(ids[number]!)).length > recordsBefore[number]!);
  };
  const savedNow = async (): Promise<readonly boolean[]> => {
    const records = (await session.records(old).catch(() => [])).map((row) => JSON.stringify(row)).filter((row) => /handledElsewhere|handled-elsewhere/.test(row));
    return all.map(({ from }, number) => records.some((row) => row.includes(from) || row.includes(ids[number]!)));
  };
  const listsBefore = (await stores.lists()).length;
  const readInTheNew = read();

  await session.kill();
  const left = (await session.records(old).catch(() => [])).map((row) => JSON.stringify(row));
  recordsBefore = ids.map((id) => left.filter((row) => row.includes(id)).length);
  await resumeLeft();
  goesOn = await session.heldTurn();
  let shownBehindTheTurn: readonly number[];
  let third: string | undefined;
  let readBefore: Turns;
  let turnsBehindTheTurn: Turns;
  let heldBehindTheTurn: readonly boolean[];
  let savedBehindTheTurn: readonly boolean[];
  let driverTurns = 0;
  try {
    await until("the old conversation to have its list again", async () => ((await stores.lists()).length > listsBefore ? true : undefined), AFTER_A_KILL_MS, session.log);
    await Bun.sleep(LATE_COPY_MS);
    shownBehindTheTurn = await Promise.all(all.map(({ from }) => rowsWith(session, old, from)));
    heldBehindTheTurn = await heldNow();
    savedBehindTheTurn = await savedNow();
    readBefore = read();
    turnsBehindTheTurn = since(readInTheNew);
    if (then === "dies") await session.kill();
    if (then === "clears") {
      driverTurns = oneOfTheDriver;
      third = (await session.clear(goesOn)).session;
    }
  } finally {
    goesOn();
  }
  if (then === "dies") {
    readBefore = read();
    driverTurns = oneOfTheDriver;
    await session.resume();
  }
  const cardsIn = (rows: readonly string[]): readonly string[] => rows.flatMap((row) => row.split(/^envoy:$/m)).filter((card) => all.some(({ from }) => card.includes(from)));
  const ofTheSix = async (): Promise<readonly string[]> => {
    const inTheOld = cardsIn(await session.rows(old));
    if (third === undefined) return inTheOld;
    // Nothing asks the model in the conversation that was left again, so a note that waits there is where its message shows.
    const waitsThere = cardsIn((await session.heldLines?.(old).catch(() => [])) ?? []);
    return [...inTheOld, ...waitsThere, ...cardsIn(await session.rows(third))];
  };
  const areShown = async (): Promise<true | undefined> => {
    // Claude Code keeps a note that starts no turn apart from the conversation's text until its next request.
    const places = [...(await ofTheSix()), ...((await session.heldLines?.(old).catch(() => [])) ?? []), ...(third === undefined ? [] : ((await session.heldLines?.(third).catch(() => [])) ?? []))];
    return all.every(({ from }) => places.some((place) => place.includes(from))) ? true : undefined;
  };
  // Codex shows such a card with the next prompt alone. It opens no way from the new conversation to the cards of the one before, so there the person goes back first.
  const isBack = third !== undefined && session.startsWithAWord === true;
  const waitsMs = then === "dies" || isBack ? AFTER_A_KILL_MS : MAIL_MS;
  if (session.startsWithAWord === true) {
    await Bun.sleep(LATE_COPY_MS);
    if (isBack) {
      await session.prompt(marker("a-person-works-in-the-newer-one"));
      const lists = (await stores.lists()).length;
      await session.kill();
      await resumeLeft();
      await until("the old conversation to have its list once more", async () => ((await stores.lists()).length > lists ? true : undefined), AFTER_A_KILL_MS, session.log).catch((error: unknown) => {
        throw new Refusal(String(error).slice(0, 900));
      });
      await Bun.sleep(LATE_COPY_MS);
      // A new conversation there asks the model twice at its start, a resumed one once, and a prompt with a tool twice.
      driverTurns += 4;
    }
    const from = Date.now();
    do {
      await session.prompt(marker("a-person-goes-on"));
      driverTurns += 2;
      await Bun.sleep(LATE_COPY_MS);
    } while ((await areShown()) !== true && Date.now() - from < waitsMs);
  }
  const cameByItself = await until("the six messages to show again", areShown, session.startsWithAWord === true ? LATE_COPY_MS : waitsMs, session.log).catch(() => false);
  await Bun.sleep(LATE_COPY_MS);
  const turnsOfTheirOwn = since(readBefore);
  const inTheThird = third === undefined ? null : await Promise.all(all.map(({ from }) => rowsWith(session, third!, from)));
  let turnsWithThemUnread: Turns | null = null;
  // No turn has come after the cards yet. A start must not take them for mail that the agent had no time to read. On Codex a turn has come with them.
  if (third === undefined && session.startsWithAWord !== true) {
    await session.kill();
    const from = read();
    await session.resume();
    await Bun.sleep(QUIET_MS * 2);
    turnsWithThemUnread = since(from);
  }
  const own = marker("for-the-conversation-left-before");
  const atTheEnd = isBack ? old : (third ?? old);
  await relay.agent(atTheEnd, own);
  await shows(session, own, third === undefined || isBack ? AFTER_A_KILL_MS : MAIL_MS);
  await Bun.sleep(QUIET_MS);
  await asks(session);
  await session.capture("before-the-last-start");
  const afterTheStart = marker("after-one-more-start");
  let turnsAfterTheLastStart: Turns | null = null;
  let shownAfterTheLastStart: number | null = null;
  // The adapters start the first conversation again and no cleared one.
  if (third === undefined) {
    await session.kill();
    const from = read();
    await session.resume();
    await Bun.sleep(QUIET_MS);
    await relay.agent(old, afterTheStart);
    await shows(session, afterTheStart, AFTER_A_KILL_MS);
    await Bun.sleep(LATE_COPY_MS);
    // The mailbox gives its messages in order, so each copy of the six has come before this one. This one has a turn.
    turnsAfterTheLastStart = since(from);
    shownAfterTheLastStart = await rowsWith(session, old, afterTheStart);
  }
  await session.capture("final-left");
  const cards = await ofTheSix();
  const again = all.map(({ from, text }) => cards.filter((card) => card.includes(from)).map((card) => ({ isWhole: text.split("\n").every((line) => card.includes(line)), says: card.includes(HANDLED_ELSEWHERE) ? "handled" : card.includes(MAY_BE_A_REPEAT) ? "maybe" : "nothing" })));
  const frames = relayFrames(session, [old, fresh, ...(third === undefined ? [] : [third])], [first, last, own, afterTheStart, ...all.map(({ from }) => from)]);
  const found: Json = { theSeventh, recordsBefore, then, old, fresh, third: third ?? null, inTheNew, shownBehindTheTurn, heldBehindTheTurn, savedBehindTheTurn, turnsBehindTheTurn, inTheThird, cameByItself, turnsWithThemUnread, readsTheLastOne: session.requests(afterTheStart), driverTurns, turnsOfTheirOwn, turnsAfterTheLastStart, shownAfterTheLastStart, again, own: await rowsWith(session, atTheEnd, own), first: await rowsWith(session, old, first), frames };
  judged(session, "quiet-cards.jsonl", "native-quiet-cards", found);
  assert.deepEqual(inTheNew, all.map(() => 1), "The new conversation does not show each message once");
  const saved = savedBehindTheTurn.filter(Boolean).length;
  if (saved < 2) throw new Refusal(`The host saved ${saved} of the six before the turn ended, so the run shows nothing about saved messages: ${JSON.stringify(found)}`);
  const waiting = savedBehindTheTurn.filter((isSaved, number) => isSaved && shownBehindTheTurn[number] === 0).length;
  if (then !== "goes-on" && waiting === 0) throw new Refusal(`No saved message still waited when the program ${then === "dies" ? "died" : "got the new conversation"}: ${JSON.stringify(found)}`);
  if (isBack) assert.deepEqual(inTheThird, all.map(() => 0), "On Codex a card crosses to the newer conversation");
  assert.equal(cameByItself, true, "The six messages do not show again by themselves");
  assert.deepEqual(again.map((each) => each.length), all.map(() => 1), "The six messages do not each show once more");
  assert(again.flat().every(({ isWhole }) => isWhole), "A card is cut short");
  assert(again.flat().every(({ says }) => says !== "nothing"), "A card does not say that another session has, or may have, handled it");
  if (again.flat().some(({ says }) => says === "maybe")) throw new Refusal("Envoy did not say of each message that another session has handled it, so the turns show nothing about quiet cards");
  // Claude Code keeps a saved message with the conversation that the person leaves, so nothing crosses there.
  if (inTheThird !== null && session.oldMayTakeIt === true && session.terminal === undefined && inTheThird.every((count) => count === 0)) throw new Refusal(`The conversation that the person left took all six as its turn ended, so no saved message crossed the clear: ${JSON.stringify(found)}`);
  const isQuiet = ({ ofEach, inAll }: Turns, others: number): boolean => ofEach.every((count) => count <= others) && (session.startsWithAWord !== true || inAll <= others);
  // The turn that is held can hold the cards that came before it.
  assert(isQuiet(turnsBehindTheTurn, oneOfTheDriver + 1), `A message that another session has handled starts a turn before the held one: ${JSON.stringify(turnsBehindTheTurn)}`);
  assert(isQuiet(turnsOfTheirOwn, driverTurns), `A message that another session has handled starts a turn: ${JSON.stringify({ turnsOfTheirOwn, driverTurns })}`);
  assert(turnsWithThemUnread === null || isQuiet(turnsWithThemUnread, oneOfTheDriver), `A start takes a message that another session has handled for unread mail: ${JSON.stringify(turnsWithThemUnread)}`);
  assert(turnsAfterTheLastStart === null || session.requests(afterTheStart) > 0, "The message after the last start has no turn, so one more turn there would be a card's");
  assert(turnsAfterTheLastStart === null || isQuiet(turnsAfterTheLastStart, oneOfTheDriver + 1), `A message that another session has handled starts a turn after one more start: ${JSON.stringify(turnsAfterTheLastStart)}`);
  assert(shownAfterTheLastStart === null || shownAfterTheLastStart === 1, "The message after the last start does not show once");
  assert.deepEqual([found.own, found.first], [1, 1], "Another message does not show once");
  assert.deepEqual(theSeventh, [0, 1], "The message that came after the six does not show once in the new conversation alone");
  assert.equal(frames, 0, "The relay carried a message");
}
