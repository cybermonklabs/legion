import { jest, mock } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { randomUUID } from "node:crypto";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { renderInbound } from "@legion/envoy-client/delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { PiApi } from "@legion/pi-shared/pi-types";
import {
  COMMAND_OUTPUT,
  type FrameAnswer,
  type FrameSent,
  LATER_TOPIC,
  type Line,
  listenerAnswer,
  ORDER_STEPS,
  type OrderDispatch,
  type OrderHost,
  type OrderProgram,
  SIDE_ANSWER,
  type Step,
  TODAY_TOPIC,
  type TodayRecord,
} from "@legion/pi-shared/test/delivery-orders";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import type { runShellCommand } from "../src/typed-shell";
import type { EnvoyModule } from "./envoy-module";
import { createPi, sessionContext, settle } from "./extension-harness";
import { natsState, resetNatsStandIn, response, standInFetch } from "./listener-stand-in";
import type { EventHandler, SessionContext } from "./stand-in-host";

type RunShell = typeof runShellCommand;

const realShell = { ...(await import("../src/typed-shell")) };
let runShell: RunShell = realShell.runShellCommand;
mock.module("../src/typed-shell", () => ({
  ...realShell,
  runShellCommand: (...args: Parameters<RunShell>) => runShell(...args),
}));

const realSettings = { ...(await import("@legion/envoy-client/session-settings")) };
let readsUnderWay = 0;
const counted =
  <Args extends unknown[], T>(read: (...args: Args) => Promise<T>) =>
  async (...args: Args): Promise<T> => {
    readsUnderWay += 1;
    try {
      return await read(...args);
    } finally {
      readsUnderWay -= 1;
    }
  };
mock.module("@legion/envoy-client/session-settings", () => ({
  ...realSettings,
  sessionDispatchSettings: counted(realSettings.sessionDispatchSettings),
}));

interface Life {
  isOver: boolean;
}

const HEARTBEAT_MS = 30_000;
const HOUR_MS = 60 * 60_000;
const RECORDED_SESSION = "ses_recorded";
const RECORDED_STREAM = "stream-recorded";
/** An idle Oh My Pi lists a card's line in the call that hands it over, or this much later. */
const CARD_ROW_MS = Number(process.env["HOST_ORDER_CARD_MS"] ?? -1);
/** Oh My Pi lists a line at once, and its store has the line after this. */
const DISK_MS = 20;
const EXTENSION_LOAD = "orders";
const lifeOf = new AsyncLocalStorage<Life>();
const never = new Promise<never>(() => undefined);

interface HostMessage {
  readonly customType: string;
  readonly content: string;
  readonly display: boolean;
  readonly details?: Readonly<Record<string, unknown>>;
}

interface Queued {
  readonly isAside: boolean;
  readonly tag: string | undefined;
  readonly take: () => void;
}

interface UserInputOptions {
  readonly tag?: string;
  readonly deliverAs?: string;
}

interface JournalRow {
  readonly id: string;
  readonly parentId: string | null;
  readonly timestamp: string;
  readonly type: string;
  readonly [field: string]: unknown;
}

const earlierRow = (
  type: string,
  fields: Readonly<Record<string, unknown>>,
  at = Date.now() - HOUR_MS
): JournalRow => ({
  ...fields,
  id: randomUUID(),
  parentId: null,
  timestamp: new Date(at).toISOString(),
  type,
});

/** The lines of one session, as Oh My Pi lists them. */
class Journal {
  readonly rows: JournalRow[];
  #isOpen = true;

  constructor(
    rows: readonly JournalRow[] = [],
    readonly sessionId = RECORDED_SESSION
  ) {
    this.rows = [...rows];
  }

