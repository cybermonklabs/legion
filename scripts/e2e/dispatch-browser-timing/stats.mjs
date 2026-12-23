export function median(values) {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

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
