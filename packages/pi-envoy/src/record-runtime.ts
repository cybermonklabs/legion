import {
  type ConsumerDeliverySnapshot,
  type ConsumerGapNotice,
  gapNoticeText,
} from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import { messageFor } from "@legion/envoy-client/errors";
import { deliveryTarget } from "@legion/envoy-client/host/frame-identity";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  createDeliveryCoordinator,
  type DeliveryRequest,
} from "@legion/envoy-client/host/record-delivery";
import type {
  Binding,
  CompletionPayload,
  DeliveryWork,
  DispatchAnswer,
  HostRead,
  HostRecordKind,
  HostRecordPayloads,
  ImportedOutcome,
  RecordView,
} from "@legion/envoy-client/host/records";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { MessageReceipt, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  cardDetails,
  createEntryRecords,
  entryReceipt,
  type HandledOutcome,
  hostRecord,
  type RecordHost,
} from "./host-records";
import { hostRecordsProof } from "./host-records-proof";
import { ENVOY_MESSAGE } from "./missed-messages";
import { followChange, relayPosition, takeOverRecords } from "./record-takeover";

const STORE_RETRY_MS = 250;
const ROW_WAIT_FIRST_MS = 25;
const ROW_WAIT_MS = 1_000;
const OUTAGE_LINE_MS = 60_000;
/**
 * How long a card can go on after its relay closed, so that a store that never answers does not hold
 * its frame for ever. One try of Oh My Pi to store a row ends within this time.
 */
const CARD_WAIT_MS = 30_000;

type ConfirmedSend = NonNullable<PiApi["sendMessageConfirmed"]>;
export type CardMessage = Parameters<ConfirmedSend>[0];
export type CardOptions = Omit<Parameters<ConfirmedSend>[1], "binding">;

export type RuntimeDelivery = Omit<DeliveryRequest<HandledOutcome>, "binding">;

export class RecordsClosedError extends Error {
  override readonly name = "RecordsClosedError";

  constructor() {
    super("the session no longer writes the journal of these records");
  }
}

/** One session's records, and the waits that its deliveries share. */
export interface RecordRuntime {
  readonly binding: Binding;
  readonly confirmed: boolean;
  /** Reads what the journal holds, and takes an older plugin's state over, in one try. */
  open(): Promise<HostRead<RecordView>>;
  /** Saves once that this build ran first here, before a later start finds the journal in use. */
  begin(): Promise<void>;
  view(): Promise<RecordView>;
  save<Kind extends HostRecordKind>(kind: Kind, payload: HostRecordPayloads[Kind]): Promise<void>;
  complete(identity: HandledIdentity, outcome: HandledOutcome): Promise<void>;
  deliver(request: RuntimeDelivery): DeliveryWork<HandledOutcome | ImportedOutcome>;
  /** Waits while a functional proof holds or refuses this step. Without a proof it does not wait. */
  reach(step: "before-hand" | "before-spawn", identity: HandledIdentity): Promise<void>;
  /** Hands a confirming host one card, and resolves once its journal holds the row. */
  showCard(
    identity: HandledIdentity,
    message: CardMessage,
    options: CardOptions
  ): Promise<HandledOutcome>;
  /** What the journal shows of a message, once its row is saved. */
  shown(identity: HandledIdentity): Promise<HandledOutcome | undefined>;
  /** The row of a message that the host reported as written. */
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  answered(delivery: DispatchDelivery): DispatchAnswer;
  gap(notice: ConsumerGapNotice, gapId: string): Promise<void>;
  saveFollows(state: LedgerState): Promise<void>;
  savePosition(position: ConsumerDeliverySnapshot): void;
  /** Notes a row that came after its message was told as not known. The outcome stays. */
  confirmLateRows(): Promise<void>;
  branchMoved(): void;
  /** Whether Oh My Pi took the card of this message and has not said what became of it. */
  cardOut(identity: HandledIdentity): boolean;
  /** Ends every wait but those for the cards that are out, which end by themselves or by their limit. */
  leave(): void;
  /** Ends every wait at once. */
  close(): void;
}

