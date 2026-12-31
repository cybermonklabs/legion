import { existsSync, renameSync, watch, writeFileSync } from "node:fs";
import { basename, dirname } from "node:path";

interface CpuFrame {
  readonly name: string;
  readonly sourceURL?: string;
  readonly line?: number;
}

interface CpuTrace {
  readonly timestamp: number;
  readonly frames: readonly CpuFrame[];
}

const profiler = require("bun:jsc") as {
  startSamplingProfiler(): void;
  samplingProfilerStackTraces(): { readonly traces: readonly CpuTrace[] };
};

export interface LoopBlock {
  readonly at: number;
  readonly ms: number;
}

const TICK_MS = 50;

const SHORTEST_BLOCK_MS = 300;

function liveStopProfileAnchor(): number {
  const at = Date.now();
  while (Date.now() < at + 25) {}
  return at;
}

function summarizeProfile(blocks: readonly LoopBlock[], anchorAt: number) {
  const { traces } = profiler.samplingProfilerStackTraces();
  const anchor = traces.find((trace) =>
    trace.frames.some((frame) => frame.name === "liveStopProfileAnchor")
  );
  if (anchor === undefined) throw new Error("the host CPU sampler missed the clock anchor");
  const epoch = anchorAt - 1_000 * anchor.timestamp;
  return blocks.map((block) => {
    const counts = new Map<string, number>();
    let samples = 0;
    for (const trace of traces) {
      const at = epoch + 1_000 * trace.timestamp;
      if (at < block.at || at >= block.at + block.ms) continue;
      const path = trace.frames
        .slice(0, 5)
        .map((frame) => `${frame.name} ${basename(frame.sourceURL ?? "")}:${frame.line ?? ""}`)
        .join(" > ");
      counts.set(path, (counts.get(path) ?? 0) + 1);
      samples++;
    }
    const stacks = [...counts].sort((a, b) => b[1] - a[1]).slice(0, 6);
    return { ...block, samples, stacks };
  });
}

export function startLoopTimer(report: string): void {
  profiler.startSamplingProfiler();
  const anchorAt = liveStopProfileAnchor();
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
    const profile = summarizeProfile(blocks, anchorAt);
    writeFileSync(pending, JSON.stringify({ at: now, blocks, profile }));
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
