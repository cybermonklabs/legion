import { expect, test } from "bun:test";
import { PHASE_STALL_ENTRY, restorePhaseStallEntry } from "@legion/pi-shared/phase-stall";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
} from "@legion/pi-shared/test/session-reducers";
import { PHASE_STALL, WORKSPACE_NOTICES } from "./session-reducers";
import {
  branchHoldsWorkspaceRecreatedNotice,
  WORKSPACE_RECREATED_MESSAGE,
} from "./workspace-recreated";

const START = Date.parse("2026-12-01T00:00:00.000Z");

test("generated phase-stall and workspace-notice answers survive repeated cuts and abandoned branches", () => {
  for (let seed = 1; seed <= 32; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      600,
      START,
      3_600_000,
      (index, random) => {
        switch (random(6)) {
          case 0:
          case 1:
            return {
              type: "custom",
              customType: PHASE_STALL_ENTRY,
              data: {
                state: [
                  "active",
                  "waiting",
                  "open",
                  "closed",
                  "quiet",
                  "text-call",
                  "waiting-update",
                  "unknown",
                ][random(8)],
                count: [0, 3, -1, 1.5, "bad"][random(5)],
                reported: random(2) === 1,
                reportKey: random(2) === 0 ? `report-${index}` : 42,
                lastMessage: `${index}:${"x".repeat(random(800))}`,
              },
            };
          case 2:
            return {
              type: "custom",
              customType: PHASE_STALL_ENTRY,
              data: [null, "bad", { state: false }][random(3)],
            };
          case 3:
            return {
              type: "custom_message",
              customType: WORKSPACE_RECREATED_MESSAGE,
              details: { id: `notice-${random(16)}` },
              content: `notice ${index}`,
            };
          case 4:
            return {
              type: "custom_message",
              customType: "other",
              details: { id: `notice-${random(16)}` },
            };
          default:
            return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
        }
      }
    );
    expect(branch.length).toBeLessThan(entries.length);
    expect(resumedAcross(PHASE_STALL, entries, branch, undefined, cuts, now)).toEqual(
      restorePhaseStallEntry(branch)
    );
    expect(fullAnswer(PHASE_STALL, entries, branch, now, undefined)).toEqual(
      restorePhaseStallEntry(branch)
    );
    for (const id of ["absent", ...Array.from({ length: 16 }, (_, index) => `notice-${index}`)]) {
      expect(resumedAcross(WORKSPACE_NOTICES, entries, branch, id, cuts, now)).toBe(
        branchHoldsWorkspaceRecreatedNotice(branch, id)
      );
    }
  }
});

test("phase restore keeps legacy normalization, report fields and the full-reader message limit", () => {
  for (const state of ["active", "waiting", "open", "closed", "quiet", "text-call"]) {
    const entries = [
      {
        type: "custom",
        customType: PHASE_STALL_ENTRY,
        data: { state, count: 8, reported: true, reportKey: "kept", lastMessage: "a".repeat(800) },
        id: "valid",
        timestamp: new Date(START).toISOString(),
      },
      {
        type: "custom",
        customType: PHASE_STALL_ENTRY,
        data: { state: "future-state", count: 99 },
        id: "malformed",
        timestamp: new Date(START + 1).toISOString(),
      },
    ];
    const expected = restorePhaseStallEntry(entries);
    expect(
      resumedAcross(PHASE_STALL, entries, entries, undefined, ["malformed"], START + 2)
    ).toEqual(expected);
    expect(expected?.lastMessage).toHaveLength(500);
    expect(expected?.reportKey).toBe("kept");
    expect(expected?.reported).toBe(true);
    expect(expected?.count).toBe(state === "quiet" || state === "text-call" ? 0 : 8);
  }
});

test("a decoded stall state is read through the same normalization as a transcript record", () => {
  for (const record of [
    { state: "open", count: 3, reported: true, reportKey: "kept", lastMessage: "x".repeat(800) },
    { state: "quiet", count: 99, reported: false },
    { state: "waiting", count: "malformed", reported: "malformed" },
  ]) {
    const state: unknown = { record };
    expect(PHASE_STALL.validate(state)).toBe(true);
    if (!PHASE_STALL.validate(state))
      throw new Error("the existing parser rejected the stall state");
    expect(PHASE_STALL.read(state, START, undefined)).toEqual(
      restorePhaseStallEntry([{ type: "custom", customType: PHASE_STALL_ENTRY, data: record }])
    );
  }
});
