const RFC3339 = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(?:Z|([+-])(\d\d):(\d\d))$/;
const MICROS_PER_SECOND = 1_000_000n;

function timestampMicros(value: string | null | undefined): bigint | undefined {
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

export function requestMicros(value: unknown): bigint | undefined {
  return typeof value === "string" ? timestampMicros(value) : undefined;
}

export function latestQuestionRequest(created: string, edited: unknown, askedOf: unknown): string {
  let arrived = created;
  let latest = requestMicros(arrived);
  if (latest === undefined) throw new Error("The arrival time is unreadable");
  for (const candidate of [edited, askedOf]) {
    if (candidate == null) continue;
    const at = requestMicros(candidate);
    if (typeof candidate !== "string" || at === undefined)
      throw new Error("The arrival time is unreadable");
    if (at > latest) {
      arrived = candidate;
      latest = at;
    }
  }
  return arrived;
}

export function sameRequestArrival(expected: unknown, actual: unknown): boolean {
  const arrival = requestMicros(expected);
  return arrival !== undefined && arrival === requestMicros(actual);
}

interface RequestPosition {
  arrived?: unknown;
  revision_arrived?: unknown;
  request_seq?: unknown;
}

export function compareDispatchRequests(
  candidate: RequestPosition,
  previous: RequestPosition
): number {
  const next = requestMicros(candidate.revision_arrived);
  const prior = requestMicros(previous.revision_arrived ?? previous.arrived);
  if (next === undefined || prior === undefined) return 0;
  if (typeof candidate.request_seq === "number" && typeof previous.request_seq === "number")
    return Math.sign(candidate.request_seq - previous.request_seq);
  return next > prior ? 1 : next < prior ? -1 : 0;
}
