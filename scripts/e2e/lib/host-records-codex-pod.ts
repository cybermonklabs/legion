import { Database } from "bun:sqlite";
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { chmodSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type CodexHost, type CodexMode, marker } from "./host-records-codex-host";
import { rolloutThreads, shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sort } from "./host-records-codex-scenarios";
import { claimedRole, type Role } from "./host-records-role";
import { type Json, Refusal, until } from "./host-records-runtime";
import { withSomeWaiting } from "./host-records-unanswered-records";

interface Mail {
  readonly words: string;
  readonly delivery: Json;
  readonly rows: 0 | 1;
  readonly question?: { readonly id: string; readonly asked: string; readonly posted: number };
}

interface PodSession {
  readonly scenarios: CodexScenarios;
  readonly host: CodexHost;
  readonly role: Role;
  readonly topic: string;
}

async function podSession(
  scenarios: CodexScenarios,
  dir: string,
  mode: CodexMode,
  unloadsSoon: boolean
): Promise<PodSession> {
  const host = scenarios.host(dir, mode, undefined, undefined, Bun.randomUUIDv7());
  if (unloadsSoon) {
    const config = join(host.codexHome, "config.toml");
    writeFileSync(config, `thread_unload_delay_secs = 5\n${readFileSync(config, "utf8")}`);
  }
  await host.start();
  const topic = `notifications.team.host-records-pod-${randomUUID()}`;
  await host.follow(topic);
  const role = await claimedRole(host, scenarios.relay, scenarios.rig.listener);
  return { scenarios, host, role, topic };
}

function rowsInEveryThread(host: CodexHost, words: string): number {
  return shownRows(host.allRollouts(), words).length;
}

async function shownOnce({ scenarios, host }: PodSession, words: string): Promise<Mail> {
  await until(
    `the session to show ${words}`,
    () => (rowsInEveryThread(host, words) > 0 ? true : undefined),
    180_000
  );
  const delivery = await scenarios.relay.settled(host.id, words);
  await scenarios.committed(host, delivery);
  await host.idle();
  assert.deepEqual(
    { rows: rowsInEveryThread(host, words), inTheThread: host.shown(words).length },
    { rows: 1, inTheThread: 1 },
    `The thread that has the session's mail did not show it once: ${words}`
  );
  return { words, delivery, rows: 1 };
}

async function sentToEach(
  { scenarios: { relay }, host, role, topic }: PodSession,
  label: string
): Promise<string[]> {
  const direct = marker(`${label}-direct`);
  const post = marker(`${label}-topic`);
  await relay.publish(host.id, direct);
  await relay.publish(host.id, post, {}, topic);
  return [direct, post, await role.send(label)];
}

async function answersTo({ relay }: CodexScenarios, id: string, asked: string): Promise<number> {
  const thread = JSON.stringify(await relay.messageThread(id));
  return thread.split(`HOST-RECORDS-SIDE-ANSWER-${asked}`).length - 1;
}

async function eachKind(session: PodSession, label: string): Promise<Mail[]> {
  const { scenarios, host } = session;
  const person = marker(`${label}-person`);
  const sent = await sentToEach(session, label);
  await scenarios.relay.person(host.id, person);
  const mail: Mail[] = [];
  for (const words of [...sent, person]) mail.push(await shownOnce(session, words));
  const asked = randomUUID();
  const words = `HOST-RECORDS-SIDE:${asked}`;
  const { id } = await scenarios.relay.person(host.id, words, "btw");
  const delivery = await scenarios.relay.settled(host.id, words);
  const posted = await answersTo(scenarios, id, asked);
  assert(posted > 0, "The side question was settled without an answer on Dispatch");
  return [...mail, { words, delivery, rows: 0, question: { id, asked, posted } }];
}

async function bringAgain(
  { scenarios, host }: PodSession,
  mail: readonly Mail[],
  after: string
): Promise<void> {
  const { relay, model } = scenarios;
  for (const { delivery } of mail) {
    await relay.replay(delivery, host.id);
    await relay.done(await relay.redeliver(delivery));
  }
  await host.idle();
  assert.deepEqual(
    mail.map(({ words }) => rowsInEveryThread(host, words)),
    mail.map(({ rows }) => rows),
    `A message that the session had handled showed again ${after}`
  );
  for (const { question } of mail) {
    if (question === undefined) continue;
    const { id, asked, posted } = question;
    assert.deepEqual(
      {
        asked: model.requests.filter(({ latest }) => latest.includes(`HOST-RECORDS-SIDE:${asked}`))
          .length,
        posted: await answersTo(scenarios, id, asked),
      },
      { asked: 1, posted },
      `A side question that the session had answered was asked or answered again ${after}`
    );
  }
}

