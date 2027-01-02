import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { type CodexHost, marker } from "./host-records-codex-host";
import {
  AFTER_THE_RUN_SECS,
  bringAgain,
  isQueued,
  type Mail,
  QUEUE_LOOK_MS,
  shownOnce,
  threadsThatShow,
  unloadThreadsAfter,
} from "./host-records-codex-pod";
import { inspect, type ProcessInfo, type QueueRun } from "./host-records-codex-process";
import { type ShownRow, shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent } from "./host-records-codex-scenarios";
import { claimedRole, type Role } from "./host-records-role";
import { DeadlineError, type Json, present, record, until } from "./host-records-runtime";

const RED = "A message that Codex did not have at /new did not reach the new session that holds the role";
const FIRST_PROMPT = "HOST-RECORDS-CODEX-START-";
const POD_NAMES: readonly string[] = ["AGENT_SESSION_OMP_ID", "CODEX_ENVOY_POD_REGISTRATION_PID"];
/** The plugin says `received` when it takes a frame, and leaves no mark when the frame then stands behind the stopped queue run. */
const BEHIND_THE_RUN_MS = 2_000;
const ARRIVAL_MS = 120_000;
/** How long the run looks for the listener's own copies of the older session's mail before it counts the lines. */
const COPIES_MS = 60_000;

type Kind = "direct" | "topic" | "role";
export type Message = Sent & { readonly name: Kind | "stopped-run" };

interface Found {
  readonly name: Message["name"];
  readonly words: string;
  readonly id: string;
  readonly waiting: readonly string[];
  readonly queued: readonly string[];
  readonly attempts: readonly { readonly thread: string; readonly at: number }[];
  readonly runs: readonly Pick<QueueRun, "pid" | "at" | "frozen">[];
  readonly inQueue: readonly string[];
  readonly rows: readonly {
    readonly thread: string;
    readonly path: string;
    readonly start: number;
    readonly route: ShownRow["route"];
    readonly at: string;
  }[];
  readonly frames: readonly {
    readonly session: string;
    readonly at: number;
    readonly subject: string;
    readonly answers: readonly string[];
  }[];
}

interface Cut {
  readonly scenarios: CodexScenarios;
  readonly host: CodexHost;
  readonly older: string;
  readonly newer: string;
  readonly role: Role | undefined;
  readonly prompt: ShownRow;
  readonly messages: readonly Message[];
  readonly look: (step: string) => readonly Found[];
}

const names = (found: readonly Pick<Message, "name">[]): string =>
  found.map(({ name }) => name).join(", ");

const roleFile = (host: CodexHost, session: string): string =>
  join(host.stateDir, "roles", `${encodeURIComponent(session)}.json`);

/** The run while it stands still as the same process; a run that Codex or the plugin ended is none. */
export function stopped({ pid, started }: QueueRun): ProcessInfo | undefined {
  const found = inspect(pid);
  return found?.started === started && found.state === "T" ? found : undefined;
}

/** The files of one kind that hold the message, in the inbox of every thread. */
function inboxFiles(
  host: CodexHost,
  kind: "waiting" | "queued" | "sent",
  { id, words }: Message
): { thread: string; text: string }[] {
  const inbox = join(host.stateDir, "codex-inbox");
  return readdirSync(inbox).flatMap((entry) => {
    const directory = join(inbox, entry, kind);
    if (!existsSync(directory)) return [];
    return readdirSync(directory)
      .filter((name) => name.endsWith(".json"))
      .map((name) => ({ thread: decodeURIComponent(entry), text: present(join(directory, name)) }))
      .filter(({ text }) => text.includes(id) || text.includes(words));
  });
}

