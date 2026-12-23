// The time reader both acceptance judges order their records by (prod-run-judge.ts and
// several-merges-judge.ts): Dispatch writes UTC RFC 3339 times with up to nine fractional digits,
// and GitHub whole seconds, so a step that ended later in the same millisecond as an issue's close
// still reads as later.

// Unknown is a judge's answer where a record it needs is missing or unreadable, which is no verdict
// on the run.
export class Unknown extends Error {}

// clock reads VALUE to the nanosecond since the epoch, and throws Unknown naming WHAT when VALUE is
// no UTC RFC 3339 time.
export function clock(value: string | undefined, what = "a timestamp"): bigint {
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(value ?? "");
  if (!match) throw new Unknown(`${what} has no UTC RFC 3339 time`);
  const seconds = Date.parse(`${match[1]}Z`);
  if (!Number.isFinite(seconds)) throw new Unknown(`${what} has no valid time`);
  return BigInt(seconds) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"));
}
