export interface BashPodCandidate {
  key: string;
  matched: boolean;
  pairingIncomplete?: true;
}

export interface BashPodGroup<Candidate extends BashPodCandidate = BashPodCandidate> {
  window: { started: bigint; ended: bigint };
  candidates: readonly Candidate[];
}

export interface TimedPodRow {
  time: bigint;
  key: string;
  matched: boolean;
  pairingIncomplete?: true;
}

export interface PodMatchingCap {
  expansionCap: number;
  rowCount: number;
  candidateCount: number;
}

const compareTime = (a: bigint, b: bigint) => (a < b ? -1 : a > b ? 1 : 0);

function scorePrefixes(
  candidates: readonly BashPodCandidate[],
  rows: readonly TimedPodRow[],
  callStart: number,
  callEnd: number,
  rowStart: number,
  rowEnd: number,
  scores: Uint32Array,
  reverse = false
): void {
  const width = rowEnd - rowStart;
  scores.fill(0, 0, width + 1);
  for (let i = 0; i < callEnd - callStart; i++) {
    const candidate = candidates[reverse ? callEnd - 1 - i : callStart + i];
    if (candidate === undefined) continue;
    let diagonal = 0;
    for (let j = 1; j <= width; j++) {
      const above = scores[j] ?? 0;
      const row = rows[reverse ? rowEnd - j : rowStart + j - 1];
      scores[j] = row?.key === candidate.key ? diagonal + 1 : Math.max(above, scores[j - 1] ?? 0);
      diagonal = above;
    }
  }
}

