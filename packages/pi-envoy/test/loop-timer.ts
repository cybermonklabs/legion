import { samplingProfilerStackTraces, startSamplingProfiler } from "bun:jsc";
import { appendFileSync, existsSync, renameSync, watch, writeFileSync } from "node:fs";
import { dirname } from "node:path";

export interface LoopBlock {
  readonly at: number;
  readonly ms: number;
}

const TICK_MS = 50;

const SHORTEST_BLOCK_MS = 300;

function summary(ms: number, at: number): string {
  const raw = samplingProfilerStackTraces() as unknown as {
    readonly traces?: readonly { readonly frames: readonly Record<string, unknown>[] }[];
    readonly sources?: readonly { readonly sourceID: number; readonly url?: string }[];
  };
  const urls = new Map((raw.sources ?? []).map(({ sourceID, url }) => [sourceID, url]));
  const label = (frame: Record<string, unknown>) => {
    const url = String(frame["url"] ?? urls.get(Number(frame["sourceID"])) ?? frame["location"] ?? "")
      .split("/")
      .slice(-2)
      .join("/");
    return `${frame["name"]} ${url}:${frame["line"] ?? "?"}`;
  };
  const self = new Map<string, number>();
  const inclusive = new Map<string, number>();
  const traces = raw.traces ?? [];
  for (const { frames } of traces) {
    const names = frames.map(label);
    const top = names[0] ?? "(none)";
    self.set(top, (self.get(top) ?? 0) + 1);
    for (const name of new Set(names.map((each) => each.replace(/:\d+$/, ""))))
      inclusive.set(name, (inclusive.get(name) ?? 0) + 1);
  }
  const top = (counts: ReadonlyMap<string, number>, many: number) =>
    [...counts]
      .sort(([, a], [, b]) => b - a)
      .slice(0, many)
      .map(([name, count]) => `    ${count} ${name}`)
      .join("\n");
  const long = traces
    .toSorted((a, b) => b.frames.length - a.frames.length)
    .slice(0, 1)
    .map(({ frames }) => frames.map(label).join(" < "));
  return `BLOCK at ${at} ${ms} ms, ${traces.length} samples\n  inclusive\n${top(inclusive, 45)}\n  self\n${top(self, 15)}\n  first frame ${JSON.stringify(traces[0]?.frames[0])}\n  deepest ${long[0]?.slice(0, 2500)}\n`;
}

export function startLoopTimer(report: string): void {
  startSamplingProfiler();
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
    if (ms >= SHORTEST_BLOCK_MS) {
      blocks.push({ at: last, ms });
      appendFileSync(`${report}.profile`, summary(ms, last));
    } else samplingProfilerStackTraces();
    last = Date.now();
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
