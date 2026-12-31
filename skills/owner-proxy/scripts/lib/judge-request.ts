export function requestMicros(value: unknown): bigint | undefined {
  if (typeof value !== "string") return;
  const parts = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/.exec(value);
  if (!parts) return;
  const [, second, fraction = "", zone] = parts;
  const local = new Date(`${second}Z`);
  if (!Number.isFinite(local.valueOf()) || local.toISOString().slice(0, 19) !== second) return;
  const millis = Date.parse(`${second}${zone}`);
  if (!Number.isFinite(millis)) return;
  return BigInt(millis) * 1_000n + BigInt(fraction.padEnd(6, "0").slice(0, 6));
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
