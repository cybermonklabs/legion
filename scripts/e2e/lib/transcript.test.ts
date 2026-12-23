import { beforeAll, describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const helper = join(import.meta.dir, "transcript.sh");
const dir = temporaryDirectory("transcript-test");
const pass = "stand-in e2e: PASS";
const diagnostic = "stand-in e2e: a diagnostic on standard error";
const teeHost = hostGate({ programs: ["tee"] });
const realTee = hostTool("tee");

const entry = `set -euo pipefail
. "$1"
transcript_to "$2"
echo "$3"
echo "$4" >&2
`;

function spawnEntry(
  script: string,
  file: string,
  first: string,
  second: string,
  env = process.env
) {
  const result = Bun.spawnSync(["bash", "-c", script, "run", helper, file, first, second], {
    env,
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

function run(file: string) {
  return spawnEntry(entry, file, pass, diagnostic);
}

describe("transcript_to", () => {
  teeHost.test(
    "a file it can open takes the run's every line from both streams, which still reach the reader, exit 0",
    () => {
      const file = join(dir, "transcript.log");
      const { code, stdout, stderr } = run(file);
      expect(readFileSync(file, "utf8")).toBe(`${pass}\n${diagnostic}\n`);
      expect(stdout).toBe(`${pass}\n${diagnostic}\n`);
      expect(stderr).not.toContain(diagnostic);
      expect(code).toBe(0);
    }
  );
});

const slowTee = join(dir, "slow-tee");
const partPass = "stand-in part two e2e: PASS";
const verdict = "stand-in e2e: FAIL at key-leak";

function nestedRun(file: string, close: boolean) {
  const script = `set -euo pipefail
. "$1"
(
  transcript_to "$2"
  echo "$3"${close ? "\n  transcript_close" : ""}
)
echo "$4"
`;
  return spawnEntry(script, file, partPass, verdict, {
    ...process.env,
    PATH: `${slowTee}:${process.env.PATH ?? ""}`,
  });
}

teeHost.describe("transcript_close", () => {
  beforeAll(() => {
    if (teeHost.missing) return;
    mkdirSync(slowTee);
    writeFileSync(
      join(slowTee, "tee"),
      `#!/bin/sh\nsleep 1\nexec ${JSON.stringify(realTee)} "$@"\n`
    );
    chmodSync(join(slowTee, "tee"), 0o755);
  });

  test("left out, the subshell's line reaches the reader after the parent's, so the output's last line is the subshell's", () => {
    const file = join(dir, "without-close.log");
    const run = nestedRun(file, false);
    expect(run.stdout).toBe(`${verdict}\n${partPass}\n`);
    expect(readFileSync(file, "utf8")).toBe(`${partPass}\n`);
    expect(run.code).toBe(0);
  });

  test("called after the subshell's last line, it holds the subshell until its tee wrote that line, and the parent's line is the last", () => {
    const file = join(dir, "with-close.log");
    const run = nestedRun(file, true);
    expect(run.stdout).toBe(`${partPass}\n${verdict}\n`);
    expect(readFileSync(file, "utf8")).toBe(`${partPass}\n`);
    expect(run.code).toBe(0);
  });
});
