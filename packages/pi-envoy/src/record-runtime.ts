import {
  createRecordRuntime,
  noticeIdentity,
  type RecordRuntime,
  type RecordRuntimeOptions,
} from "@legion/envoy-client/host/record-runtime";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { createEntryRecords, type RecordHost } from "./host-records";
import type { HeldReplayNotice } from "./missed-messages";
import { takeOverRecords } from "./record-takeover";

export const noticeDetails = (sessionId: string, { id, content, once }: HeldReplayNotice) =>
  once
    ? { ...LOCAL_ENVOY_NOTICE, envoyIdentity: noticeIdentity(sessionId, id, content) }
    : LOCAL_ENVOY_NOTICE;

export interface EntryRuntimeOptions extends Omit<RecordRuntimeOptions, "journal"> {
  readonly host: RecordHost;
  readonly manager: SessionContext["sessionManager"];
}

export function createEntryRuntime({
  host,
  manager,
  ...options
}: EntryRuntimeOptions): RecordRuntime {
  const records = createEntryRecords(host, manager);
  let isEmptyTopicTold = false;
  const emptyTopicLeftOut = (): void => {
    if (isEmptyTopicTold) return;
    isEmptyTopicTold = true;
    options.log("envoy: this session's older Envoy state follows an empty topic; it is left out", {
      sessionID: records.binding.sessionId,
    });
  };
  return createRecordRuntime({
    ...options,
    journal: {
      ...records,
      place: "Oh My Pi's session journal",
      open: () => takeOverRecords(records, Date.now(), emptyTopicLeftOut),
      writeEntry: (customType, data) => host.appendEntry(customType, data),
    },
  });
}
