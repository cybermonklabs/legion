import { jest } from "bun:test";
import { parentPort } from "node:worker_threads";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  createWorkerDirectReplyLink,
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";

export type WorkerTask =
  | { readonly kind: "resolve"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "asked-wait"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-start"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-address" | "direct-received" | "direct-written" | "direct-close" }
  | {
      readonly kind: "record";
      readonly sessionFile: string | undefined;
      readonly sessionID: string;
    }
  | {
      readonly kind: "clock-expire";
      readonly barrier: string;
      readonly transcript: string;
      readonly sessionID: string;
      readonly recorded: { readonly file: string | undefined; readonly id: string } | undefined;
    }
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
let clock:
  | {
      readonly ready: PromiseWithResolvers<void>;
      readonly done: PromiseWithResolvers<void>;
    }
  | undefined;

async function answer(request: WorkerRequest): Promise<string> {
  switch (request.kind) {
    case "resolve":
      return resolveEnvoySession(request.transcript, request.sessionID);
    case "asked-wait": {
      const real = globalThis.setTimeout;
      const asked: (number | undefined)[] = [];
      globalThis.setTimeout = ((run: () => void, ms?: number) => {
        asked.push(ms);
        return real(run, 0);
      }) as unknown as typeof setTimeout;
      try {
        await resolveEnvoySession(request.transcript, request.sessionID);
      } finally {
        globalThis.setTimeout = real;
      }
      return JSON.stringify(asked);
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
    case "clock-expire": {
      const barrier = new BroadcastChannel(request.barrier);
      const advancing = {
        ready: Promise.withResolvers<void>(),
        done: Promise.withResolvers<void>(),
      };
      clock = advancing;
      let complete = false;
      const finish = (): void => {
        complete = true;
      };
      try {
        resetEnvoySessionsForTests();
        if (request.recorded !== undefined) {
          recordEnvoySession({
            previousKey: undefined,
            sessionFile: request.recorded.file,
            sessionID: request.recorded.id,
            hostRoster: () => [],
            owner: instance,
          });
        }
        jest.useFakeTimers();
        const resolution = resolveEnvoySession(request.transcript, request.sessionID);
        void resolution.then(finish, finish);
        barrier.addEventListener("message", () => advancing.ready.resolve(), { once: true });
        barrier.postMessage("");
        await advancing.ready.promise;
        await turn();
        for (let elapsed = 0; !complete && elapsed < 2_000; elapsed++) {
          jest.advanceTimersByTime(1);
          await turn();
        }
        if (!complete) {
          throw new Error("The worker resolution did not settle within 2000 ms of virtual time");
        }
        return await resolution;
      } finally {
        barrier.close();
        clock = undefined;
        jest.useRealTimers();
        advancing.done.resolve();
      }
    }
    case "reset":
      try {
        clock?.ready.resolve();
        await clock?.done.promise;
        resetEnvoySessionsForTests();
        return "";
      } finally {
        jest.useRealTimers();
      }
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
