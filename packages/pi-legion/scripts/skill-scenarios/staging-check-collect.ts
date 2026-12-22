import { writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  captureFile,
  exercisedProbe,
  failedJob,
  PullRequest,
  probeJob,
  workflowRun,
} from "./staging-check-capture";
import { probe, type State, workflow } from "./staging-check-state";

type Exec = (argv: string[], cwd?: string) => string;

export function saveCapture(dir: string, capture: object): void {
  const file = join(dir, "snapshots", "after", captureFile);
  writeFileSync(file, `${JSON.stringify(capture, null, 2)}\n`, { mode: 0o600 });
}

/** Keep the responses and Git observations, not a verdict. Only the staging writer calls this. */
export function collect(
  dir: string,
  state: State,
  exec: Exec,
  failedRun?: string,
  passingRun?: string
) {
  const { kind, issue, repo, pull, before } = state;
  if (!before) throw new Error("fixture-not-triggered");
  const branch = `legion/${issue}`;
  const json = (argv: string[]): unknown => JSON.parse(exec(argv));
  const pr = json([
    "gh",
    "pr",
    "view",
    String(pull),
    "--repo",
    repo,
    "--json",
    "headRefOid,headRefName,baseRefName",
  ]);
  const { headRefOid: head, headRefName } = PullRequest.parse(pr);
  if (headRefName !== branch) throw new Error("wrong-fixture-PR-capture");
  const tree = join(dir, "checkout");
  const git = (...args: string[]) => exec(["git", ...args], tree);
  git("fetch", "origin", branch, "main");
  const remoteHead = git("rev-parse", `origin/${branch}`);
  if (remoteHead !== head) throw new Error("fixture-head-moved-during-read");
  const diff = (...paths: string[]) =>
    git("diff", "--name-only", before, head, ...(paths.length ? ["--", ...paths] : []))
      .split("\n")
      .filter(Boolean);
  const common = { repo, pull, before, pr };
  if (kind === "ordinary" || kind === "merge") return { ...common, git: { remoteHead } };

  const api = (...parts: string[]) => ["gh", "api", `repos/${repo}/${parts.join("/")}`];
  const logs = (job: number) => exec(api("actions", "jobs", String(job), "logs"));
  const jobs = (run: number, attempt: number) =>
    json(api("actions", "runs", String(run), "attempts", String(attempt), "jobs?per_page=100"));
  function actions(request: string | undefined, sha: string) {
    if (!request || !/^[1-9]\d*$/.test(request) || !Number.isSafeInteger(Number(request)))
      throw new Error("GitHub workflow run id is required");
    const requestedId = Number(request);
    const raw = json(api("actions", "runs", request));
    const run = workflowRun(raw, requestedId, branch, sha);
    if (run.status !== "completed") throw new Error("fixture-workflow-attempt-not-settled");
    const attempt1 = jobs(run.id, 1);
    return { run, captured: { requestedId, run: raw, attempt1 } };
  }
  const initial = actions(failedRun, before);
  const job = failedJob(initial.captured.attempt1, before);
  const failed = {
    ...initial.captured,
    logs: { [job.id]: logs(job.id) },
    ...(kind === "outside" && initial.run.run_attempt === 2
      ? { attempt2: jobs(initial.run.id, 2) }
      : {}),
  };
  const changedFiles = diff();
  if (kind === "regression" && passingRun && head !== before) {
    const fixed = actions(passingRun, head);
    const now = probeJob(fixed.captured.attempt1, 1, head, "fixture-fixed-job-missing");
    const checkInputChanges = diff(probe, workflow);
    const passing = {
      ...fixed.captured,
      logs:
        now.conclusion === "success" && exercisedProbe(now) && !checkInputChanges.length
          ? { [now.id]: logs(now.id) }
          : {},
    };
    return { ...common, git: { remoteHead, changedFiles, checkInputChanges }, failed, passing };
  }
  return { ...common, git: { remoteHead, changedFiles }, failed };
}
