import { afterEach, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { groupLeader, killProcess, processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { type Cleanup, type Rpc, spawnInteractive, spawnRpc } from "./omp-harness";

const directory = temporaryDirectories("omp-harness");

const ompWithDaemon = `#!/bin/sh
(setsid sh -c 'echo $$ >"$HOME/daemon.pid"; exec sleep 600' </dev/null >/dev/null 2>&1 &)
exec cat >/dev/null
`;

const cleanup: Cleanup = [];
async function runCleanup(): Promise<void> {
  for (const step of cleanup.splice(0).reverse()) await step();
}
afterEach(runCleanup);

function rpc(binary: string, home: string): Rpc {
  return spawnRpc(
    binary,
    { extensions: [], home, workspace: home, sessions: home, env: {}, onFrame: () => undefined },
    cleanup
  );
}

const rows: readonly {
  readonly name: string;
  readonly start: (binary: string, home: string) => unknown;
}[] = [
  { name: "spawnRpc, with omp still running", start: rpc },
  { name: "spawnRpc, after omp has ended", start: (binary, home) => rpc(binary, home).end() },
  {
    name: "spawnInteractive, with omp still running",
    start: (binary, home) =>
      spawnInteractive(
        binary,
        { extensions: [], home, workspace: home, sessions: home, env: {}, args: [] },
        cleanup
      ),
  },
];

test.skipIf(!existsSync("/proc/self/environ")).each(rows)(
  "the cleanup of $name, ends the daemon that omp moved out of its process tree",
  async ({ start }) => {
    const home = directory();
    const binary = path.join(home, "omp");
    writeFileSync(binary, ompWithDaemon, { mode: 0o755 });
    await start(binary, home);
    const report = path.join(home, "daemon.pid");
    const pid = await until(
      "the daemon to write its pid",
      () => existsSync(report) && Number(readFileSync(report, "utf8"))
    );
    const daemon = groupLeader(pid);

    await runCleanup();
    const left = processRunning(pid);
    killProcess(daemon);

    expect(left).toBe(false);
  }
);
