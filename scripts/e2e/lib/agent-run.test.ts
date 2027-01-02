import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const library = join(import.meta.dir, "agent-run.sh");

const stagingRun = `import { appendFileSync, mkdirSync, rmdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
const [action, , dir] = process.argv.slice(2);
const calls = join(dir, "..", "calls");
if (action === "create") {
  mkdirSync(dir);
  writeFileSync(join(dir, "manifest.json"), JSON.stringify({ issue: "INFRA-1" }));
  appendFileSync(calls, "create\\n");
  process.exit(0);
}
try {
  mkdirSync(join(dir, ".lock"));
} catch {
  appendFileSync(calls, action + " refused\\n");
  process.exit(1);
}
try {
  appendFileSync(calls, action + "\\n");
  if (action === "start") {
    console.log("started");
    if (!process.env.CAPTURE_DIES) await new Promise(() => {});
  }
  if (action === "capture" && process.env.CAPTURE_DIES) process.kill(process.pid, "SIGKILL");
} finally {
  rmdirSync(join(dir, ".lock"));
}
`;

const run = `set -euo pipefail
root=$1 dir=$1/run spec=/dev/null
. "$2"
begin_run agent-run-test
`;

// runInRoot gives the run a fresh root with the stand-in and removes the root afterwards. It
// answers with the calls that the stand-in of staging-run.ts recorded, in their order.
async function runInRoot(start: (root: string) => Promise<void>): Promise<string[]> {
  const root = mkdtempSync(join(tmpdir(), "agent-run-"));
  try {
    mkdirSync(join(root, "scripts", "e2e"), { recursive: true });
    writeFileSync(join(root, "scripts", "e2e", "staging-run.ts"), stagingRun);
    writeFileSync(join(root, "run.sh"), run);
    await start(root);
    return readFileSync(join(root, "calls"), "utf8").trim().split("\n");
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

function stoppedDuringStart(signal: "SIGTERM" | "SIGINT" | "SIGHUP"): Promise<string[]> {
  return runInRoot(async (root) => {
    const child = Bun.spawn(["timeout", "120", "bash", join(root, "run.sh"), root, library], {
      stdout: "pipe",
      stderr: "ignore",
    });
    let said = "";
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
      said += chunk;
      if (said.includes("started\n")) break;
    }
    expect(said).toContain("started\n");
    child.kill(signal);
    await child.exited;
  });
}

for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
  for (const round of [1, 2, 3, 4]) {
    test(`a ${signal} to the run's process group while the issue's start holds the lock still captures and cleans up the issue (${round})`, async () => {
      expect(await stoppedDuringStart(signal)).toEqual(["create", "start", "capture", "cleanup"]);
    });
  }
}

test("a capture that is killed while it holds the lock still lets the clean-up run", async () => {
  const said = await runInRoot(async (root) => {
    const child = Bun.spawn(["bash", join(root, "run.sh"), root, library], {
      env: { ...process.env, CAPTURE_DIES: "yes" },
      stdout: "ignore",
      stderr: "ignore",
    });
    expect(await child.exited).toBe(0);
  });
  expect(said).toEqual(["create", "start", "capture", "cleanup"]);
});
