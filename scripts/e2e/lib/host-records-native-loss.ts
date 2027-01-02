import { strict as assert } from "node:assert";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { ANY_LOSS, arrives, asks, inTheMailbox, judged, lossesIn, type NativeSession, owedLines, relayFrames, rowsWith, shows, storesOf, told, waitsUnread } from "./host-records-native-checks";
import { LATE_COPY_MS, marker, servicesOf } from "./host-records-pi-real-native";
import { hasNoProject } from "./host-records-pi-way-back";
import { type Json, Refusal, until } from "./host-records-runtime";

const MAIL = "ENVOY_MAILBOXES";
const IS_AWAY_MS = 20_000;
const COMES_AGAIN_MS = 600_000;
const REACHES_MS = 10_000;
const WIDE = "notifications.dispatch.issue.>";

/** Takes the mailboxes' stream away while the services run. The topology job of a deployment makes it again, empty and with an identity of its own. */
async function losesTheMailboxes(session: NativeSession, whileAway: () => Promise<void>): Promise<Json> {
  const services = servicesOf(session);
  if (services.nativeServers === undefined) throw new Refusal("This case needs the mailboxes on servers of their own");
  const { streams } = await session.relay.manager();
  const asked = join(services.tokens, "native-stores-anew");
  const answer = join(services.tokens, "native-stores-made");
  rmSync(answer, { force: true });
  const before = await streams.info(MAIL);
  const takenAt = Date.now();
  await streams.delete(MAIL);
  await whileAway();
  await Bun.sleep(IS_AWAY_MS);
  const isBackAlready = await streams.info(MAIL).then(
    () => true,
    () => false
  );
  writeFileSync(asked, "yes\n");
  const said = await until("the topology job to make the mailboxes again", () => (existsSync(answer) ? readFileSync(answer, "utf8") : undefined), 400_000, session.log);
  const madeAt = Date.now();
  if (!said.startsWith("0\n")) throw new Refusal(`The topology job did not make the mailboxes again: ${said.slice(-1_500)}`);
  const after = await streams.info(MAIL);
  const idOf = ({ config }: typeof before): string | null => config.metadata?.envoy_stream_id ?? null;
  const found = { takenAt, madeAt, isBackAlready, before: { id: idOf(before), messages: before.state.messages, last: before.state.last_seq }, after: { id: idOf(after), messages: after.state.messages, last: after.state.last_seq } };
  if (found.before.id === found.after.id) throw new Refusal(`The mailboxes came back with the same identity: ${JSON.stringify(found)}`);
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
  const [handled, unread, away, fresh] = [marker("handled-before-the-loss"), marker("unread-at-the-loss"), marker("sent-while-the-store-was-away"), marker("sent-after-the-loss")];
  await arrives(session, handled);
  await asks(session);
  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const whileAway = async (): Promise<void> => {
    await relay.publish(id, away);
  };
  let lost: Json;
  let goesOnAt = 0;
  let copiedAfterMs: number | null = null;
  if (how === "works") {
    const goesOn = await session.heldTurn();
    try {
      await waitsUnread(session, stores, unread);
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
  const shownAfterMs = { fresh: await shownAt(fresh, COMES_AGAIN_MS), unread: await shownAt(unread, 180_000), away: await shownAt(away, 180_000) };
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const all = { handled, unread, away, fresh };
  const each = async (count: (words: string) => Promise<number>): Promise<Record<keyof typeof all, number>> => ({ handled: await count(handled), unread: await count(unread), away: await count(away), fresh: await count(fresh) });
  const counts = await each((words) => rowsWith(session, id, words));
  const read = await each(async (words) => session.requests(words));
  const inStream = (stream: string) => async (words: string): Promise<number> => (await stores.entries(stream, words).catch(() => [])).length;
  const copies = await each(inStream(MAIL));
  const inTheLog = await each(inStream("ENVOY_NOTIFICATIONS"));
  const losses = lossesIn(ANY_LOSS, await told(session, id), await owedLines(session, id));
  const frames = relayFrames(session, [id], Object.values(all));
  judged(session, "store-loss.jsonl", "native-store-loss", { how, lost, copiedAfterMs, shownAfterMs, counts, read, copies, inTheLog, losses, frames });
  if (Object.values(inTheLog).some((count) => count === 0)) throw new Refusal(`The log lacks a message, so a missing one proves nothing: ${JSON.stringify(inTheLog)}`);
  assert(counts.fresh > 0, "The agent gets no message any more after the mailboxes came back");
  assert.deepEqual(counts, { handled: 1, unread: 1, away: 1, fresh: 1 }, "A message that the log still holds does not show once after the mailboxes came back");
  assert(read.unread > 0 && read.away > 0 && read.fresh > 0, `The agent did not read each message: ${JSON.stringify(read)}`);
  assert.deepEqual(losses, [], "The agent is told of missing mail although each message came");
  assert.equal(frames, 0, "The relay carried a message");
}

/** The agent's pod never has the private project. The agent asks for its topic by name and by a wider one, and gets an open message of the wider one alone. */
export async function neverSeesAProject(session: NativeSession): Promise<void> {
  if (process.env.HOST_RECORDS_AGENT_PROJECTS !== "PRIV") throw new Refusal("This case needs HOST_RECORDS_AGENT_PROJECTS=PRIV, or the project is not private");
  const { relay } = session;
  const project = await hasNoProject(session);
  await session.begin();
  const id = session.id();
  const stores = await storesOf(session);
  await session.prompt(`HOST-RECORDS-FOLLOW:${project.topic}`);
  const afterTheName = (await stores.list()) ?? null;
  await session.prompt(`HOST-RECORDS-FOLLOW:${WIDE}`);
  await until("the list to name the wider topic", async () => ((await stores.list())?.includes(WIDE) ? true : undefined), 120_000, session.log);
  const list = (await stores.list()) ?? null;
  const secret = marker("private-for-others");
  await relay.commentIssue(project.issue, secret);
  const openIssue = await relay.ensureIssue("NAT", "An open issue below the wider topic");
  const open = marker("open-on-the-wider-topic");
  await relay.commentIssue(openIssue, open);
  await shows(session, open, 300_000).catch((error: unknown) => {
    throw new Refusal(`The wider topic brings no open message, so its silence about the private one proves nothing: ${String(error).slice(0, 900)}`);
  });
  await until("the log to hold the private message", async () => ((await stores.entries("ENVOY_NOTIFICATIONS", secret).catch(() => [])).length > 0 ? true : undefined), 120_000, session.log);
  await Bun.sleep(LATE_COPY_MS);
  await session.kill();
  const secretWhileStopped = marker("private-while-stopped");
  const openWhileStopped = marker("open-while-stopped");
  await relay.commentIssue(project.issue, secretWhileStopped);
  await relay.commentIssue(openIssue, openWhileStopped);
  await session.resume();
  await shows(session, openWhileStopped, 300_000).catch((error: unknown) => {
    throw new Refusal(`The open message sent to the stopped program never comes, so the silence about the private one proves nothing: ${String(error).slice(0, 900)}`);
  });
  await asks(session);
  await Bun.sleep(LATE_COPY_MS);
  await session.capture("final-native");
  const seenOf = async (words: string) => ({
    rows: await rowsWith(session, id, words),
    read: session.requests(words),
    copies: (await stores.entries(MAIL, words, `notifications.envoy.mailbox.session.${id}.`).catch(() => [])).length,
    inTheLog: (await stores.entries("ENVOY_NOTIFICATIONS", words).catch(() => [])).length,
  });
  const secrets = [await seenOf(secret), await seenOf(secretWhileStopped)];
  const opens = [await seenOf(open), await seenOf(openWhileStopped)];
  const title = "An issue of a private project";
  const titles = { rows: await rowsWith(session, id, title), read: session.requests(title) };
  judged(session, "never-sees.jsonl", "native-never-sees-a-project", { topic: project.topic, afterTheName, list, secrets, opens, titles });
  if (secrets.some(({ inTheLog }) => inTheLog === 0)) throw new Refusal("The log lacks a private message");
  assert.deepEqual(secrets.map(({ rows, read, copies }) => ({ rows, read, copies })), [1, 2].map(() => ({ rows: 0, read: 0, copies: 0 })), "A private message reached an agent that may not see the project");
  assert.deepEqual(opens.map(({ rows }) => rows), [1, 1], "An open message of the wider topic does not show once");
  assert.deepEqual(titles, { rows: 0, read: 0 }, "The title of the private issue reached an agent that may not see the project");
}
