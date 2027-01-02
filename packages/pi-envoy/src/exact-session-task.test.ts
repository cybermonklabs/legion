import { expect, test } from "bun:test";
import {
  TASK_ACCEPTED,
  TASK_CLAIM_PATH,
  TASK_MODE,
  TASK_RECEIPT_PATH,
  TASK_SUBJECT_PREFIX,
} from "@legion/contracts";
import type { InboundMessage, InboundSubscription } from "@legion/envoy-client/inbound-connection";
import { createEnvoyClient, type EnvoyClient } from "@legion/envoy-client/transport";
import type { PiApi, PiEventContract, SessionContext } from "@legion/pi-shared/pi-types";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { exactSessionTaskInbox } from "./exact-session-task";
import type { SessionInbound } from "./session-inbound";

const sender = "ses_task_sender";
const recipient = "ses_task_recipient";
const instance = "recipient-instance";
const taskID = `agent-task-${"1".repeat(64)}`;
const message = "Read the current proposal.";
const receiveKey = "2".repeat(64);
const journalPath = "/fixture/recipient.jsonl";
// What the recipient's model must read for this task, in every request of its conversation.
const taskText = "Task from Envoy session ses_task_sender\n\nRead the current proposal.";
const custodyType = "envoy-native-task-context";

type HostMessage = {
  readonly role: "user" | "assistant" | "toolResult";
  readonly tag?: string;
  readonly content: string | readonly { readonly type: string; readonly text?: string }[];
  readonly provider?: string;
  readonly model?: string;
  readonly stopReason?: string;
};
type Entry =
  | { readonly type: "message"; readonly id: string; readonly parentId: string | null; readonly message: HostMessage }
  | {
    readonly type: "custom";
    readonly id: string;
    readonly parentId: string | null;
    readonly customType: string;
    readonly data: unknown;
  };
type NewEntry =
  | { readonly type: "message"; readonly parentId?: string | null; readonly message: HostMessage }
  | { readonly type: "custom"; readonly parentId?: string | null; readonly customType: string; readonly data: unknown };
type ContextHook = (
  event: PiEventContract["context"]["event"],
  context: SessionContext
) => Promise<PiEventContract["context"]["result"] | undefined>;
type InputHook = (event: PiEventContract["input"]["event"], context: SessionContext) => Promise<unknown>;

function textOf(message: HostMessage | undefined): string | undefined {
  if (message === undefined) return undefined;
  if (typeof message.content === "string") return message.content;
  return message.content.filter((part) => part.type === "text").map((part) => part.text ?? "").join("");
}

/**
 * A stand-in for the Oh My Pi host, as far as the task inbox uses it: each model request passes the
 * stored conversation through every `context` hook and uses the result for that one request only;
 * `sendUserInput` takes no session (the host's options are `deliverAs`, `tag` and `origin`), runs the
 * `input` hooks in order, ends at a hook that handles the input, then queues the input while a run is
 * under way or starts a turn in the session selected at that moment; the user row of a turn is stored
 * once its first model request is under way.
 */
class Host {
  entries: Entry[] = [];
  readonly requests: (readonly HostMessage[])[] = [];
  readonly sent: { readonly text: string; readonly tag?: string }[] = [];
  // How the host handled each input it was sent.
  readonly results: string[] = [];
  readonly contextHooks: ContextHook[] = [];
  readonly inputHooks: InputHook[] = [];
  readonly answers: ("tool" | "stop")[] = [];
  busy = false;
  reads = 0;
  // A new value each time the host selects a session, as the plugin's visit.
  visits = 1;
  // Reads past this count fail, as a journal the host can no longer read.
  readableReads = Number.POSITIVE_INFINITY;
  // Each `ensureOnDisk` call waits for the next of these gates, while any remain.
  readonly diskGates: Promise<void>[] = [];
  diskCalls = 0;
  // While the host finishes selecting a session, a turn it starts runs without storing its user row,
  // as the pinned host does between leaving its agent and joining it again in `switchSession`.
  selecting = false;
  #leaf: string | null = null;
  #next = 0;
  #queue: { readonly text: string; readonly tag?: string }[] = [];
  #running: Promise<void> = Promise.resolve();
  readonly #sessions = new Map<string, { readonly file: string; readonly entries: Entry[]; readonly leaf: string | null }>();

