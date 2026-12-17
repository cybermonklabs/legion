/**
 * The real Pi extension, receipt stores and shared attempt owner behind runOrder. The external
 * host is createQueuedInputHost: sendUserInput queues a tagged prompt, message_end is its native
 * row, and its returned typed result is a separate gate. A slash command waits at the existing
 * ensureOnDisk boundary before the extension marks it spent and invokes sendUserInput.
 *
 * Each simulated process has its own extension module, handlers, queue and fetch, and reloads
 * the same transcript and private receipt files. Dead host gates are abandoned, never answered.
 * One fetch router per order uses async-local process identity, not the latest generation.
 */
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
/** The session's key of `attempt` of the message (`handledAttemptKey`). */
const keyOf = (attempt: number): string => handledAttemptKey(MESSAGE, attempt);
const DIRECT = `notifications.agent.${SESSION}`;
const fixtureToken = fixtureSecret("ord");
let moduleNumber = 0;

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
  /** How many of the fixture's `deliveries` (cards) the host has written. */
  cardsWritten: number;
  waitingStart: boolean;
  aborted: boolean;
  dead: boolean;
}
const processScope = new AsyncLocalStorage<PiProcess>();

// Observe real asynchronous config reads so flush cannot mistake a pending disk read before a
// Dispatch call for an external gate. Nothing is stubbed: this is the same pass-through pattern
// as extension-harness's delivery-ledger observer. Outside this driver it is just the real call.
const realReadEnvoyConfig = configModule.readEnvoyConfig;
mock.module("@legion/envoy-client/envoy-config", () => ({
  ...configModule,
  readEnvoyConfig: (...args: Parameters<typeof realReadEnvoyConfig>) => {
    const process = processScope.getStore();
    if (process === undefined) return realReadEnvoyConfig(...args);
    process.settingsReads++;
    return realReadEnvoyConfig(...args).finally(() => process.settingsReads--);
  },
}));

/** A frame of `attempt` of the person's Send. The person's Send steers, and their retry is an
 *  Aside: Dispatch keys a send by message and mode, so only a mode change is a frame the stream
 *  and the host do not drop as a repeat (`DELIVERY_DUPLICATE_WINDOW_MS`). */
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
  /** Each relay frame: the process it reached, its reply inbox, the event id the card of it
   *  names, and the attempt it carries. */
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
    // Installed once for the order. A client captured by an old process still reaches that
    // process's fetch, even after a restart, including requests made by async continuations.
    globalThis.fetch = standInFetch(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : input.toString());
      if (url.hostname !== "dispatch.test" || !/^\/api\/v[12]\/messages\//.test(url.pathname))
        return responseWithRegistration(input, init, {});
      const process = processScope.getStore();
      if (process === undefined) throw new Error("Dispatch request without a Pi process identity");
      return process.fetch(input, init);
    });
    process.env.DISPATCH_URL = "http://dispatch.test";
    process.env.DISPATCH_TOKEN = fixtureToken;
  }

  static async start(kind: AttemptKind): Promise<PiOrderDriver> {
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
  /** The attempts of the message the session showed a card of. A card names the frame it
   *  shows by its event id (`writtenCardIdentity`); one that names none shows the accepted
   *  attempt. */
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
  /** The session's private native receipt of `attempt` (`NativeWriteReceipts`). */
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
    writeFileSync(this.#file, JSON.stringify(process.entries));
  }

  async #startProcess(): Promise<void> {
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
    const process: PiProcess = {
      generation: this.dispatch.generation,
      fetch: this.dispatch.fetch,
      fixture,
      host,
      textByTag,
      inputs,
      entries: existsSync(this.#file) ? JSON.parse(readFileSync(this.#file, "utf8")) : [],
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
    await processScope.run(process, async () => {
      const specifier = `../extensions/envoy.ts?attempt-orders-pi-${++moduleNumber}`;
      const { default: extension }: EnvoyModule = await import(specifier);
      // The same stand-in subset and host-API narrowing as consumer-delivery-session.ts.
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
      await this.#emit(process, "session_start");
      const agent = natsState.controls.get(DIRECT);
      const control = natsState.controls.get(agentStreamControlSubject(SESSION));
      if (agent === undefined || control === undefined)
        throw new Error("Pi did not subscribe its delivery and agent-stream subjects");
      process.agent = agent;
      process.control = control;
      control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      await this.#emit(process, "agent_start");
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
  /** The person's retry, an Aside of the message's next attempt, under a frame of its own:
   *  Oh My Pi hands an accepted Aside to the host with `deliverAs: "aside"`, and shows a card of
   *  an Aside frame as an aside. */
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
    // Only the native host's actual queue can produce a row; an accept or a returned input
    // handler promise is not evidence. A withdrawn or already-taken item is absent.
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
  /** The host writes the next card it was handed, as a turn takes it: the `custom_message` entry
   *  in the transcript, then `message_start` and `message_end`, whose write settles the card's
   *  frame (`UnwrittenFrames.written`). */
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
  /** The host saves its tagged row, then dies before message_end can save the plugin's write. */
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
    // No shutdown event: death cannot return a pending command or answer an old host gate.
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
      // A card handed and one written are native effects: settlement writes each card handed.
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
  }

  /** Release native effects first, then run each relay/recovery continuation once per saved
   * state. A continuation leaving Dispatch, the native host and files unchanged is a fixed point. */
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
    // The broker sends each attempt's frame again where no live process acknowledged one.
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
