export class Unknown extends Error {}

export function clock(value: string | undefined, what = "a timestamp"): bigint {
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(value ?? "");
  if (!match) throw new Unknown(`${what} has no UTC RFC 3339 time`);
  const seconds = Date.parse(`${match[1]}Z`);
  if (!Number.isFinite(seconds)) throw new Unknown(`${what} has no valid time`);
  return BigInt(seconds) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"));
}
