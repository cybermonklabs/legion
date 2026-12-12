import { describe, expect, test } from "bun:test";
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
import { heartbeatStopAfterMs, registrationWatchdogWindowMs } from "./registration-watchdog";

describe("registration watchdog timing settings", () => {
  test.each([
    undefined,
    "",
    " ",
    "invalid",
    "NaN",
    "Infinity",
    "-Infinity",
    "1e999",
    "0",
    "-0",
    "-1",
  ])("%p preserves the production window and disables the heartbeat stop", (raw) => {
    expect(registrationWatchdogWindowMs(raw)).toBe(SESSION_LIVE_WINDOW_MS);
    expect(heartbeatStopAfterMs(raw)).toBeUndefined();
  });

  test.each([
    ["0.1", 25],
    ["24", 25],
    ["25", 25],
    ["25.5", 25.5],
    ["60000", 60_000],
    [" 125 ", 125],
    ["2147483647", 2_147_483_647],
    ["2147483648", 2_147_483_647],
    ["1e308", 2_147_483_647],
  ] as const)("%s resolves both timing settings to %d ms", (raw, expected) => {
    expect(registrationWatchdogWindowMs(raw)).toBe(expected);
    expect(heartbeatStopAfterMs(raw)).toBe(expected);
  });
});
