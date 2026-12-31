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
// The custody entry: the session writes it once the listener hands it the task, before it hands the
// task's input to the host, and it holds the task's text, so a process that dies while the input waits
// in the host's queue does not lose the task.
const custodyEntry = "envoy-native-task-context";
const receiptWaitMs = 10_000;
const receiptReadMs = 100;
const taskIDPattern = /^agent-task-[a-f0-9]{64}$/;
const traceURL = process.env.ENVOY_URL;
const trace = (event: string, data: Record<string, unknown> = {}) => {
  if (traceURL === undefined) return;
  void fetch(new URL("/fixture/exact-trace", traceURL), {
    method: "POST", headers: { "content-type": "application/json" },
    body: JSON.stringify({ event, at: Date.now(), ...data }),
  }).catch(() => undefined);
};
const summary = (rows: readonly Row[] | undefined) => rows === undefined ? "unreadable" : rows.map((row) =>
  [row.type, row.customType, row.message?.role, row.message?.tag?.slice(11, 19), row.id, row.parentId, row.message?.stopReason]);

type Input = {
  readonly role?: string;
  readonly tag?: string;
  readonly provider?: string;
  readonly model?: string;
  readonly stopReason?: string;
};

type Custody = {
  readonly taskId?: unknown;
  readonly sessionId?: unknown;
  readonly sourceSession?: unknown;
  readonly message?: unknown;
};

type Row = {
  readonly id?: string;
  readonly parentId?: string | null;
  readonly type?: string;
  readonly customType?: string;
  readonly data?: Custody;
  readonly message?: Input;
};

type Send = NonNullable<PiApi["sendUserInput"]>;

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

// The model reads a task as this user turn: the session stores it, so every later request, a restart
// and a compaction keep it.
function taskText(source: string, message: string): string {
  return `Task from Envoy session ${source}\n\n${message}`;
}

function isTaskInput(row: Row, taskID: string): boolean {
  return row.type === "message" && row.message?.role === "user" && row.message.tag === taskID;
}

function custodyIn(rows: readonly Row[], session: string, taskID: string): number {
  return rows.findIndex((row) =>
    row.type === "custom" && row.customType === custodyEntry &&
    row.data?.taskId === taskID && row.data.sessionId === session
  );
}

// A receipt attests that the session holds the task's input after its custody entry, and that a model
// answered with that input among the answer's ancestors.
function hasTaskReply(rows: readonly Row[], taskID: string, session: string): boolean {
  const inputs = rows.flatMap((row, index) => isTaskInput(row, taskID) ? [index] : []);
  const custody = custodyIn(rows, session, taskID);
  const at = inputs[0];
  const input = at === undefined ? undefined : rows[at]?.id;
  if (inputs.length !== 1 || at === undefined || input === undefined || custody < 0 || custody > at) return false;
  const parents = new Map(rows.flatMap((row) => typeof row.id === "string" ? [[row.id, row.parentId ?? null] as const] : []));
  return rows.some((row) => {
    const answer = row.type === "message" ? row.message : undefined;
    if (answer?.role !== "assistant" || !answer.provider || !answer.model || !answer.stopReason ||
      answer.stopReason === "error" || answer.stopReason === "aborted") return false;
    for (let id = row.parentId ?? null; id !== null; id = parents.get(id) ?? null) {
      if (id === input) return true;
    }
    return false;
  });
}

function wakeOf(message: InboundMessage, session: string): string | undefined {
  if (message.subject !== TASK_SUBJECT_PREFIX + session || message.reply) return;
  try {
    const parsed = TaskWakeSchema.safeParse(JSON.parse(decoder.decode(message.data)));
    if (parsed.success) return parsed.data.task_id;
  } catch {}
}

type HeldTask = {
  readonly request: TaskClaimRequest;
  readonly journal: string;
  readonly fenced: () => boolean;
  readonly read: () => Promise<Row[] | undefined>;
  readonly why: () => unknown;
  // The latest offer this session claimed: a receipt must name it.
  frame?: TaskFrame;
  // The offer this session's receipt answered.
  confirmed?: string;
  // A model request carried the task's input.
  taken: boolean;
  settling?: Promise<void>;
};

