import { afterEach, expect, test } from "bun:test";
import { readdirSync } from "node:fs";
import { type Cleanup, ompRoot } from "@legion/pi-shared/test/omp-harness";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { settled } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const scratch = temporaryTmpdir("home-cleanup-omp");

const cleanup: Cleanup = [];
async function clean(): Promise<void> {
  for (const step of cleanup.splice(0).reverse()) await step();
}
afterEach(clean);

async function startWithHome(home: string, script: string) {
  const child = Bun.spawn(["/bin/sh", "-c", `echo started; ${script}`], {
    cwd: "/",
    env: { HOME: home, PATH: "/usr/bin:/bin" },
    stdin: "pipe",
    stdout: "pipe",
  });
  await settled(`the process of ${home} to start`, child.stdout.getReader().read());
  return child;
}

test.skipIf(process.platform !== "linux" || (omp === undefined && !onActions))(
  "a process that omp leaves in its home ends before the home is removed, so it does not make the home again",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { home } = await ompRoot(omp, "home-cleanup-omp-", cleanup);
    const otherHome = await startWithHome(`${home}-other`, "read -r _");
    try {
      const left = await startWithHome(
        home,
        'while [ -d "$HOME" ]; do sleep 0.05; done; mkdir -p "$HOME/.omp/run/daemon"'
      );
      await clean();
      await settled("the process left in the home to end", left.exited);
      expect(readdirSync(scratch)).toEqual([]);
      expect(otherHome.signalCode).toBeNull();
      expect(otherHome.exitCode).toBeNull();
    } finally {
      otherHome.kill("SIGKILL");
      await otherHome.exited;
    }
  }
);
