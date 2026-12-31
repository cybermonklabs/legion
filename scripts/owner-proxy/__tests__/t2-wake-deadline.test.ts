import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { SourceResult } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { captureCommand } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import * as deadline from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const at = "2026-12-30T09:00:00.000Z";
const next = "2026-12-30T09:05:00.000Z";
const arrived = "2026-12-30T08:58:00.000Z";
const deadlineMs = 240_000;
const items = ["first", "second", "third", "fourth", "fifth"].map((name) => ({
  item: `dispatch://PROBE-1/ask/${name}`,
  project: "PROBE",
  revision: 1,
  arrived,
}));
const empty: SourceResult = { ok: true, count: 0, items: [], emptyConfirmed: true };

function fixture() {
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at, event_cursor: 10 },
    { type: "cursor", kind: "proxy", id: "cursor", at, cursor: 10 },
    { type: "wake", kind: "proxy", id: "prior-wake", at, full: true },
  ];
  const operations: { type: string; elapsed: number }[] = [];
  let visible = items;
  let elapsed = 0;
  const execute = (
    fixtureOptions: {
      now?: string;
      editMs?: number;
      abortEdit?: number;
      beforeWork?: WakeRuntime["beforeWork"];
    } = {}
  ) => {
    const now = fixtureOptions.now ?? at;
    let edits = 0;
    elapsed = 0;
    const runtime: WakeRuntime & { monotonicNow(): number; deadlineMs: number } = {
      now: new Date(now),
      records: [...records],
      monotonicNow: () => elapsed,
      deadlineMs,
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => {
            operations.push({ type: "waiting", elapsed });
            return visible.length === 0
              ? empty
              : { ok: true, count: visible.length, items: visible };
          },
          full: async () => empty,
          fromEvent: async () => null,
        },
      ],
      append: async (fields) => {
        operations.push({ type: fields.type, elapsed });
        elapsed += fixtureOptions.editMs ?? 25_000;
        if (++edits === fixtureOptions.abortEdit) {
          throw new Error("fixture interrupted the document edit");
        }
        const entry = { ...fields, id: `record-${records.length}`, at: now };
        records.push(entry);
        return entry;
      },
      alwaysAsk: [],
      report: async (failure) => {
        operations.push({ type: `send:${failure.type}`, elapsed });
        return { ownerDelivered: true, pending: [], errors: [] };
      },
      beforeWork: fixtureOptions.beforeWork,
    };
    return runWake(runtime);
  };
  return {
    records,
    operations,
    execute,
    withdraw: () => {
      visible = [];
    },
    expire: () => {
      elapsed = deadlineMs;
    },
  };
}

test("five waiting rows with serial 25-second edits stop scheduling at one wake deadline", async () => {
  const wake = fixture();
  const result = await wake.execute();
  expect(wake.operations.some(({ type }) => type === "found")).toBe(true);
  expect(wake.operations.filter(({ elapsed }) => elapsed >= deadlineMs)).toEqual([]);
  expect(result).toMatchObject({ deadline_exceeded: true, work: [] });
});

test("a fresh wake resumes saved observations after the source no longer lists them", async () => {
  const wake = fixture();
  await expect(wake.execute({ abortEdit: 4 })).rejects.toThrow(
    "fixture interrupted the document edit"
  );
  expect(wake.records.filter(({ type }) => type === "found").length).toBeLessThan(5);
  wake.withdraw();
  const result = await wake.execute({ now: next, editMs: 0 });
  const expected = items.map(({ item }) => item).sort();
  const found = wake.records.filter(({ type }) => type === "found");
  expect(found.map(({ item }) => item).sort()).toEqual(expected);
  expect(result.work.map(({ item }) => item).sort()).toEqual(expected);
});

test("the command runner starts no subprocess at the wake deadline", async () => {
  const wake = fixture();
  wake.withdraw();
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-wake-deadline-"));
  try {
    const before = join(dir, "before");
    const after = join(dir, "after");
    const result = await wake.execute({
      beforeWork: async () => {
        await captureCommand(["git", "config", "--file", before, "fixture.ran", "yes"], {
          timeoutMs: 1_000,
        });
        wake.expire();
        await captureCommand(["git", "config", "--file", after, "fixture.ran", "yes"], {
          timeoutMs: 1_000,
        });
      },
    });
    expect(existsSync(before)).toBe(true);
    expect(existsSync(after)).toBe(false);
    expect(result).toMatchObject({ deadline_exceeded: true, work: [] });
  } finally {
    rmSync(dir, { recursive: true });
  }
});

test("a standalone judge has its own budget even when started from a wake", async () => {
  let elapsed = 0;
  const observed: number[] = [];
  const runJudge = deadline.withIndependentWakeDeadline;
  const run = deadline.withWakeDeadline(
    { deadlineMs: 1_000, monotonicNow: () => elapsed },
    async () => {
      elapsed = 900;
      await runJudge({ deadlineMs: 3_000, monotonicNow: () => elapsed }, async () => {
        observed.push(deadline.remainingWakeMs());
      });
      observed.push(deadline.remainingWakeMs());
    }
  );
  await run;
  expect(observed).toEqual([3_000, 100]);
});
