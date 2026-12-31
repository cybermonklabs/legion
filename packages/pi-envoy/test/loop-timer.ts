import { existsSync, renameSync, watch, writeFileSync } from "node:fs";
import { dirname } from "node:path";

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
    Bun.sleepSync(1_100);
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
