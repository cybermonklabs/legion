export interface BashPodCandidate {
  window: { started: bigint; ended: bigint };
  key: string;
  matched: boolean;
}

export interface TimedPodRow {
  time: bigint;
  key: string;
  matched: boolean;
}

const compareTime = (a: bigint, b: bigint) => (a < b ? -1 : a > b ? 1 : 0);

function fits(candidate: BashPodCandidate, row: TimedPodRow | undefined): boolean {
  return (
    row !== undefined &&
    row.key === candidate.key &&
    candidate.window.started <= row.time &&
    row.time <= candidate.window.ended
  );
}

/** Mark a maximum matching without reordering the evidence emitted by the caller. */
export function matchPodRows(candidates: BashPodCandidate[], rows: TimedPodRow[]): void {
  if (candidates.length === 0 || rows.length === 0) return;
  // Stable ties keep lexical order within a Bash tool call and log order for equal row times.
  candidates.sort(
    (a, b) =>
      compareTime(a.window.started, b.window.started) || compareTime(a.window.ended, b.window.ended)
  );
  rows.sort((a, b) => compareTime(a.time, b.time));

  // Hirschberg's algorithm: score prefixes and suffixes to find where an optimal
  // matching crosses the middle candidate. Reuse two arrays, not a matrix of pairs.
  // Each subdivision splits both sequences, so time is O(candidates × rows).
  const forward = new Uint32Array(rows.length + 1);
  const backward = new Uint32Array(rows.length + 1);
  function scorePrefixes(
    callStart: number,
    callEnd: number,
    rowStart: number,
    rowEnd: number,
    reverse: boolean
  ): void {
    const scores = reverse ? backward : forward;
    const width = rowEnd - rowStart;
    scores.fill(0, 0, width + 1);
    for (let i = 0; i < callEnd - callStart; i++) {
      const candidate = candidates[reverse ? callEnd - 1 - i : callStart + i];
      if (candidate === undefined) continue;
      let diagonal = 0;
      for (let j = 1; j <= width; j++) {
        const above = scores[j] ?? 0;
        const row = rows[reverse ? rowEnd - j : rowStart + j - 1];
        scores[j] = fits(candidate, row) ? diagonal + 1 : Math.max(above, scores[j - 1] ?? 0);
        diagonal = above;
      }
    }
  }

  function mark(callStart: number, callEnd: number, rowStart: number, rowEnd: number): void {
    if (rowStart === rowEnd) return;
    if (callEnd - callStart === 1 || rowEnd - rowStart === 1) {
      for (let i = callStart; i < callEnd; i++) {
        const candidate = candidates[i];
        if (candidate === undefined) continue;
        for (let j = rowStart; j < rowEnd; j++) {
          const row = rows[j];
          if (row === undefined || !fits(candidate, row)) continue;
          candidate.matched = true;
          row.matched = true;
          return;
        }
      }
      return;
    }

    const mid = callStart + Math.floor((callEnd - callStart) / 2);
    scorePrefixes(callStart, mid, rowStart, rowEnd, false);
    scorePrefixes(mid, callEnd, rowStart, rowEnd, true);
    const width = rowEnd - rowStart;
    let best = 0;
    let split = 0;
    for (let j = 0; j <= width; j++) {
      const score = (forward[j] ?? 0) + (backward[width - j] ?? 0);
      if (score > best) {
        best = score;
        split = j;
      }
    }
    if (best === 0) return;
    const rowMid = rowStart + split;
    mark(callStart, mid, rowStart, rowMid);
    mark(mid, callEnd, rowMid, rowEnd);
  }

  mark(0, candidates.length, 0, rows.length);
}
