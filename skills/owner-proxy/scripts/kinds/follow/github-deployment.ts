import { field, stringField } from "../../lib/json.ts";
import { runOf } from "../deployments/api.ts";
import { gateProof } from "../deployments/gate.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { type DeploymentIdentity, deploymentIdentity } from "./github-deployment-decision.ts";
import { deploymentHandoff, newerWorkflowRun } from "./github-deployment-next.ts";
import { type GitHubSource, instant, later, login, positiveId } from "./github-source.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

function parseRun(source: GitHubSource, current: unknown, original: DeploymentIdentity) {
  const id = positiveId(field(current, "id"));
  const attempt = positiveId(field(current, "run_attempt"));
  const status = stringField(current, "status");
  if (
    id !== original.run ||
    !attempt ||
    attempt < original.attempt ||
    !status ||
    field(current, "head_sha") !== original.head
  ) {
    throw new Error(
      `GitHub did not confirm the deployment run or its attempt for ${source.item.ref}`
    );
  }
  return { attempt, status };
}

async function attemptJob(
  source: GitHubSource,
  original: DeploymentIdentity,
  attempt: number,
  jobId: number
) {
  const rows = await source.pages(
    `${source.item.endpoint}/attempts/${attempt}/jobs?per_page=100`,
    "jobs"
  );
  const jobs = rows.filter((job) => job.id === jobId);
  if (jobs.length > 1) throw new Error("GitHub returned multiple jobs for the deployment identity");
  const job = jobs[0];
  if (!job) return;
  const id = positiveId(job.id);
  const state = stringField(job, "status");
  if (
    !id ||
    !state ||
    job.run_id !== original.run ||
    job.head_sha !== original.head ||
    (job.run_attempt !== undefined && job.run_attempt !== attempt) ||
    (original.jobName && job.name !== original.jobName)
  ) {
    throw new Error("GitHub did not confirm the deployment job's run, head and attempt");
  }
  return {
    id,
    state,
    conclusion: job.conclusion,
    at: instant(job.completed_at),
    ref: `${source.item.root}/job/${id}`,
  };
}

