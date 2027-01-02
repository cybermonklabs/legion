import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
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
    await new Promise(() => {});
  }
} finally {
  rmdirSync(join(dir, ".lock"));
}
`;

const run = `set -euo pipefail
root=$1 dir=$1/run spec=/dev/null
. "$2"
begin_run agent-run-test
`;

async function stoppedDuringStart(signal: "SIGTERM" | "SIGINT" | "SIGHUP"): Promise<string[]> {
  const root = mkdtempSync(join(tmpdir(), "agent-run-"));
  mkdirSync(join(root, "scripts", "e2e"), { recursive: true });
  writeFileSync(join(root, "scripts", "e2e", "staging-run.ts"), stagingRun);
  writeFileSync(join(root, "run.sh"), run);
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
  return readFileSync(join(root, "calls"), "utf8").trim().split("\n");
}

for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
  for (const round of [1, 2, 3, 4]) {
    test(`a ${signal} to the run's process group while the issue's start holds the lock still captures and cleans up the issue (${round})`, async () => {
      expect(await stoppedDuringStart(signal)).toEqual(["create", "start", "capture", "cleanup"]);
    });
  }
}
