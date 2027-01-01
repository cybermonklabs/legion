#!/usr/bin/env bun
import { appendFileSync } from "node:fs";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { plainTimers } from "../../src/session-timers";
import { type BranchEntry, createStandInHost, type EventHandler } from "../../test/stand-in-host";

const ROLE_CLAIM_ENTRY = "envoy-role-claim";

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly session?: string;
  readonly reason?: string;
  readonly roles?: readonly (string | null)[];
  readonly branch?: readonly BranchEntry[];
  readonly name?: string;
  readonly args?: Record<string, unknown>;
  readonly everyMs?: number;
}

const { ROLE_TAKEOVER_CWD, ROLE_TAKEOVER_CLIENT_LOG, ROLE_TAKEOVER_PLUGIN, ENVOY_HEARTBEAT_MS } =
  process.env;
const { default: envoyExtension }: typeof import("../../extensions/envoy") = await import(
  ROLE_TAKEOVER_PLUGIN ?? "../../extensions/envoy"
);
const cwd = ROLE_TAKEOVER_CWD ?? process.cwd();
const heartbeatMs = Number(ENVOY_HEARTBEAT_MS);

let sessionID = "";
let heartbeatPass: (() => void) | undefined;
let heartbeatTimer: Timer | undefined;
let ticking: Timer | undefined;

// The registry heartbeat runs on a plain timer (src/session-timers.ts) of the plugin this tree
// holds. The driver holds it and runs it only when asked, as it did the host's timer; the host's
// timers here run nothing, and the hand-back's one shares the heartbeat's cadence.
const runPlainInterval = plainTimers.setInterval;
const stopPlainInterval = plainTimers.clearInterval;
plainTimers.setInterval = (run: () => void, delayMs: number): Timer => {
  if (delayMs !== heartbeatMs) return runPlainInterval(run, delayMs);
  heartbeatPass = () => {
    run();
  };
  heartbeatTimer = runPlainInterval(() => undefined, delayMs);
  return heartbeatTimer;
};
plainTimers.clearInterval = (handle: Timer): void => {
  if (handle === heartbeatTimer) {
    heartbeatPass = undefined;
    heartbeatTimer = undefined;
  }
  stopPlainInterval(handle);
};
const { entries, handlers, messages, pi, tools, userMessages } = createStandInHost();
const journal: object[] = [];
const appendEntry = pi.appendEntry;
const entryHost: { appendEntry: typeof appendEntry } = pi;
entryHost.appendEntry = (customType, data) => {
  appendEntry(customType, data);
  journal.push({
    type: "custom",
    id: `entry-${journal.length}`,
    timestamp: new Date().toISOString(),
    customType,
    data,
  });
};

const sessionManager = {
  getSessionId: () => sessionID,
  getSessionName: () => undefined,
  getBranch: (): readonly unknown[] => journal,
  getEntries: (): readonly unknown[] => journal,
  getSessionFile: () => undefined,
  ensureOnDisk: async (): Promise<void> => undefined,
};

const context = {
  cwd,
  hasUI: true,
  agent: { kind: "main" as const },
  sessionManager,
  isIdle: () => true,
  hasPendingMessages: () => false,
  setInterval: () => undefined,
  setTimeout: (callback: () => void) => {
    setTimeout(callback, 0);
  },
  ui: {
    notify: (message: string, level: string) => {
      if (ROLE_TAKEOVER_CLIENT_LOG !== undefined) {
        appendFileSync(ROLE_TAKEOVER_CLIENT_LOG, `${level}: ${message}\n`);
      }
    },
    onTerminalInput: () => () => undefined,
    getEditorText: () => "",
  },
};

const recordCard = pi.sendMessage;
const host: { sendMessage: typeof recordCard } = pi;
host.sendMessage = (message, options) => {
  recordCard(message, options);
  queueMicrotask(() => {
    journal.push({
      ...message,
      type: "custom_message",
      id: `entry-${journal.length}`,
      timestamp: new Date().toISOString(),
    });
    void handlers.get("message_end")?.(
      { message: { role: "custom", ...message, timestamp: Date.now() } },
      context
    );
  });
};

await envoyExtension(pi as unknown as PiApi);

function setBranch(
  roles: readonly (string | null)[] | undefined,
  branch?: readonly BranchEntry[]
): void {
  if (roles === undefined && branch === undefined) return;
  entries.length = 0;
  journal.length = 0;
  if (branch !== undefined) {
    entries.push(...branch);
    journal.push(...branch);
    return;
  }
  for (const role of roles ?? []) {
    const entry: BranchEntry = { type: "custom", customType: ROLE_CLAIM_ENTRY, data: { role } };
    entries.push(entry);
    journal.push(entry);
  }
}

function handlerFor(event: string): EventHandler {
  const handler = handlers.get(event);
  if (handler === undefined) throw new Error(`the extension registered no ${event} handler`);
  return handler;
}

async function run(command: Command): Promise<Record<string, unknown>> {
  switch (command.op) {
    case "start": {
      sessionID = command.session ?? "";
      setBranch(command.roles ?? [], command.branch);
      await handlerFor("session_start")({}, context);
      return { session: sessionID };
    }
    case "switch": {
      await handlerFor("session_before_switch")({ reason: command.reason }, context);
      sessionID = command.session ?? sessionID;
      setBranch(command.roles);
      await handlerFor("session_switch")({ reason: command.reason }, context);
      return { session: sessionID };
    }
    case "tree": {
      sessionID = command.session ?? sessionID;
      setBranch(command.roles);
      await handlerFor("session_tree")({}, context);
      return { session: sessionID };
    }
    case "tool": {
      const tool = tools.find((candidate) => candidate.name === command.name);
      if (tool === undefined) throw new Error(`no tool named ${command.name}`);
      return {
        result: await tool.execute("smoke", command.args ?? {}, undefined, undefined, context),
      };
    }
    case "shutdown":
      await handlerFor("session_shutdown")({}, context);
      return { session: sessionID };
    case "heartbeat": {
      if (heartbeatPass === undefined) throw new Error("the extension armed no heartbeat yet");
      heartbeatPass();
      return { session: sessionID };
    }
    case "heartbeats": {
      if (heartbeatPass === undefined) throw new Error("the extension armed no heartbeat yet");
      if (ticking !== undefined) throw new Error("heartbeats are already ticking");
      const pass = heartbeatPass;
      ticking = setInterval(() => pass(), command.everyMs ?? heartbeatMs);
      return { session: sessionID };
    }
    case "heartbeats-stop": {
      if (ticking === undefined) throw new Error("no heartbeats are ticking");
      clearInterval(ticking);
      ticking = undefined;
      return { session: sessionID };
    }
    case "deliveries":
      return {
        deliveries: [...messages],
        turns: userMessages.map((turn) => turn.content),
      };
    case "entries":
      return { entries: [...entries] };
    default:
      throw new Error(`unknown op ${command.op}`);
  }
}

function answer(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

answer({ ready: true, pid: process.pid });
for await (const line of console) {
  const text = line.trim();
  if (text === "") continue;
  const command = JSON.parse(text) as Command;
  const id = command.id ?? "";
  try {
    answer({ id, ok: true, ...(await run(command)) });
  } catch (error) {
    answer({ id, ok: false, error: error instanceof Error ? error.message : String(error) });
  }
}
await Promise.race([handlerFor("session_shutdown")({}, context), Bun.sleep(10_000)]).catch(
  () => undefined
);
process.exit(0);
