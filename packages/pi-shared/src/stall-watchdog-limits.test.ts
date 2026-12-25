import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { LEGION_ROLES } from "@legion/contracts";
import type { ToolExecutionStartEvent } from "./pi-types";
import { createStallWatchdog } from "./stall-watchdog";
import { type StallLimits, stallLimits, stallSweepMs } from "./stall-watchdog-limits";

const ROLE_WORDS: readonly (string | undefined)[] = [...LEGION_ROLES, "controller", undefined];
const minute = 60 * 1_000;
const publishedWatchdogContract = "docs/site/src/content/docs/legion/running-legion.md";

function publishedWatchdogDefaults(): {
  readonly callGraceMs: number;
  readonly callBoundMs: number;
  readonly stepMs: number;
  readonly declaredDeadlineMostMs: number;
  readonly callBoundMsByRole: Record<string, number>;
} {
  return JSON.parse(
    readFileSync(
      new URL("../../contracts/fixtures/daemon-api/stall-defaults.json", import.meta.url),
      "utf8"
    )
  );
}

function log(): { readonly warn: (message: string) => void; readonly warnings: string[] } {
  const warnings: string[] = [];
  return { warn: (message) => warnings.push(message), warnings };
}

function watchCall(limits: StallLimits, call: ToolExecutionStartEvent) {
  let now = 0;
  const ended: string[] = [];
  const watchdog = createStallWatchdog({
    now: () => now,
    limits,
    isIdle: () => false,
    processes: {
      tree: () => ({ read: true, processes: [] }),
      endCall: ({ toolCallId }) => {
        ended.push(toolCallId);
        return 1;
      },
    },
    teller: {
      tellOverdue: () => ({ evidenceWritten: false, ownerTold: false }),
      recordStep: () => {},
      tellStopped: () => {},
    },
    aborter: { abortTurn: () => {}, sendMessage: () => {} },
    exits: undefined,
    log: { debug: () => {}, warn: () => {} },
  });
  watchdog.executionStarted(call);
  return {
    ended,
    sweepAt: async (elapsedMs: number) => {
      now = elapsedMs;
      await watchdog.sweep();
    },
  };
}

test("an unset environment uses the published watchdog defaults for each role", () => {
  const defaults = publishedWatchdogDefaults();
  expect(Object.keys(defaults.callBoundMsByRole).sort(), publishedWatchdogContract).toEqual(
    [...LEGION_ROLES, "controller"].sort()
  );
  for (const role of ROLE_WORDS) {
    const warn = log();
    const limits = stallLimits({}, warn, role);
    expect(limits, `${role ?? "no role"} defaults in ${publishedWatchdogContract}`).toEqual({
      callGraceMs: defaults.callGraceMs,
      callBoundMs: role === undefined ? defaults.callBoundMs : defaults.callBoundMsByRole[role],
      stepMs: defaults.stepMs,
    });
    expect(warn.warnings).toEqual([]);
  }
});

test("the call watch sweeps at a quarter of the step gap between its floor and ceiling", () => {
  const interiorGap = 10_000;
  const interiorSweep = stallSweepMs({ stepMs: interiorGap });
  expect(interiorSweep).toBe(interiorGap / 4);

  const floor = stallSweepMs({ stepMs: 0 });
  expect(floor).toBeGreaterThan(0);
  expect(floor).toBeLessThan(interiorSweep);
  expect(stallSweepMs({ stepMs: 1 })).toBe(floor);

  const ceiling = stallSweepMs({ stepMs: minute });
  expect(ceiling).toBeGreaterThan(interiorSweep);
  expect(ceiling).toBeLessThan(minute / 4);
  expect(stallSweepMs({ stepMs: 2 * minute })).toBe(ceiling);
});

test("the environment's value overrides every number, and the bound for every role alike", () => {
  const env = {
    LEGION_STALL_CALL_GRACE_MS: "11000",
    LEGION_STALL_CALL_BOUND_MS: "22000",
    LEGION_STALL_STEP_MS: "33000",
  };
  for (const role of ROLE_WORDS) {
    const warn = log();
    const limits = stallLimits(env, warn, role);
    expect(
      [limits.callGraceMs, limits.callBoundMs, limits.stepMs],
      `${role ?? "no role"} on the deployment's values`
    ).toEqual([11_000, 22_000, 33_000]);
    expect(warn.warnings).toEqual([]);
  }
});

test("invalid numbers warn and use the same per-role limits as an unset environment", () => {
  for (const role of ["implementer", "tester"]) {
    const defaults = stallLimits({}, log(), role);
    for (const bad of ["", " ", "nine", "1.5", "-1", "1e3ms"]) {
      const warn = log();
      const limits = stallLimits(
        {
          LEGION_STALL_CALL_GRACE_MS: bad,
          LEGION_STALL_CALL_BOUND_MS: bad,
          LEGION_STALL_STEP_MS: bad,
        },
        warn,
        role
      );
      expect(limits, bad).toEqual(defaults);
      expect(warn.warnings, bad).toHaveLength(3);
    }
  }
});

test("a bound of 0 switches the watch off for that worker", async () => {
  const call = { toolCallId: "unbounded-read", toolName: "read", args: {} };
  for (const role of ROLE_WORDS) {
    const warn = log();
    const limits = stallLimits({ LEGION_STALL_CALL_BOUND_MS: "0" }, warn, role);
    expect(limits.callBoundMs, `${role ?? "no role"}`).toBe(0);
    expect(warn.warnings).toEqual([]);
  }

  const disabled = watchCall(
    stallLimits({ LEGION_STALL_CALL_BOUND_MS: "0" }, log(), "tester"),
    call
  );
  const enabled = watchCall(
    stallLimits({ LEGION_STALL_CALL_BOUND_MS: "2000" }, log(), "tester"),
    call
  );
  await disabled.sweepAt(2_001);
  await enabled.sweepAt(2_001);
  expect(disabled.ended).toEqual([]);
  expect(enabled.ended).toEqual(["unbounded-read"]);
});

test("the watchdog acts one millisecond after the published deadline cap plus grace", async () => {
  const capMs = publishedWatchdogDefaults().declaredDeadlineMostMs;
  const graceMs = 2_750;
  const configured = stallLimits(
    {
      LEGION_STALL_CALL_BOUND_MS: String(2 * capMs),
      LEGION_STALL_CALL_GRACE_MS: String(graceMs),
    },
    log(),
    "tester"
  );
  const call = watchCall(configured, {
    toolCallId: "long-bash",
    toolName: "bash",
    args: { timeout: Math.ceil((2 * capMs) / 1_000) },
  });
  const allowedMs = capMs + graceMs;

  await call.sweepAt(allowedMs);
  expect(call.ended, `still open at ${allowedMs} ms under ${publishedWatchdogContract}`).toEqual(
    []
  );
  await call.sweepAt(allowedMs + 1);
  expect(call.ended, `ended at ${allowedMs + 1} ms under ${publishedWatchdogContract}`).toEqual([
    "long-bash",
  ]);
});
