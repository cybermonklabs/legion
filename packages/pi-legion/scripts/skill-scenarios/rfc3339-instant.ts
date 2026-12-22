const RFC3339 =
  /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/;

/**
 * An RFC 3339 time as nanoseconds since the epoch, or undefined when `text` is not one. Dispatch
 * stores microseconds, which a JavaScript Date cuts to milliseconds, so the bounds of a window
 * are compared at full precision.
 */
export function parseInstant(text: string): bigint | undefined {
  const match = RFC3339.exec(text);
  if (match === null) return undefined;
  const [, year, month, day, hour, minute, second, fraction, zulu, sign, offsetH, offsetM] = match;
  const parts = [year, month, day, hour, minute, second].map(Number) as [
    number,
    number,
    number,
    number,
    number,
    number,
  ];
  const [y, mo, d, h, mi, s] = parts;
  if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 60) return undefined;
  let seconds = BigInt(Date.UTC(y, mo - 1, d, h, mi, s) / 1000);
  if (zulu === undefined) {
    const offset = (Number(offsetH) * 60 + Number(offsetM)) * 60;
    seconds -= BigInt(sign === "-" ? -offset : offset);
  }
  const nanos = BigInt((fraction ?? "").padEnd(9, "0"));
  return seconds * 1_000_000_000n + nanos;
}
