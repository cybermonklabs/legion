import { dirname } from "node:path";
import { placeArming, recordTimers } from "@legion/test-fixtures/timer-record";
import { delay, timeout } from "@nats-io/nats-core/internal";

/** The roots of nats.js's own code, its core and its Node transport, as the frames of its stacks
 *  name them. */
export const NATS_ROOTS: readonly string[] = [
  dirname(Bun.resolveSync("@nats-io/nats-core/package.json", import.meta.dir)),
  dirname(Bun.resolveSync("@nats-io/transport-node/package.json", import.meta.dir)),
];

export function natsUtilTimer(name: "timeout" | "delay"): string {
  const places: string[] = [];
  const stop = recordTimers(NATS_ROOTS, (step) => {
    if ("timer" in step) places.push(step.from);
  });
  try {
    (name === "timeout" ? timeout(0, false) : delay(0)).cancel();
  } finally {
    stop();
  }
  const [place] = places;
  if (place === undefined || places.length !== 1) {
    throw new Error(
      `nats.js's ${name}() armed ${places.length} timers, not one: ${places.join(", ")}`
    );
  }
  return place;
}

export interface HeldNatsTimers {
  runOldest(): void;
  release(): void;
}

export function holdNatsTimers(): HeldNatsTimers {
  const real = { setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout };
  const held = new Map<object, () => void>();
  const ownFrame = (line: string) => line.includes(import.meta.path);
  globalThis.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]) => {
    const stack = (new Error().stack ?? "").split("\n").filter((line) => !ownFrame(line));
    const place = placeArming(
      stack.join("\n"),
      NATS_ROOTS.map((root) => `${root}/`)
    );
    if (typeof handler !== "function" || typeof place !== "object") {
      return real.setTimeout(handler, delay, ...args);
    }
    const handle = {};
    held.set(handle, () => {
      held.delete(handle);
      handler(...args);
    });
    return handle;
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((handle: Parameters<typeof clearTimeout>[0]) => {
    if (typeof handle !== "object" || handle === null || !held.delete(handle)) {
      real.clearTimeout(handle);
    }
  }) as typeof clearTimeout;
  return {
    runOldest: () => {
      const [oldest] = held.values();
      if (oldest === undefined) throw new Error("nats.js holds no timer to run");
      oldest();
    },
    release: () => {
      globalThis.setTimeout = real.setTimeout;
      globalThis.clearTimeout = real.clearTimeout;
    },
  };
}
