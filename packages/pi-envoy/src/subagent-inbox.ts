import { messageFor } from "@legion/envoy-client/errors";
import {
  type HandledIdentity,
  HandledIdentitySchema,
  heldAs,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery";
import { type RecordsOutage, recordsOutage } from "@legion/envoy-client/host/records-outage";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { LoopSlice } from "@legion/pi-shared/loop-slice";
import type { ContentBlock, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import { ChildRefusedError, MOST_COPIES, subagentMailKey } from "./ended-subagent-mail";
import { storedCardIdentity } from "./host-records";
import { ENVOY_MESSAGE, withRepeatNote } from "./missed-messages";

function messageOf(entry: unknown): unknown {
  return typeof entry === "object" && entry !== null && "message" in entry ? entry.message : entry;
}

type StoredMail =
  | { readonly given: HandledIdentity }
  | { readonly printed: HandledIdentity | undefined };

const storedMails = new WeakMap<object, StoredMail | null>();

function readStoredMail(message: object, sessionId: string): StoredMail | undefined {
  if (stringField(message, "customType") !== ENVOY_MESSAGE) return undefined;
  const details: unknown = "details" in message ? message.details : undefined;
  if (typeof details !== "object" || details === null) return undefined;
  if ("subagentIdentity" in details) {
    const parsed = HandledIdentitySchema.safeParse(details.subagentIdentity);
    return parsed.success ? { given: parsed.data } : undefined;
  }
  if (!("subagentDelivery" in details)) return undefined;
  const content = () => ("content" in message ? message.content : undefined);
  return { printed: storedCardIdentity(sessionId, details, content) };
}

function storedMail(message: object, sessionId: string): StoredMail | undefined {
  const known = storedMails.get(message);
  if (known !== undefined) return known ?? undefined;
  const mail = readStoredMail(message, sessionId);
  storedMails.set(message, mail ?? null);
  return mail;
}

function identityOf(entry: unknown, sessionId: string): HandledIdentity | undefined {
  const message = messageOf(entry);
  if (typeof message !== "object" || message === null) return undefined;
  const mail = storedMail(message, sessionId);
  if (mail === undefined) return undefined;
  if ("given" in mail) return mail.given;
  return mail.printed === undefined ? undefined : { ...mail.printed, sessionId };
}

function isLineOf(entry: unknown, identity: HandledIdentity): boolean {
  const previous = identityOf(entry, identity.sessionId);
  return previous !== undefined && repeats(heldAs(previous, STILL_HELD), identity, 0);
}

function linesOf(entries: readonly unknown[], identity: HandledIdentity): readonly number[] {
  return entries.flatMap((entry, index) => (isLineOf(entry, identity) ? [index] : []));
}

const READ_AHEAD = Symbol.for("legion.pi-envoy.subagent-inbox.read-ahead.v1");

interface AheadWork {
  readonly entries: readonly unknown[];
  readonly sessionId: string;
  readonly stop: AbortSignal;
  readonly read: PromiseWithResolvers<void>;
}

interface ReadingAhead {
  readonly queue: AheadWork[];
  pumping: boolean;
}

const shared = globalThis as typeof globalThis & { [READ_AHEAD]?: ReadingAhead };

async function pumpAhead(ahead: ReadingAhead): Promise<void> {
  const slice = new LoopSlice();
  try {
    for (let work = ahead.queue.shift(); work !== undefined; work = ahead.queue.shift()) {
      try {
        for (const entry of work.entries) {
          if (slice.spent) await slice.next();
          if (work.stop.aborted) break;
          identityOf(entry, work.sessionId);
        }
        work.read.resolve();
      } catch (error) {
        work.read.reject(error);
      }
    }
  } finally {
    ahead.pumping = false;
  }
}

function readAhead(
  entries: readonly unknown[],
  sessionId: string,
  stop: AbortSignal
): Promise<void> {
  shared[READ_AHEAD] ??= { queue: [], pumping: false };
  const ahead = shared[READ_AHEAD];
  const read = Promise.withResolvers<void>();
  ahead.queue.push({ entries, sessionId, stop, read });
  if (!ahead.pumping) {
    ahead.pumping = true;
    queueMicrotask(() => void pumpAhead(ahead));
  }
  return read.promise;
}

function isAnswer(message: unknown): boolean {
  const reason = stringField(message, "stopReason");
  return stringField(message, "role") === "assistant" && reason !== "aborted" && reason !== "error";
}

function answeredAfter(entries: readonly unknown[], line: number | undefined): boolean {
  return line !== undefined && entries.slice(line + 1).some((entry) => isAnswer(messageOf(entry)));
}

interface PendingMail {
  readonly identity: HandledIdentity;
  context: SessionContext;
  readonly host: string;
  readonly settled: PromiseWithResolvers<void>;
  readonly ended: AbortController;
  handed: boolean;
  saved: boolean;
  needsAnswer: boolean;
  saving?: Promise<void>;
}

interface InboxHost {
  context(): SessionContext | undefined;
  open(): boolean;
  send(
    content: string | readonly ContentBlock[],
    details: { readonly subagentDelivery: string; readonly subagentIdentity: HandledIdentity }
  ): void | Promise<void>;
  notice(text: string): void;
  log(message: string): void;
}

export function showSubagentNotice(
  pi: Pick<PiApi, "sendMessage">,
  context: Pick<SessionContext, "isIdle"> | undefined,
  content: string
): void {
  const isWorking = context?.isIdle?.() === false;
  void pi.sendMessage(
    { customType: ENVOY_MESSAGE, content, display: true, details: LOCAL_ENVOY_NOTICE },
    { deliverAs: isWorking ? "aside" : "steer", triggerTurn: false }
  );
}

export class SubagentInbox {
  readonly #host: InboxHost;
  readonly #pending = new Map<string, PendingMail>();
  readonly #handled: HandledIdentity[] = [];
  readonly #hold: StoreHold;
  readonly #outage: RecordsOutage;
  readonly #closed = new AbortController();
  #loggedFallback = false;
  #turn: Promise<void> = Promise.resolve();

  constructor(host: InboxHost) {
    this.#host = host;
    this.#outage = recordsOutage({ show: host.notice, stopping: () => !host.open() });
    this.#hold = createStoreHold({
      awaitRetry: () => this.#pause(),
      refused: (answer, askedAt) =>
        this.#outage.refused(answer, "the subagent's conversation", askedAt),
      answered: () => this.#outage.answered(),
    });
  }

  async deliver(
    identity: HandledIdentity,
    content: string | readonly ContentBlock[],
    direct?: { readonly mayBeRepeat: boolean }
  ): Promise<void> {
    const key = subagentMailKey(identity);
    if (this.#pending.has(key)) throw new ChildRefusedError("at-work");
    if (this.#handled.some((previous) => repeats(heldAs(previous, STILL_HELD), identity, 0)))
      return;
    const context = this.#host.context();
    if (context === undefined || !this.#host.open()) throw new Error("the task subagent is closed");
    const pending: PendingMail = {
      identity,
      context,
      host: context.sessionManager.getSessionId(),
      settled: Promise.withResolvers<void>(),
      ended: new AbortController(),
      handed: false,
      saved: false,
      needsAnswer: direct !== undefined,
    };
    void pending.settled.promise.catch(() => undefined);
    this.#pending.set(key, pending);
    this.#outage.waits(pending.settled.promise);
    const turn = Promise.withResolvers<void>();
    const before = this.#turn;
    this.#turn = turn.promise;
    const reading = new AbortController();
    try {
      const arrived = [...this.#pending.values()].filter((mail) => mail !== pending);
      const read = readAhead(
        context.sessionManager.getEntries(),
        identity.sessionId,
        AbortSignal.any([reading.signal, this.#closed.signal])
      );
      await this.#until(Promise.all([read, before]));
      const earlier = arrived.flatMap((mail) => (mail.saving === undefined ? [] : [mail.saving]));
      await this.#until(Promise.all(earlier));
      if (this.#hold.waiting()) {
        await this.#hold.ask(
          () => this.#save(context, pending.host),
          (work) => this.#until(work)
        );
        if (pending.ended.signal.aborted) throw pending.ended.signal.reason;
      }
      if (!this.#host.open()) throw new Error("the task subagent is closed");
      if (pending.ended.signal.aborted) throw pending.ended.signal.reason;
      if (context.sessionManager.getSessionId() !== pending.host) {
        throw new Error("the task subagent's session changed before it got the message");
      }
      const entries = context.sessionManager.getEntries();
      const lines = linesOf(entries, identity);
      const copies = lines.length;
      if (answeredAfter(entries, lines[0])) {
        pending.needsAnswer = false;
        this.#savePending(pending);
      } else if (pending.needsAnswer && copies >= MOST_COPIES) {
        pending.settled.reject(new ChildRefusedError("had-twice"));
      } else {
        const repeat = direct?.mayBeRepeat === true || copies > 0;
        const words = repeat ? withRepeatNote(content) : content;
        pending.handed = true;
        const sending = this.#host.send(words, {
          subagentDelivery: key,
          subagentIdentity: identity,
        });
        if (sending === undefined && context.sessionManager.flushSyncThenConfirm === undefined) {
          this.#fallback();
          pending.saved = true;
          this.#settle(pending);
        } else if (sending !== undefined) {
          void sending.catch((error: unknown) => {
            if (pending.saving === undefined) pending.settled.reject(error);
          });
        }
      }
      turn.resolve();
      await pending.settled.promise;
      this.#handled.push(identity);
    } catch (error) {
      pending.settled.reject(error);
      throw error;
    } finally {
      void before.then(turn.resolve);
      reading.abort();
      this.#pending.delete(key);
    }
  }

  written(message: unknown, context?: SessionContext): void {
    const answers = isAnswer(message);
    for (const pending of this.#pending.values()) {
      if (context !== undefined && context.sessionManager.getSessionId() !== pending.host) continue;
      if (answers) {
        if (pending.saving === undefined) continue;
        pending.needsAnswer = false;
        this.#settle(pending);
        continue;
      }
      const identity = identityOf(message, pending.identity.sessionId);
      if (identity === undefined) continue;
      if (!repeats(heldAs(pending.identity, STILL_HELD), identity, 0)) continue;
      if (context !== undefined) pending.context = context;
      this.#savePending(pending);
    }
  }

  async close(): Promise<void> {
    this.#closed.abort(new Error("the task subagent is closing"));
    this.#outage.close();
    await Promise.all(
      [...this.#pending.values()].map(async (pending) => {
        pending.ended.abort(new Error("the task subagent ended while saving its message"));
        if (!pending.handed && pending.saving === undefined) {
          pending.settled.reject(
            new Error("the task subagent closed before it received the message")
          );
          return;
        }
        let copies = 0;
        try {
          if (pending.saving !== undefined) await pending.saving;
          else {
            const saved = await this.#save(pending.context, pending.host, pending.identity);
            if (saved.kind === "unavailable") throw new Error(saved.reason);
          }
          const entries = pending.context.sessionManager.getEntries();
          const lines = linesOf(entries, pending.identity);
          copies = lines.length;
          if (copies === 0 || (pending.needsAnswer && !answeredAfter(entries, lines[0]))) {
            throw new Error("the task subagent closed before it answered the message");
          }
          pending.settled.resolve();
        } catch (error) {
          const refusal = copies >= MOST_COPIES ? "had-twice" : "stopped-unanswered";
          pending.settled.reject(new ChildRefusedError(refusal, undefined, { cause: error }));
        }
      })
    );
  }

  #fallback(): void {
    if (this.#loggedFallback) return;
    this.#loggedFallback = true;
    this.#host.log(
      "envoy: this Oh My Pi cannot say when a line is saved, so each line of this subagent counts as saved once it is written"
    );
  }

  async #save(
    context: SessionContext,
    host: string,
    identity?: HandledIdentity
  ): Promise<
    { readonly kind: "saved" } | { readonly kind: "unavailable"; readonly reason: string }
  > {
    if (context.sessionManager.flushSyncThenConfirm === undefined) {
      this.#fallback();
      return { kind: "saved" as const };
    }
    try {
      await confirmSessionSave(context.sessionManager);
      if (context.sessionManager.getSessionId() !== host) {
        throw new Error("the child's session changed while its store saved");
      }
      if (
        identity !== undefined &&
        context.sessionManager.getEntries().findLastIndex((entry) => isLineOf(entry, identity)) < 0
      ) {
        throw new Error("the child's journal does not list the message it was given");
      }
      return { kind: "saved" as const };
    } catch (error) {
      return { kind: "unavailable" as const, reason: messageFor(error) };
    }
  }

  #savePending(pending: PendingMail): void {
    if (pending.saving !== undefined) return;
    pending.saving = (async () => {
      const save = () => this.#save(pending.context, pending.host, pending.identity);
      try {
        await this.#hold.ask(save, (work) => this.#until(work, pending.ended.signal));
      } catch (error) {
        if (!pending.ended.signal.aborted) throw error;
        const final = await save();
        if (final.kind === "unavailable") throw new Error(final.reason);
      }
      pending.saved = true;
      this.#settle(pending);
    })();
    void pending.saving.catch((error: unknown) => {
      if (!pending.ended.signal.aborted) pending.settled.reject(error);
    });
  }

  #settle(pending: PendingMail): void {
    if (pending.saved && !pending.needsAnswer) pending.settled.resolve();
  }

  #until<T>(work: Promise<T>, signal = this.#closed.signal): Promise<T> {
    if (signal.aborted) {
      void work.catch(() => undefined);
      return Promise.reject(signal.reason);
    }
    const waiting = Promise.withResolvers<T>();
    const stop = () => waiting.reject(signal.reason);
    signal.addEventListener("abort", stop, { once: true });
    void work
      .then(waiting.resolve, waiting.reject)
      .finally(() => signal.removeEventListener("abort", stop));
    return waiting.promise;
  }

  async #pause(): Promise<void> {
    const ready = Promise.withResolvers<void>();
    const timer = setTimeout(ready.resolve, 250);
    try {
      await this.#until(ready.promise);
    } finally {
      clearTimeout(timer);
    }
  }
}
