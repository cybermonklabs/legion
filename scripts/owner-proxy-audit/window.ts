// The audit's window of time, and the UTC days it spans.
import { DAY_MS } from "../owner-proxy/graph/day.ts";

export function inside(at: string, from: Date, to: Date): boolean {
  const ms = Date.parse(at);
  return ms >= from.getTime() && ms <= to.getTime();
}

/** Each UTC day from the one `from` falls in to the one `to` falls in. */
export function daysOf(from: Date, to: Date): string[] {
  const days: string[] = [];
  for (let ms = Date.parse(from.toISOString().slice(0, 10)); ms <= to.getTime(); ms += DAY_MS) {
    days.push(new Date(ms).toISOString().slice(0, 10));
  }
  return days;
}
