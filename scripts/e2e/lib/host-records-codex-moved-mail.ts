import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { basename, join } from "node:path";
import { asSetup, isAnsweredRow, premise, reached } from "./host-records-codex-code-mode";
import { type CodexHost, marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  isQueued,
  QUEUE_LOOK_MS,
  shownOnce,
  threadsThatShow,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import { inspect, type ProcessInfo } from "./host-records-codex-process";
import { engineOf, find, stopped } from "./host-records-codex-role-new";
import { type ShownRow, shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent } from "./host-records-codex-scenarios";
import { claimedRole, type Role } from "./host-records-role";
import { DeadlineError, type Json, present, record, until } from "./host-records-runtime";

const FIRST_PROMPT = "HOST-RECORDS-CODEX-START-";
/** The plugin says `received` when it takes a frame, and leaves no mark when the frame then stands behind the stopped queue run. */
const BEHIND_THE_RUN_MS = 2_000;
const RECEIVED_MS = 5_000;
/** The plugin ends the stopped run 30 seconds after its start, and only then runs the next one. */
const NEXT_RUN_MS = 60_000;
/** A resumed session looks for 30 seconds and more after a queue run that a kill cut off, before it gives the message again. */
const ARRIVAL_MS = 180_000;
/** How long a row waits for the listener's own copies before it goes on without them. */
const COPIES_MS = 60_000;
const SETTLE_MS = 180_000;
const TOOL_SECS = 60;
/** `exec_command` gives a longer command back after 10 seconds, and the plugin's hook then takes what waits. */
const TOOL_OPEN_MS = 7_000;

const KINDS = ["session", "topic", "person"] as const;
type Kind = (typeof KINDS)[number];
type Name = Kind | "stopped-run";
type Shape = "card" | "person" | "hook" | "other";

const OWN_SHAPE: Readonly<Record<Kind, Shape>> = {
  session: "card",
  topic: "card",
  person: "person",
};

/** `id` is the event id of the frame; `messageId` is Dispatch's id of a person's message. */
type Moved = Sent & { readonly name: Name; readonly messageId?: string };

interface Line {
  readonly thread: string;
  readonly path: string;
  readonly start: number;
  readonly at: string;
  readonly shape: Shape;
  readonly occurrences: number;
}

type Seen = Omit<ReturnType<typeof find>, "name"> & {
  readonly name: Name;
  readonly lines: readonly Line[];
  /** The words over every line of both threads. A person's card is one copy, however often its layout holds the words. */
  readonly copies: number;
};

interface Run {
  readonly scenarios: CodexScenarios;
  readonly host: CodexHost;
  readonly role: Role;
  readonly older: string;
  readonly engine: ProcessInfo;
  readonly messages: Moved[];
  /** What the older session had handled before `/new`. No thread shows it again. */
  readonly handledBefore: readonly Moved[];
  readonly threads: string[];
  readonly send: (label: string, name: Kind) => Promise<Moved>;
  readonly note: (step: string, value: Json) => void;
  readonly look: (step: string) => readonly Seen[];
}

interface NewThread {
  readonly newer: string;
  readonly prompt: ShownRow;
}

const names = (each: readonly { readonly name: Name }[]): string =>
  each.map(({ name }) => name).join(", ");

const counts = (seen: readonly Seen[]): string =>
  seen
    .map(({ name, copies, lines }) => `${name} ${copies} times in ${lines.length} lines`)
    .join(", ");

const copiesOf = (name: Name, lines: readonly Line[]): number =>
  lines.reduce(
    (total, { shape, occurrences }) =>
      total + (name === "person" && shape === "card" ? 1 : occurrences),
    0
  );

/** What one session showed hides nothing in another one, so each thread is counted by itself. */
const repeatedInOneThread = (threads: readonly string[], seen: readonly Seen[]): readonly Seen[] =>
  seen.filter(({ name, lines }) =>
    threads.some((thread) => copiesOf(name, lines.filter((line) => line.thread === thread)) > 1)
  );

const isIn = (thread: string, { lines }: Seen): boolean =>
  lines.some((line) => line.thread === thread);

/** A person's message that the session could not take from Dispatch comes as a card, which holds the words too. */
function shapeOf({ route, text }: ShownRow, words: string): Shape {
  if (route === "hook") return "hook";
  if (text === words) return "person";
  return text.startsWith("envoy:\n") ? "card" : "other";
}

function see(
  scenarios: CodexScenarios,
  host: CodexHost,
  threads: readonly string[],
  message: Moved
): Seen {
  const { name, words } = message;
  const lines = shownRows(host.allRollouts(), words).map((shown) => ({
    thread: shown.rollout.thread,
    path: basename(shown.rollout.path),
    start: shown.start,
    at: String(shown.row.timestamp),
    shape: shapeOf(shown, words),
    occurrences: shown.text.split(words).length - 1,
  }));
  return {
    ...find(scenarios, host, threads, { ...message, name: "direct" }),
    name,
    lines,
    copies: copiesOf(name, lines),
  };
}

/** Waits for a state that the caller judges next, so that a wait in vain ends in the caller's words. */
async function waitFor(what: string, holds: () => boolean, ms: number): Promise<void> {
  try {
    await until(what, () => (holds() ? true : undefined), ms);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

/** Long enough for a late second copy: Codex looks into a free thread's queue every 10 seconds. */
async function quiet(host: CodexHost): Promise<void> {
  await host.idle();
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  await host.idle();
}

async function requireRoleRecord(host: CodexHost, session: string, role: Role): Promise<void> {
  const file = join(host.stateDir, "roles", `${encodeURIComponent(session)}.json`);
  await reached(
    `the plugin to save the role for ${session}`,
    () => (present(file).includes(role.name) ? true : undefined),
    10_000
  );
}

/** What Dispatch holds of the person's message that the row judges. */
async function atDispatch({ scenarios, messages }: Run): Promise<Json[]> {
  const id = messages.find(({ messageId }) => messageId !== undefined)?.messageId;
  premise(id, "The row sent no person's message");
  const { message } = await scenarios.relay.messageThread(id);
  return (message.deliveries as Json[]).map(
    ({ attempt, session_id, state, error, accepted_at, accepted_as }) => ({
      attempt,
      session_id,
      state,
      error,
      accepted_at,
      accepted_as,
    })
  );
}

/** A Codex outside a pod whose session follows a topic, holds a role and has shown one message of each kind in its own shape. */
async function openWithARole(scenarios: CodexScenarios, dir: string): Promise<Run> {
  const { relay, rig } = scenarios;
  const host = scenarios.host(dir);
  premise(
    host.layout === undefined && host.podSession === undefined && host.mode === "no-daemon",
    "The run needs a Codex of its own outside a pod, with an ordinary home"
  );
  unloadThreadsAfter(host, AFTER_THE_RUN_SECS);
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "moved-mail.jsonl"), { at: Date.now(), step, ...value });
  const topic = `notifications.team.host-records-moved-mail-${randomUUID()}`;

  await asSetup(host.start());
  const older = host.thread;
  const { engine, plugins } = engineOf(host);
  await asSetup(host.follow(topic));
  const role = await asSetup(claimedRole(host, relay, rig.listener));
  await requireRoleRecord(host, older, role);
  note("older-session", { older, topic, role: role.name, engine, plugins });

  const messages: Moved[] = [];
  const threads = [older];
  const send = async (label: string, name: Kind): Promise<Moved> => {
    const sent = await scenarios.send(
      host,
      marker(`${label}-${name}`),
      name === "person" ? "person" : "card",
      {},
      "",
      name === "topic" ? topic : undefined
    );
    return {
      ...sent,
      name,
      id: JSON.parse(sent.delivery.data).event_id,
      ...(name === "person" ? { messageId: sent.id } : {}),
    };
  };
  const look = (step: string): readonly Seen[] => {
    const seen = messages.map((message) => see(scenarios, host, threads, message));
    note(step, { threads, seen });
    return seen;
  };

  const handledBefore: Moved[] = [];
  for (const kind of KINDS) {
    const message = await asSetup(send("handled-before", kind));
    handledBefore.push(message);
    await asSetup(shownOnce({ scenarios, host }, message.words));
    const before = see(scenarios, host, threads, message);
    note("handled-before", { seen: before });
    premise(
      before.copies === 1 && before.lines[0]?.shape === OWN_SHAPE[kind],
      `The older session did not show an ordinary ${kind} message once in its own shape`
    );
  }
  return { scenarios, host, role, older, engine, messages, handledBefore, threads, send, note, look };
}

function requireHandledOnce({ scenarios, host, threads, handledBefore, note }: Run): void {
  const seen = handledBefore.map((message) => see(scenarios, host, threads, message));
  note("handled-before-at-the-end", { seen });
  const again = seen.filter(({ copies }) => copies !== 1);
  assert(
    again.length === 0,
    `A message that the older session had handled before /new showed again: ${counts(again)}`
  );
}

/** A person goes back to the older thread. What then shows in both threads is noted; twice in one thread fails. */
async function backToTheOlderThread(
  run: Run,
  newer: string,
  arrived: () => Promise<void>,
  judge: (seen: readonly Seen[]) => void
): Promise<void> {
  const { scenarios, host, older, messages, note, look } = run;
  await host.kill();
  host.thread = older;
  const since = scenarios.relay.deliveries.length;
  await host.resume();
  await arrived();
  const left = await settle(run, older, since, messages.map(({ name }) => name));
  await quiet(host);
  const seen = look("after-the-older-thread-came-back");
  await host.capture("older-thread-resumed");
  note("shown-in-both-threads", {
    names: names(seen.filter((each) => isIn(newer, each) && isIn(older, each))),
  });
  judge(seen);
  const twice = repeatedInOneThread([newer, older], seen);
  assert(
    twice.length === 0,
    `One thread showed a message more than once after a person resumed the older thread: ${counts(twice)}`
  );
  assert(
    left.length === 0,
    `The resumed older session did not settle its copy of: ${left.join(", ")}`
  );
  requireHandledOnce(run);
}

/** Types `/new` and, after `meanwhile`, the first prompt, and waits until the plugin serves the new session with its role. */
async function newThread(run: Run, meanwhile: () => Promise<void>): Promise<NewThread> {
  const { host, role, engine, threads, note } = run;
  const newer = await asSetup(host.newSession(false, meanwhile));
  threads.push(newer);
  const [prompt] = host.shown(FIRST_PROMPT);
  premise(prompt, "The new thread shows no first prompt");
  await asSetup(host.awaitRegistered());
  try {
    await role.heldBy(newer);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
    note("role-did-not-move", { newer, error: String(error) });
    assert.fail("The role did not move to the new session after /new");
  }
  await requireRoleRecord(host, newer, role);
  const after = engineOf(host);
  premise(
    after.engine.pid === engine.pid && after.engine.started === engine.started,
    "Another Codex process serves the new thread"
  );
  note("new-session", {
    newer,
    ...after,
    prompt: { path: basename(prompt.rollout.path), start: prompt.start, at: prompt.row.timestamp },
  });
  return { newer, prompt };
}

/**
 * Brings the session to the first prompt after `/new` while a real `codex queue` run of the older thread stands still.
 * The plugin starts one such run at a time, so a message that comes after that one is with the plugin alone. The run is
 * refused unless that still holds once the plugin serves the new session. The plugin itself ends the stopped run, 30
 * seconds after its start; nothing here continues or ends it.
 */
async function newThreadBehindAStoppedRun(
  run: Run
): Promise<NewThread & { readonly plugin: number }> {
  const { scenarios, host, older, messages, send, note, look } = run;
  const { relay } = scenarios;
  host.queues.freezeNext = 1;
  const first = await asSetup(send("stopped-run", "session"));
  const queueRun = await asSetup(host.queues.next(first.words));
  premise(queueRun.frozen, "The driver did not stop the first queue run");
  const plugin = (
    await reached("the queue run to stand still", () => stopped(queueRun), RECEIVED_MS)
  ).parent;
  premise(
    host.pluginProcesses().some(({ pid }) => pid === plugin),
    "The stopped queue run is not the plugin's own"
  );
  messages.push({ ...first, name: "stopped-run" });

  const requireCut = (step: string): void => {
    const [atTheRun, ...later] = look(step);
    const now = inspect(queueRun.pid);
    note(`${step}-queue-run`, { run: queueRun, now: now ?? null });
    premise(
      stopped(queueRun)?.parent === plugin,
      `The stopped queue run ended too early to judge the messages behind it: ${step}`
    );
    premise(
      atTheRun?.attempts.length === 1 &&
        atTheRun.attempts[0]?.thread === older &&
        atTheRun.inQueue.length === 0 &&
        atTheRun.lines.length === 0,
      `The stopped queue run had already given Codex its message: ${step}`
    );
    const early = later.filter(
      ({ waiting, queued, attempts, runs, inQueue, lines, frames }) =>
        [waiting, queued, attempts, runs, inQueue, lines].some(({ length }) => length > 0) ||
        frames.some(({ answers }) => answers.includes("done"))
    );
    premise(early.length === 0, `Not with the plugin alone: ${names(early)}, ${step}`);
  };

  const { newer, prompt } = await newThread(run, async () => {
    for (const kind of KINDS) messages.push(await send("not-with-codex", kind));
    for (const { name, delivery } of messages)
      await reached(
        `the plugin to take the ${name} message`,
        () => (relay.answers(delivery).some(({ data }) => data === "received") ? true : undefined),
        RECEIVED_MS
      );
    await Bun.sleep(BEHIND_THE_RUN_MS);
    for (const { name, delivery } of messages)
      premise(
        !relay.answers(delivery).some(({ data }) => data === "done" || data === "nak"),
        `The older session answered the ${name} message before the new thread's first prompt`
      );
    requireCut("before-the-first-prompt");
    note("dispatch-before-the-first-prompt", { attempts: await atDispatch(run) });
  });
  requireCut("once-the-new-session-is-served");
  return { newer, prompt, plugin };
}

/**
 * Waits for the relay's copies of the `awaited` messages to `session`, then until the last copy of each message is
 * answered and none of them stands in Codex's queue for that thread. Gives the names of those that never got there.
 */
async function settle(
  { scenarios: { relay }, host, messages, note }: Run,
  session: string,
  since: number,
  awaited: readonly Name[]
): Promise<readonly Name[]> {
  const copies = (): { name: Name; answers: string[] }[] =>
    messages.flatMap(({ name, words }) => {
      const last = relay.deliveries
        .slice(since)
        .findLast((frame) => frame.session === session && frame.data.includes(words));
      return last ? [{ name, answers: relay.answers(last).map(({ data }) => String(data)) }] : [];
    });
  const open = (): Name[] => [
    ...copies().flatMap(({ name, answers }) => (answers.includes("done") ? [] : [name])),
    ...messages.flatMap(({ name, words }) => (isQueued(host, session, words) ? [name] : [])),
  ];
  await waitFor(
    `the listener's copies to ${session}`,
    () => awaited.every((name) => copies().some((copy) => copy.name === name)),
    COPIES_MS
  );
  await waitFor(`${session} to settle every copy`, () => open().length === 0, SETTLE_MS);
  const left = [...new Set(open())];
  note("copies", { session, awaited, copies: copies(), left });
  return left;
}

/** With a role: a person's message that Codex did not have at `/new` shows once, in the new thread. */
export async function codexNewThreadRolePerson(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const run = await openWithARole(scenarios, dir);
  const { newer, prompt } = await newThreadBehindAStoppedRun(run);
  const { host, role, older, messages, note, look } = run;
  const { relay } = scenarios;
  await host.capture("at-the-cut");

  const fresh = await role.send("to-the-new-holder");
  await shownOnce(run, fresh);
  await waitFor(
    "the new session to show every message of the older one",
    () => messages.every(({ words }) => threadsThatShow(host, words).includes(newer)),
    ARRIVAL_MS
  );
  const arrived = look("arrival");
  const missing = arrived.filter((each) => !isIn(newer, each));
  assert(
    missing.length === 0,
    `A message that Codex did not have at /new did not reach the new session that holds the role: ${names(missing)}`
  );
  const stayed = arrived.filter((each) => isIn(older, each));
  assert(
    stayed.length === 0,
    `The older thread also showed a message after /new: ${names(stayed)}`
  );
  const early = arrived.filter(({ lines }) =>
    lines.some(({ path, start }) => path !== basename(prompt.rollout.path) || start <= prompt.start)
  );
  assert(early.length === 0, `Not after the new thread's first prompt: ${names(early)}`);
  const followed = arrived.filter(
    ({ name, frames }) => name === "topic" && frames.some(({ session }) => session === newer)
  );
  assert(followed.length === 0, "The new session got the topic of the session before it");

  const left = await settle(run, newer, 0, ["stopped-run", "session", "person"]);
  await quiet(host);
  const settled = look("after-every-copy");
  const attempts = await atDispatch(run);
  note("dispatch-after-every-copy", { attempts });
  await host.capture("after-every-copy");
  const repeated = settled.filter(({ copies }) => copies !== 1);
  assert(
    repeated.length === 0,
    `The new session showed a message more than once: ${counts(repeated)}`
  );
  assert(left.length === 0, `The new session did not settle its copy of: ${left.join(", ")}`);

  await host.kill();
  await host.resume();
  for (const { name, delivery } of messages) {
    try {
      await relay.replay(delivery, newer);
    } catch (error) {
      note("later-copy-not-settled", { name, error: String(error) });
      assert.fail(
        `The resumed session did not settle a later copy of the ${name} message: ${error}`
      );
    }
  }
  await quiet(host);
  const again = look("after-the-restart-and-the-later-copies");
  note("fresh-role-mail", { in: threadsThatShow(host, fresh) });
  await host.capture("after-the-later-copies");
  const shownAgain = again.filter(({ copies }) => copies !== 1);
  assert(
    shownAgain.length === 0,
    `A message that the new session had handled showed again after a restart: ${counts(shownAgain)}`
  );
  assert.deepEqual(
    threadsThatShow(host, fresh),
    [newer],
    "The new session did not keep the fresh role mail as one line"
  );
  await role.heldBy(newer);

  const [attempt] = attempts;
  assert(
    attempts.length === 1 &&
      (attempt?.state === "sent" || attempt?.state === "queued") &&
      attempt?.error == null &&
      attempt?.accepted_at != null,
    `Dispatch does not hold the person's message as delivered: ${JSON.stringify(attempts)}`
  );
  const shape = again.find(({ name }) => name === "person")?.lines[0]?.shape;
  note("shape-of-the-persons-message", { shape, isOwnTurn: shape === OWN_SHAPE.person });
  await backToTheOlderThread(
    run,
    newer,
    async () => {},
    () => {}
  );
}

/**
 * With a role: Codex is killed while the first queue run for the new thread stands still, so no message is in a
 * conversation. The listener copies the older session's unread direct mail, a person's included, to the session that
 * took the role, so the new thread shows that mail once after its resume. It copies no topic mail, and the new session
 * does not follow the topic, so the topic message can come back only in the older thread, once a person resumes it.
 */
export async function codexNewThreadRoleMovedKill(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const run = await openWithARole(scenarios, dir);
  const { newer, plugin } = await newThreadBehindAStoppedRun(run);
  const { host, older, messages, note, look } = run;
  const { relay } = scenarios;

  const floor = host.queues.runs.length;
  host.queues.freezeNext = 1;
  const moving = await reached(
    "the first queue run for the new thread",
    () => host.queues.runs.slice(floor)[0],
    NEXT_RUN_MS
  );
  premise(moving.frozen, "The driver did not stop the first queue run for the new thread");
  const held = await reached(
    "the new thread's queue run to stand still",
    () => stopped(moving),
    RECEIVED_MS
  );
  const carried = messages.find(({ words }) => moving.message.includes(words));
  premise(
    carried && held.parent === plugin && held.argv.includes(newer),
    "The second stopped queue run does not carry a message of the older session to the new thread"
  );
  const trace = host
    .records()
    .find(
      ({ kind, payload }) =>
        kind === "queued-input" &&
        payload.thread === newer &&
        payload.identity?.eventId === carried.id
    );
  const atTheCut = look("at-the-new-threads-queue-run");
  note("the-cut", { run: moving, now: held, carried: carried.name, trace: trace ?? null });
  premise(trace, "The new session's records hold no trace of the message in the stopped queue run");
  await host.capture("at-the-cut");
  const taken = atTheCut.filter(({ inQueue, lines }) => inQueue.length > 0 || lines.length > 0);
  premise(taken.length === 0, `Codex already had a message at the cut: ${names(taken)}`);
  premise(stopped(moving)?.parent === plugin, "The new thread's queue run ended before the kill");
  await host.kill();
  const written = messages.filter(({ words }) => threadsThatShow(host, words).length > 0);
  note("after-the-kill", { written: names(written) });
  premise(written.length === 0, `A message was in a conversation at the kill: ${names(written)}`);

  const direct = messages.filter(({ name }) => name !== "topic");
  const newerSince = relay.deliveries.length;
  await host.resume();
  await waitFor(
    "the resumed new thread to show the session's and the person's mail",
    () => direct.every(({ words }) => threadsThatShow(host, words).includes(newer)),
    ARRIVAL_MS
  );
  const newerLeft = await settle(run, newer, newerSince, direct.map(({ name }) => name));
  await quiet(host);
  const inTheNewThread = look("after-the-new-thread-came-back");
  await host.capture("new-thread-resumed");
  const mail = inTheNewThread.filter(({ name }) => name !== "topic");
  const missing = mail.filter((each) => !isIn(newer, each));
  assert(
    missing.length === 0,
    `A message that Codex did not have at the kill did not show in the resumed new thread: ${names(missing)}`
  );
  const repeated = inTheNewThread.filter(({ copies }) => copies > 1);
  assert(
    repeated.length === 0,
    `The resumed new thread showed a message more than once after the kill: ${counts(repeated)}`
  );
  assert(
    newerLeft.length === 0,
    `The resumed new session did not settle its copy of: ${newerLeft.join(", ")}`
  );

  const [topic] = messages.filter(({ name }) => name === "topic");
  premise(topic, "The row sent no topic message");
  await backToTheOlderThread(
    run,
    newer,
    () =>
      waitFor(
        "the topic message to show after a person resumed the older thread",
        () => threadsThatShow(host, topic.words).length > 0,
        ARRIVAL_MS
      ),
    (seen) => {
      const post = seen.find(({ name }) => name === "topic");
      assert(
        post && post.copies > 0,
        "The topic message was lost at the kill: neither thread shows it, also after a person resumed the older one"
      );
      note("the-topic-message-came-back", {
        inNewer: isIn(newer, post),
        inOlder: isIn(older, post),
      });
    }
  );
}

/**
 * With a role: two messages wait in the plugin's inbox behind a running tool. After Escape and `/new` each shows once:
 * in the new thread, or in the older one if Codex had it there. Codex runs nothing by itself in an interrupted thread,
 * so a message in its queue shows only after a person resumes that thread. The row resumes it and counts such a
 * message over both threads: `/new` on the relay leaves what Codex has with the older session.
 */
export async function codexNewThreadRoleWaiting(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const run = await openWithARole(scenarios, dir);
  const { host, role, older, messages, send, note, look } = run;

  const tool = await asSetup(scenarios.busyWithTool(host, TOOL_SECS));
  const toolSeenAt = Date.now();
  for (const kind of ["session", "topic"] as const)
    messages.push(await asSetup(send("waiting-at-escape", kind)));
  const isWaiting = ({ waiting, queued, runs, inQueue, lines }: Seen): boolean =>
    waiting.length === 1 &&
    waiting[0] === older &&
    [queued, runs, inQueue, lines].every(({ length }) => length === 0);
  await reached(
    "both messages to wait in the plugin's inbox",
    () => {
      const seen = messages.map((message) => see(scenarios, host, [older], message));
      return seen.every(isWaiting) ? true : undefined;
    },
    RECEIVED_MS
  );
  const atEscape = look("before-escape");
  const isToolOver = host
    .rollouts()
    .some(({ rows }) => rows.some(({ row }) => isAnsweredRow(row, tool)));
  const toolMs = Date.now() - toolSeenAt;
  note("the-tool-at-escape", { tool, isToolOver, toolMs });
  const elsewhere = atEscape.filter((each) => !isWaiting(each));
  premise(elsewhere.length === 0, `Not in the plugin's inbox before Escape: ${names(elsewhere)}`);
  premise(!isToolOver && toolMs < TOOL_OPEN_MS, "The tool call was over or too old before Escape");
  await asSetup(host.interrupt());

  const withCodex = new Set<Name>();
  const watch = (step: string): readonly Seen[] => {
    const seen = look(step);
    for (const each of seen)
      if (each.inQueue.includes(older) || isIn(older, each)) withCodex.add(each.name);
    note("with-codex-in-the-older-thread", { after: step, names: [...withCodex] });
    return seen;
  };
  watch("after-escape");
  const { newer } = await newThread(run, async () => {
    watch("before-the-first-prompt");
  });
  watch("once-the-new-session-is-served");
  await host.capture("new-session-served");

  await waitFor(
    "each message to show, or to stand in the older thread's own queue",
    () =>
      messages.every(
        ({ words }) => threadsThatShow(host, words).length > 0 || isQueued(host, older, words)
      ),
    ARRIVAL_MS
  );
  const newerLeft = await settle(run, newer, 0, ["session"]);
  await quiet(host);
  const afterNew = watch("after-the-new-session-is-quiet");
  await host.capture("new-session-quiet");
  const place = (seen: readonly Seen[]): Json[] =>
    seen.map(({ name, copies, lines }) => ({
      name,
      wasWithCodex: withCodex.has(name),
      copies,
      in: lines.map(({ thread }) => (thread === newer ? "new thread" : "older thread")),
    }));
  note("places-before-the-older-thread-is-resumed", { places: place(afterNew) });
  const missing = afterNew.filter(({ name, copies }) => copies === 0 && !withCodex.has(name));
  assert(
    missing.length === 0,
    `A message that waited in the plugin at Escape reached neither the new session nor Codex: ${names(missing)}`
  );
  const repeated = repeatedInOneThread([newer, older], afterNew);
  assert(
    repeated.length === 0,
    `One thread showed a message that waited at Escape more than once after /new: ${counts(repeated)}`
  );
  assert(
    newerLeft.length === 0,
    `The new session did not settle its copy of: ${newerLeft.join(", ")}`
  );
  await role.heldBy(newer);
  await shownOnce(run, await role.send("to-the-new-holder"));

  await backToTheOlderThread(
    run,
    newer,
    () =>
      waitFor(
        "every message to show after a person resumed the older thread",
        () => messages.every(({ words }) => threadsThatShow(host, words).length > 0),
        ARRIVAL_MS
      ),
    (seen) => {
      note("places-at-the-end", { places: place(seen) });
      const lost = seen.filter(({ copies }) => copies === 0);
      assert(
        lost.length === 0,
        `A message that waited at Escape was lost: neither thread shows it, also after a person resumed the older one: ${names(lost)}`
      );
      const inTwoSessions = seen.filter(({ name, copies }) => copies > 1 && withCodex.has(name));
      assert(
        inTwoSessions.length === 0,
        `A message that Codex had for the older thread at /new showed more than once over both threads: ${counts(inTwoSessions)}`
      );
    }
  );
}