  append(type: string, fields: Readonly<Record<string, unknown>>): JournalRow {
    const row: JournalRow = {
      ...fields,
      id: randomUUID(),
      parentId: this.rows.at(-1)?.id ?? null,
      timestamp: new Date().toISOString(),
      type,
    };
    if (this.#isOpen) this.rows.push(row);
    return row;
  }

  leave(): void {
    this.#isOpen = false;
  }

  /** What another program reads of it. */
  reopened(keeps: (row: JournalRow) => boolean = () => true): Journal {
    const kept = this.rows.filter(keeps);
    return new Journal(JSON.parse(JSON.stringify(kept)) as JournalRow[], this.sessionId);
  }
}

const lineOf = (row: JournalRow): Line[] => {
  if (row.type !== "custom_message" && row.type !== "message") return [];
  const details = row.details as { readonly localNotice?: unknown } | undefined;
  return [
    {
      text: JSON.stringify(row.type === "message" ? row.message : row.content),
      isNotice: details?.localNotice !== undefined,
    },
  ];
};

/** The entries that today's release writes into the journal, by its own names. */
function todaysRows({ step, raw, event, id, words }: TodayRecord): readonly JournalRow[] {
  const custom = (customType: string, data: object): JournalRow =>
    earlierRow("custom", { customType, data });
  const { dedupe_key } = JSON.parse(raw) as { readonly dedupe_key: string };
  const at = Date.now() - HOUR_MS;
  const attempt = custom("envoy-dispatch-handled-attempt", { attempt: 1, message_id: id });
  const typed = { role: "user", content: [{ type: "text", text: words }], tag: id };
  const long = Date.now() - 73 * HOUR_MS;
  const note = (data: object, notedAt: number): JournalRow =>
    earlierRow("custom", { customType: "envoy-dispatch-handled-attempt", data }, notedAt);
  const kept = {
    "today's message, noted again": () => [
      note({ attempt: 1, message_id: id }, long),
      earlierRow("message", { message: { ...typed, timestamp: long } }, long),
      note({ attempt: 2, message_id: id }, Date.now() - 5_000),
    ],
    "today's message, noted twice": () => [
      attempt,
      note({ attempt: 2, message_id: id }, at),
      earlierRow("message", { message: typed }),
    ],
    "today's message": () => [
      attempt,
      earlierRow("message", { message: typed }),
    ],
    "today's stopped message": () => [
      attempt,
      custom("envoy-stop-withdrawn", { turnId: "an-earlier-turn", messageIds: [id], at }),
    ],
    "today's question": () => [
      custom("envoy-dispatch-message-taken", { session_id: RECORDED_SESSION, message_id: id }),
    ],
    "today's command": () => [
      attempt,
      custom("envoy-dispatch-command-receipt", {
        session_id: RECORDED_SESSION,
        message_id: id,
        attempt: 1,
        state: "shell-started",
      }),
    ],
    "today's mail": () => [
      earlierRow("custom_message", {
        customType: "envoy-message",
        content: renderInbound(raw, RECORDED_SESSION, `notifications.agent.${RECORDED_SESSION}`)
          .content,
        display: true,
        details: { event_id: event, dedupe_key },
      }),
    ],
  }[step]();
  return [
    ...kept,
    ...(step === "today's command" || step === "today's stopped message"
      ? []
      : [custom("envoy-replay-delivered", { event_id: event, dedupe_key, at })]),
    custom("envoy-replay-state", { topics: [TODAY_TOPIC] }),
    custom("envoy-consumer-state", {
      session_id: RECORDED_SESSION,
      follows: { [TODAY_TOPIC]: at },
    }),
  ];
}

/** Where Oh My Pi keeps a session: a file has a line at once, a database a moment later. */
type PiStore = "database" | "file";

class PiProgram implements OrderProgram {
  readonly ran: string[] = [];
  readonly asked: string[] = [];
  readonly handed: { text: string; at: number }[] = [];
  finished = 0;
  readonly #dispatch: OrderDispatch;
  readonly #inboxes = new Map<string, (answer: FrameAnswer) => void>();
  readonly #stops = new Set<string>();
  #life: Life = { isOver: false };
  #main = new Journal();
  #journal = this.#main;
  #other = new Journal([], "ses_other");
  #otherLines: Line[] = [];
  #handlers: ReadonlyMap<string, EventHandler> = new Map();
  #context: SessionContext | undefined;
  #ticks: (() => void)[] = [];
  #queue: Queued[] = [];
  #isBusy = false;
  #diesAtLine = false;
  readonly #store: PiStore;
  readonly #saves: PromiseWithResolvers<void>[] = [];
  #isRefusing = false;
  #tools: ReturnType<typeof createPi>["tools"] = [];
  readonly #onDisk = new Set<string>();
  #toWrite: JournalRow[] = [];
  #isDiskSilent = false;
  #isWatched = false;
  #turnId: string | undefined;
  #read = 0;
  #sent = 0;
  #topics: readonly string[] = [];
  #gate = Promise.withResolvers<void>();
  #isOpen = false;

