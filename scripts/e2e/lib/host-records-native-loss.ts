import { strict as assert } from "node:assert";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { A_LOSS, AFTER_A_KILL_MS, ANY_LOSS, arrives, asks, follows, inTheMailbox, judged, lossesIn, type NativeSession, owedLines, relayFrames, rowsWith, shows, storesOf, told, waitsUnread } from "./host-records-native-checks";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { hasNoProject } from "./host-records-pi-way-back";
import { type Json, Refusal, until } from "./host-records-runtime";

const MAIL = "ENVOY_MAILBOXES";
/** The sessions' records, which name the last message that a session handled. They stand on the same servers as the mailboxes. */
export const SESSION_RECORDS = "KV_envoy_session_records";
const IS_AWAY_MS = 20_000;
const COMES_AGAIN_MS = 600_000;
const REACHES_MS = 10_000;
const WIDE = "notifications.dispatch.issue.>";

/**
 * Takes the mailboxes' stream away while the services run, and each stream of `alsoLost` with it. The topology job of a deployment makes them again,
 * empty and each with an identity of its own.
 */
export async function losesTheMailboxes(session: NativeSession, whileAway: () => Promise<void>, alsoLost: readonly string[] = []): Promise<Json> {
  const services = servicesOf(session);
  if (services.nativeServers === undefined) throw new Refusal("This case needs the mailboxes on servers of their own");
  const { streams } = await session.relay.manager();
  const asked = join(services.tokens, "native-stores-anew");
  const answer = join(services.tokens, "native-stores-made");
  rmSync(answer, { force: true });
  const names = [MAIL, ...alsoLost];
  const stand = (): Promise<{ id: string | null; messages: number; last: number }[]> =>
    Promise.all(names.map(async (name) => {
      const { config, state } = await streams.info(name);
      return { id: config.metadata?.envoy_stream_id ?? null, messages: state.messages, last: state.last_seq };
    }));
  const before = await stand();
  const takenAt = Date.now();
  let backAlready: string[] = [];
  try {
    for (const name of names) await streams.delete(name);
    await whileAway();
    await Bun.sleep(IS_AWAY_MS);
    const isThere = await Promise.all(names.map((name) => streams.info(name).then(() => true, () => false)));
    backAlready = names.filter((_, place) => isThere[place]);
  } finally {
    writeFileSync(asked, "yes\n");
  }
  const said = await until("the topology job to make the lost stores again", () => (existsSync(answer) ? readFileSync(answer, "utf8") : undefined), 400_000, session.log);
  const madeAt = Date.now();
  if (!said.startsWith("0\n")) throw new Refusal(`The topology job did not make the lost stores again: ${said.slice(-1_500)}`);
  const after = await stand();
  const others = names.slice(1).map((name, place) => ({ name, before: before[place + 1]!, after: after[place + 1]! }));
  const found = { takenAt, madeAt, isBackAlready: backAlready.length > 0, before: before[0]!, after: after[0]!, others };
  if (backAlready.length > 0) throw new Refusal(`Another program made ${backAlready.join(" and ")} again: ${JSON.stringify(found)}`);
  for (const [place, name] of names.entries())
    if (before[place]!.id === null || before[place]!.id === after[place]!.id) throw new Refusal(`${name} came back with the same identity: ${JSON.stringify(found)}`);
  return found;
}

/**
 * The servers lose the mailboxes alone, and the log still holds every message. The agent works, or its program is stopped, and it has unread mail.
 * Each message that the log holds shows once, and the agent hears of no missing mail, since none is missing.
 */
