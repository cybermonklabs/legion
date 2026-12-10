import { execFileSync } from "node:child_process";
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { z } from "zod";
import {
  capturedIdentity,
  caseSchema,
  compareCapturedReport,
  equalEvidence,
  rawSchema,
  selectionSchema,
  summarySchema,
} from "../ci-target-results-compare";
import { proofRepository, runnerApiToken } from "./verification-results-actions";

interface Proof {
  dispatchUrl: string;
  githubUrl: string;
  asPerson(method: string, path: string, body?: Record<string, unknown>): Promise<unknown>;
  asSession(method: string, path: string, body?: Record<string, unknown>): Promise<unknown>;
  seedIssue(project: string, title: string, checks: string): Promise<string>;
  sql(statement: string): Promise<string>;
  resultsCommand(issue: string, head?: string): Promise<string>;
  refusal(
    method: string,
    path: string,
    body: Record<string, unknown>
  ): Promise<{ answer: string; error: string }>;
  runCase(name: string, body: () => Promise<string | undefined>): Promise<void>;
  publishPullRequest(payload: Record<string, string>, repository?: string): Promise<string>;
}
const stepSchema = z.object({
  id: z.string().optional(),
  name: z.string().optional(),
  run: z.string().optional(),
  uses: z.string().optional(),
  if: z.string().optional(),
  env: z.record(z.string(), z.string()).default({}),
});
const actionSchema = z.object({
  inputs: z.record(z.string(), z.object({ default: z.string().default("") })),
  runs: z.object({ steps: z.array(stepSchema) }),
});
const ciSchema = z.object({
  state: z.string(),
  commit: z.string(),
  target: z.string().optional(),
  test: z.string().optional(),
  execution: z.array(z.string()).optional(),
  selection_base: z.string().optional(),
  source_commit: z.string().optional(),
  line: z.string(),
  detail: z.string(),
});
const checksSchema = z.object({
  checks: z.array(
    z.object({
      block_id: z.string(),
      ci: ciSchema.optional(),
      pass_stands: z.object({ answer: z.string() }),
    })
  ),
});
const schemaSchema = z.object({
  version: z.number(),
  types: z.array(
    z.object({
      name: z.string(),
      attributes: z.record(
        z.string(),
        z.object({ creatable_since: z.number().optional() }).passthrough()
      ),
    })
  ),
});
const recordSchema = rawSchema.extend({
  tags: z
    .array(z.string())
    .nullable()
    .transform((tags) => tags ?? []),
  cases: z
    .array(caseSchema)
    .nullable()
    .transform((cases) => cases ?? []),
});
const snapshotSchema = selectionSchema.extend({ tested_tree: z.string() });
const selectorAttributes = ["ci_target", "ci_test", "ci_config"];

