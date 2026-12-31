import { asObject } from "./json.ts";

const reasons = ["scope", "lesson", "close_call", "owner_call"] as const;

export interface DailyReviewEvidence {
  reason: (typeof reasons)[number];
  situation: string;
  asker: string;
  uncertainty: string;
  impact: number;
  confidence: number;
  owner_words: Array<{ quote: string; link: string }>;
  matching_owner_answer_id?: string;
}

export const DAILY_REVIEW_PROMPT = `For an act worth the owner's daily review, also return review with reason (scope when their words may have been applied beyond their scope, lesson when the verdict applies a correction the owner gave, close_call when a low-confidence call has a large effect, owner_call when the facts suggest a call they made was wrong), situation, asker, uncertainty, impact (1 through 5, expected effect of their feedback), confidence (0 through 1), and owner_words (array of exact quote and source link objects). For lesson, quote and link the correction in owner_words and use uncertainty to identify where you may have misunderstood it or applied it too broadly in this verdict. Give only recorded quotes and a real asker. Omit review when none of the four reasons applies. If an earlier answer by the owner on this kind matches the act and the records give its entry ID, include matching_owner_answer_id.`;

export function parseDailyReviewEvidence(value: unknown): DailyReviewEvidence | undefined {
  const row = asObject(value);
  const reason = reasons.find((candidate) => candidate === row?.reason);
  if (
    !row ||
    !reason ||
    typeof row.situation !== "string" ||
    !row.situation.trim() ||
    typeof row.asker !== "string" ||
    !row.asker.trim() ||
    typeof row.uncertainty !== "string" ||
    !row.uncertainty.trim() ||
    typeof row.impact !== "number" ||
    !Number.isFinite(row.impact) ||
    row.impact < 1 ||
    row.impact > 5 ||
    typeof row.confidence !== "number" ||
    !Number.isFinite(row.confidence) ||
    row.confidence < 0 ||
    row.confidence > 1 ||
    !Array.isArray(row.owner_words)
  )
    return;
  const ownerWords: DailyReviewEvidence["owner_words"] = [];
  for (const value of row.owner_words) {
    const word = asObject(value);
    if (
      !word ||
      typeof word.quote !== "string" ||
      !word.quote.trim() ||
      typeof word.link !== "string" ||
      !/^(?:dispatch:\/\/|https:\/\/)[^\s()<>]+$/.test(word.link)
    )
      return;
    ownerWords.push({ quote: word.quote, link: word.link });
  }
  return {
    reason,
    situation: row.situation,
    asker: row.asker,
    uncertainty: row.uncertainty,
    impact: row.impact,
    confidence: row.confidence,
    owner_words: ownerWords,
    ...(typeof row.matching_owner_answer_id === "string" && {
      matching_owner_answer_id: row.matching_owner_answer_id,
    }),
  };
}
