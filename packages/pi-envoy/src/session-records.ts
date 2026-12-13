import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { handledAttemptKey, handledAttemptRecord } from "@legion/pi-shared/dispatch-user-turn";
import {
  DROPPED_KEYS_FORMAT,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { pushRow, rowAt } from "./keyed-rows";

/**
 * Transcript entry recording the role this session holds. A successful claim writes
 * `{ role, session_id, client_instance_id }`: the role, the session it was claimed for and the
 * process that claimed it, since one transcript can be read by two processes at once (a
 * continuation resuming a live session's id) and only the process that wrote a record acts on
 * it while it holds a role. A `{ role: null }` release record, and any record from a build
 * before the two fields existed, names no process and is read as this process's own, exactly as
 * it was read then.
 */
export const ROLE_CLAIM_ENTRY = "envoy-role-claim";

export interface RoleClaimEntry {
  readonly type: "custom";
  readonly customType: typeof ROLE_CLAIM_ENTRY;
  readonly data: {
    readonly role: string | null;
    /** The session the claim was made for; absent on a record a build before it wrote. */
    readonly session_id?: string;
    /** The client instance that wrote the record: one Oh My Pi Envoy extension instance, the
     *  same id its registrations carry. Absent on a record a build before it wrote. */
    readonly client_instance_id?: string;
  };
}

export function isRoleClaimEntry(entry: unknown): entry is RoleClaimEntry {
  if (typeof entry !== "object" || entry === null) return false;
  if (!("type" in entry) || entry.type !== "custom") return false;
  if (!("customType" in entry) || entry.customType !== ROLE_CLAIM_ENTRY) return false;
  if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) return false;
  if (!("role" in entry.data)) return false;
  if (!(entry.data.role === null || typeof entry.data.role === "string")) return false;
  // Both are absent on a record written before they existed, and a record that carries either as
  // something other than a string names neither session nor process: it records nothing this
  // process can read, so it is no claim record at all.
  if ("session_id" in entry.data && typeof entry.data.session_id !== "string") return false;
  if ("client_instance_id" in entry.data && typeof entry.data.client_instance_id !== "string") {
    return false;
  }
  return true;
}

/** The newest role claim entry on `branch`, whatever process wrote it: the last one wins, since
 *  a claim followed by a release is no claim. The full-history reader `ROLE_RECORD` folds. */
export function transcriptRoleRecord(
  branch: readonly unknown[]
): RoleClaimEntry["data"] | undefined {
  return branch.findLast(isRoleClaimEntry)?.data;
}

/**
 * The branch's newest valid role record, a claim or a release, at any age (`transcriptRoleRecord`):
 * one record, so its state is never bounded. Which of its records this process acts on is the
 * extension's to decide (`recordedRole` in `extensions/envoy.ts`).
 */
export const ROLE_RECORD: SessionReducer<
  { record: RoleClaimEntry["data"] | null },
  RoleClaimEntry["data"] | undefined
> = {
  id: "pi-envoy.role-record",
  version: 1,
  scope: "path",
  retains: "the branch's newest valid role claim or release record",
  init: () => ({ record: null }),
  step(state, entry) {
    if (isRoleClaimEntry(entry)) state.record = entry.data;
  },
  read: (state) => state.record ?? undefined,
  validate: (state): state is { record: RoleClaimEntry["data"] | null } =>
    typeof state === "object" &&
    state !== null &&
    "record" in state &&
    (state.record === null ||
      isRoleClaimEntry({ type: "custom", customType: ROLE_CLAIM_ENTRY, data: state.record })),
};

/** Whether the branch holds any entry: what a resumed session has and a new one does not
 *  (`getBranch().length > 0`, read through the fence). */
export const BRANCH_STARTED: SessionReducer<{ started: boolean }, boolean> = {
  id: "pi-envoy.branch-started",
  version: 1,
  scope: "path",
  retains: "whether the branch holds an entry",
  init: () => ({ started: false }),
  step(state) {
    state.started = true;
  },
  read: (state) => state.started,
  validate: (state): state is { started: boolean } =>
    typeof state === "object" &&
    state !== null &&
    "started" in state &&
    typeof state.started === "boolean",
};

/**
 * Transcript entry marking a session Legion drives. The process-wide bridge knows the same
 * thing until the process ends; this is what a resumed session reads.
 */
export const LEGION_MANAGED_ENTRY = "legion-managed-session";

interface LegionManagedEntry {
  readonly type: "custom";
  readonly customType: typeof LEGION_MANAGED_ENTRY;
  readonly data: { readonly session_id: string };
}

export function isLegionManagedEntry(entry: unknown): entry is LegionManagedEntry {
  if (typeof entry !== "object" || entry === null) return false;
  if (!("type" in entry) || entry.type !== "custom") return false;
  if (!("customType" in entry) || entry.customType !== LEGION_MANAGED_ENTRY) return false;
  if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) return false;
  return "session_id" in entry.data && typeof entry.data.session_id === "string";
}