  constructor(public session = recipient, public file = journalPath) {}

  // The host selects another session, as a new or resumed session does; each session keeps its rows.
  // With `selecting`, the host has not finished the switch until `selected()`.
  switchTo(session: string, file: string, selecting = false): void {
    this.#sessions.set(this.session, { file: this.file, entries: this.entries, leaf: this.#leaf });
    const next = this.#sessions.get(session);
    this.session = session;
    this.file = file;
    this.entries = next?.entries ?? [];
    this.#leaf = next?.leaf ?? null;
    this.visits += 1;
    this.selecting = selecting;
  }

  selected(): void {
    this.selecting = false;
  }

  append(entry: NewEntry): string {
    const id = `entry-${++this.#next}`;
    this.entries.push({ ...entry, id, parentId: entry.parentId === undefined ? this.#leaf : entry.parentId } as Entry);
    this.#leaf = id;
    return id;
  }

  journal(): string {
    return [{ type: "session", id: this.session }, ...this.entries].map((row) => `${JSON.stringify(row)}\n`).join("");
  }

  readonly context = {
    sessionManager: {
      getSessionId: () => this.session,
      getSessionFile: () => this.file,
      getLeafId: () => this.#leaf,
      ensureOnDisk: async () => {
        this.diskCalls += 1;
        await this.diskGates.shift();
      },
      getStorage: () => ({
        readText: async (path: string) => {
          this.reads += 1;
          if (this.reads > this.readableReads || path !== this.file) throw new Error("the journal read failed");
          return this.journal();
        },
      }),
    },
  } as unknown as SessionContext;

  readonly pi = {
    on: (name: string, handler: ContextHook | InputHook) => {
      if (name === "context") this.contextHooks.push(handler as ContextHook);
      if (name === "input") this.inputHooks.push(handler as InputHook);
    },
    appendEntry: (customType: string, data: unknown) => {
      this.append({ type: "custom", customType, data });
    },
    sendUserInput: async (text: string, options: { readonly tag?: string }) => {
      this.sent.push({ text, tag: options.tag });
      const handled = await this.#submit(text, options.tag);
      this.results.push(handled);
      return { handled };
    },
  } as unknown as PiApi;

  async #submit(text: string, tag: string | undefined): Promise<"prompt" | "command"> {
    for (const hook of this.inputHooks) {
      const result = await hook({ text, source: "extension" }, this.context) as { readonly handled?: boolean } | undefined;
      if (result?.handled === true) return "command";
    }
    if (this.busy) {
      this.#queue.push({ text, tag });
      return "prompt";
    }
    await this.#serially(() => this.#turn({ text, tag }));
    return "prompt";
  }

  startBusyRun(): void {
    this.busy = true;
  }

  async finishBusyRun(): Promise<void> {
    this.append({ type: "message", message: { role: "assistant", provider: "stand-in", model: "fixture", stopReason: "stop", content: [{ type: "text", text: "Busy work done." }] } });
    this.busy = false;
    while (this.#queue.length > 0) {
      const input = this.#queue.shift();
      if (input !== undefined) await this.#serially(() => this.#turn(input));
    }
  }

  async prompt(text: string): Promise<void> {
    await this.#serially(() => this.#turn({ text }));
  }

  #serially(run: () => Promise<void>): Promise<void> {
    const next = this.#running.then(run);
    this.#running = next.catch(() => undefined);
    return next;
  }

