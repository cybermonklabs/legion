import { strict as assert } from "node:assert";
import { A_LOSS, AFTER_A_KILL_MS, ANY_LOSS, arrives, asks, HANDLED_ELSEWHERE, inTheMailbox, judged, lossesIn, MAIL_MS, type NativeSession, owedLines, relayFrames, rowsWith, shows, storesOf, type Switches, told, waitsUnread } from "./host-records-native-checks";
import { LATE_COPY_MS, marker, rolesTo, servicesOf } from "./host-records-pi-real-native";
import { claimedRole } from "./host-records-role";
import { DeadlineError, type Json, Refusal, until } from "./host-records-runtime";

const REACHES_MS = 10_000;
/** Longer than the two minutes after which a session calls itself silent. */
const STAYS_AWAY_MS = 240_000;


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
  const all = [unread, toTheRole];
  const inTheOldAtOnce = await Promise.all(all.map((each) => rowsWith(session, old, each)));
  const { rowsAtTheDeath, ...died } = death as { readonly rowsAtTheDeath?: readonly string[] } & Json;
  if (rowsAtTheDeath?.some((row) => all.some((each) => row.includes(each)))) throw new Refusal("The new conversation had a message before all of Claude Code died, so the next start shows nothing about it");
  const heldAfterMs = await until("the new session to hold the role", () => role.heldBy(fresh).then(() => Date.now() - from, () => undefined), AFTER_A_KILL_MS, session.log).catch(() => null);
  const isShown = async (words: string): Promise<number | null> => shows(session, words, AFTER_A_KILL_MS).catch(() => null);
  const waited = { unread: await isShown(unread), toTheRole: await isShown(toTheRole) };
  const own = marker("for-the-new-conversation");
  await relay.publish(fresh, own);
  const ownAfterMs = await isShown(own);
  const later = await role.send("after-the-clear");
  const shownAfterMs = { ...waited, own: ownAfterMs, later: await isShown(later) };
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  // Claude Code can keep a copy as a note for the agent's next request, which the conversation does not show yet.
  const notesWith = async (id: string, words: string): Promise<number> => ((await session.heldLines?.(id)) ?? []).filter((note) => note.includes(words)).length;
  const counted = async (words: string): Promise<Json> => ({
    inTheOld: await rowsWith(session, old, words),
    inTheNew: (await rowsWith(session, fresh, words)) + (await notesWith(fresh, words)),
    heldInTheOld: await notesWith(old, words),
    read: session.requests(words),
  });
  const counts = { handled: await counted(handled), before: await counted(before), unread: await counted(unread), toTheRole: await counted(toTheRole), own: await counted(own), later: await counted(later) };
  const said = await told(session, fresh);
  const owed = await owedLines(session, fresh).catch((error: unknown) => String(error).slice(0, 300));
  const losses = lossesIn(A_LOSS, said, typeof owed === "string" ? [] : owed);
  const frames = relayFrames(session, [old, fresh], [handled, before, unread, toTheRole, own, later]);
  judged(session, "death.jsonl", "native-dies-in-the-clear", { how, old, fresh, death: died, heldAfterMs, shownAfterMs, inTheOldAtOnce, counts, losses, owed, ofTheOutage: lossesIn(ANY_LOSS, said), frames });
  assert(heldAfterMs !== null, "The new session does not hold the role of the one before");
  if ([counts.unread, counts.toTheRole].some((count, number) => inTheOldAtOnce[number]! > 0 && count.inTheNew === 0)) throw new Refusal("The old conversation took a message as its turn ended, so nothing of it was left for the new one");
  assert(Object.values(shownAfterMs).every((ms) => ms !== null), `A message does not show by itself: ${JSON.stringify(shownAfterMs)}`);
  const inTheNew = ({ inTheOld, inTheNew: here }: Json): readonly unknown[] => [inTheOld, here];
  assert.deepEqual(inTheNew(counts.unread), [0, 1], "The unread message does not show once in the new conversation alone");
  assert.deepEqual(inTheNew(counts.toTheRole), [0, 1], "The role's unread message does not show once in the new conversation alone");
  assert.deepEqual([inTheNew(counts.handled), inTheNew(counts.before)], [[1, 0], [1, 0]], "A message that the old session handled shows again");
  assert.deepEqual([inTheNew(counts.own), inTheNew(counts.later)], [[0, 1], [0, 1]], "A message to the new session or to its role does not show once there");
  assert([counts.unread, counts.toTheRole, counts.own, counts.later].every(({ read }) => Number(read) > 0), "No request to the model holds a message that the conversation shows");
  if (typeof owed === "string") throw new Refusal(owed);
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
  const readByTheBetween = session.requests(unread);
  const own = marker("for-the-last-conversation");
  await relay.publish(last, own);
  await shows(session, own, MAIL_MS);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const counts = { handled: await rowsInAll(handled), unread: await rowsInAll(unread), own: await rowsInAll(own) };
  const losses = lossesIn(ANY_LOSS, await told(session, last), await owedLines(session, last));
  const copies = (await stores.entries("ENVOY_MAILBOXES", unread)).length;
  const frames = relayFrames(session, all, [handled, unread, own]);
  judged(session, "clears-twice.jsonl", "native-clears-twice", { all, clears, shownAfterMs, counts, read: session.requests(unread), copies, losses, frames });
  if (counts.unread[0] === 0 && counts.unread[1] === 1 && counts.unread[2] === 0 && readByTheBetween > 0) throw new Refusal("The conversation between lived long enough to handle the message itself");
  assert(shownAfterMs !== null, "The unread message does not show by itself");
  assert.deepEqual(counts.unread, [0, 0, 1], "The unread message does not show once in the last conversation alone");
  assert(session.requests(unread) > 0, "The agent never read the unread message");
  assert.deepEqual([counts.handled, counts.own], [[1, 0, 0], [0, 0, 1]], "Another message does not show once in its own conversation");
  assert.deepEqual(losses, [], "The last session is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}

/** How long the newer conversation is watched for the older one's mail. Envoy moves it only once the older one has ended. */
const WATCH_MS = Number(process.env.HOST_RECORDS_WATCH_MS ?? "600000");

export type WayBack = "in one program" | "in a new program for the newer one" | "in a new program for each";

/**
 * The person clears and goes back to the older conversation before Envoy has answered the newer one, or once it has. Mail comes there, and then the person opens the
 * newer one again: in the same program, in a new program, or each of the two in a new program. The older one's mail never shows in the newer one.
 * It waits, and shows once the person is back. What the newer one reads of a loss is noted and not judged.
 */
export async function goesBackToTheLeft(session: NativeSession, how: WayBack, isAnswered = false): Promise<void> {
  const { relay } = session;
  const terminal: Switches | undefined = session.terminal ?? session.switches;
  if (terminal === undefined) throw new Refusal("In this host no person goes back");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const resumes = async (id: string): Promise<Json> => {
    const opened = await terminal.goesTo(`/resume ${id}`);
    if (opened.session !== id || opened.source !== "resume") throw new Refusal(`The /resume opened another conversation: ${JSON.stringify(opened)}`);
    return opened;
  };
  const opensAnew = async (id: string): Promise<Json> => {
    if (terminal.opensAnew === undefined) throw new Refusal("This host opens no conversation in a new program here");
    await terminal.opensAnew(id);
    return { session: id, source: "a new program" };
  };
  const handled = marker("handled-before-the-clear");
  await arrives(session, handled);
  await asks(session);
  await aged();
  const clearedAt = Date.now();
  const cleared = await terminal.goesTo("/clear");
  if (cleared.source !== "clear") throw new Refusal(`The /clear opened no new conversation: ${JSON.stringify(cleared)}`);
  // Claude Code resumes no conversation that nobody has written in.
  await session.prompt(marker("typed-after-the-clear"));
  const namesTheOlder = async (): Promise<readonly string[]> => (await session.records(cleared.session)).filter((row) => JSON.stringify(row).includes(old)).map((row) => JSON.stringify(row).slice(0, 700));
  const answerFor = async (): Promise<string | undefined> => {
    const rows = (await session.records(cleared.session)).map((row) => JSON.stringify(row).replaceAll('\\"', '"'));
    return rows.map((row) => new RegExp(`"session":"${old}","answer":"([a-z_]+)"`).exec(row)?.[1]).findLast((each) => each !== undefined);
  };
  const isNamed = async (): Promise<boolean> => (await session.records(cleared.session)).some((row) => new RegExp(`"replace[sd]":\\[[^\\]]*"${old}"`).test(JSON.stringify(row).replaceAll('\\"', '"')));
  if (isAnswered) {
    await terminal.registers(cleared.session);
    await until("the newer conversation to save Envoy's answer for the older one", answerFor, MAIL_MS, session.log).catch((error: unknown) => {
      throw new Refusal(`Envoy did not answer the newer conversation for the older one: ${String(error).slice(0, 900)}`);
    });
    if ((await stores.lists()).every(({ isHandover }) => isHandover !== true)) throw new Refusal("Envoy has answered, and has not given the older conversation's place to the newer one");
  }
  const answerBeforeTheReturn = (await answerFor()) ?? null;
  const namedBeforeTheReturn = await isNamed();
  const replacesBeforeTheReturn = await namesTheOlder();
  const returnsAfterMs = Date.now() - clearedAt;
  const listsOfTheOlder = async (): Promise<number> =>
    (await session.records(old)).filter((row) => JSON.stringify(row).replaceAll('\\"', '"').includes('"payload":{"list":{')).length;
  const listsBeforeTheReturn = await listsOfTheOlder();
  if (isAnswered && listsBeforeTheReturn === 0) throw new Refusal("The record of the older conversation has no list, so a new one can't be told from it");
  let back: Json;
  if (how === "in a new program for each") {
    await session.stopInOrder();
    back = await opensAnew(old);
  } else back = await resumes(old);
  const handovers = async (): Promise<readonly Json[]> => (await stores.lists()).filter(({ isHandover }) => isHandover === true).map(({ seq, at }) => ({ seq, at }));
  const handedOverAtTheReturn = await handovers();
  const again = marker("for-the-older-one-again");
  let cameWithNobodyTyping: boolean | null = null;
  if (isAnswered) {
    // Until the older conversation has its list again, its mail still goes to the newer one.
    const returnedAt = Date.now();
    await until("the older conversation to have its list again", async () => ((await listsOfTheOlder()) > listsBeforeTheReturn ? true : undefined), MAIL_MS, session.log);
    const hasItsListAfterMs = Date.now() - returnedAt;
    await relay.publish(old, again);
    const comes = (): Promise<true> => until("the message for the conversation that is open again", async () => ((await rowsWith(session, old, again)) > 0 ? true : undefined), STAYS_AWAY_MS, session.log);
    const isShown = async (): Promise<boolean> =>
      comes().catch((error: unknown) => {
        if (error instanceof DeadlineError) return false;
        throw error;
      });
    cameWithNobodyTyping = await isShown();
    const typedAfterMs = Date.now() - returnedAt;
    const cameOnceTyped = cameWithNobodyTyping ? null : (await asks(session), await isShown());
    const inTheOlder = await rowsWith(session, old, again);
    console.log(`native-open-again ${JSON.stringify({ hasItsListAfterMs, cameWithNobodyTyping, typedAfterMs, cameOnceTyped, inTheOlder, inTheNewer: await rowsWith(session, cleared.session, again) })}`);
    assert.ok(cameWithNobodyTyping, `A message for the conversation that is open again does not show there by itself; once a person has typed: ${String(cameOnceTyped)}`);
  } else await arrives(session, again, AFTER_A_KILL_MS);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  if (!isAnswered) await terminal.registers(cleared.session);
  const waits = marker("waits-for-the-older-one");
  let hasWaited = true;
  let forth: Json;
  if (how !== "in one program") {
    await session.stopInOrder();
    await waitsUnread(session, stores, waits);
    forth = await opensAnew(cleared.session);
  } else if (terminal.silencesTheServer === undefined) {
    hasWaited = false;
    forth = await resumes(cleared.session);
  } else {
    const goesOn = terminal.silencesTheServer();
    let isTheSameServer = false;
    try {
      await waitsUnread(session, stores, waits);
      forth = await resumes(cleared.session);
    } finally {
      isTheSameServer = goesOn();
    }
    if (!isTheSameServer) throw new Refusal("Claude Code replaced the server that stood still, so none of them went from one conversation to the other");
  }
  const own = marker("for-the-newer-one");
  await arrives(session, own, AFTER_A_KILL_MS);
  const openedAt = Date.now();
  const comesLater = marker("comes-later-for-the-older-one");
  await relay.publish(old, comesLater);
  const isInItsMailbox = await inTheMailbox(stores, comesLater).then(() => true, () => false);
  const ofTheOlder = [...(hasWaited ? [waits] : []), comesLater];
  const cameInTheNewerAfterMs = await until(
    "the older conversation's mail to come in the newer one",
    async () => {
      const counts = await Promise.all(ofTheOlder.map(async (words) => session.requests(words) + (await rowsWith(session, cleared.session, words))));
      if (counts.some((count) => count > 0)) return Date.now() - openedAt;
      await Bun.sleep(1_000);
      return undefined;
    },
    WATCH_MS
  ).catch((error: unknown) => {
    if (error instanceof DeadlineError) return null;
    throw error;
  });
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  const all: Readonly<Record<string, string>> = { handled, again, ...(hasWaited ? { waits } : {}), comesLater, own };
  const replaces = await namesTheOlder();
  const handedOverAfterTheWatch = await handovers();
  const hasNamedIt = namedBeforeTheReturn || (await isNamed());
  const answerAtTheEnd = (await answerFor()) ?? null;
  const places = async (): Promise<Record<string, readonly number[]>> =>
    Object.fromEntries(
      await Promise.all(
        Object.entries(all).map(async ([name, words]) => {
          const held = (await Promise.all([old, cleared.session].map(async (id) => (await session.heldLines?.(id)) ?? []))).map((notes) => notes.filter((each) => each.includes(words)).length);
          return [name, [(await rowsWith(session, old, words)) + held[0]!, (await rowsWith(session, cleared.session, words)) + held[1]!]] as const;
        })
      )
    );
  const inTheNewer = await places();
  const readInTheNewer = ofTheOlder.map((words) => session.requests(words));
  await session.capture("in-the-newer-one");
  let home: Json;
  if (how === "in one program") home = await resumes(old);
  else {
    await session.stopInOrder();
    home = await opensAnew(old);
  }
  const shownAfterMs: (number | null)[] = [];
  for (const words of ofTheOlder) shownAfterMs.push(await shows(session, words, AFTER_A_KILL_MS).catch(() => null));
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const atTheEnd = await places();
  const readAtHome = ofTheOlder.map((words) => session.requests(words) > 0);
  const calledHandled = (await session.rows(old)).flatMap((row) => row.split(/^envoy:$/m)).filter((card) => card.includes(HANDLED_ELSEWHERE) && ofTheOlder.some((words) => card.includes(words))).map((card) => card.slice(0, 500));
  const said = { inTheOlder: await told(session, old), inTheNewer: await told(session, cleared.session) };
  const lossesInTheOlder = lossesIn(A_LOSS, said.inTheOlder);
  const saidOfALossInTheNewer = lossesIn(ANY_LOSS, said.inTheNewer);
  const frames = relayFrames(session, [old, cleared.session], Object.values(all));
  judged(session, "goes-back.jsonl", "native-goes-back-to-the-left", { how, isAnswered, old, cleared, answerBeforeTheReturn, answerAtTheEnd, hasNamedIt, cameWithNobodyTyping, handedOverAtTheReturn, handedOverAfterTheWatch, returnsAfterMs, replacesBeforeTheReturn, replaces, hasWaited, back, forth, home, isInItsMailbox, cameInTheNewerAfterMs, watchedMs: WATCH_MS, inTheNewer, readInTheNewer, shownAfterMs, atTheEnd, readAtHome, calledHandled, lossesInTheOlder, saidOfALossInTheNewer, said, frames });
  if (!hasNamedIt) throw new Refusal("The newer conversation never named the older one as replaced, so nothing could take its mail");
  if (!isAnswered && answerBeforeTheReturn !== null) throw new Refusal(`Envoy had answered before the person went back: ${answerBeforeTheReturn}`);
  assert.equal(cameInTheNewerAfterMs, null, "Mail of the older conversation comes in the newer one after the person went back");
  assert.deepEqual([inTheNewer.waits?.[1] ?? 0, inTheNewer.comesLater![1]], [0, 0], "Mail of the older conversation shows in the newer one");
  assert(readInTheNewer.every((count) => count === 0), `The newer conversation read mail of the older one: ${JSON.stringify(readInTheNewer)}`);
  assert.equal(isInItsMailbox, true, "A later message of the older conversation does not reach its own mailbox");
  if ((inTheNewer.waits?.[0] ?? 0) !== 0 || inTheNewer.comesLater![0] !== 0) throw new Refusal(`The older conversation has the two already, so nothing waited while the newer one was open: ${JSON.stringify(inTheNewer)}`);
  assert.deepEqual(atTheEnd, { handled: [1, 0], again: [1, 0], ...(hasWaited ? { waits: [1, 0] } : {}), comesLater: [1, 0], own: [0, 1] }, "A message does not show once, in its own conversation");
  assert.deepEqual(calledHandled, [], "The older conversation reads that another session has handled its mail already, and the newer one only took it");
  assert(readAtHome.every(Boolean), "The older conversation shows its mail, and no request to the model holds it");
  assert(shownAfterMs.every((ms) => ms !== null), `A message does not show by itself once the person is back: ${JSON.stringify(shownAfterMs)}`);
  assert.deepEqual(lossesInTheOlder, [], "The older conversation is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}

/**
 * Somebody opens the conversation in a second program and ends that one in order. The first one goes on, and its person clears. Nobody went back to the
 * older conversation, so its mail comes in the newer one: a message that is sent to the older one after the clear shows there, once.
 */
export async function clearsAfterASecondProgram(session: NativeSession): Promise<void> {
  const { relay } = session;
  const terminal: Switches | undefined = session.terminal ?? session.switches;
  if (terminal === undefined || session.secondProgram === undefined) throw new Refusal("This host has no second program in one conversation");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const handled = marker("handled-before-the-second-program");
  await arrives(session, handled);
  await asks(session);
  await aged();
  const closes = await session.secondProgram();
  const openFrom = Date.now();
  await Bun.sleep(LATE_COPY_MS);
  const ended = await closes();
  const { ends } = ended as { ends?: readonly Json[] };
  if (ends?.some(({ session_id }) => session_id !== old)) throw new Refusal(`The second program had another conversation: ${JSON.stringify(ended)}`);
  const wasOpenForMs = Date.now() - openFrom;
  await Bun.sleep(LATE_COPY_MS);
  const between = marker("for-the-first-program-again");
  await arrives(session, between, AFTER_A_KILL_MS);
  await asks(session);
  const cleared = await terminal.goesTo("/clear");
  if (cleared.source !== "clear") throw new Refusal(`The /clear opened no new conversation: ${JSON.stringify(cleared)}`);
  await session.prompt(marker("typed-after-the-clear"));
  await terminal.registers(cleared.session);
  const clearedAt = Date.now();
  const toTheOlder = marker("sent-to-the-older-one-after-the-clear");
  await relay.publish(old, toTheOlder);
  const place = await inTheMailbox(stores, toTheOlder);
  const own = marker("for-the-newer-one");
  await arrives(session, own, AFTER_A_KILL_MS);
  const shownAfterMs = await until("the older conversation's mail to show in the newer one", async () => {
    if (session.requests(toTheOlder) > 0 || (await rowsWith(session, cleared.session, toTheOlder)) > 0) return Date.now() - clearedAt;
    await Bun.sleep(1_000);
    return undefined;
  }, AFTER_A_KILL_MS).catch((error: unknown) => {
    if (error instanceof DeadlineError) return null;
    throw error;
  });
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const names = (await session.records(cleared.session)).map((row) => JSON.stringify(row)).filter((row) => row.includes(old)).map((row) => row.slice(0, 700));
  const cards = { handled: [0, 0], between: [0, 0], toTheOlder: [0, 0], own: [0, 0] } as Record<string, number[]>;
  for (const [name, words] of Object.entries({ handled, between, toTheOlder, own })) cards[name] = [await rowsWith(session, old, words), await rowsWith(session, cleared.session, words)];
  const said = await told(session, cleared.session);
  judged(session, "second-program.jsonl", "native-clears-after-a-second-program", { old, cleared, ended, wasOpenForMs, place, shownAfterMs, names, cards, said, losses: lossesIn(ANY_LOSS, said) });
  assert(shownAfterMs !== null, "Mail of the older conversation comes to nobody, although no person went back to it");
  assert.deepEqual(cards, { handled: [1, 0], between: [1, 0], toTheOlder: [0, 1], own: [0, 1] }, "A message does not show once, in its own place");
}

/** The keys of a person in a terminal that shows the session's conversation. */
export interface DeletingTerminal {
  readonly starts: () => Promise<void>;
  /** A person's words in the terminal, which begin a turn that the model keeps open until the answer is called. */
  readonly heldTurn: () => Promise<() => void>;
  /** The person deletes the conversation, and the program goes on in another one. */
  readonly deletes: () => Promise<Json>;
  readonly isGone: (session: string) => Promise<boolean>;
  /** How many requests to the model hold both words. */
  readonly requestsWithBoth: (one: string, other: string) => number;
  /** Keeps the conversation of the session with the evidence. */
  readonly saves: (session: string) => Promise<void>;
}

/** A message waits behind a turn in the terminal, and the person deletes the conversation. The message shows once, in the conversation that follows. */
export async function deletesOnNative(session: NativeSession, terminal: DeletingTerminal): Promise<void> {
  const { relay } = session;
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  const handled = marker("handled-before-the-delete");
  await arrives(session, handled);
  await asks(session);
  await session.stopInOrder();
  await aged();
  await terminal.starts();
  const again = marker("handled-in-the-terminal");
  await relay.publish(old, again);
  await shows(session, again, AFTER_A_KILL_MS);
  await until("the agent to read it", () => (session.requests(again) > 0 ? true : undefined), MAIL_MS, session.log);
  await Bun.sleep(REACHES_MS);
  const unread = marker("unread-at-the-delete");
  const goesOn = await terminal.heldTurn();
  let deleted: Json;
  try {
    await waitsUnread(session, stores, unread);
    deleted = await terminal.deletes();
  } finally {
    goesOn();
  }
  const last = session.id();
  const from = Date.now();
  const shownAfterMs = await until("the next conversation to show the unread message", async () => ((await rowsWith(session, last, unread)) > 0 ? Date.now() - from : undefined), AFTER_A_KILL_MS, session.log).catch(() => null);
  const readAfterMs = await until("the agent to read the unread message", () => (session.requests(unread) > 0 ? Date.now() - from : undefined), MAIL_MS, session.log).catch(() => null);
  const own = marker("for-the-next-conversation");
  await relay.publish(last, own);
  await shows(session, own, MAIL_MS).catch(() => undefined);
  await until("the agent to read the next message", () => (session.requests(own) > 0 ? true : undefined), MAIL_MS, session.log).catch(() => undefined);
  await Bun.sleep(LATE_COPY_MS);
  const isOldGone = await terminal.isGone(old);
  const counts = { handled: await rowsWith(session, last, handled), again: await rowsWith(session, last, again), unread: await rowsWith(session, last, unread), own: await rowsWith(session, last, own) };
  const losses = lossesIn(ANY_LOSS, await told(session, last), await owedLines(session, last));
  const cards = (await session.rows(last)).filter((row) => row.includes(unread)).map((row) => row.slice(0, 1_500));
  const inTheOldOne = terminal.requestsWithBoth(unread, again);
  await terminal.saves(last);
  const frames = relayFrames(session, [old, last], [handled, again, unread, own]);
  judged(session, "deletes.jsonl", "native-deletes", { old, last, deleted, isOldGone, shownAfterMs, readAfterMs, inTheOldOne, cards, counts, read: { unread: session.requests(unread), own: session.requests(own) }, losses, frames });
  if (!isOldGone) throw new Refusal("The older conversation is still there, so the program did not delete it");
  assert(shownAfterMs !== null, "The unread message of the deleted conversation never shows, and nobody can open that conversation again");
  assert.deepEqual(counts, { handled: 0, again: 0, unread: 1, own: 1 }, "A message does not show once in the next conversation");
  assert(!cards.some((card) => card.includes(HANDLED_ELSEWHERE)), "The card says that the message was handled, although nobody had handled it");
  assert(readAfterMs !== null, "The unread message shows, but the agent does not read it by itself");
  assert.equal(inTheOldOne, 0, "The agent had read the message in the deleted conversation already");
  assert(session.requests(own) > 0, "The agent never read the next message");
  assert.deepEqual(losses, [], "The next session is told of a loss although nothing was lost");
  assert.equal(frames, 0, "The relay carried a message");
}
