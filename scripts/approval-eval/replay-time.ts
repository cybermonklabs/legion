const DATED_INSTANT = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/;

export function replayNanoseconds(value: unknown): bigint | null {
  if (typeof value !== "string") return null;
  const match = DATED_INSTANT.exec(value);
  if (!match) return null;
  const milliseconds = Date.parse(`${match[1]}${match[3]}`);
  if (!Number.isFinite(milliseconds)) return null;
  return BigInt(milliseconds) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"));
}

export function compareReplayTimes(left: unknown, right: unknown): number {
  const a = replayNanoseconds(left);
  const b = replayNanoseconds(right);
  if (a === null || b === null) return Number.NaN;
  return a < b ? -1 : a > b ? 1 : 0;
}

export type ReplayEvidenceCut = (item: { arrived: string; evidence_at?: string }) => string;

export const legacyReplayEvidenceCut: ReplayEvidenceCut = ({ arrived }) =>
  new Date(Date.parse(arrived) - 1).toISOString();
