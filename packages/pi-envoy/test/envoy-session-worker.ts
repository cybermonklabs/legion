/**
 * The worker side of `src/envoy-session.test.ts`: a thread of its own, as each subagent host
 * worker of Oh My Pi is, so its `globalThis` holds none of what the test's main thread records.
 * A `resolve` message names a subagent, by its transcript and its host session id, and the reply
 * is the session `resolveEnvoySession` answers for it on this thread. A `record` message makes the
 * record call an extension instance on this thread can make, and `reset` clears what it left.
 * Each reply carries its message's `id`, so a late reply is never taken for a later message's.
 */
import { parentPort } from "node:worker_threads";
import {
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
} from "../src/envoy-session";

/** What the worker is asked to do. */
export type WorkerTask =
  | { readonly kind: "resolve"; readonly transcript: string; readonly sessionID: string }
  | {
      readonly kind: "record";
      readonly sessionFile: string | undefined;
      readonly sessionID: string;
    }
  | { readonly kind: "reset" };

export type WorkerRequest = { readonly id: number } & WorkerTask;

export type WorkerReply = { readonly id: number } & (
  | { readonly address: string }
  | { readonly error: string }
);

/** The extension instance this thread's record calls stand for. */
const instance = {};

async function answer(request: WorkerRequest): Promise<string> {
  switch (request.kind) {
    case "resolve":
      return resolveEnvoySession(request.transcript, request.sessionID);
    case "record":
      recordEnvoySession({
        previousKey: undefined,
        sessionFile: request.sessionFile,
        sessionID: request.sessionID,
        hostRoster: () => [],
        owner: instance,
      });
      return "";
    case "reset":
      resetEnvoySessionsForTests();
      return "";
  }
}

const port = parentPort;
if (port === null) throw new Error("envoy-session-worker.ts runs only as a worker thread");
port.on("message", async (request: WorkerRequest) => {
  let reply: WorkerReply;
  try {
    reply = { id: request.id, address: await answer(request) };
  } catch (error) {
    reply = { id: request.id, error: error instanceof Error ? error.message : String(error) };
  }
  port.postMessage(reply);
});
