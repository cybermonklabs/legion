/**
 * Which readings with no carry for a reconnect's answer the page reports (`AnswerFallback`): the
 * case of each record of copies the answer series keeps (`CopiesRecord`), once for each record.
 * The frames a join window applies read alone share its record, so the window reports once,
 * whether for a frame it read alone or for a later reading that the earlier-copy rule leaves.
 */

import type { AnswerFallback, CopiesRecord, EarlierCopies } from "./answer-series";
import type { ItemId } from "./item-ranges";

// By record, not by editor: a record belongs to its connection's series, so the page reports it
// once whichever editor that reads the series finds it.
const reported = new WeakSet<CopiesRecord>();

/**
 * The case to report for a frame read alone whose window's record is `alone`, where
 * `deletesPlanned` answers that the frame deleted an element the carry would have planned for had
 * it read the frame unsuppressed; undefined where the window has reported already, which asks
 * `deletesPlanned` nothing, or where the frame deleted no such element.
 */
export function readAloneFallback(
  alone: CopiesRecord,
  deletesPlanned: () => boolean
): AnswerFallback | undefined {
  const { fallback } = alone;
  if (fallback === undefined || reported.has(alone) || !deletesPlanned()) return undefined;
  reported.add(alone);
  return fallback;
}

/**
 * The case of each record of `earlier` that has one and has not reported, for which `leaves`
 * answers that the earlier-copy rule left an element the carry would have planned for with no
 * carry, its copy being one that record's frames added (`EarlierCopies.copied`). Each counts as
 * reported once this answers.
 */
export function earlierCopiesFallbacks(
  earlier: readonly EarlierCopies[],
  leaves: (copied: (id: ItemId) => boolean) => boolean
): readonly AnswerFallback[] {
  const fallbacks: AnswerFallback[] = [];
  for (const { copied, record } of earlier) {
    const { fallback } = record;
    if (fallback === undefined || reported.has(record) || !leaves(copied)) continue;
    reported.add(record);
    fallbacks.push(fallback);
  }
  return fallbacks;
}
