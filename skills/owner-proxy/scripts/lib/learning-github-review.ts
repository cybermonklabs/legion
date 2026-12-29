import { asObject } from "./json.ts";
import {
  defaultBranch,
  github,
  githubFile,
  githubList,
  repository,
} from "./learning-github-api.ts";
import type { GitHubDestination, Owner, ReviewState } from "./learning-types.ts";

export interface GitHubReceipt {
  destination: GitHubDestination;
  number: number;
  link: string;
  publishedLine: string;
  answerLinks?: readonly string[];
}

export type LearningPull = Record<string, unknown> & {
  number: number;
  state: "open" | "closed";
};

export function ownerLogin(value: unknown, owner: Owner): boolean {
  const login = asObject(value)?.login;
  return typeof login === "string" && login.toLowerCase() === owner.github.toLowerCase();
}

export function learningBranch(id: string): string {
  const branch = `owner-proxy/learn-${id.toLowerCase()}`;
  if (!/^owner-proxy\/learn-[0-9a-hjkmnp-tv-z]{26}$/.test(branch))
    throw new Error("Learning branch needs a valid entry ID");
  return branch;
}

export const learningMarker = (id: string) => `<!-- owner-proxy-learning:${id} -->`;

export async function readGitHubPull(repo: string, number: unknown): Promise<LearningPull> {
  if (typeof number !== "number" || !Number.isSafeInteger(number) || number < 1)
    throw new Error("Learning pull request has no number");
  const pull = asObject(await github(`${repository(repo)}/pulls/${number}`));
  const state = pull?.state;
  if (pull?.number !== number || (state !== "open" && state !== "closed"))
    throw new Error("Learning pull request state is unreadable");
  return { ...pull, number, state };
}

export async function findLearningPull(repo: string, id: string, owner: Owner) {
  const branch = learningBranch(id);
  const head = encodeURIComponent(`${repo.split("/")[0]}:${branch}`);
  const matches = await githubList(`${repository(repo)}/pulls?state=all&head=${head}`);
  if (matches.length > 1) throw new Error("More than one pull request uses the learning branch");
  const match = matches[0];
  if (!match) return;
  const pull = await readGitHubPull(repo, match.number);
  if (
    typeof pull.body !== "string" ||
    !pull.body.includes(learningMarker(id)) ||
    asObject(pull.head)?.ref !== branch ||
    typeof asObject(pull.user)?.login !== "string" ||
    ownerLogin(pull.user, owner)
  ) {
    throw new Error("GitHub learning pull request does not belong to the proxy's agent identity");
  }
  return pull;
}

export async function readLearningPullFile(destination: GitHubDestination, pull: LearningPull) {
  const revision = asObject(pull.head)?.sha;
  if (typeof revision !== "string" || !revision)
    throw new Error("Learning pull request head is unreadable");
  return githubFile(destination, revision, true);
}

export async function checkGitHub(receipt: GitHubReceipt, owner: Owner): Promise<ReviewState> {
  const { destination, number, publishedLine } = receipt;
  const root = repository(destination.repo);
  const pull = await readGitHubPull(destination.repo, number);
  const hasLine = (file?: { text: string }) =>
    file?.text.split(/\r?\n/).includes(publishedLine) ?? false;
  if (pull.merged !== true) {
    if (pull.state === "closed" && hasLine(await readLearningPullFile(destination, pull))) {
      const timeline = await githubList(`${root}/issues/${number}/timeline`);
      const closure = timeline.findLast((entry) => entry.event === "closed");
      if (ownerLogin(closure?.actor, owner))
        return { state: "retired", reason: "owner_rejected_pull_request" };
    }
    return { state: "active", open: pull.state === "open" };
  }
  const base = await defaultBranch(destination.repo);
  if (hasLine(await githubFile(destination, base, true))) return { state: "active", open: false };
  if (typeof pull.merged_at !== "string") throw new Error("Learning merge time is unreadable");
  const query = new URLSearchParams({ path: destination.path, sha: base, since: pull.merged_at });
  const commits = await githubList(`${root}/commits?${query}`);
  for (const commit of commits) {
    const sha = typeof commit.sha === "string" && commit.sha;
    const parents = commit.parents;
    const parent = Array.isArray(parents) && asObject(parents[0])?.sha;
    if (!sha || typeof parent !== "string" || sha === pull.merge_commit_sha) continue;
    if (
      hasLine(await githubFile(destination, sha, true)) ||
      !hasLine(await githubFile(destination, parent, true))
    )
      continue;
    const authored = ownerLogin(commit.author, owner) || ownerLogin(commit.committer, owner);
    const proposals = authored
      ? []
      : await githubList(`${root}/commits/${encodeURIComponent(sha)}/pulls`);
    if (
      authored ||
      proposals.some((proposal) => ownerLogin(proposal.user, owner) && Boolean(proposal.merged_at))
    ) {
      return { state: "retired", reason: "owner_reverted_merge" };
    }
    break;
  }
  return { state: "active", open: false };
}
