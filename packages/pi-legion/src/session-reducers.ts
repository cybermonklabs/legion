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

/** Notice ids answer arbitrary current-process queries without walking the branch. A notice on
 *  an abandoned branch does not count as present. */
export const WORKSPACE_NOTICES: SessionReducer<{ ids: string[] }, boolean, string> = {
  id: "pi-legion.workspace-notices",
  version: 1,
  scope: "path",
  retains: "all recreated-workspace notice ids on the branch",
  init: () => ({ ids: [] }),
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
      state.ids.push(details.id);
    }
  },
  read: (state, _now, id) => state.ids.includes(id),
  validate: (state): state is { ids: string[] } =>
    typeof state === "object" &&
    state !== null &&
    "ids" in state &&
    Array.isArray(state.ids) &&
    state.ids.every((id: unknown) => typeof id === "string"),
};

export function legionSessionReducers(fence: HistoryFence) {
  return {
    stall: PHASE_STALL,
    notices: WORKSPACE_NOTICES,
    controllerRecords: controllerRecordsReducer(fence),
  };
}
