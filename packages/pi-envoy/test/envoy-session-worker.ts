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
  createWorkerDirectReplyLink,
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";

/** What the worker is asked to do. */
export type WorkerTask =
  | { readonly kind: "resolve"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-start"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-address" | "direct-received" | "direct-written" | "direct-close" }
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
let directLink: WorkerDirectReplyLink | undefined;
let received = Promise.withResolvers<string>();
let written = Promise.withResolvers<void>();

async function answer(request: WorkerRequest): Promise<string> {
  switch (request.kind) {
    case "resolve":
      return resolveEnvoySession(request.transcript, request.sessionID);
    case "direct-start":
      received = Promise.withResolvers<string>();
      written = Promise.withResolvers<void>();
      directLink = createWorkerDirectReplyLink(request.transcript, request.sessionID, {
        topics: new Map(),
        open: () => directLink !== undefined,
        deliver(frame, render) {
          received.resolve(
            JSON.stringify([
              frame.data,
              frame.subject,
              frame.streamID,
              frame.streamSeq,
              render?.content,
            ])
          );
          return written.promise;
        },
      });
      if (directLink === undefined) throw new Error("no worker direct reply link");
      return "";
    case "direct-address":
      if (directLink === undefined) throw new Error("no worker direct reply link");
      return directLink.address();
    case "direct-received":
      return received.promise;
    case "direct-written":
      written.resolve();
      return "";
    case "direct-close": {
      const link = directLink;
      directLink = undefined;
      await link?.close();
      return "";
    }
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
  console.error(`[dbg wk-harness ${performance.now().toFixed(1)}] recv ${request.id} ${request.kind}`);
  let reply: WorkerReply;
  try {
    reply = { id: request.id, address: await answer(request) };
  } catch (error) {
    reply = { id: request.id, error: error instanceof Error ? error.message : String(error) };
  }
  console.error(`[dbg wk-harness ${performance.now().toFixed(1)}] reply ${JSON.stringify(reply)}`);
  port.postMessage(reply);
  console.error(`[dbg wk-harness ${performance.now().toFixed(1)}] posted ${request.id}`);
});