export async function losesMailboxes(session: NativeSession, how: "works" | "is stopped"): Promise<void> {
  const { relay } = session;
  await session.begin();
  const id = session.id();
  const stores = await storesOf(session);
  const issue = await follows(session);
  const [handled, unread, onTheTopic, away, fresh] = [marker("handled-before-the-loss"), marker("unread-at-the-loss"), marker("unread-of-a-topic"), marker("sent-while-the-store-was-away"), marker("sent-after-the-loss")];
  await arrives(session, handled);
  await asks(session);
  const ages = (): Promise<void> => Bun.sleep(Number(process.env.HOST_RECORDS_UNREAD_AGE_MS ?? "0"));
  const whileAway = async (): Promise<void> => {
    await relay.publish(id, away);
  };
  const placesOf = async (words: string): Promise<readonly number[]> => (await stores.copies(words)).map(({ seq }) => seq);
  const placesBefore: Record<string, readonly number[]> = {};
  const isUnread = async (): Promise<void> => {
    await relay.commentIssue(issue, onTheTopic);
    await inTheMailbox(stores, onTheTopic);
    await ages();
    for (const words of [handled, unread, onTheTopic]) placesBefore[words] = await placesOf(words);
  };
  let lost: Json;
  let goesOnAt = 0;
  let copiedAfterMs: number | null = null;
  if (how === "works") {
    const goesOn = await session.heldTurn();
    try {
      await waitsUnread(session, stores, unread);
      await isUnread();
      lost = await losesTheMailboxes(session, whileAway);
      await Bun.sleep(REACHES_MS);
    } finally {
      goesOnAt = Date.now();
      goesOn();
    }
    await relay.publish(id, fresh);
  } else {
    await session.stopInOrder();
    await relay.publish(id, unread);
    await inTheMailbox(stores, unread);
    await isUnread();
    lost = await losesTheMailboxes(session, whileAway);
    goesOnAt = Date.now();
    await relay.publish(id, fresh);
    copiedAfterMs = await until("the new mailbox to hold the new message", async () => ((await stores.copies(fresh).catch(() => [])).length > 0 ? Date.now() - goesOnAt : undefined), COMES_AGAIN_MS, session.log).catch(() => null);
    await session.resume();
  }
  const shownAt = async (words: string, ms: number): Promise<number | null> => {
    await shows(session, words, ms).catch(() => undefined);
    return (await rowsWith(session, id, words)) > 0 ? Date.now() - goesOnAt : null;
  };
  const shownAfterMs = { fresh: await shownAt(fresh, COMES_AGAIN_MS), unread: await shownAt(unread, 180_000), onTheTopic: await shownAt(onTheTopic, 180_000), away: await shownAt(away, 180_000) };
  const isReadByItself = await until("the agent to read the new message by itself", () => (session.requests(fresh) > 0 ? true : undefined), 120_000, session.log).catch(() => false);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const all = { handled, unread, onTheTopic, away, fresh };
  const each = async <T>(count: (words: string) => Promise<T>): Promise<Record<keyof typeof all, T>> => ({ handled: await count(handled), unread: await count(unread), onTheTopic: await count(onTheTopic), away: await count(away), fresh: await count(fresh) });
  const counts = await each((words) => rowsWith(session, id, words));
  const read = await each(async (words) => session.requests(words));
  const placesAfter = await each(placesOf);
  const inTheLog = await each(async (words) => (await stores.entries("ENVOY_NOTIFICATIONS", words)).length);
  const said = await told(session, id);
  const losses = lossesIn(A_LOSS, said, await owedLines(session, id));
  const outages = lossesIn(ANY_LOSS, said).filter((line) => !A_LOSS.test(line));
  const frames = relayFrames(session, [id], Object.values(all));
  judged(session, "store-loss.jsonl", "native-store-loss", { how, lost, copiedAfterMs, shownAfterMs, isReadByItself, counts, read, placesBefore, placesAfter, inTheLog, losses, outages, said, frames });
  if (Object.values(inTheLog).some((count) => count === 0)) throw new Refusal(`The log lacks a message, so a missing one proves nothing: ${JSON.stringify(inTheLog)}`);
  assert(counts.fresh > 0, "The agent gets no message any more after the mailboxes came back");
  assert([unread, onTheTopic, away, fresh].every((words) => Object.entries(all).some(([name, one]) => one === words && placesAfter[name as keyof typeof all].length > 0)), `The new mailbox lacks a message that the log holds: ${JSON.stringify(placesAfter)}`);
  assert.deepEqual(counts, { handled: 1, unread: 1, onTheTopic: 1, away: 1, fresh: 1 }, "A message that the log still holds does not show once after the mailboxes came back");
  assert(isReadByItself, "The new message starts no turn of the agent");
  assert(read.unread > 0 && read.onTheTopic > 0 && read.away > 0 && read.fresh > 0, `The agent did not read each message: ${JSON.stringify(read)}`);
  assert.equal(losses.length, 1, `The agent reads ${losses.length} times that mail may be missing, and once is right after the loss of a store`);
  assert(outages.length <= 1, `The agent is told ${outages.length} times that messages may not have reached it`);
  assert.equal(frames, 0, "The relay carried a message");
}

/**
 * The agent asks for the topic of a private project by name and by a wider one. Without the project it gets an open message of the wider topic alone.
 * The control is the same with an agent whose pod has the project: that one gets the private messages too.
 */
