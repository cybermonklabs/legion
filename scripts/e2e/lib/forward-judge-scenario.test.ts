import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { BlockSchema } from "../../../packages/proof-editor/src/block-schema";
import { createHeadlessProof } from "../../../packages/proof-editor/src/lib-headless";

const scratch = temporaryDirectories("forward-judge-scenario");
const scenario = join(import.meta.dir, "forward-judge-scenario.sh");
const driver = join(import.meta.dir, "../forward-judge.sh");
const evidenceReader = join(import.meta.dir, "forward-judge-evidence.py");
const issue = "SNFIXTURE1-1";
const repo = "example/widgets";
const head = "a".repeat(40);
const merge = "b".repeat(40);
const pull = { repository: repo, number: 2, repository_id: 3, pull_id: 4 };
const marker = "unexpected-health-label";

function run(version: number, defect: string, commitPullId?: number) {
  const dir = scratch();
  const plan = (number: number) => ({ issue, artifact_id: "plan-document", number });
  writeFileSync(join(dir, "initial-plan.json"), JSON.stringify(plan(1)));
  writeFileSync(
    join(dir, "workflow.json"),
    JSON.stringify({
      issue,
      plan: {
        issue,
        artifact_id: "plan-document",
        source: "owner",
        version,
        tasks: [
          {
            role: "implementer",
            fixes_defect: defect,
            text: `Fix ${marker} in runs/${issue}/diagnostic.sh so it prints component ok.`,
          },
        ],
      },
      attempts: [
        {
          id: "worker",
          definition: { id: "work", role: "implementer" },
          report: { issue, commit: head, pull_request: pull },
        },
        {
          id: "merger",
          definition: { role: "merger" },
          decision: "pass",
          report: {
            id: "merger-receipt",
            issue,
            commit: head,
            status: "accepted",
            launch: 1,
            session: "merger-session",
            summary: `Observed ${marker}`,
            pull_request: {
              repository: repo,
              number: pull.number,
              pull_id: commitPullId,
              merge_commit: merge,
            },
          },
          launches: [
            {
              number: 1,
              session: "merger-session",
              ended_at: "2000-01-01T00:00:03Z",
              placement: {
                revision: head,
                repository: repo,
                repository_id: pull.repository_id,
                pull_request: pull.number,
                pull_id: pull.pull_id,
              },
            },
          ],
        },
      ],
      defects: [{ attempt: "worker", receipt: "merger-receipt" }],
      failure_rounds: [],
      pull_requests: [{ ...pull, head, merge, base: "main", protected: true, state: "merged" }],
    })
  );
  return Bun.spawnSync([
    "bash",
    "-c",
    `set -eu -o pipefail
. "$1"
run_dir=$2 issue=$3 repo=$4
proof_base=main
work=$run_dir
root=$run_dir
dispatch_get_v2() { cat "$run_dir/workflow.json"; }
bun() { printf '[]\\n'; }
forward_judge_received passing-merger`,
    "test",
    scenario,
    dir,
    issue,
    repo,
  ]);
}

test("the driver refuses a merger receipt that conflicts with its confirmed pull ID", () => {
  expect(run(2, "merger-receipt", 5).exitCode).toBe(1);
});

test("the passing-merger driver waits beyond its initial plan", () => {
  expect(run(1, "merger-receipt").exitCode).toBe(1);
});

test("the passing-merger driver waits for the named defect's receipt", () => {
  expect(run(2, "other-receipt").exitCode).toBe(1);
});

test("the passing-merger driver sees the next plan with the original defect receipt", () => {
  expect(run(2, "merger-receipt").exitCode).toBe(0);
});

