import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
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
import type { ContentBlock, SessionContext } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import { CHILD_SAVE_NOT_CONFIRMED, subagentMailKey } from "./ended-subagent-mail";
import { ENVOY_MESSAGE, withRepeatNote } from "./missed-messages";

function messageOf(entry: unknown): unknown {
  return typeof entry === "object" && entry !== null && "message" in entry ? entry.message : entry;
}

function identityOf(entry: unknown): HandledIdentity | undefined {
  const message = messageOf(entry);
  if (
    typeof message !== "object" ||
    message === null ||
    stringField(message, "customType") !== ENVOY_MESSAGE ||
    !("details" in message) ||
    typeof message.details !== "object" ||
    message.details === null ||
    !("subagentIdentity" in message.details)
  )
    return undefined;
  const parsed = HandledIdentitySchema.safeParse(message.details.subagentIdentity);
  return parsed.success ? parsed.data : undefined;
}

function matchingLine(entries: readonly unknown[], identity: HandledIdentity): number {
  return entries.findIndex((entry) => {
    const previous = identityOf(entry);
    return previous !== undefined && repeats(heldAs(previous, STILL_HELD), identity, 0);
  });
}

function answered(entries: readonly unknown[], identity: HandledIdentity): boolean {
  const line = matchingLine(entries, identity);
  return (
    line !== -1 &&
    entries.slice(line + 1).some((entry) => {
      const message = messageOf(entry);
      const reason = stringField(message, "stopReason");
      return (
        stringField(message, "role") === "assistant" && reason !== "aborted" && reason !== "error"
      );
    })
  );
}

interface PendingMail {
  readonly identity: HandledIdentity;
  context: SessionContext;
  readonly host: string;
  readonly written: PromiseWithResolvers<void>;
  readonly ended: AbortController;
  handed: boolean;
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

export class SubagentInbox {
  readonly #host: InboxHost;
  readonly #pending = new Map<string, PendingMail>();
  readonly #handled: { readonly identity: HandledIdentity; readonly at: number }[] = [];
  readonly #hold: StoreHold;
  readonly #outage: RecordsOutage;
  readonly #closed = new AbortController();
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
    mayBeRepeat = false
  ): Promise<void> {
    const key = subagentMailKey(identity);
    if (this.#pending.has(key))
      throw new Error("the task subagent is still writing this Envoy message");
    this.#forgetHandled();
    if (
      this.#handled.some(({ identity: previous }) =>
        repeats(heldAs(previous, STILL_HELD), identity, 0)
      )
    )
      return;
    const context = this.#host.context();
    if (context === undefined || !this.#host.open()) throw new Error("the task subagent is closed");
    const pending: PendingMail = {
      identity,
      context,
      host: context.sessionManager.getSessionId(),
      written: Promise.withResolvers<void>(),
      ended: new AbortController(),
      handed: false,
    };
    void pending.written.promise.catch(() => undefined);
    this.#pending.set(key, pending);
    this.#outage.waits(pending.written.promise);
    try {
      const earlier = [...this.#pending.values()].flatMap((mail) =>
        mail !== pending && mail.saving !== undefined ? [mail.saving] : []
      );
      await this.#until(Promise.all(earlier));
      if (this.#hold.waiting()) {
        await this.#hold.ask(
          () => this.#save(context, pending.host),
          (work) => this.#until(work)
        );
        if (pending.ended.signal.aborted) throw pending.ended.signal.reason;
      }
      if (!this.#host.open()) throw new Error("the task subagent is closed");
      const entries = context.sessionManager.getEntries();
      if (answered(entries, identity)) this.#savePending(pending);
      else {
        const repeat = mayBeRepeat || matchingLine(entries, identity) !== -1;
        const words = repeat ? withRepeatNote(content) : content;
        pending.handed = true;
        const sending = this.#host.send(words, {
          subagentDelivery: key,
          subagentIdentity: identity,
        });
        if (sending === undefined && context.sessionManager.flushSyncThenConfirm === undefined) {
          this.#fallback();
          pending.written.resolve();
        } else if (sending !== undefined) void sending.catch(pending.written.reject);
      }
      await pending.written.promise;
      this.#handled.push({ identity, at: Date.now() });
    } finally {
      this.#pending.delete(key);
    }
  }

  written(message: unknown, context?: SessionContext): void {
    const identity = identityOf(message);
    if (identity === undefined) return;
    for (const pending of this.#pending.values()) {
      if (!repeats(heldAs(pending.identity, STILL_HELD), identity, 0)) continue;
      if (context !== undefined) {
        if (context.sessionManager.getSessionId() !== pending.host) continue;
        pending.context = context;
      }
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
          pending.written.reject(
            new Error("the task subagent closed before it received the message")
          );
          return;
        }
        try {
          if (pending.saving !== undefined) await pending.saving;
          else if (answered(pending.context.sessionManager.getEntries(), pending.identity)) {
            const saved = await this.#save(pending.context, pending.host, pending.identity);
            if (saved.kind === "unavailable") throw new Error(saved.reason);
            pending.written.resolve();
          } else {
            throw new Error("the task subagent closed before it answered the message");
          }
        } catch (error) {
          pending.written.reject(new Error(CHILD_SAVE_NOT_CONFIRMED, { cause: error }));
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

  #forgetHandled(): void {
    const passed = Date.now() - DELIVERY_DUPLICATE_WINDOW_MS;
    const kept = this.#handled.findIndex(({ at }) => at > passed);
    this.#handled.splice(0, kept === -1 ? this.#handled.length : kept);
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
        matchingLine(context.sessionManager.getEntries(), identity) === -1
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
      pending.written.resolve();
    })();
    void pending.saving.catch((error: unknown) => {
      if (!pending.ended.signal.aborted) pending.written.reject(error);
    });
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
