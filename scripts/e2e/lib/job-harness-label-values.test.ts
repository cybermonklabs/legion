import { describe, expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const root = join(import.meta.dir, "..", "..", "..");
const makeDirectory = temporaryDirectories("job-harness-label-values");
const image = `example.invalid/x@sha256:${"0".repeat(64)}`;
const kubectl = `#!/usr/bin/env bash
echo "kubectl $*" >>"$CALLS"
case " $* " in
  *" auth can-i "*) echo no ;;
  *" --dry-run=client "*) f=; prev=; for a; do [ "$prev" = -f ] && f=$a; prev=$a; done; cp "$f" "$MANIFEST"; "${process.execPath}" -e 'process.stdout.write(JSON.stringify(Bun.YAML.parse(require("node:fs").readFileSync(process.argv[1], "utf8"))))' "$f" ;;
  *) exit 1 ;;
esac
`;

function run(script: string, args: readonly string[], env: Record<string, string>) {
  const dir = makeDirectory();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), kubectl);
  chmodSync(join(bin, "kubectl"), 0o755);
  writeFileSync(
    join(bin, "go"),
    "#!/bin/sh\n[ \"$*\" = 'run ./internal/runtime/sandbox/rolegitconfig' ] || exit 1\nprintf 'GIT_CONFIG_COUNT=0\\n'\n"
  );
  chmodSync(join(bin, "go"), 0o755);
  writeFileSync(join(bin, "crane"), "#!/bin/sh\nexit 1\n");
  chmodSync(join(bin, "crane"), 0o755);
  const calls = join(dir, "calls");
  writeFileSync(calls, "");
  const manifest = join(dir, "manifest.yaml");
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
        MANIFEST: manifest,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return {
    exitCode: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    manifest: existsSync(manifest)
      ? (Bun.YAML.parse(readFileSync(manifest, "utf8")) as {
          metadata: { labels: Record<string, string> };
          spec: { template: { metadata: { labels: Record<string, string> } } };
        })
      : undefined,
    creates: readFileSync(calls, "utf8")
      .split("\n")
      .filter((line) => / create( |$)/.test(line)),
  };
}

interface Case {
  script: string;
  args: readonly string[];
  env: Record<string, string>;
  input: string;
}

const leakGuard = "leak-guard-image-job.sh";
const scratch = ["--storage-class", "build-scratch"];
const cases: readonly Case[] = [
  {
    script: leakGuard,
    args: ["--owner", "alice-"],
    env: { LEGION_PROJECT: "acme" },
    input: "--owner alice-",
  },
  {
    script: leakGuard,
    args: ["--owner", "alice_"],
    env: { LEGION_PROJECT: "acme" },
    input: "--owner alice_",
  },
  {
    script: leakGuard,
    args: ["--owner", "alice", "--project", "acme-"],
    env: {},
    input: "--project acme-",
  },
  {
    script: leakGuard,
    args: ["--owner", "alice"],
    env: { LEGION_PROJECT: "acme_" },
    input: "LEGION_PROJECT=acme_",
  },
  ...["pack-memory-job.sh", "repository-cache-burst-job.sh"].flatMap((script): Case[] => [
    {
      script,
      args: [...scratch, "--label", "owner=alice-"],
      env: { LEGION_PROJECT: "acme" },
      input: "--label owner=alice-",
    },
    {
      script,
      args: [...scratch, "--label", "owner=alice", "--label", "project=acme_"],
      env: {},
      input: "--label project=acme_",
    },
    {
      script,
      args: [...scratch, "--label", "owner=alice"],
      env: { LEGION_PROJECT: "acme-" },
      input: "LEGION_PROJECT=acme-",
    },
  ]),
];

describe("the Job harnesses refuse an owner or a project that ends in - or _ before any create", () => {
  for (const { script, args, env, input } of cases) {
    test(`${script} ${args.join(" ")} ${JSON.stringify(env)}`, () => {
      const { exitCode, out, creates } = run(script, args, env);
      expect({ exitCode, creates }).toEqual({ exitCode: 2, creates: [] });
      expect(out.split("\n").find((line) => line.includes(input))).toContain(
        "breaks the rule of a label value:"
      );
    });
  }
});

for (const script of [leakGuard, "pack-memory-job.sh", "repository-cache-burst-job.sh"]) {
  test(`${script} writes explicit project before LEGION_PROJECT on the Job and its template`, () => {
    const args =
      script === leakGuard
        ? ["--owner", "alice", "--project", "acme"]
        : [...scratch, "--label", "owner=alice", "--label", "project=acme"];
    const { exitCode, manifest, out } = run(script, args, { LEGION_PROJECT: "globex" });
    expect({ exitCode, error: exitCode === 0 ? "" : out }).toEqual({ exitCode: 0, error: "" });
    expect(manifest?.metadata.labels).toMatchObject({ owner: "alice", project: "acme" });
    expect(manifest?.spec.template.metadata.labels).toMatchObject({
      owner: "alice",
      project: "acme",
    });
  });
}
