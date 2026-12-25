import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { LEGION_ROLES } from "@legion/contracts";
import type { ToolExecutionStartEvent } from "./pi-types";
import { createStallWatchdog } from "./stall-watchdog";
import { type StallLimits, stallLimits, stallSweepMs } from "./stall-watchdog-limits";

const ROLE_WORDS: readonly (string | undefined)[] = [...LEGION_ROLES, "controller", undefined];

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

test("an unset environment uses the daemon's watchdog defaults for each role", () => {
  const fixture = daemonFixture();
  expect(Object.keys(fixture.callBoundMsByRole).sort()).toEqual(
    [...LEGION_ROLES, "controller"].sort()
  );
  for (const role of ROLE_WORDS) {
    const warn = log();
    const limits = stallLimits({}, warn, role);
    expect(limits, `${role ?? "no role"} on an empty environment`).toEqual({
      callGraceMs: fixture.callGraceMs,
      callBoundMs: role === undefined ? fixture.callBoundMs : fixture.callBoundMsByRole[role],
      stepMs: fixture.stepMs,
    });
    expect(warn.warnings).toEqual([]);
  }
});

test("the call watch sweeps every 5 s on production's step gap, and a quarter of a shorter gap", () => {
  expect(stallSweepMs(stallLimits({}, log(), "implementer"))).toBe(5_000);
  expect(stallSweepMs({ stepMs: 4_000 })).toBe(1_000);
  expect(stallSweepMs({ stepMs: 10_000 })).toBe(2_500);
  expect(stallSweepMs({ stepMs: 0 })).toBe(1_000);
  expect(stallSweepMs({ stepMs: 60_000 })).toBe(5_000);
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

test("invalid numbers warn for each rejected setting and use the daemon defaults", () => {
  const fixture = daemonFixture();
  for (const bad of ["", " ", "nine", "1.5", "-1", "1e3ms"]) {
    const warn = log();
    const limits = stallLimits(
      {
        LEGION_STALL_CALL_GRACE_MS: bad,
        LEGION_STALL_CALL_BOUND_MS: bad,
        LEGION_STALL_STEP_MS: bad,
      },
      warn,
      "implementer"
    );
    expect([limits.callGraceMs, limits.callBoundMs, limits.stepMs], bad).toEqual([
      fixture.callGraceMs,
      fixture.callBoundMsByRole.implementer,
      fixture.stepMs,
    ]);
    expect(warn.warnings, bad).toHaveLength(3);
    const tester = stallLimits({ LEGION_STALL_CALL_BOUND_MS: bad }, log(), "tester");
    expect(tester.callBoundMs, bad).toBe(fixture.callBoundMsByRole.tester);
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

function daemonFixture(): {
  readonly callGraceMs: number;
  readonly callBoundMs: number;
  readonly stepMs: number;
  readonly declaredDeadlineMostMs: number;
  readonly callBoundMsByRole: Record<string, number>;
} {
  return JSON.parse(
    readFileSync(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/stall-defaults.json"),
      "utf8"
    )
  );
}

test("the watchdog acts just after the daemon's cap on declared tool deadlines and grace", async () => {
  const fixture = daemonFixture();
  const call = watchCall(stallLimits({}, log(), "tester"), {
    toolCallId: "long-bash",
    toolName: "bash",
    args: { timeout: 7_200 },
  });
  const allowedMs = fixture.declaredDeadlineMostMs + fixture.callGraceMs;

  await call.sweepAt(allowedMs);
  expect(call.ended).toEqual([]);
  await call.sweepAt(allowedMs + 1);
  expect(call.ended).toEqual(["long-bash"]);
});
