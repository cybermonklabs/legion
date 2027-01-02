import { randomUUID } from "node:crypto";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type HandledIdentity,
  HandledIdentitySchema,
  type Held,
  heldAs,
  namesOf,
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
import {
  CardStoreFullError,
  cardBytes,
  cardForm,
  cardStoreRoot,
  eventCardForm,
  fitCard,
  isEventCardIdentity,
  isPersonCardIdentity,
  saveWholeCard,
} from "./card-room";
import { ChildRefusedError, MOST_COPIES, subagentMailKey } from "./ended-subagent-mail";
import { storedCardIdentity } from "./host-records";
import { ENVOY_MESSAGE, withRepeatNote } from "./missed-messages";

function messageOf(entry: unknown): unknown {
  return typeof entry === "object" && entry !== null && "message" in entry ? entry.message : entry;
}

<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
function identityOf(
  entry: unknown,
  sessionId: string
): { readonly identity: HandledIdentity; readonly legacy: boolean } | undefined {
  const message = messageOf(entry);
  if (
    typeof message !== "object" ||
    message === null ||
    stringField(message, "customType") !== ENVOY_MESSAGE ||
    !("details" in message)
  ) {
    return undefined;
  }
  const { details } = message;
  if (typeof details !== "object" || details === null) return undefined;
  if (!("subagentIdentity" in details)) {
    const identity = "subagentDelivery" in details ? cardIdentity(sessionId, message) : undefined;
    return identity === undefined ? undefined : { identity, legacy: true };
  }
  const parsed = HandledIdentitySchema.safeParse(details.subagentIdentity);
  return parsed.success ? { identity: parsed.data, legacy: false } : undefined;
=======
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
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
}

function isAnswer(message: unknown): boolean {
  const reason = stringField(message, "stopReason");
  return stringField(message, "role") === "assistant" && reason !== "aborted" && reason !== "error";
}

<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
interface IndexedCard {
  readonly ordinal: number;
  readonly held: Held;
}

const entryKey = (entry: unknown): unknown => stringField(entry, "id") ?? entry;

const entriesOf = ({ sessionManager }: SessionContext): readonly unknown[] =>
  sessionManager.getEntriesView?.() ?? sessionManager.getEntries();

class SubagentJournal {
  readonly #cards = new Map<string, IndexedCard[]>();
  readonly #legacy = new Map<string, IndexedCard[]>();
  #host = "";
  #length = 0;
  #first: unknown;
  #last: unknown;
  #lastAnswer = -1;
  revision = 0;

