import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { Worker } from "node:worker_threads";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import type { WorkerReply, WorkerRequest, WorkerTask } from "../test/envoy-session-worker";
import {
  createWorkerDirectReplyLink,
  type HostAgentRef,
  reattachWorkerDirectReplyTarget,
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
  type SubagentTopicRelay,
  type SubagentTopicTarget,
} from "./envoy-session";

// Oh My Pi can run a `task` subagent on a worker thread, and a worker thread has a `globalThis` of
// its own, so no top-level instance's record reaches it. Each case below runs where a subagent can
// run, on the main thread and on a real worker thread, over one transcript layout on disk and one
// host roster, and both must name the same session.

const root = temporaryDirectory("envoy-session");
const sessions = path.join(root, "sessions", "-src-legion");

/** A top-level session: its transcript, none under `--no-session`, and its id, empty until its
 *  host mints one. */
interface TopLevelSession {
  readonly file: string | undefined;
  readonly id: string;
}

/** A subagent: its transcript and its host session id. */
interface Subagent {
  readonly file: string;
  readonly id: string;
}

/** A top-level session's transcript, named as Oh My Pi names it. */
function topLevel(stamp: string, id: string, directory = sessions): { file: string; id: string } {
  return { file: path.join(directory, `${stamp}_${id}.jsonl`), id };
}

/** Oh My Pi's subagent layout: the directory named after the parent's transcript minus `.jsonl`. */
function under(parent: string, agent: string): string {
  return path.join(parent.slice(0, -".jsonl".length), `${agent}.jsonl`);
}

const A = topLevel("2026-12-20T18-57-37-436Z", "0a000000-0000-7000-8000-00000000000a");
const B = topLevel("2026-12-21T03-46-49-805Z", "0a000000-0000-7000-8000-00000000000b");
// On disk, as the transcript of another process's session is, but no top-level session here.
const C = topLevel("2026-12-19T07-24-53-570Z", "0a000000-0000-7000-8000-00000000000c");
// The transcript A forked onto, under the new id the fork minted.
const A2 = topLevel("2026-12-21T06-30-00-000Z", "0a000000-0000-7000-8000-0000000000a2");
// A after a `/move` to another project's directory: a new transcript, the same id.
const movedA = topLevel(
  "2026-12-20T18-57-37-436Z",
  A.id,
  path.join(root, "sessions", "-src-other")
);
// A `--no-session` top-level session, which has no transcript.
const E: TopLevelSession = { file: undefined, id: "0a000000-0000-7000-8000-00000000000e" };

const scout: Subagent = {
  file: under(A.file, "Scout"),
  id: "0a000000-0000-7000-8000-0000000000d1",
};
const scoutReview: Subagent = {
  file: under(scout.file, "Scout.Review"),
  id: "0a000000-0000-7000-8000-0000000000d2",
};
const reviewer: Subagent = {
  file: under(B.file, "Reviewer"),
  id: "0a000000-0000-7000-8000-0000000000d3",
};
const stranger: Subagent = {
  file: under(C.file, "Other"),
  id: "0a000000-0000-7000-8000-0000000000d4",
};
const mover: Subagent = {
  file: under(movedA.file, "Mover"),
  id: "0a000000-0000-7000-8000-0000000000d5",
};
// A `--no-session` parent's subagent writes its transcript to a temporary `omp-task-*` directory,
// with no parent transcript beside it.
const ephemeral: Subagent = {
  file: path.join(root, "omp-task-0a", "Scout.jsonl"),
  id: "0a000000-0000-7000-8000-0000000000d6",
};
// A subagent's transcript resumed as a top-level session (`--resume`), and a subagent it spawned.
const lane = { file: under(A.file, "Lane"), id: "0a000000-0000-7000-8000-0000000000e1" };
const fixer: Subagent = {
  file: under(lane.file, "Fixer"),
  id: "0a000000-0000-7000-8000-0000000000d7",
};
// Lane after a `/fork`, under the id the fork minted.
const lane2 = topLevel("2026-12-21T07-00-00-000Z", "0a000000-0000-7000-8000-0000000000e2");
// A parked subagent of A's tree beside Lane, which the host can restore and revive while Lane
// runs as the top-level session.
const other: Subagent = {
  file: under(A.file, "Other"),
  id: "0a000000-0000-7000-8000-0000000000d8",
};

