import { strict as assert } from "node:assert";
import { A_LOSS, AFTER_A_KILL_MS, ANY_LOSS, arrives, asks, follows, inTheMailbox, judged, lossesIn, MAIL_MS, MAY_BE_A_REPEAT, type NativeSession, owedLines, relayFrames, rowsWith, shows, storesOf, told } from "./host-records-native-checks";
import { losesTheMailboxes, SESSION_RECORDS } from "./host-records-native-loss";
import { attemptsOf } from "./host-records-native-moves";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

const COMES_AGAIN_MS = 600_000;
const OLD_COPIES_MS = 60_000;
const RECORD_LOST = /record of the messages that it handled was lost/gi;
/** The line of a start at which only the gap shows the loss. Where Envoy names a message that the record lacks, the line goes on with "or" instead. */
const ONLY_THE_GAP = "record of the messages that it handled was lost. A message can come again";
const LIST_LOST = /follows no topic any more/gi;
const LIST_LOST_WORDS = "follows no topic any more";
const PUT_BACK = /that this session has had are missing in this conversation/i;
const OTHER_SIGN = "record of the messages that it handled was lost, or this conversation was put back";
/** The host's words for a gap, beside those for the record. */
const A_GAP = /may be missing|mail can be missing|stream recreated/i;
const timesIn = (lines: readonly string[], words = RECORD_LOST): number => lines.reduce((count, line) => count + [...line.matchAll(words)].length, 0);

/** The topics that the record holds as Envoy's last answer. */
const listedIn = (records: readonly Json[]): readonly string[] =>
  (records.flatMap(({ payload }) => [payload?.list, payload?.native?.list]).filter((list) => list !== undefined && list !== null).at(-1)?.topics as readonly string[] | undefined) ?? [];

/** The last message that Envoy's own record of the session names as handled. Each start reads the name from there. */
async function namedAsHandled({ relay }: NativeSession, id: string): Promise<{ readonly records: number; readonly ofTheSession: readonly string[]; readonly named: readonly string[] }> {
  const { streams } = await relay.manager();
  const { state } = await streams.info(SESSION_RECORDS, { subjects_filter: ">" });
  const subjects = Object.keys(state.subjects ?? {});
  const ofTheSession = subjects.filter((subject) => subject.includes(id));
  const named = await Promise.all(ofTheSession.map(async (subject) => {
    const stored = (await streams.getMessage(SESSION_RECORDS, { last_by_subj: subject }))?.string() ?? "";
    return stored === "" ? undefined : ((JSON.parse(stored) as Json).handled as Json | undefined)?.message_id;
  }));
  return { records: subjects.length, ofTheSession, named: named.filter((message): message is string => typeof message === "string") };
}

/**
 * A session works on native, and its program stops. Its disk is lost, and the servers lose the mailboxes and the sessions' records, so Envoy names no
 * last message that the session handled. Then the program starts anew under the same id, as in a new pod. Only the gap of the mailbox shows that the session had a record.
 * The agent reads once that the record was lost, a message from before that comes again says so, and no command from before runs again.
 * `onANewDisk` gives the session that starts there. The control is the same with a plugin that does not read the gap so.
 */
