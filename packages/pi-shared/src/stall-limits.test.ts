import { expect, test } from "bun:test";
import { stallLimits } from "./stall-limits";

function readLimits(env: Record<string, string> = {}) {
  const warnings: string[] = [];
  const limits = stallLimits(env, { warn: (message) => warnings.push(message) });
  return { limits, warnings };
}

test("unset phase reminder settings keep the default delays and architect count", () => {
  expect(readLimits()).toEqual({
    limits: { reminderMs: 300_000, resumeMs: 120_000, architectAfter: 3 },
    warnings: [],
  });
});

test("phase reminder delays accept zero and the architect count accepts two", () => {
  expect(
    readLimits({
      LEGION_STALL_REMINDER_MS: "0",
      LEGION_STALL_RESUME_MS: "0",
      LEGION_STALL_ARCHITECT_AFTER: "2",
    })
  ).toEqual({
    limits: { reminderMs: 0, resumeMs: 0, architectAfter: 2 },
    warnings: [],
  });
});

test("invalid phase reminder values keep their defaults and each name the setting", () => {
  const { limits, warnings } = readLimits({
    LEGION_STALL_REMINDER_MS: " ",
    LEGION_STALL_RESUME_MS: "-1",
    LEGION_STALL_ARCHITECT_AFTER: "1",
  });
  expect(limits).toEqual({ reminderMs: 300_000, resumeMs: 120_000, architectAfter: 3 });
  expect(warnings).toEqual([
    expect.stringContaining("LEGION_STALL_REMINDER_MS"),
    expect.stringContaining("LEGION_STALL_RESUME_MS"),
    expect.stringContaining("LEGION_STALL_ARCHITECT_AFTER"),
  ]);
});
