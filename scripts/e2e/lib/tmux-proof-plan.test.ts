import { expect, test } from "bun:test";
import { mkdirSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const jq = hostTool("jq");
const scratch = temporaryDirectories("tmux-proof-plan");
const functions = scriptFunctions(join(import.meta.dir, "tmux-proof.sh"));

function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
  if (jq === null) throw new Error("plan_tasks needs jq");
  const bin = join(scratch(), "bin");
  mkdirSync(bin);
  symlinkSync(jq, join(bin, "jq"));
  const run = Bun.spawnSync(["bash", "-c", script, "tmux-proof-plan", ...args], {
    env: { ...env, PATH: `${bin}:${process.env.PATH}` },
  });
  return { out: run.stdout.toString(), err: run.stderr.toString(), status: run.exitCode };
}

function planTasks(steps: unknown, workflow: unknown) {
  return bash(
    `set -euo pipefail
${functions("plan_tasks")}
plan_tasks "$1" "$2"`,
    [JSON.stringify(steps), JSON.stringify(workflow)]
  );
}

const defaultSteps = ["planner", "implementer", "tester", "reviewer", "acceptance"];
const noDocument = {
  "no plan": { plan: null },
  "a plan without a document, the default steps": {
    plan: { artifact_id: null, version: null, tasks: defaultSteps.map((id) => ({ id })) },
  },
};
const planDocument = { artifact_id: "a1", version: 2 };

for (const [form, workflow] of Object.entries(noDocument)) {
  test(`a workflow read with ${form} gives no plan tasks`, () => {
    const steps = { tasks: defaultSteps.map((task) => ({ task, document: null })) };
    expect(planTasks(steps, workflow)).toEqual({ out: "[]\n", err: "", status: 0 });
  });

  test(`a workflow read with ${form} fails where the steps read gives a task a document`, () => {
    const steps = {
      tasks: [
        { task: "planner", document: null },
        { task: "early", document: planDocument },
      ],
    };
    const read = planTasks(steps, workflow);
    expect(read.status).not.toBe(0);
    expect(read.out).toBe("");
    expect(read.err).toContain(
      'the workflow read gives no plan document, and the steps read gives a document to ["early"]'
    );
  });
}

test("a plan in force gives the steps rows of its document's tasks", () => {
  const rows = [
    { task: "early", document: planDocument },
    { task: "left", document: planDocument },
  ];
  const steps = {
    tasks: [
      ...rows,
      { task: "generated/tester/1/b-early", document: planDocument },
      { task: "planner", document: null },
    ],
  };
  const workflow = { plan: { ...planDocument, tasks: [{ id: "left" }, { id: "early" }] } };
  const read = planTasks(steps, workflow);
  expect(read.err).toBe("");
  expect(read.status).toBe(0);
  expect(JSON.parse(read.out)).toEqual(rows);
});

test("the proof's Dispatch opens the held plan fields and lists the project for the parent-status rule", () => {
  const started = bash(`set -euo pipefail
project=MT1
start_dispatch() { printf '%s\\n' "$@"; }
${functions("start_proof_dispatch")}
start_proof_dispatch`);
  expect(started).toEqual({
    out: "DISPATCH_PARENT_STATUS_RULE_PROJECTS=MT1\nDISPATCH_CREATE_HELD_PLAN_FIELDS=on\n",
    err: "",
    status: 0,
  });
});

function planWorkflow(status: number, body: string, issueReads: boolean) {
  return bash(
    `set -euo pipefail
work=/nonexistent
dispatch_url() { printf 'http://127.0.0.1:1'; }
curl() {
  [ "\${*: -1}" = "http://127.0.0.1:1/api/v2/issues/MT1-4/workflow" ] || { echo "stub curl: unexpected call: $*" >&2; return 64; }
  printf '%s\\n%s' "$WORKFLOW_BODY" "$WORKFLOW_STATUS"
}
dispatch_get_v2() { [ "$1" = issues/MT1-4 ] && [ "$ISSUE_READS" = yes ] && echo '{"key":"MT1-4"}'; }
${functions("plan_workflow")}
plan_workflow MT1-4`,
    [],
    { WORKFLOW_STATUS: String(status), WORKFLOW_BODY: body, ISSUE_READS: issueReads ? "yes" : "no" }
  );
}

test("the workflow read of a release that serves it is its answer", () => {
  const body = JSON.stringify({ plan: { ...planDocument, tasks: [{ id: "early" }] } });
  expect(planWorkflow(200, body, true)).toEqual({ out: `${body}\n`, err: "", status: 0 });
});

test("a release that serves no workflow read of an issue it reads has no plan the read names", () => {
  expect(planWorkflow(404, "404 page not found", true)).toEqual({
    out: '{"plan":null,"workflow_read":"absent"}\n',
    err: "",
    status: 0,
  });
});

for (const [status, issueReads, why] of [
  [404, false, "an issue that its read does not find"],
  [500, true, "a failed workflow read"],
] as const) {
  test(`${why} fails, naming the answer`, () => {
    const read = planWorkflow(status, '{"error":"x"}', issueReads);
    expect(read.status).not.toBe(0);
    expect(read.out).toBe("");
    expect(read.err).toContain(
      `GET /api/v2/issues/MT1-4/workflow answered ${status}: {"error":"x"}`
    );
  });
}
