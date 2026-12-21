import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
import type { ActionsRun } from "../../../packages/envoy-client/test/fake-github-actions";
import { reportRepository, runnerApiToken } from "./verification-results-actions";

const targetRows = [
  ["target-row-1-executed-pass", "pass", "PASSED", "executed"],
  ["target-row-2-local-cache-pass", "pass", "PASSED", "reused-local"],
  ["target-row-3-remote-cache-pass", "pass", "PASSED", "reused-remote"],
  ["target-row-7-target-failed", "fail", "FAILED", "executed"],
  ["target-row-8-target-skipped", "no_result", "SKIPPED", "executed"],
  ["target-row-9-missing-named-case", "no_result", "PASSED", "executed"],
  ["target-row-10-external-reuse", "no_result", "PASSED", "reused-remote"],
] as const;
type ExpectedSelectionState = "not_selected" | "no_result";
type SelectionSend =
  | { fault: "none"; refusal: null }
  | { fault: "wrong-sender" | "wrong-producer"; refusal: "CHECK_NOT_THIS_JOBS" }
  | { fault: "wrong-run" | "wrong-attempt"; refusal: "CHECK_RUN_NOT_THE_RUNS" };

const selectionRows = [
  {
    name: "target-row-not-selected-reads-not-due",
    selected: false,
    state: "not_selected",
    sends: [{ fault: "none", refusal: null }],
  },
  {
    name: "target-row-6-selected-without-report",
    selected: true,
    state: "no_result",
    sends: [{ fault: "none", refusal: null }],
  },
  {
    name: "relay-row-1-targets-snapshot-stored",
    selected: false,
    state: "not_selected",
    verifyProducer: true,
    sends: [{ fault: "none", refusal: null }],
  },
  {
    name: "relay-row-2-another-job-of-ci-yaml-refused",
    selected: false,
    state: "no_result",
    sends: [{ fault: "wrong-sender", refusal: "CHECK_NOT_THIS_JOBS" }],
  },
  {
    name: "relay-row-3-another-run-or-attempt-refused",
    selected: false,
    state: "no_result",
    sends: [
      { fault: "wrong-run", refusal: "CHECK_RUN_NOT_THE_RUNS" },
      { fault: "wrong-attempt", refusal: "CHECK_RUN_NOT_THE_RUNS" },
    ],
  },
  {
    name: "relay-row-4-another-named-job-refused",
    selected: false,
    state: "no_result",
    sends: [{ fault: "wrong-producer", refusal: "CHECK_NOT_THIS_JOBS" }],
  },
] as const satisfies readonly {
  name: string;
  selected: boolean;
  state: ExpectedSelectionState;
  verifyProducer?: boolean;
  sends: readonly [SelectionSend, ...SelectionSend[]];
}[];
export const targetCaseNames = [
  ...targetRows.map(([name]) => name),
  ...selectionRows.map(({ name }) => name),
] as const;

type Case = (typeof targetCaseNames)[number];
type Sender = Omit<ActionsRun, "repository" | "workflow" | "jobWorkflowRef" | "baseRef" | "forged">;

function selectionActors(fault: SelectionSend["fault"], relay: Sender, producer: Sender) {
  switch (fault) {
    case "none":
      return { relay, producer };
    case "wrong-sender":
      return { relay: { ...relay, checkRunName: "lint" }, producer };
    case "wrong-run":
      return { relay, producer: { ...producer, runId: relay.runId + 1000 } };
    case "wrong-attempt":
      return {
        relay,
        producer: { ...producer, checkRunId: producer.checkRunId + 1, runAttempt: 2 },
      };
    case "wrong-producer":
      return { relay, producer: { ...producer, checkRunName: "lint" } };
    default:
      throw new Error(`Unknown selection case fault: ${fault}`);
  }
}
interface Proof {
  dispatchUrl: string;
  githubUrl: string;
  work: string;
  runCase(name: Case, body: () => Promise<undefined>): Promise<void>;
  asPerson(method: string, path: string, body?: Record<string, unknown>): Promise<unknown>;
  seedIssue(project: string, title: string, checks: string): Promise<string>;
  publishPullRequest(payload: Record<string, string>): Promise<string>;
  awaitSQL(statement: string, holds: (value: string) => boolean): Promise<string>;
  sql(statement: string): Promise<string>;
  check(issue: string): Promise<{ ci?: { state: string; ci_case?: string; execution?: string[] } }>;
  readReports(commit: string, target: string): Promise<unknown>;
}

