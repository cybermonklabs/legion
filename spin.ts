import { readFileSync, writeSync } from "node:fs";
import { Worker } from "node:worker_threads";

let at = performance.now();
const counts = new Map<string, number>();
const beat = new Int32Array(new SharedArrayBuffer(4));
setInterval(() => {
  at = performance.now();
  counts.clear();
  Atomics.add(beat, 0, 1);
}, 50).unref();
let isOver = false;
void isOver;
const watch = new Worker(
  `const { workerData } = require("node:worker_threads"); const { readFileSync, writeSync } = require("node:fs");
   let last = -1, same = 0;
   setInterval(() => { const now = Atomics.load(workerData.beat, 0); same = now === last ? same + 1 : 0; last = now;
     if (same === 9) { const stat = () => { try { return readFileSync("/proc/self/task/" + workerData.pid + "/stat", "utf8") } catch (e) { return String(e) } };
       const a = stat(); const t = Date.now(); while (Date.now() - t < 500); writeSync(2, "\\nSTUCK no probe ran\\nSTUCK " + a + "STUCK " + stat() + "\\n"); } }, 1000)`,
  { eval: true, workerData: { beat, pid: process.pid } }
);
watch.unref();
void readFileSync;
let last = "";
const steps: string[] = [];
let told: ReturnType<typeof setTimeout> | undefined;
const realSet = setTimeout;
const realClear = clearTimeout;
(globalThis as { step?: unknown }).step = (name: string): void => {
  realClear(told);
  last = name;
  steps.push(name);
  if (name === "") { steps.length = 0; return; }
  told = realSet(() => {
    writeSync(2, `\nSPIN waits after ${last}\nSPIN steps ${steps.join(" | ")}\n`);
    const lines = (globalThis as { lines?: { told(): string }[] }).lines ?? [];
    for (const line of lines.slice(-2)) writeSync(2, `SPIN timers\n${line.told().slice(0, 12000)}\n`);
    writeSync(2, `SPIN held ${[...held.values()].join("\n--\n").slice(0, 5000)}\n`);
    writeSync(2, `SPIN lock waits ${[...waits].map(([p, w]) => `${p} ${w.n}\n${w.stack}`).join("\n").slice(0, 5000)}\n`);
    writeSync(2, "SPIN END\n");
    process.exit(98);
  }, 15000);
};

const held = new Map<object, string>();
const waits = new Map<string, { n: number; stack: string }>();
Object.assign(globalThis, {
  lockWait: (path: string) => {
    const old = waits.get(path);
    waits.set(path, { n: (old?.n ?? 0) + 1, stack: `${new Error("wait").stack}` });
  },
  lockHeld: (path: string, by: object) => void held.set(by, `${path} ${new Error("held").stack}`),
  lockFree: (by: object) => void held.delete(by),
});
