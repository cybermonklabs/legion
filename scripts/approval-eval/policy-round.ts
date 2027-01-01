import { clopperPearsonUpper, DEFAULT_CONFIDENCE } from "./stats";

export type RoundKind = "approvals" | "questions";
export type RoundState = "met" | "unmet" | "unmeasured";

export interface PolicyAttempt {
  sessionId: string;
  verdict: "act" | "hold" | "cannot_judge";
  decision: string;
  agreed: boolean | null;
}

export interface PolicyCase {
  caseId: string;
  kind: RoundKind;
  baselineAgreed: boolean | null;
  ownerAnswer?: { ref: string; at: string };
  sampled?: boolean;
  attempts: PolicyAttempt[];
}

interface RepetitionScore {
  repetition: number;
  eligible: number;
  disagreements: number;
  agreement: number | null;
}

export interface PolicyRound extends Omit<RepetitionScore, "repetition"> {
  kind: RoundKind;
  state: RoundState;
  total: number;
  minimumAnswers: number;
  upperDisagreement: number | null;
  confidence: number;
  disagreementLimit: number;
  shareDecided: number | null;
  shareDecidedAtBound: number | null;
  baseline: {
    name: "always_approve" | "recommendation";
    matched: number;
    counted: number;
    absent: number;
    agreement: number | null;
  };
  repeatSpread: RepetitionScore[];
  unstableCases: string[];
  sampledCases: string[];
  cases: PolicyCase[];
  unreadSpecProjects?: readonly string[];
}

export const DISAGREEMENT_LIMIT = 0.05;

function fraction(numerator: number, denominator: number) {
  return denominator === 0 ? null : numerator / denominator;
}

function readRepetition(cases: readonly PolicyCase[], repetition: number): RepetitionScore {
  let eligible = 0;
  let disagreements = 0;
  for (const row of cases) {
    const attempt = row.attempts[repetition];
    if (attempt.verdict !== "act") continue;
    eligible++;
    if (attempt.agreed === false) disagreements++;
  }
  return {
    repetition,
    eligible,
    disagreements,
    agreement: fraction(eligible - disagreements, eligible),
  };
}

export function scorePolicyRound(
  input: readonly PolicyCase[],
  kind: RoundKind,
  minimumAnswers: number,
  unreadSpecProjects: readonly string[] = []
): PolicyRound {
  if (!Number.isSafeInteger(minimumAnswers) || minimumAnswers < 1) {
    throw new RangeError("The configured minimum answer count must be a positive integer");
  }
  const cases = input.filter((row) => row.kind === kind);
  const repetitions = cases[0]?.attempts.length ?? 0;
  const caseIds = new Set<string>();
  const sessionIds = new Set<string>();
  for (const row of cases) {
    if (!row.caseId || caseIds.has(row.caseId)) {
      throw new Error(`Missing or repeated case ID: ${row.caseId}`);
    }
    caseIds.add(row.caseId);
    if (repetitions < 3 || row.attempts.length !== repetitions) {
      throw new Error(
        `${row.caseId}: expected the same three or more independent judgements per case`
      );
    }
    for (const attempt of row.attempts) {
      if (!attempt.sessionId || sessionIds.has(attempt.sessionId)) {
        throw new Error(`${row.caseId}: judgement session missing or reused`);
      }
      sessionIds.add(attempt.sessionId);
      if (
        !attempt.decision ||
        !["act", "hold", "cannot_judge"].includes(attempt.verdict) ||
        (attempt.verdict === "act" ? typeof attempt.agreed !== "boolean" : attempt.agreed !== null)
      ) {
        throw new Error(`${row.caseId}: invalid scored judgement`);
      }
    }
  }
  const { eligible, disagreements, agreement } = readRepetition(cases, 0);
  const upperDisagreement =
    eligible === 0 ? null : clopperPearsonUpper(disagreements, eligible, DEFAULT_CONFIDENCE);
  const state: RoundState =
    eligible < minimumAnswers || unreadSpecProjects.length > 0
      ? "unmeasured"
      : upperDisagreement !== null && upperDisagreement <= DISAGREEMENT_LIMIT
        ? "met"
        : "unmet";
  const baselineCount = cases.filter((row) => row.baselineAgreed !== null).length;
  const baselineMatches = cases.filter((row) => row.baselineAgreed === true).length;
  return {
    kind,
    state,
    total: cases.length,
    eligible,
    disagreements,
    agreement,
    minimumAnswers,
    upperDisagreement,
    confidence: DEFAULT_CONFIDENCE,
    disagreementLimit: DISAGREEMENT_LIMIT,
    shareDecided: fraction(eligible, cases.length),
    shareDecidedAtBound: cases.length === 0 ? null : state === "met" ? eligible / cases.length : 0,
    baseline: {
      name: kind === "approvals" ? "always_approve" : "recommendation",
      matched: baselineMatches,
      counted: baselineCount,
      absent: cases.length - baselineCount,
      agreement: fraction(baselineMatches, baselineCount),
    },
    repeatSpread: Array.from({ length: repetitions }, (_, repetition) =>
      readRepetition(cases, repetition)
    ),
    unstableCases: cases
      .filter(({ attempts: [first, ...rest] }) =>
        rest.some(
          (attempt) =>
            attempt.verdict !== first.verdict ||
            attempt.decision !== first.decision ||
            attempt.agreed !== first.agreed
        )
      )
      .map((row) => row.caseId),
    sampledCases: cases.filter((row) => row.sampled).map((row) => row.caseId),
    cases,
    ...(unreadSpecProjects.length && { unreadSpecProjects }),
  };
}
