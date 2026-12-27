import { fstatSync, openSync, readSync } from "node:fs";

const [path, from, words, target] = process.argv.slice(2);
if (!path || !from || !words || !target) throw new Error("Usage: host-records-codex-freeze.ts ROLLOUT OFFSET WORDS PID");
const pid = Number(target);
const marker = Buffer.from(words);
const file = openSync(path, "r");
let offset = Number(from);
let pending = Buffer.alloc(0);
console.log(JSON.stringify({ ready: true }));
// Codex writes the companion row about 2 ms after the first one, so a timer or a file watch is too slow.
for (;;) {
  const { size } = fstatSync(file);
  if (size === offset) continue;
  const grown = Buffer.allocUnsafe(size - offset);
  offset += readSync(file, grown, 0, grown.length, offset);
  pending = Buffer.concat([pending, grown]);
  const complete = pending.lastIndexOf(10) + 1;
  if (complete === 0) continue;
  if (pending.subarray(0, complete).includes(marker)) {
    process.kill(pid, "SIGSTOP");
    break;
  }
  pending = pending.subarray(complete);
}
console.log(JSON.stringify({ stopped: true, at: Date.now(), offset }));
