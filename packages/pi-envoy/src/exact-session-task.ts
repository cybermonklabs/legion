import { setTimeout } from "node:timers/promises";
import {
  TASK_ACCEPTED,
  TASK_SUBJECT_PREFIX,
  type TaskClaimRequest,
  type TaskFrame,
  TaskWakeSchema,
} from "@legion/contracts";
import type { InboundMessage, InboundSubscription } from "@legion/envoy-client/inbound-connection";
import type { EnvoyClient } from "@legion/envoy-client/transport";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import type { SessionInbound } from "./session-inbound";

const decoder = new TextDecoder("utf-8", { fatal: true });
const contextEntry = "envoy-native-task-context";
const receiptWaitMs = 10_000;
const receiptReadMs = 100;

type Input = {
  readonly role?: string;
  readonly tag?: string;
  readonly content?: string | readonly { readonly type: string; readonly text?: string }[];
  readonly provider?: string;
  readonly model?: string;
  readonly stopReason?: string;
};

type Row = {
  readonly id?: string;
  readonly parentId?: string | null;
  readonly type?: string;
  readonly customType?: string;
  readonly data?: { readonly taskId?: string; readonly sessionId?: string };
  readonly message?: Input;
};

function readRows(journal: string, session: string): Row[] | undefined {
  if (!journal.endsWith("\n")) return;
  const rows = journal.trimEnd().split("\n").map((line) => JSON.parse(line) as Row);
  const seen = new Set<string>();
  let sessionSeen = false;
  for (const row of rows) {
    if (row === null || typeof row !== "object" || typeof row.type !== "string") return;
    if (row.type === "session") {
      if (sessionSeen || row.id !== session) return;
      sessionSeen = true;
      continue;
    }
    if (row.id === undefined) continue;
    if (!sessionSeen || typeof row.id !== "string" || !row.id || seen.has(row.id) ||
      (row.parentId !== null && (typeof row.parentId !== "string" || !seen.has(row.parentId)))) return;
    seen.add(row.id);
  }
  if (sessionSeen) return rows;
}

function taggedRows(rows: readonly Row[], taskID: string): number {
  return rows.filter((row) => row.type === "message" && row.message?.tag === taskID).length;
}

function foreignMarker(row: Row, session: string): boolean {
  return row.type === "custom" && row.customType === contextEntry && row.data?.sessionId !== session;
}

function beginsNewTask(rows: readonly Row[], taskID: string, session: string, leaf: string | null): boolean {
  if (taggedRows(rows, taskID) !== 0) return false;
  const byID = new Map(rows.flatMap((row) => row.id === undefined ? [] : [[row.id, row] as const]));
  while (leaf !== null) {
    const row = byID.get(leaf);
    if (row === undefined || foreignMarker(row, session)) return false;
    leaf = row.parentId ?? null;
  }
  return true;
}

function taskInput(input: Input | undefined, taskID: string): boolean {
  return input?.role === "user" && input.tag === taskID &&
    (input.content === taskID || (Array.isArray(input.content) && input.content.length === 1 &&
      input.content[0]?.type === "text" && input.content[0].text === taskID));
}

function hasTaskReply(rows: readonly Row[], taskID: string, session: string): boolean {
  if (taggedRows(rows, taskID) !== 1) return false;
  const marked = new Set<string>();
  const taskTurn = new Set<string>();
  const foreign = new Set<string>();
  for (const row of rows) {
    if (typeof row.id !== "string") continue;
    const parent = row.parentId ?? "";
    if (foreign.has(parent) || foreignMarker(row, session)) {
      foreign.add(row.id);
      continue;
    }
    const input = row.type === "message" ? row.message : undefined;
    if (input?.role === "user") {
      if (taskInput(input, taskID) && marked.has(parent)) taskTurn.add(row.id);
      continue;
    }
    if (
      marked.has(parent) ||
      (row.type === "custom" && row.customType === contextEntry &&
        row.data?.taskId === taskID && row.data.sessionId === session)
    ) marked.add(row.id);
    if (!taskTurn.has(parent)) continue;
    if (input?.role === "assistant" && input.provider && input.model && input.stopReason &&
      input.stopReason !== "error" && input.stopReason !== "aborted") {
      return true;
    }
    taskTurn.add(row.id);
  }
  return false;
}

function wakeOf(message: InboundMessage, session: string): string | undefined {
  if (message.subject !== TASK_SUBJECT_PREFIX + session || message.reply) return;
  try {
    const parsed = TaskWakeSchema.safeParse(JSON.parse(decoder.decode(message.data)));
    if (parsed.success) return parsed.data.task_id;
  } catch {}
}

type PendingTask = {
  readonly request: TaskClaimRequest;
  readonly journal: string;
  readonly fenced: () => boolean;
  readonly read: () => Promise<Row[] | undefined>;
  inputSeen: boolean;
  claiming?: Promise<TaskFrame>;
  modelStarted: boolean;
};

