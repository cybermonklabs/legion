import { createHash } from "node:crypto";
import {
  droppedKeysFormat,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import { PHASE_REMINDER_MESSAGE } from "@legion/pi-shared/phase-reminder";
import {
  PHASE_STALL_ENTRY,
  type PhaseStallEntry,
  phaseStallEntryFrom,
} from "@legion/pi-shared/phase-stall";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { readOnce } from "@legion/pi-shared/read-once";
import { hasPreparedTrialPolicy, isVendorBaseRecord } from "./arm-prompt-exposure";
import { FIRST_REFLECTION_ENTRY, FIRST_TASK } from "./first-reflection";
import { STALL_RESTART_MESSAGE } from "./stall-abort";
import { STALL_WATCH_ENTRY } from "./stall-evidence";
import {
  branchHoldsWorkspaceRecreatedNotice,
  WORKSPACE_RECREATED_MESSAGE,
} from "./workspace-recreated";

/** Current and historical custom types excluded from records; readers use reducer state. */
export const LEGION_UNCARRIED = [
  PHASE_STALL_ENTRY,
  PHASE_REMINDER_MESSAGE,
  STALL_WATCH_ENTRY,
  STALL_RESTART_MESSAGE,
  "legion-watched-workflows",
  WORKSPACE_RECREATED_MESSAGE,
  FIRST_REFLECTION_ENTRY,
  "legion-controller-records-reread",
] as const;

/** The branch's newest readable stall record, normalized by the existing cross-host parser. */
export const PHASE_STALL: SessionReducer<
  { record: PhaseStallEntry | null },
  PhaseStallEntry | undefined
> = {
  id: "pi-legion.phase-stall",
  version: 1,
  scope: "path",
  retains:
    "the branch's newest readable phase-stall record, with legacy normalization, a 500-character last message, its declared wait and that wait's unsent news",
  init: () => ({ record: null }),
  step(state, entry) {
    if (
      entry.type !== "custom" ||
      entry.customType !== PHASE_STALL_ENTRY ||
      typeof entry.data !== "object" ||
      entry.data === null
    )
      return;
    const record = phaseStallEntryFrom(entry.data);
    if (record !== undefined) state.record = record;
  },
  read: (state) => (state.record === null ? undefined : phaseStallEntryFrom(state.record)),
  validate: (state): state is { record: PhaseStallEntry | null } =>
    typeof state === "object" &&
    state !== null &&
    "record" in state &&
    (state.record === null ||
      (typeof state.record === "object" && phaseStallEntryFrom(state.record) !== undefined)),
};

const KEPT_NOTICES = 16;
const NOTICE_BITS = 1 << 13;

type WorkspaceNoticesState = {
  ids: string[];
  dropped: string;
  displaced?: string[];
};

/** Notice ids answer arbitrary current-process queries without walking the branch. A notice on
 *  an abandoned branch does not count as present. `step` keeps the 16 ids noticed last, a notice
 *  again moving its id to the end, and puts each id it displaces in a filter for good, so a record
 *  built on the previous record holds the state a record built from every entry holds. A query of
 *  an id that is not kept and that the filter may hold throws the fence. */
export function workspaceNoticesReducer(
  fence: HistoryFence
): SessionReducer<WorkspaceNoticesState, boolean, string> {
  return {
    id: "pi-legion.workspace-notices",
    version: 4,
    scope: "path",
    retains: `the ${KEPT_NOTICES} recreated-workspace notice ids on the branch noticed last, and ${droppedKeysFormat(NOTICE_BITS)} of every id that window displaced`,
    init: () => ({ ids: [], dropped: "", displaced: [] }),
    step(state, entry) {
      const details = entry.details;
      if (
        typeof details !== "object" ||
        details === null ||
        !("id" in details) ||
        typeof details.id !== "string" ||
        !branchHoldsWorkspaceRecreatedNotice([entry], details.id)
      )
        return;
      const at = state.ids.indexOf(details.id);
      if (at !== -1) state.ids.splice(at, 1);
      state.ids.push(details.id);
      if (state.ids.length <= KEPT_NOTICES) return;
      const displaced = state.ids.splice(0, state.ids.length - KEPT_NOTICES);
      state.dropped = withDropped(state.dropped, displaced, NOTICE_BITS);
      state.displaced?.push(...displaced);
    },
    bound: (state) => ({ ids: [...state.ids], dropped: state.dropped }),
    read(state, _now, id) {
      if (state.ids.includes(id)) return true;
      if (state.displaced !== undefined) return state.displaced.includes(id);
      if (mayHaveDropped(state.dropped, id)) {
        throw fence(
          `read pi-legion.workspace-notices (whether notice ${id} is among the ids the newest ${KEPT_NOTICES} displaced)`
        );
      }
      return false;
    },
    validate: (state): state is WorkspaceNoticesState =>
      typeof state === "object" &&
      state !== null &&
      "ids" in state &&
      Array.isArray(state.ids) &&
      state.ids.every((id: unknown) => typeof id === "string") &&
      "dropped" in state &&
      isDroppedKeys(state.dropped, NOTICE_BITS) &&
      (!("displaced" in state) ||
        (Array.isArray(state.displaced) &&
          state.displaced.every((id: unknown) => typeof id === "string"))),
  };
}

const KEPT_TRIAL_RECORDS = 16;
const TRIAL_RECORD_BITS = 1 << 13;

type TrialJournalState = {
  prepared: boolean;
  keys: string[];
  dropped: string;
  displaced?: string[];
};

/** Whether the branch journals a policy `hasPreparedTrialPolicy` counts, or a record whose data
 *  `Bun.deepEquals` the one given. */
export type TrialJournalQuery = { readonly prepared: true } | { readonly record: unknown };

function sortedKeys(_key: string, value: unknown): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Object.fromEntries(
        Object.entries(value).sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
      )
    : value;
}