type OpenSession = {
  readonly send: Send;
  readonly journal: string;
  readonly instance: string;
  readonly fenced: () => boolean;
  readonly read: () => Promise<Row[] | undefined>;
  readonly why: () => unknown;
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
  const pending = new Map<string, HeldTask>();
  const recorded = new Set<string>();
  const client = options.client;
  // The inputs this visit handed to the host. The host keeps a queued input until its run ends, across
  // a new connection, and drops it when the session changes, which also starts a new visit.
  let handedVisit: unknown;
  const handedInputs = new Set<string>();
  const handed = () => {
    const visit = options.visit();
    if (visit !== handedVisit) {
      handedVisit = visit;
      handedInputs.clear();
    }
    return handedInputs;
  };

  const release = (held: HeldTask) => {
    trace("release", { mine: pending.get(held.request.task_id) === held, why: held.why() });
    if (pending.get(held.request.task_id) === held) pending.delete(held.request.task_id);
  };

  // The inputs the host is running through its input hooks, by text. The host takes no session for an
  // input and stores it in the session selected when its hooks end, so the plugin's own hook ends a task
  // input whose session the host left meanwhile; the custody entry hands it over on the next visit.
  const handing = new Map<string, Set<HeldTask>>();
  const inSession = (held: HeldTask, context: SessionContext) => !held.fenced() &&
    context.sessionManager.getSessionId() === held.request.session_id &&
    context.sessionManager.getSessionFile() === held.journal;

  async function claim(held: HeldTask): Promise<TaskFrame | undefined> {
    if (client === undefined) return;
    try {
      const frame = await client.claimTask(held.request, held.fenced);
      trace("claimed", { offer: frame.offer_id, readOnly: frame.read_only, why: held.why() });
      if (held.fenced()) return;
      held.frame = frame;
      return frame;
    } catch (error) {
      trace("claim-failed", { error: String(error), why: held.why() });
      return undefined;
    }
  }

  async function confirm(held: HeldTask) {
    const taskID = held.request.task_id;
    // The sender's check can offer the task again while this receipt is on its way: then the receipt
    // goes again under the newer offer.
    trace("confirm", { frame: held.frame?.offer_id, confirmed: held.confirmed, why: held.why() });
    for (let frame = held.frame; client !== undefined && frame !== undefined && !held.fenced();) {
      if (held.confirmed === frame.offer_id) return;
      if (!recorded.has(taskID)) {
        recorded.add(taskID);
        options.note(frame);
      }
      try {
        await client.receiptTask({ ...held.request, offer_id: frame.offer_id, outcome: TASK_ACCEPTED }, held.fenced);
        held.confirmed = frame.offer_id;
        return;
      } catch (error) {
        trace("receipt-failed", { error: String(error) });
        if (held.frame === frame) return;
        frame = held.frame;
      }
    }
  }

  // Wait for the model's answer to the task, then confirm it. A wake during the wait queues another
  // wait, so a newer offer still gets its receipt.
  function settle(held: HeldTask): Promise<void> {
    const { task_id: taskID, session_id: session } = held.request;
    const wait = async () => {
      trace("settle-start", { frame: held.frame?.offer_id, why: held.why() });
      const deadline = performance.now() + receiptWaitMs;
      let rows: Row[] | undefined;
      do {
        rows = await held.read();
        if (held.fenced()) return trace("settle-fenced", { why: held.why() });
        if (rows !== undefined && hasTaskReply(rows, taskID, session)) return confirm(held);
        await setTimeout(receiptReadMs, undefined, { ref: false });
      } while (!held.fenced() && performance.now() < deadline);
      trace("settle-end", { fenced: held.fenced(), why: held.why(), rows: summary(rows) });
    };
    const settling = (held.settling ?? Promise.resolve()).then(wait).catch(() => undefined);
    held.settling = settling;
    void settling.then(() => {
      if (held.settling !== settling) return;
      held.settling = undefined;
      release(held);
    });
    return settling;
  }

  // Hand the task's input to the host, queued behind any run under way. A host that refuses it or
  // withdraws it leaves the custody entry, so the next wake or connection hands it over again.
  function deliver(held: HeldTask, open: OpenSession, text: string) {
    const key = `${held.journal}\0${held.request.task_id}`;
    const inputs = handed();
    if (inputs.has(key)) return;
    inputs.add(key);
    const undelivered = () => {
      inputs.delete(key);
      if (!held.taken) release(held);
    };
    const handingText = handing.get(text) ?? new Set<HeldTask>();
    handing.set(text, handingText);
    handingText.add(held);
    void open.send(text, {
      tag: held.request.task_id,
      expectedSessionId: held.request.session_id,
      deliverAs: "followUp",
      origin: "outside",
    }).finally(() => {
      handingText.delete(held);
      if (handingText.size === 0 && handing.get(text) === handingText) handing.delete(text);
    }).then((result) => {
      trace("delivered", { handled: result.handled, why: held.why() });
      if (result.handled !== "prompt") undelivered();
    }, (error) => {
      trace("deliver-threw", { error: String(error), why: held.why() });
      undelivered();
    });
  }

  function heldTask(open: OpenSession, session: string, taskID: string): HeldTask {
    return {
      request: { session_id: session, client_instance_id: open.instance, task_id: taskID, receive_key: options.receiveKey },
      journal: open.journal,
      fenced: open.fenced,
      read: open.read,
      why: open.why,
      taken: false,
    };
  }

  async function openSession(connection: SessionInbound, session: string): Promise<OpenSession | undefined> {
    const context = options.active(session);
    const send = options.pi.sendUserInput;
    const storage = context?.sessionManager.getStorage?.();
    if (context === undefined || send === undefined || storage === undefined || client === undefined) {
      trace("open-none", { context: context !== undefined, session });
      return;
    }
    const instance = options.instance();
    const visit = options.visit();
    const retired = () => options.active(session) !== context || options.instance() !== instance ||
      options.visit() !== visit || connection.isClosed();
    await context.sessionManager.ensureOnDisk();
    const journal = context.sessionManager.getSessionFile();
    if (retired() || !journal) {
      trace("open-retired", { journal: !!journal, active: options.active(session) === context,
        instance: options.instance() === instance, visit: options.visit() === visit, closed: connection.isClosed() });
      return;
    }
    return {
      send,
      journal,
      instance,
      why: () => ({
        active: options.active(session) === context, instance: options.instance() === instance,
        visit: options.visit() === visit, closed: connection.isClosed(),
        file: context.sessionManager.getSessionFile() === journal,
      }),
      fenced: () => retired() || context.sessionManager.getSessionFile() !== journal,
      read: async () => {
        try {
          return readRows(await storage.readText(journal), session);
        } catch {
          return undefined;
        }
      },
    };
  }

  function taskInContext(taskID: string, context: SessionContext): HeldTask | undefined {
    const task = pending.get(taskID);
    if (task === undefined || task.fenced() ||
      context.sessionManager.getSessionId() !== task.request.session_id ||
      context.sessionManager.getSessionFile() !== task.journal) return;
    return task;
  }

  if (client !== undefined) {
    // The host stores the task's text as the user turn, so no request needs it put back. A request
    // that carries it starts the wait for the model's answer.
    options.pi.on("context", async (event, context) => {
      if (pending.size === 0) return;
      for (const input of event.messages as readonly Input[]) {
        if (input?.role !== "user" || typeof input.tag !== "string") continue;
        const held = taskInContext(input.tag, context);
        const any = pending.get(input.tag);
        trace("context", { found: held !== undefined, taken: held?.taken, pending: any !== undefined,
          why: any?.why(), sid: context.sessionManager.getSessionId() === any?.request.session_id,
          file: context.sessionManager.getSessionFile() === any?.journal });
        if (held === undefined || held.taken) continue;
        held.taken = true;
        void settle(held);
      }
    });
    options.pi.on("input", async (event, context) => {
      const tasks = event.source === "extension" ? handing.get(event.text) : undefined;
      if (tasks !== undefined) trace("input-hook", { inSession: [...tasks].map((held) => inSession(held, context)) });
      if (tasks !== undefined && ![...tasks].some((held) => inSession(held, context))) return { handled: true };
    });
  }

  // The sender checked the task and the listener offered it again to a session that already holds it:
  // keep the receipt on that offer.
  async function takeOffer(held: HeldTask) {
    const taskID = held.request.task_id;
    const got = await claim(held);
    trace("take-offer", { claimed: got !== undefined, taken: held.taken, why: held.why() });
    if (got === undefined) return;
    if (!held.taken) {
      const rows = await held.read();
      held.taken = rows?.some((row) => isTaskInput(row, taskID)) === true;
    }
    if (held.taken) void settle(held);
  }

  async function receive(connection: SessionInbound, message: InboundMessage, session: string) {
    const taskID = wakeOf(message, session);
    if (taskID === undefined) return;
    const prior = pending.get(taskID);
    trace("wake", { prior: prior === undefined ? null : { why: prior.why(), taken: prior.taken, frame: prior.frame?.offer_id } });
    if (prior !== undefined && !prior.fenced()) return takeOffer(prior);
    const open = await openSession(connection, session);
    if (open === undefined) return;
    // A new connection may have taken the task while the session opened.
    const again = pending.get(taskID);
    if (again !== undefined && !again.fenced()) return takeOffer(again);
    const held = heldTask(open, session, taskID);
    pending.set(taskID, held);
    const rows = await held.read();
    trace("wake-rows", { rows: summary(rows), why: held.why() });
    if (rows === undefined || held.fenced()) return release(held);
    if (rows.some((row) => isTaskInput(row, taskID))) {
      // The session already holds the task's input: confirm its answer, and never run it again.
      held.taken = true;
      if (await claim(held) === undefined) return release(held);
      void settle(held);
      return;
    }
    const custody = rows[custodyIn(rows, session, taskID)]?.data;
    const frame = await claim(held);
    if (held.fenced()) return release(held);
    if (custody !== undefined) {
      // An earlier process or visit took the task, and its input never reached the host's history.
      if (typeof custody.sourceSession !== "string" || typeof custody.message !== "string") return release(held);
      deliver(held, open, taskText(custody.sourceSession, custody.message));
      return;
    }
    if (frame === undefined) return release(held);
    options.pi.appendEntry(custodyEntry, {
      taskId: taskID, sessionId: session, sourceSession: frame.source_session, message: frame.message,
    });
    deliver(held, open, taskText(frame.source_session, frame.message));
  }

  // A new process or connection hands over again each task the session took and never stored as a
  // user turn.
  async function resume(connection: SessionInbound, session: string) {
    const open = await openSession(connection, session);
    if (open === undefined) return;
    const rows = await open.read();
    trace("resume", { rows: summary(rows), why: open.why() });
    if (rows === undefined || open.fenced()) return;
    for (const row of rows) {
      const custody = row.type === "custom" && row.customType === custodyEntry ? row.data : undefined;
      const taskID = custody?.taskId;
      if (custody?.sessionId !== session || typeof taskID !== "string" || !taskIDPattern.test(taskID) ||
        typeof custody.sourceSession !== "string" || typeof custody.message !== "string" ||
        rows.some((each) => isTaskInput(each, taskID))) continue;
      const prior = pending.get(taskID);
      if (prior !== undefined && !prior.fenced()) continue;
      const held = heldTask(open, session, taskID);
      pending.set(taskID, held);
      deliver(held, open, taskText(custody.sourceSession, custody.message));
    }
  }

  return async function pumpTaskInbox(
    connection: SessionInbound,
    subscription: InboundSubscription,
    session: string
  ) {
    void resume(connection, session).catch(() => undefined);
    for await (const message of subscription) {
      void receive(connection, message, session).catch(() => undefined);
    }
  };
}