async function goesOn(session: PodSession, label: string): Promise<void> {
  const { host, role, topic } = session;
  await role.heldBy(host.id);
  assert((await host.interests()).includes(topic), `The session lost its follow ${label}`);
  for (const words of await sentToEach(session, label)) await shownOnce(session, words);
}

async function killedBeforeTheRecord({ scenarios, host }: PodSession, sort: Sort): Promise<Mail> {
  const words = marker(`line-without-a-record-${sort}`);
  const from = host.events().length;
  host.control("after-confirmRow");
  const { delivery } = await scenarios.send(host, words, sort);
  await scenarios.boundary(host, "after-confirmRow", from, delivery);
  assert.equal(host.shown(words).length, 1, "The thread did not show the message before the kill");
  assert.equal(
    scenarios.completions(host, delivery).length,
    0,
    "The message was recorded before the kill"
  );
  scenarios.relay.assertHeld(delivery);
  await host.capture(`${words}-before-kill`);
  await host.kill();
  host.clearControl();
  return { words, delivery, rows: 1 };
}

async function newThreadAfterTheKill(
  { scenarios: { relay }, host }: PodSession,
  { words }: Mail
): Promise<void> {
  const since = relay.deliveries.length;
  await host.start();
  await relay.settled(host.id, words, since);
}

async function kills(session: PodSession): Promise<void> {
  const { scenarios, host, topic } = session;
  const mail = await eachKind(session, "first-thread");
  await host.kill();
  await host.resume();
  await bringAgain(session, mail, "after a restart");
  for (const sort of ["card", "person"] as const) {
    const sent = await killedBeforeTheRecord(session, sort);
    mail.push(sent);
    await newThreadAfterTheKill(session, sent);
    await bringAgain(session, mail, "in a new thread after a kill between its line and its record");
  }
  const kinds: readonly (readonly [Sort, string?])[] = [["card"], ["person"], ["card", topic]];
  for (const operation of ["after-confirmRow", "after-append"] as const)
    for (const [sort, by] of kinds)
      mail.push({
        ...(await scenarios.crash(host, operation, sort, "queue", "", by)),
        rows: 1,
      });
  await host.kill();
  await host.resume();
  await bringAgain(session, mail, "after a restart of the newest thread");
  await goesOn(session, "after-the-kills");
}

async function heldInTheOlderThread(
  { scenarios: { relay }, host }: PodSession,
  words: readonly string[]
): Promise<void> {
  for (const each of words) relay.assertHeld(await relay.delivery(host.id, each));
  assert.deepEqual(
    words.map((each) => rowsInEveryThread(host, each)),
    words.map(() => 0),
    "The older thread showed a message that this run needs waiting"
  );
}

async function replacedThread(
  session: PodSession,
  later: (older: string) => Promise<readonly string[]> = async () => []
): Promise<void> {
  const { scenarios, host } = session;
  const older = host.thread;
  const mail = await eachKind(session, "in-the-older-thread");
  const waiting = marker("waiting-at-the-new-thread");
  host.queues.freezeNext = 1;
  await scenarios.relay.publish(host.id, waiting);
  await host.queues.next(waiting);
  const sent = [waiting];
  await host.newSession(false, async () => {
    sent.push(...(await sentToEach(session, "during-the-new-thread")));
    await heldInTheOlderThread(session, sent);
  });
  sent.push(...(await later(older)));
  for (const words of sent) mail.push(await shownOnce(session, words));
  await bringAgain(session, mail, "in the thread that replaced the older one");
  await goesOn(session, "in-the-new-thread");
}

function isUnloaded(host: CodexHost, thread: string): boolean {
  const name = readdirSync(host.codexHome).find((each) => /^logs_\d+\.sqlite$/.test(each));
  assert(name, "Codex keeps no log database");
  const logs = new Database(join(host.codexHome, name), { readonly: true });
  try {
    logs.run("PRAGMA busy_timeout = 2000");
    const row = logs
      .query<{ found: number }, [string]>(
        "SELECT count(*) AS found FROM logs WHERE feedback_log_body = ?"
      )
      .get(`thread ${thread} has no subscribers and is idle; shutting down`);
    return row !== null && row.found > 0;
  } finally {
    logs.close();
  }
}

