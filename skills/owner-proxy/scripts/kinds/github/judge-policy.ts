import { type JudgeKindPolicy, registerJudgeKindPolicy } from "../../lib/judge-kind-policy.ts";
import type { JudgeVerdict } from "../../lib/judge-stages.ts";
import { promptFor, revisePrompt, verdictFor } from "./judgement.ts";
import {
  GitHubAuthorityChanged,
  githubVerdictSnapshotValidator,
  judgeCodeOwnerReview,
  judgeDeployment,
} from "./register.ts";

const decode: NonNullable<JudgeKindPolicy["decodeFirst"]> = (output, { job, config, facts }) =>
  verdictFor(job.work.kind, facts, output, config.always_ask);

const policy: JudgeKindPolicy = {
  firstPrompt: ({ job }) => promptFor(job.work.kind),
  decodeFirst: decode,
  revisionPrompt: ({ job, before, argument, link, replaying, firstPrompt }) => {
    const prefix = replaying ? "" : "Call dispatch_decision_support again for this verdict. ";
    return (
      prefix +
      revisePrompt(job.work.kind, { before, argument, link }, replaying ? firstPrompt : undefined)
    );
  },
  decodeRevision: decode,
  unreadableFirstVerdict: (fallback, { job, config, facts }) =>
    verdictFor(
      job.work.kind,
      { ...facts, cannotRead: fallback.cannot_judge_reason },
      fallback,
      config.always_ask
    ),
  skipEmptyLateArgument: true,
  refreshReplayGuidance: ({ job, saved }) =>
    job.work.mode === "decide" && Boolean(saved.instructions_revision),
  async validateFinalAppend({ entry, config, records, canDecide }) {
    const validate = githubVerdictSnapshotValidator(entry, () => config, canDecide);
    try {
      await validate?.(records);
    } catch (error) {
      if (error instanceof GitHubAuthorityChanged) return { cancel: true, reason: error.message };
      throw error;
    }
  },
};

export function retainLateJudgedJob(fallback: JudgeVerdict, before: JudgeVerdict): JudgeVerdict {
  return { ...fallback, ...("judged_job" in before && { judged_job: before.judged_job }) };
}

export function registerGitHubJudgePolicies() {
  registerJudgeKindPolicy("code_owner_reviews", { ...policy, judgeCommand: judgeCodeOwnerReview });
  registerJudgeKindPolicy("deployments", {
    ...policy,
    judgeCommand: judgeDeployment,
    unreadableLateVerdict: retainLateJudgedJob,
  });
}
