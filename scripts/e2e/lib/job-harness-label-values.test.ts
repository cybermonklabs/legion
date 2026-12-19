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
    // The refusal's own line: refuse() prints the usage after it, which names every input.
    error: result.stderr.toString().split("\n")[0] ?? "",
    manifest: existsSync(manifest)
      ? (Bun.YAML.parse(readFileSync(manifest, "utf8")) as {
          metadata: { labels: Record<string, string> };
          spec: { template: { metadata: { labels: Record<string, string> } } };
        })
      : undefined,
    calls: readFileSync(calls, "utf8").split("\n").filter(Boolean),
  };
}

interface Harness {
  script: string;
  base: readonly string[];
  owner: (value: string) => string[];
  project: (value: string) => string[];
}

const label = (key: string) => (value: string) => ["--label", `${key}=${value}`];
const scratch = ["--storage-class", "build-scratch"];
const harnesses: readonly Harness[] = [
  {
    script: "leak-guard-image-job.sh",
    base: [],
    owner: (value) => ["--owner", value],
    project: (value) => ["--project", value],
  },
  ...["pack-memory-job.sh", "repository-cache-burst-job.sh"].map((script) => ({
    script,
    base: scratch,
    owner: label("owner"),
    project: label("project"),
  })),
];

interface Inputs {
  owner?: string;
  project?: string;
  env: Record<string, string>;
}

function args(harness: Harness, { owner, project }: Inputs) {
  return [
    ...harness.base,
    ...(owner === undefined ? [] : harness.owner(owner)),
    ...(project === undefined ? [] : harness.project(project)),
  ];
}

type Refusal = Inputs & { name: string; names: "owner" | "project" | "LEGION_PROJECT" };
const refusals: readonly Refusal[] = [
  { name: "a missing owner", project: "acme", env: { LEGION_PROJECT: "acme" }, names: "owner" },
  {
    name: "a missing project with LEGION_PROJECT unset",
    owner: "alice",
    env: {},
    names: "project",
  },
  {
    name: "an owner ending in -",
    owner: "alice-",
    env: { LEGION_PROJECT: "acme" },
    names: "owner",
  },
  {
    name: "an owner ending in _",
    owner: "alice_",
    env: { LEGION_PROJECT: "acme" },
    names: "owner",
  },
  { name: "a project ending in -", owner: "alice", project: "acme-", env: {}, names: "project" },
  { name: "a project ending in _", owner: "alice", project: "acme_", env: {}, names: "project" },
  {
    name: "a LEGION_PROJECT ending in _ with no project input",
    owner: "alice",
    env: { LEGION_PROJECT: "acme_" },
    names: "LEGION_PROJECT",
  },
];

const renders: readonly (Inputs & { name: string; want: string })[] = [
  {
    name: "the explicit project before LEGION_PROJECT",
    owner: "alice",
    project: "acme",
    env: { LEGION_PROJECT: "globex" },
    want: "acme",
  },
  {
    name: "LEGION_PROJECT where no project is given",
    owner: "alice",
    env: { LEGION_PROJECT: "globex" },
    want: "globex",
  },
];

for (const harness of harnesses) {
  describe(harness.script, () => {
    for (const row of refusals) {
      test(`refuses ${row.name} before any kubectl call`, () => {
        const { exitCode, error, manifest, calls } = run(
          harness.script,
          args(harness, row),
          row.env
        );
        expect({ exitCode, calls, manifest }).toEqual({
          exitCode: 2,
          calls: [],
          manifest: undefined,
        });
        const value = row.names === "LEGION_PROJECT" ? row.env.LEGION_PROJECT : row[row.names];
        if (value === undefined) {
          expect(error).toContain(
            harness[row.names === "LEGION_PROJECT" ? "project" : row.names]("").join(" ")
          );
        } else {
          const input =
            row.names === "LEGION_PROJECT"
              ? `LEGION_PROJECT=${value}`
              : harness[row.names](value).join(" ");
          expect(error).toContain(input);
          expect(error).toContain("breaks the rule of a label value");
        }
      });
    }
    for (const row of renders) {
      test(`writes ${row.name} on the Job and its template`, () => {
        const { exitCode, out, manifest } = run(harness.script, args(harness, row), row.env);
        expect({ exitCode, error: exitCode === 0 ? "" : out }).toEqual({ exitCode: 0, error: "" });
        const labels = { owner: row.owner, project: row.want };
        expect(manifest?.metadata.labels).toMatchObject(labels);
        expect(manifest?.spec.template.metadata.labels).toMatchObject(labels);
      });
    }
  });
}