async function mailUntilTheUnload(
  { scenarios: { relay }, host }: PodSession,
  older: string
): Promise<readonly string[]> {
  const sent: string[] = [];
  await until(
    "Codex to unload the older thread",
    async () => {
      if (isUnloaded(host, older)) return true;
      const words = marker(`at-the-unload-${sent.length}`);
      await relay.publish(host.id, words);
      sent.push(words);
      await Bun.sleep(250);
      return undefined;
    },
    120_000
  );
  return sent;
}

async function unloadedThread(session: PodSession): Promise<void> {
  await replacedThread(session, (older) => mailUntilTheUnload(session, older));
}

async function deletedThread(session: PodSession): Promise<void> {
  const { host } = session;
  const older = host.thread;
  const mail = await eachKind(session, "in-the-deleted-thread");
  await host.kill();
  await host.start();
  await host.kill();
  await host.leaveThread(older, "delete");
  assert(!rolloutThreads(host.codexHome).has(older), "Codex kept the file of the deleted thread");
  await host.resume(false);
  for (const words of await sentToEach(session, "after-the-delete"))
    await shownOnce(session, words);
  await bringAgain(
    session,
    mail.map((each) => ({ ...each, rows: 0 })),
    "after the thread that showed it was deleted"
  );
  await goesOn(session, "with-a-deleted-thread");
}

async function archivedThread(session: PodSession): Promise<void> {
  const { host } = session;
  const older = host.thread;
  const sent = await killedBeforeTheRecord(session, "card");
  await host.leaveThread(older, "archive");
  assert(
    host
      .allRollouts()
      .filter(({ thread }) => thread === older)
      .every(({ path }) => path.startsWith(join(host.codexHome, "archived_sessions"))),
    "Codex did not archive the older thread"
  );
  await newThreadAfterTheKill(session, sent);
  await bringAgain(session, [sent], "though an archived thread shows it");
  await goesOn(session, "with-an-archived-thread");
}

async function unreadableThread(session: PodSession): Promise<void> {
  const { scenarios, host } = session;
  if (process.getuid?.() === 0)
    throw new Refusal("Root reads a file of any mode, so run this schedule as another user");
  const older = host.thread;
  const [rollout] = host.rollouts();
  assert(rollout, "The older thread has no file");
  const { path } = rollout;
  const sent = await killedBeforeTheRecord(session, "card");
  const earlier = host.shown("").map(({ text }) => text);
  let isReadable = true;
  const readable = (wanted: boolean): void => {
    chmodSync(path, wanted ? 0o600 : 0);
    isReadable = wanted;
  };
  try {
    await withSomeWaiting(
      {
        ...scenarios.recordsOf(host),
        rows: async () => [
          ...earlier,
          ...(host.thread === older ? [] : host.shown("").map(({ text }) => text)),
        ],
        start: () => host.start(undefined, false),
        capture: async (label) => {
          if (isReadable) await host.capture(label);
        },
      },
      () => {
        readable(false);
        return { reason: path, giveBack: () => readable(true) };
      },
      sent,
      true
    );
  } finally {
    readable(true);
  }
  await bringAgain(session, [sent], "once the older thread could be read again");
  await goesOn(session, "after-the-unreadable-thread");
}

interface PodRun {
  readonly run: (session: PodSession) => Promise<void>;
  readonly mode?: CodexMode;
  readonly unloadsSoon?: true;
}

const runs: Readonly<Record<string, PodRun>> = {
  "pod-restart-and-kills": { run: kills },
  "pod-new-thread": { run: replacedThread },
  "pod-thread-unloaded": { run: unloadedThread, mode: "shared", unloadsSoon: true },
  "pod-thread-unloaded-own-process": { run: unloadedThread, unloadsSoon: true },
  "pod-thread-deleted": { run: deletedThread },
  "pod-thread-archived": { run: archivedThread },
  "pod-thread-unreadable": { run: unreadableThread },
};

export async function podRun(scenarios: CodexScenarios, name: string, dir: string): Promise<void> {
  const chosen = runs[name];
  if (chosen === undefined) throw new Refusal(`No pod session schedule is named ${name}`);
  const { run, mode = "no-daemon", unloadsSoon = false } = chosen;
  await run(await podSession(scenarios, dir, mode, unloadsSoon));
}
