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
import { provenRecords } from "./host-records-proof";
import type { HeldReplayNotice } from "./missed-messages";
import { takeOverRecords } from "./record-takeover";

const PART_RECORDS = 200;

export const noticeDetails = (sessionId: string, { id, content, once }: HeldReplayNotice) =>
  once
    ? { ...LOCAL_ENVOY_NOTICE, envoyIdentity: noticeIdentity(sessionId, id, content) }
    : LOCAL_ENVOY_NOTICE;

export interface EntryRuntimeOptions extends Omit<RecordRuntimeOptions, "journal"> {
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
  const records = provenRecords(
    createEntryRecords(host, manager, {
      slice,
      yielded: () => release?.(),
      stopped: () => isClosed,
    })
  );
  let isEmptyTopicTold = false;
  const emptyTopicLeftOut = (): void => {
    if (isEmptyTopicTold) return;
    isEmptyTopicTold = true;
    options.log("envoy: this session's older Envoy state follows an empty topic; it is left out", {
      sessionID: records.binding.sessionId,
    });
  };
  const runtime = createRecordRuntime({
    ...options,
    journal: {
      ...records,
      place: "Oh My Pi's session journal",
      open: () => takeOverRecords(records, Date.now(), emptyTopicLeftOut, partRecords),
      writeEntry: (customType, data) => host.appendEntry(customType, data),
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
    close() {
      isClosed = true;
      runtime.close();
    },
  };
}
