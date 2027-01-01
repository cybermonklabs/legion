import type { ProxyConfig } from "./config.ts";
import { field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { type InstructionScope, readProjectRepository } from "./judge-instructions.ts";
import type { DispatchItem, JudgeFacts } from "./judge-packet.ts";
import type { JudgeJob } from "./judge-work.ts";

export function isDispatchItem(item: JudgedItem | undefined): item is DispatchItem {
  return item?.kind === "approvals" || item?.kind === "questions";
}

export function judgeInstructionScope(
  config: ProxyConfig,
  job: JudgeJob,
  item: JudgedItem,
  facts: JudgeFacts,
  decisionAsOf: string,
  trackRepositoryRead = true
): InstructionScope {
  const issueEvidence = facts.evidence.find(
    ({ link, text }) =>
      item.issue && link === `dispatch://${item.issue}` && text.trimStart().startsWith("{")
  );
  const issueFacts: unknown = issueEvidence ? JSON.parse(issueEvidence.text) : undefined;
  const dispatch = isDispatchItem(item);
  const repo = dispatch ? stringField(issueFacts, "resolved_repo") : item.repository;
  function source(repo: string) {
    return {
      repo,
      checkout: job.checkout,
      cutoff: decisionAsOf,
      ...(item.kind === "code_owner_reviews" && {
        pullRequest: { item: item.item, revision: item.revision },
      }),
    };
  }
  const repository = repo
    ? source(repo)
    : dispatch && !item.issue && !job.replayGuidance
      ? async () => {
          const mapped = await readProjectRepository(
            config,
            item.project,
            trackRepositoryRead ? job.work : undefined
          );
          return mapped ? source(mapped) : undefined;
        }
      : undefined;
  const spec =
    item.kind === "approvals" && item.issue
      ? item.documents.find(
          ({ artifact_id, name }) =>
            artifact_id === field(issueFacts, "primary_artifact_id") || /^spec\.md$/i.test(name)
        )
      : undefined;
  const issueSpec = spec
    ? facts.evidence.find(
        ({ link }) =>
          link === `dispatch://${item.issue}/artifact/${spec.artifact_id}@v${spec.version}`
      )
    : undefined;
  return { repository, issueSpec };
}
