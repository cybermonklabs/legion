// The actual shell steps of .github/actions/dispatch-results/action.yml, run for each action
// invocation of the target process proof (verification-results-targets.ts). Each invocation gets
// its own runner directory and HOME, a run seeded into the fake GitHub, and an explicit
// environment. Strict stand-ins replace only the runner's Go build, Bun install and Git checkout
// reads; the reporter binary, the Bun runtime and the HTTP calls the steps make are real.
import { execFileSync } from "node:child_process";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { z } from "zod";
import { proofRepository, runnerApiToken } from "./verification-results-actions";
import { type Proof, source } from "./verification-results-target-common";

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

/** A selection's two jobs of ci.yaml (.github/ci-notes/ci.md#the-selection-report-relay): the
 *  job whose token sends the snapshot, its run, attempt and check run, and the name GitHub gives
 *  that check run (sender, `selection-report` for the relay); and the check run the changes job
 *  wrote the snapshot in, as the fixture records it (producer), which Dispatch reads by its id. */
export interface Relay {
  runId: number;
  runAttempt: number;
  checkRunId: number;
  sender: string;
  producer: { checkRunId: number; runId: number; runAttempt: number; name: string };
}

/** Selection n's relay: ci.yaml's selection-report job and the changes job whose snapshot it
 *  sends, of one run at attempt 1, each with a check run of its own. */
export function relayOf(n: number): Relay {
  const runId = 964200 + n;
  return {
    runId,
    runAttempt: 1,
    checkRunId: 96420000 + n,
    sender: "selection-report",
    producer: { checkRunId: 97420000 + n, runId, runAttempt: 1, name: "changes" },
  };
}

/** The producer a snapshot names, in the words ci.yaml's changes job writes of itself
 *  (bazel/bazel-select.sh report-selection): its job id, its check run, run and attempt. */
export function producerWords(producer: Relay["producer"]): {
  job: string;
  check_run_id: number;
  run_id: number;
  run_attempt: number;
} {
  return {
    job: producer.name,
    check_run_id: producer.checkRunId,
    run_id: producer.runId,
    run_attempt: producer.runAttempt,
  };
}

interface Invocation {
  directory?: string;
  selection?: string;
  /** A selection's jobs; every selection report is sent by one. */
  relay?: Relay;
  head: string;
  tree?: string;
  base?: string;
  workflowSha?: string;
  workflowText?: string;
  event?: string;
  workflow?: string;
  conclusion?: string;
  /** Dispatch is to refuse the write: the report step's failure, which the action's own
   *  annotation names, ends the invocation as `refused` rather than as an error. */
  refused?: boolean;
}
export interface ActionResult {
  log: string;
  joined: boolean;
  git: string;
  /** The report step failed on a write Dispatch refused, as `refused` asked. */
  refused: boolean;
}
export type ActionRun = (input: Invocation) => Promise<ActionResult>;

/** What every invocation of one proof run reads: its action, stand-ins and runner config. */
interface ActionSetup {
  proof: Proof;
  root: string;
  work: string;
  fakes: string;
  binary: string;
  action: z.infer<typeof actionSchema>;
  config: string;
}

/** Parses the action, writes its tool stand-ins into `<work>/tools`, and answers that directory
 *  and the runner of one numbered invocation each. */
export function prepareAction(
  proof: Proof,
  root: string,
  work: string,
  binary: string
): { fakes: string; actionRun: ActionRun } {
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
  writeToolStandIns(fakes);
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
  const setup: ActionSetup = { proof, root, work, fakes, binary, action, config };
  return { fakes, actionRun: (input) => runAction(setup, ++sequence, input) };
}

function writeToolStandIns(fakes: string): void {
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
}

async function runAction(
  setup: ActionSetup,
  number: number,
  input: Invocation
): Promise<ActionResult> {
  const { proof, root, work, fakes, binary, action, config } = setup;
  const directory = join(work, `runner-${number}`);
  const home = join(directory, "home");
  mkdirSync(home, { recursive: true });
  symlinkSync(join(root, "packages"), join(directory, "packages"), "dir");
  const event = input.event ?? (input.selection ? "pull_request" : "schedule");
  const tree = input.tree ?? (input.selection ? number.toString(16).padStart(40, "0") : input.head);
  const workflow = input.workflow ?? ".github/workflows/ci.yaml";
  const jobWorkflow = input.selection
    ? ".github/workflows/ci.yaml"
    : ".github/workflows/ci-job-envoy-client.yaml";
  const workflowSha = input.workflowSha ?? source;
  const ref = event === "pull_request" ? `refs/pull/${number}/merge` : "refs/heads/main";
  const relay = input.relay;
  if (input.selection && relay === undefined)
    throw new Error("a selection report is sent by its relay");
  // Captured invocations use their immutable source file; semantic rows use an explicit model,
  // in which a selection's relay, its producer and lint, another job of ci.yaml, are jobs.
  const workflowText =
    input.workflowText ??
    JSON.stringify({
      jobs: input.selection
        ? { changes: {}, "selection-report": {}, lint: {} }
        : { "envoy-client-share": {} },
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
    runId: relay?.runId ?? 864200 + number,
    runAttempt: relay?.runAttempt ?? 1,
    checkRunId: relay?.checkRunId ?? 86420000 + number,
    checkRunName: relay?.sender ?? "envoy-client / envoy-client-share",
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
  if (relay !== undefined) {
    // The changes job's check run the snapshot names, as GitHub records it: the fixture answers
    // its job, run and attempt from this record alone.
    const { producer } = relay;
    const recorded = await fetch(`${proof.githubUrl}/__proof/run`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        run: {
          ...run,
          runId: producer.runId,
          runAttempt: producer.runAttempt,
          checkRunId: producer.checkRunId,
          checkRunName: producer.name,
        },
        files: {},
      }),
    });
    if (!recorded.ok) throw new Error(`fixture producer setup: ${recorded.status}`);
    await recorded.body?.cancel();
  }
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
      // The calling report step's own timeout-minutes, which a target report step and the
      // selection relay's report step set, and from which both Bazel modes count the reporter's
      // total deadline.
      STEP_TIMEOUT_MINUTES: "5",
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
    if (code !== 0 && input.refused && id === "report")
      return { log: combined, joined: true, git: materialization, refused: true };
    if (code !== 0) throw new Error(`actual action ${id} exited ${code}: ${safe}`);
  }
  return { log: combined, joined: outputs.join === "true", git: materialization, refused: false };
}
