import { effectiveMode, type ProxyConfig } from "../../lib/config.ts";
import { resumeJudge, startJudge } from "../../lib/judge-runtime.ts";
import { matchesWork, readWork } from "../../lib/judge-work.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { prepareReviewPackets } from "../code-owner-reviews/packets.ts";
import { reviewSource } from "../code-owner-reviews/source.ts";
import { prepareDeploymentPackets } from "../deployments/packets.ts";
import { deploymentSource } from "../deployments/source.ts";
import { registerKind, type WorkItem } from "../registry.ts";
import { projectInScope, projectsForGitHub } from "./projects.ts";

function judgeWith(prepare: (work: WorkItem, config: ProxyConfig) => Promise<string>) {
  return async (raw: WorkItem, config: ProxyConfig) => {
    const work = readWork(raw);
    const entries = await openLedger(config.ledger).readDays();
    const latest = entries.findLast((entry) => matchesWork(entry, work));
    if (!latest || latest.project !== work.project || work.entry_id === null) {
      throw new LedgerConflictError(
        `No current GitHub work record binds ${work.item} to ${work.project}`
      );
    }
    const preparePackets = async () => {
      const [, owner, repo] = new URL(work.item).pathname.split("/");
      const excludeProjects = Object.keys(config.projects).filter(
        (project) => effectiveMode(config, entries, work.kind, project) === "off"
      );
      const current = projectInScope(
        { config, excludeProjects },
        await projectsForGitHub(),
        `${owner}/${repo}`
      );
      if (current !== work.project) {
        throw new LedgerConflictError(`GitHub work no longer belongs to ${work.project}`);
      }
      return prepare(raw, config);
    };
    if (
      raw.reason === "resume" &&
      ["judging", "verdict_before"].includes(latest.type) &&
      typeof latest.judge_session === "string"
    ) {
      return await resumeJudge(latest.judge_session, config, preparePackets);
    }
    return await startJudge({ ...work, packetDir: undefined }, config, preparePackets);
  };
}

export function registerGitHubKinds() {
  registerKind({
    kind: "code_owner_reviews",
    source: reviewSource,
    judge: judgeWith(prepareReviewPackets),
  });
  registerKind({
    kind: "deployments",
    source: deploymentSource,
    judge: judgeWith(prepareDeploymentPackets),
  });
}