export interface RecordRuntimeOptions {
  readonly host: RecordHost;
  readonly manager: SessionContext["sessionManager"];
  readonly log: (message: string, detail: Readonly<Record<string, unknown>>) => void;
}

interface Unavailable {
  readonly kind: "unavailable";
  readonly reason: string;
}

function isUnavailable(answer: { readonly kind: string }): answer is Unavailable {
  return answer.kind === "unavailable";
}

export function createRecordRuntime(options: RecordRuntimeOptions): RecordRuntime {
  const { host, log } = options;
  const records = createEntryRecords(host, options.manager);
  const { binding, journal, store } = records;
  const lifetime = new AbortController();
  const { signal } = lifetime;
  let outage: { readonly reason: string; readonly at: number } | undefined;

  /** Outlasts `lifetime` for the cards that Oh My Pi took before the records closed. */
  const cards = new AbortController();
  /** The messages whose cards Oh My Pi took and has not answered for. */
  const cardsOut = new Set<HandledIdentity>();

  const untilClosed = <T>(work: Promise<T>, closed: AbortSignal = signal): Promise<T> => {
    const { promise, resolve, reject } = Promise.withResolvers<T>();
    const stop = (): void => reject(closed.reason);
    if (closed.aborted) stop();
    else closed.addEventListener("abort", stop, { once: true });
    void work.then(resolve, reject).finally(() => closed.removeEventListener("abort", stop));
    return promise;
  };
  const pause = async (ms: number, closed?: AbortSignal): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const timer = setTimeout(resolve, ms);
    try {
      await untilClosed(promise, closed);
    } finally {
      clearTimeout(timer);
    }
  };
  const waitOut = async (reason: string, closed?: AbortSignal): Promise<void> => {
    if (!records.isOpen()) throw new RecordsClosedError();
    const now = Date.now();
    if (outage?.reason !== reason || now - outage.at >= OUTAGE_LINE_MS) {
      outage = { reason, at: now };
      log("envoy: deliveries wait for this session's records", {
        error: reason,
        sessionID: binding.sessionId,
      });
    }
    await pause(STORE_RETRY_MS, closed);
  };
  /** Asks until the journal answers. Only the session's own end stops it. */
  const settled = async <Answer extends { readonly kind: string }>(
    ask: () => Promise<Answer | Unavailable>,
    closed?: AbortSignal
  ): Promise<Answer> => {
    for (;;) {
      const answer = await untilClosed(ask(), closed);
      if (!isUnavailable(answer)) return answer;
      await waitOut(answer.reason, closed);
    }
  };

  const view = async (): Promise<RecordView> => {
    const read = await settled(() => store.read(binding));
    if (read.kind !== "found") throw new Error("the journal lists no entries");
    return read.value;
  };
  const save: RecordRuntime["save"] = async (kind, payload) => {
    const record = hostRecord<HostRecordKind>(binding, kind, payload, Date.now());
    if (store.capability === "confirmed") {
      await settled(() => store.append(binding, [record]));
    } else {
      await settled(() => store.append(binding, [record]));
    }
  };
  const complete = (identity: HandledIdentity, outcome: HandledOutcome): Promise<void> =>
    save("completion", {
      identity,
      confirmation: store.capability,
      outcome,
    } as CompletionPayload);

  const shown = async (
    identity: HandledIdentity,
    closed?: AbortSignal
  ): Promise<HandledOutcome | undefined> => {
    for (;;) {
      const row = await settled(() => store.findRow(binding, identity), closed);
      if (row.kind !== "found") return undefined;
      if (store.capability !== "confirmed") {
        return { kind: "conversation", shown: true, row: row.value, writtenAt: Date.now() };
      }
      const confirmed = await settled(() => store.confirmRow(binding, row.value), closed);
      if (confirmed.kind === "found") {
        return { kind: "conversation", shown: true, effect: confirmed.value };
      }
    }
  };

  const awaitRow = async (
    identity: HandledIdentity,
    closed?: AbortSignal
  ): Promise<HandledOutcome> => {
    for (let wait = ROW_WAIT_FIRST_MS; ; wait = Math.min(wait * 2, ROW_WAIT_MS)) {
      const row = await shown(identity, closed);
      if (row !== undefined) return row;
      await pause(wait, closed);
    }
  };

  const reach: RecordRuntime["reach"] = async (step, identity) => {
    await settled(
      async () =>
        (await hostRecordsProof(step, { binding, identity })) ?? { kind: "found" as const }
    );
  };

  /** What became of a card that Oh My Pi took, which a close of the relay does not decide. */
  const cardOutcome = async (
    identity: HandledIdentity,
    receipt: MessageReceipt
  ): Promise<HandledOutcome> => {
    const closed = cards.signal;
    await untilClosed(receipt.admitted, closed);
    let stored: Awaited<typeof receipt.durable> | undefined;
    let durableError: unknown;
    try {
      stored = await untilClosed(receipt.durable, closed);
    } catch (error) {
      if (closed.aborted) throw error;
      durableError = error;
    }
    if (durableError !== undefined) {
      // A queued card withdrawn on abort or journal switch never enters the journal; rethrow so
      // the relay releases the frame instead of waiting for a row that will never appear.
      const existing = await shown(identity, closed);
      if (existing !== undefined) return existing;
      throw durableError;
    }
    const row = stored === undefined ? undefined : await records.rowOf(stored.entryId);
    if (row?.kind !== "found") return awaitRow(identity, closed);
    await settled(
      async () =>
        (await hostRecordsProof("after-confirmRow", { binding, identity, row: row.value })) ?? row,
      closed
    );
    return {
      kind: "conversation",
      shown: true,
      effect: {
        kind: "conversation",
        row: row.value,
        receipt: entryReceipt(row.value),
        confirmedAt: Date.now(),
      },
    };
  };

  let begun: Promise<void> | undefined;
  const begin = (): Promise<void> => {
    begun ??= (async () => {
      if ((await view()).initialization !== undefined) return;
      await save("initialization", { firstUpgradedAt: 0, checkpoint: { sources: [] } });
    })().catch((error: unknown) => {
      begun = undefined;
      throw error;
    });
    return begun;
  };

  const showCard: RecordRuntime["showCard"] = async (identity, message, sendOptions) => {
    const send = host.sendMessageConfirmed;
    if (journal === undefined || send === undefined) {
      throw new Error("this host confirms no message");
    }
    // Oh My Pi's first confirmation of a journal can wait for other sessions' writes. A card holds the
    // model's requests while it waits, and an entry holds none.
    await begin();
    await reach("before-hand", identity);
    cardsOut.add(identity);
    try {
      return await cardOutcome(identity, send(message, { ...sendOptions, binding: journal }));
    } finally {
      cardsOut.delete(identity);
    }
  };

  const coordinator = createDeliveryCoordinator({ records: store, awaitRetry: waitOut });

  let stateWrites: Promise<void> = Promise.resolve();
  const inOrder = (write: () => Promise<void>): Promise<void> => {
    const run = stateWrites.then(write);
    stateWrites = run.catch(() => undefined);
    return run;
  };
  let position: ConsumerDeliverySnapshot | undefined;
  let savedTimes = "";

  return {
    binding,
    confirmed: store.capability === "confirmed",
    open: () => takeOverRecords(records, Date.now()),
    begin,
    view,
    save,
    complete,
    deliver(request) {
      const closing =
        request.signal === undefined ? signal : AbortSignal.any([signal, request.signal]);
      const delivery = new AbortController();
      const end = (): void => {
        const last = cardsOut.has(request.identity) ? cards.signal : closing;
        if (last.aborted) delivery.abort(last.reason);
        else last.addEventListener("abort", () => delivery.abort(last.reason), { once: true });
      };
      if (closing.aborted) end();
      else closing.addEventListener("abort", end, { once: true });
      const work = coordinator.deliver({ ...request, binding, signal: delivery.signal });
      const settle = (): void => closing.removeEventListener("abort", end);
      void work.effect.then(settle, settle);
      return work;
    },
    reach,
    showCard,
    shown,
    async written(identity) {
      if (store.capability === "confirmed") return awaitRow(identity);
      // This host reports a message a moment before it lists the message's entry.
      const listed = Promise.withResolvers<void>();
      setImmediate(listed.resolve);
      await listed.promise;
      const row = await shown(identity);
      if (row !== undefined) return row;
      return {
        kind: "conversation",
        shown: true,
        row: {
          binding,
          journal: { journalId: binding.journalId, incarnation: binding.journalId },
          location: { kind: "entry", entryId: `unlisted:${identity.eventId ?? ""}`, ordinal: 0 },
        },
        writtenAt: Date.now(),
      };
    },
    answered: (delivery) => ({
      kind: "dispatch-answer",
      resource: delivery.resource,
      id: delivery.id,
      attempt: delivery.attempt,
      target: deliveryTarget(binding.sessionId, delivery),
      mode: delivery.mode,
      confirmedAt: Date.now(),
    }),
    async gap(notice, gapId) {
      if ((await view()).gaps.has(gapId)) return;
      const content = gapNoticeText(notice);
      const identity: HandledIdentity = {
        sessionId: binding.sessionId,
        source: "envoy",
        sessionMail: true,
        sender: "envoy",
        words: notice.message,
        eventId: `gap:${gapId}`,
      };
      const outcome = await coordinator.deliver({
        binding,
        identity,
        signal,
        effect: () => ({
          admitted: Promise.resolve(),
          effect: showCard(
            identity,
            {
              customType: ENVOY_MESSAGE,
              content,
              display: true,
              details: { ...LOCAL_ENVOY_NOTICE, envoyIdentity: cardDetails(identity, content) },
            },
            { deliverAs: "nextTurn", triggerTurn: false }
          ),
        }),
      }).effect;
      if (outcome.kind !== "conversation" || !("effect" in outcome)) {
        throw new Error("the gap's notice has no saved row");
      }
      await save("gap", { gapId, effect: outcome.effect, detail: notice.message });
    },
    saveFollows: (state) => inOrder(() => save("follow-change", followChange(state))),
    savePosition(next) {
      position = next;
      inOrder(async () => {
        const newest = position;
        if (newest === undefined) return;
        position = undefined;
        const { resume, ...times } = newest;
        const serialized = JSON.stringify(times);
        const { consumer, sequence, ...rest } = relayPosition(newest);
        // The times rarely change, and each finished message saves a position.
        const unchanged = resume !== undefined && serialized === savedTimes;
        await save("relay-position", { consumer, sequence, ...(unchanged ? {} : rest) });
        savedTimes = serialized;
      }).catch((error: unknown) => {
        if (signal.aborted) return;
        log("envoy: the relay position was not saved", {
          error: messageFor(error),
          sessionID: binding.sessionId,
        });
      });
    },
    async confirmLateRows() {
      for (const saved of (await view()).completions) {
        if (saved.outcome.kind !== "stop-not-known" || saved.displayEffect !== undefined) continue;
        const late = await shown(saved.identity);
        if (late?.kind !== "conversation" || !("effect" in late)) continue;
        await save("display-confirmed", { completionId: saved.id, effect: late.effect });
      }
    },
    branchMoved: records.branchMoved,
    cardOut: (identity) => cardsOut.has(identity),
    leave() {
      lifetime.abort(new RecordsClosedError());
      setTimeout(() => cards.abort(new RecordsClosedError()), CARD_WAIT_MS).unref();
    },
    close() {
      lifetime.abort(new RecordsClosedError());
      cards.abort(new RecordsClosedError());
    },
  };
}
