import { afterAll, beforeAll, expect, jest, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { Worker } from "node:worker_threads";
import { settledInRealTime } from "@legion/test-fixtures/fake-clock";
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

const root = temporaryDirectory("envoy-session");
const sessions = path.join(root, "sessions", "-src-legion");

interface TopLevelSession {
  readonly file: string | undefined;
  readonly id: string;
}

interface Subagent {
  readonly file: string;
  readonly id: string;
}

function topLevel(stamp: string, id: string, directory = sessions): { file: string; id: string } {
  return { file: path.join(directory, `${stamp}_${id}.jsonl`), id };
}

function under(parent: string, agent: string): string {
  return path.join(parent.slice(0, -".jsonl".length), `${agent}.jsonl`);
}

const A = topLevel("2026-12-20T18-57-37-436Z", "0a000000-0000-7000-8000-00000000000a");
const B = topLevel("2026-12-21T03-46-49-805Z", "0a000000-0000-7000-8000-00000000000b");
const C = topLevel("2026-12-19T07-24-53-570Z", "0a000000-0000-7000-8000-00000000000c");
const A2 = topLevel("2026-12-21T06-30-00-000Z", "0a000000-0000-7000-8000-0000000000a2");
const movedA = topLevel(
  "2026-12-20T18-57-37-436Z",
  A.id,
  path.join(root, "sessions", "-src-other")
);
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
const ephemeral: Subagent = {
  file: path.join(root, "omp-task-0a", "Scout.jsonl"),
  id: "0a000000-0000-7000-8000-0000000000d6",
};
const lane = { file: under(A.file, "Lane"), id: "0a000000-0000-7000-8000-0000000000e1" };
const fixer: Subagent = {
  file: under(lane.file, "Fixer"),
  id: "0a000000-0000-7000-8000-0000000000d7",
};
const lane2 = topLevel("2026-12-21T07-00-00-000Z", "0a000000-0000-7000-8000-0000000000e2");
const other: Subagent = {
  file: under(A.file, "Other"),
  id: "0a000000-0000-7000-8000-0000000000d8",
};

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
});

afterAll(async () => {
  await worker.terminate();
  resetEnvoySessionsForTests();
});

function mainEntry(agent: string, session: TopLevelSession): HostAgentRef {
  return {
    id: agent,
    kind: "main",
    session: { sessionManager: { getSessionId: () => session.id } },
    sessionFile: session.file ?? null,
  };
}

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

type RecordStep =
  | { readonly start: TopLevelSession }
  | { readonly move: TopLevelSession; readonly to: TopLevelSession }
  | { readonly stop: TopLevelSession };

let roster: Iterable<HostAgentRef> = [];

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

let sentToWorker = 0;

async function onWorkerThread(task: WorkerTask, target: Worker = worker): Promise<string> {
  const request: WorkerRequest = { ...task, id: ++sentToWorker };
  const { promise, resolve, reject } = Promise.withResolvers<string>();
  const answered = (message: WorkerReply): void => {
    if (message.id !== request.id) return;
    if ("error" in message) reject(new Error(message.error));
    else resolve(message.address);
  };
  try {
    target.on("message", answered);
    target.on("error", reject);
    target.postMessage(request);
    return await settledInRealTime(`the worker thread's reply to ${task.kind}`, promise);
  } finally {
    target.off("message", answered);
    target.off("error", reject);
  }
}

const MAIN_THREAD_ANSWER_MS = 2_000;

async function expireWorkerClock(
  target: Worker,
  request: Extract<WorkerTask, { readonly kind: "resolve" }>
): Promise<string> {
  const barrier = new BroadcastChannel(`envoy-session-clock-${crypto.randomUUID()}`);
  barrier.addEventListener("message", (event) => {
    jest.advanceTimersByTime(MAIN_THREAD_ANSWER_MS);
    barrier.postMessage(event.data);
  });
  jest.useFakeTimers();
  try {
    return await onWorkerThread(
      {
        ...request,
        kind: "clock-expire",
        barrier: barrier.name,
      },
      target
    );
  } finally {
    jest.useRealTimers();
    barrier.close();
  }
}

async function resetExpiryWorker(target: Worker, failures: unknown[]): Promise<void> {
  try {
    await onWorkerThread({ kind: "reset" }, target);
  } catch (error) {
    failures.push(error);
  }
  if (failures.length === 0) return;
  try {
    await target.terminate();
  } catch (error) {
    failures.push(error);
  }
  if (worker === target) {
    try {
      worker = new Worker(path.join(import.meta.dir, "..", "test", "envoy-session-worker.ts"));
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  throw new AggregateError(
    failures,
    "The worker session row failed with additional cleanup errors",
    {
      cause: failures[0],
    }
  );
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
  {
    name: "a subagent the host's roster does not list resolves to its parent by its transcript path",
    recorded: twoRunning,
    roster: [],
    subagent: scoutReview,
    session: A.id,
  },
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
  {
    name: "a restored subagent of another tree, listed under the running top-level session, resolves to no session",
    recorded: [{ start: lane }],
    roster: [mainEntry("Main", lane), subEntry("Other", other, ["Main"], A.id)],
    subagent: other,
    session: "",
  },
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
  {
    name: "a subagent whose parent's roster id a later session took resolves to no session",
    recorded: [{ start: A }, { stop: A }, { start: B }],
    roster: [mainEntry("Main", B), subEntry("Scout", scout, ["Main"], A.id)],
    subagent: scout,
    session: "",
  },
  {
    name: "a subagent whose parent's shutdown has begun resolves to no session while the host still lists the parent",
    recorded: [{ start: A }, { stop: A }],
    roster: [mainEntry("Main", A), subEntry("Scout", scout, ["Main"], A.id)],
    subagent: scout,
    session: "",
  },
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
  resetEnvoySessionsForTests();
  roster = [mainEntry("Main", A), subEntry("Scout", scout, ["Main"], A.id)];
  const request: WorkerTask = { kind: "resolve", transcript: scout.file, sessionID: scout.id };
  const target = worker;
  const failures: unknown[] = [];
  try {
    const address = await expireWorkerClock(target, request);
    expect(address).toBe("");
  } catch (error) {
    failures.push(error);
  }
  await resetExpiryWorker(target, failures);
});

test("on a worker thread, no thread but the main one answers, whatever a worker recorded", async () => {
  const request: WorkerTask = { kind: "resolve", transcript: scout.file, sessionID: scout.id };
  const target = worker;
  const failures: unknown[] = [];
  try {
    recordOnMainThread([], twoRunning);
    await onWorkerThread({ kind: "record", sessionFile: undefined, sessionID: "" }, target);
    expect(await onWorkerThread(request, target)).toBe(A.id);
    resetEnvoySessionsForTests();
    await onWorkerThread({ kind: "record", sessionFile: A.file, sessionID: A.id }, target);
    const address = await expireWorkerClock(target, request);
    expect(address).toBe("");
  } catch (error) {
    failures.push(error);
  }
  await resetExpiryWorker(target, failures);
});

test("on a worker thread, a subagent gives the main thread 2 s to answer", async () => {
  resetEnvoySessionsForTests();
  const request: WorkerTask = {
    kind: "asked-wait",
    transcript: scout.file,
    sessionID: scout.id,
  };
  expect(await onWorkerThread(request)).toBe("[2000]");
});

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
