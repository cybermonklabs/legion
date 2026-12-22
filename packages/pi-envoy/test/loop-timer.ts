/** One block of an event loop: the wall time of the tick before it, where it began at the latest,
 *  and its length from that tick, so that none reads short. A line with `ms` 0 is a beat. */
export interface LoopBlock {
  readonly at: number;
  readonly ms: number;
}

/** How often the timer's tick is due. */
const TICK_MS = 50;

/** The shortest gap between two ticks the timer writes as a block. */
const SHORTEST_BLOCK_MS = 300;

/**
 * Times the event loop of the process that calls it: each gap of `SHORTEST_BLOCK_MS` or more between
 * two ticks goes to `write` as a block, and a beat each second, so that a reader of the log knows
 * once a later line shows the loop ran past a span that every block that began in it has ended and
 * been written. A block is written only when it ends. The timer does not hold the process up.
 * Returns its stop.
 */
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

/** Whether `block` overlaps the span from `start` to `end`: it ends at or after the span's start
 *  and begins at or before its end. A block stamped at the tick before a Stop that runs past the
 *  Stop overlaps the span the Stop starts. */
export function overlaps(block: LoopBlock, start: number, end: number): boolean {
  return block.at + block.ms >= start && block.at <= end;
}

/** The source of an extension that runs `startLoopTimer` in the main thread of the host that loads
 *  it, appending each line to `file` as JSON. `module` is this file's path. */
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
