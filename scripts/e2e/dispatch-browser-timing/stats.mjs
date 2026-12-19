// The statistics analyze.mjs and placement-profile.mjs share.

/** The median of `values`, which must not be empty. */
export function median(values) {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

/** The median, the quartiles by the exclusive method (as Python's statistics.quantiles(n=4) gives
 *  them), the least and the greatest of `values`, which must hold at least four. */
export function spread(values) {
  const sorted = [...values].sort((a, b) => a - b);
  const m = sorted.length + 1;
  const [q1, , q3] = [1, 2, 3].map((i) => {
    const j = Math.floor((i * m) / 4);
    const delta = i * m - j * 4;
    return (sorted[j - 1] * (4 - delta) + sorted[j] * delta) / 4;
  });
  return { median: median(sorted), min: sorted[0], q1, q3, max: sorted.at(-1), n: sorted.length };
}
