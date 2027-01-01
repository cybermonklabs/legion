const RFC3339 = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(?:Z|([+-])(\d\d):(\d\d))$/;
const MICROS_PER_SECOND = 1_000_000n;

export function timestampMicros(value: string | null | undefined): bigint | undefined {
  const [, second, fraction = "", sign, hours = "0", minutes = "0"] =
    RFC3339.exec(value ?? "") ?? [];
  if (!second || Number(hours) > 23 || Number(minutes) > 59) return undefined;

  const utc = new Date(`${second}Z`);
  if (!Number.isFinite(utc.valueOf()) || utc.toISOString().slice(0, 19) !== second)
    return undefined;
  const offsetMinutes = (sign === "-" ? -1 : 1) * (Number(hours) * 60 + Number(minutes));
  const micros = BigInt(fraction.padEnd(6, "0").slice(0, 6));
  return BigInt(utc.valueOf() - offsetMinutes * 60_000) * 1_000n + micros;
}

export function formatTimestampMicros(micros: bigint): string {
  const remainder = micros % MICROS_PER_SECOND;
  const fraction = remainder < 0n ? remainder + MICROS_PER_SECOND : remainder;
  const date = new Date(Number((micros - fraction) / 1_000n));
  return `${date.toISOString().slice(0, -5)}.${String(fraction).padStart(6, "0")}Z`;
}