/** A trial record's key: the SHA-256 of its JSON with every object's keys sorted, so records that
 *  differ only in key order or in undefined fields share it, and a state holds 64 characters for a
 *  record of any length. */
export function trialRecordKey(record: unknown): string {
  return createHash("sha256")
    .update(JSON.stringify(record, sortedKeys) ?? "undefined")
    .digest("hex");
}

const journalData = readOnce((entry) => ({ data: Reflect.get(entry, "data") as unknown }));

/** The branch's `experiments` entries, which the trial hooks read on every root prompt and every
 *  provider request of a Task child. Intent deduplicates only on the active branch, which may
 *  retain the prepared policy, so an entry on an abandoned branch does not count. `step` keeps the
 *  keys of the 16 records journaled last, a record journaled again moving its key to the end, and
 *  puts each key it displaces in a filter for good, so a record built on the previous record holds
 *  the state a record built from every entry holds. A query of a record whose key is not kept and
 *  that the filter may hold throws the fence: the filter also holds keys it was never given, and an
 *  answer of "journaled" would leave the record unwritten. */
export function trialJournalReducer(
  fence: HistoryFence
): SessionReducer<TrialJournalState, boolean, TrialJournalQuery> {
  return {
    id: "pi-legion.trial-journal",
    version: 1,
    scope: "path",
    retains: `whether the branch journals a prepared trial policy, the keys (each the SHA-256 of the record's JSON with sorted object keys) of the ${KEPT_TRIAL_RECORDS} trial records on the branch journaled last, and ${droppedKeysFormat(TRIAL_RECORD_BITS)} of every key that window displaced`,
    init: () => ({ prepared: false, keys: [], dropped: "", displaced: [] }),
    step(state, entry) {
      if (entry.type !== "custom" || entry.customType !== "experiments") return;
      const data = journalData(entry)?.data;
      if (hasPreparedTrialPolicy([{ type: "custom", customType: "experiments", data }])) {
        state.prepared = true;
      }
      const key = trialRecordKey(data);
      const at = state.keys.indexOf(key);
      if (at !== -1) state.keys.splice(at, 1);
      state.keys.push(key);
      if (state.keys.length <= KEPT_TRIAL_RECORDS) return;
      const displaced = state.keys.splice(0, state.keys.length - KEPT_TRIAL_RECORDS);
      state.dropped = withDropped(state.dropped, displaced, TRIAL_RECORD_BITS);
      state.displaced?.push(...displaced);
    },
    bound: (state) => ({ prepared: state.prepared, keys: [...state.keys], dropped: state.dropped }),
    read(state, _now, query) {
      if (!("record" in query)) return state.prepared;
      const key = trialRecordKey(query.record);
      if (state.keys.includes(key)) return true;
      if (state.displaced !== undefined) return state.displaced.includes(key);
      if (mayHaveDropped(state.dropped, key)) {
        throw fence(
          `read pi-legion.trial-journal (whether trial record ${key} is among the keys the newest ${KEPT_TRIAL_RECORDS} displaced)`
        );
      }
      return false;
    },
    validate: (state): state is TrialJournalState =>
      typeof state === "object" &&
      state !== null &&
      "prepared" in state &&
      typeof state.prepared === "boolean" &&
      "keys" in state &&
      Array.isArray(state.keys) &&
      state.keys.every((key: unknown) => typeof key === "string" && /^[0-9a-f]{64}$/.test(key)) &&
      "dropped" in state &&
      isDroppedKeys(state.dropped, TRIAL_RECORD_BITS) &&
      (!("displaced" in state) ||
        (Array.isArray(state.displaced) &&
          state.displaced.every(
            (key: unknown) => typeof key === "string" && /^[0-9a-f]{64}$/.test(key)
          ))),
  };
}

/** Whether the vendor base record the branch journaled last holds the exposure given: that trial
 *  journals an exposure only when it differs from the last one. One key, so never bounded. */
export const VENDOR_BASE_RECORD: SessionReducer<{ key: string | null }, boolean, unknown> = {
  id: "pi-legion.vendor-base-record",
  version: 1,
  scope: "path",
  retains:
    "the key (the SHA-256 of the record's JSON with sorted object keys) of the vendor base trial record on the branch journaled last",
  init: () => ({ key: null }),
  step(state, entry) {
    if (entry.type !== "custom" || entry.customType !== "experiments") return;
    const data = journalData(entry)?.data;
    if (isVendorBaseRecord(data)) state.key = trialRecordKey(data);
  },
  read: (state, _now, record) => state.key === trialRecordKey(record),
  validate: (state): state is { key: string | null } =>
    typeof state === "object" &&
    state !== null &&
    "key" in state &&
    (state.key === null || (typeof state.key === "string" && /^[0-9a-f]{64}$/.test(state.key))),
};

export function legionSessionReducers(fence: HistoryFence) {
  return {
    stall: PHASE_STALL,
    notices: workspaceNoticesReducer(fence),
    trialJournal: trialJournalReducer(fence),
    vendorBase: VENDOR_BASE_RECORD,
    firstTask: FIRST_TASK,
  };
}
