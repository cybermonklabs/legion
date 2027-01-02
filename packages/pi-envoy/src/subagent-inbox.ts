import type { PullRequestCardHandoff } from "@legion/envoy-client/delivery";
import { messageFor } from "@legion/envoy-client/errors";
import {
  type HandledIdentity,
  HandledIdentitySchema,
  heldAs,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery";
import { PullRequestChecksEvidenceSchema } from "@legion/envoy-client/host/records-native";
import { type RecordsOutage, recordsOutage } from "@legion/envoy-client/host/records-outage";
import {
  createPullRequestMemory,
  type PullRequestChecksEvidence,
  restorePullRequestChecksEvidence,
} from "@legion/envoy-client/pull-request-view";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { ContentBlock, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import { ChildRefusedError, MOST_COPIES, subagentMailKey } from "./ended-subagent-mail";
import { cardIdentity } from "./host-records";
import { ENVOY_MESSAGE, withRepeatNote } from "./missed-messages";

const SUBAGENT_CHECKS = "envoy-subagent-checks";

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
    details: {
      readonly subagentDelivery: string;
      readonly subagentIdentity: HandledIdentity;
      readonly pullRequestChecks?: PullRequestChecksEvidence;
    },
    startsTurn: boolean
  ): void | Promise<void>;
  appendChecks?(type: string, evidence: PullRequestChecksEvidence): void;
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
  readonly pullRequests = createPullRequestMemory();
  readonly #host: InboxHost;
  readonly #pending = new Map<string, PendingMail>();
  readonly #handled: HandledIdentity[] = [];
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

  restoreChecks(context: SessionContext): void {
    for (const entry of context.sessionManager.getEntries()) {
      const message = messageOf(entry);
      const receipt =
        typeof message === "object" && message !== null && "details" in message
          ? message.details
          : undefined;
      const data =
        typeof entry === "object" &&
        entry !== null &&
        "data" in entry &&
        stringField(entry, "customType") === SUBAGENT_CHECKS
          ? entry.data
          : typeof receipt === "object" &&
              receipt !== null &&
              "pullRequestChecks" in receipt &&
              identityOf(entry, context.sessionManager.getSessionId()) !== undefined
            ? receipt.pullRequestChecks
            : undefined;
      if (data === undefined) continue;
      const checked = PullRequestChecksEvidenceSchema.safeParse(data);
      if (checked.success) restorePullRequestChecksEvidence(this.pullRequests, checked.data);
    }
  }

  async deliver(
    identity: HandledIdentity,
    content: string | readonly ContentBlock[],
    direct?: { readonly mayBeRepeat: boolean },
    handoff?: PullRequestCardHandoff,
    checksEvidence?: (offered?: boolean) => PullRequestChecksEvidence | undefined,
    startsTurn = true
  ): Promise<boolean> {
    const key = subagentMailKey(identity);
    if (this.#pending.has(key)) throw new ChildRefusedError("at-work");
    if (this.#handled.some((previous) => repeats(heldAs(previous, STILL_HELD), identity, 0)))
      return true;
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
      const copies = linesOf(entries, identity).length;
      if (answered(entries, identity)) {
        pending.needsAnswer = false;
        this.#savePending(pending);
      } else if (pending.needsAnswer && copies >= MOST_COPIES) {
        pending.settled.reject(new ChildRefusedError("had-twice"));
      } else {
        const prepared =
          handoff === undefined ? content : handoff(typeof content === "string" ? content : "");
        const shown =
          prepared instanceof Promise
            ? await this.#until(prepared, pending.ended.signal)
            : prepared;
        if (shown === undefined) {
          const evidence = checksEvidence?.();
          if (evidence?.confirmedAt !== undefined && this.#host.appendChecks !== undefined) {
            this.#host.appendChecks(SUBAGENT_CHECKS, {
              key: evidence.key,
              confirmedAt: evidence.confirmedAt,
            });
            await this.#hold.ask(
              () => this.#save(context, pending.host),
              (work) => this.#until(work, pending.ended.signal)
            );
          }
          pending.settled.resolve();
          return false;
        }
        const repeat = direct?.mayBeRepeat === true || copies > 0;
        const words = repeat ? withRepeatNote(shown) : shown;
        pending.handed = true;
        const evidence = checksEvidence?.(true);
        const sending = this.#host.send(
          words,
          {
            subagentDelivery: key,
            subagentIdentity: identity,
            ...(evidence === undefined ? {} : { pullRequestChecks: evidence }),
          },
          startsTurn
        );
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
      await pending.settled.promise;
      this.#handled.push(identity);
      return true;
    } finally {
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
        linesOf(context.sessionManager.getEntries(), identity).length === 0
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