  constructor(dispatch: OrderDispatch, store: PiStore) {
    this.#dispatch = dispatch;
    this.#store = store;
  }

  #write(type: string, fields: Readonly<Record<string, unknown>>): JournalRow {
    const row = this.#journal.append(type, fields);
    if (this.#main.rows.at(-1) === row) {
      this.#toWrite.push(row);
      if (this.#store === "file") this.#reachDisk(this.#toWrite.length);
      setTimeout(() => {
        if (!this.#isDiskSilent && !this.#isRefusing) this.#reachDisk(this.#toWrite.length);
      }, DISK_MS);
    }
    return row;
  }

  #reachDisk(lines: number): void {
    for (const { id } of this.#toWrite.splice(0, lines)) this.#onDisk.add(id);
    if (this.#toWrite.length > 0) return;
    for (const { resolve } of this.#saves.splice(0)) resolve();
  }

  /** Settles once the store has every line so far, and rejects where a write failed that can still succeed. */
  #flushSyncThenConfirm(): Promise<void> | undefined {
    if (this.#store === "file") return undefined;
    if (this.#isRefusing) return Promise.reject(new Error("the store did not take the write"));
    if (this.#journal !== this.#main || this.#toWrite.length === 0) return Promise.resolve();
    const save = Promise.withResolvers<void>();
    save.promise.catch(() => undefined);
    this.#saves.push(save);
    return save.promise;
  }

  now(): number {
    return Date.now();
  }

  sleep(ms: number): void {
    jest.setSystemTime(this.now() + ms);
  }

  #inside<T>(call: () => T): T {
    return lifeOf.run(this.#life, call);
  }

  #emit(name: string, event: unknown = {}): Promise<unknown> {
    const context = this.#context;
    if (context === undefined) throw new Error("the host has not started");
    return this.#inside(async () => this.#handlers.get(name)?.(event, context));
  }

  follows(): readonly string[] {
    return this.#topics;
  }

  async start(today?: TodayRecord): Promise<void> {
    if (today !== undefined) {
      this.#main = new Journal(todaysRows(today));
      for (const { id } of this.#main.rows) this.#onDisk.add(id);
      this.#journal = this.#main;
    }
    resetNatsStandIn();
    this.#read = 0;
    process.env.DISPATCH_URL = "http://dispatch.test";
    process.env.DISPATCH_TOKEN = fixtureSecret("dsp");
    globalThis.fetch = standInFetch(async (input, init) => {
      if (lifeOf.getStore()?.isOver === true) return never;
      const url = new URL(input.toString());
      const answered = this.#dispatch.answer(url, init);
      if (answered !== undefined) return answered;
      const registers = (session: string, topics: readonly string[]): void => {
        if (session === RECORDED_SESSION) this.#topics = topics;
      };
      return listenerAnswer(url, init, RECORDED_STREAM, this.#dispatch.losses, registers) ?? response({});
    });
    runShell = async (command, { started }) => {
      if (lifeOf.getStore()?.isOver === true) return never;
      this.ran.push(command);
      started?.(() => undefined);
      await this.#untilFinished();
      return { output: COMMAND_OUTPUT, cut: false, status: undefined, keptBytes: 18 };
    };
    await this.#boot();
  }

  async #untilFinished(): Promise<void> {
    const life = this.#life;
    if (!this.#isOpen) await this.#gate.promise;
    if (life.isOver) await never;
    this.finished += 1;
  }

  async #boot(): Promise<void> {
    resetEnvoyPluginInterfaceForTests();
    resetEnvoySessionsForTests();
    const life: Life = { isOver: false };
    this.#life = life;
    this.#queue = [];
    this.#ticks = [];
    this.#isBusy = false;
    this.#isWatched = false;
    this.#turnId = undefined;
    const fixture = createPi();
    this.#handlers = fixture.handlers;
    this.#tools = fixture.tools;
    const base = sessionContext(RECORDED_SESSION, false);
    const alive = <Args extends unknown[], T>(call: (...args: Args) => Promise<T>) =>
      (...args: Args): Promise<T> => (life.isOver ? never : call(...args));
    this.#context = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        flushSyncThenConfirm: () => (life.isOver ? never : this.#flushSyncThenConfirm()),
        getBranch: () => [...this.#journal.rows],
        getEntries: () => [...this.#journal.rows],
        getEntry: (id: string) => this.#journal.rows.find((row) => row.id === id),
        getLeafId: () => this.#journal.rows.at(-1)?.id ?? null,
        getSessionFile: () => `/sessions/${this.#journal.sessionId}.jsonl`,
        getSessionId: () => this.#journal.sessionId,
      } as SessionContext["sessionManager"],
      abort: () => undefined,
      hasPendingMessages: () => this.#queue.length > 0,
      isIdle: () => !this.#isBusy,
      setInterval: (callback) => {
        this.#ticks.push(callback);
      },
      withdrawQueued: (tags) => {
        const isAsked = ({ tag }: Queued): boolean => tag !== undefined && tags.includes(tag);
        const withdrawn = this.#queue
          .filter(isAsked)
          .flatMap(({ tag }) => (tag === undefined ? [] : [{ tag }]));
        this.#queue = this.#queue.filter((queued) => !isAsked(queued));
        return { withdrawn };
      },
      runEphemeralTurn: async ({ promptText }) => {
        if (life.isOver) return never;
        this.asked.push(promptText);
        await this.#untilFinished();
        return { replyText: SIDE_ANSWER };
      },
    };
    const { default: envoyExtension }: EnvoyModule = await import(
      `../extensions/envoy.ts?${EXTENSION_LOAD}`
    );
    const host = {
      ...fixture.pi,
      appendEntry: (customType: string, data: unknown) => {
        if (!life.isOver) this.#write("custom", { customType, data });
      },
      getCommands: () => [],
      sendMessage: async (message: HostMessage, options?: { readonly deliverAs?: string }) => {
        if (life.isOver) return never;
        this.handed.push({ text: JSON.stringify(message.content), at: this.now() });
        this.#handCard({
          isAside: options?.deliverAs !== "steer",
          tag: undefined,
          take: () => this.#insert(message),
        });
      },
      sendUserInput: alive(async (text: string, options?: UserInputOptions) => {
        const tag = options?.tag;
        this.handed.push({ text, at: this.now() });
        this.#takeOrQueue({
          isAside: options?.deliverAs !== undefined,
          tag,
          take: () => this.#type(text, tag),
        });
        return { handled: "prompt" as const };
      }),
    };
    await this.#inside(() => envoyExtension(host as unknown as PiApi));
    await this.#emit("session_start");
    await this.#opened();
  }

  /** The plugin reads its credential from disk before it dials, so its relay opens in real time. */
  async #opened(): Promise<void> {
    const view = agentStreamControlSubject(RECORDED_SESSION);
    await turnsUntil(
      "the plugin's relay and live view to open",
      () => this.relay() !== undefined && natsState.controls.get(view)?.active() === true,
      { state: () => `open now: ${[...natsState.controls.keys()].join(", ") || "nothing"}` }
    );
    await this.#quiet();
  }

