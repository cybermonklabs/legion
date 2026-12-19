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

/** The notice ids the window of `workspaceNoticesReducer` keeps, and the bits of its filter of the
 *  ids that window displaced: 1 KiB. */
const KEPT_NOTICES = 16;
const NOTICE_BITS = 1 << 13;

type WorkspaceNoticesState = {
  ids: string[];
  dropped: string;
  /** Every id the window displaced, in a state folded from `init()` alone: `bound` leaves it out,
   *  so a read past a record's bound answers from the full fold. */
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

export function legionSessionReducers(fence: HistoryFence) {
  return {
    stall: PHASE_STALL,
    notices: workspaceNoticesReducer(fence),
    controllerRecords: controllerRecordsReducer(fence),
  };
}
