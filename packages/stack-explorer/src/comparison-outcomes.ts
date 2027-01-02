const reportingOutcomes = ["reported", "unresolved", "silent", "notEvaluated"] as const;
export type ReportingOutcome = (typeof reportingOutcomes)[number];
type Counts = Record<ReportingOutcome, number>;
interface Reason {
  what: string;
  why: string;
}
export interface ComparisonOutcomes {
  counts: Counts;
  unresolved: { kind?: string; reasons: Reason[] }[];
}
