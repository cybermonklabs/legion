// Where the live view stands on an Oh My Pi session's branch: where its history starts after the
// newest `/clear`, which conversation the branch is, and whether the branch moved since the view
// last read it, read from the entries' tree fields and markers alone, never a message's body.
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { fields } from "./omp-tool-kinds";
import { ANSWERS_SENT_ENTRY } from "./session-answers-context";
import {
  DISPATCH_FIRST_ENTRY,
  RUNTIME_CONTEXT_ENTRY,
  transcriptEntryId,
} from "./transcript-messages";

type SessionManager = SessionContext["sessionManager"];

export interface TranscriptBranchPosition {
  leaf: string | null | undefined;
  readonly historyStart: number;
  readonly resetId: string | undefined;
}

export interface TranscriptBranchRebuild {
  readonly kind: "initial" | "reset" | "navigation";
  readonly branch: readonly unknown[];
  readonly position: TranscriptBranchPosition;
}

type TranscriptBranchDecision =
  | TranscriptBranchRebuild
  | { readonly kind: "continued"; readonly leaf: TranscriptBranchPosition["leaf"] }
  | undefined;

export const AGENT_STREAM_BRANCH_ENTRY = "envoy-stream-branch";

/** A `/clear` cuts the current branch even when a later compaction points farther back. */
export function transcriptHistoryStart(branch: readonly unknown[]): number {
  return branch.findLastIndex((entry) => fields(entry)?.type === "reset_boundary") + 1;
}

function transcriptResetId(branch: readonly unknown[], start: number): string | undefined {
  const id = transcriptEntryId(branch[start - 1]);
  return id === undefined ? undefined : `reset:${id}`;
}

/** Read only extension metadata after the latest reset; a marker before it is abandoned. */
export function transcriptBranchId(branch: readonly unknown[], start: number): string | undefined {
  for (let index = branch.length - 1; index >= start; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.type !== "custom" || entry.customType !== AGENT_STREAM_BRANCH_ENTRY) continue;
    const id = fields(entry.data)?.id;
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
        entry.customType === ANSWERS_SENT_ENTRY ||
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

/** The rebuild of a move of the branch to `branch` that no decision saw (`transcriptBranchDecision`
 *  reads it as going on from the leaf it last read, while the view's newest entry is not on it). */
export function transcriptBranchMoved(branch: readonly unknown[]): TranscriptBranchRebuild {
  const historyStart = transcriptHistoryStart(branch);
  return {
    branch,
    kind: "navigation",
    position: {
      historyStart,
      leaf: transcriptBranchLeaf(branch),
      resetId: transcriptResetId(branch, historyStart),
    },
  };
}

/** Inspect only entries appended since the last observation. */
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

/** Older hosts expose only the branch. Walk its metadata backward to the old leaf or a reset. */
function branchContinues(branch: readonly unknown[], previous: string | null): boolean {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    if (entry?.id === previous) return true;
    if (entry?.type === "reset_boundary") return false;
  }
  return previous === null;
}

/** Classify the branch without touching message bodies or changing the observed position. */
export function transcriptBranchDecision(
  manager: SessionManager,
  previous: TranscriptBranchPosition | undefined,
  knownBranch?: readonly unknown[],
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
  const branch = knownBranch ?? manager.getBranch?.() ?? [];
  const leaf = nativeLeaf === undefined ? transcriptBranchLeaf(branch) : nativeLeaf;
  if (previous !== undefined) {
    if (leaf !== undefined && leaf === previousLeaf) return undefined;
    if (
      !navigated &&
      !hasAncestry &&
      previousLeaf !== undefined &&
      branchContinues(branch, previousLeaf)
    )
      return { kind: "continued", leaf };
  }
  const historyStart = transcriptHistoryStart(branch);
  const resetId = transcriptResetId(branch, historyStart);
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
  return { branch, kind, position: { historyStart, leaf, resetId } };
}
