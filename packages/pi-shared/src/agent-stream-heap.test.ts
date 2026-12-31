import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { AGENT_STREAM_LIMITS } from "@legion/contracts";
import {
  type HeapMeasurement,
  type HeapProbeMode,
  type LayoutMeasurement,
  type OwnerMeasurement,
  ROW_LAYOUTS,
} from "../test/agent-stream-heap-probe";
import { AGENT_STREAM_RING_BYTES } from "./agent-stream";

const PROBE = fileURLToPath(new URL("../test/agent-stream-heap-probe.ts", import.meta.url));
const MAP_STEP_ROWS = 16_385;
const PUBLISHER_SAMPLES = 7;

function runProbe(...args: string[]): string {
  const replies = !["row", "tools", "unstarted-tools", "page-index", "coverage"].includes(
    args[0] ?? ""
  );
  const child = Bun.spawnSync([process.execPath, "--no-install", PROBE, ...args], {
    env: {
      ...process.env,
      ...(replies ? { BUN_JSC_useJIT: "false" } : { BUN_JSC_useConcurrentJIT: "false" }),
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  if (child.exitCode !== 0) {
    throw new Error(`${args.join(" ")} heap probe exited ${child.exitCode}\n${child.stderr}`);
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

let matched: { baseline: number[]; spread: number } | undefined;

function matchedBaseline(): { baseline: number[]; spread: number } {
  if (matched === undefined) {
    const baseline = Array.from({ length: 5 }, () => measureReplies("baseline").heapChange);
    matched = { baseline, spread: Math.max(...baseline) - Math.min(...baseline) };
  }
  return matched;
}

function heapThreshold(retainedBytes: number) {
  const { baseline, spread } = matchedBaseline();
  if (spread > retainedBytes * 0.05) {
    throw new Error(
      `instrument too noisy: matched baseline spread ${spread} bytes, charged ${retainedBytes}`
    );
  }
  return { baseline, spread, threshold: retainedBytes + spread };
}

function covers(measured: number, charged: number, slack = 1.25): boolean {
  return measured > 0 && measured <= charged && charged <= slack * measured;
}

test("T6 reads each control that keeps a reply above the charge plus the baseline spread", () => {
  const { retainedBytes } = measureReplies("publisher");
  const { baseline, spread, threshold } = heapThreshold(retainedBytes);
  const controls = (["raw", "substring", "bytes"] as const).map((mode) => ({
    mode,
    ...measureReplies(mode),
  }));
  console.log("T6 controls", { baseline, controls, retainedBytes, spread, threshold });
  for (const control of controls) {
    expect(control.retainedBytes, `${control.mode} control changed the charge`).toBe(retainedBytes);
    expect(
      control.heapChange,
      `${control.mode} retention stayed below the heap threshold`
    ).toBeGreaterThan(threshold);
  }
}, 60_000);

test("T6 charges the heap kept after committing cold replies, pictures and tool calls", () => {
  const publisher = Array.from({ length: PUBLISHER_SAMPLES }, () => measureReplies("publisher"));
  const { heapChange, retainedBytes, owners } = publisher.reduce((low, sample) =>
    sample.heapChange < low.heapChange ? sample : low
  );
  const { baseline, spread, threshold } = heapThreshold(retainedBytes);
  console.log("T6", {
    baseline,
    publisher: publisher.map((sample) => sample.heapChange),
    heapChange,
    retainedBytes,
    owners,
    spread,
    threshold,
  });
  expect(owners.pictures.entries).toBeGreaterThan(0);
  expect(owners.toolIds.count).toBeGreaterThan(0);
  for (const sample of publisher) {
    expect(sample.retainedBytes, "a publisher sample changed the charge").toBe(retainedBytes);
  }
  expect(retainedBytes).toBeGreaterThan(0);
  expect(retainedBytes).toBeLessThanOrEqual(
    AGENT_STREAM_RING_BYTES + 12 * AGENT_STREAM_LIMITS.historyBytes + owners.toolIds.bytes
  );
  expect(
    heapChange,
    `charged ${retainedBytes} bytes, matched baseline spread ${spread} bytes`
  ).toBeLessThanOrEqual(threshold);
}, 60_000);

test.each(ROW_LAYOUTS)(
  "T7 charges a %s row between one and 1.25 times its measured fixed bytes",
  (layout) => {
    const { measured, charged } = JSON.parse(runProbe("row", layout)) as LayoutMeasurement;
    console.log("T7", { layout, measured, charged });
    expect(covers(measured, 0), "a zero charge must fail the row-overhead bound").toBe(false);
    expect(
      covers(measured, charged),
      `a ${layout} row is charged ${charged} fixed bytes, measured ${measured}`
    ).toBe(true);
  }
);

test("T8 charges each started and ended tool call id what it keeps", () => {
  const started = JSON.parse(runProbe("tools")) as OwnerMeasurement;
  const unstarted = JSON.parse(runProbe("unstarted-tools")) as OwnerMeasurement;
  const measured = (started.heapChange - unstarted.heapChange) / started.count;
  const charged = started.charged / started.count;
  console.log("T8 tools", { started, unstarted, measured, charged });
  expect(unstarted.count).toBe(0);
  expect(covers(measured, charged), `charged ${charged} per id entry, measured ${measured}`).toBe(
    true
  );
});

test.each(["page-index", "coverage"] as const)(
  "T8 charges each %s row at least what it keeps, and at most 1.25 times past the map's step",
  (layout) => {
    for (const rows of [4_000, MAP_STEP_ROWS, 50_000]) {
      const sample = JSON.parse(runProbe(layout, String(rows))) as OwnerMeasurement;
      const measured = sample.heapChange / sample.count;
      const charged = sample.charged / sample.count;
      console.log("T8", { layout, rows, measured, charged });
      expect(sample.count).toBe(rows);
      expect(charged, `${layout} at ${rows} rows`).toBeGreaterThanOrEqual(measured);
      if (rows === MAP_STEP_ROWS)
        expect(covers(measured, charged), `${layout} at ${rows} rows`).toBe(true);
    }
  },
  60_000
);