/** Writes a transcript's header line, as Oh My Pi starts each one. */
function writeTranscript(file: string, id: string, parentSession?: string): void {
  mkdirSync(path.dirname(file), { recursive: true });
  const header = { type: "session", version: 3, id, timestamp: "2026-12-21T00:00:00.000Z" };
  writeFileSync(file, `${JSON.stringify({ ...header, cwd: root, parentSession })}\n`);
}

let worker: Worker;

beforeAll(() => {
  for (const session of [A, B, C, movedA]) writeTranscript(session.file, session.id);
  writeTranscript(A2.file, A2.id, A.file);
  writeTranscript(scout.file, scout.id, A.file);
  writeTranscript(scoutReview.file, scoutReview.id, scout.file);
  writeTranscript(reviewer.file, reviewer.id, B.file);
  writeTranscript(stranger.file, stranger.id, C.file);
  writeTranscript(mover.file, mover.id, movedA.file);
  writeTranscript(ephemeral.file, ephemeral.id);
  writeTranscript(lane.file, lane.id, A.file);
  writeTranscript(fixer.file, fixer.id, lane.file);
  writeTranscript(lane2.file, lane2.id, lane.file);
  writeTranscript(other.file, other.id, A.file);
  worker = new Worker(path.join(import.meta.dir, "..", "test", "envoy-session-worker.ts"));
}, 266_000);

afterAll(async () => {
  await worker.terminate();
  resetEnvoySessionsForTests();
}, 266_000);

/** A top-level session's entry in the host's roster, under the agent id the host gave it. */
function mainEntry(agent: string, session: TopLevelSession): HostAgentRef {
  return {
    id: agent,
    kind: "main",
    session: { sessionManager: { getSessionId: () => session.id } },
    sessionFile: session.file ?? null,
  };
}

/**
 * A subagent's entry: the ids above it nearest first, as the host's registry mints them, and the
 * id of the main session whose tree it joined (`root`), as the host records at its spawn.
 */
function subEntry(
  agent: string,
  subagent: Subagent,
  ancestors: readonly string[],
  root: string
): HostAgentRef {
  return {
    id: agent,
    kind: "sub",
    parentId: ancestors[0],
    ancestors,
    history: { rootSessionId: root },
    session: { sessionManager: { getSessionId: () => subagent.id } },
    sessionFile: subagent.file,
  };
}

/**
 * What a top-level instance records: its start, a switch onto another transcript, its stop. The
 * session a step names stands for the instance that holds it.
 */
type RecordStep =
  | { readonly start: TopLevelSession }
  | { readonly move: TopLevelSession; readonly to: TopLevelSession }
  | { readonly stop: TopLevelSession };

/** The host's roster the main thread reads in the running case. */
let roster: Iterable<HostAgentRef> = [];

/**
 * Records `steps` on this, the main thread, as the top-level instances' `session_start`,
 * `session_switch` and `session_shutdown` do, with `hostRoster` as the host's roster.
 */
function recordOnMainThread(
  hostRoster: readonly HostAgentRef[],
  steps: readonly RecordStep[]
): void {
  resetEnvoySessionsForTests();
  roster = hostRoster;
  const instances = new Map<TopLevelSession, { key: string | undefined; owner: object }>();
  const record = (
    instance: { key: string | undefined; owner: object },
    session: TopLevelSession
  ) => ({
    owner: instance.owner,
    key: recordEnvoySession({
      previousKey: instance.key,
      sessionFile: session.file,
      sessionID: session.id,
      hostRoster: () => roster,
      owner: instance.owner,
    }),
  });
  for (const step of steps) {
    if ("start" in step) {
      instances.set(step.start, record({ key: undefined, owner: {} }, step.start));
    } else if ("move" in step) {
      const instance = instances.get(step.move);
      if (instance === undefined) throw new Error("a step moved a session that never started");
      instances.delete(step.move);
      instances.set(step.to, record(instance, step.to));
    } else {
      const instance = instances.get(step.stop);
      if (instance === undefined) throw new Error("a step stopped a session that never started");
      instances.delete(step.stop);
      record(instance, { file: undefined, id: "" });
    }
  }
}