  #handCard(queued: Queued): void {
    const life = this.#life;
    if (this.#isBusy) this.#queue.push(queued);
    else if (CARD_ROW_MS < 0) queued.take();
    else setTimeout(() => lifeOf.run(life, queued.take), CARD_ROW_MS);
  }

  /** Whether the program ends with the line that it has just written. */
  #endsHere(): boolean {
    if (!this.#diesAtLine) return false;
    this.#diesAtLine = false;
    this.#die();
    return true;
  }

  #takeOrQueue(queued: Queued): void {
    if (this.#isBusy) this.#queue.push(queued);
    else queued.take();
  }

  #insert(message: HostMessage): JournalRow {
    const row = this.#write("custom_message", { ...message });
    if (this.#endsHere()) return row;
    const timestamp = Date.parse(row.timestamp);
    void this.#emit("message_end", { message: { ...message, role: "custom", timestamp } });
    return row;
  }

  #type(text: string, tag: string | undefined): void {
    const message = {
      role: "user",
      content: [{ type: "text", text }],
      timestamp: Date.now(),
      ...(tag === undefined ? {} : { tag }),
    };
    this.#write("message", { message });
    if (this.#endsHere()) return;
    void this.#emit("message_start", { message }).then(() =>
      this.#emit("message_end", { message })
    );
  }