/** Whether the branch holds a valid Legion mark (`isLegionManagedEntry`), at any age. */
export const LEGION_MANAGED: SessionReducer<{ managed: boolean }, boolean> = {
  id: "pi-envoy.legion-managed",
  version: 1,
  scope: "path",
  retains: "whether the branch holds a valid Legion-managed mark",
  init: () => ({ managed: false }),
  step(state, entry) {
    if (isLegionManagedEntry(entry)) state.managed = true;
  },
  read: (state) => state.managed,
  validate: (state): state is { managed: boolean } =>
    typeof state === "object" &&
    state !== null &&
    "managed" in state &&
    typeof state.managed === "boolean",
};

/** Custom-message type of the run-end nudge itself; never displayed. No reader takes one from the
 *  session's entries: the model reads it only while it lies in its context. */
export const ASK_REMINDER_MESSAGE = "dispatch-ask-reminder";

/** The entry's time (Unix ms), or null for a stamp that does not parse, which no bound drops. */
export function entryTime(entry: object): number | null {
  const at = Date.parse(
    "timestamp" in entry && typeof entry.timestamp === "string" ? entry.timestamp : ""
  );
  return Number.isNaN(at) ? null : at;
}

/** What a read of the handled attempts asks: whether each attempt key, and each Dispatch message
 *  id, has a handled attempt on any branch at any age. */
export interface HandledQuery {
  readonly attempts: readonly string[];
  readonly messages: readonly string[];
}

/** The attempts and messages of a `HandledQuery` that the session handled (`handledAttempts`,
 *  `handledMessages`). */
export interface HandledAttempts {
  readonly attempts: ReadonlySet<string>;
  readonly messages: ReadonlySet<string>;
}

interface HandledState {
  attempts: [messageId: string, key: string, at: number | null][];
  dropped: string;
}

/** A handled state row's keys (`./keyed-rows`): its attempt, and the message it is of. */
const attemptOf = (row: HandledState["attempts"][number]) => row[1];
const messageOf = (row: HandledState["attempts"][number]) => row[0];
/** The dropped-key filter's keys of an attempt and of a message. */
const droppedAttempt = (key: string) => `attempt:${key}`;
const droppedMessage = (id: string) => `message:${id}`;

/**
 * Whether each attempt and message a query names was handled, on every branch, at any age
 * (`handledAttemptRecord`): the accept check asks about the attempt a frame names, and the agent
 * stream's restore about the messages its live turns are tagged with. A record's state keeps the
 * attempts first handled in the 72 hours before its build (`DELIVERY_DUPLICATE_WINDOW_MS`, the
 * stream's redelivery window) and a filter of the attempts and messages it drops: a query of one
 * it holds no attempt for, and may have dropped, throws the fence, so no attempt expires.
 */
export function handledAttemptsReducer(
  fence: HistoryFence
): SessionReducer<HandledState, HandledAttempts, HandledQuery> {
  return {
    id: "pi-envoy.handled-attempts",
    version: 1,
    scope: "file",
    retains: `the attempts of every branch first handled in the 72 hours before the record, and ${DROPPED_KEYS_FORMAT} of the older attempts and their messages`,
    init: () => ({ attempts: [], dropped: "" }),
    step(state, entry) {
      const record = handledAttemptRecord(entry);
      if (record === undefined) return;
      const key = handledAttemptKey(record.messageId, record.attempt);
      if (rowAt(state.attempts, attemptOf, key) === undefined) {
        pushRow(state.attempts, [record.messageId, key, entryTime(entry)]);
      }
    },
    bound(state, builtAt) {
      const after = builtAt - DELIVERY_DUPLICATE_WINDOW_MS;
      const dropped: string[] = [];
      const attempts = state.attempts.filter(([messageId, key, at]) => {
        if (at === null || at > after) return true;
        dropped.push(droppedAttempt(key), droppedMessage(messageId));
        return false;
      });
      return { attempts, dropped: withDropped(state.dropped, dropped) };
    },
    read(state, _now, query) {
      const attempts = new Set<string>();
      const messages = new Set<string>();
      for (const key of query.attempts) {
        if (rowAt(state.attempts, attemptOf, key) !== undefined) attempts.add(key);
        else if (mayHaveDropped(state.dropped, droppedAttempt(key))) {
          throw fence(
            `read pi-envoy.handled-attempts (whether attempt ${key} was handled before its 72 hours)`
          );
        }
      }
      for (const id of query.messages) {
        if (rowAt(state.attempts, messageOf, id) !== undefined) messages.add(id);
        else if (mayHaveDropped(state.dropped, droppedMessage(id))) {
          throw fence(
            `read pi-envoy.handled-attempts (whether message ${id} was handled before its 72 hours)`
          );
        }
      }
      return { attempts, messages };
    },
    validate: (state): state is HandledState =>
      typeof state === "object" &&
      state !== null &&
      "attempts" in state &&
      Array.isArray(state.attempts) &&
      state.attempts.every(
        (row: unknown) =>
          Array.isArray(row) &&
          typeof row[0] === "string" &&
          typeof row[1] === "string" &&
          (row[2] === null || typeof row[2] === "number")
      ) &&
      "dropped" in state &&
      isDroppedKeys(state.dropped),
  };
}
