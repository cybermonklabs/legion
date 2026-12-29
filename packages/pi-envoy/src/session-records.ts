import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";
import { type HostRecord, projectRecords, sameBinding } from "@legion/envoy-client/host/records";
import { customData } from "@legion/pi-shared/custom-entry";
import {
  dispatchMessage,
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptKey,
  handledRecord,
  personRecords,
} from "@legion/pi-shared/dispatch-user-turn";
import {
  DROPPED_KEYS_FORMAT,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { storedTag, stringField } from "@legion/pi-shared/read-once";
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
    /** The launch role the session held another role over: a later process launched with the same
     *  role keeps this record's role rather than claiming its launch role again. */
    readonly launch_role?: string;
  };
}

export function isRoleClaimEntry(entry: unknown): entry is RoleClaimEntry {
  if (typeof entry !== "object" || entry === null) return false;
  if (!("type" in entry) || entry.type !== "custom") return false;
  if (!("customType" in entry) || entry.customType !== ROLE_CLAIM_ENTRY) return false;
  if (!("data" in entry) || typeof entry.data !== "object" || entry.data === null) return false;
  if (!("role" in entry.data)) return false;
  if (!(entry.data.role === null || typeof entry.data.role === "string")) return false;
  if ("session_id" in entry.data && typeof entry.data.session_id !== "string") return false;
  if ("client_instance_id" in entry.data && typeof entry.data.client_instance_id !== "string") {
    return false;
  }
  if ("launch_role" in entry.data && typeof entry.data.launch_role !== "string") return false;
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
  attempts: [messageId: string, key: string | null, at: number | null][];
  binding: string | null;
  accepted: [messageId: string, at: number | null][];
  unshown: [completionId: string, messageId: string, at: number | null, binding: string][];
  /** Every completion taken, from the first entry on; null once a bound dropped them. */
  completions: string[] | null;
  dropped: string;
}

const attemptOf = (row: HandledState["attempts"][number]) => row[1] ?? "";
const messageOf = (row: HandledState["attempts"][number]) => row[0];
const droppedAttempt = (key: string) => `attempt:${key}`;
const droppedMessage = (id: string) => `message:${id}`;
const completionKey = (binding: string, id: string) => `${binding}${id}`;
const itself = (key: string) => key;

function noteShown(state: HandledState, messageId: string, at: number | null): void {
  if (rowAt(state.attempts, messageOf, messageId) === undefined) {
    pushRow(state.attempts, [messageId, null, at]);
  }
  state.accepted = state.accepted.filter(([id]) => id !== messageId);
}

function bindTo(state: HandledState, binding: string): void {
  if (state.binding === binding) return;
  state.binding = binding;
  state.accepted = [];
}

function noteDisplay(
  state: HandledState,
  record: HostRecord<"display-confirmed">,
  binding: string,
  at: number | null
): void {
  const { completionId, effect } = record.payload;
  if (!sameBinding(effect.row.binding, record)) return;
  const shown = state.unshown.find(([id, , , of]) => id === completionId && of === binding);
  if (shown === undefined) {
    const { completions } = state;
    if (completions !== null) {
      const key = completionKey(binding, completionId);
      if (rowAt(completions, itself, key) === undefined) return;
    } else if (state.binding !== binding) {
      state.dropped = withDropped(
        state.dropped,
        state.accepted.map(([messageId]) => droppedMessage(messageId))
      );
    }
  }
  bindTo(state, binding);
  if (shown === undefined) return;
  state.unshown = state.unshown.filter((row) => row !== shown);
  noteShown(state, shown[1], at);
}

/**
 * Takes a host record as `handledMessages` does. A record of another binding than the last one ends
 * the wait for the rows of what that one accepted, and a record the binding's own records refuse
 * changes nothing. A record's state no longer knows the completions before its cut, except those
 * that ended unshown: where another binding confirms one it does not know, whether that ends the
 * wait is unknown, so what was waited for goes into the filter, and a query of it reads the history.
 * Each record's id is its own, a random UUID, so a second record under a known id is not looked for.
 */
function noteRecord(state: HandledState, record: HostRecord, at: number | null): void {
  const binding = JSON.stringify([record.sessionId, record.journalId]);
  if (record.kind === "display-confirmed") {
    noteDisplay(state, record, binding, at);
    return;
  }
  if (projectRecords(record, [record]).kind !== "found") return;
  bindTo(state, binding);
  if (record.kind === "completion" && state.completions !== null) {
    pushRow(state.completions, completionKey(binding, record.id));
  }
  if (record.kind !== "acceptance-attempt" && record.kind !== "completion") return;
  const messageId = dispatchMessage(record.payload.identity);
  if (messageId === undefined) return;
  if (record.kind === "completion" && record.payload.outcome.shown === true) {
    noteShown(state, messageId, at);
    return;
  }
  if (rowAt(state.attempts, messageOf, messageId) !== undefined) return;
  if (record.kind === "completion") {
    if (!state.unshown.some(([id, , , of]) => id === record.id && of === binding)) {
      state.unshown.push([record.id, messageId, at, binding]);
    }
  } else if (!state.accepted.some(([id]) => id === messageId)) {
    state.accepted.push([messageId, at]);
  }
}

