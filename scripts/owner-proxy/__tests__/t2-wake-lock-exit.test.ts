import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");

test.each(["report", "ledger location"])(
  "wake deadline reaps a held %s lock child",
  async (kind) => {
    const root = await mkdtemp(join(memoryRoot(), "owner-proxy-wake-lock-"));
    const config = join(root, "owner-proxy.yaml");
    const path = kind === "report" ? join(root, "reports.jsonl") : `${config}.ledger-location.lock`;
    const holder = Bun.spawn(
      ["flock", "--exclusive", "--no-fork", path, "sh", "-c", "echo held; exec cat"],
      {
        stdin: "pipe",
        stdout: "pipe",
        stderr: "inherit",
      }
    );
    try {
      const ready = holder.stdout.getReader();
      try {
        expect(new TextDecoder().decode((await ready.read()).value)).toBe("held\n");
      } finally {
        ready.releaseLock();
      }
      const child = Bun.spawn(
        [
          process.execPath,
          "--no-env-file",
          "--eval",
          `
      import { checkWakeDeadline, withWakeDeadline } from ${JSON.stringify(join(lib, "wake-deadline.ts"))};
      import { withRunReport } from ${JSON.stringify(join(lib, "run-report-file.ts"))};
      import { withLedgerLocationLock } from ${JSON.stringify(join(lib, "lifecycle-location.ts"))};
      const enter = ${JSON.stringify(kind)} === "report"
        ? () => withRunReport(true, () => { throw new Error("lock was entered"); }, ${JSON.stringify(path)})
        : () => withLedgerLocationLock(${JSON.stringify(config)}, false, () => { throw new Error("lock was entered"); });
      const waiting = Promise.withResolvers();
      const spawn = Bun.spawn;
      Bun.spawn = (...args) => {
        const child = Reflect.apply(spawn, Bun, args);
        if (Array.isArray(args[0]) && args[0][0] === "flock") waiting.resolve(child);
        return child;
      };
      const deadlineMs = 500;
      let elapsed = 0;
      let waiter;
      await withWakeDeadline({ deadlineMs, monotonicNow: () => elapsed }, async () => {
        waiter = await Promise.race([waiting.promise, enter()]);
        elapsed = deadlineMs;
        checkWakeDeadline();
      }).catch((error) => console.log(error.name));
      if (!waiter) throw new Error("The held lock did not start a flock waiter");
      await waiter.exited;
      if (!waiter.signalCode) throw new Error("The wake did not kill the flock waiter");
    `,
        ],
        { env: { ...process.env, ...bunCacheOff }, stdout: "pipe", stderr: "inherit" }
      );
      const output = child.stdout.getReader();
      try {
        expect(new TextDecoder().decode((await output.read()).value)).toBe(
          "WakeDeadlineExceeded\n"
        );
        // The child prints its result before the OS releases its process and lock handles.
        const timeout = Promise.withResolvers<string>();
        AbortSignal.timeout(2500).addEventListener("abort", () => timeout.resolve("still running"));
        const exit = await Promise.race([child.exited, timeout.promise]);
        expect(exit).toBe(0);
        expect(holder.exitCode).toBeNull();
      } finally {
        output.releaseLock();
        if (child.exitCode === null) child.kill();
        await child.exited;
      }
    } finally {
      holder.stdin.end();
      await holder.exited;
      await rm(root, { recursive: true, force: true });
    }
  }
);
