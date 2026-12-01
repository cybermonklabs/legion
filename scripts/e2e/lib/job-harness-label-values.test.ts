import { describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// The three Job harnesses of scripts/e2e (leak-guard-image-job.sh, pack-memory-job.sh and
// repository-cache-burst-job.sh) write the labels owner and project on their Job and on its pod
// template. A value that is no label value is refused before any kubectl create, by the input
// that gave it: a label value ends in a letter or a digit (INFRA-7081's spec, Design, "The
// inputs": ^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$), so the server would refuse alice- or alice_ only
// at the create. Each harness runs here as a reader runs it, from the repository's root, with
// --dry-run and a kubectl first on PATH that records each call, answers `auth can-i` with no and
// creates nothing.
const root = join(import.meta.dir, "..", "..", "..");
const makeDirectory = temporaryDirectories("job-harness-label-values");
const image = `example.invalid/x@sha256:${"0".repeat(64)}`;
const kubectl = `#!/usr/bin/env bash
echo "kubectl $*" >>"$CALLS"
case " $* " in
  *" auth can-i "*) echo no ;;
  *" --dry-run=client "*) f=; prev=; for a; do [ "$prev" = -f ] && f=$a; prev=$a; done; [ -n "$f" ] && cat "$f" ;;
  *) exit 1 ;;
esac
`;

function run(script: string, args: readonly string[], env: Record<string, string>) {
  const dir = makeDirectory();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), kubectl);
  chmodSync(join(bin, "kubectl"), 0o755);
  const calls = join(dir, "calls");
  writeFileSync(calls, "");
  const result = Bun.spawnSync(
    [
      "bash",
      join("scripts", "e2e", script),
      "--image",
      image,
      "--node-selector",
      "cloud.google.com/compute-class=build",
      "--namespace",
      "demo",
      "--dry-run",
      ...args,
    ],
    {
      cwd: root,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        HOME: dir,
        TMPDIR: dir,
        CALLS: calls,
        ...env,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return {
    exitCode: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    creates: readFileSync(calls, "utf8")
      .split("\n")
      .filter((line) => / create( |$)/.test(line)),
  };
}

interface Case {
  script: string;
  args: readonly string[];
  env: Record<string, string>;
}

const leakGuard = "leak-guard-image-job.sh";
const scratch = ["--storage-class", "build-scratch"];
const cases: readonly Case[] = [
  { script: leakGuard, args: ["--owner", "alice-"], env: { LEGION_PROJECT: "acme" } },
  { script: leakGuard, args: ["--owner", "alice_"], env: { LEGION_PROJECT: "acme" } },
  { script: leakGuard, args: ["--owner", "alice", "--project", "acme-"], env: {} },
  { script: leakGuard, args: ["--owner", "alice"], env: { LEGION_PROJECT: "acme_" } },
  ...["pack-memory-job.sh", "repository-cache-burst-job.sh"].flatMap((script): Case[] => [
    { script, args: [...scratch, "--label", "owner=alice-"], env: { LEGION_PROJECT: "acme" } },
    { script, args: [...scratch, "--label", "owner=alice", "--label", "project=acme_"], env: {} },
    { script, args: [...scratch, "--label", "owner=alice"], env: { LEGION_PROJECT: "acme-" } },
  ]),
];

describe("the Job harnesses refuse an owner or a project that ends in - or _ before any create", () => {
  for (const { script, args, env } of cases) {
    test(`${script} ${args.join(" ")} ${JSON.stringify(env)}`, () => {
      const { exitCode, out, creates } = run(script, args, env);
      expect({ exitCode, creates }).toEqual({ exitCode: 2, creates: [] });
      expect(out).toContain("label value");
    });
  }
});
