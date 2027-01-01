import { appendFileSync, readFileSync } from "node:fs";
import path from "node:path";
import { parentPort } from "node:worker_threads";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  createWorkerDirectReplyLink,
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
  type WorkerDirectReplyLink,
} from "../src/envoy-session";
import { ENVOY_MESSAGE } from "../src/missed-messages";
import { SubagentInbox } from "../src/subagent-inbox";

export type WorkerTask =
  | { readonly kind: "resolve"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "asked-wait"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "direct-start"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "inbox-start"; readonly transcript: string; readonly sessionID: string }
  | { readonly kind: "model-ends"; readonly stopReason: string }
  | {
      readonly kind:
        | "direct-address"
        | "direct-received"
        | "direct-written"
        | "direct-written-close"
        | "direct-close"
        | "inbox-copies"
        | "inbox-close";
    }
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

const instance = {};
let directLink: WorkerDirectReplyLink | undefined;
let received = Promise.withResolvers<string>();
let written = Promise.withResolvers<void>();
let subagent: ReturnType<typeof startSubagent> | undefined;

function startSubagent(transcript: string, sessionID: string) {
  const entries: unknown[] = readFileSync(transcript, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line));
  const append = (entry: unknown): void => {
    entries.push(entry);
    appendFileSync(transcript, `${JSON.stringify(entry)}\n`);
  };
  const context = {
    cwd: path.dirname(transcript),
    hasUI: false,
    setInterval: () => undefined,
    setTimeout: () => undefined,
    ui: { notify: () => undefined },
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => transcript,
      ensureOnDisk: async () => undefined,
      flushSyncThenConfirm: async () => undefined,
      getEntries: () => entries,
    },
  } satisfies SessionContext;
  const copies: string[] = [];
  let open = true;
  const inbox: SubagentInbox = new SubagentInbox({
    context: () => context,
    open: () => open,
    send(content, details) {
      copies.push(typeof content === "string" ? content : JSON.stringify(content));
      const line = { customType: ENVOY_MESSAGE, content, details };
      append({ type: "custom_message", ...line });
      inbox.written({ role: "custom", ...line }, context);
    },
    notice: () => undefined,
    log: () => undefined,
  });
  const link = createWorkerDirectReplyLink(transcript, sessionID, {
    topics: new Map(),
    open: () => open,
    async deliver(_frame, render) {
      if (render?.subagentIdentity === undefined) {
        throw new Error("a direct message came without its identity");
      }
      const { mayBeRepeat } = render;
      await inbox.deliver(
        render.subagentIdentity,
        render.content,
        mayBeRepeat === undefined ? undefined : { mayBeRepeat }
      );
    },
  });
  if (link === undefined) throw new Error("no worker direct reply link");
  return {
    link,
    copies,
    modelEnds(stopReason: string): void {
      const message = { role: "assistant", stopReason, content: [] };
      append({ type: "message", message });
      inbox.written(message, context);
    },
    async close(): Promise<void> {
      open = false;
      await inbox.close();
      await link.close();
    },
  };
}

function startedSubagent(): ReturnType<typeof startSubagent> {
  if (subagent === undefined) throw new Error("no subagent runs on this worker thread");
  return subagent;
}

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
    case "direct-written-close":
      written.resolve();
      return answer({ ...request, kind: "direct-close" });
    case "direct-close": {
      const link = directLink;
      directLink = undefined;
      await link?.close();
      return "";
    }
    case "inbox-start":
      subagent = startSubagent(request.transcript, request.sessionID);
      directLink = subagent.link;
      return "";
    case "model-ends":
      startedSubagent().modelEnds(request.stopReason);
      return "";
    case "inbox-copies":
      return JSON.stringify(startedSubagent().copies);
    case "inbox-close":
      directLink = undefined;
      await startedSubagent().close();
      return "";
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
