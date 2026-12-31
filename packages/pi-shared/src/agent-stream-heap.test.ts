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
const BASELINE_PROBES = 5;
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

interface ReplyReadings {
  baseline: number[];
  spread: number;
  samples: HeapMeasurement[];
  lowest: HeapMeasurement;
}

const baselineReadings: (number | undefined)[] = Array(BASELINE_PROBES).fill(undefined);
const publisherReadings: (HeapMeasurement | undefined)[] = Array(PUBLISHER_SAMPLES).fill(undefined);

function unread(readings: readonly unknown[], name: string): string | undefined {
  const missing = readings.flatMap((reading, index) =>
    reading === undefined ? [String(index + 1)] : []
  );
  return missing.length === 0 ? undefined : `${name} ${missing.join(", ")} of ${readings.length}`;
}

function readReplies(): ReplyReadings {
  const baseline = baselineReadings.filter((reading) => reading !== undefined);
  const samples = publisherReadings.filter((reading) => reading !== undefined);
  const gaps = [
    unread(baselineReadings, "baseline probes"),
    unread(publisherReadings, "publisher samples"),
  ].filter((gap) => gap !== undefined);
  if (gaps.length > 0) {
    throw new Error(
      `T6 has no reading of ${gaps.join(" and ")}: the rows "T6 reads matched baseline probe N" and "T6 reads publisher sample N" take them, and this row reads them, so run those rows first (bun test -t "T6 ")`
    );
  }
  const lowest = samples.reduce((low, sample) =>
    sample.heapChange < low.heapChange ? sample : low
  );
  return { baseline, spread: Math.max(...baseline) - Math.min(...baseline), samples, lowest };
}

function heapThreshold({ spread, lowest }: ReplyReadings): number {
  if (spread > lowest.retainedBytes * 0.05) {
    throw new Error(
      `instrument too noisy: matched baseline spread ${spread} bytes, charged ${lowest.retainedBytes}`
    );
  }
  return lowest.retainedBytes + spread;
}

function covers(measured: number, charged: number, slack = 1.25): boolean {
  return measured > 0 && measured <= charged && charged <= slack * measured;
}

test.each(Array.from({ length: BASELINE_PROBES }, (_, index) => index + 1))(
  `T6 reads matched baseline probe %d of ${BASELINE_PROBES}`,
  (probe) => {
    baselineReadings[probe - 1] = undefined;
    const heapChange = measureReplies("baseline").heapChange;
    baselineReadings[probe - 1] = heapChange;
    console.log("T6 baseline", { probe, heapChange });
    expect(heapChange, "a baseline probe kept no heap").toBeGreaterThan(0);
  },
  60_000
);

test.each(Array.from({ length: PUBLISHER_SAMPLES }, (_, index) => index + 1))(
  `T6 reads publisher sample %d of ${PUBLISHER_SAMPLES}`,
  (sample) => {
    publisherReadings[sample - 1] = undefined;
    const reading = measureReplies("publisher");
    publisherReadings[sample - 1] = reading;
    console.log("T6 publisher", { sample, ...reading });
    expect(reading.retainedBytes, "a publisher sample charged nothing").toBeGreaterThan(0);
  },
  60_000
);

test("T6 charges the heap kept after committing cold replies, pictures and tool calls", () => {
  const readings = readReplies();
  const { baseline, spread, samples, lowest } = readings;
  const { heapChange, retainedBytes, owners } = lowest;
  const threshold = heapThreshold(readings);
  console.log("T6", {
    baseline,
    publisher: samples.map((sample) => sample.heapChange),
    heapChange,
    retainedBytes,
    owners,
    spread,
    threshold,
  });
  expect(owners.pictures.entries).toBeGreaterThan(0);
  expect(owners.toolIds.count).toBeGreaterThan(0);
  for (const sample of samples) {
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

test.each(["raw", "substring", "bytes"] as const)(
  "T6 reads the %s control above the charge plus the baseline spread",
  (mode) => {
    const readings = readReplies();
    const control = measureReplies(mode);
    const { baseline, spread, lowest } = readings;
    const threshold = heapThreshold(readings);
    const { retainedBytes } = lowest;
    console.log("T6 control", { mode, baseline, control, retainedBytes, spread, threshold });
    expect(control.retainedBytes, `${mode} control changed the charge`).toBe(retainedBytes);
    expect(control.heapChange, `${mode} retention stayed below the heap threshold`).toBeGreaterThan(
      threshold
    );
  },
  60_000
);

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
