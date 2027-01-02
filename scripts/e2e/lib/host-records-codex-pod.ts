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

export interface Mail {
  readonly words: string;
  readonly delivery: Json;
  readonly rows: 0 | 1;
  readonly question?: { readonly id: string; readonly asked: string; readonly posted: number };
}

interface Running {
  readonly scenarios: CodexScenarios;
  readonly host: CodexHost;
}

interface PodSession extends Running {
  readonly role: Role;
  readonly topic: string;
}

export const SOON_SECS = 5;
export const AFTER_THE_RUN_SECS = 3_600;

export function unloadThreadsAfter({ codexHome }: CodexHost, seconds: number): void {
  const config = join(codexHome, "config.toml");
  writeFileSync(config, `thread_unload_delay_secs = ${seconds}\n${readFileSync(config, "utf8")}`);
}

interface PodOptions {
  readonly mode?: CodexMode;
  readonly unloadSecs?: number;
}

async function podSession(
  scenarios: CodexScenarios,
  dir: string,
  { mode, unloadSecs }: PodOptions
): Promise<PodSession> {
  const host = scenarios.host(dir, mode, undefined, undefined, Bun.randomUUIDv7());
  if (unloadSecs !== undefined) unloadThreadsAfter(host, unloadSecs);
  await host.start();
  const topic = `notifications.team.host-records-pod-${randomUUID()}`;
  await host.follow(topic);
  const role = await claimedRole(host, scenarios.relay, scenarios.rig.listener);
  return { scenarios, host, role, topic };
}

export const QUEUE_LOOK_MS = 10_000;

export function threadsThatShow(host: CodexHost, words: string): string[] {
  return shownRows(host.allRollouts(), words).map(({ rollout }) => rollout.thread);
}

function rowsInEveryThread(host: CodexHost, words: string): number {
  return threadsThatShow(host, words).length;
}

async function someRow(host: CodexHost, words: string): Promise<void> {
  await until(
    `the session to show ${words}`,
    () => (rowsInEveryThread(host, words) > 0 ? true : undefined),
    180_000
  );
}

