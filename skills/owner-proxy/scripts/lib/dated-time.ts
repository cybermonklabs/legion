const DATED_INSTANT = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/;

export function datedNanoseconds(value: unknown): bigint | null {
  if (typeof value !== "string") return null;
  const match = DATED_INSTANT.exec(value);
  if (!match) return null;
  const milliseconds = Date.parse(`${match[1]}${match[3]}`);
  if (!Number.isFinite(milliseconds)) return null;
  return BigInt(milliseconds) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"));
}

export function compareDatedTimes(left: unknown, right: unknown): number {
  const a = datedNanoseconds(left);
  const b = datedNanoseconds(right);
  if (a === null || b === null) return Number.NaN;
  return a < b ? -1 : a > b ? 1 : 0;
}
