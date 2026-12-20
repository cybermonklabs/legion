import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import {
  commandLine,
  killProcess,
  ownedNow,
  processEnded,
  processesWhere,
  processRunning,
  procStat,
  runs,
} from "./process-end";
import { until } from "./wait";

const PROC = existsSync("/proc/self/stat");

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

// A pid read at one look and killed at a later one may name another process by then.
test.skipIf(!PROC)(
  "killProcess kills the process it names, and leaves a pid whose start differs",
  async () => {
    const child = Bun.spawn(["sleep", "600"]);
    try {
      const [owned] = ownedNow(child.pid);
      if (owned === undefined) throw new Error("the child's start cannot be read");
      killProcess({ pid: child.pid, start: `${owned.start}0` });
      expect(runs(owned)).toBe(true);
      killProcess(owned);
      await child.exited;
      expect(child.signalCode).toBe("SIGKILL");
      expect(runs(owned)).toBe(false);
    } finally {
      child.kill("SIGKILL");
    }
  }
);

test.skipIf(!PROC)(
  "processesWhere finds each process of a group by its procStat, with its command line",
  async () => {
    const leader = Bun.spawn(["sh", "-c", "sleep 600 & wait"], { detached: true });
    const members = () => processesWhere((pid) => procStat(pid)?.group === leader.pid);
    try {
      await until(
        "the shell and its background job in the shell's group",
        () => members().length === 2
      );
      expect(
        members()
          .map(({ pid }) => commandLine(pid))
          .sort()
      ).toEqual([
        ["sh", "-c", "sleep 600 & wait"],
        ["sleep", "600"],
      ]);
    } finally {
      process.kill(-leader.pid, "SIGKILL");
      await leader.exited;
    }
  }
);
