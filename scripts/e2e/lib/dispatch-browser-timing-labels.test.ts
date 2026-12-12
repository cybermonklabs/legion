import { expect } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

const root = join(import.meta.dir, "../../..");
const scratch = temporaryDirectories("browser-timing-labels");
const tools = ["bash", "git", "jq", "curl", "tar", "sha256sum", "node"];
const { test } = hostGate({ programs: tools });
const programs = Object.fromEntries(tools.map((name) => [name, hostTool(name)]));

async function fixture() {
  const dir = scratch();
  const repo = join(dir, "repo");
  const here = join(repo, "scripts/e2e/dispatch-browser-timing");
  const bin = join(dir, "bin");
  mkdirSync(here, { recursive: true });
  mkdirSync(bin);
  for (const name of [
    "drive.sh",
    "gcs.sh",
    "common.sh",
    "job-build.sh",
    "job-browser.sh",
    "job-build.json",
    "job-browser.json",
  ]) {
    copyFileSync(join(root, "scripts/e2e/dispatch-browser-timing", name), join(here, name));
  }
  mkdirSync(join(repo, "packages/dispatch/e2e"), { recursive: true });
  for (const name of ["selection-in-view-cost.e2e.ts", "block-places.e2e.ts", "big-document.ts"]) {
    writeFileSync(join(repo, "packages/dispatch/e2e", name), "");
  }
  mkdirSync(join(repo, ".github/workflows"), { recursive: true });
  writeFileSync(
    join(repo, ".github/workflows/dispatch-browser.yaml"),
    `jobs:\n  alone:\n    container:\n      image: ghcr.io/cybermonklabs/legion/ci@sha256:${"0".repeat(64)}\n`
  );
  const git = await gitBinary(dir);
  for (const name of ["bash", "jq", "tar", "sha256sum", "node"]) {
    const program = programs[name];
    if (program === null || program === undefined) throw new Error(`missing ${name}`);
    symlinkSync(program, join(bin, name));
  }
  symlinkSync(git, join(bin, "git"));
  const env = {
    ...versionControlEnvironment(join(dir, "home")),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    TMPDIR: dir,
    KUBECONFIG: join(dir, "kubeconfig"),
    LEGION_PROJECT: "globex",
    OWNER: "carol",
    PROJECT: "globex",
    EXTERNAL_CALLS: join(dir, "calls"),
    CAPTURE: dir,
  };
  const gitRun = (...args: string[]) => {
    const result = Bun.spawnSync([git, ...args], {
      cwd: repo,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) throw new Error(`git ${args[0]}: ${result.stderr.toString()}`);
    return result.stdout.toString().trim();
  };
  gitRun("init", "-q", "-b", "main");
  gitRun("add", ".");
  gitRun(
    "-c",
    "user.name=Fixture",
    "-c",
    "user.email=fixture@example.com",
    "commit",
    "-qm",
    "fixture"
  );
  const commit = gitRun("rev-parse", "HEAD");
  writeFileSync(
    join(bin, "kubectl"),
    `#!/bin/bash
printf 'kubectl %s\\n' "$*" >> "$EXTERNAL_CALLS"
[ "$*" = '-n example create --dry-run=server -o name -f -' ] || exit 1
manifest=$(cat)
container=$(printf '%s' "$manifest" | jq -r '.spec.template.spec.containers[0].name')
printf '%s\\n' "$manifest" > "$CAPTURE/$container.json"
if [ "$container" = build ]; then printf 'job.batch/example-build\\n'; exit 0; fi
printf 'fixture stops after both dry runs\\n' >&2
exit 1
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "curl"),
    '#!/bin/sh\nprintf "curl %s\\n" "$*" >> "$EXTERNAL_CALLS"\nexit 1\n',
    {
      mode: 0o755,
    }
  );
  const run = (site: unknown) => {
    const path = join(dir, "site.json");
    writeFileSync(path, JSON.stringify(site));
    writeFileSync(env.EXTERNAL_CALLS, "");
    return Bun.spawnSync(
      [
        "bash",
        join(here, "drive.sh"),
        "--site",
        path,
        "--out",
        join(dir, "out"),
        "--fixed",
        commit,
        "--base",
        commit,
      ],
      { cwd: repo, env, stdout: "pipe", stderr: "pipe" }
    );
  };
  return { dir, env, run };
}

function site() {
  return {
    namespace: "example",
    bucket: "example-bucket",
    input_prefix: "in/acme/timing/",
    output_prefix: "out/acme/timing/",
    name_prefix: "example-",
    build_job: {
      metadata: {
        labels: { owner: "alice", project: "acme", queue: "build" },
        annotations: { note: "build" },
      },
      spec: {
        template: {
          metadata: {
            labels: { owner: "outdated", project: "outdated", role: "build" },
            annotations: { size: "large" },
          },
          spec: { nodeSelector: { "example.org/class": "build" } },
        },
      },
    },
    browser_job: {
      metadata: {
        labels: { owner: "bob", project: "widgets", queue: "browser" },
        annotations: { note: "browser" },
      },
      spec: {
        template: {
          metadata: { labels: { role: "browser" }, annotations: { size: "fixed" } },
          spec: { nodeSelector: { "example.org/class": "browser" } },
        },
      },
    },
  };
}

for (const job of ["build_job", "browser_job"] as const) {
  for (const key of ["owner", "project"] as const) {
    test(`timing refuses missing or invalid ${job} ${key} labels before external calls`, async () => {
      const { env, run } = await fixture();
      for (const value of [
        undefined,
        null,
        "",
        "Sami.J",
        "sjawhar-",
        "alice_",
        "1alice",
        "alice\n",
        "a".repeat(64),
        7,
        true,
        ["alice"],
      ]) {
        const settings = site();
        const labels: Record<string, unknown> = settings[job].metadata.labels;
        labels[key] = value;
        const result = run(settings);
        expect({ value, exitCode: result.exitCode }).toEqual({ value, exitCode: 2 });
        expect(result.stderr.toString()).toContain(`${job}.metadata.labels.${key}`);
        expect(result.stderr.toString()).toContain("63 characters");
        expect(readFileSync(env.EXTERNAL_CALLS, "utf8")).toBe("");
      }
    });
  }
}

test("timing renders both Jobs and templates from site labels without environment fallback", async () => {
  const { dir, env, run } = await fixture();
  const result = run(site());
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("fixture stops after both dry runs");
  expect(readFileSync(env.EXTERNAL_CALLS, "utf8").trim().split("\n")).toEqual([
    "kubectl -n example create --dry-run=server -o name -f -",
    "kubectl -n example create --dry-run=server -o name -f -",
  ]);
  for (const [name, owner, project, size] of [
    ["build", "alice", "acme", "large"],
    ["cases", "bob", "widgets", "fixed"],
  ]) {
    const role = name === "build" ? "build" : "browser";
    const manifest = JSON.parse(readFileSync(join(dir, `${name}.json`), "utf8"));
    expect(manifest.metadata).toMatchObject({
      namespace: "example",
      generateName: `example-${role}-`,
      labels: { owner, project, queue: role },
      annotations: { note: role },
    });
    expect(manifest.spec.template.metadata).toEqual({
      labels: { owner, project, role },
      annotations: { size },
    });
    expect(manifest.spec.template.spec.nodeSelector).toEqual({ "example.org/class": role });
    expect(manifest.spec.template.spec.containers[0].resources).toMatchObject(
      name === "build"
        ? { requests: { cpu: "7200m", memory: "16Gi" }, limits: { cpu: "10", memory: "16Gi" } }
        : { requests: { cpu: "2", memory: "8Gi" }, limits: { cpu: "2", memory: "8Gi" } }
    );
  }
});

test("timing permits one-character and 63-character labels unchanged", async () => {
  const { dir, run } = await fixture();
  const settings = site();
  const maximumLabel = `a-${"b".repeat(60)}9`;
  settings.build_job.metadata.labels.owner = "a";
  settings.build_job.metadata.labels.project = maximumLabel;
  settings.browser_job.metadata.labels.owner = maximumLabel;
  settings.browser_job.metadata.labels.project = "b";
  const result = run(settings);
  expect(result.exitCode).toBe(2);
  expect(result.stderr.toString()).toContain("fixture stops after both dry runs");
  for (const [name, owner, project] of [
    ["build", "a", maximumLabel],
    ["cases", maximumLabel, "b"],
  ]) {
    const manifest = JSON.parse(readFileSync(join(dir, `${name}.json`), "utf8"));
    expect(manifest.metadata.labels).toMatchObject({ owner, project });
    expect(manifest.spec.template.metadata.labels).toMatchObject({ owner, project });
  }
});