export async function losesItsRecord(session: NativeSession, onANewDisk: () => NativeSession): Promise<void> {
  const { relay, command } = session;
  await session.begin();
  const id = session.id();
  const stores = await storesOf(session);
  const issue = await follows(session);
  const [handled, unread, onTheTopic, fresh, later] = [marker("handled-before-the-loss"), marker("unread-at-the-loss"), marker("of-a-topic-before-the-loss"), marker("sent-after-the-loss"), marker("sent-once-it-is-back")];
  await arrives(session, handled);
  await relay.commentIssue(issue, onTheTopic);
  await shows(session, onTheTopic, MAIL_MS);
  const [ranBefore, waited, ranAfter] = command?.marks ?? [];
  if (command !== undefined) {
    await relay.person(id, command.text(ranBefore!), "steer");
    await until("the person's command to run", () => (command.ran(ranBefore!) > 0 ? true : undefined), MAIL_MS, session.log);
  }
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("before-the-loss");
  const before = { handled: await rowsWith(session, id, handled), onTheTopic: await rowsWith(session, id, onTheTopic), command: command?.ran(ranBefore!) ?? null, records: (await session.records(id)).length, list: (await stores.list()) ?? null };
  if (before.handled !== 1 || before.onTheTopic !== 1 || before.records === 0 || before.list?.includes(issue) !== true || (before.command ?? 1) !== 1) throw new Refusal(`The session did not work before the loss: ${JSON.stringify(before)}`);
  // A session that really starts for the first time has lost nothing.
  const untrueAtTheFirstStart = (await told(session, id)).concat(await owedLines(session, id)).filter((line) => timesIn([line], LIST_LOST) + timesIn([line]) > 0);
  const recordBefore = new Set((await session.records(id)).map(({ id: row }) => String(row)));
  await session.stopInOrder();
  await relay.publish(id, unread);
  await inTheMailbox(stores, unread);
  let waiting = "";
  if (command !== undefined) {
    waiting = String((await relay.person(id, command.text(waited!), "steer")).id);
    await inTheMailbox(stores, command.text(waited!));
  }
  const namedBefore = await until("Envoy to store the last message that the session handled", async () => namedAsHandled(session, id).then((found) => (found.named.length > 0 ? found : undefined)), MAIL_MS, session.log).catch((error: unknown) => {
    throw new Refusal(`Envoy's records name no handled message before the loss, so their loss proves nothing: ${String(error).slice(0, 900)}`);
  });
  const lost = await losesTheMailboxes(session, async () => undefined, [SESSION_RECORDS]);
  await relay.publish(id, fresh);
  await until("the new mailbox to hold the new message", async () => ((await stores.copies(fresh).catch(() => [])).length > 0 ? true : undefined), COMES_AGAIN_MS, session.log).catch((error: unknown) => {
    throw new Refusal(`The servers fill no mailbox after the loss, so no program can get its mail: ${String(error).slice(0, 900)}`);
  });
  const listAtTheStart = (await stores.list()) ?? null;
  if (listAtTheStart?.includes(issue) !== true) throw new Refusal(`Envoy knows no list of the session any more, so the gap is no sign of a lost record: ${JSON.stringify(listAtTheStart)}`);
  for (const words of [handled, unread, onTheTopic, ...(command === undefined ? [] : [command.text(ranBefore!), command.text(waited!)])])
    await until("the new mailbox to hold a message from before the loss", async () => ((await stores.copies(words)).length > 0 ? true : undefined), OLD_COPIES_MS, session.log).catch((error: unknown) => {
      throw new Refusal(`The new mailbox lacks a message from before the loss, so the start proves nothing of it: ${String(error).slice(0, 900)}`);
    });
  const namedAtTheStart = await namedAsHandled(session, id);
  if (namedAtTheStart.named.length > 0) throw new Refusal(`Envoy still names a message that the session handled, so the gap is not the only sign: ${JSON.stringify(namedAtTheStart)}`);
  const placesAtTheStart = { handled: (await stores.copies(handled)).length, unread: (await stores.copies(unread)).length, onTheTopic: (await stores.copies(onTheTopic)).length };

  const readBefore = { onlyTheGap: session.requests(ONLY_THE_GAP), otherSign: session.requests(OTHER_SIGN) };
  const next = onANewDisk();
  const startsAt = Date.now();
  await next.begin();
  const shownAfter = (words: string): Promise<number | null> => shows(next, words, COMES_AGAIN_MS).then(() => Date.now() - startsAt, () => null);
  const shownAfterMs: Record<string, number | null> = { fresh: await shownAfter(fresh) };
  await relay.publish(id, later);
  shownAfterMs.later = await shownAfter(later);
  if (command !== undefined) {
    await relay.person(id, command.text(ranAfter!), "steer");
    await until("the new command of the person to run", () => (command.ran(ranAfter!) > 0 ? true : undefined), MAIL_MS, next.log).catch(() => false);
  }
  await asks(next);
  await Bun.sleep(LATE_COPY_MS);
  await asks(next);
  await next.capture("final-native");
  const all = { handled, onTheTopic, unread, fresh, later };
  const ofBefore: Record<string, string> = { handled, onTheTopic, unread };
  if (command !== undefined) Object.assign(ofBefore, { ranBefore: command.text(ranBefore!), waited: command.text(waited!) });
  const counted = async (): Promise<Record<string, Json>> => {
    const split = (await next.rows(id)).map((row) => row.split(/^envoy:$/m));
    return Object.fromEntries(Object.entries({ ...all, ...ofBefore }).map(([name, words]) => {
      // Dispatch's list of what people wrote also names a command, in a row that is no card.
      const own = split.flatMap((parts) => (name in all ? parts : parts.slice(1))).filter((card) => card.includes(words));
      return [name, { rows: own.length, saysRepeat: own.filter((card) => card.includes(MAY_BE_A_REPEAT)).length, read: next.requests(words) }];
    }));
  };
  const linesAtTheStart = { told: await told(next, id), owed: await owedLines(next, id) };
  const topicsAtTheStart = listedIn(await next.records(id));
  const atTheStart = {
    counts: await counted(), recordLost: timesIn(linesAtTheStart.told), stillOwed: timesIn(linesAtTheStart.owed), topics: topicsAtTheStart,
    isStillFollowed: topicsAtTheStart.some((topic) => topic.includes(issue)), listLost: timesIn(linesAtTheStart.told, LIST_LOST), isListLossRead: next.requests(LIST_LOST_WORDS) > 0,
  };
  const waitingCommand = command === undefined ? null : await attemptsOf(next, waiting);
  await next.stopInOrder();
  await next.resume();
  const last = marker("sent-after-a-later-start");
  await arrives(next, last, AFTER_A_KILL_MS);
  await asks(next);
  await Bun.sleep(LATE_COPY_MS);
  await asks(next);
  await next.capture("after-a-later-start");

  const counts = await counted();
  const copies = async (words: string): Promise<number> => (await stores.copies(words)).length;
  const comesAgain = { handled: await copies(handled), onTheTopic: await copies(onTheTopic), unread: await copies(unread), ranBefore: command === undefined ? null : await copies(command.text(ranBefore!)), waited: command === undefined ? null : await copies(command.text(waited!)) };
  const commands = command === undefined ? null : { ranBefore: command.ran(ranBefore!), waited: command.ran(waited!), ranAfter: command.ran(ranAfter!) };
  const said = await told(next, id);
  const owed = await owedLines(next, id);
  const recordAfter = await next.records(id);
  const payloads = recordAfter.map(({ payload }) => payload).filter((payload) => typeof payload === "object" && payload !== null);
  const signs = payloads.flatMap(({ recordLostAt, repeats, knewList }) => (recordLostAt === undefined && repeats === undefined && knewList === undefined ? [] : [{ recordLostAt, repeats, knewList }]));
  const found = {
    lost, before, namedBefore, namedAtTheStart, listAtTheStart, placesAtTheStart, comesAgain, shownAfterMs, counts, commands, signs,
    ofTheOldRecord: recordAfter.filter(({ id: row }) => recordBefore.has(String(row))).length,
    recordLost: timesIn(said), stillOwed: timesIn(owed), isRecordLossRead: next.requests(ONLY_THE_GAP) > readBefore.onlyTheGap, isOtherSignRead: next.requests(OTHER_SIGN) > readBefore.otherSign, waitingCommand, untrueAtTheFirstStart, atTheStart,
    losses: lossesIn(A_LOSS, said, owed), outages: lossesIn(ANY_LOSS, said).filter((line) => !A_LOSS.test(line)), said,
    frames: relayFrames(next, [id], Object.values(all)),
  };
  judged(next, "lost-record.jsonl", "native-lost-record", found);
  if (found.ofTheOldRecord > 0 || recordAfter.length === 0) throw new Refusal(`The record was not lost: ${found.ofTheOldRecord} of its rows are in the ${recordAfter.length} of the new one`);
  if (signs.some(({ recordLostAt, repeats }) => recordLostAt !== undefined && repeats !== undefined)) throw new Refusal("Envoy named a message that the record lacks, so the gap was not the only sign");
  if (found.recordLost + found.stillOwed === 0 && !said.concat(owed).some((line) => A_GAP.test(line))) throw new Refusal("Envoy told of no gap of the mailbox, so nothing could show that the record was lost");
  if (Object.values(comesAgain).some((count) => count === 0)) throw new Refusal(`The new mailbox lacks something from before the loss, so it proves nothing that the agent does not get it: ${JSON.stringify(comesAgain)}`);
  assert.equal(found.frames, 0, "The relay carried a message");
  assert.deepEqual([counts.fresh!.rows, counts.fresh!.read > 0, counts.later!.rows, counts.later!.read > 0, counts.later!.saysRepeat], [1, true, 1, true, 0], "A message that was sent after the loss does not show once, or the agent did not read it, or a new one is called a repeat");
  assert.deepEqual([found.recordLost, found.stillOwed, found.isRecordLossRead, found.isOtherSignRead], [1, 0, true, false], `The agent reads ${found.recordLost} times that its record was lost, and once is right, without the words for a conversation that was put back`);
  assert.deepEqual([atTheStart.recordLost, atTheStart.stillOwed], [1, 0], `Before the program starts once more, the agent has read ${atTheStart.recordLost} times that its record was lost`);
  assert.deepEqual(untrueAtTheFirstStart, [], "A session that starts for the first time reads that its list or its record was lost");
  const isListGone = !atTheStart.isStillFollowed;
  assert.deepEqual([atTheStart.listLost, atTheStart.isListLossRead], [isListGone ? 1 : 0, isListGone], `The session ${isListGone ? "no longer follows" : "still follows"} its topic, and its conversation says ${atTheStart.listLost} times that its list was lost`);
  assert.equal(timesIn(said, LIST_LOST), atTheStart.listLost, "The agent reads again at a later start that its list was lost");
  assert(!said.concat(owed).some((line) => PUT_BACK.test(line)), "The agent reads that its conversation was put back, and it was not");
  if (commands !== null) {
    assert.equal(commands.ranAfter, 1, "A command that a person sends once the session is back does not run once");
    assert.equal(commands.ranBefore, 1, "A command that ran before the loss runs again");
    assert.equal(commands.waited, 0, "A command from before the loss runs although nothing says whether it ran already");
    assert(/This command did not run/i.test(JSON.stringify(waitingCommand ?? "")), `The person is not told that the waiting command did not run: ${JSON.stringify(waitingCommand).slice(0, 900)}`);
  }
  for (const [name, at] of Object.keys(ofBefore).flatMap((name) => [[name, atTheStart.counts], [name, counts]] as const)) {
    const { rows, saysRepeat } = at[name]!;
    assert.equal(rows, 1, `The message "${name}" from before the loss shows ${rows} times in the new conversation`);
    assert.equal(saysRepeat, rows, `The message "${name}" from before the loss comes again and does not say that it may be a repeat`);
  }
}