  #readPublished(): void {
    const { published } = natsState;
    const frames = agentStreamFramesSubject(RECORDED_SESSION);
    for (; this.#read < published.length; this.#read += 1) {
      const packet = published[this.#read];
      if (packet === undefined) continue;
      const answered = this.#inboxes.get(packet.subject);
      const isStop = this.#stops.has(packet.subject);
      if (answered === undefined && !isStop && packet.subject !== frames) continue;
      const text = new TextDecoder().decode(packet.data);
      if (answered !== undefined) {
        if (text !== "done" && text !== "nak") continue;
        this.#inboxes.delete(packet.subject);
        answered(text);
        continue;
      }
      const value: unknown = JSON.parse(text);
      if (!isStop) {
        if (isAgentStreamTurnFrame(value)) this.#turnId = value.running ? value.turnId : undefined;
        continue;
      }
      this.#dispatch.takesStop(parseAgentStreamInterruptAnswer(value)?.withdrawn ?? []);
    }
  }

  async #quiet(): Promise<void> {
    let seen = "";
    for (;;) {
      do await settle();
      while (readsUnderWay > 0);
      this.#readPublished();
      const { replies, accepts, reads } = this.#dispatch;
      const now = [
        natsState.published.length,
        this.#journal.rows.length,
        replies.length,
        accepts.length,
        reads.length,
        this.ran.length,
        this.asked.length,
      ].join();
      if (now === seen) return;
      seen = now;
    }
  }

  async pass(ms: number): Promise<void> {
    if (ms > 0) this.#inside(() => jest.advanceTimersByTime(ms));
    if (ms >= HEARTBEAT_MS) for (const tick of this.#ticks) this.#inside(tick);
    await this.#quiet();
  }

  relay(): object | undefined {
    const controls = natsState.controls.get(deliverSubject(RECORDED_SESSION));
    return this.#journal === this.#main && controls?.active() === true ? controls : undefined;
  }

  send(frame: FrameSent, answered: (answer: FrameAnswer) => void): void {
    this.#sent += 1;
    const inbox = `_INBOX.orders.${this.#sent}`;
    this.#inboxes.set(inbox, answered);
    natsState.controls.get(deliverSubject(RECORDED_SESSION))?.push(frame.raw, inbox, {
      [RelayHeader.subject]: `notifications.agent.${RECORDED_SESSION}`,
      [RelayHeader.streamSeq]: String(frame.sequence),
      [RelayHeader.streamID]: RECORDED_STREAM,
      [RelayHeader.delivered]: String(frame.delivered),
      [RelayHeader.storedAt]: new Date(frame.storedAt).toISOString(),
      ...(frame.loss !== undefined && {
        [RelayHeader.gap]: "true",
        [RelayHeader.gapStreamID]: RECORDED_STREAM,
        [RelayHeader.gapStreamSeq]: String(frame.loss),
      }),
    });
  }

  #control(message: object, inbox?: string): void {
    const control = natsState.controls.get(agentStreamControlSubject(RECORDED_SESSION));
    if (control === undefined) throw new Error("the live view was never subscribed");
    control.push(JSON.stringify({ v: AGENT_STREAM_PROTOCOL, ...message }), inbox);
  }

  async turnStarts(): Promise<void> {
    if (!this.#isWatched) {
      this.#isWatched = true;
      this.#control({ type: "watch" });
      await this.#quiet();
    }
    this.#isBusy = true;
    await this.#emit("agent_start");
    await this.#quiet();
  }

  /** Between two answers of the model Oh My Pi takes one steer, and behind it every aside; each card is one. */
  async toolRuns(): Promise<void> {
    const steers = this.#queue.filter(({ isAside }) => !isAside);
    const asides = this.#queue.filter(({ isAside }) => isAside);
    this.#queue = steers.slice(1);
    for (const { take } of [...steers.slice(0, 1), ...asides])
      if (!this.#life.isOver) this.#inside(take);
    if (!this.#life.isOver) await this.#quiet();
  }

  async #endTurn(stopReason: "stop" | "aborted"): Promise<void> {
    while (this.#queue.length > 0) {
      await this.toolRuns();
      if (this.#life.isOver) return;
    }
    this.#isBusy = false;
    void this.#emit("agent_end", { messages: [{ role: "assistant", stopReason, content: [] }] });
    await this.#quiet();
  }

  async turnEnds(): Promise<void> {
    await this.#endTurn("stop");
  }

  async stop(): Promise<void> {
    if (this.#turnId === undefined) throw new Error("the live view shows no running turn");
    this.#sent += 1;
    const inbox = `_INBOX.orders.stop.${this.#sent}`;
    this.#stops.add(inbox);
    this.#control({ type: "interrupt", turnId: this.#turnId }, inbox);
    await this.#quiet();
    await this.#endTurn("aborted");
  }

  async finish(): Promise<void> {
    this.#isOpen = true;
    this.#gate.resolve();
    await this.#quiet();
  }

  storeFallsSilent(): void {
    this.#isDiskSilent = true;
  }

  storeRefuses(): void {
    this.#isRefusing = true;
    for (const { reject } of this.#saves.splice(0))
      reject(new Error("the store did not take the write"));
  }

  storeSavesOneLine(): void {
    this.#reachDisk(1);
  }

  storeAnswers(): void {
    this.#isDiskSilent = false;
    this.#isRefusing = false;
    this.#reachDisk(this.#toWrite.length);
  }

  #die(): void {
    this.#life.isOver = true;
    this.#inboxes.clear();
    this.#stops.clear();
    natsState.controls.clear();
    jest.clearAllTimers();
    this.#journal.leave();
  }

  async changeFollows(): Promise<void> {
    for (const [name, topic] of [
      ["envoy_subscribe", LATER_TOPIC],
      ["envoy_unsubscribe", TODAY_TOPIC],
    ] as const) {
      const tool = this.#tools.find((registered) => registered.name === name);
      const context = this.#context;
      if (tool === undefined || context === undefined) throw new Error(`${name} is not there`);
      await this.#inside(() =>
        tool.execute("", { topics: [topic] }, undefined, undefined, context)
      );
    }
  }

  loseQueued(id: string): boolean {
    const at = this.#queue.findIndex(({ tag }) => tag === id);
    if (at === -1) return false;
    this.#queue.splice(at, 1);
    return true;
  }

  diesAtNextLine(): void {
    this.#diesAtLine = true;
  }

  isDead(): boolean {
    return this.#life.isOver;
  }

  async killAndStart(unsaved: "lost" | "kept", awayMs = 0): Promise<void> {
    this.#die();
    if (this.#journal === this.#main) this.#main = this.#left(unsaved);
    else this.#keepOther();
    this.#journal = this.#main;
    this.sleep(awayMs);
    await this.#boot();
  }

  /** What the next program finds of the conversation. */
  #left(unsaved: "lost" | "kept"): Journal {
    this.#isDiskSilent = false;
    this.#isRefusing = false;
    this.#saves.length = 0;
    if (unsaved === "kept") this.#reachDisk(this.#toWrite.length);
    this.#toWrite = [];
    return this.#main.reopened(({ id }) => this.#onDisk.has(id));
  }

  #keepOther(): void {
    this.#otherLines.push(...this.#other.rows.flatMap(lineOf));
    this.#other = new Journal([], "ses_other");
  }

  async #switchTo(next: Journal): Promise<void> {
    await this.#emit("session_before_switch", { reason: "resume" });
    if (this.#isBusy) {
      this.#queue = [];
      await this.#endTurn("aborted");
    }
    this.#journal.leave();
    this.#journal = next;
    this.#isWatched = false;
    void this.#emit("session_switch", { reason: "resume" });
    await this.#quiet();
  }

  async leave(): Promise<void> {
    const left = this.#main;
    await this.#switchTo(this.#other);
    this.#main = left.reopened();
  }

  async comeBack(): Promise<void> {
    this.#keepOther();
    await this.#switchTo(this.#main);
    await this.#opened();
  }

  isSaved(names: readonly string[]): boolean {
    return this.#main.rows.some((row) => {
      if (!this.#onDisk.has(row.id)) return false;
      const line = JSON.stringify(row);
      return names.some((name) => line.includes(name));
    });
  }

  conversation(): readonly Line[] {
    return this.#main.rows.flatMap(lineOf);
  }

  otherConversation(): readonly Line[] {
    return [...this.#otherLines, ...this.#other.rows.flatMap(lineOf)];
  }

  async end(): Promise<void> {
    this.#die();
    await settle();
    runShell = realShell.runShellCommand;
  }
}

