import {
  type ConsumerDeliverySnapshot,
  gapNoticeText,
  type KeyedGapNotice,
} from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import { messageFor } from "@legion/envoy-client/errors";
import { deliveryTarget } from "@legion/envoy-client/host/frame-identity";
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  createDeliveryCoordinator,
  createStoreHold,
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
  RowReference,
  Unavailable,
} from "@legion/envoy-client/host/records";
import type { RecordsOutage } from "@legion/envoy-client/host/records-outage";
import { followChange, relayPosition, savedFollows } from "@legion/envoy-client/host/saved-follows";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { MessageReceipt, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  createEntryRecords,
  entryReceipt,
  type HandledOutcome,
  hostRecord,
  type RecordHost,
} from "./host-records";
import {
  type HostRecordsProofOperation,
  hostRecordsProof,
  provenRecords,
} from "./host-records-proof";
import { ENVOY_MESSAGE, hasLastingId } from "./missed-messages";
import { takeOverRecords } from "./record-takeover";

const STORE_RETRY_MS = 250;
const ROW_WAIT_FIRST_MS = 25;
const ROW_WAIT_MS = 1_000;
const OUTAGE_LINE_MS = 60_000;
const CARD_WAIT_MS = 30_000;
const FIRST_ENTRY = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;
const RECORDS_PLACE = "Oh My Pi's session journal";

type ConfirmedSend = NonNullable<PiApi["sendMessageConfirmed"]>;
type CardMessage = Parameters<ConfirmedSend>[0];
type CardOptions = Omit<Parameters<ConfirmedSend>[1], "binding">;

type RuntimeDelivery = Omit<DeliveryRequest<HandledOutcome>, "binding">;

const gapIdOf = ({ stream_id, sequence }: KeyedGapNotice["key"]): string =>
  JSON.stringify([stream_id, sequence]);

export const gapEvent = (key: KeyedGapNotice["key"]): string => `gap:${gapIdOf(key)}`;

const noticeIdentity = (sessionId: string, eventId: string, content: string): HandledIdentity => ({
  sessionId,
  source: "envoy",
  sessionMail: true,
  sender: "envoy",
  wordsDigest: digestOfWords(content),
  eventId,
});

export const noticeDetails = (sessionId: string, eventId: string, content: string) =>
  hasLastingId(eventId)
    ? {
        ...LOCAL_ENVOY_NOTICE,
        envoyIdentity: noticeIdentity(sessionId, eventId, content),
      }
    : LOCAL_ENVOY_NOTICE;

class RecordsClosedError extends Error {
  override readonly name = "RecordsClosedError";

  constructor() {
    super("the session no longer writes the journal of these records");
  }
}

export interface RecordRuntime {
  readonly binding: Binding;
  readonly confirmed: boolean;
  open(): Promise<HostRead<RecordView>>;
  waits(answered: Promise<void>): void;
  begin(): Promise<void>;
  view(): Promise<RecordView>;
  save<Kind extends HostRecordKind>(kind: Kind, payload: HostRecordPayloads[Kind]): Promise<void>;
  saveEntry(customType: string, data: object): Promise<void>;
  complete(identity: HandledIdentity, outcome: HandledOutcome): Promise<void>;
  answering(): boolean;
  untilAnswering(): Promise<void>;
  deliver(request: RuntimeDelivery): DeliveryWork<HandledOutcome | ImportedOutcome>;
  reach(
    step: HostRecordsProofOperation,
    identity: HandledIdentity,
    row?: RowReference,
    closed?: AbortSignal
  ): Promise<void>;
  showCard(
    identity: HandledIdentity,
    message: CardMessage,
    options: CardOptions
  ): Promise<HandledOutcome>;
  shown(identity: HandledIdentity): Promise<HandledOutcome | undefined>;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<boolean>;
  answered(delivery: DispatchDelivery): DispatchAnswer;
  gap(notice: KeyedGapNotice): Promise<void>;
  saveFollows(state: LedgerState): Promise<void>;
  savePosition(position: ConsumerDeliverySnapshot): void;
  confirmLateRows(): Promise<void>;
  branchMoved(): void;
  cardOut(identity: HandledIdentity): boolean;
  leave(): void;
  close(): void;
}

export interface RecordRuntimeOptions {
  readonly host: RecordHost;
  readonly manager: SessionContext["sessionManager"];
  readonly log: (message: string, detail: Readonly<Record<string, unknown>>) => void;
  readonly outage: RecordsOutage;
}