/** The id of the last message sent to the worker thread. */
let sentToWorker = 0;

/** The worker thread's reply to `task`: for `resolve`, the session it resolves. */
function onWorkerThread(task: WorkerTask): Promise<string> {
  const request: WorkerRequest = { ...task, id: ++sentToWorker };
  const { promise, resolve, reject } = Promise.withResolvers<string>();
  const answered = (message: WorkerReply): void => {
    if (message.id !== request.id) return;
    stop();
    if ("error" in message) reject(new Error(message.error));
    else resolve(message.address);
  };
  const failed = (error: Error): void => {
    stop();
    reject(error);
  };
  const stop = (): void => {
    worker.off("message", answered);
    worker.off("error", failed);
  };
  worker.on("message", answered);
  worker.on("error", failed);
  worker.postMessage(request);
  return settled(`the worker thread's reply to ${task.kind}`, promise);
}

interface Case {
  readonly name: string;
  readonly recorded: readonly RecordStep[];
  readonly roster: readonly HostAgentRef[];
  readonly subagent: Subagent;
  readonly session: string;
}

const twoRunning: readonly RecordStep[] = [{ start: A }, { start: B }];

const cases: readonly Case[] = [
  {
    name: "a subagent of one of two top-level sessions resolves to its parent",
    recorded: twoRunning,
    roster: [
      mainEntry("Main", A),
      mainEntry("Second", B),
      subEntry("Scout", scout, ["Main"], A.id),
    ],
    subagent: scout,
    session: A.id,
  },
  {
    name: "a subagent of a subagent resolves to the top-level session above both",
    recorded: twoRunning,
    roster: [
      mainEntry("Main", A),
      mainEntry("Second", B),
      subEntry("Scout", scout, ["Main"], A.id),
      subEntry("Scout.Review", scoutReview, ["Scout", "Main"], A.id),
    ],
    subagent: scoutReview,
    session: A.id,
  },
  {
    name: "a subagent of the other top-level session resolves to that one",
    recorded: twoRunning,
    roster: [
      mainEntry("Main", A),
      mainEntry("Second", B),
      subEntry("Reviewer", reviewer, ["Second"], B.id),
    ],
    subagent: reviewer,
    session: B.id,
  },
  // The parent's instance has held the id the subagent was spawned under, and holds another now:
  // the subagent follows it there, and the second session is no candidate.
  {
    name: "a subagent whose parent forked onto a new transcript follows it there, beside a second top-level session",
    recorded: [{ start: A }, { start: B }, { move: A, to: A2 }],
    roster: [
      mainEntry("Main", A2),
      mainEntry("Second", B),
      subEntry("Scout", scout, ["Main"], A.id),
    ],
    subagent: scout,
    session: A2.id,
  },
  // After A forks away, the second session resumes the transcript A left, under the id that
  // transcript holds, so both instances have held it. The subagent's transcript path leads to the
  // second; the host's roster says the subagent is A's.
  {
    name: "a subagent whose parent forked away from a transcript another top-level session then resumed follows its parent",
    recorded: [{ start: A }, { start: B }, { move: A, to: A2 }, { move: B, to: A }],
    roster: [
      mainEntry("Main", A2),
      mainEntry("Second", A),
      subEntry("Scout", scout, ["Main"], A.id),
    ],
    subagent: scout,
    session: A2.id,
  },
  // Envoy publishes a session again only when its id changes, so its record keeps the transcript
  // the parent started on.
  {
    name: "a subagent of a parent that moved its transcript under the same id resolves to it, beside a second top-level session",
    recorded: twoRunning,
    roster: [
      mainEntry("Main", movedA),
      mainEntry("Second", B),
      subEntry("Mover", mover, ["Main"], A.id),
    ],
    subagent: mover,
    session: A.id,
  },
  {
    name: "a subagent of a --no-session parent resolves to it, beside a second top-level session",
    recorded: [{ start: E }, { start: B }],
    roster: [
      mainEntry("Main", E),
      mainEntry("Second", B),
      subEntry("Scout", ephemeral, ["Main"], E.id),
    ],
    subagent: ephemeral,
    session: E.id,
  },
  // A host without the registry export, or a subagent the global roster does not list: its
  // transcript path decides.
  {
    name: "a subagent the host's roster does not list resolves to its parent by its transcript path",
    recorded: twoRunning,
    roster: [],
    subagent: scoutReview,
    session: A.id,
  },
  // `--resume` of a subagent's transcript runs it as the host's `Main` under the transcript's own
  // id, and keeps the subagent's agent id, which its own subagents name as their ancestor, only as
  // an alias that `list()` does not show. Their root is that resumed session's id.
  {
    name: "a subagent of a resumed subagent transcript, whose ancestor id the host keeps only as an alias, resolves to it",
    recorded: [{ start: lane }],
    roster: [mainEntry("Main", lane), subEntry("Fixer", fixer, ["Lane"], lane.id)],
    subagent: fixer,
    session: lane.id,
  },
  {
    name: "a subagent of a resumed subagent transcript follows it through a fork",
    recorded: [{ start: lane }, { move: lane, to: lane2 }],
    roster: [mainEntry("Main", lane2), subEntry("Fixer", fixer, ["Lane"], lane.id)],
    subagent: fixer,
    session: lane2.id,
  },
  // `--restore` of the same transcript scans from the tree it came from, so the host records A,
  // the root of that tree, for the subagents it restores. No recorded session has held A: the
  // transcript decides, through the session's fork too.
  {
    name: "a subagent restored under a resumed subagent transcript, with its tree's root, resolves to it by its transcript",
    recorded: [{ start: lane }],
    roster: [mainEntry("Main", lane), subEntry("Fixer", fixer, ["Lane"], A.id)],
    subagent: fixer,
    session: lane.id,
  },
  {
    name: "a subagent restored under a resumed subagent transcript, with its tree's root, follows it through a fork",
    recorded: [{ start: lane }, { move: lane, to: lane2 }],
    roster: [mainEntry("Main", lane2), subEntry("Fixer", fixer, ["Lane"], A.id)],
    subagent: fixer,
    session: lane2.id,
  },
  // Lane's session forks away, a second top-level session resumes Lane's transcript and moves on
  // too, and no recorded session has held the subagent's root. Both have held the transcript its
  // path leads to, and nothing says which restored the subagent.
  {
    name: "a subagent whose transcript two top-level sessions have held and left resolves to no session",
    recorded: [{ start: lane }, { move: lane, to: lane2 }, { start: lane }, { move: lane, to: B }],
    roster: [
      mainEntry("Main", lane2),
      mainEntry("Second", B),
      subEntry("Fixer", fixer, ["Lane"], A.id),
    ],
    subagent: fixer,
    session: "",
  },
  // The host restores a parked subagent of A's tree under its default parent `Main` while Lane
  // runs as `Main`, and records the tree's root, A. Lane never held A: the subagent is not Lane's.
  {
    name: "a restored subagent of another tree, listed under the running top-level session, resolves to no session",
    recorded: [{ start: lane }],
    roster: [mainEntry("Main", lane), subEntry("Other", other, ["Main"], A.id)],
    subagent: other,
    session: "",
  },
  // The control: the transcript's parent is on disk, header and all, and is no top-level session
  // of this process, so neither thread may name it, nor either session it does run.
  {
    name: "a subagent of a session this process does not run resolves to no session",
    recorded: twoRunning,
    roster: [
      mainEntry("Main", A),
      mainEntry("Second", B),
      subEntry("Scout", scout, ["Main"], A.id),
    ],
    subagent: stranger,
    session: "",
  },
  {
    name: "a subagent of a session this process does not run resolves to no session, though one top-level session runs",
    recorded: [{ start: B }],
    roster: [mainEntry("Second", B)],
    subagent: stranger,
    session: "",
  },
  {
    name: "a subagent whose parent has ended resolves to no session, not to the session still running",
    recorded: [{ start: A }, { start: B }, { stop: A }],
    roster: [mainEntry("Second", B), subEntry("Scout", scout, ["Main"], A.id)],
    subagent: scout,
    session: "",
  },
  // The host registered a later session under the roster id the ended parent had.
  {
    name: "a subagent whose parent's roster id a later session took resolves to no session",
    recorded: [{ start: A }, { stop: A }, { start: B }],
    roster: [mainEntry("Main", B), subEntry("Scout", scout, ["Main"], A.id)],
    subagent: scout,
    session: "",
  },
  // Envoy deletes its record when its shutdown begins; the host lists the session until its
  // release, after the shutdown's drain. The record decides: the session no longer takes replies.
  {
    name: "a subagent whose parent's shutdown has begun resolves to no session while the host still lists the parent",
    recorded: [{ start: A }, { stop: A }],
    roster: [mainEntry("Main", A), subEntry("Scout", scout, ["Main"], A.id)],
    subagent: scout,
    session: "",
  },
  // The host records the id its main session had at the spawn, which was none yet.
  {
    name: "a subagent of a top-level session whose host has not minted its id resolves to no session",
    recorded: [{ start: { file: A.file, id: "" } }, { start: B }],
    roster: [
      mainEntry("Main", { file: A.file, id: "" }),
      mainEntry("Second", B),
      subEntry("Scout", scout, ["Main"], ""),
    ],
    subagent: scout,
    session: "",
  },
];