export async function shownOnce(
  { scenarios, host }: Running,
  words: string,
  thread = host.thread
): Promise<Mail> {
  await someRow(host, words);
  const delivery = await scenarios.relay.settled(host.id, words);
  await scenarios.committed(host, delivery);
  await host.idle();
  assert.deepEqual(
    threadsThatShow(host, words),
    [thread],
    `The thread that has the message did not show it once: ${words}`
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

export async function bringAgain(
  { scenarios, host }: Running,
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

function codexRows(host: CodexHost, name: "logs" | "queue", sql: string, value: string): Json[] {
  const file = readdirSync(host.codexHome).find((each) =>
    new RegExp(`^${name}_\\d+\\.sqlite$`).test(each)
  );
  assert(file, `Codex keeps no database of its ${name}`);
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    return database.query<Json, [string]>(sql).all(value);
  } finally {
    database.close();
  }
}

export function isUnloaded(host: CodexHost, thread: string): boolean {
  const line = `thread ${thread} has no subscribers and is idle; shutting down`;
  return (
    codexRows(host, "logs", "SELECT id FROM logs WHERE feedback_log_body = ?", line).length > 0
  );
}

export function isQueued(host: CodexHost, thread: string, words: string): boolean {
  return codexRows(
    host,
    "queue",
    "SELECT payload_json FROM queued_items WHERE thread_id = ?",
    thread
  ).some(({ payload_json }) => payload_json.includes(words));
}

async function mailUntilTheUnload(
  { scenarios: { relay }, host }: Running,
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
  assert(sent.length > 0, "Codex unloaded the older thread before the new one had mail");
  return sent;
}

async function unloadedThread(session: PodSession): Promise<void> {
  await replacedThread(session, (older) => mailUntilTheUnload(session, older));
}

async function newThreadBehindAQueue(
  { host }: Running,
  send: () => Promise<readonly string[]>
): Promise<readonly string[]> {
  let sent: readonly string[] = [];
  await host.newSession(false, async () => {
    sent = await send();
    for (const words of sent) await host.queues.ended(await host.queues.next(words));
  });
  return sent;
}

async function takenAfterThePrompt(host: CodexHost, sent: readonly string[]): Promise<void> {
  for (const words of sent) await someRow(host, words);
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  const [prompt] = host.shown("");
  assert(prompt, "The new thread shows no first prompt");
  for (const words of sent) {
    const [first] = shownRows(host.allRollouts(), words);
    assert(
      first && first.row.timestamp > prompt.row.timestamp,
      `The older thread took a message before the new thread's first prompt: ${words}`
    );
  }
}

async function queuedInTheOlderThread(session: PodSession): Promise<void> {
  const { scenarios, host } = session;
  const older = host.thread;
  const mail: Mail[] = [];
  const words = marker("in-the-older-threads-queue");
  await newThreadBehindAQueue(session, async () => {
    for (const early of await sentToEach(session, "before-the-first-prompt"))
      mail.push(await shownOnce(session, early));
    await scenarios.relay.publish(host.id, words);
    return [words];
  });
  await takenAfterThePrompt(host, [words]);
  mail.push(await shownOnce(session, words, older));
  await bringAgain(session, mail, "after the older thread took its own queue");
  await goesOn(session, "after-the-queued-message");
}

async function interruptATurn({ scenarios, host }: Running): Promise<void> {
  await scenarios.handled(host, marker("before-the-interrupt"));
  await scenarios.busyWithTool(host, 60);
  await host.interrupt();
}

async function waitsForThePrompt(running: Running): Promise<void> {
  const { scenarios, host } = running;
  await interruptATurn(running);
  const card = marker("after-the-interrupt-card");
  const person = marker("after-the-interrupt-person");
  await scenarios.send(host, card);
  await scenarios.send(host, person, "person");
  await Bun.sleep(6 * QUEUE_LOOK_MS);
  assert.deepEqual(
    [card, person].flatMap((words) => threadsThatShow(host, words)),
    [],
    "A message showed in an interrupted thread before the person's next prompt"
  );
  await host.prompt(marker("the-next-prompt"));
  const mail: Mail[] = [];
  for (const words of [card, person]) mail.push(await shownOnce(running, words));
  await bringAgain(running, mail, "after the prompt that followed the interrupt");
}

async function waitingInTheQueue({ scenarios, host }: Running): Promise<string> {
  const words = marker("in-the-interrupted-threads-queue");
  await scenarios.relay.publish(host.id, words);
  return words;
}

async function interruptedThread(session: PodSession): Promise<void> {
  const older = session.host.thread;
  await interruptATurn(session);
  const sent = await newThreadBehindAQueue(session, async () => [
    await waitingInTheQueue(session),
    ...(await sentToEach(session, "after-the-interrupt")),
  ]);
  await takenAfterThePrompt(session.host, sent);
  assert(
    !isUnloaded(session.host, older),
    "Codex unloaded the interrupted thread, so the unload can have freed its queue"
  );
  const mail: Mail[] = [];
  for (const words of sent) mail.push(await shownOnce(session, words));
  await bringAgain(session, mail, "after the older thread was interrupted");
  await goesOn(session, "after-the-interrupted-thread");
}

const RESUME_PROMPT = "HOST-RECORDS-CODEX-RESUME-";
const COPY_IS_ASKED_ABOUT_MS = 5_000;

async function resumedBeforeItsQueueRuns(
  { scenarios: { relay, model }, host }: Running,
  words: string
): Promise<void> {
  const since = relay.deliveries.length;
  const askedAbout = async (): Promise<void> => {
    await relay.delivery(host.id, words, since);
    await Bun.sleep(COPY_IS_ASKED_ABOUT_MS);
    assert(
      isQueued(host, host.thread, words),
      "Codex took the message from its queue before the plugin had time to ask about the copy"
    );
    model.release(RESUME_PROMPT);
  };
  model.hold(RESUME_PROMPT);
  try {
    await Promise.all([host.resume(), askedAbout()]);
  } finally {
    model.release(RESUME_PROMPT);
  }
}

async function staysUntilTheResume(
  { scenarios, host }: Running,
  older: string,
  words: string,
  resume: () => Promise<void> = () => host.resume()
): Promise<void> {
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  assert.deepEqual(
    threadsThatShow(host, words),
    [],
    `A message of the older session showed before a person resumed it: ${words}`
  );
  await host.kill();
  host.thread = older;
  await resume();
  const mail = await shownOnce({ scenarios, host }, words);
  await bringAgain({ scenarios, host }, [mail], "after a person resumed the older session");
}

async function interruptedOutsideAPod(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir);
  await host.start();
  const running = { scenarios, host };
  const older = host.thread;
  await interruptATurn(running);
  const [words] = await newThreadBehindAQueue(running, async () => [
    await waitingInTheQueue(running),
  ]);
  const own = marker("to-the-new-session");
  await scenarios.relay.publish(host.id, own);
  await bringAgain(running, [await shownOnce(running, own)], "in the new session");
  await staysUntilTheResume(running, older, words!, () =>
    resumedBeforeItsQueueRuns(running, words!)
  );
}

const runsAQueuedMessageAtOnce = ({ mode }: CodexHost): boolean => mode === "shared";

async function unloadedWithAQueue(session: PodSession): Promise<void> {
  const { scenarios, host } = session;
  const older = host.thread;
  if (runsAQueuedMessageAtOnce(host)) await interruptATurn(session);
  else await scenarios.handled(host, marker("before-the-unload"));
  const sent = await newThreadBehindAQueue(session, () =>
    sentToEach(session, "in-the-unloaded-threads-queue")
  );
  assert.deepEqual(
    sent.filter((words) => !isQueued(host, older, words)),
    [],
    "The older thread did not leave its messages in its queue"
  );
  const before = await mailUntilTheUnload(session, older);
  const after = await sentToEach(session, "after-the-unload");
  const mail: Mail[] = [];
  for (const words of [...sent, ...before, ...after]) mail.push(await shownOnce(session, words));
  assert.deepEqual(
    sent.filter((words) => isQueued(host, older, words)),
    [],
    "The unloaded thread still has a message in its queue that the new thread showed"
  );
  await bringAgain(session, mail, "after Codex unloaded the thread that had it in its queue");
  await goesOn(session, "after-the-unloaded-queue");
}

async function unloadedWithAQueueOutsideAPod(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const host = scenarios.host(dir);
  unloadThreadsAfter(host, SOON_SECS);
  await host.start();
  const older = host.thread;
  await scenarios.handled(host, marker("before-the-unload"));
  const words = marker("in-the-unloaded-threads-queue");
  await newThreadBehindAQueue({ scenarios, host }, async () => {
    await scenarios.relay.publish(host.id, words);
    return [words];
  });
  const running = { scenarios, host };
  const own = [...(await mailUntilTheUnload(running, older)), marker("after-the-unload")];
  await scenarios.relay.publish(host.id, own.at(-1)!);
  const mail: Mail[] = [];
  for (const each of own) mail.push(await shownOnce(running, each));
  await bringAgain(running, mail, "in the new session after the unload");
  await staysUntilTheResume(running, older, words);
}

async function unloadedOutsideAPod(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir);
  const session = { scenarios, host };
  unloadThreadsAfter(host, SOON_SECS);
  await host.start();
  const older = host.thread;
  await scenarios.handled(host, marker("in-the-older-session"));
  await host.newSession(false);
  const mail: Mail[] = [];
  for (const words of await mailUntilTheUnload(session, older))
    mail.push(await shownOnce(session, words));
  await bringAgain(session, mail, "after Codex unloaded the older thread");
}

