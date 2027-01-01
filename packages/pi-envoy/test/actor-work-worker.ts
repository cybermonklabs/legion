import { parentPort, workerData } from "node:worker_threads";
import { joinActorWork, type SessionWork } from "../src/actor-work";

// A subagent session on a worker thread: it reports the work it was started with until told to stop.
const { agent, work } = workerData as { readonly agent: string; readonly work: SessionWork };
const leave = joinActorWork(agent, () => work);
parentPort?.on("message", () => {
  leave();
  parentPort?.close();
});
parentPort?.postMessage("joined");
