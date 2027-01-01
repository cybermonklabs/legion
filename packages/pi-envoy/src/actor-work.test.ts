import { afterEach, expect, test } from "bun:test";
import path from "node:path";
import { Worker } from "node:worker_threads";
import { settled, until } from "@legion/test-fixtures/wait";
import { type ActorWorkWatch, joinActorWork, type SessionWork, watchActorWork } from "./actor-work";

const idle: SessionWork = {
  turnRunning: false,
  backgroundJobs: 0,
  earliestWakeup: null,
  inputAt: null,
};

const ended: (() => void | Promise<unknown>)[] = [];
afterEach(async () => {
  for (const end of ended.splice(0).reverse()) await end();
});

function watch(answerMs?: number): { readonly watch: ActorWorkWatch; readonly logs: string[] } {
  const logs: string[] = [];
  const watching = watchActorWork((line) => logs.push(line), answerMs);
  ended.push(() => watching.close());
  return { watch: watching, logs };
}

function join(agent: string | undefined, read: () => SessionWork | null): void {
  ended.push(joinActorWork(agent, read));
}

async function workerChild(agent: string, work: SessionWork): Promise<void> {
  const worker = new Worker(path.join(import.meta.dir, "../test/actor-work-worker.ts"), {
    workerData: { agent, work },
  });
  const joined = Promise.withResolvers<void>();
  worker.once("message", () => joined.resolve());
  worker.once("error", joined.reject);
  ended.push(() => worker.terminate());
  await settled("the worker thread's subagent to join", joined.promise);
}

test("the top-level session reads a subagent on its own thread and one on a worker thread", async () => {
  const { watch: watching } = watch();
  join("Near", () => ({ ...idle, earliestWakeup: "2027-01-15T08:00:00.000Z", inputAt: "7" }));
  await workerChild("Far", { ...idle, backgroundJobs: 2 });
  await until("both subagents to report", () => watching.size() === 2);
  const works = await watching.read([
    { id: "Near", kind: "sub", status: "idle" },
    { id: "Far", kind: "sub", status: "running" },
  ]);
  expect(works).toHaveLength(2);
  expect(works).toContainEqual({
    ...idle,
    earliestWakeup: "2027-01-15T08:00:00.000Z",
    inputAt: "7",
  });
  expect(works).toContainEqual({ ...idle, backgroundJobs: 2 });
});

test("a subagent that joined before the top-level watch began is counted", async () => {
  join("Early", () => idle);
  const { watch: watching } = watch();
  await until("the early subagent to answer the roll call", () => watching.size() === 1);
  expect(await watching.read([{ id: "Early", kind: "sub", status: "idle" }])).toEqual([idle]);
});

test("a subagent that does not answer in time makes the read unavailable", async () => {
  const { watch: watching, logs } = watch(200);
  const silent = new BroadcastChannel("legion.pi-envoy.actor-work");
  ended.push(() => silent.close());
  silent.postMessage({ kind: "here", key: "silent-key", agent: "Silent" });
  await until("the silent subagent to be known", () => watching.size() === 1);
  expect(await watching.read([{ id: "Silent", kind: "sub", status: "idle" }])).toBeUndefined();
  expect(logs).toEqual(["envoy: 1 subagent sessions did not report their work"]);
});

test.each([
  ["answers that its host cannot say", () => null],
  [
    "throws while it reads its host",
    () => {
      throw new Error("the host cannot count its work");
    },
  ],
])("a subagent that %s makes the read unavailable", async (_case, read) => {
  const { watch: watching } = watch();
  join("Unsure", read);
  await until("the subagent to report", () => watching.size() === 1);
  expect(await watching.read([{ id: "Unsure", kind: "sub", status: "idle" }])).toBeUndefined();
});

test("an idle subagent that never reported makes the read unavailable", async () => {
  const { watch: watching, logs } = watch();
  expect(await watching.read([{ id: "Quiet", kind: "sub", status: "idle" }])).toBeUndefined();
  expect(logs).toEqual(["envoy: the idle subagent Quiet has not reported its work"]);
  expect(await watching.read([{ id: "Busy", kind: "sub", status: "running" }])).toEqual([]);
});

test("a subagent that left, or that the roster shows parked, is not waited for", async () => {
  const { watch: watching } = watch(200);
  const leave = joinActorWork("Left", () => idle);
  await until("the subagent to report", () => watching.size() === 1);
  leave();
  await until("the subagent's leave", () => watching.size() === 0);
  expect(await watching.read([])).toEqual([]);

  const stale = new BroadcastChannel("legion.pi-envoy.actor-work");
  ended.push(() => stale.close());
  stale.postMessage({ kind: "here", key: "stale-key", agent: "Parked" });
  await until("the stale subagent to be known", () => watching.size() === 1);
  expect(await watching.read([{ id: "Parked", kind: "sub", status: "parked" }])).toEqual([]);
});
