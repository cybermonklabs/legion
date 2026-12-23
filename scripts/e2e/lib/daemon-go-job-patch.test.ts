import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";

const root = join(import.meta.dir, "..", "..", "..");
const jobSpec = readFileSync(join(root, "scripts", "e2e", "daemon-go-job.yaml"), "utf8");
const bash = hostTool("bash");
const gate = hostGate({ programs: ["bash", "git"] });
const scratch = temporaryDirectory("daemon-go-job-patch");

// Run the line from the Job spec so this test catches a regression in the command the Job actually runs.
function patchApplyLine(): string {
  const lines = jobSpec
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => /^git apply\b.*\s\/scratch\/change\.patch$/.test(line));
  expect(lines).toHaveLength(1);
  return lines[0] as string;
}

gate.describe("daemon-go-job.yaml's --patch step", () => {
  gate.test("leaves no file the patch deletes in the index that git ls-files reads", async () => {
    if (bash === null) throw new Error("bash is not on this host");
    const git = await gitBinary(scratch);
    const bin = join(scratch, "bin");
    mkdirSync(bin);
    symlinkSync(git, join(bin, "git"));
    const env = {
      ...versionControlEnvironment(join(scratch, "home")),
      PATH: `${bin}:${process.env["PATH"] ?? ""}`,
      GIT_AUTHOR_NAME: "Legion Test",
      GIT_AUTHOR_EMAIL: "legion-test@example.invalid",
      GIT_COMMITTER_NAME: "Legion Test",
      GIT_COMMITTER_EMAIL: "legion-test@example.invalid",
    };

    const repo = join(scratch, "repo");
    await runTool(git, scratch, env, ["init", "-q", repo]);
    writeFileSync(join(repo, "kept.go"), "package kept\n");
    writeFileSync(join(repo, "deleted.go"), "package deleted\n");
    await runTool(git, repo, env, ["add", "kept.go", "deleted.go"]);
    await runTool(git, repo, env, ["commit", "-q", "-m", "base"]);

    await runTool(git, repo, env, ["rm", "-q", "deleted.go"]);
    const patch = join(scratch, "change.patch");
    writeFileSync(patch, `${await runTool(git, repo, env, ["diff", "--cached", "HEAD"])}\n`);
    await runTool(git, repo, env, ["reset", "-q", "--hard", "HEAD"]);

    const line = patchApplyLine().replace("/scratch/change.patch", '"$1"');
    await runTool(bash, repo, env, ["-euo", "pipefail", "-c", line, "bash", patch]);

    expect(existsSync(join(repo, "deleted.go"))).toBe(false);
    expect((await runTool(git, repo, env, ["ls-files"])).split("\n").filter(Boolean)).toEqual([
      "kept.go",
    ]);
  });
});
