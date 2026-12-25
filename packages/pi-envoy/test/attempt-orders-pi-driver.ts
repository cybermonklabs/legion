import { dlopen } from "bun:ffi";
import { jest, mock, setSystemTime } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  isAgentStreamTurnFrame,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import * as configModule from "@legion/envoy-client/envoy-config";
import {
  resetUserTurnAcceptsForTests,
  STOP_ANSWER_WINDOW_MS,
} from "@legion/pi-shared/accept-user-turn";
import {
  handledAttemptKey,
  handledAttempts,
  requestedWriteReceipts,
} from "@legion/pi-shared/dispatch-user-turn";
import { resetEnvoyPluginInterfaceForTests } from "@legion/pi-shared/interface";
import type { PiApi, UserInputResult } from "@legion/pi-shared/pi-types";
import {
  ATTEMPT_BODY,
  ATTEMPT_FRAME_BODY,
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type AttemptKind,
  agentReplyThrough,
  answersThrough,
  FakeDispatch,
  type HostDriver,
  type SessionAnswerCommand,
} from "@legion/pi-shared/test/attempt-orders";
import { ORDER_COMMAND_OUTPUT } from "@legion/pi-shared/test/attempt-table";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { COMMAND_RECEIPT_ENTRY, commandReceipts } from "../src/dispatch-command-receipts";
import { resetEnvoySessionsForTests } from "../src/envoy-session";
import type { EnvoyModule } from "./envoy-module";
import { createPi, type PiFixture, sessionContext, withSessionAbort } from "./extension-harness";
import {
  natsState,
  responseWithRegistration,
  rowFetch,
  type SubscriptionControls,
  standInFetch,
} from "./listener-stand-in";
import { createQueuedInputHost, type SessionContext } from "./stand-in-host";

export const PI_ORDER_KINDS: readonly AttemptKind[] = ["plain", "command"];
const SESSION = ATTEMPT_SESSION_ID;
const MESSAGE = ATTEMPT_MESSAGE_ID;
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt);
const DIRECT = `notifications.agent.${SESSION}`;
const fixtureToken = fixtureSecret("ord");
const orderConfigFile = "/nonexistent-home-for-envoy-tests/envoy.json";

const { symbols } = dlopen("libc.so.6", {
  clock_gettime: { args: ["i32", "ptr"], returns: "i32" },
});
const clockValue = new BigInt64Array(2);
const phases = new Map<string, { count: number; total: number; max: number }>();

export function orderTime(): number {
  if (symbols.clock_gettime(1, clockValue) !== 0) throw new Error("clock_gettime failed");
  return Number(clockValue[0]) * 1e3 + Number(clockValue[1]) / 1e6;
}

export function recordOrderPhase(name: string, start: number): void {
  const elapsed = orderTime() - start;
  const phase = phases.get(name) ?? { count: 0, total: 0, max: 0 };
  phase.count++;
  phase.total += elapsed;
  phase.max = Math.max(phase.max, elapsed);
  phases.set(name, phase);
}

export function orderPhases(): string {
  return JSON.stringify(Object.fromEntries(phases));
}

class HeldCall<T> {
  readonly #gate = Promise.withResolvers<T>();
  readonly promise = this.#gate.promise;
  answered = false;
  answer(value: T): void {
    this.answered = true;
    this.#gate.resolve(value);
  }
}

interface PiProcess {
  readonly generation: number;
  readonly fetch: typeof fetch;
  readonly fixture: PiFixture;
  readonly host: {
    readonly queued: readonly { readonly tag: string }[];
    write(tag: string): void;
  };
  readonly entries: unknown[];
  readonly textByTag: ReadonlyMap<string, string>;
  readonly inputs: HeldCall<UserInputResult>[];
  readonly start: HeldCall<void>;
  readonly intervals: (() => void)[];
  context: SessionContext;
  agent?: SubscriptionControls;
  control?: SubscriptionControls;
  settingsReads: number;
  cardsWritten: number;
  waitingStart: boolean;
  aborted: boolean;
  dead: boolean;
}
const processScope = new AsyncLocalStorage<PiProcess>();

