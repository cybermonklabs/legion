import type { ComparisonOutcomes } from "./comparison-outcomes";
import type { ChangeJudgment, ComparisonJudgments } from "./comparison-verdict";

export type CommitSide = "old" | "new";
export type Picture = "wanted" | CommitSide;
export type Mark = "added" | "removed" | "changed";

export interface SnapshotBox {
  id: string;
  name: string;
  kind: string | null;
  layer?: string | null;
  in: string | null;
  where?: SourceLocation;
  stub?: true;
}
export interface SnapshotRow {
  id: string;
  kind: string;
  name: string;
  from: string;
  to: string;
  shown: boolean | null;
  why: string | null;
  ownBytes?: number;
  direction?: string;
  crosses?: unknown;
  ends?: { from?: { file?: string; line?: number }[]; to?: { file?: string; line?: number }[] };
}
export interface Snapshot {
  commit: string;
  boxes: SnapshotBox[];
  rows: SnapshotRow[];
}
interface SourceLocation {
  file: string;
  line: number;
  symbol?: string;
}
export interface Change {
  entity: "box" | "row";
  id: string;
  kind: string;
  mark: Mark | "moved" | "state";
  oldId?: string;
  fields?: string[];
  lines?: { file: string; old: number; new: number }[];
  old?: { where?: SourceLocation };
  new?: { where?: SourceLocation };
  judgment?: ChangeJudgment;
}
interface CoverageKind {
  kind: string;
  name: string;
  module?: string;
}

interface ReviewCounts {
  shown: number;
  held: number;
}
interface ReviewState extends CoverageKind {
  old: ReviewCounts | null;
  new: ReviewCounts | null;
  shownToHeld: number | null;
  heldToShown: number | null;
}

interface DroppedMove {
  module: string;
  what: string;
  lines?: Change["lines"];
  judgment?: ChangeJudgment;
}

export interface Comparison {
  old: Snapshot;
  new: Snapshot;
  compared: CoverageKind[];
  notCompared: (CoverageKind & { reason: string })[];
  expectations?: {
    matched: number;
    notEvaluated: number;
    unmatched: number;
    notReported?: number;
    readerWrong?: number;
  };
  judgments?: ComparisonJudgments;
  reporting?: ComparisonOutcomes;
  reviewState?: ReviewState[];
  changes: Change[];
  droppedMoves: DroppedMove[];
  draft: boolean;
}
