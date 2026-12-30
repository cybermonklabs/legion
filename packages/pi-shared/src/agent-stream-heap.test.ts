import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import type { HeapMeasurement, HeapProbeMode } from "../test/agent-stream-heap-probe";
import { AGENT_STREAM_RING_BYTES, ROW_FIXED_BYTES } from "./agent-stream";

const PROBE = fileURLToPath(new URL("../test/agent-stream-heap-probe.ts", import.meta.url));

function runProbe(mode: HeapProbeMode | "row"): string {
  const child = Bun.spawnSync([process.execPath, "--no-install", PROBE, mode], {
    env: mode === "row" ? process.env : { ...process.env, BUN_JSC_useJIT: "false" },
    stderr: "pipe",
    stdout: "pipe",
  });
  if (child.exitCode !== 0) {
    throw new Error(`${mode} heap probe exited ${child.exitCode}\n${child.stderr.toString()}`);
  }
  return child.stdout.toString().trim();
}

function measureReplies(mode: HeapProbeMode): HeapMeasurement {
  const sample = JSON.parse(runProbe(mode)) as HeapMeasurement;
  if (!Number.isFinite(sample.heapChange) || !Number.isFinite(sample.retainedBytes)) {
    throw new Error(`${mode} heap probe did not report numeric byte counts`);
  }
  return sample;
}

test("T6 charges the heap kept after committing cold replies", () => {
  const baseline = Array.from({ length: 5 }, () => measureReplies("baseline").heapChange);
  const spread = Math.max(...baseline) - Math.min(...baseline);
  const controls = (["raw", "substring", "bytes"] as const).map((mode) => ({
    mode,
    ...measureReplies(mode),
  }));
  const { heapChange, retainedBytes, owners } = measureReplies("publisher");
  if (spread > retainedBytes * 0.05) {
    throw new Error(
      `instrument too noisy: matched baseline spread ${spread} bytes, charged ${retainedBytes}`
    );
  }
  const threshold = retainedBytes + spread;
  console.log("T6", { baseline, controls, heapChange, retainedBytes, owners, spread, threshold });
  for (const control of controls) {
    expect(control.retainedBytes, `${control.mode} control changed the charge`).toBe(retainedBytes);
    expect(
      control.heapChange,
      `${control.mode} retention stayed below the heap threshold`
    ).toBeGreaterThan(threshold);
  }
  expect(retainedBytes).toBeGreaterThan(0);
  expect(retainedBytes).toBeLessThanOrEqual(
    AGENT_STREAM_RING_BYTES + 12 * AGENT_STREAM_LIMITS.historyBytes
  );
  expect(
    heapChange,
    `charged ${retainedBytes} bytes, matched baseline spread ${spread} bytes`
  ).toBeLessThanOrEqual(threshold);
}, 30_000);

test("T7 charges between one and 1.25 times measured fixed row overhead", () => {
  const measured = Number(runProbe("row"));
  console.log("T7", { measured, ROW_FIXED_BYTES });
  expect(measured).toBeGreaterThan(0);
  const coversMeasuredOverhead = (bytes: number) => measured <= bytes && bytes <= 1.25 * measured;
  expect(coversMeasuredOverhead(0), "a zero charge must fail the row-overhead bound").toBe(false);
  expect(
    coversMeasuredOverhead(ROW_FIXED_BYTES),
    `ROW_FIXED_BYTES is ${ROW_FIXED_BYTES}, measured interval is [${measured}, ${1.25 * measured}]`
  ).toBe(true);
});