const checkout = resolve(import.meta.dir, "../../..");
const actionDir = join(checkout, ".github/actions/dispatch-results");
const stepShape = z.object({
  id: z.string().optional(),
  run: z.string().optional(),
  env: z.record(z.string(), z.string()).default({}),
});
const requestShape = z.object({ requestUrl: z.string(), requestToken: z.string() });
const storedLine = z.object({ outcome: z.literal("reported"), result_id: z.string().min(1) });
const reportList = z.object({
  reports: z.array(z.object({ run_id: z.number(), unit: z.string() })),
});

function checkEqual<T>(got: T, want: T, what: string): void {
  if (got !== want)
    throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

async function seedRun(proof: Proof, run: Sender) {
  const answer = await fetch(`${proof.githubUrl}/__proof/run`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(run),
  });
  if (!answer.ok) throw new Error(`fake GitHub could not seed run ${run.runId}: ${answer.status}`);
  return requestShape.parse(await answer.json());
}

function actionSteps() {
  const action = z
    .object({ runs: z.object({ steps: z.array(stepShape) }) })
    .parse(Bun.YAML.parse(readFileSync(join(actionDir, "action.yml"), "utf8")));
  return ["plan", "report"].map((id) => {
    const step = action.runs.steps.find((s) => s.id === id);
    if (!step?.run) throw new Error(`dispatch-results action has no ${id} shell step`);
    return { ...step, run: step.run, id };
  });
}

async function runAction(
  proof: Proof,
  run: Sender,
  input: { bundle?: string; selection?: string }
) {
  const request = await seedRun(proof, run);
  const work = mkdtempSync(join(proof.work, "report-runner-"));
  const eventFile = join(work, "event.json");
  writeFileSync(
    eventFile,
    JSON.stringify({
      repository: { default_branch: "main" },
      pull_request: {
        base: { ref: "main" },
        draft: false,
        head: { sha: run.headSha, repo: { full_name: reportRepository } },
      },
    })
  );
  const inputs: Record<string, string> = {
    config: JSON.stringify({ project: "TGT", url: proof.dispatchUrl, audience: proof.dispatchUrl }),
    unit: "target-tests",
    "bazel-results": input.bundle ?? "",
    "bazel-selection": input.selection ?? "",
    "join-tailnet": "false",
    report: "",
    outcomes: "",
  };
  const outputs: Record<string, string> = {};
  let code = 0;
  let log = "";
  for (const step of actionSteps()) {
    if (step.id === "report" && outputs.join !== "true")
      throw new Error(`report was not planned: ${log}`);
    const output = join(work, `${step.id}.outputs`);
    writeFileSync(output, "");
    const env: Record<string, string> = {
      PATH: process.env.PATH ?? "",
      HOME: process.env.HOME ?? work,
      GITHUB_ACTIONS: "true",
      GITHUB_EVENT_NAME: run.eventName ?? "pull_request",
      GITHUB_REF: run.ref,
      GITHUB_REPOSITORY: reportRepository,
      GITHUB_EVENT_PATH: eventFile,
      GITHUB_API_URL: proof.githubUrl,
      GITHUB_WORKSPACE: checkout,
      GITHUB_ACTION_PATH: actionDir,
      GITHUB_OUTPUT: output,
      GITHUB_WORKFLOW_REF: `${reportRepository}/.github/workflows/ci.yaml@${run.ref}`,
      RUNNER_TEMP: work,
      STEP_TIMEOUT_MINUTES: "5",
      SELECTION_DOWNLOAD_OUTCOME: "success",
      ACTIONS_ID_TOKEN_REQUEST_URL: request.requestUrl,
      ACTIONS_ID_TOKEN_REQUEST_TOKEN: request.requestToken,
    };
    for (const [name, text] of Object.entries(step.env)) {
      env[name] = text.replace(/\$\{\{\s*([^}]*?)\s*\}\}/g, (_match, expression: string) => {
        if (expression.startsWith("inputs.")) return inputs[expression.slice(7)] ?? "";
        if (expression === "github.token") return runnerApiToken;
        if (expression.startsWith("steps.plan.outputs."))
          return outputs[expression.slice(19)] ?? "";
        if (/^steps\.(bun|install|tailnet)\.outcome$/.test(expression)) return "skipped";
        throw new Error(`unsupported action environment expression ${expression}`);
      });
    }
    const child = Bun.spawn(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step.run], {
      cwd: checkout,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exit, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    code = exit;
    log += `${out}\n${err}`
      .split("\n")
      .filter((line) => !line.startsWith("::add-mask::"))
      .join("\n")
      .replaceAll(request.requestToken, "[masked]")
      .replace(/eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/g, "[masked JWT]");
    for (const line of readFileSync(output, "utf8").trim().split("\n")) {
      const at = line.indexOf("=");
      if (at > 0) outputs[line.slice(0, at)] = line.slice(at + 1);
    }
    if (code !== 0) break;
  }
  const lines = join(work, "dispatch-target-results.jsonl");
  return {
    code,
    log,
    stored: () => storedLine.parse(JSON.parse(readFileSync(lines, "utf8").trim())).result_id,
  };
}

