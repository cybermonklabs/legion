export interface LoopBlock {
  readonly at: number;
  readonly ms: number;
}

const TICK_MS = 50;

const SHORTEST_BLOCK_MS = 300;

export function startLoopTimer(write: (block: LoopBlock) => void): () => void {
  let last = Date.now();
  let beat = last;
  const timer = setInterval(() => {
    const now = Date.now();
    const ms = now - last;
    if (ms >= SHORTEST_BLOCK_MS) write({ at: last, ms });
    if (now - beat >= 1000) {
      write({ at: now, ms: 0 });
      beat = now;
    }
    last = now;
  }, TICK_MS);
  timer.unref();
  return () => clearInterval(timer);
}

export function overlaps(block: LoopBlock, start: number, end: number): boolean {
  return block.at + block.ms >= start && block.at <= end;
}

export function loopTimerExtension(module: string, file: string): string {
  return `import { appendFileSync } from "node:fs";
import { isMainThread } from "node:worker_threads";
import { startLoopTimer } from ${JSON.stringify(module)};
export default function loopTimer() {
  if (!isMainThread) return;
  startLoopTimer((block) => appendFileSync(${JSON.stringify(file)}, JSON.stringify(block) + "\\n"));
}
`;
}
