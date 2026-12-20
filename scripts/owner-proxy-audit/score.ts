// Agreement's arithmetic: the one-sided exact lower bound on a rate, the backtest's score of its
// judged cases, and the seeded draw of the cases it judges.
import type { Outcome, OutcomeEvent } from "../owner-proxy/graph/outcome.ts";
import type { Exclusion, JudgeAnswer } from "./backtest-judge.ts";

/**
 * The confidence of every bound here: the one-sided 95% exact (Clopper-Pearson) lower bound, which
 * is the lower end of the two-sided 90% interval. 18 of 20 gives 0.717.
 */
export const DEFAULT_CONFIDENCE = 0.95;

/** Where the continued fraction gives up: it converges in far fewer steps at every count here. */
const BETA_ITERATIONS = 300;
/** How close two successive terms of the continued fraction must be before it is done. */
const BETA_EPSILON = 3e-16;
/** A stand-in for a zero denominator, which the modified Lentz method may not divide by. */
const BETA_TINY = 1e-300;
/** Bisection steps on [0, 1]: 60 already reaches the spacing of a double near 1. */
const QUANTILE_ITERATIONS = 80;
/** Lanczos coefficients (g = 7, n = 9), the usual set for a double-precision log gamma. */
const LANCZOS = [
  0.999_999_999_999_809_93, 676.520_368_121_885_1, -1259.139_216_722_402_8, 771.323_428_777_653_13,
  -176.615_029_162_140_6, 12.507_343_278_686_905, -0.138_571_095_265_720_12,
  9.984_369_578_019_572e-6, 1.505_632_735_149_311_6e-7,
];

/** log Γ(x) for x > 0, by the Lanczos approximation. */
function logGamma(x: number): number {
  const z = x - 1;
  let series = LANCZOS[0] as number;
  for (let i = 1; i < LANCZOS.length; i += 1) series += (LANCZOS[i] as number) / (z + i);
  const t = z + 7.5;
  return 0.5 * Math.log(2 * Math.PI) + (z + 0.5) * Math.log(t) - t + Math.log(series);
}

/**
 * The continued fraction of the incomplete beta function, by the modified Lentz method. It
 * converges quickly only for x below (a + 1) / (a + b + 2), which is why its caller reflects.
 */
function betaContinuedFraction(a: number, b: number, x: number): number {
  const qab = a + b;
  const qap = a + 1;
  const qam = a - 1;
  let c = 1;
  let d = 1 - (qab * x) / qap;
  if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
  d = 1 / d;
  let h = d;
  for (let m = 1; m <= BETA_ITERATIONS; m += 1) {
    const m2 = 2 * m;
    const even = (m * (b - m) * x) / ((qam + m2) * (a + m2));
    d = 1 + even * d;
    if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
    c = 1 + even / c;
    if (Math.abs(c) < BETA_TINY) c = BETA_TINY;
    d = 1 / d;
    h *= d * c;
    const odd = (-(a + m) * (qab + m) * x) / ((a + m2) * (qap + m2));
    d = 1 + odd * d;
    if (Math.abs(d) < BETA_TINY) d = BETA_TINY;
    c = 1 + odd / c;
    if (Math.abs(c) < BETA_TINY) c = BETA_TINY;
    d = 1 / d;
    const step = d * c;
    h *= step;
    if (Math.abs(step - 1) < BETA_EPSILON) break;
  }
  return h;
}

/**
 * The regularized incomplete beta function I_x(a, b): for whole a and b a sum of binomial terms,
 * so the bound built on it is exact binomial arithmetic rather than an approximation of it.
 */
function regularizedIncompleteBeta(x: number, a: number, b: number): number {
  if (x <= 0) return 0;
  if (x >= 1) return 1;
  const front = Math.exp(
    logGamma(a + b) - logGamma(a) - logGamma(b) + a * Math.log(x) + b * Math.log1p(-x)
  );
  return x < (a + 1) / (a + b + 2)
    ? (front * betaContinuedFraction(a, b, x)) / a
    : 1 - (front * betaContinuedFraction(b, a, 1 - x)) / b;
}

/** The x at which I_x(a, b) is `p`, found by bisection on a function that only rises. */
function betaQuantile(p: number, a: number, b: number): number {
  let low = 0;
  let high = 1;
  for (let i = 0; i < QUANTILE_ITERATIONS; i += 1) {
    const middle = (low + high) / 2;
    if (middle <= low || middle >= high) break;
    if (regularizedIncompleteBeta(middle, a, b) < p) low = middle;
    else high = middle;
  }
  return (low + high) / 2;
}

/**
 * The one-sided Clopper-Pearson lower bound on the rate of `successes` in `trials`: the smallest
 * rate under which what was seen is not yet improbable at `confidence`, read as one minus the
 * upper bound on the failure rate, BetaInv(confidence; failures + 1, trials - failures).
 */
export function clopperPearsonLower(successes: number, trials: number, confidence: number): number {
  if (!Number.isInteger(trials) || trials <= 0) {
    throw new RangeError(`trials must be a whole number above zero, not ${trials}`);
  }
  if (!Number.isInteger(successes) || successes < 0 || successes > trials) {
    throw new RangeError(`successes must be a whole number from 0 to ${trials}, not ${successes}`);
  }
  if (!(confidence > 0) || !(confidence < 1)) {
    throw new RangeError(`confidence must be between 0 and 1, not ${confidence}`);
  }
  const failures = trials - successes;
  if (failures === trials) return 0;
  // I_x(1, n) = 1 - (1 - x)^n, so the quantile at no failure at all is closed form.
  if (failures === 0) return (1 - confidence) ** (1 / trials);
  return 1 - betaQuantile(confidence, failures + 1, trials - failures);
}