export function find(
  { relay }: CodexScenarios,
  host: CodexHost,
  threads: readonly string[],
  message: Message
): Found {
  const { name, words, id } = message;
  const threadsOf = (kind: "waiting" | "queued") =>
    inboxFiles(host, kind, message).map(({ thread }) => thread);
  return {
    name,
    words,
    id,
    waiting: threadsOf("waiting"),
    queued: threadsOf("queued"),
    attempts: inboxFiles(host, "sent", message).flatMap(({ thread, text }) =>
      (JSON.parse(text).sent as Json[])
        .filter(({ eventId }) => eventId === id)
        .map(({ at }) => ({ thread, at }))
    ),
    runs: host.queues.of(words).map(({ pid, at, frozen }) => ({ pid, at, frozen })),
    inQueue: threads.filter((thread) => isQueued(host, thread, words)),
    rows: shownRows(host.allRollouts(), words).map(({ rollout, start, route, row }) => ({
      thread: rollout.thread,
      path: basename(rollout.path),
      start,
      route,
      at: row.timestamp,
    })),
    frames: relay.deliveries
      .filter(({ data }) => data.includes(words))
      .map((frame) => ({
        session: frame.session,
        at: frame.at,
        subject: [frame.headers["Envoy-Subject"]].flat()[0],
        answers: relay.answers(frame).map(({ data }) => data),
      })),
  };
}

/** The one Codex process of the host, with the plugins under it. Refuses a process that has a pod's session. */
export function engineOf(host: CodexHost): { engine: ProcessInfo; plugins: ProcessInfo[] } {
  const engine = inspect(host.engine());
  premise(engine, "The Codex process of the plugin ended");
  const plugins = host.pluginProcesses();
  premise(
    plugins.every(({ parent }) => parent === engine.pid),
    "The host's plugins belong to more than one Codex process"
  );
  for (const { pid } of [engine, ...plugins]) {
    const given = readFileSync(`/proc/${pid}/environ`, "utf8")
      .split("\0")
      .map((each) => each.slice(0, each.indexOf("=")))
      .filter((name) => POD_NAMES.includes(name));
    premise(given.length === 0, `Process ${pid} runs with a pod's ${given.join(" and ")}`);
  }
  return { engine, plugins };
}

