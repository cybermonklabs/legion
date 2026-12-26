import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import { grownFold } from "@legion/pi-shared/grown-fold";
import type {
  HistoryFence,
  HostEntry,
  SessionContext,
  SessionReducer,
} from "@legion/pi-shared/pi-types";
import {
  DISPATCH_FIRST_ENTRY,
  fields,
  RUNTIME_CONTEXT_ENTRY,
  transcriptEntryId,
} from "./transcript-messages";

type SessionManager = SessionContext["sessionManager"];

export interface TranscriptBranchPosition {
  leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
}

export interface TranscriptBranchView {
  readonly leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
  readonly branchId: string | undefined;
  readonly hasEarlier: boolean;
  readonly live: readonly unknown[];
  readonly dispatchFirst: HostEntry | undefined;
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

export const AGENT_STREAM_BRANCH_ENTRY = "envoy-stream-branch";

export function transcriptHistoryStart(branch: readonly unknown[]): number {
  return historyStarts(branch).start;
}

const historyStarts = grownFold(
  () => ({ read: 0, start: 0 }),
  (walked, entry) => {
    walked.read += 1;
    if (fields(entry)?.type === "reset_boundary") walked.start = walked.read;
  }
);

function transcriptResetId(branch: readonly unknown[], start: number): string | undefined {
  const id = transcriptEntryId(branch[start - 1]);
  return id === undefined ? undefined : `reset:${id}`;
}

export function transcriptBranchId(branch: readonly unknown[], start: number): string | undefined {
  for (let index = branch.length - 1; index >= start; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type !== "custom" || entry.customType !== AGENT_STREAM_BRANCH_ENTRY) continue;
    const id = fields(entry.data)?.id;
    if (typeof id === "string") return `branch:${id}`;
  }
  return undefined;
}

export function transcriptMayHaveHistory(
  branch: readonly unknown[],
  start: number,
  end: number
): boolean {
  for (let index = start; index < end; index += 1) {
    const entry = fields(branch[index]);
    if (
      entry?.type === "message" ||
      entry?.type === "custom_message" ||
      entry?.type === "compaction" ||
      entry?.type === "branch_summary"
    )
      return true;
    if (
      entry?.type === "custom" &&
      (entry.customType === RUNTIME_CONTEXT_ENTRY ||
        entry.customType === DISPATCH_FIRST_ENTRY ||
        entry.customType === "date-cwd-reminder" ||
        entry.customType === "experimental_context_notes")
    ) {
      return true;
    }
  }
  return false;
}

export function transcriptBranchLeaf(branch: readonly unknown[]): string | null | undefined {
  if (branch.length === 0) return null;
  return transcriptEntryId(branch.at(-1));
}

function transcriptContinues(
  manager: SessionManager,
  previous: string | null,
  leaf: string | null
): boolean {
  for (let id = leaf; id !== previous; ) {
    if (id === null) return false;
    const entry = fields(manager.getEntry?.(id));
    if (entry?.type === "reset_boundary") return false;
    const parent = entry?.parentId;
    if (typeof parent !== "string" && parent !== null) return false;
    id = parent;
  }
  return true;
}

function branchContinues(branch: readonly unknown[], previous: string | null): boolean {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.id === previous) return true;
    if (entry?.type === "reset_boundary") return false;
  }
  return previous === null;
}

export function* branchNewestFirst(manager: SessionManager): Generator<unknown, void> {
  const leaf = manager.getLeafId?.();
  if (leaf === undefined || manager.getEntry === undefined) {
    const branch = manager.getBranch?.() ?? [];
    for (let index = branch.length - 1; index >= 0; index -= 1) yield branch[index];
    return;
  }
  for (let id = leaf; id !== null; ) {
    const entry = fields(manager.getEntry(id));
    if (entry === undefined) return;
    yield entry;
    const parent = entry.parentId;
    if (typeof parent !== "string") return;
    id = parent;
  }
}

export function branchAfter(manager: SessionManager, since: string): unknown[] | undefined {
  const after: unknown[] = [];
  for (const entry of branchNewestFirst(manager)) {
    if (transcriptEntryId(entry) === since) return after.reverse();
    after.push(entry);
  }
  return undefined;
}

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

interface BranchPrefix {
  readonly length: number;
  readonly historyStart: number;
  readonly resetId: string | null;
  readonly branchId: string | null;
  readonly hasMessages: boolean;
  readonly dispatchFirst: HostEntry | null;
}

const NO_PREFIX: BranchPrefix = {
  length: 0,
  historyStart: 0,
  resetId: null,
  branchId: null,
  hasMessages: false,
  dispatchFirst: null,
};

function isBranchPrefix(value: unknown): value is BranchPrefix {
  if (typeof value !== "object" || value === null) return false;
  const length: unknown = Reflect.get(value, "length");
  const historyStart: unknown = Reflect.get(value, "historyStart");
  const resetId: unknown = Reflect.get(value, "resetId");
  const branchId: unknown = Reflect.get(value, "branchId");
  const dispatchFirst: unknown = Reflect.get(value, "dispatchFirst");
  return (
    typeof length === "number" &&
    typeof historyStart === "number" &&
    Number.isSafeInteger(length) &&
    Number.isSafeInteger(historyStart) &&
    historyStart >= 0 &&
    historyStart <= length &&
    (resetId === null || typeof resetId === "string") &&
    (branchId === null || typeof branchId === "string") &&
    typeof Reflect.get(value, "hasMessages") === "boolean" &&
    (dispatchFirst === null || (typeof dispatchFirst === "object" && dispatchFirst !== null))
  );
}

function newestDispatchFirst(
  entries: readonly unknown[],
  start: number,
  end: number
): HostEntry | undefined {
  for (let index = end - 1; index >= start; index -= 1) {
    const entry = fields(entries[index]);
    if (entry?.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY) return entry;
  }
  return undefined;
}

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
    dispatchFirst:
      newestDispatchFirst(entries, start, entries.length) ??
      (cleared ? null : prefix.dispatchFirst),
  };
}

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
    live: entries.slice(liveStart),
    dispatchFirst:
      newestDispatchFirst(entries, start, liveStart) ??
      (start === 0 ? (prefix.dispatchFirst ?? undefined) : undefined),
  };
}

export function transcriptBranchView(branch: readonly unknown[]): TranscriptBranchView {
  return branchView(NO_PREFIX, branch, liveContext(branch));
}

export function transcriptViewBranch(view: TranscriptBranchView): readonly unknown[] {
  return view.dispatchFirst === undefined ? view.live : [view.dispatchFirst, ...view.live];
}

interface LiveState {
  entries: HostEntry[];
  bounded: boolean;
  before: BranchPrefix;
}

export interface LiveContext {
  readonly pictures: readonly string[];
  readonly branch: TranscriptBranchView;
}

export function liveContextReducer(fence: HistoryFence): SessionReducer<LiveState, LiveContext> {
  return {
    id: "pi-envoy.live-context",
    version: 3,
    scope: "path",
    retains:
      "live transcript context from the host's compaction cut or reset boundary; no pre-cut bodies; of the entries before the cut, their count, the latest reset's place and id, the agent stream branch marker after it, whether a message follows it and the newest Dispatch instructions entry after it",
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
        if (!found) throw fence("read pi-envoy.live-context (no loaded context boundary)", false);
      }
      const live = liveContext(state.entries);
      let pictures: readonly string[] | undefined;
      return {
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
