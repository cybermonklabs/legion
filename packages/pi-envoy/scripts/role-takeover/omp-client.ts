#!/usr/bin/env bun
import { appendFileSync } from "node:fs";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { createStandInHost, type EventHandler } from "../../test/stand-in-host";

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly session?: string;
  readonly reason?: string;
}

interface JournalRow {
  readonly id: string;
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: string;
  readonly [field: string]: unknown;
}

const { ROLE_TAKEOVER_CWD, ROLE_TAKEOVER_CLIENT_LOG, ROLE_TAKEOVER_PLUGIN } = process.env;
const { default: envoyExtension }: typeof import("../../extensions/envoy") = await import(
  ROLE_TAKEOVER_PLUGIN ?? "../../extensions/envoy"
);
const cwd = ROLE_TAKEOVER_CWD ?? process.cwd();

let sessionID = "";
const { handlers, messages, pi, userMessages } = createStandInHost();
const journal: JournalRow[] = [];

function append(type: string, fields: Readonly<Record<string, unknown>>): JournalRow {
  const row: JournalRow = {
    ...fields,
    type,
    id: crypto.randomUUID(),
    parentId: journal.at(-1)?.id ?? null,
    timestamp: new Date().toISOString(),
  };
  journal.push(row);
  return row;
}

const context = {
  cwd,
  hasUI: true,
  agent: { kind: "main" as const },
  sessionManager: {
    getSessionId: () => sessionID,
    getSessionName: () => undefined,
    getBranch: (): readonly unknown[] => [...journal],
    getEntries: (): readonly unknown[] => [...journal],
    getEntry: (id: string) => journal.find((row) => row.id === id),
    getLeafId: () => journal.at(-1)?.id ?? null,
    getSessionFile: () => undefined,
    ensureOnDisk: async (): Promise<void> => undefined,
    flushSyncThenConfirm: async (): Promise<void> => undefined,
  },
  isIdle: () => true,
  hasPendingMessages: () => false,
  withdrawsQueuedCards: true as const,
  withdrawQueued: () => ({ withdrawn: [], taken: [] }),
  setInterval: (callback: () => void, intervalMs: number) => {
    setInterval(callback, intervalMs);
  },
  setTimeout: (callback: () => void, delayMs: number) => {
    setTimeout(callback, delayMs);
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

const sendMessage: typeof pi.sendMessage = (message, options) => {
  pi.sendMessage(message, options);
  queueMicrotask(() => {
    const row = append("custom_message", { ...message });
    void handlers.get("message_end")?.(
      { message: { ...message, role: "custom", timestamp: Date.parse(row.timestamp) } },
      context
    );
  });
};

const sendUserInput: NonNullable<PiApi["sendUserInput"]> = async (text, options) => {
  const tag = options?.tag;
  const message = {
    role: "user",
    content: [{ type: "text", text }],
    timestamp: Date.now(),
    ...(tag === undefined ? {} : { tag }),
  };
  userMessages.push({ content: text, options });
  append("message", { message });
  await handlers.get("message_start")?.({ message }, context);
  await handlers.get("message_end")?.({ message }, context);
  return { handled: "prompt" };
};

await envoyExtension({
  ...pi,
  appendEntry: (customType: string, data: unknown) => void append("custom", { customType, data }),
  sendMessage,
  sendUserInput,
} as unknown as PiApi);

function handlerFor(event: string): EventHandler {
  const handler = handlers.get(event);
  if (handler === undefined) throw new Error(`the extension registered no ${event} handler`);
  return handler;
}

async function run(command: Command): Promise<Record<string, unknown>> {
  switch (command.op) {
    case "start":
      sessionID = command.session ?? "";
      await handlerFor("session_start")({}, context);
      return { session: sessionID };
    case "switch":
      await handlerFor("session_before_switch")({ reason: command.reason }, context);
      sessionID = command.session ?? sessionID;
      journal.length = 0;
      await handlerFor("session_switch")({ reason: command.reason }, context);
      return { session: sessionID };
    case "deliveries":
      return {
        deliveries: [...messages],
        turns: userMessages.map((turn) => turn.content),
      };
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