for (const { name, recorded, roster: hostRoster, subagent, session } of cases) {
  test(`on the main thread, ${name}`, async () => {
    recordOnMainThread(hostRoster, recorded);
    expect(await resolveEnvoySession(subagent.file, subagent.id)).toBe(session);
  });

  test(`on a worker thread, ${name}`, async () => {
    recordOnMainThread(hostRoster, recorded);
    const request: WorkerTask = {
      kind: "resolve",
      transcript: subagent.file,
      sessionID: subagent.id,
    };
    expect(await onWorkerThread(request)).toBe(session);
  });
}

test("on a worker thread, a subagent reports no session when the main thread keeps no record to answer from", async () => {
  // No top-level instance of the module started on the main thread, so nothing there answers.
  resetEnvoySessionsForTests();
  roster = [mainEntry("Main", A), subEntry("Scout", scout, ["Main"], A.id)];
  const request: WorkerTask = { kind: "resolve", transcript: scout.file, sessionID: scout.id };
  expect(await onWorkerThread(request)).toBe("");
});

// A subagent's instance makes the shutdown call to `recordEnvoySession` on whatever thread it runs
// on. Only the main thread's record may answer a worker: a worker answering from its own, which is
// empty, would race the main thread's answer. The worker here first makes that call, and the main
// thread's answer must come through. Then the worker records a session of its own and the main
// thread keeps none, so that an answer from the worker would name that session where the main
// thread gives none.
test("on a worker thread, no thread but the main one answers, whatever a worker recorded", async () => {
  const request: WorkerTask = { kind: "resolve", transcript: scout.file, sessionID: scout.id };
  try {
    recordOnMainThread([], twoRunning);
    await onWorkerThread({ kind: "record", sessionFile: undefined, sessionID: "" });
    expect(await onWorkerThread(request)).toBe(A.id);
    resetEnvoySessionsForTests();
    await onWorkerThread({ kind: "record", sessionFile: A.file, sessionID: A.id });
    expect(await onWorkerThread(request)).toBe("");
  } finally {
    await onWorkerThread({ kind: "reset" });
  }
});

