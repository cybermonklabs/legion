import { strict as assert } from "node:assert";
import { join } from "node:path";
import { A_LOSS, AFTER_A_KILL_MS, ANY_LOSS, arrives, asks, inTheMailbox, judged, lossesIn, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, storesOf, told } from "./host-records-native-checks";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { DeadlineError, type Json, record, Refusal, until } from "./host-records-runtime";

/** Long enough for a stored message to reach the program behind its running turn. */
const REACHES_MS = 10_000;
/** The library speaks of a silence once a message has waited two minutes for its host. */
const SILENCE_MS = 150_000;

/**
 * Two messages of an agent come during a turn, so the plugin or the program keeps them. Then the person stops the turn, or the program is killed.
 * Each of the two shows once after that, the agent reads it, and the next message still comes. After a Stop an agent's next message may wait for an input.
 * Nobody types there: a person's message from Dispatch starts a turn, and that turn brings the one that waits. Meanwhile the agent hears of no loss.
 */
export async function keepsCards(session: NativeSession, then: "stop" | "kill"): Promise<void> {
  const { relay } = session;
  await session.begin();
  const id = session.id();
  await arrives(session, marker("handled-before-the-turn"));
  await asks(session);
  const stores = await storesOf(session);
  const words = [marker("kept-first"), marker("kept-second")];
  const unwatch = relay.watchTurns(id);
  const rowsOf = async (ids: readonly string[]): Promise<readonly number[]> => {
    const records = (await session.records(id)).map((row) => JSON.stringify(row));
    return ids.map((each) => records.filter((row) => row.includes(each)).length);
  };
  const stops = async (): Promise<number> => (await session.rows(id)).filter((row) => row.startsWith("[Request interrupted")).length;
  const stopsBefore = await stops();
  const places = async (): Promise<Json> => {
    const lines = ((await session.heldLines?.(id)) ?? []).join("\n");
    return { rows: await Promise.all(words.map((each) => rowsWith(session, id, each))), heldByTheProgram: words.map((each) => lines.includes(each)), read: words.map((each) => session.requests(each)) };
  };
  let goesOn = (): void => undefined;
  let found: Json = {};
  try {
    const turnFrom = Date.now();
    goesOn = await session.heldTurn();
    const { turnId } = (await relay.heldTurn({ id, launchedAt: turnFrom })).frame;
    const ids: string[] = [];
    for (const each of words) {
      ids.push(String((await relay.agent(id, each)).event_id));
      await inTheMailbox(stores, each);
    }
    await Bun.sleep(REACHES_MS);
    const kept = await places();
    const inTheRecords = await rowsOf(ids);
    found = { then, ids, kept, inTheRecords };
    if (!words.every((_, number) => (kept.heldByTheProgram as boolean[])[number] || inTheRecords[number]! > 0)) throw new Refusal(`A message had not reached the program before the turn was ended: ${JSON.stringify(found)}`);
    if ((kept.rows as number[]).some((count) => count > 0) || (kept.read as number[]).some((count) => count > 0)) throw new Refusal(`A message does not wait behind the turn: ${JSON.stringify(kept)}`);
    if (then === "stop") {
      found.stopped = await relay.interrupt(id, turnId);
      goesOn();
      await Bun.sleep(LATE_COPY_MS);
      const stopped = (await stops()) - stopsBefore;
      if (stopped !== 1) throw new Refusal(`The Stop did not end the turn: ${stopped} ${JSON.stringify(found.stopped).slice(0, 600)}`);
    } else {
      await session.kill();
      goesOn();
      found.atTheKill = await places();
      await session.resume();
    }
  } finally {
    goesOn();
    unwatch();
  }
  found.beforeAnybodyTypes = await places();
  const comesFrom = Date.now();
  const isThere = async (): Promise<true | undefined> => {
    const now = await places();
    return words.every((_, number) => (now.rows as number[])[number]! > 0 || (now.heldByTheProgram as boolean[])[number]) ? true : undefined;
  };
  found.comeAfterMs = await until("both to show or to wait as the program's own notes", isThere, then === "kill" ? AFTER_A_KILL_MS : MAIL_MS, session.log).then(() => Date.now() - comesFrom, () => null);
  record(join(session.dir, "kept-cards-before-the-next-message.jsonl"), { at: Date.now(), ...found });
  const late = marker("after-it");
  let afterTheStop: Json | undefined;
  if (then === "kill") await arrives(session, late, AFTER_A_KILL_MS);
  else {
    const where = async (): Promise<Json> => ({ rows: await rowsWith(session, id, late), isHeldByTheProgram: ((await session.heldLines?.(id)) ?? []).some((line) => line.includes(late)), read: session.requests(late) });
    const cardAt = Date.now();
    await relay.publish(id, late);
    await inTheMailbox(stores, late);
    await Bun.sleep(SILENCE_MS);
    const beforeThePerson = await where();
    if (Number(beforeThePerson.read) > 0) throw new Refusal(`The agent read the next message before the person wrote, so the person's message proves nothing: ${JSON.stringify(beforeThePerson)}`);
    const saidBefore = lossesIn(ANY_LOSS, await told(session));
    const ofThePerson = marker("of-the-person-after-the-stop");
    const personAt = Date.now();
    const sent = await relay.person(id, ofThePerson, "steer");
    const isRead = (words: string): Promise<number | null> =>
      until("the agent to read it while nobody types", () => (session.requests(words) > 0 ? Date.now() - personAt : undefined), MAIL_MS, session.log).catch((error: unknown) => {
        if (error instanceof DeadlineError) return null;
        throw error;
      });
    const personReadAfterMs = await isRead(ofThePerson);
    const cardReadAfterMs = await isRead(late);
    await Bun.sleep(LATE_COPY_MS);
    afterTheStop = { waitedMs: personAt - cardAt, beforeThePerson, saidBefore, person: sent.id, personReadAfterMs, cardReadAfterMs, whileNobodyTyped: await where(), personRead: session.requests(ofThePerson) };
    record(join(session.dir, "kept-cards-after-the-stop.jsonl"), { at: Date.now(), ...afterTheStop });
  }
  await asks(session);
  const readAfterMs = await until("the agent to read both", () => (words.every((each) => session.requests(each) > 0) ? Date.now() : undefined), MAIL_MS, session.log).then(() => true, () => false);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const atTheEnd = await places();
  const said = await told(session);
  /** A kill ends the session's connection, so that some messages may not have reached it is true there. */
  const ofALoss = then === "stop" ? ANY_LOSS : A_LOSS;
  judged(session, "kept-cards.jsonl", "native-kept-card", { ...found, afterTheStop, readBoth: readAfterMs, atTheEnd, late: await rowsWith(session, id, late), said, losses: lossesIn(ofALoss, said) });
  assert(afterTheStop === undefined || afterTheStop.personReadAfterMs !== null, "The session is deaf: a person's message from Dispatch starts no turn while another agent's message waits after the Stop");
  assert(afterTheStop === undefined || afterTheStop.cardReadAfterMs !== null, "The turn of the person's message does not bring the message that waited after the Stop");
  assert(readAfterMs, "The agent never reads a message that was kept during the turn");
  assert.deepEqual(atTheEnd.rows, [1, 1], "A message that was kept during the turn does not show once");
  assert.deepEqual(atTheEnd.heldByTheProgram, [false, false], "A message that was kept during the turn waits a second time as the program's own note");
  assert.equal(await rowsWith(session, id, late), 1, "The next message does not show once");
  assert(!((await session.heldLines?.(id)) ?? []).some((line) => line.includes(late)), "The next message waits a second time as the program's own note");
  assert.deepEqual(lossesIn(ofALoss, said), [], "The agent is told of a loss although nothing was lost");
}