function matchOrdered(
  candidates: readonly BashPodCandidate[],
  rows: readonly TimedPodRow[],
  start: number,
  end: number
): void {
  let forward: Uint32Array | undefined;
  let backward: Uint32Array | undefined;
  const capacity = end - start + 1;

  function mark(callStart: number, callEnd: number, rowStart: number, rowEnd: number): void {
    if (rowStart === rowEnd) return;
    if (callEnd - callStart === 1 || rowEnd - rowStart === 1) {
      for (let i = callStart; i < callEnd; i++) {
        const candidate = candidates[i];
        if (candidate === undefined) continue;
        for (let j = rowStart; j < rowEnd; j++) {
          const row = rows[j];
          if (row?.key !== candidate.key) continue;
          candidate.matched = true;
          row.matched = true;
          return;
        }
      }
      return;
    }

    const mid = callStart + Math.floor((callEnd - callStart) / 2);
    forward ??= new Uint32Array(capacity);
    backward ??= new Uint32Array(capacity);
    scorePrefixes(candidates, rows, callStart, mid, rowStart, rowEnd, forward);
    scorePrefixes(candidates, rows, mid, callEnd, rowStart, rowEnd, backward, true);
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

  mark(0, candidates.length, start, end);
}

function matchSingletons(
  groups: readonly BashPodGroup[],
  rows: readonly TimedPodRow[],
  start: number,
  end: number
): void {
  for (let i = start; i < end; i++) {
    const row = rows[i];
    if (row === undefined) continue;
    let best: BashPodGroup | undefined;
    for (const group of groups) {
      if (group.window.started > row.time) break;
      if (
        group.window.ended >= row.time &&
        group.candidates[0]?.key === row.key &&
        !group.candidates[0].matched &&
        (best === undefined || group.window.ended < best.window.ended)
      )
        best = group;
    }
    const candidate = best?.candidates[0];
    if (candidate === undefined) continue;
    candidate.matched = true;
    row.matched = true;
  }
}

function rowBoundary(
  rows: readonly TimedPodRow[],
  start: number,
  end: number,
  time: bigint,
  afterEqual = false
): number {
  while (start < end) {
    const mid = start + Math.floor((end - start) / 2);
    const row = rows[mid];
    if (row !== undefined && (row.time < time || (afterEqual && row.time === time)))
      start = mid + 1;
    else end = mid;
  }
  return start;
}

function firstPositionAtOrAfter(positions: readonly number[], rowIndex: number): number {
  let lo = 0;
  let hi = positions.length;
  while (lo < hi) {
    const mid = lo + Math.floor((hi - lo) / 2);
    if ((positions[mid] ?? Infinity) < rowIndex) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

function indexOverlap(
  groups: readonly BashPodGroup[],
  rows: readonly TimedPodRow[],
  start: number,
  end: number
): { limit: number; rowsByKey: Map<string, number[]> } {
  const candidateCounts = new Map<string, number>();
  for (const { candidates } of groups)
    for (const { key } of candidates) candidateCounts.set(key, (candidateCounts.get(key) ?? 0) + 1);
  const rowsByKey = new Map<string, number[]>();
  for (let i = start; i < end; i++) {
    const row = rows[i];
    if (row === undefined || !candidateCounts.has(row.key)) continue;
    const sameKey = rowsByKey.get(row.key);
    if (sameKey === undefined) rowsByKey.set(row.key, [i]);
    else sameKey.push(i);
  }
  let keyLimit = 0;
  for (const [key, sameKey] of rowsByKey)
    keyLimit += Math.min(candidateCounts.get(key) ?? 0, sameKey.length);
  if (keyLimit === 0) return { limit: 0, rowsByKey };

  let groupLimit = 0;
  let scores: Uint32Array | undefined;
  for (const { candidates, window } of groups) {
    const key = candidates[0]?.key;
    if (key === undefined) continue;
    const oneKey = candidates.every((candidate) => candidate.key === key);
    const lo = rowBoundary(rows, start, end, window.started);
    const hi = rowBoundary(rows, lo, end, window.ended, true);
    if (lo === hi) continue;
    if (oneKey) {
      const sameKey = rowsByKey.get(key);
      if (sameKey === undefined) continue;
      groupLimit += Math.min(
        candidates.length,
        firstPositionAtOrAfter(sameKey, hi) - firstPositionAtOrAfter(sameKey, lo)
      );
    } else {
      scores ??= new Uint32Array(end - start + 1);
      scorePrefixes(candidates, rows, 0, candidates.length, lo, hi, scores);
      groupLimit += scores[hi - lo] ?? 0;
    }
    if (groupLimit >= keyLimit) return { limit: keyLimit, rowsByKey };
  }
  return { limit: groupLimit, rowsByKey };
}

function matchExactOverlap(
  groups: readonly BashPodGroup[],
  rows: readonly TimedPodRow[],
  start: number,
  end: number,
  limit: number,
  rowsByKey: ReadonlyMap<string, readonly number[]>
): void {
  let stateCount = 1;
  const indexed = groups.map(({ candidates, window }) => {
    const stride = stateCount;
    const radix = candidates.length + 1;
    stateCount *= radix;
    const firstRow = rowBoundary(rows, start, end, window.started);
    return {
      stride,
      radix,
      firstRow,
      endRow: rowBoundary(rows, firstRow, end, window.ended, true),
      choices: candidates.map((candidate) => {
        const positions = rowsByKey.get(candidate.key);
        return {
          candidate,
          positions,
          first: positions === undefined ? 0 : firstPositionAtOrAfter(positions, firstRow),
        };
      }),
    };
  });

  const cursors = new Uint8Array(indexed.length);
  const pairs: { candidate: BashPodCandidate; row: TimedPodRow }[] = [];
  let nextRow = start;
  while (pairs.length < limit) {
    let bestGroup = -1;
    let bestRow = end;
    for (let i = 0; i < indexed.length; i++) {
      const { firstRow, endRow, choices } = indexed[i];
      const positions = choices[cursors[i]]?.positions;
      if (positions === undefined) continue;
      const first = Math.max(nextRow, firstRow);
      if (first >= bestRow || first >= endRow) continue;
      const row = positions[firstPositionAtOrAfter(positions, first)];
      if (row === undefined || row >= bestRow || row >= endRow) continue;
      bestGroup = i;
      bestRow = row;
    }
    if (bestGroup === -1) break;
    pairs.push({
      candidate: indexed[bestGroup].choices[cursors[bestGroup]].candidate,
      row: rows[bestRow],
    });
    cursors[bestGroup]++;
    nextRow = bestRow + 1;
  }
  if (pairs.length === limit) {
    for (const { candidate, row } of pairs) {
      candidate.matched = true;
      row.matched = true;
    }
    return;
  }

  const equivalent = new Map<string, number>();
  const orderedDigits: { earlier: number; later: number; radix: number }[] = [];
  for (const { stride, radix, firstRow, endRow, choices } of indexed) {
    const signature = JSON.stringify([
      firstRow,
      endRow,
      choices.map(({ candidate }) => candidate.key),
    ]);
    const earlier = equivalent.get(signature);
    if (earlier !== undefined) orderedDigits.push({ earlier, later: stride, radix });
    equivalent.set(signature, stride);
  }

  const width = limit + 1;
  const RowDistances = end - start <= 0xff ? Uint8Array : Uint32Array;
  const earliest = new RowDistances(stateCount * width);
  const highest = new Uint8Array(stateCount);
  const terminal = stateCount - 1;
  let state = 1;
  for (; state <= terminal; state++) {
    let redundant = false;
    for (const { earlier, later, radix } of orderedDigits) {
      if (((state / earlier) | 0) % radix < ((state / later) | 0) % radix) {
        redundant = true;
        break;
      }
    }
    if (redundant) continue;
    const base = state * width;
    let maximum = 0;
    for (const { stride, radix, endRow, choices } of indexed) {
      const cursor = ((state / stride) | 0) % radix;
      if (cursor === 0) continue;
      const previous = state - stride;
      const previousBase = previous * width;
      const previousCount = highest[previous];

      maximum = Math.max(maximum, previousCount);
      for (let count = 1; count <= previousCount; count++) {
        const row = earliest[previousBase + count];
        if (row > earliest[base + count]) earliest[base + count] = row;
      }

      const { positions, first } = choices[cursor - 1];
      if (positions === undefined) continue;
      let position = first;
      let next = positions[position] ?? endRow;
      let count = 0;
      while (next < endRow) {
        count++;
        const row = end - next;
        if (row > earliest[base + count]) earliest[base + count] = row;
        if (count > previousCount) break;

        const after = end - earliest[previousBase + count] + 1;
        if (next < after) {
          next = positions[++position] ?? endRow;
          if (next < after && next < endRow) {
            position = firstPositionAtOrAfter(positions, after);
            next = positions[position] ?? endRow;
          }
        }
      }
      maximum = Math.max(maximum, count);
    }
    highest[state] = maximum;
    if (maximum === limit || state === terminal) break;
  }

  let count = highest[state];
  while (count > 0) {
    const row = earliest[state * width + count];
    const rowIndex = end - row;
    let predecessor = state;
    for (const { stride, radix, firstRow, endRow, choices } of indexed) {
      const cursor = Math.floor(state / stride) % radix;
      if (cursor === 0) continue;
      const previous = state - stride;
      const previousBase = previous * width;
      if (earliest[previousBase + count] === row) {
        predecessor = previous;
        break;
      }
      const before = earliest[previousBase + count - 1];
      if ((count > 1 && before === 0) || rowIndex >= endRow) continue;
      const { candidate, positions } = choices[cursor - 1];
      if (positions === undefined) continue;
      const after = count === 1 ? firstRow : Math.max(firstRow, end - before + 1);
      if (positions[firstPositionAtOrAfter(positions, after)] !== rowIndex) continue;
      candidate.matched = true;
      rows[rowIndex].matched = true;
      count--;
      predecessor = previous;
      break;
    }
    if (predecessor === state) throw new Error("Missing predecessor for exact pod matching");
    state = predecessor;
  }
}

interface PodMatch {
  candidate: BashPodCandidate;
  row: TimedPodRow;
  previous: PodMatch | undefined;
}

interface MatchProgress {
  rowIndex: number;
  cursors: readonly number[];
  count: number;
  remaining: number;
  path: PodMatch | undefined;
}

function matchCappedOverlap(
  groups: readonly BashPodGroup[],
  rows: readonly TimedPodRow[],
  start: number,
  end: number,
  limit: number
): PodMatchingCap | undefined {
  const candidateCount = groups.reduce((count, group) => count + group.candidates.length, 0);
  const rowCount = end - start;
  const expansionCap = rowCount * candidateCount;
  let expansionsLeft = expansionCap;
  const pending: MatchProgress[] = [
    {
      rowIndex: start,
      cursors: Array<number>(groups.length).fill(0),
      count: 0,
      remaining: candidateCount,
      path: undefined,
    },
  ];
  const seen = new Map<string, number>();
  let bestCount = 0;
  let bestPath: PodMatch | undefined;
  let cap: PodMatchingCap | undefined;
  for (let progress = pending.pop(); progress !== undefined; progress = pending.pop()) {
    const { rowIndex, cursors, count, remaining, path } = progress;
    if (count > bestCount) {
      bestCount = count;
      bestPath = path;
      if (count === limit) break;
    }
    if (count + Math.min(end - rowIndex, remaining) <= bestCount) continue;
    const row = rows[rowIndex];
    if (row === undefined) continue;
    const state = `${rowIndex}:${cursors.join(",")}`;
    if ((seen.get(state) ?? -1) >= count) continue;
    if (expansionsLeft === 0) {
      cap = { expansionCap, rowCount, candidateCount };
      break;
    }
    expansionsLeft--;
    seen.set(state, count);

    const nextRow = rowIndex + 1;
    if (count + Math.min(end - nextRow, remaining) > bestCount)
      pending.push({ ...progress, rowIndex: nextRow });
    for (let i = groups.length - 1; i >= 0; i--) {
      const group = groups[i];
      if (group === undefined || row.time < group.window.started || row.time > group.window.ended)
        continue;
      const cursor = cursors[i] ?? 0;
      for (let j = cursor; j < group.candidates.length; j++) {
        const candidate = group.candidates[j];
        if (candidate?.key !== row.key) continue;
        const next = cursors.slice();
        next[i] = j + 1;
        pending.push({
          rowIndex: nextRow,
          cursors: next,
          count: count + 1,
          remaining: remaining - (j + 1 - cursor),
          path: { candidate, row, previous: path },
        });
        break;
      }
    }
  }
  for (let match = bestPath; match !== undefined; match = match.previous) {
    match.candidate.matched = true;
    match.row.matched = true;
  }
  if (cap !== undefined) {
    for (const { candidates } of groups)
      for (const candidate of candidates)
        if (!candidate.matched) candidate.pairingIncomplete = true;
    for (let i = start; i < end; i++) {
      const row = rows[i];
      if (row !== undefined && !row.matched) row.pairingIncomplete = true;
    }
  }
  return cap;
}

export function matchPodRows(
  groups: BashPodGroup[],
  rows: TimedPodRow[]
): PodMatchingCap[] | undefined {
  if (groups.length === 0 || rows.length === 0) return;
  groups.sort(
    (a, b) =>
      compareTime(a.window.started, b.window.started) || compareTime(a.window.ended, b.window.ended)
  );
  rows.sort((a, b) => compareTime(a.time, b.time));

  let rowStart = 0;
  let caps: PodMatchingCap[] | undefined;
  for (let groupStart = 0; groupStart < groups.length && rowStart < rows.length; ) {
    const first = groups[groupStart];
    if (first === undefined) break;
    let end = first.window.ended;
    let groupEnd = groupStart + 1;
    for (; groupEnd < groups.length; groupEnd++) {
      const next = groups[groupEnd];
      if (next === undefined || next.window.started > end) break;
      if (next.window.ended > end) end = next.window.ended;
    }
    for (; rowStart < rows.length; rowStart++) {
      const row = rows[rowStart];
      if (row === undefined || row.time >= first.window.started) break;
    }
    let rowEnd = rowStart;
    for (; rowEnd < rows.length; rowEnd++) {
      const row = rows[rowEnd];
      if (row === undefined || row.time > end) break;
    }
    if (rowStart < rowEnd) {
      if (groupEnd === groupStart + 1) matchOrdered(first.candidates, rows, rowStart, rowEnd);
      else {
        const overlap = groups.slice(groupStart, groupEnd);
        if (overlap.every(({ candidates }) => candidates.length === 1))
          matchSingletons(overlap, rows, rowStart, rowEnd);
        else {
          overlap.sort((a, b) => compareTime(a.window.ended, b.window.ended));
          const { limit, rowsByKey } = indexOverlap(overlap, rows, rowStart, rowEnd);
          if (limit > 0) {
            if (overlap.length <= 8 && overlap.every(({ candidates }) => candidates.length <= 4)) {
              matchExactOverlap(overlap, rows, rowStart, rowEnd, limit, rowsByKey);
            } else {
              const cap = matchCappedOverlap(overlap, rows, rowStart, rowEnd, limit);
              if (cap !== undefined) {
                caps ??= [];
                caps.push(cap);
              }
            }
          }
        }
      }
    }
    groupStart = groupEnd;
    rowStart = rowEnd;
  }
  return caps;
}
