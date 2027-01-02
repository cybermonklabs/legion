export interface TimeWindow {
  readonly from: string;
  readonly to: string;
}

export const HOUR_MS = 60 * 60 * 1000;
const DAY_MS = 24 * HOUR_MS;

export function partsOf(window: TimeWindow, hours = 6): TimeWindow[] {
  const parts: TimeWindow[] = [];
  const end = Date.parse(window.to);
  for (let from = Date.parse(window.from); from < end; from += hours * HOUR_MS) {
    const to = Math.min(from + hours * HOUR_MS, end);
    parts.push({ from: new Date(from).toISOString(), to: new Date(to).toISOString() });
  }
  return parts;
}

export function dayWindow(day: string): TimeWindow {
  const from = Date.parse(`${day}T00:00:00.000Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || Number.isNaN(from)) {
    throw new Error(`${day} is not a day in the form YYYY-MM-DD`);
  }
  return { from: new Date(from).toISOString(), to: new Date(from + DAY_MS).toISOString() };
}