export function exactSessionTaskInbox(options: {
  readonly pi: PiApi;
  readonly client: EnvoyClient | undefined;
  readonly active: (session: string) => SessionContext | undefined;
  readonly instance: () => string;
  readonly visit: () => unknown;
  readonly receiveKey: string;
  readonly note: (task: TaskFrame) => void;
}) {
  const pending = new Map<string, PendingTask>();
  const recorded = new Set<string>();
  const client = options.client;

  async function settle(task: TaskFrame, held: PendingTask) {
    if (client === undefined) return;
    const { task_id: taskID, session_id: session } = held.request;
    const deadline = performance.now() + receiptWaitMs;
    do {
      const rows = await held.read();
      if (held.fenced()) return;
      if (rows !== undefined && hasTaskReply(rows, taskID, session)) {
        if (!recorded.has(taskID)) {
          recorded.add(taskID);
          options.note(task);
        }
        await client.receiptTask({ ...held.request, offer_id: task.offer_id, outcome: TASK_ACCEPTED }, held.fenced);
        return;
      }
      if (task.read_only) return;
      await setTimeout(receiptReadMs, undefined, { ref: false });
    } while (!held.fenced() && performance.now() < deadline);
  }

  function taskInContext(taskID: string, context: SessionContext): PendingTask | undefined {
    const task = pending.get(taskID);
    if (task === undefined || task.fenced() ||
      context.sessionManager.getSessionId() !== task.request.session_id ||
      context.sessionManager.getSessionFile() !== task.journal) return;
    return task;
  }

  if (client !== undefined) {
    options.pi.on("input", async (event, context) => {
      if (event.source !== "extension") return;
      const task = taskInContext(event.text, context);
      if (task !== undefined) task.inputSeen = true;
    });
    options.pi.on("context", async (event, context) => {
      const session = context.sessionManager.getSessionId();
      if (!session) return;
      const inputs = event.messages as readonly Input[];
      const index = inputs.findLastIndex((input) => input?.role === "user");
      const input = inputs[index];
      const taskID = input?.tag;
      if (!taskID || !taskInput(input, taskID)) return;
      const held = taskInContext(taskID, context);
      if (held?.inputSeen !== true || held.modelStarted) return;
      const leaf = context.sessionManager.getLeafId?.();
      if (leaf === undefined) return;
      const rows = await held.read();
      const stillHere = () => taskInContext(taskID, context) === held &&
        context.sessionManager.getLeafId?.() === leaf;
      if (rows === undefined || !stillHere() || !beginsNewTask(rows, taskID, session, leaf)) return;
      held.claiming ??= client.claimTask(held.request, held.fenced);
      const task = await held.claiming;
      if (task.read_only || held.modelStarted || !stillHere()) return;
      options.pi.appendEntry(contextEntry, { taskId: taskID, sessionId: session });
      held.modelStarted = true;
      void settle(task, held).catch(() => undefined);
      const messages = [...event.messages];
      messages[index] = { ...input, content: [{ type: "text", text: `Task from Envoy session ${task.source_session}\n\n${task.message}` }] };
      return { messages };
    });
  }

  async function receive(connection: SessionInbound, message: InboundMessage, session: string) {
    const taskID = wakeOf(message, session);
    const context = options.active(session);
    const send = options.pi.sendUserInput;
    const storage = context?.sessionManager.getStorage?.();
    if (taskID === undefined || context === undefined || send === undefined || storage === undefined || client === undefined) return;
    const instance = options.instance();
    const visit = options.visit();
    const retired = () => options.active(session) !== context || options.instance() !== instance ||
      options.visit() !== visit || connection.isClosed();
    await context.sessionManager.ensureOnDisk();
    const journal = context.sessionManager.getSessionFile();
    if (retired() || !journal) return;
    const fenced = () => retired() || context.sessionManager.getSessionFile() !== journal;
    const prior = pending.get(taskID);
    if (prior !== undefined && !prior.fenced()) return;
    const held: PendingTask = {
      request: { session_id: session, client_instance_id: instance, task_id: taskID, receive_key: options.receiveKey },
      journal,
      fenced,
      read: async () => {
        try {
          return readRows(await storage.readText(journal), session);
        } catch {
          return undefined;
        }
      },
      inputSeen: false,
      modelStarted: false,
    };
    pending.set(taskID, held);
    void setTimeout(receiptWaitMs, undefined, { ref: false }).then(() => {
      if (pending.get(taskID) === held) pending.delete(taskID);
    });
    const rows = await held.read();
    if (rows === undefined || fenced()) return;
    if (hasTaskReply(rows, taskID, session)) {
      const task = await client.claimTask(held.request, fenced);
      if (!fenced()) await settle(task, held);
    } else if (taggedRows(rows, taskID) === 0) {
      await send(taskID, { tag: taskID, expectedSessionId: session, deliverAs: "followUp", origin: "outside" });
    }
  }

  return async function pumpTaskInbox(
    connection: SessionInbound,
    subscription: InboundSubscription,
    session: string
  ) {
    for await (const message of subscription) {
      void receive(connection, message, session).catch(() => undefined);
    }
  };
}