function targetBundle(
  work: string,
  label: string,
  status: string,
  execution: string,
  external: boolean
) {
  const dir = mkdtempSync(join(work, "bazel-report-input-"));
  // Semantic input: the matching capture and build events describe one sh_test observation.
  const configuration = { id: "opaque-checksum" };
  const id = { label, configuration, run: 1, shard: 1, attempt: 1 };
  const events = [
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
      id: { testSummary: { label, configuration } },
      testSummary: { overallStatus: status, runCount: 1, shardCount: 1, totalRunCount: 1 },
      lastMessage: true,
    },
  ];
  writeFileSync(join(dir, "bep.json"), events.map((row) => JSON.stringify(row)).join("\n") + "\n");
  writeFileSync(join(dir, "test-results.jsonl"), JSON.stringify({ id, status }) + "\n");
  writeFileSync(join(dir, "configs.json"), '["ci"]\n');
  return dir;
}

export async function runTargetProcessProof(proof: Proof): Promise<void> {
  let sequence = 8642;
  let projectReady = false;
  async function issueAtHead(name: Case, label: string, head: string, number: number) {
    if (!projectReady) {
      await proof.asPerson("POST", "/api/v1/projects", { key: "TGT", name: "Bazel report proof" });
      await proof.asPerson("PUT", "/api/v1/projects/TGT/default-repository", {
        repo: reportRepository,
      });
      projectReady = true;
    }
    const test = name === "target-row-9-missing-named-case" ? ' ci_test="MissingCase"' : "";
    const issue = await proof.seedIssue(
      "TGT",
      name,
      `:::check{#target serves="dispatch://%KEY%/spec#b-r1" ci_target="${label}"${test} negative_control="Change the target evidence."}\nThe target proves this check.\n:::\n`
    );
    await proof.publishPullRequest({
      action: "opened",
      base_ref: "main",
      body: "",
      head_ref: `legion/${issue}`,
      head_repo: reportRepository,
      head_sha: head,
      kind: "pr",
      merged: "false",
      number: String(number),
      repo: reportRepository,
      title: `${issue} report proof`,
      updated_at: new Date().toISOString(),
      url: `https://github.com/${reportRepository}/pull/${number}`,
    });
    const row = await proof.awaitSQL(
      `select count(*) from pull_request_heads where repo='${reportRepository}' and number=${number} and issue_key='${issue}' and head_sha='${head}'`,
      (value) => value === "1"
    );
    checkEqual(row, "1", `${name} pull request head`);
    return issue;
  }
  for (const [name, state, status, execution] of targetRows) {
    await proof.runCase(name, async () => {
      const n = ++sequence;
      const head = n.toString(16).padStart(40, "0");
      const label = `//proof:${name}`;
      const issue = await issueAtHead(name, label, head, n);
      const run: Sender = {
        eventName: "push",
        ref: `refs/heads/automation/merge-bot/verification-results/${n}`,
        sha: head,
        headSha: head,
        runId: n,
        runAttempt: 1,
        checkRunId: n * 10,
        checkRunName: "target-tests",
      };
      const result = await runAction(proof, run, {
        bundle: targetBundle(
          proof.work,
          label,
          status,
          execution,
          name === "target-row-10-external-reuse"
        ),
      });
      checkEqual(result.code, 0, result.log);
      console.log(`   report ${result.stored()} at ${head}`);
      const read = reportList.parse(await proof.readReports(head, label));
      checkEqual(read.reports[0]?.run_id, run.runId, "stored report via the CLI");
      const check = await proof.check(issue);
      checkEqual(check.ci?.state, state, `${name} derived target state`);
      if (state === "pass")
        checkEqual(check.ci?.execution?.join(","), execution, "target execution kind");
      return undefined;
    });
  }
  for (const row of selectionRows) {
    const { name, selected, state } = row;
    await proof.runCase(name, async () => {
      const n = ++sequence;
      const head = n.toString(16).padStart(40, "0");
      const tree = (n * 10).toString(16).padStart(40, "0");
      const label = `//proof:${name}`;
      const issue = await issueAtHead(name, label, head, n);
      const relay: Sender = {
        eventName: "pull_request",
        ref: `refs/pull/${n}/merge`,
        sha: tree,
        headSha: head,
        runId: n,
        runAttempt: 1,
        checkRunId: n * 10,
        checkRunName: "selection-report",
      };
      const producer: Sender = { ...relay, checkRunId: n * 10 + 1, checkRunName: "targets" };
      const before = await proof.sql(
        "select count(*) from ci_selection_reports where project_key='TGT'"
      );
      for (const { fault, refusal } of row.sends) {
        const send = selectionActors(fault, relay, producer);
        await seedRun(proof, send.producer);
        const file = join(mkdtempSync(join(proof.work, "snapshot-")), "selection.json");
        writeFileSync(
          file,
          JSON.stringify([
            {
              commit: "",
              tested_tree: tree,
              base: "2".repeat(40),
              configuration: "",
              universe: [{ label, tags: [] }],
              reached: selected ? [label] : [],
              not_selected: selected ? [] : [label],
              producer: {
                job: "targets",
                check_run_id: send.producer.checkRunId,
                run_id: n,
                run_attempt: 1,
              },
            },
          ])
        );
        const result = await runAction(proof, send.relay, { selection: file });
        if (refusal !== null) {
          if (result.code === 0 || !result.log.includes(refusal))
            throw new Error(`${name}: the relay should be refused with ${refusal}: ${result.log}`);
          checkEqual(
            await proof.sql("select count(*) from ci_selection_reports where project_key='TGT'"),
            before,
            `${name} persisted nothing`
          );
        } else {
          checkEqual(result.code, 0, result.log);
          console.log(`   selection ${result.stored()} at ${head}`);
          if ("verifyProducer" in row && row.verifyProducer) {
            const attribution = await proof.sql(
              `select concat_ws(':',header->>'producer_job',header->>'producer_check_run_id')
               from ci_selection_reports where project_key='TGT' and commit_sha='${head}'`
            );
            checkEqual(attribution, `targets:${producer.checkRunId}`, "stored snapshot producer");
          }
        }
      }
      checkEqual((await proof.check(issue)).ci?.state, state, `${name} derived target state`);
      return undefined;
    });
  }
}