export interface ClassScore {
  agreed: number;
  total: number;
  /** The one-sided lower bound at DEFAULT_CONFIDENCE; null with no scored case. */
  lower: number | null;
}

interface BacktestScore {
  byClass: Record<Outcome, ClassScore>;
  overall: ClassScore;
  /** Answering `ask` to every scored case: the baseline the judge must beat. */
  alwaysAsk: ClassScore;
  /** Rows: the expected outcome; columns: the judge's verdict, `none` for no verdict. */
  confusion: Record<Outcome, Record<Outcome | "none", number>>;
  excluded: Record<Exclusion, number>;
}

export function bounded(count: { agreed: number; total: number }): ClassScore {
  return {
    ...count,
    lower:
      count.total === 0 ? null : clopperPearsonLower(count.agreed, count.total, DEFAULT_CONFIDENCE),
  };
}

export function confusionTable(): Record<Outcome, Record<Outcome | "none", number>> {
  const row = () => ({ close: 0, link: 0, hand_on: 0, ask: 0, none: 0 });
  return { close: row(), link: row(), hand_on: row(), ask: row() };
}

export function scoreBacktest(
  rows: readonly { expected: Outcome; answer: JudgeAnswer; dir: string }[]
): BacktestScore {
  const counts = {
    close: { agreed: 0, total: 0 },
    link: { agreed: 0, total: 0 },
    hand_on: { agreed: 0, total: 0 },
    ask: { agreed: 0, total: 0 },
  };
  const overall = { agreed: 0, total: 0 };
  const alwaysAsk = { agreed: 0, total: 0 };
  const confusion = confusionTable();
  const excluded = { contaminated: 0, toolsUnknown: 0, unpriced: 0, failed: 0, refused: 0 };
  for (const { expected, answer } of rows) {
    if (answer.excluded !== null) {
      excluded[answer.excluded.as] += 1;
      continue;
    }
    const agreed = answer.verdict === expected ? 1 : 0;
    for (const count of [counts[expected], overall]) {
      count.total += 1;
      count.agreed += agreed;
    }
    alwaysAsk.total += 1;
    if (expected === "ask") alwaysAsk.agreed += 1;
    confusion[expected][answer.verdict ?? "none"] += 1;
  }
  return {
    byClass: {
      close: bounded(counts.close),
      link: bounded(counts.link),
      hand_on: bounded(counts.hand_on),
      ask: bounded(counts.ask),
    },
    overall: bounded(overall),
    alwaysAsk: bounded(alwaysAsk),
    confusion,
    excluded,
  };
}

/** A seeded draw, so a backtest's cases can be drawn again. */
function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4_294_967_296;
  };
}

/** The procedure's order of acts (graph-items.md, "Choose one act, in this order"). */
const ACT_ORDER: readonly Outcome[] = ["close", "link", "hand_on", "ask"];

/**
 * One event for each packet. A packet is built from a record's path and a cut alone, so the events
 * of one path and cut are one case whatever their outcome, `from` or evidence: scoring each would
 * judge one packet twice, or against two answers. The one kept is the act first in the procedure's
 * order, which the judge is told to choose first, then the earliest `from`; the rest are dropped
 * and counted.
 */
export function distinctPackets(events: readonly OutcomeEvent[]): {
  kept: OutcomeEvent[];
  dropped: number;
} {
  const kept = new Map<string, OutcomeEvent>();
  for (const event of events) {
    const key = `${event.path}\0${event.cut}`;
    const known = kept.get(key);
    const rank = ACT_ORDER.indexOf(event.outcome);
    if (
      known === undefined ||
      rank < ACT_ORDER.indexOf(known.outcome) ||
      (rank === ACT_ORDER.indexOf(known.outcome) && Date.parse(event.from) < Date.parse(known.from))
    ) {
      kept.set(key, event);
    }
  }
  return { kept: [...kept.values()], dropped: events.length - kept.size };
}

/**
 * At most `perClass` cases of each outcome and 2 of each record, in a seeded order, of the events
 * `distinctPackets` keeps: one case for each packet.
 */
export function drawCases(
  events: readonly OutcomeEvent[],
  perClass: number,
  seed: number
): OutcomeEvent[] {
  const random = seeded(seed);
  const key = (e: OutcomeEvent) => `${e.path}\0${e.cut}`;
  const order = distinctPackets(events).kept.sort((a, b) =>
    key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0
  );
  for (let i = order.length - 1; i > 0; i -= 1) {
    const j = Math.floor(random() * (i + 1));
    [order[i], order[j]] = [order[j] as OutcomeEvent, order[i] as OutcomeEvent];
  }
  const ofClass = { close: 0, link: 0, hand_on: 0, ask: 0 };
  const ofRecord = new Map<string, number>();
  const drawn: OutcomeEvent[] = [];
  for (const event of order) {
    const taken = ofRecord.get(event.path) ?? 0;
    if (ofClass[event.outcome] >= perClass || taken >= 2) continue;
    ofClass[event.outcome] += 1;
    ofRecord.set(event.path, taken + 1);
    drawn.push(event);
  }
  return drawn;
}