  #branch(): HostMessage[] {
    const byID = new Map(this.entries.map((entry) => [entry.id, entry]));
    const messages: HostMessage[] = [];
    for (let id = this.#leaf; id !== null;) {
      const entry = byID.get(id);
      if (entry === undefined) break;
      if (entry.type === "message") messages.unshift(entry.message);
      id = entry.parentId;
    }
    return messages;
  }

  async #turn(input: { readonly text: string; readonly tag?: string }): Promise<void> {
    let unstored: HostMessage | undefined = {
      role: "user",
      content: input.text,
      ...(input.tag === undefined ? {} : { tag: input.tag }),
    };
    for (;;) {
      let view: readonly HostMessage[] = [...this.#branch(), ...(unstored === undefined ? [] : [unstored])];
      for (const hook of this.contextHooks) {
        const result = await hook({ messages: view } as PiEventContract["context"]["event"], this.context);
        if (result?.messages !== undefined) view = result.messages as readonly HostMessage[];
      }
      this.requests.push(view);
      if (unstored !== undefined) {
        if (!this.selecting) this.append({ type: "message", message: unstored });
        unstored = undefined;
      }
      const answer = this.answers.shift() ?? "stop";
      this.append({
        type: "message",
        message: {
          role: "assistant", provider: "stand-in", model: "fixture",
          stopReason: answer === "tool" ? "toolUse" : "stop",
          content: [{ type: "text", text: answer === "tool" ? "Reading the inbox first." : "Task observed." }],
        },
      });
      if (answer === "stop") return;
      this.append({ type: "message", message: { role: "toolResult", content: [{ type: "text", text: "The inbox." }] } });
    }
  }
}

function lastUserText(request: readonly HostMessage[]): string | undefined {
  return textOf(request.findLast((entry) => entry.role === "user"));
}

/**
 * A stand-in for the listener's task routes, as far as the recipient sees them: the sender's request
 * serves the task's body for `offerMs` after each wake, a claim after that window or a second claim of
 * one offer is refused, and a receipt must name the offer the recipient claimed. `onClaim` runs as a
 * claim succeeds.
 */
type ListenerStandIn = {
  readonly client: EnvoyClient;
  readonly calls: { readonly route: string; readonly offer?: string }[];
  readonly answered: () => boolean;
  readonly offer: () => string;
};

function listener(offerMs = 12_000, onClaim = () => {}): ListenerStandIn {
  const calls: { readonly route: string; readonly offer?: string }[] = [];
  let offers = 0;
  let offer = "";
  let wokenAt = 0;
  let claimed = false;
  let answered = false;
  const refuse = (error: string) => Response.json({ error }, { status: 409 });
  const client = createEnvoyClient({
    baseUrl: "http://listener.test",
    retry: false,
    fetch: async (input, init) => {
      const route = new URL(String(input)).pathname;
      const body = JSON.parse(String(init?.body)) as Record<string, string>;
      calls.push({ route, ...(body.offer_id === undefined ? {} : { offer: body.offer_id }) });
      expect(body).toMatchObject({ session_id: recipient, client_instance_id: instance, task_id: taskID, receive_key: receiveKey });
      if (route === TASK_CLAIM_PATH) {
        if (claimed || performance.now() - wokenAt > offerMs) return refuse("the native task offer was already claimed or expired");
        claimed = true;
        onClaim();
        return Response.json({
          source_session: sender, target_session: recipient, call_id: "the-original-call", message,
          delivery: TASK_MODE, task_id: taskID, offer_id: offer, instance, read_only: offers > 1,
        });
      }
      if (route !== TASK_RECEIPT_PATH) throw new Error(`unexpected listener request ${route}`);
      expect(body.outcome).toBe(TASK_ACCEPTED);
      if (!claimed || body.offer_id !== offer) return refuse("the native task has no matching claim for this receipt");
      answered = true;
      return Response.json({ delivery: TASK_MODE, recipient, task_id: taskID });
    },
  });
  return {
    client,
    calls,
    answered: () => answered,
    // The sender's call, or its later check, offers the task again under a new offer and wakes the recipient.
    offer(): string {
      offers += 1;
      offer = `offer-${offers}`;
      wokenAt = performance.now();
      claimed = false;
      return offer;
    },
  };
}

