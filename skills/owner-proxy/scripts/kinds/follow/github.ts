import type { captureCommand } from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import { readAsGitHubOwner } from "../github/transport.ts";
import type { JsonValue } from "../registry.ts";
import { AgentGitHub } from "./github-agent.ts";
import { inspectDeployment } from "./github-deployment.ts";
import { deploymentDecision } from "./github-deployment-decision.ts";
import { inspectPullRequest, reviewDecision } from "./github-review.ts";
import { GitHubItem, type GitHubRead, GitHubSource } from "./github-source.ts";
import type { FollowDecision, FollowDue, FollowInspection } from "./types.ts";

export interface GitHubDecisionCandidate {
  kind: string;
  item: string;
  project: string;
  revision: JsonValue;
  arrived: string;
}

export function createGitHubFollow(read: GitHubRead, command?: typeof captureCommand) {
  return {
    async discoverGitHubDecision(
      entry: GitHubDecisionCandidate,
      config: ProxyConfig
    ): Promise<FollowDecision | undefined> {
      if (entry.kind !== "code_owner_reviews" && entry.kind !== "deployments") return;
      const item = new GitHubItem(entry.kind, entry.item);
      const source = new GitHubSource(item, config, read);
      return item.kind === "code_owner_reviews"
        ? reviewDecision(source, entry)
        : deploymentDecision(source, entry);
    },
    async inspectGitHub(
      due: FollowDue,
      mark: string,
      config: ProxyConfig
    ): Promise<FollowInspection> {
      const kind = due.decision.kind;
      if (kind !== "code_owner_reviews" && kind !== "deployments")
        throw new Error("Expected a GitHub follow-through item");
      const item = new GitHubItem(kind, due.decision.item);
      const source = new GitHubSource(item, config, read);
      const agent = new AgentGitHub(item.repository, config.owner.github, command);
      return item.kind === "code_owner_reviews"
        ? inspectPullRequest(source, agent, due, mark)
        : inspectDeployment(source, agent, due, mark);
    },
  };
}

export const { discoverGitHubDecision, inspectGitHub } = createGitHubFollow(readAsGitHubOwner);
