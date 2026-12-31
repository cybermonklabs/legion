import { setImmediate } from "node:timers/promises";

function clobberStack(depth: number): number {
  const slots = [depth, depth + 1, depth + 2, depth + 3];
  return depth === 0 ? 0 : (slots[depth % slots.length] ?? 0) + clobberStack(depth - 1);
}

export async function collectGarbage(): Promise<void> {
  Bun.shrink();
  for (let pass = 0; pass < 3; pass += 1) {
    await setImmediate();
    clobberStack(512);
    Bun.gc(true);
  }
  await setImmediate();
}
