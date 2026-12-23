import { expect } from "bun:test";
import process from "node:process";

export const growthStep = 8;

export const linearSlack = 4;

const parseCpuBudgetMs = 12_000;

export const measuredRowCeilingMs = 300_000;

const clockStepSamples = 5;

const windowSteps = 50;

const defaultSamples = 2;

function processCpuMs(): number {
  const usage = process.cpuUsage();
  return (usage.user + usage.system) / 1000;
}

let clockStepMs = 0;

function cpuClockStepMs(): number {
  if (clockStepMs === 0) clockStepMs = measureCpuClockStepMs();
  return clockStepMs;
}

function measureCpuClockStepMs(): number {
  let step = 0;
  for (let sample = 0; sample < clockStepSamples; sample++) {
    const started = processCpuMs();
    let next = processCpuMs();
    while (next === started) next = processCpuMs();
    if (step === 0 || next - started < step) step = next - started;
  }
  return step;
}

type CostReading = {
  readonly cpuMs: number;
  readonly threw: boolean;
  readonly thrown: unknown;
};

function cpuTimeOf(work: () => unknown): CostReading {
  const want = windowSteps * cpuClockStepMs();
  let threw = false;
  let thrown: unknown;
  let runs = 1;
  for (;;) {
    const started = processCpuMs();
    for (let run = 0; run < runs; run++) {
      try {
        work();
      } catch (cause) {
        threw = true;
        thrown = cause;
      }
    }
    const took = processCpuMs() - started;
    if (took >= want) return { cpuMs: took / runs, threw, thrown };
    if (took <= 0) {
      runs *= 10;
      continue;
    }
    runs = Math.max(runs * 2, Math.floor((runs * want * 5) / (took * 4)) + 1);
  }
}

function fastestCpuTimeOf(work: () => unknown): CostReading {
  let best = Number.POSITIVE_INFINITY;
  let threw = false;
  let thrown: unknown;
  for (let sample = 0; sample < defaultSamples; sample++) {
    const reading = cpuTimeOf(work);
    if (reading.cpuMs < best) best = reading.cpuMs;
    if (reading.threw) {
      threw = true;
      thrown = reading.thrown;
    }
    if (best > parseCpuBudgetMs) break;
  }
  return { cpuMs: best, threw, thrown };
}

export function costGrewTooFast(small: number, full: number, step = growthStep): boolean {
  return full > linearSlack * step * small;
}

function expectCostGrowsLinearly(name: string, small: number, full: number): void {
  const bound = linearSlack * growthStep;
  const ratio = full / small;
  const reading = `${Math.round(full)} ms at the full size against ${Math.round(small)} ms`;
  const fraction = `1/${growthStep}`;
  const grew = `at ${fraction} of its growing dimension, ${ratio.toFixed(1)} times`;
  const larger = `for a dimension ${growthStep} times larger (at most ${bound} times)`;
  expect(costGrewTooFast(small, full), `${name} cost ${reading} ${grew} ${larger}`).toBe(false);
}

export type CostShape = {
  name: string;
  grow: (size: number) => string;
  full: number;
};

function costsWithinBounds(
  what: string,
  shape: CostShape,
  parse: (body: string) => unknown
): { small: CostReading; full: CostReading } {
  const smallBody = shape.grow(Math.floor(shape.full / growthStep));
  const fullBody = shape.grow(shape.full);
  const small = fastestCpuTimeOf(() => parse(smallBody));
  const full = fastestCpuTimeOf(() => parse(fullBody));
  expect(full.cpuMs, `the full size cost ${Math.round(full.cpuMs)} ms of CPU time`).toBeLessThan(
    parseCpuBudgetMs
  );
  expectCostGrowsLinearly(what, small.cpuMs, full.cpuMs);
  return { small, full };
}

export function parsedWithinCostBounds<T>(
  what: string,
  shape: CostShape,
  parse: (body: string) => T
): T {
  let parsed: T | undefined;
  const { small, full } = costsWithinBounds(what, shape, (body) => {
    parsed = parse(body);
  });
  if (full.threw) throw full.thrown;
  if (small.threw) throw small.thrown;
  if (parsed === undefined) throw new Error("the measured parse produced no document");
  return parsed;
}

export function parsedWithinCostBoundsAtThreeSizes<T>(
  name: string,
  sizes: readonly [number, number, number],
  build: (size: number) => string,
  parse: (body: string) => T
): T {
  const bodies = sizes.map(build);
  let parsed: T | undefined;
  const readings = bodies.map((body) =>
    fastestCpuTimeOf(() => {
      parsed = parse(body);
    })
  );
  const [small, , large] = sizes;
  const smallMs = readings[0]?.cpuMs ?? Number.NaN;
  const largeMs = readings[2]?.cpuMs ?? Number.NaN;
  const times = sizes
    .map((size, index) => `n=${size} -> ${(readings[index]?.cpuMs ?? Number.NaN).toFixed(1)}ms`)
    .join(", ");
  console.log(
    `[cpu-time] ${name}: ${times} (ratio ${large / small}x -> ${(largeMs / smallMs).toFixed(1)}x, bound <= ${linearSlack * (large / small)}x)`
  );
  for (const [index, size] of [...sizes.entries()].slice(1).reverse()) {
    const ms = readings[index]?.cpuMs ?? Number.NaN;
    const step = size / small;
    expect(ms, `${name} cost ${Math.round(ms)} ms of CPU time at n=${size}`).toBeLessThan(
      parseCpuBudgetMs
    );
    expect(
      costGrewTooFast(smallMs, ms, step),
      `${name} cost ${(ms / smallMs).toFixed(1)} times as much at n=${size} as at n=${small}, for a size ${step} times larger (at most ${linearSlack * step} times)`
    ).toBe(false);
  }
  for (const reading of [...readings].reverse()) if (reading.threw) throw reading.thrown;
  if (parsed === undefined) throw new Error("the measured parse produced no document");
  return parsed;
}

function expectRefusal(side: string, reading: CostReading, refused: RegExp): void {
  if (!reading.threw) {
    throw new Error(`the parse at the ${side} size was expected to be refused and was not`);
  }
  if (!(reading.thrown instanceof Error)) throw reading.thrown;
  const what = `the parse at the ${side} size was refused by something else`;
  expect(reading.thrown.message, what).toMatch(refused);
}

export function refusalWithinCostBounds(
  what: string,
  shape: CostShape,
  parse: (body: string) => unknown,
  refused: RegExp
): void {
  const { small, full } = costsWithinBounds(what, shape, parse);
  expectRefusal("full", full, refused);
  expectRefusal("small", small, refused);
}
