import { afterEach, expect, test } from "bun:test";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { libRowBoundMs, rowWaits, untilGone } from "./row-waits";

// The waits run against the real clock, since what they bound in the rows that use them, a process
// starting or ending, is the kernel's: the row that waits on a process gives untilGone a short end
// of its own, so the failure is read soon.
// sleep: the untilGone row that waits on a running process starts a sleep; a host without it skips
// that row by name outside CI and fails it by name under GITHUB_ACTIONS (hostGate).
const host = hostGate({ programs: ["sleep"] });
const waits = rowWaits(libRowBoundMs);

const started: number[] = [];
afterEach(() => {
  for (const pid of started.splice(0)) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
}, 200_000);
const failureOf = async (wait: Promise<void>) => {
  try {
    await wait;
  } catch (error) {
    return (error as Error).message.replace(/^waited \d+\.\d s,/, "waited N s,");
  }
  return "no failure";
};

host.test(
  "untilGone fails at its end naming the pid, what it is and its state, for a process that runs on",
  async () => {
    const running = Bun.spawn(["sleep", "60"], { stdout: "ignore", stderr: "ignore" });
    started.push(running.pid);
    const failure = await failureOf(
      untilGone(running.pid, "a sleep that runs on", performance.now() + 300)
    );
    expect(failure).toMatch(
      new RegExp(
        `^waited N s, to the end of the row's waits, for pid ${running.pid}, a sleep that runs on, to end: its state is [RS]$`
      )
    );
  }
);

test("untilGone refuses at once a pid that names no process at all, which would read as gone", async () => {
  for (const pid of [Number.NaN, 0, -1]) {
    expect(await failureOf(untilGone(pid, "a pid read from nothing", waits.end()))).toBe(
      `a pid read from nothing: ${pid} is no pid`
    );
  }
});