  read(host: string, entries: readonly unknown[]): void {
    const samePrefix =
      host === this.#host &&
      entries.length >= this.#length &&
      (this.#length === 0 ||
        (this.#first === entryKey(entries[0]) &&
          this.#last === entryKey(entries[this.#length - 1])));
    if (samePrefix && entries.length === this.#length) return;
    if (!samePrefix) {
      this.#host = host;
      this.#length = 0;
      this.#lastAnswer = -1;
      this.#cards.clear();
      this.#legacy.clear();
    }
    for (let ordinal = this.#length; ordinal < entries.length; ordinal += 1) {
      const entry = entries[ordinal];
      if (isAnswer(messageOf(entry))) this.#lastAnswer = ordinal;
      const card = identityOf(entry, host);
      if (card === undefined) continue;
      const index = card.legacy ? this.#legacy : this.#cards;
      const row = { ordinal, held: heldAs(card.identity, STILL_HELD) };
      for (const { text } of namesOf(card.identity)) {
        const rows = index.get(text);
        if (rows === undefined) index.set(text, [row]);
        else rows.push(row);
      }
    }
    this.#length = entries.length;
    this.#first = entryKey(entries[0]);
    this.#last = entryKey(entries[this.#length - 1]);
    this.revision += 1;
  }

  lines(identity: HandledIdentity): readonly number[] {
    const matches = new Set<number>();
    this.#match(this.#cards, identity, matches);
    if (this.#legacy.size > 0) {
      this.#match(this.#legacy, { ...identity, sessionId: this.#host }, matches);
    }
    return [...matches].sort((left, right) => left - right);
  }

  answeredAfter(ordinal: number | undefined): boolean {
    return ordinal !== undefined && this.#lastAnswer > ordinal;
  }

  #match(
    index: ReadonlyMap<string, readonly IndexedCard[]>,
    identity: HandledIdentity,
    matches: Set<number>
  ): void {
    for (const { text } of namesOf(identity)) {
      for (const { ordinal, held } of index.get(text) ?? []) {
        if (!matches.has(ordinal) && repeats(held, identity, 0)) matches.add(ordinal);
      }
    }
  }
=======
function answeredAfter(entries: readonly unknown[], line: number | undefined): boolean {
  return line !== undefined && entries.slice(line + 1).some((entry) => isAnswer(messageOf(entry)));
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
}

interface PendingMail {
  readonly identity: HandledIdentity;
  context: SessionContext;
  readonly host: string;
  readonly settled: PromiseWithResolvers<void>;
  readonly ended: AbortController;
  handedAfterCopies?: number;
  handedAfterEntries?: number;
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
        return saveWholeCard(cardStoreRoot(), sessionID, eventId, text);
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
  readonly #journal = new SubagentJournal();
  readonly #unreceipted = new Set<PendingMail>();
  #receiptPoll: Timer | undefined;
  #reconciledRevision = -1;
  #eventTail = Promise.resolve();
  #room: (() => void) | undefined;
  #unwrittenBytes = 0;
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
<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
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
=======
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
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
        });
      } finally {
        eventTurn?.resolve();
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
      if (this.#unreceipted.delete(pending) && this.#unreceipted.size === 0) {
        this.#stopReceiptPoll();
      }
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
      const identity = identityOf(message, pending.identity.sessionId)?.identity;
      if (identity === undefined) continue;
      if (!repeats(heldAs(pending.identity, STILL_HELD), identity, 0)) continue;
      if (context !== undefined) pending.context = context;
      this.#savePending(pending);
    }
  }

  contextCleared(): void {
    const context = this.#host.context();
    if (context === undefined) return;
    let journal: SubagentJournal | undefined;
    let resetAt = -1;
    try {
      resetAt = entriesOf(context).findLastIndex(
        (entry) => stringField(entry, "type") === "reset_boundary"
      );
      journal = this.#readJournal(context);
      this.#reconciledRevision = -1;
      this.#saveHandedFromJournal(context, journal);
    } catch {}
    for (const pending of this.#unreceipted) {
      const before = pending.handedAfterCopies;
      if (before === undefined || pending.saving !== undefined) continue;
      if ((pending.handedAfterEntries ?? Number.POSITIVE_INFINITY) > resetAt) continue;
      if (journal?.lines(pending.identity)[before] !== undefined) continue;
      pending.settled.reject(new ChildRefusedError("at-work"));
    }
  }

  async close(): Promise<void> {
    this.#closed.abort(new Error("the task subagent is closing"));
    this.#stopReceiptPoll();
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
<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
          const journal = this.#readJournal(pending.context);
          const lines = journal.lines(pending.identity);
          copies = lines.length;
          if (copies === 0 || (pending.needsAnswer && !journal.answeredAfter(lines[0]))) {
=======
          const entries = pending.context.sessionManager.getEntries();
          const lines = linesOf(entries, pending.identity);
          copies = lines.length;
          if (copies === 0 || (pending.needsAnswer && !answeredAfter(entries, lines[0]))) {
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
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
      const journal = this.#readJournal(context);
      const lines = journal.lines(identity);
      const copies = lines.length;
      if (journal.answeredAfter(lines[0])) {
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
        this.#saveHandedFromJournal(context, journal);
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
    pending.handedAfterEntries = entriesOf(pending.context).length;
    pending.unwrittenBytes = cardBytes(content);
    this.#unwrittenBytes += pending.unwrittenBytes;
    this.#unreceipted.add(pending);
    this.#receiptPoll ??= setInterval(() => this.#pollReceipts(), 250);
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

  #readJournal(context: SessionContext): SubagentJournal {
    this.#journal.read(context.sessionManager.getSessionId(), entriesOf(context));
    return this.#journal;
  }

  #pollReceipts(): void {
    if (this.#closed.signal.aborted || !this.#host.open()) return;
    const context = this.#host.context();
    if (context === undefined) return;
    let journal: SubagentJournal;
    try {
      journal = this.#readJournal(context);
    } catch {
      return;
    }
    this.#saveHandedFromJournal(context, journal);
  }

  #stopReceiptPoll(): void {
    clearInterval(this.#receiptPoll);
    this.#receiptPoll = undefined;
  }

  #saveHandedFromJournal(context: SessionContext, journal: SubagentJournal): void {
    if (journal.revision === this.#reconciledRevision) return;
    this.#reconciledRevision = journal.revision;
    const host = context.sessionManager.getSessionId();
    for (const pending of this.#unreceipted) {
      const before = pending.handedAfterCopies;
      if (before === undefined || pending.host !== host) continue;
      const written = journal.lines(pending.identity)[before];
      if (written === undefined || (pending.needsAnswer && !journal.answeredAfter(written))) {
        continue;
      }
      pending.needsAnswer = false;
      if (pending.saving === undefined) {
        pending.context = context;
        this.#savePending(pending, before);
      } else {
        this.#settle(pending);
      }
    }
  }

  async #waitForRoom(): Promise<void> {
    const ready = Promise.withResolvers<void>();
    this.#room = ready.resolve;
    try {
      await this.#until(ready.promise);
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
<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
        this.#readJournal(context).lines(identity).length <= copiesBefore
=======
        context.sessionManager.getEntries().findLastIndex((entry) => isLineOf(entry, identity)) < 0
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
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
