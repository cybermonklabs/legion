export interface TimeWindow {
  readonly from: string;
  readonly to: string;
}

const DAY_MS = 24 * 60 * 60 * 1000;

export function dayWindow(day: string): TimeWindow {
  const from = Date.parse(`${day}T00:00:00.000Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || Number.isNaN(from)) {
    throw new Error(`${day} is not a day in the form YYYY-MM-DD`);
  }
  return { from: new Date(from).toISOString(), to: new Date(from + DAY_MS).toISOString() };
}

export function lastWorkingDayBefore(instant: string): TimeWindow {
  const day = new Date(instant);
  do day.setUTCDate(day.getUTCDate() - 1);
  while (day.getUTCDay() === 0 || day.getUTCDay() === 6);
  return dayWindow(day.toISOString().slice(0, 10));
}