test("composition needs all four observations from the same signed serving build", () => {
  const dir = scratch();
  const single = join(dir, "single-node");
  const controls = join(single, "controls");
  const staging = join(dir, "staging");
  const before = join(staging, "snapshots/before-review");
  const end = join(staging, "snapshots/end");
  const write = (path: string, value: unknown) => writeFileSync(path, JSON.stringify(value));
  const read = (path: string) => JSON.parse(readFileSync(path, "utf8"));
  expect(
    Bun.spawnSync(["python3", "-B", evidenceReader, "controls", head, controls]).exitCode
  ).toBe(0);
  for (const name of ["retro", "passing-merger", "required-check-refusal"]) {
    const snapshot = join(single, "runs", name, "snapshots/end");
    mkdirSync(snapshot, { recursive: true });
    cpSync(join(controls, "baseline", name), snapshot, { recursive: true });
  }
  const fixture = join(controls, "baseline", "review-wait");
  cpSync(fixture, end, {
    recursive: true,
    filter: (path) => path !== join(fixture, "before-review"),
  });
  cpSync(join(fixture, "before-review"), before, { recursive: true });
  const principals = read(join(before, "review-principals.json"));
  write(join(staging, "manifest.json"), {
    captured: true,
    issue,
    title: "[staging-run review-wait fixture]",
    target: {
      mode: "staging",
      repo,
      baseBranch: principals.base,
      review: { repositoryId: principals.repository_id, rulesetId: principals.ruleset },
    },
    reviewPull: {
      number: principals.number,
      id: principals.pull_id,
      head,
      waitId: "merger-wait",
      mergerSession: "session-merger",
    },
  });
  const source = { sha: head, verification: { verified: true, reason: "valid" } };
  write(join(single, "source-verification.json"), source);
  const digest = "d".repeat(64);
  const binaries = Object.fromEntries(
    [
      "legion",
      "legiond",
      "envoy-dispatch",
      "envoy-listener",
      "dev-oidc-issuer",
      "loopbackhost",
    ].map((name) => [name, digest])
  );
  const stamps = Object.entries(binaries).map(
    ([name, sha]) => `${name}: sha256 ${sha}, stamped ${head} modified=false`
  );
  writeFileSync(join(single, "build-info.txt"), [`source: ${head}`, ...stamps].join("\n"));
  writeFileSync(join(single, "listener-image.txt"), `sha256:${digest} ${head} ${digest}\n`);
  write(join(single, "kit-provenance.json"), {
    commit: head,
    archive: { uri: "gs://example/kit#1", sha256: digest },
    binaries,
    plugins: { "pi-legion.tgz": digest, "pi-envoy.tgz": digest },
  });
  const summary = Bun.spawnSync(["python3", "-B", evidenceReader, "summarize", head, single]);
  expect(summary.exitCode).toBe(0);
  expect(JSON.parse(summary.stdout.toString())).toMatchObject({
    kind: "single-node-observations",
    cases: expect.arrayContaining([
      {
        case: "review-wait",
        terminal_event: "unobserved",
        failed_assertions: ["pending-staged-review"],
      },
    ]),
  });
  const output = join(dir, "combined.json");
  const compose = () => Bun.spawnSync(["bash", driver, "--compose", head, single, staging, output]);
  const components = Object.fromEntries(
    ["daemon", "worker", "dispatch", "envoy"].map((name) => [
      name,
      {
        commit: head,
        workload_uid: `${name}-workload`,
        image: `${name}@sha256:${"e".repeat(64)}`,
      },
    ])
  );
  const build = { source_verification: source, components };
  const controllerPath = join(end, "controller-receipts.json");
  const endReceipts = read(controllerPath);
  write(join(before, "controller-receipts.json"), { serving_build: build });
  expect(compose().stderr.toString()).toContain("serving_build");
  write(controllerPath, {
    ...endReceipts,
    serving_build: { ...build, source_verification: { ...source, sha: merge } },
  });
  expect(compose().stderr.toString()).toContain("same signed subject");
  write(controllerPath, { ...endReceipts, serving_build: build });
  const combined = compose();
  expect(combined.stderr.toString()).toBe("");
  expect(combined.exitCode).toBe(0);
  expect(read(output)).toMatchObject({ kind: "live-observations", subject_commit: head });
  expect(
    read(output).cases.map((result: { failed_assertions: string[] }) => result.failed_assertions)
  ).toEqual([[], [], [], []]);
});

test("the review fixture round-trips and keeps test and acceptance ahead of merging", async () => {
  const output = join(scratch(), "fixture");
  const run = Bun.spawnSync(["bash", driver, "--review-fixture", output], {
    env: { ...process.env, STAGING_RUN_BASE_BRANCH: "review-gate/base" },
  });
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  const spec = readFileSync(join(output, "spec.md"), "utf8");
  expect(spec).toContain("intentional review fixture base");
  expect(spec).toContain("review-gate/base");
  const plan = readFileSync(join(output, "plan.md"), "utf8");
  expect(plan).toContain("into the fixture base branch `review-gate/base`");
  expect(plan).toContain('attests="dispatch://{{ISSUE}}/artifact/plan-md#b-work" role="tester"');
  expect(plan).toContain(
    'needs="dispatch://{{ISSUE}}/artifact/plan-md#b-health-test" role="acceptance"'
  );
  expect(plan).not.toContain('role="reviewer"');
  expect(plan).not.toContain('workspace="worktree"');
  const manifest = join(
    import.meta.dir,
    "../../../packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"
  );
  const blockSchema: BlockSchema = JSON.parse(readFileSync(manifest, "utf8"));
  const proof = await createHeadlessProof({ blockSchema });
  for (const file of ["spec.md", "plan.md", "verification.md"]) {
    const markup = readFileSync(join(output, file), "utf8").replaceAll("{{ISSUE}}", issue);
    expect(proof.serializeMarkdown(proof.parseMarkdown(markup))).toBe(markup);
  }
});