export async function runTargetProcessProof(proof: Proof): Promise<void> {
  const root = resolve(import.meta.dir, "../../..");
  const fixtures = process.env.CI_TARGET_FIXTURES;
  const binary = process.env.VERIFICATION_RESULTS_E2E_CI_REPORT ?? "";
  const parent = process.env.VERIFICATION_RESULTS_E2E_WORK;
  if (!fixtures || !binary || !parent)
    throw new Error(
      "target proof needs its captured source, built ci-report and proof-owned work directory"
    );
  const work = mkdtempSync(join(parent, "target-process-"));
  // Semantic cases use invented identities; captured head/tree/base identities stay unchanged.
  const source = "1".repeat(40);
  const base = "2".repeat(40);
  const terminal = "3".repeat(40);
  const action = actionSchema.parse(
    JSON.parse(
      execFileSync(
        "python3",
        ["-c", "import json,sys,yaml; print(json.dumps(yaml.safe_load(sys.stdin)))"],
        {
          input: readFileSync(join(root, ".github/actions/dispatch-results/action.yml")),
          encoding: "utf8",
        }
      )
    )
  );
  const fakes = join(work, "tools");
  mkdirSync(fakes);
  writeFileSync(
    join(fakes, "go"),
    `#!/bin/sh\nif [ "$#" = 4 ] && [ "$1" = build ] && [ "$2" = -o ] && [ "$4" = ./packages/envoy/cmd/ci-report ]; then\n  mkdir -p "$(dirname "$3")" && cp "$PROOF_CI_REPORT" "$3"\nelse\n  echo 'unexpected fixture go invocation' >&2; exit 97\nfi\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(fakes, "bun"),
    `#!/bin/sh\nif [ "$*" = 'install --frozen-lockfile' ]; then exit 0; fi\nexec "$PROOF_BUN" "$@"\n`,
    { mode: 0o755 }
  );
  // Git reads are limited to the same exact SHA/path fixtures seeded into fake GitHub.
  writeFileSync(
    join(fakes, "git"),
    `#!/usr/bin/env python3
import json,os,sys
args=sys.argv[1:]
with open(os.environ["PROOF_GIT_MATERIALIZATION"]) as source:
    materialized=json.load(source)
if len(args)==3 and args[:2]==["cat-file","-e"] and args[2].endswith("^{commit}"):
    sys.exit(0 if args[2][:-9] in materialized["commits"] else 1)
elif len(args)==2 and args[0]=="show":
    if args[1] not in materialized["files"]:
        sys.exit("absent proof SHA/path: "+args[1])
    sys.stdout.write(materialized["files"][args[1]])
else:
    sys.exit("unexpected proof git invocation: "+repr(args))
`,
    { mode: 0o755 }
  );
  let sequence = 0;
  const config = JSON.stringify({
    project: "TGT",
    url: proof.dispatchUrl,
    audience: proof.dispatchUrl,
    tailnet: Object.fromEntries(
      ["pull_request", "merge_group", "schedule", "pull_request_review"].map((event) => [
        event,
        { client_id: "fixture-client", audience: "fixture-tailnet" },
      ])
    ),
  });
  interface Invocation {
    directory?: string;
    selection?: string;
    head: string;
    tree?: string;
    base?: string;
    workflowSha?: string;
    workflowText?: string;
    event?: string;
    workflow?: string;
    conclusion?: string;
  }
  async function actionRun(
    input: Invocation
  ): Promise<{ log: string; joined: boolean; git: string }> {
    const number = ++sequence;
    const directory = join(work, `runner-${number}`);
    const home = join(directory, "home");
    mkdirSync(home, { recursive: true });
    symlinkSync(join(root, "packages"), join(directory, "packages"), "dir");
    const event = input.event ?? (input.selection ? "pull_request" : "schedule");
    const tree =
      input.tree ?? (input.selection ? number.toString(16).padStart(40, "0") : input.head);
    const workflow = input.workflow ?? ".github/workflows/ci.yaml";
    const jobWorkflow = input.selection
      ? ".github/workflows/ci.yaml"
      : ".github/workflows/ci-job-envoy-client.yaml";
    const workflowSha = input.workflowSha ?? source;
    const ref = event === "pull_request" ? `refs/pull/${number}/merge` : "refs/heads/main";
    // Captured invocations use their immutable source file; semantic rows use an explicit model.
    const workflowText =
      input.workflowText ??
      JSON.stringify({
        jobs: input.selection ? { changes: {} } : { "envoy-client-share": {} },
      });
    const run = {
      repository: proofRepository,
      workflow,
      jobWorkflowRef: `${proofRepository}/${jobWorkflow}@${ref}`,
      ref,
      sha: tree,
      headSha: input.head,
      eventName: event,
      baseRef: event === "pull_request" ? "main" : "",
      headRef: "",
      workflowSha,
      jobWorkflowSha: workflowSha,
      runId: 864200 + number,
      runAttempt: 1,
      checkRunId: 86420000 + number,
      checkRunName: input.selection ? "changes" : "envoy-client / envoy-client-share",
      conclusion: input.conclusion ?? "success",
    };
    const parents = input.base ? { [tree]: [input.base, input.head] } : {};
    const materialization = join(directory, "git-materialization.json");
    writeFileSync(
      materialization,
      JSON.stringify({
        commits: [input.head, workflowSha, tree],
        files: { [`${workflowSha}:${jobWorkflow}`]: workflowText },
      })
    );
    const seeded = await fetch(`${proof.githubUrl}/__proof/run`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        run,
        files: { [jobWorkflow]: workflowText },
        parents,
        compares: input.base ? [["main", input.base, "behind"]] : [],
      }),
    });
    if (!seeded.ok) throw new Error(`fixture run setup: ${seeded.status}`);
    const request = z
      .object({ requestUrl: z.string(), requestToken: z.string() })
      .parse(await seeded.json());
    const payload = join(directory, "event.json");
    writeFileSync(
      payload,
      JSON.stringify({
        repository: { full_name: proofRepository, default_branch: "main" },
        pull_request: { base: { ref: "main" } },
      })
    );
    const inputs: Record<string, string> = {
      config,
      "bazel-results": input.directory ?? "",
      "bazel-selection": input.selection ?? "",
      unit: "envoy-client",
    };
    const outputs: Record<string, string> = {};
    let combined = "";
    for (const [index, step] of action.runs.steps.entries()) {
      if (step.if) {
        if (outputs.join !== "true") continue;
        if (!step.if.startsWith("steps.plan.outputs.join == 'true'"))
          throw new Error("unsupported action step condition");
        if (step.if.includes("inputs.bazel-results") && !input.directory && !input.selection)
          continue;
      }
      if (step.uses) continue; // The installed Go/Bun and reachable loopback replace toolchain setup and the tailnet join only.
      if (!step.run) throw new Error("action shell step has no script");
      const id = step.id ?? `step-${index}`;
      const output = join(directory, `${id}.outputs`);
      writeFileSync(output, "");
      const script = join(directory, `${id}.sh`);
      writeFileSync(script, step.run);
      const env: Record<string, string> = {
        PATH: `${fakes}:${process.env.PATH ?? ""}`,
        HOME: home,
        TMPDIR: directory,
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_TERMINAL_PROMPT: "0",
        ...bunCacheOff,
        PROOF_CI_REPORT: binary,
        PROOF_BUN: process.execPath,
        PROOF_GIT_MATERIALIZATION: materialization,
        GITHUB_ACTIONS: "true",
        GITHUB_EVENT_NAME: event,
        GITHUB_REPOSITORY: proofRepository,
        GITHUB_EVENT_PATH: payload,
        GITHUB_WORKFLOW_REF: `${proofRepository}/${workflow}@${ref}`,
        GITHUB_API_URL: proof.githubUrl,
        GITHUB_WORKSPACE: directory,
        GITHUB_OUTPUT: output,
        RUNNER_TEMP: directory,
        ACTIONS_ID_TOKEN_REQUEST_URL: request.requestUrl,
        ACTIONS_ID_TOKEN_REQUEST_TOKEN: request.requestToken,
      };
      for (const [name, value] of Object.entries(step.env))
        env[name] = value.replace(/\$\{\{\s*([^}]*?)\s*\}\}/g, (_match, expression: string) => {
          if (expression.startsWith("inputs."))
            return inputs[expression.slice(7)] ?? action.inputs[expression.slice(7)]?.default ?? "";
          if (expression === "github.token") return runnerApiToken;
          if (expression === "steps.tailnet.outcome") return "success";
          throw new Error(`unsupported action environment expression ${expression}`);
        });
      const child = Bun.spawn(["bash", "--noprofile", "--norc", "-eo", "pipefail", script], {
        cwd: directory,
        env,
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      const masks = stdout
        .split("\n")
        .filter((line) => line.startsWith("::add-mask::"))
        .map((line) => line.slice(12));
      let safe = `${stdout
        .split("\n")
        .filter((line) => !line.startsWith("::add-mask::"))
        .join("\n")}\n${stderr}`;
      for (const secret of [request.requestToken, ...masks])
        if (secret) safe = safe.replaceAll(secret, "[masked]");
      safe = safe.replace(/eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/g, "[masked JWT]");
      writeFileSync(join(directory, `${id}.log`), safe);
      combined += safe;
      for (const line of readFileSync(output, "utf8").split("\n").filter(Boolean)) {
        const at = line.indexOf("=");
        if (at < 0) throw new Error("action wrote a malformed step output");
        outputs[line.slice(0, at)] = line.slice(at + 1);
      }
      if (code !== 0) throw new Error(`actual action ${id} exited ${code}: ${safe}`);
    }
    return { log: combined, joined: outputs.join === "true", git: materialization };
  }
  async function selectors(version: number): Promise<void> {
    await proof.sql(
      `update graph_nodes set attributes=jsonb_set(attributes,'{creatable_since}',to_jsonb(${version}::int)) where kind='attribute' and id in (${selectorAttributes.map((name) => `'check/${name}'`).join(",")}) and attributes->>'creatable_since' is distinct from '${version}'`
    );
    const deadline = Date.now() + 30_000;
    for (;;) {
      const schema = schemaSchema.parse(await proof.asSession("GET", "/api/v1/schema/blocks"));
      const check = schema.types.find((row) => row.name === "check");
      if (
        schema.version === 16 &&
        selectorAttributes.every((name) => check?.attributes[name]?.creatable_since === version)
      )
        return;
      if (Date.now() >= deadline)
        throw new Error(`served selector schema did not install creatable_since=${version}`);
      await Bun.sleep(50);
    }
  }
  function block(id: string, label: string, configuration?: string, test?: string): string {
    return `:::check{#${id} serves="dispatch://%KEY%/spec#b-r1" surface="api" ci_target="${label}"${configuration === undefined ? "" : ` ci_config="${configuration}"`}${test === undefined ? "" : ` ci_test="${test}"`} negative_control="Change the captured target evidence."}\nThe target's own result proves this check.\n:::\n`;
  }
  const publishedHeads = new Set<string>();
  async function headFor(issue: string, head: string): Promise<void> {
    const key = `${issue}/${head}`;
    if (publishedHeads.has(key)) return;
    const number = 8642 + publishedHeads.size;
    const now = new Date().toISOString();
    const url = `https://github.com/${proofRepository}/pull/${number}`;
    const pull = {
      number,
      html_url: url,
      state: "open",
      merged: false,
      title: `${issue} target proof`,
      body: `Proves ${issue}.`,
      updated_at: now,
      head: { sha: head, ref: `legion/${issue}`, repo: { full_name: proofRepository } },
      base: { ref: "main", repo: { full_name: proofRepository } },
    };
    const seeded = await fetch(`${proof.githubUrl}/__proof/pull`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ number, pull }),
    });
    if (!seeded.ok) throw new Error(`pull fixture setup: ${seeded.status}`);
    await proof.publishPullRequest(
      {
        action: "opened",
        base_ref: "main",
        body: pull.body,
        head_ref: pull.head.ref,
        head_repo: proofRepository,
        head_sha: head,
        kind: "pr",
        merged: "false",
        number: String(number),
        repo: proofRepository,
        title: pull.title,
        updated_at: now,
        url,
      },
      proofRepository
    );
    const deadline = Date.now() + 30_000;
    while (
      (await proof.sql(
        `select count(*) from pull_request_heads where repo='${proofRepository}' and number=${number} and issue_key='${issue}' and head_sha='${head}'`
      )) !== "1"
    ) {
      if (Date.now() >= deadline)
        throw new Error(`${issue}: pull-request head event did not settle`);
      await Bun.sleep(50);
    }
    publishedHeads.add(key);
  }
  async function outcome(
    issue: string,
    id: string,
    head: string,
    want: string,
    expected?: {
      execution?: string;
      base?: string;
      terminal?: string;
      test?: string;
      configuration?: string;
    }
  ): Promise<void> {
    await headFor(issue, head);
    const body = checksSchema.parse(
      await proof.asSession("GET", `/api/v1/issues/${issue}/results?at=${head}`)
    );
    const check = body.checks.find((row) => row.block_id === id);
    if (!check?.ci) throw new Error(`${id}: no derived CI answer`);
    equalEvidence(`${id} state`, check.ci.state, want);
    equalEvidence(`${id} head`, check.ci.commit, head);
    equalEvidence(`${id} pass stands`, check.pass_stands.answer === "yes", want === "pass");
    const printed = await proof.resultsCommand(issue, head);
    const verdictLine = printed.split("\n").find((line) => line.startsWith(`- ${id} (`));
    const verdict = want === "no_result" ? "no result" : want;
    if (
      !printed.includes(head) ||
      !printed.includes(check.ci.target ?? "") ||
      !verdictLine?.includes(`): ${verdict}${want === "no_result" ? ":" : " at "}`)
    )
      throw new Error(
        `${id}: real dispatch results omitted its head, target or ${want}: ${printed}`
      );
    if (expected?.test) equalEvidence(`${id} exact case`, check.ci.test, expected.test);
    if (want === "pass") {
      if (expected?.execution)
        equalEvidence(`${id} execution`, check.ci.execution, [expected.execution]);
      if (expected?.base)
        equalEvidence(`${id} immediate base`, check.ci.selection_base, expected.base);
      if (expected?.terminal)
        equalEvidence(`${id} terminal source`, check.ci.source_commit, expected.terminal);
      if (expected?.configuration && !printed.includes(`configuration ${expected.configuration}`))
        throw new Error(`${id}: CLI omitted exact configuration`);
    }
    console.log(`   ${id}: ${want} at ${head}; ${check.ci.detail}`);
  }
  let bundleNumber = 0;
  function bundle(
    label: string,
    {
      status = "PASSED",
      execution = "executed",
      flags = "",
      external = false,
    }: { status?: string; execution?: string; flags?: string; external?: boolean } = {}
  ): string {
    const path = join(work, `semantic-invocation-${++bundleNumber}`);
    mkdirSync(path);
    // Deliberate semantic inputs, not claimed to be captured cache/runner behavior.
    const id = {
      label,
      configuration: { id: "opaque-checksum-not-a-config-name" },
      run: 1,
      shard: 1,
      attempt: 1,
    };
    writeFileSync(
      join(path, "bep.json"),
      [
        {
          id: { targetConfigured: { label } },
          configured: { targetKind: "sh_test rule", tag: external ? ["external"] : [] },
        },
        {
          id: { testResult: id },
          testResult: {
            status,
            cachedLocally: execution === "reused-local",
            executionInfo: { cachedRemotely: execution === "reused-remote" },
          },
        },
        {
          id: { testSummary: { label, configuration: id.configuration } },
          testSummary: { overallStatus: status, runCount: 1, shardCount: 1, totalRunCount: 1 },
        },
      ]
        .map((row) => `${JSON.stringify(row)}\n`)
        .join("")
    );
    // The same declared-flags reader the Bazel wrapper/selector uses; names never come from the
    // opaque checksum, unit, check-run display name, directory, leg or shard.
    execFileSync(
      "bash",
      [
        join(root, ".github/scripts/bazel-target-capture.sh"),
        path,
        ...flags.split(/\s+/).filter(Boolean),
      ],
      {
        cwd: root,
        env: { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" },
        encoding: "utf8",
      }
    );
    return path;
  }
  async function selection(
    label: string,
    head: string,
    atBase: string,
    {
      configuration = "",
      selected = false,
      external = false,
    }: { configuration?: string; selected?: boolean; external?: boolean } = {}
  ): Promise<void> {
    const path = join(work, `semantic-selection-${++bundleNumber}.json`);
    const tree = (86420000 + bundleNumber).toString(16).padStart(40, "0");
    const snapshot = {
      commit: head,
      tested_tree: tree,
      base: atBase,
      configuration,
      universe: [{ label, tags: external ? ["external"] : [] }],
      reached: selected ? [label] : [],
      not_selected: selected ? [] : [label],
    };
    writeFileSync(path, JSON.stringify([snapshot]));
    await actionRun({ selection: path, head, tree, base: atBase });
  }
  await proof.asPerson("POST", "/api/v1/projects", { key: "TGT", name: "Target process proof" });
  await proof.asSession("PUT", "/api/v1/projects/TGT/default-repository", {
    repo: proofRepository,
  });
  try {
    await selectors(17);
    await selectors(16);
    const {
      head: capturedHead,
      tree: capturedTree,
      base: capturedBase,
    } = capturedIdentity(fixtures);
    const capture = join(work, "genuine-envoy-client");
    cpSync(join(fixtures, "envoy-client"), capture, { recursive: true });
    await proof.runCase("p1-genuine-target-report", async () => {
      const workflowText = readFileSync(join(fixtures, "workflow.yaml"), "utf8");
      const replay = await actionRun({
        directory: capture,
        head: capturedHead,
        tree: capturedTree,
        base: capturedBase,
        workflowSha: capturedTree,
        workflowText,
        event: "pull_request",
      });
      const gitEnvironment = {
        PATH: process.env.PATH ?? "",
        PROOF_GIT_MATERIALIZATION: replay.git,
      };
      const materialized = Bun.spawnSync(
        [join(fakes, "git"), "show", `${capturedTree}:.github/workflows/ci-job-envoy-client.yaml`],
        { env: gitEnvironment }
      );
      equalEvidence("materialized workflow read", materialized.exitCode, 0);
      equalEvidence(
        "workflow attributed to exact fixture SHA/path",
        materialized.stdout.toString(),
        workflowText
      );
      for (const args of [
        ["cat-file", "-e", `${"e".repeat(40)}^{commit}`],
        ["show", `${"e".repeat(40)}:.github/workflows/ci-job-envoy-client.yaml`],
        ["show", `${capturedTree}:missing-workflow.yaml`],
        ["fetch", "--quiet", "--no-tags", "--depth=1", "origin", capturedHead],
        ["rev-parse", "HEAD"],
      ]) {
        const missing = Bun.spawnSync([join(fakes, "git"), ...args], { env: gitEnvironment });
        if (missing.exitCode === 0)
          throw new Error(`materialization admitted absent identity ${args.join(" ")}`);
      }
      const stored = z
        .object({
          configuration: z.string(),
          records: z.array(recordSchema),
          summaries: z.array(summarySchema),
        })
        .parse(
          JSON.parse(
            await proof.sql(
              `select jsonb_build_object('configuration',min(h.bazel_configuration),'records',(select jsonb_agg(x) from ci_target_reports h2 join ci_target_rows r2 on r2.report_id=h2.id cross join lateral jsonb_array_elements(r2.records) x where h2.project_key='TGT' and h2.commit_sha='${capturedHead}'),'summaries',(select jsonb_agg(x) from ci_target_reports h2 join ci_target_rows r2 on r2.report_id=h2.id cross join lateral jsonb_array_elements(r2.summaries) x where h2.project_key='TGT' and h2.commit_sha='${capturedHead}')) from ci_target_reports h where h.project_key='TGT' and h.commit_sha='${capturedHead}'`
            )
          )
        );
      const unit = z
        .object({
          runs: z.array(
            z.object({
              steps: z.array(z.object({ command: z.string(), flags: z.array(z.string()) })),
            })
          ),
        })
        .parse(
          JSON.parse(readFileSync(join(fixtures, "graph/units.json"), "utf8"))["envoy-client"][
            "envoy-client"
          ]
        );
      const declared = unit.runs
        .flatMap((run) => run.steps)
        .filter((step) => step.command === "test");
      if (declared.length === 0) throw new Error("captured unit has no test invocation");
      for (const step of declared) equalEvidence("captured plain unit flags", step.flags, []);
      const started = z
        .array(
          z.object({
            started: z.object({ optionsDescription: z.string() }).optional(),
          })
        )
        .parse(
          readFileSync(join(capture, "bep.json"), "utf8")
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line))
        )
        .flatMap((event) => (event.started ? [event.started.optionsDescription] : []));
      equalEvidence(
        "captured BEP common configuration",
        started.flatMap((options) =>
          [...options.matchAll(/(?:^|\s)--config(?:=|\s+)(\S+)/g)].map((match) => match[1])
        ),
        ["ci"]
      );
      equalEvidence(
        "derived configuration metadata",
        JSON.parse(readFileSync(join(capture, "configs.json"), "utf8")),
        []
      );
      compareCapturedReport(stored, capture, join(fixtures, "graph/graph.jsonl"));
      console.log(
        `   genuine capture: ${stored.records.length} targets, ${stored.records.reduce((count, row) => count + row.cases.length, 0)} exact cases; external and untagged targets; declared plain flags`
      );
      return undefined;
    });
    await proof.runCase("p1-genuine-changes-selection-report", async () => {
      const selectionCapture = resolve(fixtures, "../recorded-selection");
      const replay = join(work, "captured-selector-replay");
      execFileSync(
        "python3",
        [
          join(root, "scripts/e2e/lib/verification-results-selection.py"),
          root,
          selectionCapture,
          replay,
        ],
        {
          cwd: root,
          env: { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" },
          encoding: "utf8",
        }
      );
      const path = join(replay, "selection.json");
      const snapshots = z.array(snapshotSchema).parse(JSON.parse(readFileSync(path, "utf8")));
      const oracle = z
        .array(snapshotSchema)
        .parse(JSON.parse(readFileSync(join(replay, "oracle.json"), "utf8")));
      equalEvidence(
        "selector observation against captured graph/reached oracle",
        snapshots,
        oracle
      );
      const first = oracle[0];
      const capturedSelectionHead = capturedIdentity(selectionCapture).head;
      await actionRun({
        selection: path,
        head: capturedSelectionHead,
        tree: first.tested_tree,
        base: first.base,
        workflowSha: first.tested_tree,
        workflowText: readFileSync(join(selectionCapture, "workflow.yaml"), "utf8"),
      });
      const stored = z
        .array(
          z.object({
            configuration: z.string(),
            base: z.string(),
            commit: z.string(),
            tested_tree: z.string(),
            universe: z.array(
              z.object({ label: z.string(), tags: z.array(z.string()), selected: z.boolean() })
            ),
          })
        )
        .parse(
          JSON.parse(
            await proof.sql(
              `select jsonb_agg(jsonb_build_object('commit',h.commit_sha,'tested_tree',h.header->>'tested_tree','configuration',h.bazel_configuration,'base',h.base_sha,'universe',(select jsonb_agg(jsonb_build_object('label',r.target,'tags',r.tags,'selected',r.selected) order by r.target) from ci_selection_rows r where r.report_id=h.id)) order by h.bazel_configuration) from ci_selection_reports h where project_key='TGT' and commit_sha='${capturedSelectionHead}'`
            )
          )
        );
      equalEvidence(
        "all selection configuration sets",
        stored.map((row) => row.configuration).sort(),
        oracle.map((row) => row.configuration).sort()
      );
      for (const expected of oracle) {
        const got = stored.find((row) => row.configuration === expected.configuration);
        if (!got)
          throw new Error(`stored selection omitted configuration ${expected.configuration}`);
        equalEvidence("captured selection head", got.commit, capturedSelectionHead);
        equalEvidence("captured selection tested tree", got.tested_tree, expected.tested_tree);
        equalEvidence("captured selection base", got.base, expected.base);
        equalEvidence(
          "captured universe/tags",
          got.universe
            .map(({ selected: _selected, ...row }) => row)
            .sort((a, b) => (a.label < b.label ? -1 : a.label > b.label ? 1 : 0)),
          expected.universe
        );
        equalEvidence(
          "captured reached",
          got.universe
            .filter((row) => row.selected)
            .map((row) => row.label)
            .sort(),
          expected.reached
        );
        equalEvidence(
          "captured explicit complement",
          got.universe
            .filter((row) => !row.selected)
            .map((row) => row.label)
            .sort(),
          expected.not_selected
        );
      }
      console.log(
        `   genuine reached/base/graph replay: ${snapshots.length} configuration snapshots, exact complements and external tags; not an original selection.json artifact`
      );
      return undefined;
    });
    await proof.runCase("p1-unadmitted-entry-event-sends-nothing", async () => {
      const before = await proof.sql(
        "select count(*) from ci_target_reports where project_key='TGT'"
      );
      const label = "//proof:unadmitted";
      const issue = await proof.seedIssue(
        "TGT",
        "Unadmitted invocation cannot prove a target",
        block("unadmitted", label)
      );
      const run = await actionRun({
        directory: bundle(label),
        head: source,
        event: "pull_request",
        workflow: ".github/workflows/docs-site.yaml",
      });
      equalEvidence("unadmitted action does not join or send", run.joined, false);
      if (
        !run.log.includes("event=pull_request") ||
        !run.log.includes("workflow=cybermonklabs/legion/.github/workflows/docs-site.yaml")
      )
        throw new Error("unadmitted action notice omitted event/workflow");
      equalEvidence(
        "unadmitted action persisted nothing",
        await proof.sql("select count(*) from ci_target_reports where project_key='TGT'"),
        before
      );
      await outcome(issue, "unadmitted", source, "no_result");
      return undefined;
    });
    const targetRows = [
      { id: "target-row-1-executed-pass", execution: "executed", want: "pass" },
      { id: "target-row-2-local-cache-pass", execution: "reused-local", want: "pass" },
      { id: "target-row-3-remote-cache-pass", execution: "reused-remote", want: "pass" },
      { id: "target-row-4-explicit-nonselection-base-pass", base: true, want: "pass" },
      { id: "target-row-5-base-has-no-pass", base: true, noReport: true, want: "no_result" },
      { id: "target-row-6-selected-without-report", base: true, selected: true, want: "no_result" },
      { id: "target-row-7-target-failed", status: "FAILED", want: "fail" },
      { id: "target-row-8-target-skipped", status: "SKIPPED", want: "no_result" },
      {
        id: "target-row-9-missing-named-case",
        genuine: true,
        test: "ThisCaseIsAbsentFromTheCapturedRunnerLog",
        want: "no_result",
      },
      {
        id: "target-row-10-external-reuse-and-base",
        external: true,
        execution: "reused-remote",
        want: "no_result",
      },
    ];
    for (const row of targetRows)
      await proof.runCase(row.id, async () => {
        const label = row.genuine ? "//packages/envoy-client:bun_test_long" : `//proof:${row.id}`;
        const head = row.genuine ? capturedHead : source;
        const issue = await proof.seedIssue(
          "TGT",
          row.id,
          block("target", label, undefined, row.test)
        );
        if (!row.genuine && !row.noReport)
          await actionRun({
            directory: bundle(label, row),
            head: row.base ? base : head,
          });
        if (row.base) await selection(label, head, base, row);
        await outcome(issue, "target", head, row.want, {
          execution: row.execution ?? "executed",
          base: row.base ? base : undefined,
          terminal: row.base ? base : head,
          test: row.test,
        });
        if (row.external) {
          await selection(label, terminal, base, { external: true });
          await actionRun({ directory: bundle(label, { external: true }), head: base });
          await outcome(issue, "target", terminal, "pass", {
            execution: "executed",
            base,
            terminal: base,
          });
          for (const execution of ["reused-local", "reused-remote"]) {
            const externalLabel = `//proof:external-${execution}`;
            const externalIssue = await proof.seedIssue(
              "TGT",
              `External ${execution}`,
              block("target", externalLabel)
            );
            await actionRun({
              directory: bundle(externalLabel, { execution, external: true }),
              head: source,
            });
            await outcome(externalIssue, "target", source, "no_result");
          }
        }
        return undefined;
      });
    await proof.runCase("target-row-11-legacy-job-only", async () => {
      // Reuse the admitted captured job's successful check run; a target label is never its job name.
      const issue = await proof.seedIssue(
        "TGT",
        "Legacy job check",
        `:::check{#legacy serves="dispatch://%KEY%/spec#b-r1" ci_check="envoy-client / envoy-client-share" negative_control="Fail the job."}\nThe legacy job check still reads its job.\n:::\n`
      );
      await headFor(issue, capturedHead);
      const read = checksSchema.parse(
        await proof.asSession("GET", `/api/v1/issues/${issue}/results?at=${capturedHead}`)
      );
      equalEvidence("legacy successful job verdict", read.checks[0]?.ci?.state, "pass");
      const printed = await proof.resultsCommand(issue, capturedHead);
      if (!printed.includes("envoy-client / envoy-client-share"))
        throw new Error("legacy CLI omitted the CI job");
      const refused = await proof.refusal("POST", `/api/v1/issues/${issue}/results`, {
        check: "legacy",
        role: "tester",
        verdict: "pass",
        commit: capturedHead,
      });
      equalEvidence("legacy manual result refusal", refused.answer, "409 CHECK_PROVED_BY_CI");
      return undefined;
    });
    await proof.runCase("configuration-producers-plain-race-natslive-race", async () => {
      const label = "//proof:declared-configurations";
      const configs = [
        ["--config=ci", ""],
        ["--config=ci --config=race", "race"],
        ["--config=race --config=natslive --config=ci", "natslive race"],
      ];
      for (const [flags, expected] of configs) {
        const directory = bundle(label, { flags });
        await actionRun({ directory, head: source });
        await selection(label, source, base, { configuration: expected });
      }
      const targets = await proof.sql(
        `select string_agg(bazel_configuration,',' order by bazel_configuration) from ci_target_reports h join ci_target_rows r on r.report_id=h.id where project_key='TGT' and r.target='${label}'`
      );
      equalEvidence(
        "persisted plain-report and declared target configuration sets",
        targets,
        ",natslive race,race"
      );
      const selections = await proof.sql(
        `select string_agg(bazel_configuration,',' order by bazel_configuration) from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id where project_key='TGT' and r.target='${label}'`
      );
      equalEvidence(
        "persisted declared selection configuration sets",
        selections,
        ",natslive race,race"
      );
      return undefined;
    });
    const configRows = [
      { id: "configuration-row-1-race-head-pass", flags: "--config=race", want: "pass" },
      { id: "configuration-row-2-plain-head-no-pass", want: "no_result" },
      {
        id: "configuration-row-3-plain-failure-dominates",
        flags: "--config=race",
        failure: true,
        want: "fail",
      },
      {
        id: "configuration-row-4-superset-no-pass",
        flags: "--config=race --config=natslive",
        want: "no_result",
      },
      {
        id: "configuration-row-5-race-base-pass",
        base: true,
        selection: "race",
        flags: "--config=race",
        want: "pass",
      },
      {
        id: "configuration-row-6-plain-first-base-no-pass",
        base: true,
        selection: "race",
        want: "no_result",
      },
      {
        id: "configuration-row-7-plain-link-no-pass",
        base: true,
        flags: "--config=race",
        want: "no_result",
      },
      {
        id: "configuration-row-8-two-race-links-pass",
        base: true,
        two: true,
        selection: "race",
        second: "race",
        flags: "--config=race",
        want: "pass",
      },
      {
        id: "configuration-row-9-two-links-plain-terminal-no-pass",
        base: true,
        two: true,
        selection: "race",
        second: "race",
        want: "no_result",
      },
      {
        id: "configuration-row-10-second-link-plain-no-pass",
        base: true,
        two: true,
        selection: "race",
        flags: "--config=race",
        want: "no_result",
      },
      { id: "configuration-row-11-no-selector-preserves-r1", noSelector: true, want: "pass" },
    ];
    for (const row of configRows)
      await proof.runCase(row.id, async () => {
        const label = `//proof:${row.id}`;
        const issue = await proof.seedIssue(
          "TGT",
          row.id,
          block("target", label, row.noSelector ? undefined : "race")
        );
        const reportHead = row.two ? terminal : row.base ? base : source;
        await actionRun({
          directory: bundle(label, row),
          head: reportHead,
        });
        if (row.failure)
          await actionRun({ directory: bundle(label, { status: "FAILED" }), head: source });
        if (row.base) await selection(label, source, base, { configuration: row.selection });
        if (row.two) await selection(label, base, terminal, { configuration: row.second });
        await outcome(issue, "target", source, row.want, {
          execution: "executed",
          base: row.base ? base : undefined,
          terminal: reportHead,
          configuration: row.noSelector ? undefined : "race",
        });
        return undefined;
      });
    await proof.runCase("configuration-row-12-reader-before-create-refusals", async () => {
      const readerIssue = await proof.seedIssue(
        "TGT",
        "Reader-only target document",
        block("target", "//proof:reader-only")
      );
      const malformed = await proof.seedIssue("TGT", "A plain issue for malformed selectors", "");
      const withoutTarget = await proof.refusal("POST", `/api/v1/issues/${malformed}/artifacts`, {
        name: "invalid.md",
        content: `:::check{#invalid ci_config="race" negative_control="Fail."}\nNo target.\n:::\n`,
      });
      equalEvidence(
        "configuration without target refusal",
        withoutTarget.answer,
        "400 INVALID_CI_CHECK"
      );
      if (!withoutTarget.error.includes("ci_target"))
        throw new Error("malformed configuration refusal did not name its missing target");
      const artifacts = z
        .array(z.object({ id: z.string(), name: z.string() }))
        .parse(await proof.asSession("GET", `/api/v1/issues/${readerIssue}/artifacts`));
      const artifact = artifacts.find((row) => row.name === "verification.md");
      if (!artifact) throw new Error("reader-only fixture lost its existing target document");
      const current = z
        .object({ token: z.string() })
        .parse(await proof.asSession("GET", `/api/v1/artifacts/${artifact.id}/text`));
      await selectors(17);
      const content = block("target", "//proof:reader-only", "race").replaceAll(
        "%KEY%",
        readerIssue
      );
      const refused = await proof.refusal("POST", `/api/v1/issues/${readerIssue}/artifacts`, {
        name: "verification.md",
        content,
        precondition: { document: current.token },
      });
      equalEvidence("reader-only configuration refusal", refused.answer, "400 INVALID_MARKDOWN");
      if (!refused.error.includes('"ci_config"'))
        throw new Error(`reader-only addition did not name ci_config: ${refused.error}`);
      return undefined;
    });
  } finally {
    await selectors(17);
    // Remove executable stand-ins; the shell keeps the remaining evidence only on failure.
    rmSync(fakes, { recursive: true, force: true });
  }
}