export async function neverSeesAProject(session: NativeSession): Promise<void> {
  const projects = process.env.HOST_RECORDS_AGENT_PROJECTS;
  if (projects !== "PRIV" && projects !== "NAT,PRIV") throw new Refusal("This case needs HOST_RECORDS_AGENT_PROJECTS=PRIV, or NAT,PRIV as its control");
  const mayRead = projects === "NAT,PRIV";
  const { relay } = session;
  const project = await hasNoProject(session);
  await session.begin();
  const id = session.id();
  const stores = await storesOf(session);
  await session.prompt(`HOST-RECORDS-FOLLOW:${project.topic}`);
  const afterTheName = (await stores.list()) ?? null;
  const answer = (await session.rows(id)).filter((row) => row.includes(project.topic)).map((row) => row.slice(0, 900));
  await session.prompt(`HOST-RECORDS-FOLLOW:${WIDE}`);
  await until("the list to name the wider topic", async () => ((await stores.list())?.includes(WIDE) ? true : undefined), 120_000, session.log);
  const list = (await stores.list()) ?? null;
  const openIssue = await relay.ensureIssue("NAT", "An open issue below the wider topic");
  const otherIssue = await relay.ensureIssue("ELSE", "An issue of an open project that the pod does not name");
  const logged = async (words: string): Promise<number> =>
    until("the log to hold the message", async () => (await stores.entries("ENVOY_NOTIFICATIONS", words).catch(() => []))[0]?.seq, 120_000, session.log);
  const sends = async (when: string) => {
    const [secret, other, open] = [marker(`private-${when}`), marker(`of-another-open-project-${when}`), marker(`open-${when}`)];
    await relay.commentIssue(project.issue, secret);
    const secretAt = await logged(secret);
    await relay.commentIssue(otherIssue, other);
    await logged(other);
    await relay.commentIssue(openIssue, open);
    const openAt = await logged(open);
    if (secretAt >= openAt) throw new Refusal("The log holds the private message behind the open one, so the open one proves nothing about it");
    return { secret, other, open };
  };
  const comes = (words: string, ms: number): Promise<number> =>
    shows(session, words, ms).catch((error: unknown) => {
      throw new Refusal(`The wider topic brings no open message, so the silence about the private one proves nothing: ${String(error).slice(0, 900)}`);
    });
  const first = await sends("at-work");
  await comes(first.open, 300_000);
  await Bun.sleep(LATE_COPY_MS);
  await session.stopInOrder();
  const second = await sends("while-stopped");
  await session.resume();
  await comes(second.open, AFTER_A_KILL_MS);
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const seenOf = async (words: string) => ({ rows: await rowsWith(session, id, words), read: session.requests(words), copies: (await stores.copies(words)).length });
  const secrets = [await seenOf(first.secret), await seenOf(second.secret)];
  const others = [await seenOf(first.other), await seenOf(second.other)];
  const opens = [await seenOf(first.open), await seenOf(second.open)];
  const cards = (await session.rows(id)).flatMap((row) => row.split(/^envoy:$/m).slice(1)).filter((card) => card.includes(`${project.issue}`) && !card.includes(`This session does not follow ${project.topic}`)).map((card) => card.slice(0, 600));
  const copies = (await stores.copies(project.issue)).map(({ seq, subject, headers }) => ({ seq, subject, headers }));
  const lines = lossesIn(ANY_LOSS, await told(session, id), await owedLines(session, id));
  judged(session, "never-sees.jsonl", "native-never-sees-a-project", { mayRead, issue: project.issue, afterTheName, answer, list, secrets, others, opens, cards, copies, lines });
  assert.deepEqual(opens.map(({ rows, read }) => [rows, read > 0]), [[1, true], [1, true]], "An open message of the wider topic does not show once, or the agent did not read it");
  if (mayRead) {
    assert.deepEqual(secrets.map(({ rows, read }) => [rows, read > 0]), [[1, true], [1, true]], "An agent that may see the project does not get its messages once");
    return;
  }
  if (afterTheName?.includes(project.issue) !== true && answer.length === 0) throw new Refusal("Nothing shows that the agent asked for the private topic by its name");
  assert.deepEqual(secrets, [1, 2].map(() => ({ rows: 0, read: 0, copies: 0 })), "A private message reached an agent that may not see the project");
  assert.deepEqual([cards, copies], [[], []], "A card or a stored message names the private issue");
  assert.deepEqual(lines, [], "The agent is told of missing mail although nothing that it may see is missing");
}
