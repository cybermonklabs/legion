import {
  type ConsumerDeliverySnapshot,
  gapNoticeText,
  type KeyedGapNotice,
} from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { messageFor } from "@legion/envoy-client/errors";
import { deliveryTarget } from "@legion/envoy-client/host/frame-identity";
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  createDeliveryCoordinator,
  createStoreHold,
  createStoreSilence,
  type DeliveryRequest,
  retryPauseMs,
  STORE_RETRY_MS,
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
  Unavailable,
} from "@legion/envoy-client/host/records";
import { hostRecord } from "@legion/envoy-client/host/records";
import type { RecordsOutage } from "@legion/envoy-client/host/records-outage";
import {
  createFollowWriter,
  type FollowWriter,
  type Removal,
} from "@legion/envoy-client/host/removals";
import { relayPosition, savedFollows } from "@legion/envoy-client/host/saved-follows";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  createEntryRecords,
  type HandledOutcome,
  type RecordHost,
  RecordLoopSlice,
  type RecordSlice,
} from "./host-records";
import type { HeldReplayNotice } from "./missed-messages";
import { takeOverRecords } from "./record-takeover";

const ROW_WAIT_FIRST_MS = 25;
const ROW_WAIT_MS = 1_000;
const OUTAGE_LINE_MS = 60_000;
const FIRST_ENTRY = { firstUpgradedAt: 0, checkpoint: { sources: [] } } as const;
const RECORDS_PLACE = "Oh My Pi's session journal";
const PART_RECORDS = 200;

type RuntimeDelivery = Omit<DeliveryRequest<HandledOutcome>, "binding">;

const timesIn = (position: ConsumerDeliverySnapshot): string =>
  JSON.stringify({ ...position, resume: undefined });

const gapIdOf = ({ stream_id, sequence }: KeyedGapNotice["key"]): string =>
  JSON.stringify([stream_id, sequence]);

export const gapEvent = (key: KeyedGapNotice["key"]): string => `gap:${gapIdOf(key)}`;

export const noticeIdentity = (
  sessionId: string,
  eventId: string,
  content: string
): HandledIdentity => ({
  sessionId,
  source: "envoy",
  sessionMail: true,
  sender: "envoy",
  wordsDigest: digestOfWords(content),
  eventId,
});

export const noticeDetails = (sessionId: string, { id, content, once }: HeldReplayNotice) =>
  once
    ? { ...LOCAL_ENVOY_NOTICE, envoyIdentity: noticeIdentity(sessionId, id, content) }
    : LOCAL_ENVOY_NOTICE;

class RecordsClosedError extends Error {
  override readonly name = "AbortError";

  constructor() {
    super("the session no longer writes the journal of these records");
  }
}

export interface RecordRuntime {
  readonly binding: Binding;
  readonly tellsSaves: boolean;
  open(released?: () => void): Promise<HostRead<RecordView>>;
  waits(answered: Promise<void>): void;
  begin(): Promise<void>;
  view(): Promise<RecordView>;
  save<Kind extends HostRecordKind>(kind: Kind, payload: HostRecordPayloads[Kind]): Promise<void>;
  saveEntry(customType: string, data: object): Promise<void>;
  complete(identity: HandledIdentity, outcome: HandledOutcome): Promise<void>;
  answering(): boolean;
  silentMs(since: number): number;
  untilAnswering(): Promise<void>;
  deliver(request: RuntimeDelivery): DeliveryWork<HandledOutcome | ImportedOutcome>;
  takeBack(work: DeliveryWork<unknown>): boolean;
  shown(identity: HandledIdentity): Promise<HandledOutcome | undefined>;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<boolean>;
  answered(delivery: DispatchDelivery): DispatchAnswer;
  gap(
    notice: KeyedGapNotice,
    show: (identity: HandledIdentity, content: string) => Promise<HandledOutcome>
  ): Promise<void>;
  readonly saveFollows: FollowWriter["save"];
  followAlways(
    topics: readonly string[],
    named: readonly string[],
    newest: () => ConsumerDeliverySnapshot
  ): Promise<void>;
  readonly claimRemoval: FollowWriter["claim"];
  saveRemoval(removal: Removal): Promise<void>;
  savePosition(position: ConsumerDeliverySnapshot): void;
  timesSaving(): Promise<void> | undefined;
  confirmLateRows(): Promise<void>;
  branchMoved(): void;
  close(): void;
}

