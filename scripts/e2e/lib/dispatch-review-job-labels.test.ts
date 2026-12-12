import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const root = join(import.meta.dir, "..", "..", "..");
const scratch = temporaryDirectories("dispatch-review-job-labels");
const host = hostGate({ programs: ["bash"] });
const bash = hostTool("bash") ?? "bash";
const image = `example.invalid/worker@sha256:${"0".repeat(64)}`;
const commit = "0123456789abcdef0123456789abcdef01234567";
const fixed = "fedcba9876543210fedcba9876543210fedcba98";
const rule =
  "a lower-case letter first, a lower-case letter or a digit last, and only lower-case letters, digits, _ and - between, at most 63 characters";
const extraLabel = { "example.invalid/purpose": "trial.V1" };
const annotations = { "example.invalid/check": "labels" };
const selector = { "example.invalid/compute-class": "build" };
const kubectl = `#!${process.execPath}
const { appendFileSync, readFileSync, writeFileSync } = require("node:fs");
const args = process.argv.slice(2);
appendFileSync(process.env.CALLS, JSON.stringify(args) + "\\n");
if (args.includes("auth") && args.includes("can-i")) {
  console.log("no");
} else if (args[0] === "create" && args.includes("--dry-run=client")) {
  const manifest = Bun.YAML.parse(readFileSync(args[args.indexOf("-f") + 1], "utf8"));
  writeFileSync(process.env.MANIFEST, JSON.stringify(manifest));
} else {
  console.error("unexpected kubectl call: " + JSON.stringify(args));
  process.exit(1);
}
`;

interface Harness {
  script: string;
  args: readonly string[];
  runLabel: string;
}

interface Metadata {
  labels: Record<string, string>;
  annotations: Record<string, string>;
}

interface Job {
  kind: string;
  metadata: Metadata;
  spec: { template: { metadata: Metadata; spec: { nodeSelector: Record<string, string> } } };
}

const harnesses: readonly Harness[] = [
  {
    script: "dispatch-spec-job.sh",
    args: [
      "--spec",
      "packages/dispatch/e2e/example.e2e.ts",
      "--commit",
      commit,
      "--storage-class",
      "build-scratch",
    ],
    runLabel: "dispatch-spec-run",
  },
  {
    script: "review-clone-refs-job.sh",
    args: ["--harness", commit, "--build", commit, "--build", fixed, "--fixed", fixed],
    runLabel: "review-clone-refs-run",
  },
];

