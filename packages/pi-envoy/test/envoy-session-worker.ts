import { parentPort } from "node:worker_threads";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  createWorkerDirectReplyLink,
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
  setMainThreadAnswerMsForTests,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";

export type WorkerTask =
  | {
      readonly kind: "resolve" | "resolve-on-held-timers";
      readonly transcript: string;
      readonly sessionID: string;
    }
  | { readonly kind: "direct-start"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-address" | "direct-received" | "direct-written" | "direct-close" }
  | {
      readonly kind: "record";
      readonly sessionFile: string | undefined;
      readonly sessionID: string;
    }
  | { readonly kind: "answer-within"; readonly ms: number }
  | { readonly kind: "reset" };

export type WorkerRequest = { readonly id: number } & WorkerTask;

export type WorkerReply = { readonly id: number } & (
  | { readonly address: string }
  | { readonly error: string }
);

const instance = {};
let directLink: WorkerDirectReplyLink | undefined;
let received = Promise.withResolvers<string>();
let written = Promise.withResolvers<void>();

async function answer(request: WorkerRequest): Promise<string> {
  switch (request.kind) {
    case "resolve":
      return resolveEnvoySession(request.transcript, request.sessionID);
    case "resolve-on-held-timers": {
      const real = globalThis.setTimeout;
      const held: { readonly run: () => void; readonly ms: number | undefined }[] = [];
      globalThis.setTimeout = ((run: () => void, ms?: number) => {
        held.push({ run, ms });
      }) as unknown as typeof setTimeout;
      try {
        let settled = false;
        const resolving = resolveEnvoySession(request.transcript, request.sessionID).finally(() => {
          settled = true;
        });
        await turn();
        const settledBeforeTimer = settled;
        for (const timer of held) timer.run();
        const session = await resolving;
        return JSON.stringify({ asked: held.map(({ ms }) => ms), settledBeforeTimer, session });
      } finally {
        globalThis.setTimeout = real;
      }
    }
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
    case "answer-within":
      setMainThreadAnswerMsForTests(request.ms);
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
