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
import { controllerRecordsReducer, REREAD_ENTRY } from "./controller-open-records";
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
  // Older controllers wrote these notices; no subscription runtime or reader remains.
  "legion-watched-workflows",
  WORKSPACE_RECREATED_MESSAGE,
  REREAD_ENTRY,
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

/** The newest notice ids a record's state of `workspaceNoticesReducer` keeps, and the bits of its
 *  filter of the older ones: 1 KiB. */
const KEPT_NOTICES = 16;
const NOTICE_BITS = 1 << 13;

type WorkspaceNoticesState = { ids: string[]; dropped: string; uncertain: boolean };

/** Notice ids answer arbitrary current-process queries without walking the branch. A notice on
 *  an abandoned branch does not count as present. A record's state keeps the newest ids, in the
 *  order first seen, and a filter of the older ones: a query of an id that filter may hold throws
 *  the fence. A notice the filter may hold that comes again is one a state built from every entry
 *  holds where it was first seen, so `exact` refuses the state. */
export function workspaceNoticesReducer(
  fence: HistoryFence
): SessionReducer<WorkspaceNoticesState, boolean, string> {
  return {
    id: "pi-legion.workspace-notices",
    version: 2,
    scope: "path",
    retains: `the newest ${KEPT_NOTICES} recreated-workspace notice ids on the branch, and ${droppedKeysFormat(NOTICE_BITS)} of the older ids`,
    init: () => ({ ids: [], dropped: "", uncertain: false }),
    step(state, entry) {
      const details = entry.details;
      if (
        typeof details !== "object" ||
        details === null ||
        !("id" in details) ||
        typeof details.id !== "string"
      )
        return;
      if (
        branchHoldsWorkspaceRecreatedNotice([entry], details.id) &&
        !state.ids.includes(details.id)
      ) {
        if (mayHaveDropped(state.dropped, details.id)) state.uncertain = true;
        state.ids.push(details.id);
      }
    },
    bound: (state) => ({
      ids: state.ids.slice(-KEPT_NOTICES),
      dropped: withDropped(state.dropped, state.ids.slice(0, -KEPT_NOTICES), NOTICE_BITS),
      uncertain: false,
    }),
    exact: (state) => !state.uncertain,
    read(state, _now, id) {
      if (state.ids.includes(id)) return true;
      if (mayHaveDropped(state.dropped, id)) {
        throw fence(
          `read pi-legion.workspace-notices (whether notice ${id} is among the ids before the newest ${KEPT_NOTICES})`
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
      "uncertain" in state &&
      typeof state.uncertain === "boolean",
  };
}

export function legionSessionReducers(fence: HistoryFence) {
  return {
    stall: PHASE_STALL,
    notices: workspaceNoticesReducer(fence),
    controllerRecords: controllerRecordsReducer(fence),
  };
}