export function createRecordRuntime(options: RecordRuntimeOptions): RecordRuntime {
  const { host, log } = options;
  const records = provenRecords(createEntryRecords(host, options.manager));
  const { binding, journal, store } = records;
  const lifetime = new AbortController();
  const { signal } = lifetime;
  let outage: { readonly reason: string; readonly at: number } | undefined;

  const cardLifetime = new AbortController();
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
  const waitOut = async (reason: string): Promise<void> => {
    if (!records.isOpen()) throw new RecordsClosedError();
    const now = Date.now();
    if (outage?.reason !== reason || now - outage.at >= OUTAGE_LINE_MS) {
      outage = { reason, at: now };
      log("envoy: deliveries wait for this session's records", {
        error: reason,
        sessionID: binding.sessionId,
      });
    }
    await pause(STORE_RETRY_MS, cardLifetime.signal);
  };
  const hold = createStoreHold({
    awaitRetry: waitOut,
    refused: (answer) => {
      if (cardsOut.size === 0) options.outage.refused(answer, RECORDS_PLACE);
    },
    answered: options.outage.answered,
  });
  const opening = createStoreHold({
    awaitRetry: (reason) => Promise.reject(new Error(reason)),
    refused: (answer) => options.outage.openRefused(answer, RECORDS_PLACE),
  });
  const settled = <Answer extends { readonly kind: string }>(
    ask: () => Promise<Answer | Unavailable>,
    closed?: AbortSignal
  ): Promise<Answer> => hold.ask(ask, (work) => untilClosed(work, closed));

  const view = async (): Promise<RecordView> => {
    const read = await settled(() => store.read(binding));
    if (read.kind !== "found") throw new Error("the journal lists no entries");
    return read.value;
  };
  const untilAnswering = async (): Promise<void> => {
    while (hold.waiting()) await settled(() => store.read(binding));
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

  const reach: RecordRuntime["reach"] = async (step, identity, row, closed) => {
    await settled(
      async () =>
        (await hostRecordsProof(step, { binding, identity, row })) ?? { kind: "found" as const },
      closed
    );
  };

  const shown = async (
    identity: HandledIdentity,
    closed?: AbortSignal
  ): Promise<HandledOutcome | undefined> => {
    for (;;) {
      const row = await settled(() => store.findRow(binding, identity), closed);
      if (row.kind !== "found") return undefined;
      if (store.capability !== "confirmed") {
        await reach("after-confirmRow", identity, row.value, closed);
        return { kind: "conversation", shown: true, row: row.value, writtenAt: Date.now() };
      }
      const confirmed = await settled(() => store.confirmRow(binding, row.value), closed);
      if (confirmed.kind === "found") {
        return { kind: "conversation", shown: true, effect: confirmed.value };
      }
      await pause(STORE_RETRY_MS, closed);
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

  const cardOutcome = async (
    identity: HandledIdentity,
    receipt: MessageReceipt
  ): Promise<HandledOutcome> => {
    const closed = cardLifetime.signal;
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
      const existing = await shown(identity, closed);
      if (existing !== undefined) return existing;
      throw durableError;
    }
    const row = stored === undefined ? undefined : await records.rowOf(stored.entryId);
    if (row?.kind !== "found") return awaitRow(identity, closed);
    await reach("after-confirmRow", identity, row.value, closed);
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
      await save("initialization", FIRST_ENTRY);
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
    await begin();
    await untilAnswering();
    await reach("before-hand", identity);
    cardsOut.add(identity);
    try {
      return await cardOutcome(identity, send(message, { ...sendOptions, binding: journal }));
    } finally {
      cardsOut.delete(identity);
    }
  };

  const readFromFirstEntry = async (address: Binding): Promise<HostRead<RecordView>> => {
    const read = await store.read(address);
    return read.kind !== "found" || read.value.initialization !== undefined
      ? read
      : { kind: "found", value: { ...read.value, initialization: FIRST_ENTRY } };
  };
  const coordinator = createDeliveryCoordinator({
    records: { ...store, read: readFromFirstEntry },
    awaitRetry: waitOut,
    hold,
  });

  let stateWrites: Promise<void> = Promise.resolve();
  const inOrder = (write: () => Promise<void>): Promise<void> => {
    const run = stateWrites.then(write);
    stateWrites = run.catch(() => undefined);
    return run;
  };
  let position: ConsumerDeliverySnapshot | undefined;
  let savedTimes = "";
  let follows: LedgerState | undefined;

  return {
    binding,
    confirmed: store.capability === "confirmed",
    async open() {
      try {
        const opened = await opening.ask(
          () => takeOverRecords(records, Date.now()),
          (work) => untilClosed(work)
        );
        options.outage.answered();
        return opened;
      } catch (error) {
        return { kind: "unavailable", reason: messageFor(error) };
      }
    },
    waits: options.outage.waits,
    begin,
    view,
    save,
    complete,
    answering: () => !hold.waiting(),
    untilAnswering,
    deliver(request) {
      const closing =
        request.signal === undefined ? signal : AbortSignal.any([signal, request.signal]);
      const delivery = new AbortController();
      const end = (): void => {
        const last = cardsOut.has(request.identity) ? cardLifetime.signal : closing;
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
    async saveEntry(customType, data) {
      await settled(async () => {
        if (!records.isOpen()) throw new RecordsClosedError();
        try {
          if (journal === undefined || host.appendEntryConfirmed === undefined)
            host.appendEntry(customType, data);
          else await host.appendEntryConfirmed(journal, customType, data);
          return { kind: "written" as const };
        } catch (error) {
          return { kind: "unavailable" as const, reason: messageFor(error) };
        }
      });
    },
    async written(identity) {
      if (store.capability === "confirmed") return awaitRow(identity);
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
    took: records.took,
    async mayOwnLine(identity) {
      const read = await settled(() => records.mayOwnLine(identity));
      return read.kind === "found" && read.value;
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
    async gap(notice) {
      const gapId = gapIdOf(notice.key);
      if ((await view()).gaps.has(gapId)) return;
      const content = gapNoticeText(notice);
      const eventId = gapEvent(notice.key);
      const identity = noticeIdentity(binding.sessionId, eventId, content);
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
              details: noticeDetails(binding.sessionId, eventId, content),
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
    saveFollows: (state) =>
      inOrder(async () => {
        const change = followChange(follows ?? savedFollows(await view()).state, state);
        if (change !== undefined) await save("follow-change", change);
        follows = state;
      }),
    savePosition(next) {
      position = next;
      inOrder(async () => {
        const newest = position;
        if (newest === undefined) return;
        position = undefined;
        const { resume, ...times } = newest;
        const serialized = JSON.stringify(times);
        const { consumer, sequence, ...rest } = relayPosition(newest);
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
      setTimeout(() => cardLifetime.abort(new RecordsClosedError()), CARD_WAIT_MS).unref();
    },
    close() {
      lifetime.abort(new RecordsClosedError());
      cardLifetime.abort(new RecordsClosedError());
    },
  };
}