const realReadEnvoyConfig = configModule.readEnvoyConfig;
const realAskNudgeSetting = configModule.askNudgeSetting;
mock.module("@legion/envoy-client/envoy-config", () => ({
  ...configModule,
  readEnvoyConfig: (...args: Parameters<typeof realReadEnvoyConfig>) => {
    const process = processScope.getStore();
    if (process === undefined || args[0] !== orderConfigFile) return realReadEnvoyConfig(...args);
    process.settingsReads++;
    const config: configModule.EnvoyConfig = {
      kind: "read",
      path: orderConfigFile,
      dispatch: {},
      envoy: {},
      checkout: null,
      missing: null,
      warnings: [],
    };
    return Promise.resolve(config).finally(() => process.settingsReads--);
  },
  askNudgeSetting: (path: string) =>
    processScope.getStore() !== undefined && path === orderConfigFile
      ? Promise.resolve({ enabled: true, error: null })
      : realAskNudgeSetting(path),
}));

function personSend(body: string, eventId: string, attempt = 1): string {
  return JSON.stringify({
    event_id: eventId,
    source: "dispatch",
    source_event_id: "src-send",
    topic: DIRECT,
    dedupe_key: eventId,
    issued_at: 1_760_000_000_000,
    payload_summary: body,
    payload: JSON.stringify({
      event: {
        actor: { id: "person", kind: "user" },
        issue_key: null,
        payload: {
          author: { id: "person", kind: "user" },
          body,
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          id: MESSAGE,
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
        type: "message.created",
      },
      delivery: { attempt, mode: attempt === 1 ? "steer" : "aside" },
    }),
    trace_id: eventId,
  });
}

export class PiOrderDriver implements HostDriver {
  readonly host = "pi" as const;
  readonly mode = "not-applicable" as const;
  readonly dispatch: FakeDispatch;
  readonly nativeInputs: string[] = [];
  readonly #body: string;
  readonly #file: string;
  readonly #processes: PiProcess[] = [];
  readonly #frames: { generation: number; inbox: string; eventId: string; attempt: number }[] = [];
  readonly #restoreEnvironment: () => void;
  readonly #priorFetch: typeof fetch;
  #written = 0;
  #commandRuns = 0;
  #acknowledged = false;
  #stopping: Promise<void> | undefined;
  #failure: unknown;
  #continuedFrom: string | undefined;
  readonly #continued = new Set<`frame#${number}` | "heartbeat">();

  private constructor(
    readonly kind: AttemptKind,
    readonly directory: string
  ) {
    this.#body = ATTEMPT_FRAME_BODY[kind];
    this.dispatch = new FakeDispatch({ body: ATTEMPT_BODY[kind] });
    this.#file = join(directory, "transcript.json");
    this.#restoreEnvironment = captureEnvironment([
      "PATH",
      "DISPATCH_HOST",
      "ENVOY_CONFIG_FILE",
      "DISPATCH_URL",
      "DISPATCH_TOKEN",
      "DISPATCH_SESSION_ID",
    ]);
    this.#priorFetch = rowFetch();
    globalThis.fetch = standInFetch(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : input.toString());
      if (url.hostname !== "dispatch.test" || !/^\/api\/v[12]\/messages\//.test(url.pathname))
        return responseWithRegistration(input, init, {});
      const process = processScope.getStore();
      if (process === undefined) throw new Error("Dispatch request without a Pi process identity");
      return process.fetch(input, init);
    });
    process.env.DISPATCH_HOST = "omp";
    process.env.ENVOY_CONFIG_FILE = orderConfigFile;
    process.env.DISPATCH_URL = "http://dispatch.test";
    process.env.DISPATCH_TOKEN = fixtureToken;
  }

  static async start(kind: AttemptKind): Promise<PiOrderDriver> {
    const start = orderTime();
    const stateRoot = process.env.DISPATCH_STATE_DIR;
    if (stateRoot === undefined)
      throw new Error("Pi orders require the harness's DISPATCH_STATE_DIR");
    const directory = join(stateRoot, "attempt-order");
    mkdirSync(directory);
    jest.useFakeTimers();
    resetUserTurnAcceptsForTests();
    const driver = new PiOrderDriver(kind, directory);
    try {
      await driver.#startProcess();
      recordOrderPhase("start", start);
      return driver;
    } catch (error) {
      await driver.close();
      throw error;
    }
  }

  get #live(): PiProcess {
    const process = this.#processes.at(-1);
    if (process === undefined) throw new Error("the Pi session has not started");
    return process;
  }
  get written(): number {
    return this.#written;
  }
  get cards(): number {
    const carded = new Set<number>();
    const shown = (eventId: unknown): void => {
      const frame = this.#frames.find((sent) => sent.eventId === eventId);
      carded.add(frame?.attempt ?? this.dispatch.acceptedAttempt ?? 1);
    };
    for (const process of this.#processes) {
      for (const delivery of process.fixture.deliveries) {
        const details = delivery.details as { readonly event_id?: unknown } | undefined;
        shown(details?.event_id);
      }
      for (const _message of process.fixture.userMessages) shown(undefined);
    }
    return carded.size;
  }
  get commandRuns(): number {
    return this.#commandRuns;
  }
  get relayAckCommitted(): boolean {
    return this.#acknowledged;
  }
  #receiptFile(attempt: number): string {
    return join(
      sessionDirectory(process.env, SESSION),
      "native-write-receipts",
      createHash("sha256").update(keyOf(attempt)).digest("hex")
    );
  }
  get withdrawnAttempts(): readonly number[] {
    return this.dispatch.attempts.filter((attempt) => {
      const file = this.#receiptFile(attempt);
      return existsSync(file) && JSON.parse(readFileSync(file, "utf8")).state === "withdrawn";
    });
  }

  #persist(process: PiProcess): void {
    if (process.dead) throw new Error(`dead Pi generation ${process.generation} appended a row`);
    const start = orderTime();
    writeFileSync(this.#file, JSON.stringify(process.entries));
    recordOrderPhase("transcript-write", start);
  }

  async #startProcess(): Promise<void> {
    const begin = orderTime();
    const fixture = createPi();
    const inputs: HeldCall<UserInputResult>[] = [];
    const textByTag = new Map<string, string>();
    const host = createQueuedInputHost((text, options) => {
      this.nativeInputs.push(text);
      if (options?.tag !== undefined) textByTag.set(options.tag, text);
      const input = new HeldCall<UserInputResult>();
      inputs.push(input);
      if (this.kind === "command") {
        host.take(MESSAGE);
        this.#commandRuns++;
      }
      return input.promise;
    });
    const read = orderTime();
    const entries = existsSync(this.#file) ? JSON.parse(readFileSync(this.#file, "utf8")) : [];
    recordOrderPhase("transcript-read", read);
    const process: PiProcess = {
      generation: this.dispatch.generation,
      fetch: this.dispatch.fetch,
      fixture,
      host,
      textByTag,
      inputs,
      entries,
      start: new HeldCall<void>(),
      intervals: [],
      context: sessionContext(SESSION),
      settingsReads: 0,
      cardsWritten: 0,
      waitingStart: false,
      aborted: false,
      dead: false,
    };
    this.#processes.push(process);
    const base = sessionContext(SESSION);
    process.context = withSessionAbort(
      {
        ...base,
        cwd: this.directory,
        isIdle: () => false,
        hasPendingMessages: () => host.queued.length > 0,
        withdrawQueued: host.withdrawQueued,
        setInterval: (callback) => {
          process.intervals.push(callback);
        },
        setTimeout: (callback, ms) => {
          setTimeout(() => {
            if (!process.dead) void processScope.run(process, callback);
          }, ms);
        },
        sessionManager: {
          ...base.sessionManager,
          getEntries: () => process.entries,
          getBranch: () => process.entries,
          ensureOnDisk: () => {
            const pending = fixture.entries.some(
              (entry) =>
                typeof entry === "object" &&
                entry !== null &&
                "customType" in entry &&
                entry.customType === COMMAND_RECEIPT_ENTRY &&
                "data" in entry &&
                typeof entry.data === "object" &&
                entry.data !== null &&
                "state" in entry.data &&
                entry.data.state === "pending"
            );
            if (this.kind === "command" && pending && !process.start.answered) {
              process.waitingStart = true;
              return process.start.promise;
            }
            return Promise.resolve();
          },
        },
      },
      () => {
        host.abort();
        process.aborted = true;
      }
    );
    recordOrderPhase("process-setup", begin);
    await processScope.run(process, async () => {
      const importStart = orderTime();
      const specifier = `../extensions/envoy.ts?attempt-orders-pi-${this.kind}`;
      const { default: extension }: EnvoyModule = await import(specifier);
      recordOrderPhase("import", importStart);
      const init = orderTime();
      await extension({
        ...fixture.pi,
        appendEntry: (type: string, data: unknown) => {
          fixture.pi.appendEntry(type, data);
          process.entries.push({ type: "custom", customType: type, data });
          this.#persist(process);
        },
        sendUserInput: host.sendUserInput,
        getCommands: () => [],
      } as unknown as PiApi);
      recordOrderPhase("extension", init);
      const session = orderTime();
      await this.#emit(process, "session_start");
      recordOrderPhase("session-start", session);
      const agent = natsState.controls.get(DIRECT);
      const control = natsState.controls.get(agentStreamControlSubject(SESSION));
      if (agent === undefined || control === undefined)
        throw new Error("Pi did not subscribe its delivery and agent-stream subjects");
      process.agent = agent;
      process.control = control;
      control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      const agentStart = orderTime();
      await this.#emit(process, "agent_start");
      recordOrderPhase("agent-start", agentStart);
    });
    await this.flush();
  }

  #emit(process: PiProcess, name: string, event: unknown = {}): Promise<unknown> {
    const handler = process.fixture.handlers.get(name);
    if (handler === undefined) throw new Error(`Pi registered no ${name} handler`);
    return processScope.run(process, () => handler(event, process.context));
  }

  #enqueue(attempt = 1): void {
    const process = this.#live;
    const inbox = `_INBOX.pi-attempt-${this.#frames.length + 1}`;
    const eventId = `evt-${inbox}`;
    this.#frames.push({ generation: process.generation, inbox, eventId, attempt });
    processScope.run(process, () =>
      process.agent?.push(personSend(this.#body, eventId, attempt), inbox)
    );
  }
  frame(): Promise<void> {
    this.#enqueue();
    return Promise.resolve();
  }
  redeliver(): Promise<void> {
    this.#enqueue();
    return Promise.resolve();
  }
  retry(): Promise<void> {
    this.#enqueue(this.dispatch.attempts.at(-1));
    return Promise.resolve();
  }
  agentReply(): Promise<void> {
    return agentReplyThrough(this.dispatch, "pi");
  }
  answers(): Promise<SessionAnswerCommand | undefined> {
    return answersThrough(this.dispatch);
  }

  stop(): Promise<void> {
    const process = this.#live;
    const stopping = processScope
      .run(process, async () => {
        const frames = natsState.published.filter(
          (packet) => packet.subject === agentStreamFramesSubject(SESSION)
        );
        const turn = frames
          .map((packet) => JSON.parse(new TextDecoder().decode(packet.data)))
          .filter(isAgentStreamTurnFrame)
          .at(-1);
        if (turn?.running !== true) throw new Error("Pi has no running turn to Stop");
        const inbox = `_INBOX.pi-stop-${process.generation}`;
        process.control?.push(
          JSON.stringify({ type: "interrupt", turnId: turn.turnId, v: AGENT_STREAM_PROTOCOL }),
          inbox
        );
        await turnsUntil("Pi's interrupt to call the real host abort", () => process.aborted);
        await this.#emit(process, "agent_end", {
          messages: [{ role: "assistant", stopReason: "aborted" }],
        });
        await turnsUntil("Pi's stopped stream answer", () =>
          natsState.published.some((packet) => packet.subject === inbox)
        );
        const packet = natsState.published.find((packet) => packet.subject === inbox);
        const answer = parseAgentStreamInterruptAnswer(
          JSON.parse(new TextDecoder().decode(packet?.data))
        );
        if (answer?.outcome !== "stopped")
          throw new Error(`Pi answered ${JSON.stringify(answer)}, not stopped`);
        if (!process.dead) this.dispatch.holdStopAnswer(answer, process.generation);
      })
      .catch((error: unknown) => {
        this.#failure = error;
      })
      .finally(() => {
        if (this.#stopping === stopping) this.#stopping = undefined;
      });
    this.#stopping = stopping;
    return Promise.resolve();
  }

  async write(notify = true): Promise<void> {
    const process = this.#live;
    if (!process.host.queued.some((input) => input.tag === MESSAGE)) return;
    const text = process.textByTag.get(MESSAGE);
    if (text === undefined) throw new Error("The queued native input lost its text");
    process.host.write(MESSAGE);
    const message = {
      role: "user",
      tag: MESSAGE,
      timestamp: Date.now(),
      content: [{ type: "text", text }],
    };
    process.entries.push({ type: "message", message });
    this.#persist(process);
    this.#written++;
    if (notify) await this.#emit(process, "message_end", { message });
  }
  async #writeCard(process: PiProcess): Promise<void> {
    const card = process.fixture.deliveries[process.cardsWritten++];
    if (card === undefined) return;
    const message = {
      role: "custom",
      customType: card.customType,
      content: card.content,
      display: card.display,
      details: card.details,
      timestamp: Date.now(),
    };
    process.entries.push({ type: "custom_message", ...message });
    this.#persist(process);
    await this.#emit(process, "message_start", { message });
    await this.#emit(process, "message_end", { message });
  }
  async unsavedWrite(): Promise<void> {
    await this.write(false);
    await this.restart();
  }
  hostHandoffComplete(): Promise<void> {
    this.#live.inputs.find((input) => !input.answered)?.answer({ handled: "prompt" });
    return Promise.resolve();
  }
  commandStart(): Promise<void> {
    if (this.#live.waitingStart) this.#live.start.answer(undefined);
    return Promise.resolve();
  }
  commandResult(): Promise<void> {
    this.#live.inputs
      .find((input) => !input.answered)
      ?.answer({ handled: "command", output: ORDER_COMMAND_OUTPUT });
    return Promise.resolve();
  }
  async restart(): Promise<void> {
    this.#live.dead = true;
    jest.clearAllTimers();
    resetUserTurnAcceptsForTests();
    resetEnvoyPluginInterfaceForTests();
    resetEnvoySessionsForTests();
    await this.#startProcess();
  }
  #heartbeat(): void {
    const process = this.#live;
    processScope.run(process, () => {
      for (const tick of process.intervals) tick();
    });
  }
  recoverPass(_occurrence: number): Promise<void> {
    this.#heartbeat();
    return Promise.resolve();
  }
  expireStopAnswerWindow(): Promise<void> {
    setSystemTime(Date.now() + STOP_ANSWER_WINDOW_MS + 1);
    return Promise.resolve();
  }

  #answers(inbox: string): string[] {
    return natsState.published
      .filter((packet) => packet.subject === inbox)
      .map((packet) => new TextDecoder().decode(packet.data));
  }
  #saved(): string {
    return JSON.stringify([
      this.dispatch.attempts.map((attempt) => this.dispatch.observation(attempt)),
      this.#written,
      this.#commandRuns,
      this.#live.host.queued,
      this.#live.inputs.map((input) => input.answered),
      this.#live.start.answered,
      [...commandReceipts(this.#live.entries, SESSION)],
      [...handledAttempts(this.#live.entries)],
      [...requestedWriteReceipts(this.#live.entries)],
      this.dispatch.attempts.map((attempt) => {
        const file = this.#receiptFile(attempt);
        return existsSync(file) ? readFileSync(file, "utf8") : null;
      }),
      this.#frames.filter((frame) => this.#answers(frame.inbox).includes("done")).length,
      this.#live.fixture.deliveries.length,
      this.#live.cardsWritten,
    ]);
  }
  #progress(): string {
    return JSON.stringify([
      this.dispatch.posts.length,
      this.#saved(),
      this.#live.entries.length,
      natsState.published.length,
    ]);
  }
  async flush(): Promise<void> {
    const start = orderTime();
    let previous: string | undefined;
    await turnsUntil(
      "the Pi extension to reach its next external gate",
      () => {
        if (this.#failure !== undefined) throw this.#failure;
        const current = this.#progress();
        const quiet =
          current === previous && this.#live.settingsReads === 0 && this.#stopping === undefined;
        previous = current;
        return quiet;
      },
      {
        state: () =>
          JSON.stringify({
            generation: this.#live.generation,
            posts: this.dispatch.posts,
            settingsReads: this.#live.settingsReads,
            queue: this.#live.host.queued,
            stopping: this.#stopping !== undefined,
          }),
      }
    );
    recordOrderPhase("flush", start);
  }

  async settle(): Promise<boolean> {
    const process = this.#live;
    if (process.waitingStart && !process.start.answered) {
      process.start.answer(undefined);
      return true;
    }
    const input = process.inputs.find((input) => !input.answered);
    if (input !== undefined) {
      input.answer(
        this.kind === "command"
          ? { handled: "command", output: ORDER_COMMAND_OUTPUT }
          : { handled: "prompt" }
      );
      return true;
    }
    if (this.kind === "plain" && process.host.queued.length > 0) {
      await this.write();
      return true;
    }
    if (process.cardsWritten < process.fixture.deliveries.length) {
      await this.#writeCard(process);
      return true;
    }
    const saved = this.#saved();
    if (saved !== this.#continuedFrom) {
      this.#continuedFrom = saved;
      this.#continued.clear();
    }
    const before = JSON.stringify([this.dispatch.posts.length, saved]);
    const done = (attempt: number): boolean =>
      this.#frames.some(
        (frame) =>
          frame.generation === process.generation &&
          frame.attempt === attempt &&
          this.#answers(frame.inbox).includes("done")
      );
    if (this.dispatch.attempts.every(done)) this.#acknowledged = true;
    for (const attempt of this.dispatch.attempts) {
      if (done(attempt) || this.#continued.has(`frame#${attempt}`)) continue;
      this.#continued.add(`frame#${attempt}`);
      this.#enqueue(attempt);
      await this.flush();
      if (JSON.stringify([this.dispatch.posts.length, this.#saved()]) !== before) return true;
    }
    if (this.#continued.has("heartbeat")) return false;
    this.#continued.add("heartbeat");
    this.#heartbeat();
    await this.flush();
    return JSON.stringify([this.dispatch.posts.length, this.#saved()]) !== before;
  }

  close(): Promise<void> {
    for (const process of this.#processes) process.dead = true;
    jest.clearAllTimers();
    jest.useRealTimers();
    globalThis.fetch = this.#priorFetch;
    this.#restoreEnvironment();
    return Promise.resolve();
  }
}
