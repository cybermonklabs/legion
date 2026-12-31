import { existsSync, readFileSync, renameSync, watch, writeFileSync } from "node:fs";
import { basename, dirname } from "node:path";

export interface LoopBlock {
  readonly at: number;
  readonly ms: number;
}

const TICK_MS = 50;

const SHORTEST_BLOCK_MS = 300;

export function startLoopTimer(report: string): void {
  const blocks: LoopBlock[] = [];
  const request = `${report}.request`;
  let requested = false;
  const watcher = watch(dirname(report), { persistent: false }, () => {
    if (!existsSync(request)) return;
    requested = true;
    watcher.close();
  });
  let last = Date.now();
  const timer = setInterval(() => {
    const now = Date.now();
    const ms = now - last;
    if (ms >= SHORTEST_BLOCK_MS) blocks.push({ at: last, ms });
    last = now;
    if (!requested) return;

    // Take the final sample before publishing it, even when the request arrived during a block.
    clearInterval(timer);
    const pending = `${report}.pending`;
    writeFileSync(pending, JSON.stringify({ at: now, blocks }));
    renameSync(pending, report);
  }, TICK_MS);
  timer.unref();
}

export function overlaps(block: LoopBlock, start: number, end: number): boolean {
  return block.at + block.ms >= start && block.at <= end;
}

export function loopTimerExtension(module: string, report: string): string {
  return `import { isMainThread } from "node:worker_threads";
import { startLoopTimer } from ${JSON.stringify(module)};
export default function loopTimer() {
  if (!isMainThread) return;
  startLoopTimer(${JSON.stringify(report)});
}
`;
}

interface StartupFrame {
  readonly name: string;
  readonly sourceURL?: string;
  readonly line?: number;
}

interface StartupTrace {
  readonly timestamp: number;
  readonly frames: readonly StartupFrame[];
}

interface StartupWindow {
  readonly phase: string;
  readonly start: number;
  readonly end: number;
}

function startupProfileAnchor(): number {
  const at = performance.now();
  while (performance.now() < at + 25) {}
  return at;
}

export function startStartupProfiler(report: string): void {
  const profiler = require("bun:jsc") as {
    startSamplingProfiler(): void;
    samplingProfilerStackTraces(): { readonly traces: readonly StartupTrace[] };
  };
  profiler.startSamplingProfiler();
  const started = startupProfileAnchor();
  const request = `${report}.request`;
  const watcher = watch(dirname(report), { persistent: false }, () => {
    if (!existsSync(request)) return;
    watcher.close();
    const windows: readonly StartupWindow[] = JSON.parse(readFileSync(request, "utf8"));
    const { traces } = profiler.samplingProfilerStackTraces();
    const anchor = traces.find((trace) =>
      trace.frames.some((frame) => frame.name === "startupProfileAnchor")
    );
    if (anchor === undefined) throw new Error("the CPU sampler missed the host startup anchor");
    const origin = started - anchor.timestamp * 1_000;
    const profile = windows.map(({ phase, start, end }) => {
      const counts = new Map<string, number>();
      let samples = 0;
      for (const { timestamp, frames } of traces) {
        const at = origin + timestamp * 1_000;
        if (at < start || at >= end) continue;
        const stack = frames
          .slice(0, 7)
          .map(({ name, sourceURL, line }) => `${name} ${basename(sourceURL ?? "")}:${line ?? ""}`)
          .join(" > ");
        counts.set(stack, (counts.get(stack) ?? 0) + 1);
        samples++;
      }
      const stacks = [...counts].sort((a, b) => b[1] - a[1]).slice(0, 12);
      return { phase, start, end, samples, stacks };
    });
    const pending = `${report}.pending`;
    writeFileSync(pending, JSON.stringify(profile));
    renameSync(pending, report);
  });
}

export function startupProfilerPreload(module: string, report: string): string {
  return `import { isMainThread } from "node:worker_threads";
import { startStartupProfiler } from ${JSON.stringify(module)};
if (isMainThread) startStartupProfiler(${JSON.stringify(report)});
`;
}