const NOT_ON_PI: readonly Step[] = ["a tool runs", "turn ends unseen", "link breaks"];

/** Oh My Pi with its sessions in a database, as in a pod. */
export const piHost: OrderHost = {
  program: (dispatch) => new PiProgram(dispatch, "database"),
  session: RECORDED_SESSION,
  steps: ORDER_STEPS.filter((step) => !NOT_ON_PI.includes(step)),
  rareSteps: [
    "message as an aside",
    "message behind another",
    "another message with a picture",
    "the picture comes",
    "a third message with a picture",
    "the third's picture comes",
    "command in a comment",
    "copy for another session",
    "the queue loses it",
    "the follows change",
    "two minutes",
    "killed, started two minutes later",
    "today's message, noted again",
    "today's message, noted twice",
    "message, retried at once",
    "a tool runs",
    "killed at the next line",
    "store refuses",
  ],
  command: { mark: "!", result: COMMAND_OUTPUT },
  allows: {
    repeatAfterBreak: false,
    questionLostAtBreak: false,
    unreadCountsAsSeen: false,
    waitingMailMovesAtStop: true,
    takesSendsOneByOne: true,
    hiddenRetryUntold: false,
  },
};

/** Oh My Pi with its sessions in files, as on a person's machine: a save is never late, and never fails here. */
export const piHostWithFiles: OrderHost = {
  ...piHost,
  program: (dispatch) => new PiProgram(dispatch, "file"),
  steps: piHost.steps.filter((step) => !step.startsWith("store ") && step !== "one line saved"),
  rareSteps: piHost.rareSteps?.filter((step) => step !== "store refuses"),
};
