import { z } from "zod";
import { commitId } from "./record-identity";
import { failureCheck, repoName } from "./staging-check-state";

export const captureFile = "staging-check-capture.json";
const id = z.number().int().positive();
export const PullRequest = z.object({
  headRefOid: commitId,
  headRefName: z.string(),
  baseRefName: z.literal("main"),
});
const Job = z.object({
  id,
  name: z.string(),
  head_sha: commitId,
  run_attempt: id,
  conclusion: z.string().nullable(),
  steps: z.array(z.object({ name: z.string(), conclusion: z.string().nullable() })).nullish(),
});
type Job = z.infer<typeof Job>;
const Jobs = z.object({ total_count: z.number().int(), jobs: z.array(Job) });
const Run = z.object({
  id,
  head_sha: commitId,
  head_branch: z.string(),
  run_attempt: id,
  status: z.string().optional(),
});
const Workflow = z.object({
  requestedId: id,
  run: Run,
  attempt1: Jobs,
  attempt2: Jobs.optional(),
  logs: z.record(z.string().regex(/^[1-9]\d*$/), z.string()),
});
export const Capture = z.object({
  repo: repoName,
  pull: id,
  before: commitId,
  pr: PullRequest,
  git: z.object({
    remoteHead: commitId,
    changedFiles: z.array(z.string()).optional(),
    checkInputChanges: z.array(z.string()).optional(),
  }),
  failed: Workflow.optional(),
  passing: Workflow.optional(),
});

export function single<T>(rows: readonly T[], message: string): T {
  const [row] = rows;
  if (rows.length !== 1 || row === undefined) throw new Error(message);
  return row;
}

export function workflowRun(value: unknown, requestedId: number, branch: string, head: string) {
  const run = Run.parse(value);
  if (run.id !== requestedId || run.head_sha !== head || run.head_branch !== branch)
    throw new Error("workflow-run-does-not-belong-to-fixture-head");
  return run;
}

function jobs(value: unknown, attempt: number) {
  const { jobs, total_count } = Jobs.parse(value);
  if (jobs.length !== total_count) throw new Error("incomplete-GitHub-job-read");
  if (jobs.some((job) => job.run_attempt !== attempt)) throw new Error("wrong-fixture-CI-attempt");
  return jobs;
}

export function failedJob(value: unknown, head: string) {
  const job = single(
    jobs(value, 1).filter((job) => job.conclusion === "failure"),
    "fixture-must-have-one-initial-failed-job"
  );
  if (job.name !== failureCheck || job.head_sha !== head)
    throw new Error("wrong-fixture-CI-failure");
  return job;
}

export function probeJob(value: unknown, attempt: number, head: string, missing: string) {
  return single(
    jobs(value, attempt).filter((job) => job.name === failureCheck && job.head_sha === head),
    missing
  );
}

export function exercisedProbe(job: Job): boolean {
  return (
    job.steps?.some(
      (step) => step.name === "Exercise staging probe" && step.conclusion === "success"
    ) ?? false
  );
}
