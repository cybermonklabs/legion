import {
  createRecordRuntime,
  noticeIdentity,
  type RecordRuntime,
  type RecordRuntimeOptions,
} from "@legion/envoy-client/host/record-runtime";
import type { HostRead, RecordView } from "@legion/envoy-client/host/records";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import {
  createEntryRecords,
  type RecordHost,
  RecordLoopSlice,
  type RecordSlice,
} from "./host-records";
import type { HeldReplayNotice } from "./missed-messages";
import { takeOverRecords } from "./record-takeover";

const PART_RECORDS = 200;

export const noticeDetails = (sessionId: string, { id, content, once }: HeldReplayNotice) =>
  once
    ? { ...LOCAL_ENVOY_NOTICE, envoyIdentity: noticeIdentity(sessionId, id, content) }
    : LOCAL_ENVOY_NOTICE;

<<<<<<< e1a1a1c77c21e73ec3ad1906c92cc0dbc9fe674b
export interface EntryRuntimeOptions extends Omit<RecordRuntimeOptions, "journal"> {
=======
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
>>>>>>> 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa
  readonly host: RecordHost;
  readonly manager: SessionContext["sessionManager"];
  readonly slice?: () => RecordSlice;
  readonly partRecords?: number;
}

export interface EntryRuntime extends RecordRuntime {
  open(released?: () => void): Promise<HostRead<RecordView>>;
}

export function createEntryRuntime({
  host,
  manager,
  slice = () => new RecordLoopSlice(),
  partRecords = PART_RECORDS,
  ...options
}: EntryRuntimeOptions): EntryRuntime {
  let release: (() => void) | undefined;
  let isClosed = false;
  const records = createEntryRecords(host, manager, {
    slice,
    yielded: () => release?.(),
    stopped: () => isClosed,
  });
  let isEmptyTopicTold = false;
  const emptyTopicLeftOut = (): void => {
    if (isEmptyTopicTold) return;
    isEmptyTopicTold = true;
    options.log("envoy: this session's older Envoy state follows an empty topic; it is left out", {
      sessionID: records.binding.sessionId,
    });
  };
<<<<<<< e1a1a1c77c21e73ec3ad1906c92cc0dbc9fe674b
  const runtime = createRecordRuntime({
    ...options,
    journal: {
      ...records,
      place: "Oh My Pi's session journal",
      open: () => takeOverRecords(records, Date.now(), emptyTopicLeftOut, partRecords),
      writeEntry: (customType, data) => host.appendEntry(customType, data),
=======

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
      return kind !== "refused";
>>>>>>> 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa
    },
  });
  return {
    ...runtime,
    async open(released) {
      release = released;
      try {
        return await runtime.open();
      } finally {
        release = undefined;
      }
    },
<<<<<<< e1a1a1c77c21e73ec3ad1906c92cc0dbc9fe674b
=======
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
      await inOrder(() => save("relay-position", relayPosition(newest())));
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
>>>>>>> 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa
    close() {
      isClosed = true;
      runtime.close();
    },
  };
}