async function unloadedInTheSharedServer(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = scenarios.host(dir, "shared");
  const running = { scenarios, host };
  unloadThreadsAfter(host, SOON_SECS);
  await host.start();
  const older = host.thread;
  await interruptATurn(running);
  const waiting = marker("in-the-older-sessions-queue");
  await scenarios.relay.publish(host.id, waiting);
  await host.queues.ended(await host.queues.next(waiting));
  assert(isQueued(host, older, waiting), "The older thread did not leave its message in the queue");
  await host.newSession(false);
  const mail: Mail[] = [];
  for (const words of await mailUntilTheUnload(running, older))
    mail.push(await shownOnce(running, words));
  const after = marker("after-the-unload");
  await scenarios.relay.publish(host.id, after);
  mail.push(await shownOnce(running, after));
  await bringAgain(running, mail, "after the shared server unloaded the older session's thread");
  await staysUntilTheResume(running, older, waiting);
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

type Run = (scenarios: CodexScenarios, dir: string) => Promise<void>;

function inPod(run: (session: PodSession) => Promise<void>, options: PodOptions = {}): Run {
  return async (scenarios, dir) => run(await podSession(scenarios, dir, options));
}

const runs: Readonly<Record<string, Run>> = {
  "new-thread-unloaded": unloadedOutsideAPod,
  "new-thread-interrupted": interruptedOutsideAPod,
  "new-thread-unloaded-queued": unloadedWithAQueueOutsideAPod,
  "new-thread-unloaded-shared": unloadedInTheSharedServer,
  "turn-interrupted": async (scenarios, dir) => {
    const host = scenarios.host(dir);
    await host.start();
    await waitsForThePrompt({ scenarios, host });
  },
  "pod-restart-and-kills": inPod(kills),
  "pod-new-thread": inPod((session) => replacedThread(session)),
  "pod-new-thread-interrupted": inPod(interruptedThread, { unloadSecs: AFTER_THE_RUN_SECS }),
  "pod-new-thread-queued": inPod(queuedInTheOlderThread),
  "pod-thread-unloaded": inPod(unloadedThread, { mode: "shared", unloadSecs: SOON_SECS }),
  "pod-thread-unloaded-own-process": inPod(unloadedThread, { unloadSecs: SOON_SECS }),
  "pod-thread-unloaded-queued": inPod(unloadedWithAQueue, { unloadSecs: SOON_SECS }),
  "pod-thread-unloaded-queued-shared": inPod(unloadedWithAQueue, {
    mode: "shared",
    unloadSecs: SOON_SECS,
  }),
  "pod-thread-deleted": inPod(deletedThread),
  "pod-thread-archived": inPod(archivedThread),
  "pod-turn-interrupted": inPod(async (session) => {
    await waitsForThePrompt(session);
    await goesOn(session, "after-the-interrupted-turn");
  }),
  "pod-thread-unreadable": inPod(unreadableThread),
};

export async function podRun(scenarios: CodexScenarios, name: string, dir: string): Promise<void> {
  const run = runs[name];
  if (run === undefined) throw new Refusal(`No run over several threads is named ${name}`);
  await run(scenarios, dir);
}
