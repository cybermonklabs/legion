import type { captureCommand } from "../../lib/commands.ts";
import { effectiveMode, type ProxyConfig } from "../../lib/config.ts";
import { orgInScope, projectFor } from "../code-owner-reviews/scope.ts";
import { configuredDeployments } from "../deployments/api.ts";
import { type ProjectIndex, projectInScope, projectsForGitHub } from "../github/projects.ts";
import { readAsGitHubOwner } from "../github/transport.ts";
import { type JsonValue, type SourceScope, sourceScopeForMode } from "../registry.ts";
import { AgentGitHub } from "./github-agent.ts";
import { inspectDeployment } from "./github-deployment.ts";
import { deploymentDecision } from "./github-deployment-decision.ts";
import { inspectPullRequest, reviewDecision } from "./github-review.ts";
import { GitHubItem, type GitHubRead, GitHubSource } from "./github-source.ts";
import type {
  DeploymentDecisionProbe,
  DeploymentPending,
  FollowDecision,
  FollowDue,
  FollowInspection,
} from "./types.ts";

export interface GitHubDecisionCandidate {
  kind: string;
  item: string;
  project: string;
  revision: JsonValue;
  arrived: string | null;
  observedAt?: string;
}

export interface GitHubFollow {
  discoverGitHubDecision(
    entry: GitHubDecisionCandidate,
    config: ProxyConfig,
    mode?: SourceScope["mode"]
  ): Promise<FollowDecision | undefined>;
  probeDeploymentDecision(
    entry: GitHubDecisionCandidate,
    config: ProxyConfig,
    previous?: DeploymentPending,
    mode?: SourceScope["mode"]
  ): Promise<DeploymentDecisionProbe>;
  inspectGitHub(
    due: FollowDue,
    mark: string,
    config: ProxyConfig,
    progressOnly?: boolean,
    mode?: SourceScope["mode"]
  ): Promise<FollowInspection>;
}

export function createGitHubFollow(
  read: GitHubRead,
  command?: typeof captureCommand,
  clock: () => Date = () => new Date(),
  projects: () => Promise<ProjectIndex> = projectsForGitHub
): GitHubFollow {
  async function inScope(
    item: GitHubItem,
    project: string,
    config: ProxyConfig,
    mode = (key?: string) => effectiveMode(config, [], item.kind, key)
  ) {
    if (mode(project) === "off") return false;
    const repo = item.repository;
    const review = item.kind === "code_owner_reviews";
    if (review ? !orgInScope(config, repo.split("/")[0]) : !configuredDeployments(config).has(repo))
      return false;
    const scope = sourceScopeForMode(config, mode);
    const index = await projects();
    const matched = review
      ? projectFor(scope, index, repo)
      : projectInScope(scope, index, repo)?.project;
    return project === matched;
  }

  return {
    async discoverGitHubDecision(
      entry: GitHubDecisionCandidate,
      config: ProxyConfig,
      mode
    ): Promise<FollowDecision | undefined> {
      if (entry.kind !== "code_owner_reviews") return;
      const item = new GitHubItem(entry.kind, entry.item);
      if (!(await inScope(item, entry.project, config, mode))) return;
      return reviewDecision(new GitHubSource(item, config, read), entry);
    },
    async probeDeploymentDecision(entry, config, previous, mode) {
      if (entry.kind !== "deployments") {
        return { state: "unknown", reason: "Expected a GitHub deployment item" };
      }
      try {
        const item = new GitHubItem(entry.kind, entry.item);
        if (!(await inScope(item, entry.project, config, mode))) return { state: "out_of_scope" };
        const source = new GitHubSource(item, config, read);
        const agent = new AgentGitHub(item.repository, config.owner.github, command);
        return await deploymentDecision(source, agent, entry, clock, previous);
      } catch (error) {
        const reason = error instanceof Error ? error.message : String(error);
        return { state: "unknown", reason };
      }
    },
    async inspectGitHub(
      due: FollowDue,
      mark: string,
      config: ProxyConfig,
      progressOnly = false,
      mode
    ): Promise<FollowInspection> {
      const kind = due.decision.kind;
      if (kind !== "code_owner_reviews" && kind !== "deployments")
        throw new Error("Expected a GitHub follow-through item");
      const item = new GitHubItem(kind, due.decision.item);
      if (!(await inScope(item, due.decision.project, config, mode))) return { outOfScope: true };
      const source = new GitHubSource(item, config, read);
      const agent = new AgentGitHub(item.repository, config.owner.github, command);
      return item.kind === "code_owner_reviews"
        ? inspectPullRequest(source, agent, due, mark, progressOnly, clock)
        : inspectDeployment(source, agent, due, mark, progressOnly);
    },
  };
}

export const { discoverGitHubDecision, probeDeploymentDecision, inspectGitHub } =
  createGitHubFollow(readAsGitHubOwner);