/** Waits for a state that the caller judges next, so that a wait in vain ends in the caller's words. */
async function waitFor(what: string, holds: () => boolean, ms: number): Promise<void> {
  try {
    await until(what, () => (holds() ? true : undefined), ms);
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

/**
 * Brings a Codex outside a pod to the first prompt after `/new` while a real `codex queue` run of the older thread
 * stands still. The plugin starts one such run at a time, so what came after that one is with the plugin alone: it has
 * no file, no attempt, no run, no row in Codex's queue and no line. The run is refused unless all of that still holds
 * once the plugin serves the new session. The plugin itself ends the stopped run, 30 seconds after its start.
 */
async function newThreadAtAStoppedRun(
  scenarios: CodexScenarios,
  dir: string,
  isRoleHeld: boolean
): Promise<Cut> {
  const { relay, rig } = scenarios;
  const host = scenarios.host(dir);
  premise(
    host.layout === undefined && host.podSession === undefined && host.mode === "no-daemon",
    "The run needs a Codex of its own outside a pod, with an ordinary home"
  );
  unloadThreadsAfter(host, AFTER_THE_RUN_SECS);
  const running = { scenarios, host };
  const note = (step: string, value: Json): void =>
    record(join(host.dir, "role-new.jsonl"), { at: Date.now(), step, ...value });
  const topic = `notifications.team.host-records-role-new-${randomUUID()}`;

  await asSetup(host.start());
  const older = host.thread;
  const before = engineOf(host);
  await asSetup(host.follow(topic));
  const role = isRoleHeld ? await asSetup(claimedRole(host, relay, rig.listener)) : undefined;
  const claim = async (): Promise<Json | undefined> =>
    role && (await asSetup(relay.get(rig.listener, `/v1/roles/${role.name}`)));
  const requireRoleRecord = async (session: string): Promise<void> => {
    if (role)
      await reached(
        `the plugin to save the role for ${session}`,
        () => (present(roleFile(host, session)).includes(role.name) ? true : undefined),
        10_000
      );
    else premise(!existsSync(roleFile(host, session)), `Session ${session} has a role`);
  };
  await requireRoleRecord(older);
  note("older-session", { older, topic, ...before, role: role?.name, claim: await claim() });

  const kinds: readonly Kind[] = ["direct", "topic", ...(role ? (["role"] as const) : [])];
  const send = async (label: string, name: Kind): Promise<Message> => {
    if (name !== "role") {
      const words = marker(`${label}-${name}`);
      const by = name === "topic" ? topic : undefined;
      return { name, ...(await scenarios.send(host, words, "card", {}, "", by)) };
    }
    assert(role, "Only a session with a role gets role mail");
    const since = relay.deliveries.length;
    const words = await role.send(label);
    const delivery = await relay.delivery(host.id, words, since);
    return { name, words, delivery, id: JSON.parse(delivery.data).event_id };
  };
  const handled: Message[] = [];
  for (const kind of kinds) {
    const message = await asSetup(send("handled-before", kind));
    await asSetup(shownOnce(running, message.words));
    handled.push(message);
  }

  host.queues.freezeNext = 1;
  const first: Message = { ...(await asSetup(send("stopped-run", "direct"))), name: "stopped-run" };
  const run = await asSetup(host.queues.next(first.words));
  premise(run.frozen, "The driver did not stop the first queue run");
  const plugin = (await reached("the queue run to stand still", () => stopped(run), 5_000)).parent;
  premise(
    host.pluginProcesses().some(({ pid }) => pid === plugin),
    "The stopped queue run is not the plugin's own"
  );

  const messages: Message[] = [first];
  const threads = [older];
  const look = (step: string): readonly Found[] => {
    const found = messages.map((message) => find(scenarios, host, threads, message));
    note(step, {
      threads,
      run: { ...run, now: inspect(run.pid) },
      found,
      handled: handled.map(({ name, words }) => ({ name, in: threadsThatShow(host, words) })),
    });
    return found;
  };
  const requireCut = (step: string): void => {
    const [atTheRun, ...later] = look(step);
    premise(
      stopped(run)?.parent === plugin,
      `The stopped queue run ended too early to judge the messages behind it: ${step}`
    );
    premise(
      atTheRun?.attempts.length === 1 &&
        atTheRun.attempts[0]?.thread === older &&
        atTheRun.inQueue.length === 0 &&
        atTheRun.rows.length === 0,
      `The stopped queue run had already given Codex its message: ${step}`
    );
    const early = later.filter(
      ({ waiting, queued, attempts, runs, inQueue, rows, frames }) =>
        [waiting, queued, attempts, runs, inQueue, rows].some(({ length }) => length > 0) ||
        frames.some(({ answers }) => answers.includes("done"))
    );
    premise(early.length === 0, `Not with the plugin alone: ${names(early)}, ${step}`);
  };

  const newer = await asSetup(
    host.newSession(false, async () => {
      for (const kind of kinds) messages.push(await send("not-in-the-queue", kind));
      for (const { name, delivery } of messages)
        await reached(
          `the plugin to take the ${name} message`,
          () => (relay.answers(delivery).some(({ data }) => data === "received") ? true : undefined),
          5_000
        );
      await Bun.sleep(BEHIND_THE_RUN_MS);
      for (const { name, delivery } of messages)
        premise(
          !relay.answers(delivery).some(({ data }) => data === "done" || data === "nak"),
          `The older session answered the ${name} message before the new thread's first prompt`
        );
      requireCut("before-the-first-prompt");
    })
  );
  threads.push(newer);
  const [prompt] = host.shown(FIRST_PROMPT);
  premise(prompt, "The new thread shows no first prompt");
  await asSetup(host.awaitRegistered());
  if (role) await role.heldBy(newer);
  await requireRoleRecord(newer);
  const after = engineOf(host);
  premise(
    after.engine.pid === before.engine.pid && after.engine.started === before.engine.started,
    "Another Codex process serves the new thread"
  );
  note("new-session", {
    newer,
    ...after,
    prompt: { path: basename(prompt.rollout.path), start: prompt.start, at: prompt.row.timestamp },
    claim: await claim(),
  });
  requireCut("once-the-new-session-is-served");
  await host.capture("at-the-cut");
  return { ...running, older, newer, role, prompt, messages, look };
}

/** With a role: what Codex did not have at the first prompt after `/new` shows once, in the new thread. */
export async function codexNewThreadRoleHeld(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const cut = await newThreadAtAStoppedRun(scenarios, dir, true);
  const { host, older, newer, role, prompt, messages, look } = cut;
  assert(role, "The run claimed no role");
  const isIn = (thread: string, { rows }: Found): boolean =>
    rows.some((row) => row.thread === thread);

  const fresh = await shownOnce(cut, await role.send("to-the-new-holder"));
  await waitFor(
    "the new session to show every message of the older one",
    () => messages.every(({ words }) => threadsThatShow(host, words).includes(newer)),
    ARRIVAL_MS
  );
  const arrived = look("after-the-fresh-role-mail");
  const missing = arrived.filter((each) => !isIn(newer, each));
  assert(missing.length === 0, `${RED}: ${names(missing)}`);
  const stayed = arrived.filter((each) => isIn(older, each));
  assert(stayed.length === 0, `The older thread also showed a message after /new: ${names(stayed)}`);
  const early = arrived.filter(({ rows }) =>
    rows.some(({ path, start }) => path !== basename(prompt.rollout.path) || start <= prompt.start)
  );
  assert(early.length === 0, `Not after the new thread's first prompt: ${names(early)}`);
  const followed = arrived.filter(
    ({ name, frames }) => name === "topic" && frames.some(({ session }) => session === newer)
  );
  assert(followed.length === 0, "The new session got the topic of the session before it");

  const copies = (): (readonly string[])[] =>
    messages.flatMap(({ name, words }) => {
      const last = scenarios.relay.deliveries.findLast(
        ({ session, data }) => session === newer && data.includes(words)
      );
      if (last) return [scenarios.relay.answers(last).map(({ data }) => data)];
      return name === "topic" ? [] : [[]];
    });
  await waitFor(
    "the listener's copies of the older session's mail",
    () => copies().every(({ length }) => length > 0),
    COPIES_MS
  );
  await until(
    "the new session to settle every copy",
    () =>
      copies().every((answers) => answers.length === 0 || answers.includes("done")) &&
      !messages.some(({ words }) => isQueued(host, newer, words))
        ? true
        : undefined,
    180_000
  );
  await host.idle();
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  await host.idle();
  const settled = look("after-every-copy");
  await host.capture("role-held");
  const repeated = settled.filter(({ rows }) => rows.length !== 1);
  assert(
    repeated.length === 0,
    `The new session showed a message more than once: ${repeated.map(({ name, rows }) => `${name} ${rows.length} times`).join(", ")}`
  );
  assert.deepEqual(
    threadsThatShow(host, fresh.words),
    [newer],
    "The new session did not keep the fresh role mail as one line"
  );
  await role.heldBy(newer);
}

/** Without a role: the same messages stay with the older session, and show once there after a person resumes it. */
export async function codexNewThreadRoleAbsent(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const cut = await newThreadAtAStoppedRun(scenarios, dir, false);
  const { host, older, newer, messages, look } = cut;
  const own = marker("to-the-new-session");
  await scenarios.relay.publish(host.id, own);
  await shownOnce(cut, own);
  await Bun.sleep(2 * QUEUE_LOOK_MS);
  const left = look("after-the-new-sessions-own-mail");
  await host.capture("role-absent");
  const shown = left.filter(({ rows }) => rows.length > 0);
  assert(
    shown.length === 0,
    `Without a role, a message of the older session showed before a person resumed it: ${names(shown)}`
  );
  const given = left.filter(({ attempts }) => attempts.some(({ thread }) => thread === newer));
  assert(
    given.length === 0,
    `Without a role, the plugin gave the new thread a message of the older session: ${names(given)}`
  );

  await host.kill();
  host.thread = older;
  await host.resume();
  const mail: Mail[] = [];
  for (const { words } of messages) mail.push(await shownOnce(cut, words));
  await bringAgain(cut, mail, "after a person resumed the older session");
  look("after-the-resume");
  assert.deepEqual(
    threadsThatShow(host, own),
    [newer],
    "The message to the new session did not stay in its own thread"
  );
  await host.capture("older-session-resumed");
}
