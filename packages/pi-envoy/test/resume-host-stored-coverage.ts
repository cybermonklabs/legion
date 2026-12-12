import type { ResumeHostEvent } from "./resume-host-contract";

/** The stored bytes of `file` that the reads among `events` returned, as byte ranges.
 * Only a read that reports both its offset and its returned byte count contributes: the
 * frozen trace leaves a suffix offset absent where the API returns none (`readTextSlices`), and
 * nothing here infers one, so such a read can never close a gap. Repeated or overlapping reads
 * count in the raw trace but cannot hide an unread gap. */
export function storedCoverage(
  events: readonly ResumeHostEvent[],
  file: string,
  storedBytes: number
) {
  const ranges: { start: number; end: number }[] = [];
  let unplaced = 0;
  for (const event of events) {
    if (event.event !== "read.end" || event.file !== file) continue;
    if (
      !Number.isSafeInteger(event.offset) ||
      event.offset! < 0 ||
      !Number.isSafeInteger(event.bytes) ||
      event.bytes! < 0
    ) {
      unplaced++;
      continue;
    }
    const start = Math.min(storedBytes, event.offset!);
    ranges.push({ start, end: Math.min(storedBytes, start + event.bytes!) });
  }
  ranges.sort((left, right) => left.start - right.start);
  let covered = 0;
  let gap: { start: number; end: number } | undefined;
  for (const range of ranges) {
    if (range.start > covered) {
      gap ??= { start: covered, end: range.start };
      break;
    }
    covered = Math.max(covered, range.end);
  }
  return { ranges, covered: gap ? gap.start : covered, gap, unplaced, storedBytes };
}
