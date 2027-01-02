import { expect, test } from "bun:test";
import { integerSetting } from "./stall-limits";

function read(value: string | undefined) {
  const warnings: string[] = [];
  const setting = integerSetting(
    value === undefined ? {} : { LEGION_STALL_CALL_BOUND_MS: value },
    { warn: (message) => warnings.push(message) },
    "LEGION_STALL_CALL_BOUND_MS",
    3_600_000,
    0
  );
  return { setting, warnings };
}

test("an unset setting keeps its default, and a whole number at or above the least is taken", () => {
  expect(read(undefined)).toEqual({ setting: 3_600_000, warnings: [] });
  expect(read("0")).toEqual({ setting: 0, warnings: [] });
  expect(read("120000")).toEqual({ setting: 120_000, warnings: [] });
});

test("an invalid value keeps the default and names the setting", () => {
  for (const value of [" ", "-1", "1.5"]) {
    expect(read(value)).toEqual({
      setting: 3_600_000,
      warnings: [expect.stringContaining("LEGION_STALL_CALL_BOUND_MS")],
    });
  }
});