/**
 * Whether each attempt and message a query names was handled, on every branch, at any age: the
 * accept check asks about the attempt a frame names, and the agent stream's restore about the
 * messages its live turns are tagged with. A message is handled once an attempt of it is recorded
 * (`handledRecord`), once a host record says it was shown, or once a row with its tag follows its
 * acceptance, with no record of another binding between them (`handledMessages`).
 *
 * A record's state keeps what was first handled in the 72 hours before its build
 * (`DELIVERY_DUPLICATE_WINDOW_MS`, the stream's redelivery window), and the messages accepted, or
 * ended unshown, in them that a later entry can still show. A filter holds the attempts and
 * messages it drops: a query of one it holds no row for, and may have dropped, throws the fence,
 * so none expires.
 */
export function handledAttemptsReducer(
  fence: HistoryFence
): SessionReducer<HandledState, HandledAttempts, HandledQuery> {
  return {
    id: "pi-envoy.handled-attempts",
    version: 3,
    scope: "file",
    retains: `the attempts and shown messages of every branch first handled in the 72 hours before the record, the messages accepted or ended unshown in them that a later entry can show, and ${DROPPED_KEYS_FORMAT} of the older attempts and messages`,
    init: () => ({
      attempts: [],
      binding: null,
      accepted: [],
      unshown: [],
      completions: [],
      dropped: "",
    }),
    step(state, entry) {
      if (entry.type !== "custom") {
        if (state.accepted.length === 0) return;
        const tag = storedTag(entry.type === "message" ? entry.message : entry);
        if (tag !== undefined && state.accepted.some(([id]) => id === tag)) {
          noteShown(state, tag, entryTime(entry));
        }
        return;
      }
      const record = handledRecord(entry);
      if (record !== undefined) {
        const key = handledAttemptKey(record.messageId, record.attempt);
        if (rowAt(state.attempts, attemptOf, key) === undefined) {
          pushRow(state.attempts, [record.messageId, key, entryTime(entry)]);
        }
        return;
      }
      const messageId = stringField(customData(entry, HANDLED_ATTEMPT_ENTRY), "message_id");
      if (messageId !== undefined) noteShown(state, messageId, entryTime(entry));
      for (const told of personRecords(entry)) noteRecord(state, told, entryTime(entry));
    },
    bound(state, builtAt) {
      const after = builtAt - DELIVERY_DUPLICATE_WINDOW_MS;
      const dropped: string[] = [];
      const keeps = (at: number | null, messageId: string, key: string | null = null): boolean => {
        if (at === null || at > after) return true;
        dropped.push(droppedMessage(messageId));
        if (key !== null) dropped.push(droppedAttempt(key));
        return false;
      };
      return {
        attempts: state.attempts.filter(([messageId, key, at]) => keeps(at, messageId, key)),
        binding: state.binding,
        accepted: state.accepted.filter(([messageId, at]) => keeps(at, messageId)),
        unshown: state.unshown.filter(([, messageId, at]) => keeps(at, messageId)),
        completions: null,
        dropped: withDropped(state.dropped, dropped),
      };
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
    validate(value): value is HandledState {
      if (typeof value !== "object" || value === null) return false;
      const { attempts, binding, accepted, unshown, completions, dropped } = value as Record<
        string,
        unknown
      >;
      const isTime = (at: unknown) => at === null || typeof at === "number";
      const areRows = (rows: unknown, isRow: (row: readonly unknown[]) => boolean) =>
        Array.isArray(rows) && rows.every((row: unknown) => Array.isArray(row) && isRow(row));
      return (
        areRows(
          attempts,
          ([messageId, key, at]) =>
            typeof messageId === "string" && (key === null || typeof key === "string") && isTime(at)
        ) &&
        (binding === null || typeof binding === "string") &&
        areRows(accepted, ([messageId, at]) => typeof messageId === "string" && isTime(at)) &&
        areRows(
          unshown,
          ([completionId, messageId, at, of]) =>
            typeof completionId === "string" &&
            typeof messageId === "string" &&
            isTime(at) &&
            typeof of === "string"
        ) &&
        (completions === null ||
          (Array.isArray(completions) && completions.every((key) => typeof key === "string"))) &&
        isDroppedKeys(dropped)
      );
    },
  };
}
