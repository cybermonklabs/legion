import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import type {
  HistoryFence,
  HostEntry,
  SessionContext,
  SessionReducer,
} from "@legion/pi-shared/pi-types";

type SessionManager = SessionContext["sessionManager"];

export interface TranscriptBranchPosition {
  leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
}

/**
 * What a stream restore reads of the branch the session is on, from entry metadata alone: its
 * last entry (`transcriptBranchLeaf`), where its latest `/clear` leaves it and that `/clear`'s id,
 * the marker the latest navigation after that `/clear` wrote (`transcriptBranchId`), whether a
 * message lies between that `/clear` and the live context (`transcriptMayHaveHistory`), and the
 * live context's messages from that `/clear` on: the host's own objects, whose bodies nothing
 * here reads. `liveContextReducer` answers it from a resumed session's loaded tail and what the
 * resume record kept of the entries before its cut; `transcriptBranchView` from a whole branch.
 */
export interface TranscriptBranchView {
  readonly leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
  readonly branchId: string | undefined;
  readonly hasEarlier: boolean;
  readonly messages: readonly unknown[];
}

export interface TranscriptBranchRebuild {
  readonly kind: "initial" | "reset" | "navigation";
  readonly view: TranscriptBranchView;
  readonly position: TranscriptBranchPosition;
}

export type TranscriptBranchDecision =
  | TranscriptBranchRebuild
  | { readonly kind: "continued"; readonly leaf: TranscriptBranchPosition["leaf"] }
  | undefined;

function entryField(entry: unknown, field: string): unknown {
  return typeof entry === "object" && entry !== null ? Reflect.get(entry, field) : undefined;
}

export const AGENT_STREAM_BRANCH_ENTRY = "envoy-stream-branch";

/** A `/clear` cuts the current branch even when a later compaction points farther back. */
export function transcriptHistoryStart(branch: readonly unknown[]): number {
  return branch.findLastIndex((entry) => entryField(entry, "type") === "reset_boundary") + 1;
}

function transcriptResetId(branch: readonly unknown[], start: number): string | undefined {
  const id = entryField(branch[start - 1], "id");
  return typeof id === "string" ? `reset:${id}` : undefined;
}

/** Read only extension metadata after the latest reset; a marker before it is abandoned. */
export function transcriptBranchId(branch: readonly unknown[], start: number): string | undefined {
  for (let index = branch.length - 1; index >= start; index -= 1) {
    const entry = branch[index];
    if (
      entryField(entry, "type") !== "custom" ||
      entryField(entry, "customType") !== AGENT_STREAM_BRANCH_ENTRY
    ) {
      continue;
    }
    const id = entryField(entryField(entry, "data"), "id");
    if (typeof id === "string") return `branch:${id}`;
  }
  return undefined;
}

/** Identify a compaction's hidden records without reading cold message bodies. */
export function transcriptMayHaveHistory(
  branch: readonly unknown[],
  start: number,
  end: number
): boolean {
  for (let index = start; index < end; index += 1) {
    const type = entryField(branch[index], "type");
    if (type === "message" || type === "custom_message") return true;
  }
  return false;
}

export function transcriptBranchLeaf(branch: readonly unknown[]): string | null | undefined {
  if (branch.length === 0) return null;
  const id = entryField(branch.at(-1), "id");
  return typeof id === "string" ? id : undefined;
}

/** Inspect only entries appended since the last observation. `/clear` emits no session event;
 *  tree navigation can move the leaf before its session event reaches the extension. */
function transcriptContinues(
  manager: SessionManager,
  previous: string | null,
  leaf: string | null
): boolean {
  for (let id = leaf; id !== previous; ) {
    if (id === null) return false;
    const entry = manager.getEntry?.(id);
    if (entryField(entry, "type") === "reset_boundary") return false;
    const parent = entryField(entry, "parentId");
    if (typeof parent !== "string" && parent !== null) return false;
    id = parent;
  }
  return true;
}

/** Older hosts expose only the branch. Walk its metadata backward to the old leaf or a reset. */
function branchContinues(branch: readonly unknown[], previous: string | null): boolean {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = branch[index];
    if (entryField(entry, "id") === previous) return true;
    if (entryField(entry, "type") === "reset_boundary") return false;
  }
  return previous === null;
}

/** Classify the branch without touching message bodies or changing the observed position.
 * Undefined means the leaf did not move. A tree hook can revisit an existing descendant, so
 * ancestry alone does not establish continuation for that hook. `readView` reads the branch's
 * view, once no cheaper check settles the move: a resumed session reads it through its reducers
 * (`liveContextReducer`), so neither the decision nor its view walks the branch to its root. An
 * older host without ancestry shows its leaf and a continuation through its branch alone. */
