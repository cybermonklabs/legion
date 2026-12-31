import { AsyncResource } from "node:async_hooks";
import { readFileSync } from "node:fs";

export interface FixtureClock {
  wall: number;
  wallOrigin: number;
  elapsed: number;
}

const path = process.env.GITHUB_WIRE_WAKE_CLOCK;
if (!path) throw new Error("The GitHub wire child requires an isolated clock file");
const readClockFile = (): FixtureClock => JSON.parse(readFileSync(path, "utf8"));
const initialClock = readClockFile();
const fixedClock = process.env.GITHUB_WIRE_WAKE_FIXED_CLOCK === "1" ? initialClock : undefined;
const readClock = () => fixedClock ?? readClockFile();

const WallDate = Date;
const { wall, wallOrigin } = initialClock;
function wallNow(): number {
  return wall + WallDate.now() - wallOrigin;
}

globalThis.Date = new Proxy(WallDate, {
  get: (target, key, receiver) => (key === "now" ? wallNow : Reflect.get(target, key, receiver)),
  construct: (target, args, receiver) =>
    Reflect.construct(target, args.length ? args : [wallNow()], receiver),
  apply: () => new WallDate(wallNow()).toString(),
});
Object.defineProperty(performance, "now", { value: () => readClock().elapsed });

const realSetTimeout = setTimeout;
const realClearTimeout = clearTimeout;
type Handle = ReturnType<typeof setTimeout>;
const timers = new Map<Handle, { at: number; fire(): void }>();
let ticker: ReturnType<typeof setInterval> | undefined;

function forget(handle: Handle) {
  timers.delete(handle);
  if (!timers.size && ticker) {
    clearInterval(ticker);
    ticker = undefined;
  }
}

function tick() {
  const now = readClock().elapsed;
  for (const { at, fire } of [...timers.values()].sort((a, b) => a.at - b.at)) {
    if (at > now) break;
    fire();
  }
}

globalThis.setTimeout = Object.assign(
  (callback: (...args: unknown[]) => void, delay = 0, ...args: unknown[]) => {
    const invoke = AsyncResource.bind(() => callback(...args));
    const fire = () => {
      if (!timers.has(handle)) return;
      forget(handle);
      realClearTimeout(handle);
      invoke();
    };
    const handle = realSetTimeout(fire, delay);
    timers.set(handle, { at: readClock().elapsed + Math.max(1, delay), fire });
    if (!fixedClock) ticker ??= setInterval(tick, 5).unref();
    return handle;
  },
  realSetTimeout
) as typeof setTimeout;

globalThis.clearTimeout = (handle) => {
  forget(handle as Handle);
  realClearTimeout(handle as Handle);
};