function run(
  harness: Harness,
  labels: readonly string[],
  env: Record<string, string | undefined> = {},
  dryRun = false
) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "kubectl"), kubectl, { mode: 0o755 });
  const calls = join(dir, "calls.jsonl");
  const manifest = join(dir, "job.json");
  writeFileSync(calls, "");
  const result = Bun.spawnSync(
    [
      bash,
      join(root, "scripts", "e2e", harness.script),
      "--image",
      image,
      "--namespace",
      "demo",
      "--node-selector",
      "example.invalid/compute-class=build",
      "--out",
      "gs://example-bucket/labels",
      "--label",
      "example.invalid/purpose=trial.V1",
      "--annotation",
      "example.invalid/check=labels",
      ...harness.args,
      ...labels.flatMap((label) => ["--label", label]),
      ...(dryRun ? ["--dry-run"] : []),
    ],
    {
      cwd: root,
      env: {
        PATH: `${bin}:${process.env.PATH ?? ""}`,
        HOME: dir,
        TMPDIR: dir,
        BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
        CALLS: calls,
        MANIFEST: manifest,
        ...env,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  return {
    exitCode: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    error: result.stderr.toString().split("\n")[0],
    calls: readFileSync(calls, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as string[]),
    job: existsSync(manifest) ? (JSON.parse(readFileSync(manifest, "utf8")) as Job) : undefined,
  };
}

for (const harness of harnesses) {
  host.describe(harness.script, () => {
    for (const row of [
      {
        name: "missing owner",
        labels: [],
        env: { LEGION_PROJECT: "acme" },
        input: "--label owner=<login>",
      },
      { name: "missing project", labels: ["owner=alice"], env: {}, input: "--label project=<key>" },
      {
        name: "empty project environment",
        labels: ["owner=alice"],
        env: { LEGION_PROJECT: "" },
        input: "--label project=<key>",
      },
    ]) {
      host.test(`refuses ${row.name} before cluster access`, () => {
        const result = run(harness, row.labels, row.env);
        expect({ exitCode: result.exitCode, calls: result.calls }).toEqual({
          exitCode: 2,
          calls: [],
        });
        expect(result.error).toContain(row.input);
        expect(result.error).toContain(rule);
      });
    }

    for (const value of [
      "",
      "Sami.J",
      "sjawhar-",
      "alice_",
      "1alice",
      "alice.one",
      "a".repeat(64),
    ]) {
      for (const key of ["owner", "project"]) {
        host.test(`refuses --label ${key}=${value} without rewriting or cluster access`, () => {
          const labels =
            key === "owner"
              ? [`owner=${value}`, "project=acme"]
              : ["owner=alice", `project=${value}`];
          const result = run(harness, labels, { LEGION_PROJECT: "globex" });
          expect({ exitCode: result.exitCode, calls: result.calls }).toEqual({
            exitCode: 2,
            calls: [],
          });
          expect(result.error).toContain(`--label ${key}=${value}`);
          expect(result.error).toContain(rule);
        });
      }
      host.test(`refuses LEGION_PROJECT=${value} before cluster access`, () => {
        const result = run(harness, ["owner=alice"], { LEGION_PROJECT: value });
        expect({ exitCode: result.exitCode, calls: result.calls }).toEqual({
          exitCode: 2,
          calls: [],
        });
        expect(result.error).toContain(value ? `LEGION_PROJECT=${value}` : "--label project=<key>");
        expect(result.error).toContain(rule);
      });
    }

    for (const [owner, project] of [
      ["alice", "acme"],
      ["a", "b"],
      ["alice_2-team", "acme_3-team"],
      ["a".repeat(63), "b".repeat(63)],
    ]) {
      host.test(`renders explicit ${owner}/${project} before a different LEGION_PROJECT`, () => {
        const result = run(
          harness,
          [`owner=${owner}`, `project=${project}`],
          { LEGION_PROJECT: "globex" },
          true
        );
        expect({
          exitCode: result.exitCode,
          error: result.exitCode === 0 ? "" : result.out,
        }).toEqual({ exitCode: 0, error: "" });
        expect(result.job?.kind).toBe("Job");
        expect(result.job?.metadata.labels).toEqual({
          ...extraLabel,
          owner,
          project,
          [harness.runLabel]: expect.any(String),
        });
        expect(result.job?.spec.template.metadata.labels).toEqual({
          ...extraLabel,
          owner,
          project,
        });
        expect(result.job?.metadata.annotations).toEqual(annotations);
        expect(result.job?.spec.template.metadata.annotations).toEqual(annotations);
        expect(result.job?.spec.template.spec.nodeSelector).toEqual(selector);
        expect(result.calls).toEqual([
          ["-n", "demo", "auth", "can-i", "create", "jobs"],
          ["create", "--dry-run=client", "-f", expect.any(String)],
        ]);
      });
    }

    host.test("renders LEGION_PROJECT on the Job and its pod template", () => {
      const result = run(harness, ["owner=alice"], { LEGION_PROJECT: "acme" }, true);
      expect({ exitCode: result.exitCode, error: result.exitCode === 0 ? "" : result.out }).toEqual(
        { exitCode: 0, error: "" }
      );
      expect(result.job?.metadata.labels).toMatchObject({ owner: "alice", project: "acme" });
      expect(result.job?.spec.template.metadata.labels).toEqual({
        ...extraLabel,
        owner: "alice",
        project: "acme",
      });
    });

    host.test("an explicit project ignores an invalid LEGION_PROJECT", () => {
      const result = run(
        harness,
        ["owner=alice", "project=acme"],
        { LEGION_PROJECT: "Invalid.Project" },
        true
      );
      expect({ exitCode: result.exitCode, error: result.exitCode === 0 ? "" : result.out }).toEqual(
        { exitCode: 0, error: "" }
      );
      expect(result.job?.metadata.labels.project).toBe("acme");
      expect(result.job?.spec.template.metadata.labels.project).toBe("acme");
    });

    for (const key of ["owner", "project"]) {
      host.test(`preserves duplicate ${key} label refusal`, () => {
        const result = run(harness, ["owner=alice", "project=acme", `${key}=other`]);
        expect({ exitCode: result.exitCode, calls: result.calls }).toEqual({
          exitCode: 2,
          calls: [],
        });
        expect(result.error).toContain(`the label ${key} is given twice`);
      });
    }
  });
}
