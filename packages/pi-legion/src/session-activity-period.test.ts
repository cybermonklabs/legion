import { expect, test } from "bun:test";
import { sessionActivityPeriodMs } from "./session-activity-period";

/** The log the reader warns to, with the warnings it was given. */
function periodLog(): { readonly warn: (message: string) => void; readonly warnings: string[] } {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

test.each([
  [undefined, 5_000],
  ["", 5_000],
  ["250", 250],
  ["1", 1],
  ["5000", 5_000],
] as const)("a configured activity period of %j gives %i ms without warning", (value, expected) => {
  const log = periodLog();
  expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: value }, log)).toBe(expected);
  expect(log.warnings).toEqual([]);
}, 300_000);

test.each([" ", "soon", "1.5", "-1", "0", "+5", "1e3", "0x10", "5001", "60000"])(
  "an invalid activity period of %j keeps the default and warns",
  (value) => {
    const log = periodLog();
    expect(sessionActivityPeriodMs({ LEGION_SESSION_ACTIVITY_PERIOD_MS: value }, log)).toBe(5_000);
    expect(log.warnings).toHaveLength(1);
    expect(log.warnings[0]).toContain(`LEGION_SESSION_ACTIVITY_PERIOD_MS=${value}`);
  }, 300_000
);