// Reading the host's roster can fail. On the main thread the error reaches the tool that asked;
// a worker's ask carries it back, so the subagent there fails the same way, rather than the main
// thread's answerer throwing where nothing catches it.
test("on both threads, an error reading the host's roster fails the resolution", async () => {
  recordOnMainThread([], twoRunning);
  roster = {
    [Symbol.iterator]: (): Iterator<HostAgentRef> => {
      throw new Error("the host's roster could not be read");
    },
  };
  const request: WorkerTask = { kind: "resolve", transcript: scout.file, sessionID: scout.id };
  await expect(resolveEnvoySession(scout.file, scout.id)).rejects.toThrow(
    "the host's roster could not be read"
  );
  await expect(onWorkerThread(request)).rejects.toThrow("the host's roster could not be read");
});

test("a worker claims its own reply address and waits for its own transcript write", async () => {
  resetEnvoySessionsForTests();
  const owner = {};
  let attached = Promise.withResolvers<SubagentTopicTarget>();
  let directTarget: SubagentTopicTarget | undefined;
  let registrationRefused = false;
  const relay: SubagentTopicRelay = {
    subscribe: () => Promise.reject(new Error("unexpected topic subscription")),
    unsubscribe: () => Promise.reject(new Error("unexpected topic unsubscription")),
    attachDirect(target, childID) {
      expect(childID).toBe(scout.id);
      directTarget = target;
      attached.resolve(target);
    },
    async directAddress(target, childID) {
      expect(target === directTarget).toBe(true);
      expect(childID).toBe(scout.id);
      if (registrationRefused) throw new Error("broker refused the alias");
      return "private-scout-address";
    },
    async detachDirect(target, childID) {
      expect(target === directTarget).toBe(true);
      expect(childID).toBe(scout.id);
      directTarget = undefined;
    },
  };
  recordEnvoySession({
    previousKey: undefined,
    sessionFile: A.file,
    sessionID: A.id,
    topicRelay: relay,
    hostRoster: () => [],
    owner,
  });
  try {
    expect(
      createWorkerDirectReplyLink(scout.file, scout.id, {
        topics: new Map(),
        open: () => true,
        deliver: () => {
          throw new Error("unexpected main-thread delivery");
        },
      })
    ).toBeUndefined();
    await onWorkerThread({ kind: "direct-start", transcript: scout.file, sessionID: scout.id });
    const target = await settled("worker attachment before address request", attached.promise);
    expect(await onWorkerThread({ kind: "direct-address" })).toBe("private-scout-address");
    let complete = false;
    const data = '{"source":"agent","payload":"private reply"}';
    const delivery = Promise.resolve(
      target.deliver(
        {
          data,
          subject: "notifications.agent.private-scout-address",
          streamID: "epoch",
          streamSeq: 7,
        },
        { skip: false, content: "validated reply card", envelope: { source: "agent" } }
      )
    ).then(() => {
      complete = true;
    });
    const report = await onWorkerThread({ kind: "direct-received" });
    expect(JSON.parse(report)).toEqual([
      data,
      "notifications.agent.private-scout-address",
      "epoch",
      7,
      "validated reply card",
    ]);
    expect(complete).toBe(false);
    await onWorkerThread({ kind: "direct-written" });
    await settled("the parent learns that the worker wrote the reply", delivery);

    await onWorkerThread({ kind: "direct-close" });
    expect(directTarget).toBeUndefined();
    expect(target.open()).toBe(false);
    reattachWorkerDirectReplyTarget(scout.id, owner);
    expect(directTarget).toBeUndefined();

    attached = Promise.withResolvers<SubagentTopicTarget>();
    await onWorkerThread({ kind: "direct-start", transcript: scout.file, sessionID: scout.id });
    const revived = await settled("a fresh attachment for the returning worker", attached.promise);
    expect(revived).not.toBe(target);
    directTarget = undefined;
    reattachWorkerDirectReplyTarget(scout.id, {});
    expect(directTarget).toBeUndefined();
    reattachWorkerDirectReplyTarget(scout.id, owner);
    expect(directTarget === revived).toBe(true);
    registrationRefused = true;
    // Await the reply before the assertion, as the first address request does: inside
    // `expect(...).rejects`, Bun held the worker's reply until the wait's deadline once the
    // relay's own `expect` calls had run on the main thread.
    const refusal = await onWorkerThread({ kind: "direct-address" }).then(
      (address) => `resolved with ${JSON.stringify(address)}`,
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(refusal).toBe("broker refused the alias");
    recordEnvoySession({
      previousKey: A.file,
      sessionFile: undefined,
      sessionID: "",
      hostRoster: () => [],
      owner,
    });
    let replacementCalls = 0;
    recordEnvoySession({
      previousKey: undefined,
      sessionFile: A.file,
      sessionID: B.id,
      hostRoster: () => [],
      owner: {},
      topicRelay: {
        ...relay,
        attachDirect() {
          replacementCalls++;
        },
        async directAddress() {
          replacementCalls++;
          return "wrong-root-address";
        },
        async detachDirect() {},
      },
    });
    expect(await onWorkerThread({ kind: "direct-address" })).toBe("");
    expect(replacementCalls).toBe(0);
    directTarget = undefined;
  } finally {
    await onWorkerThread({ kind: "direct-close" }).finally(resetEnvoySessionsForTests);
  }
  expect(directTarget).toBeUndefined();
});