function wakes() {
  const queued: InboundMessage[] = [];
  let notify: (() => void) | undefined;
  const subscription = {
    async *[Symbol.asyncIterator]() {
      for (;;) {
        const next = queued.shift();
        if (next !== undefined) {
          yield next;
          continue;
        }
        const arrived = Promise.withResolvers<void>();
        notify = arrived.resolve;
        await arrived.promise;
      }
    },
  } as unknown as InboundSubscription;
  return {
    subscription,
    wake(task = taskID, session = recipient) {
      queued.push({
        subject: TASK_SUBJECT_PREFIX + session,
        data: new TextEncoder().encode(JSON.stringify({ task_id: task })),
      } as InboundMessage);
      notify?.();
    },
  };
}

function inbox(host: Host, routes: ListenerStandIn, active: () => SessionContext | undefined = () => host.context) {
  const notes: string[] = [];
  const pump = exactSessionTaskInbox({
    pi: host.pi, client: routes.client,
    active: (id) => (id === recipient ? active() : undefined),
    instance: () => instance, visit: () => host.visits, receiveKey,
    note: (task) => notes.push(task.message),
  });
  // Each connection of the session pumps its own wakes.
  const connect = () => {
    const inbound = wakes();
    void pump({ isClosed: () => false } as SessionInbound, inbound.subscription, recipient);
    return inbound.wake;
  };
  return { notes, wake: connect(), connect };
}

test("every model request of the conversation carries the task's text, not its id", async () => {
  const host = new Host();
  host.answers.push("tool", "stop");
  const routes = listener();
  const { notes, wake } = inbox(host, routes);
  routes.offer();
  wake();
  await until("the task's answering turn to end", () => host.requests.length === 2 || undefined);
  expect(host.requests.map(lastUserText)).toEqual([taskText, taskText]);
  await host.prompt("A later turn of the same conversation.");
  expect(host.requests).toHaveLength(3);
  expect(host.requests[2]?.filter((entry) => entry.role === "user").map(textOf)).toEqual([
    taskText, "A later turn of the same conversation.",
  ]);
  await until("the receipt after the model's answer", routes.answered);
  expect(routes.calls).toEqual([{ route: TASK_CLAIM_PATH }, { route: TASK_RECEIPT_PATH, offer: "offer-1" }]);
  expect(notes).toEqual([message]);
});

test("a recipient busy past the receipt window still gives its model the task's text", async () => {
  const host = new Host();
  const routes = listener();
  const { notes, wake } = inbox(host, routes);
  host.startBusyRun();
  routes.offer();
  wake();
  await until("the task's input to reach the busy host", () => host.sent.length === 1 || undefined);
  await span(12_500, "the recipient stays busy past the plugin's 10 s receipt window and the listener's 12 s offer");
  expect(host.requests).toHaveLength(0);
  // The sender checks its task: the listener offers it again and wakes the recipient.
  routes.offer();
  wake();
  await until("the recipient to take the new offer", () =>
    routes.calls.filter((call) => call.route === TASK_CLAIM_PATH).length === 2 || undefined
  );
  await host.finishBusyRun();
  await until("the task's turn", () => host.requests.length === 1 || undefined);
  expect(host.requests.map(lastUserText)).toEqual([taskText]);
  expect(host.requests.flat().some((entry) => textOf(entry) === taskID)).toBe(false);
  await until("the receipt after the model's answer", routes.answered);
  expect(routes.calls.at(-1)).toEqual({ route: TASK_RECEIPT_PATH, offer: "offer-2" });
  expect(host.sent).toEqual([{ text: taskText, tag: taskID }]);
  expect(notes).toEqual([message]);
}, 50_000);

