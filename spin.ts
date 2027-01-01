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
(globalThis as { spin?: unknown }).spin = (name: string, detail?: () => unknown): void => {
  counts.set(name, (counts.get(name) ?? 0) + 1);
  if (isOver || performance.now() - at < 5000) return;
  isOver = true;
  const said = ((): string => {
    try {
      return JSON.stringify(detail?.(), (_, v) => (typeof v === "bigint" ? `${v}n` : v instanceof Map ? [...v] : v instanceof Set ? [...v] : v));
    } catch (error) {
      return String(error);
    }
  })();
  writeSync(2, `\nSPIN ${name} counts ${JSON.stringify([...counts])}\nSPIN detail ${said?.slice(0, 6000)}\nSPIN ${new Error("here").stack}\nSPIN END\n`);
  process.exit(99);
};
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
    writeSync(2, "SPIN END\n");
    process.exit(98);
  }, 15000);
};