/** The agent follows a topic and is stopped. Somebody posts on the topic, and the agent starts again. The post shows once, and the topic is still followed. */
export async function followsWhileStopped(session: NativeSession): Promise<void> {
  const { relay } = session;
  await session.begin();
  const id = session.id();
  const issue = await relay.ensureIssue("NAT", "A topic of a session that is stopped");
  await session.prompt(`HOST-RECORDS-FOLLOW:notifications.dispatch.issue.NAT.${issue}.comment.created`);
  const stores = await storesOf(session);
  const isListed = async (): Promise<true | undefined> => ((await stores.list())?.includes(issue) ? true : undefined);
  await until("the list to name the topic", isListed, MAIL_MS, session.log);
  const posts = [marker("posted-while-it-runs"), marker("posted-while-it-is-stopped"), marker("posted-after-the-start")] as const;
  await relay.commentIssue(issue, posts[0]);
  await shows(session, posts[0], MAIL_MS).catch((error: unknown) => {
    throw new Refusal(`The agent gets no post of the topic while it runs: ${String(error).slice(0, 900)}`);
  });
  await asks(session);
  const stopped = await session.stopInOrder();
  await relay.commentIssue(issue, posts[1]);
  await inTheMailbox(stores, posts[1]);
  await Bun.sleep(REACHES_MS);
  const before = await rowsWith(session, id, posts[1]);
  if (before > 0) throw new Refusal("The post shows before the start");
  const listsBefore = (await stores.lists()).length;
  await session.resume();
  const afterMs = await shows(session, posts[1], AFTER_A_KILL_MS);
  await relay.commentIssue(issue, posts[2]);
  await shows(session, posts[2], MAIL_MS);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const counts = await Promise.all(posts.map((each) => rowsWith(session, id, each)));
  const said = await told(session);
  const found = { stopped, afterMs, listsBefore, listsAtTheEnd: (await stores.lists()).length, relayFrames: relayFrames(session, [id], posts), counts, read: posts.map((each) => session.requests(each) > 0), isListed: (await isListed()) === true, said, losses: lossesIn(A_LOSS, said) };
  judged(session, "follows-while-stopped.jsonl", "native-follows-while-stopped", found);
  assert.deepEqual(counts, [1, 1, 1], "A post does not show once");
  assert(found.read.every(Boolean), "The agent does not read each post");
  assert.equal(found.relayFrames, 0, "A post came by the relay");
  assert(found.isListed, "The topic is no longer followed after the start");
  assert.deepEqual(found.losses, [], "The agent is told of a loss although nothing was lost");
}
