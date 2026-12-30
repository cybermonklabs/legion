import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { DispatchRead } from "../kinds/dispatch/transport.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";
import type { RepositoryPrinciplesScope } from "./judge-architecture.ts";
import { type JudgedItem, readJudgeFacts } from "./judge-files.ts";
import { readProjectRepository, writeJudgeInstructions } from "./judge-instructions.ts";
import type { JudgeFacts } from "./judge-packet.ts";
import { JUDGE_TIMEOUT_MS, type JudgeJob } from "./judge-work.ts";

async function repositoryScope(
  item: JudgedItem,
  facts: JudgeFacts,
  job: JudgeJob,
  config: ProxyConfig,
  ownerRead?: DispatchRead
): Promise<RepositoryPrinciplesScope | undefined> {
  const { checkout } = job;
  if ("repository" in item) return { repository: item.repository, checkout };
  if (!item.issue) {
    if (job.standalone) {
      throw new Error(`No version-bound repository mapping for project ${item.project}`);
    }
    const repository = await readProjectRepository(config, item.project, ownerRead);
    return repository === null ? undefined : { repository, checkout };
  }
  const issue = facts.evidence.find(({ link }) => link === `dispatch://${item.issue}`);
  const repository = issue && field(JSON.parse(issue.text), "resolved_repo");
  if (repository === null) return undefined;
  if (typeof repository !== "string" || !repository) {
    throw new Error(`No version-bound repository mapping for issue ${item.issue}`);
  }
  return { repository, checkout };
}

export async function prepareJudgeInputs(
  directory: string,
  job: JudgeJob,
  config: ProxyConfig,
  records: ProxyEntry[],
  ownerRead?: DispatchRead
) {
  const { item, facts, withheld } = await readJudgeFacts(job);
  let scope: RepositoryPrinciplesScope | undefined;
  let instructionsRevision: string | undefined;
  try {
    scope = await repositoryScope(item, facts, job, config, ownerRead);
    instructionsRevision = await writeJudgeInstructions(
      directory,
      config,
      job.work.project,
      records,
      job.standalone ? item.evidence_at : undefined,
      scope
    );
  } catch (error) {
    facts.cannotRead ??= error instanceof Error ? error.message : String(error);
    await writeFile(
      join(directory, "instructions.json"),
      JSON.stringify({ cannotRead: facts.cannotRead }),
      { mode: 0o600 }
    );
  }
  await Promise.all([
    writeFile(
      join(directory, "facts.json"),
      JSON.stringify({
        ...facts,
        as_of: item.evidence_at,
        revision_arrived: item.arrived,
        ...("request_seq" in item && { request_seq: item.request_seq }),
        withheld,
      }),
      { mode: 0o600 }
    ),
    writeFile(
      join(directory, "decision-request.json"),
      JSON.stringify({
        item,
        owner: config.owner.email,
        checkout: job.checkout,
        model: config.model,
        deadline: Date.parse(job.started) + JUDGE_TIMEOUT_MS,
      }),
      { mode: 0o600 }
    ),
  ]);
  return { item, facts, instructionsRevision, scope };
}