export function transcriptBranchDecision(
  manager: SessionManager,
  previous: TranscriptBranchPosition | undefined,
  readView: () => TranscriptBranchView,
  navigated = false
): TranscriptBranchDecision {
  const nativeLeaf = manager.getLeafId?.();
  const previousLeaf = previous?.leaf;
  const hasAncestry =
    nativeLeaf !== undefined && previousLeaf !== undefined && manager.getEntry !== undefined;
  if (nativeLeaf !== undefined && nativeLeaf === previousLeaf) return undefined;
  if (!navigated && hasAncestry && transcriptContinues(manager, previousLeaf, nativeLeaf)) {
    return { kind: "continued", leaf: nativeLeaf };
  }
  if (previous !== undefined && !hasAncestry) {
    const branch = manager.getBranch?.() ?? [];
    const branchLeaf = nativeLeaf === undefined ? transcriptBranchLeaf(branch) : nativeLeaf;
    if (branchLeaf !== undefined && branchLeaf === previousLeaf) return undefined;
    if (!navigated && previousLeaf !== undefined && branchContinues(branch, previousLeaf)) {
      return { kind: "continued", leaf: branchLeaf };
    }
  }

  const view = readView();
  const leaf = nativeLeaf === undefined ? view.leaf : nativeLeaf;
  const { historyStart, resetId } = view;
  if (
    previous !== undefined &&
    !navigated &&
    historyStart === previous.historyStart &&
    resetId === previous.resetId &&
    (leaf === undefined || previousLeaf === undefined)
  ) {
    return { kind: "continued", leaf };
  }
  const kind =
    previous === undefined
      ? "initial"
      : !navigated && resetId !== undefined && resetId !== previous.resetId
        ? "reset"
        : "navigation";
  return { kind, position: { historyStart, leaf, resetId }, view };
}

/**
 * A session branch's own messages, oldest first. A restore starts at the live context's cut;
 * a history page can walk behind compaction, but never behind the latest `/clear`.
 *
 * A `message` entry holds that message itself, the host's own object, which `restore` copies for
 * each message it keeps. A `custom_message` entry is how the host writes a custom message, an
 * Envoy card among them, and is read back as the host's own `customMessageEntryMessage` rebuilds
 * it (`packages/tui/src/chat/transcript-entry.ts` at the pinned tag): `role: "custom"`, its type,
 * content, display, details and tag (and `startedTurn` on one that started a turn, which the
 * stream does not read), stamped with the entry's time, which the host writes from the
 * message's own (`appendCustomMessageEntry`). Its content and details are read from the entry when
 * the stream asks for them, and only then: a card's details for its slot, its content for the
 * slot of a card that names no id, and both when `restore` copies a card it keeps. Any other entry
 * (a compaction, a branch summary, a model change, an extension's record) holds no message
 * `message_end` is handed, and is passed over.
 */
export function* transcriptMessages(branch: readonly unknown[], start = 0): Iterable<unknown> {
  for (let index = start; index < branch.length; index += 1) {
    const entry = branch[index];
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message") {
      if ("message" in entry) yield entry.message;
      continue;
    }
    if (entry.type !== "custom_message") continue;
    const timestamp =
      "timestamp" in entry && typeof entry.timestamp === "string"
        ? Date.parse(entry.timestamp)
        : Number.NaN;
    if (!Number.isFinite(timestamp)) continue;
    yield {
      customType: "customType" in entry ? entry.customType : undefined,
      display: "display" in entry ? entry.display : undefined,
      role: "custom",
      timestamp,
      ...("tag" in entry && typeof entry.tag === "string" && { tag: entry.tag }),
      get content(): unknown {
        return Reflect.get(entry, "content");
      },
      get details(): unknown {
        return Reflect.get(entry, "details");
      },
    };
  }
}

/**
 * What a compaction's resume record keeps of the branch's entries before its cut for the stream's
 * branch view (`TranscriptBranchView`): how many lie on the branch, where the latest `/clear`
 * among them leaves it and that `/clear`'s id, the marker the latest navigation after that
 * `/clear` wrote, and whether a message follows that `/clear`: two numbers, two ids and a flag,
 * however long the session, with no body and no entry's ancestry. An absent id is `null`, which
 * the record's JSON keeps.
 */
interface BranchPrefix {
  readonly length: number;
  readonly historyStart: number;
  readonly resetId: string | null;
  readonly branchId: string | null;
  readonly hasMessages: boolean;
}

/** No entry before the ones read: a fold from the branch's root. */
const NO_PREFIX: BranchPrefix = {
  length: 0,
  historyStart: 0,
  resetId: null,
  branchId: null,
  hasMessages: false,
};

function isBranchPrefix(value: unknown): value is BranchPrefix {
  if (typeof value !== "object" || value === null) return false;
  const length: unknown = Reflect.get(value, "length");
  const historyStart: unknown = Reflect.get(value, "historyStart");
  const resetId: unknown = Reflect.get(value, "resetId");
  const branchId: unknown = Reflect.get(value, "branchId");
  return (
    typeof length === "number" &&
    typeof historyStart === "number" &&
    Number.isSafeInteger(length) &&
    Number.isSafeInteger(historyStart) &&
    historyStart >= 0 &&
    historyStart <= length &&
    (resetId === null || typeof resetId === "string") &&
    (branchId === null || typeof branchId === "string") &&
    typeof Reflect.get(value, "hasMessages") === "boolean"
  );
}