test("a task the session took before a restart reaches its model after the restart", async () => {
  const host = new Host();
  host.append({ type: "message", message: { role: "user", content: "Earlier work." } });
  host.append({ type: "message", message: { role: "assistant", provider: "stand-in", model: "fixture", stopReason: "stop", content: [{ type: "text", text: "Done." }] } });
  // The earlier process took the task, then died while its input waited in the host's queue.
  host.append({
    type: "custom", customType: custodyType,
    data: { taskId: taskID, sessionId: recipient, sourceSession: sender, message },
  });
  const routes = listener();
  const { notes, wake } = inbox(host, routes);
  await until("the task's turn after the restart", () => host.requests.length === 1 || undefined);
  expect(host.requests.map(lastUserText)).toEqual([taskText]);
  expect(routes.calls).toEqual([]);
  // The sender checks its task: the listener offers it again to the restarted registration.
  routes.offer();
  wake();
  await until("the receipt for the task the restarted session answered", routes.answered);
  expect(routes.calls).toEqual([{ route: TASK_CLAIM_PATH }, { route: TASK_RECEIPT_PATH, offer: "offer-1" }]);
  expect(host.sent).toEqual([{ text: taskText, tag: taskID }]);
  expect(notes).toEqual([message]);
});

test("a wake while the session hands over a task it took before still claims the new offer", async () => {
  const host = new Host();
  host.append({
    type: "custom", customType: custodyType,
    data: { taskId: taskID, sessionId: recipient, sourceSession: sender, message },
  });
  // The host is busy, so the input the session hands over waits in its queue.
  host.startBusyRun();
  const handing = Promise.withResolvers<void>();
  const woken = Promise.withResolvers<void>();
  host.diskGates.push(handing.promise, woken.promise);
  const routes = listener();
  const { notes, wake } = inbox(host, routes);
  routes.offer();
  wake();
  await until("the hand-over and the wake to open the session", () => host.diskCalls === 2 || undefined);
  // The hand-over takes the task before the wake looks for it again.
  handing.resolve();
  await until("the session to hand the task it took to the host", () => host.sent.length === 1 || undefined);
  woken.resolve();
  await until("the recipient to claim the new offer", () => routes.calls.length === 1 || undefined);
  await host.finishBusyRun();
  await until("the receipt after the model's answer", routes.answered);
  expect(routes.calls).toEqual([{ route: TASK_CLAIM_PATH }, { route: TASK_RECEIPT_PATH, offer: "offer-1" }]);
  expect(host.requests.map(lastUserText)).toEqual([taskText]);
  expect(host.sent).toEqual([{ text: taskText, tag: taskID }]);
  expect(notes).toEqual([message]);
}, 50_000);

test("a task input the host holds across a session switch never enters the other session", async () => {
  const host = new Host();
  const hold = Promise.withResolvers<void>();
  let held = 0;
  // Another extension's input hook, which runs before the plugin's, awaits while the host selects
  // another session.
  host.pi.on("input", async (event) => {
    if (event.text !== taskText) return;
    held += 1;
    await hold.promise;
  });
  const routes = listener();
  const { notes, wake, connect } = inbox(host, routes, () => (host.session === recipient ? host.context : undefined));
  routes.offer();
  wake();
  await until("the other hook to hold the task's input", () => held === 1 || undefined);
  host.switchTo("ses_switched", "/fixture/switched.jsonl");
  hold.resolve();
  await until("the host to finish with the held input", () => host.results.length === 1 || undefined);
  expect(host.entries, "the rows of the session the host switched to").toEqual([]);
  expect(host.requests, "the model requests of the session the host switched to").toEqual([]);
  expect(host.results).toEqual(["command"]);
  // Back in the task's session, the host is still finishing the switch: a turn it started now would
  // never store the task's input. The session's next connection waits for the listener's next offer.
  host.switchTo(recipient, journalPath, true);
  const read = host.reads;
  const again = connect();
  await until("the new connection to read the task's session", () => host.reads > read || undefined);
  // The connection acts on what it read before the host ends the switch.
  await new Promise<void>((resolve) => setImmediate(resolve));
  host.selected();
  // The sender checks its task: the listener offers it again.
  routes.offer();
  again();
  await until("the receipt for the task its session answered", routes.answered);
  expect(routes.calls).toEqual([
    { route: TASK_CLAIM_PATH }, { route: TASK_CLAIM_PATH }, { route: TASK_RECEIPT_PATH, offer: "offer-2" },
  ]);
  expect(host.requests.map(lastUserText)).toEqual([taskText]);
  expect(host.entries.filter((entry) => entry.type === "message" && entry.message.tag === taskID),
    "the task's stored input in its own session").toHaveLength(1);
  expect(host.sent).toEqual([{ text: taskText, tag: taskID }, { text: taskText, tag: taskID }]);
  expect(notes).toEqual([message]);
}, 50_000);