export interface RecordRuntimeOptions {
  readonly host: RecordHost;
  readonly manager: SessionContext["sessionManager"];
  readonly log: (message: string, detail: Readonly<Record<string, unknown>>) => void;
  readonly outage: RecordsOutage;
  readonly slice?: () => RecordSlice;
  readonly partRecords?: number;
}

export function createRecordRuntime(options: RecordRuntimeOptions): RecordRuntime {
  const { host, log } = options;
  const lifetime = new AbortController();
  const { signal } = lifetime;
  let release: (() => void) | undefined;
  const records = createEntryRecords(host, options.manager, {
    slice: options.slice ?? (() => new RecordLoopSlice()),
    yielded: () => release?.(),
    stopped: () => signal.aborted,
  });
  const { binding, store } = records;
  let openingNow: Promise<void> | undefined;
  let outage: { readonly reason: string; readonly at: number } | undefined;

  const untilClosed = <T>(work: Promise<T>): Promise<T> => {
    const { promise, resolve, reject } = Promise.withResolvers<T>();
    const stop = (): void => reject(signal.reason);
    if (signal.aborted) stop();
    else signal.addEventListener("abort", stop, { once: true });
    void work.then(resolve, reject).finally(() => signal.removeEventListener("abort", stop));
    return promise;
  };
  const pause = async (ms: number): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const timer = setTimeout(resolve, ms);
    try {
      await untilClosed(promise);
    } finally {
      clearTimeout(timer);
    }
  };
  const waitOut = async (reason: string, tries = 0): Promise<void> => {
    if (!records.isOpen()) throw new RecordsClosedError();
    const now = Date.now();
    if (outage?.reason !== reason || now - outage.at >= OUTAGE_LINE_MS) {
      outage = { reason, at: now };
      log("envoy: deliveries wait for this session's records", {
        error: reason,
        sessionID: binding.sessionId,
      });
    }
    await pause(retryPauseMs(tries));
  };
  const silence = createStoreSilence();
  const hold = createStoreHold({
    awaitRetry: waitOut,
    refused: (answer, askedAt) =>
      options.outage.refused(answer, RECORDS_PLACE, silence.refused(askedAt)),
    answered: () => {
      silence.answered();
      options.outage.answered();
    },
  });
  const opening = createStoreHold({
    awaitRetry: (reason) => Promise.reject(new Error(reason)),
    refused: (answer, askedAt) => options.outage.openRefused(answer, RECORDS_PLACE, askedAt),
  });
  const settled = <Answer extends { readonly kind: string }>(
    ask: () => Promise<Answer | Unavailable>
  ): Promise<Answer> =>
    openingNow === undefined
      ? hold.ask(ask, (work) => untilClosed(work))
      : openingNow.then(() => hold.ask(ask, (work) => untilClosed(work)));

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
    await settled<{ readonly kind: string }>(() => store.append(binding, [record]));
  };
  const complete = (identity: HandledIdentity, outcome: HandledOutcome): Promise<void> =>
    save("completion", { identity, confirmation: store.capability, outcome } as CompletionPayload);

  const shown = async (identity: HandledIdentity): Promise<HandledOutcome | undefined> => {
    for (;;) {
      const row = await settled(() => store.findRow(binding, identity));
      if (row.kind !== "found") return undefined;
      const listed = await settled(() => records.effectOf(row.value));
      if (listed.kind === "found") {
        return { kind: "conversation", shown: true, effect: listed.value };
      }
      await pause(STORE_RETRY_MS);
    }
  };

  const awaitRow = async (identity: HandledIdentity): Promise<HandledOutcome> => {
    for (let wait = ROW_WAIT_FIRST_MS; ; wait = Math.min(wait * 2, ROW_WAIT_MS)) {
      const row = await shown(identity);
      if (row !== undefined) return row;
      await pause(wait);
    }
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

  let isEmptyTopicTold = false;
  const emptyTopicLeftOut = (): void => {
    if (isEmptyTopicTold) return;
    isEmptyTopicTold = true;
    log("envoy: this session's older Envoy state follows an empty topic; it is left out", {
      sessionID: binding.sessionId,
    });
  };

  let stateWrites: Promise<void> = Promise.resolve();
  const inOrder = <T>(write: () => Promise<T>): Promise<T> => {
    const run = stateWrites.then(write);
    stateWrites = run.then(
      () => undefined,
      () => undefined
    );
    return run;
  };
  let position: ConsumerDeliverySnapshot | undefined;
  let savedTimes = "";
  let givenTimes = "";
  let timesSaving: Promise<void> | undefined;
  const follows = createFollowWriter({
    binding,
    now: Date.now,
    inOrder,
    saved: async () => savedFollows(await view()).state,
    current: async () => savedFollows(await view()).state,
    append: (change) => save("follow-change", change),
    async appendIf(batch, may) {
      const { kind } = await settled<{ readonly kind: string }>(() =>
        store.appendIf(binding, batch, may)
      );
      return kind === "refused" ? await view() : undefined;
    },
  });

  return {
    binding,
    tellsSaves: records.tellsSaves,
    async open(released) {
      const done = Promise.withResolvers<void>();
      openingNow = done.promise;
      release = released;
      try {
        const opened = await opening.ask(
          () =>
            takeOverRecords(
              records,
              Date.now(),
              emptyTopicLeftOut,
              options.partRecords ?? PART_RECORDS
            ),
          (work) => untilClosed(work)
        );
        options.outage.answered();
        return opened;
      } catch (error) {
        return { kind: "unavailable", reason: messageFor(error) };
      } finally {
        release = undefined;
        openingNow = undefined;
        done.resolve();
      }
    },
    waits: options.outage.waits,
    begin,
    view,
    save,
    complete,
    answering: () => !hold.waiting(),
    silentMs: silence.msSince,
    untilAnswering,
    deliver(request) {
      const closing =
        request.signal === undefined ? signal : AbortSignal.any([signal, request.signal]);
      return coordinator.deliver({ ...request, binding, signal: closing });
    },
    takeBack: (work) => coordinator.takeBack(work),
    shown,
    async saveEntry(customType, data) {
      let isWritten = false;
      await settled(async () => {
        if (!records.isOpen()) throw new RecordsClosedError();
        try {
          if (!isWritten) host.appendEntry(customType, data);
          isWritten = true;
        } catch (error) {
          return { kind: "unavailable" as const, reason: messageFor(error) };
        }
        return await records.savedEntry(customType, data);
      });
    },
    written: awaitRow,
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
    async gap(notice, show) {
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
          effect: show(identity, content),
        }),
      }).effect;
      if (outcome.kind !== "conversation" || !("effect" in outcome)) {
        throw new Error("the gap's notice has no saved row");
      }
      await save("gap", { gapId, effect: outcome.effect, detail: notice.message });
    },
    saveFollows: follows.save,
    async followAlways(topics, named, newest) {
      const saved = await follows.followAlways(topics, named);
      if (saved.length === 0) return;
      await inOrder(async () => {
        const { follows: since, ...position } = newest();
        const times = Object.entries(since).filter(([topic]) => saved.includes(topic));
        await save(
          "relay-position",
          relayPosition({ ...position, follows: Object.fromEntries(times) })
        );
      });
    },
    claimRemoval: follows.claim,
    saveRemoval: (removal) => inOrder(() => save("removal", removal)),
    savePosition(next) {
      position = next;
      const saving: Promise<void> = inOrder(async () => {
        const newest = position;
        if (newest === undefined) return;
        position = undefined;
        const times = timesIn(newest);
        const { consumer, sequence, ...rest } = relayPosition(newest);
        const unchanged = newest.resume !== undefined && times === savedTimes;
        await save("relay-position", { consumer, sequence, ...(unchanged ? {} : rest) });
        savedTimes = times;
      })
        .catch((error: unknown) => {
          if (signal.aborted) return;
          log("envoy: the relay position was not saved", {
            error: messageFor(error),
            sessionID: binding.sessionId,
          });
        })
        .then(() => {
          if (timesSaving === saving) timesSaving = undefined;
        });
      const times = timesIn(next);
      if (times === givenTimes) return;
      givenTimes = times;
      timesSaving = saving;
    },
    timesSaving: () => timesSaving,
    async confirmLateRows() {
      for (const saved of (await view()).completions) {
        if (saved.outcome.kind !== "stop-not-known" || saved.displayEffect !== undefined) continue;
        const late = await shown(saved.identity);
        if (late?.kind !== "conversation" || !("effect" in late)) continue;
        await save("display-confirmed", { completionId: saved.id, effect: late.effect });
      }
    },
    branchMoved: records.branchMoved,
    close() {
      options.outage.close();
      lifetime.abort(new RecordsClosedError());
    },
  };
}
