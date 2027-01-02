export type ChangeVerdict = "explained" | "true" | "disputed" | "real-unpredictable" | "false";
export interface ChangeJudgment {
  verdict: ChangeVerdict;
  reason?: string;
}
type MissCause = "generator-miss" | "reader-wrong";
type OriginalResult = "met" | "missed" | "not-evaluated";
const outcomeVerdicts = {
  reported: "met",
  "could-not-resolve": "unresolved",
  "no-change-held": "none-expected-none-seen",
  "entry-wrong": "reader-wrong",
  silent: "generator-miss",
  disputed: "disputed",
} as const;
type Outcome = keyof typeof outcomeVerdicts;
type ExpectationVerdict = (typeof outcomeVerdicts)[Outcome];
interface ExpectationJudgment {
  kind: string;
  verdict: ExpectationVerdict;
  what: string;
  reason?: string;
  before?: { matched: number; missed: number };
  original?: OriginalResult;
}
export interface ComparisonJudgments {
  counts: Record<ChangeVerdict, number>;
  expectations: ExpectationJudgment[];
  dropped: (ChangeJudgment & { what: string })[];
  outcomes?: Record<Outcome, number>;
}