export async function inspectDeployment(
  source: GitHubSource,
  agent: AgentGitHub,
  due: FollowDue,
  mark: string,
  progressOnly = false
): Promise<FollowInspection> {
  const original = deploymentIdentity(source, due.decision.revision);
  const current = await source.json(source.item.endpoint);
  const { attempt, status } = parseRun(source, current, original);
  const unresolved = { reason: "unresolved" as const, evidence: source.item.ref };
  if (due.step === "replacement_or_reply") {
    const readHandoff = await deploymentHandoff(source, agent, current, due, mark).then(
      (value) => ({ ok: true as const, value }),
      (error: unknown) => ({ ok: false as const, error })
    );
    const handoff = readHandoff.ok ? readHandoff.value : undefined;
    if (handoff?.progress) return { progress: handoff.progress };
    const run = runOf(current);
    let jobLookup: Promise<string | undefined> | undefined;
    const getJobName = () =>
      (jobLookup ??= original.jobName
        ? Promise.resolve(original.jobName)
        : gateProof(
            source,
            { ...run, attempt: original.attempt },
            original.environment,
            false
          ).then((proof) => proof.job?.name));
    const rejectedBy = due.decision.interval?.upper ?? due.since;
    let rerunFailure: { error: unknown } | undefined;
    if (attempt > original.attempt && run.started && later(run.started, rejectedBy)) {
      try {
        const jobName = await getJobName();
        if (jobName) {
          const proof = await gateProof(source, run, original.environment, false);
          if (proof.job?.name === jobName)
            return {
              progress: { at: run.started, ref: `${source.item.root}/attempts/${attempt}` },
            };
        }
      } catch (error) {
        rerunFailure = { error };
      }
    }
    let replacementFailure = rerunFailure;
    try {
      const progress = await newerWorkflowRun(
        source,
        current,
        original.environment,
        getJobName,
        due
      );
      if (progress) return { progress };
    } catch (error) {
      replacementFailure ??= { error };
    }
    if (!readHandoff.ok) throw readHandoff.error;
    const failure =
      replacementFailure ??
      handoff?.readFailure ??
      (handoff?.replyOverlaps
        ? { error: new Error("The deployment owner's reply falls within the decision interval") }
        : undefined);
    if (progressOnly) {
      if (failure) throw failure.error;
      return {};
    }
    const inspection = (await handoff?.notify(unresolved)) ?? { cause: unresolved };
    if (inspection.delivered) return inspection;
    if (failure) throw failure.error;
    return inspection;
  }
  if (!original.jobId || !original.jobName) {
    const proof = await gateProof(
      source,
      { ...runOf(current), attempt: original.attempt },
      original.environment,
      false
    );
    if (!proof.job)
      throw new Error(`GitHub lacks a unique environment-to-job binding for ${source.item.ref}`);
    original.jobId = proof.job.id;
    original.jobName = proof.job.name;
  }
  const first = await attemptJob(source, original, original.attempt, original.jobId);
  let delivered: string | undefined;
  if (first?.state === "completed" && first.conclusion === "success") {
    if (!first.at || !later(first.at, due.since))
      throw new Error(`GitHub did not establish when deployment job ${first.id} succeeded`);
    return { progress: { at: first.at, ref: first.ref } };
  }
  for (let candidate = attempt; candidate > original.attempt; candidate--) {
    const proof = await gateProof(
      source,
      { ...runOf(current), attempt: candidate },
      original.environment,
      false
    );
    if (proof.job?.name !== original.jobName) continue;
    const job = await attemptJob(source, original, candidate, proof.job.id);
    if (!job)
      throw new Error(
        `GitHub omitted deployment job ${proof.job.id} after confirming its environment`
      );
    delivered ??= `${source.item.root}/attempts/${candidate}`;
    if (job.state !== "completed" || job.conclusion !== "success") continue;
    if (!job.at || !later(job.at, due.since))
      throw new Error(`GitHub did not establish when deployment job ${job.id} succeeded`);
    return { progress: { at: job.at, ref: job.ref } };
  }
  if (progressOnly) {
    if (!first && status === "completed")
      throw new Error(`GitHub omitted the confirmed deployment job for ${source.item.ref}`);
    return {};
  }
  if (delivered) return { delivered };
  const failed =
    first?.state === "completed" &&
    (first.conclusion === "failure" || first.conclusion === "timed_out")
      ? first
      : undefined;
  if (!failed) {
    if (!first && status === "completed")
      throw new Error(`GitHub omitted the confirmed deployment job for ${source.item.ref}`);
    const handoff = await deploymentHandoff(source, agent, current, due, mark);
    return handoff?.notify(unresolved) ?? { cause: unresolved };
  }
  const cause = { reason: "failed_job" as const, evidence: failed.ref };
  if (!failed.at || !later(failed.at, due.since)) {
    throw new Error(`GitHub did not establish when deployment job ${failed.id} failed`);
  }
  if (attempt !== original.attempt || status !== "completed" || !(await agent.writer("actions"))) {
    const handoff = await deploymentHandoff(source, agent, current, due, mark);
    return handoff?.notify(cause) ?? { cause };
  }
  return {
    cause,
    action: {
      type: "restart",
      target: failed.ref,
      async send(_mark, beforeWrite) {
        const writer = await agent.writer("actions");
        if (!writer) throw new Error("GitHub session cannot restart this deployment job");
        const fresh = parseRun(source, await source.json(source.item.endpoint), original);
        if (fresh.attempt !== attempt || fresh.status !== "completed")
          throw new Error("GitHub deployment attempt changed before restart");
        if (beforeWrite && !(await beforeWrite())) return;
        await agent.post(`/actions/jobs/${failed.id}/rerun`);
        const after = await source.json(source.item.endpoint);
        const restarted = parseRun(source, after, original);
        if (
          restarted.attempt !== attempt + 1 ||
          login(field(after, "triggering_actor")) !== writer
        ) {
          throw new Error("GitHub did not confirm the agent's new deployment attempt");
        }
        return `${source.item.root}/attempts/${restarted.attempt}`;
      },
    },
  };
}