/** `prefix` followed by `entries`, the next entries of the branch: what a record whose cut
 *  follows them keeps. A `/clear` among `entries` starts the view over at it; `start` is where
 *  the latest one leaves them (`transcriptHistoryStart`), for a caller that already has it. */
function branchPrefix(
  prefix: BranchPrefix,
  entries: readonly unknown[],
  start = transcriptHistoryStart(entries)
): BranchPrefix {
  const cleared = start > 0;
  return {
    length: prefix.length + entries.length,
    historyStart: cleared ? prefix.length + start : prefix.historyStart,
    resetId: cleared ? (transcriptResetId(entries, start) ?? null) : prefix.resetId,
    branchId: transcriptBranchId(entries, start) ?? (cleared ? null : prefix.branchId),
    hasMessages:
      transcriptMayHaveHistory(entries, start, entries.length) || (!cleared && prefix.hasMessages),
  };
}

/** The view of the branch `prefix` and then `entries` make, whose live context is `live`, a
 *  suffix of `entries` (`liveContext`). */
function branchView(
  prefix: BranchPrefix,
  entries: readonly unknown[],
  live: readonly unknown[]
): TranscriptBranchView {
  const start = transcriptHistoryStart(entries);
  const liveStart = Math.max(start, entries.length - live.length);
  const through = branchPrefix(prefix, entries, start);
  return {
    leaf: transcriptBranchLeaf(entries),
    historyStart: through.historyStart,
    resetId: through.resetId ?? undefined,
    branchId: through.branchId ?? undefined,
    hasEarlier:
      (start === 0 && prefix.hasMessages) || transcriptMayHaveHistory(entries, start, liveStart),
    messages: [...transcriptMessages(entries, liveStart)],
  };
}

/** The view of `branch`, a whole branch, root first: the reading `liveContextReducer` answers
 *  from a resumed session's record and loaded tail. */
export function transcriptBranchView(branch: readonly unknown[]): TranscriptBranchView {
  return branchView(NO_PREFIX, branch, liveContext(branch));
}

interface LiveState {
  entries: HostEntry[];
  bounded: boolean;
  /** What the bound kept of the entries before the loaded cut (`BranchPrefix`). */
  before: BranchPrefix;
}

/** The host's current transcript context, shared by stream and picture restoration, and the
 *  branch view the stream's ring restores from and observes moves against. `pictures` reads the
 *  live bodies when it is first read, and only then, so a reader of the branch alone reads no
 *  body; a reader of the pictures reads them inside its `readHistory` read, where a fence on a
 *  body loads the older entries before any effect. */
export interface LiveContext {
  readonly messages: readonly unknown[];
  readonly pictures: readonly string[];
  readonly branch: TranscriptBranchView;
}

/** Reads only live bodies. A record stores no pre-cut bodies: its cut and compaction are in the
 *  host's loaded tail. A later compaction asking for an older body raises the fence; one whose
 *  `firstKeptEntryId` is empty keeps no entry, and `liveContext` starts at it. The branch view's
 *  marker and `/clear` survive the cut as the record's `BranchPrefix`. */
export function liveContextReducer(fence: HistoryFence): SessionReducer<LiveState, LiveContext> {
  return {
    id: "pi-envoy.live-context",
    version: 2,
    scope: "path",
    retains:
      "live transcript context from the host's compaction cut or reset boundary; no pre-cut bodies; of the entries before the cut, their count, the latest reset's place and id, the agent stream branch marker after it and whether a message follows it",
    init: () => ({ entries: [], bounded: false, before: { ...NO_PREFIX } }),
    step(state, entry) {
      state.entries.push(entry);
    },
    bound: (state) => ({
      entries: [],
      bounded: true,
      before: branchPrefix(state.before, state.entries),
    }),
    read(state) {
      if (state.bounded) {
        let found = false;
        for (let index = state.entries.length - 1; index >= 0; index--) {
          const entry = state.entries[index];
          if (entry?.type === "reset_boundary") {
            found = true;
            break;
          }
          if (entry?.type !== "compaction") continue;
          const kept = entry.firstKeptEntryId;
          if (
            typeof kept === "string" &&
            kept !== "" &&
            kept !== entry.id &&
            !state.entries.slice(0, index).some((candidate) => candidate.id === kept)
          ) {
            throw fence(
              "read pi-envoy.live-context (a compaction keeping entries before the loaded cut)"
            );
          }
          found = true;
          break;
        }
        if (!found) throw fence("read pi-envoy.live-context (no loaded context boundary)");
      }
      const live = liveContext(state.entries);
      let pictures: readonly string[] | undefined;
      return {
        messages: [...transcriptMessages(live)],
        get pictures() {
          pictures ??= transcriptPictures(live);
          return pictures;
        },
        branch: branchView(state.before, state.entries, live),
      };
    },
    validate: (state): state is LiveState =>
      typeof state === "object" &&
      state !== null &&
      "entries" in state &&
      Array.isArray(state.entries) &&
      state.entries.every((entry: unknown) => typeof entry === "object" && entry !== null) &&
      "bounded" in state &&
      typeof state.bounded === "boolean" &&
      "before" in state &&
      isBranchPrefix(state.before),
  };
}
