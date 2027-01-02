import { randomUUID } from "node:crypto";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
import type { ContentBlock, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import {
  CardStoreFullError,
  cardBytes,
  cardForm,
  eventCardForm,
  fitCard,
  isEventCardIdentity,
  isPersonCardIdentity,
  saveWholeCard,
} from "./card-room";
import { ChildRefusedError, MOST_COPIES, subagentMailKey } from "./ended-subagent-mail";
import { cardIdentity } from "./host-records";
import { ENVOY_MESSAGE, withRepeatNote } from "./missed-messages";

function messageOf(entry: unknown): unknown {
  return typeof entry === "object" && entry !== null && "message" in entry ? entry.message : entry;
}

function identityOf(entry: unknown, sessionId: string): HandledIdentity | undefined {
  const message = messageOf(entry);
  if (
    typeof message !== "object" ||
    message === null ||
    stringField(message, "customType") !== ENVOY_MESSAGE ||
    !("details" in message) ||
    typeof message.details !== "object" ||
    message.details === null
  )
    return undefined;
  if (!("subagentIdentity" in message.details)) {
    return "subagentDelivery" in message.details ? cardIdentity(sessionId, message) : undefined;
  }
  const parsed = HandledIdentitySchema.safeParse(message.details.subagentIdentity);
  return parsed.success ? parsed.data : undefined;
}

function linesOf(entries: readonly unknown[], identity: HandledIdentity): readonly number[] {
  return entries.flatMap((entry, index) => {
    const previous = identityOf(entry, identity.sessionId);
    return previous !== undefined && repeats(heldAs(previous, STILL_HELD), identity, 0)
      ? [index]
      : [];
  });
}

function isAnswer(message: unknown): boolean {
  const reason = stringField(message, "stopReason");
  return stringField(message, "role") === "assistant" && reason !== "aborted" && reason !== "error";
}

function answered(entries: readonly unknown[], identity: HandledIdentity): boolean {
  const [line] = linesOf(entries, identity);
  return line !== undefined && entries.slice(line + 1).some((entry) => isAnswer(messageOf(entry)));
}

interface PendingMail {
  readonly identity: HandledIdentity;
  context: SessionContext;
  readonly host: string;
  readonly settled: PromiseWithResolvers<void>;
  readonly ended: AbortController;
  handedAfterCopies?: number;
  saved: boolean;
  needsAnswer: boolean;
  unwrittenBytes: number;
  saving?: Promise<void>;
}

interface InboxHost {
  context(): SessionContext | undefined;
  open(): boolean;
  keepWhole?(identity: HandledIdentity, text: string): string | undefined;
  send(
    content: string | readonly ContentBlock[],
    details: { readonly subagentDelivery: string; readonly subagentIdentity: HandledIdentity }
  ): void | Promise<void>;
  notice(text: string): void;
  log(message: string): void;
}

export function showSubagentNotice(
  pi: Pick<PiApi, "sendMessage">,
  context:
    | (Pick<SessionContext, "isIdle"> & Partial<Pick<SessionContext, "sessionManager">>)
    | undefined,
  content: string
): void {
  const isWorking = context?.isIdle?.() === false;
  const eventId = randomUUID();
  const words = fitCard(
    content,
    cardForm(cardBytes(content)),
    (text) => {
      try {
        const sessionID = context?.sessionManager?.getSessionId();
        if (sessionID === undefined) return undefined;
        return saveWholeCard(join(tmpdir(), "envoy-cards"), sessionID, eventId, text);
      } catch (error) {
        if (error instanceof CardStoreFullError) throw error;
        return undefined;
      }
    },
    { eventId, topic: "envoy notice" }
  );
  void pi.sendMessage(
    { customType: ENVOY_MESSAGE, content: words, display: true, details: LOCAL_ENVOY_NOTICE },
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
  #eventTail = Promise.resolve();
  #room: (() => void) | undefined;
  #unwrittenBytes = 0;
  #loggedFallback = false;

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
    direct?: { readonly mayBeRepeat: boolean },
    topic?: string,
    byPerson = false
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
      saved: false,
      needsAnswer: direct !== undefined,
      unwrittenBytes: 0,
    };
    void pending.settled.promise.catch(() => undefined);
    this.#pending.set(key, pending);
    this.#outage.waits(pending.settled.promise);
    const isEvent = direct === undefined && isEventCardIdentity(identity, byPerson);
    const eventTurn = isEvent ? Promise.withResolvers<void>() : undefined;
    const earlierEvent = this.#eventTail;
    if (eventTurn !== undefined) this.#eventTail = eventTurn.promise;
    try {
      try {
        const earlier = [...this.#pending.values()].flatMap((mail) =>
          mail !== pending && mail.saving !== undefined ? [mail.saving] : []
        );
        if (eventTurn !== undefined) await earlierEvent;
        await this.#until(Promise.all(earlier));
        await this.#place(pending, {
          key,
          content,
          isEvent,
          byPerson,
          mayBeRepeat: direct?.mayBeRepeat === true,
          topic,
        });
      } finally {
        eventTurn?.resolve();
      }
      await pending.settled.promise;
      this.#handled.push(identity);
    } catch (error) {
      pending.settled.reject(error);
      throw error;
    } finally {
      this.#pending.delete(key);
      this.#freeRoom(pending);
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
        if (pending.handedAfterCopies === undefined && pending.saving === undefined) {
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
          copies = linesOf(entries, pending.identity).length;
          if (copies === 0 || (pending.needsAnswer && !answered(entries, pending.identity))) {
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

  async #place(
    pending: PendingMail,
    {
      key,
      content,
      isEvent,
      byPerson,
      mayBeRepeat,
      topic,
    }: {
      readonly key: string;
      readonly content: string | readonly ContentBlock[];
      readonly isEvent: boolean;
      readonly byPerson: boolean;
      readonly mayBeRepeat: boolean;
      readonly topic: string | undefined;
    }
  ): Promise<void> {
    const { context, identity } = pending;
    for (;;) {
      if (this.#hold.waiting()) {
        await this.#hold.ask(
          () => this.#save(context, pending.host),
          (work) => this.#until(work)
        );
      }
      pending.ended.signal.throwIfAborted();
      if (!this.#host.open()) throw new Error("the task subagent is closed");
      if (pending.saving !== undefined) return;
      const entries = context.sessionManager.getEntries();
      const copies = linesOf(entries, identity).length;
      if (answered(entries, identity)) {
        pending.needsAnswer = false;
        this.#savePending(pending);
        return;
      }
      if (pending.needsAnswer && copies >= MOST_COPIES) {
        throw new ChildRefusedError("had-twice");
      }
      const words = mayBeRepeat || copies > 0 ? withRepeatNote(content) : content;
      const bytes = cardBytes(words);
      const form = isEvent ? eventCardForm(bytes, this.#unwrittenBytes) : cardForm(bytes);
      if (form === undefined) {
        this.#saveHandedFromJournal(context, entries);
        await this.#waitForRoom();
        continue;
      }
      const fitted = isPersonCardIdentity(identity, byPerson)
        ? words
        : fitCard(words, form, (text) => this.#host.keepWhole?.(identity, text), {
            eventId: identity.eventId,
            topic,
            sender: identity.sender,
          });
      this.#send(pending, key, fitted, copies);
      return;
    }
  }

  #send(
    pending: PendingMail,
    key: string,
    content: string | readonly ContentBlock[],
    copies: number
  ): void {
    pending.handedAfterCopies = copies;
    pending.unwrittenBytes = cardBytes(content);
    this.#unwrittenBytes += pending.unwrittenBytes;
    const sending = this.#host.send(content, {
      subagentDelivery: key,
      subagentIdentity: pending.identity,
    });
    if (
      sending === undefined &&
      pending.context.sessionManager.flushSyncThenConfirm === undefined
    ) {
      this.#fallback();
    }
    void sending?.catch((error: unknown) => {
      if (pending.saving === undefined) pending.settled.reject(error);
    });
  }

  #saveHandedFromJournal(context: SessionContext, entries: readonly unknown[]): void {
    const host = context.sessionManager.getSessionId();
    for (const pending of this.#pending.values()) {
      const before = pending.handedAfterCopies;
      if (before === undefined || pending.saving !== undefined || pending.host !== host) continue;
      if (linesOf(entries, pending.identity).length <= before) continue;
      pending.context = context;
      this.#savePending(pending, before);
    }
  }

  async #waitForRoom(): Promise<void> {
    const ready = Promise.withResolvers<void>();
    this.#room = ready.resolve;
    try {
      await this.#pause(ready);
    } finally {
      this.#room = undefined;
    }
  }

  #freeRoom(pending: PendingMail): void {
    if (pending.unwrittenBytes === 0) return;
    this.#unwrittenBytes -= pending.unwrittenBytes;
    pending.unwrittenBytes = 0;
    this.#room?.();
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
    identity?: HandledIdentity,
    copiesBefore = 0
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
        linesOf(context.sessionManager.getEntries(), identity).length <= copiesBefore
      ) {
        throw new Error("the child's journal does not list the message it was given");
      }
      return { kind: "saved" as const };
    } catch (error) {
      return { kind: "unavailable" as const, reason: messageFor(error) };
    }
  }

  #savePending(pending: PendingMail, copiesBefore = 0): void {
    if (pending.saving !== undefined) return;
    pending.saving = (async () => {
      const save = () => this.#save(pending.context, pending.host, pending.identity, copiesBefore);
      try {
        await this.#hold.ask(save, (work) => this.#until(work, pending.ended.signal));
      } catch (error) {
        if (!pending.ended.signal.aborted) throw error;
        const final = await save();
        if (final.kind === "unavailable") throw new Error(final.reason);
      }
      pending.saved = true;
      this.#freeRoom(pending);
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

  async #pause(ready = Promise.withResolvers<void>()): Promise<void> {
    const timer = setTimeout(ready.resolve, 250);
    try {
      await this.#until(ready.promise);
    } finally {
      clearTimeout(timer);
    }
  }
}