test("a wake for another session neither claims nor sends", async () => {
  const turnedAway = new Host("ses_turned_away").context;
  for (const [label, active, woken] of [
    ["no active session", () => undefined, recipient],
    ["another session is active", () => turnedAway, recipient],
    ["the wake names another session", undefined, "ses_turned_away"],
  ] as const) {
    const host = new Host();
    const routes = listener();
    const { wake } = inbox(host, routes, active);
    routes.offer();
    wake(taskID, woken);
    await span(300, `${label}: a wake handled in time would have claimed within this span`);
    expect(routes.calls, label).toEqual([]);
    expect(host.sent, label).toEqual([]);
  }
});

test("a journal that does not show the task's answer in this session sends no receipt", async () => {
  const custody = { type: "custom", customType: custodyType, data: { taskId: taskID, sessionId: recipient, sourceSession: sender, message } };
  const foreign = { ...custody, data: { ...custody.data, sessionId: "ses_turned_away" } };
  const input = { type: "message", message: { role: "user", tag: taskID, content: taskText } };
  const answer = { type: "message", message: { role: "assistant", provider: "stand-in", model: "fixture", stopReason: "stop", content: "Task observed." } };
  const cases: [string, (host: Host) => (() => void) | undefined][] = [
    ["duplicate task input", (host) => {
      host.append(custody as never);
      const first = host.append(input as never);
      host.append({ ...input, parentId: first } as never);
      host.append(answer as never);
    }],
    ["custody written after the task input", (host) => {
      host.append(input as never);
      host.append(custody as never);
      host.append(answer as never);
    }],
    ["custody of another session", (host) => {
      host.append(foreign as never);
      host.append(input as never);
      host.append(answer as never);
    }],
    ["answer outside the task input's descendants", (host) => {
      const marker = host.append(custody as never);
      host.append(input as never);
      host.append({ ...answer, parentId: marker } as never);
    }],
    ["errored answer", (host) => {
      host.append(custody as never);
      host.append(input as never);
      host.append({ ...answer, message: { ...answer.message, stopReason: "error" } } as never);
    }],
    ["journal unreadable once the task is claimed", (host) => {
      host.append(custody as never);
      host.append(input as never);
      host.append(answer as never);
      return () => {
        host.readableReads = host.reads;
      };
    }],
  ];
  for (const [label, seed] of cases) {
    const host = new Host();
    const routes = listener(12_000, seed(host));
    const { wake } = inbox(host, routes);
    routes.offer();
    wake();
    const checked = host.reads + 3;
    await until(`${label}: the plugin reads the journal again`, () => host.reads >= checked || undefined);
    expect(routes.calls.filter((call) => call.route === TASK_RECEIPT_PATH), label).toEqual([]);
    expect(host.sent, label).toEqual([]);
  }
  const host = new Host();
  host.append(custody as never);
  host.append(input as never);
  host.append(answer as never);
  const routes = listener();
  const { notes, wake } = inbox(host, routes);
  routes.offer();
  wake();
  await settled("the control's receipt", until("the control's receipt", routes.answered));
  expect(host.sent, "the control answers from the journal without running the task again").toEqual([]);
  expect(notes).toEqual([message]);
});
