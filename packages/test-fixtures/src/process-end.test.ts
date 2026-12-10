import { expect, test } from "bun:test";
import { processEnded, processRunning } from "./process-end";

test("a running process reads as running, and the wait ends once it is killed", async () => {
  const child = Bun.spawn(["sleep", "600"]);
  try {
    expect(processRunning(child.pid)).toBe(true);
    child.kill("SIGKILL");
    await processEnded(child.pid);
    expect(processRunning(child.pid)).toBe(false);
  } finally {
    child.kill("SIGKILL");
  }
});

// A pid read from an empty or garbled file is 0 or NaN, and `kill(0, 0)` names this process's own
// group: read as a process, each would end the wait at once and pass a row that saw nothing.
test("a pid that names no single process is refused, not read as ended", async () => {
  for (const pid of [0, -1, Number.NaN, Number(""), 1.5]) {
    expect(() => processRunning(pid)).toThrow("is no process id");
    await expect(processEnded(pid)).rejects.toThrow("is no process id");
  }
});
