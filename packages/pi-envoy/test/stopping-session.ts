#!/usr/bin/env bun
import type { PiApi } from "@legion/pi-shared/pi-types";
import type { connect } from "@nats-io/transport-node";
import { postmortem } from "@oh-my-pi/pi-utils";
import envoyExtension, { setNatsConnectForTests } from "../extensions/envoy";
import { type BranchEntry, createStandInHost, type EventHandler } from "./stand-in-host";

const {
  STOPPING_SESSION_ID = "",
  STOPPING_SESSION_MODE = "rpc",
  STOPPING_SESSION_ROLE = "",
  STOPPING_SESSION_TRANSCRIPT = "[]",
} = process.env;

function quietConnection() {
  const ended = Promise.withResolvers<void>();
  let closed = false;
  const close = async (): Promise<void> => {
    closed = true;
    ended.resolve();
  };
  const endsWith = (until: Promise<void>) => ({
    [Symbol.asyncIterator]: () => ({
      next: async (): Promise<IteratorResult<never>> => {
        await until;
        return { done: true, value: undefined };
      },
    }),
  });
  return {
    isClosed: () => closed,
    closed: () => ended.promise,
    close,
    drain: close,
    status: () => endsWith(ended.promise),
    flush: async (): Promise<void> => undefined,
    publish: (): void => undefined,
    subscribe: () => {
      const unsubscribed = Promise.withResolvers<void>();
      return {
        unsubscribe: () => unsubscribed.resolve(),
        ...endsWith(Promise.race([unsubscribed.promise, ended.promise])),
      };
    },
  };
}
setNatsConnectForTests((async () => quietConnection()) as unknown as typeof connect);

const { entries, handlers, pi, tools } = createStandInHost();
entries.push(...(JSON.parse(STOPPING_SESSION_TRANSCRIPT) as BranchEntry[]));
const notices: string[] = [];

const context = {
  cwd: process.cwd(),
  hasUI: true,
  agent: { kind: "main" as const },
  sessionManager: {
    getSessionId: () => STOPPING_SESSION_ID,
    getSessionName: () => undefined,
    getBranch: (): readonly unknown[] => entries,
    getEntries: (): readonly unknown[] => entries,
    getSessionFile: () => undefined,
    ensureOnDisk: async (): Promise<void> => undefined,
  },
  isIdle: () => true,
  setInterval: (): void => undefined,
  setTimeout: (callback: () => void): void => {
    setTimeout(callback, 0);
  },
  ui: {
    notify: (message: string, level: string) => {
      notices.push(`${level}: ${message}`);
    },
    onTerminalInput: () => () => undefined,
    getEditorText: () => "",
  },
};

function handlerFor(event: string): EventHandler {
  const handler = handlers.get(event);
  if (handler === undefined) throw new Error(`the extension registered no ${event} handler`);
  return handler;
}

await envoyExtension(pi as unknown as PiApi);
await handlerFor("session_start")({}, context);

let claim: string | undefined;
if (STOPPING_SESSION_ROLE !== "") {
  const roleTool = tools.find((tool) => tool.name === "envoy_role_set");
  if (roleTool === undefined) throw new Error("the extension registered no envoy_role_set");
  const result = await roleTool.execute(
    "stopping-session",
    { role: STOPPING_SESSION_ROLE },
    undefined,
    undefined,
    context
  );
  claim = result.content.map((part) => part.text).join("\n");
}

if (STOPPING_SESSION_MODE === "interactive") {
  postmortem.register("session-teardown", async () => {
    await handlerFor("session_shutdown")({}, context);
  });
}

process.stdout.write(`${JSON.stringify({ ready: true, entries, claim, notices })}\n`);
setInterval(() => undefined, 2 ** 30);
