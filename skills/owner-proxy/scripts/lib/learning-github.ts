import { asObject } from "./json.ts";
import {
  defaultBranch,
  fileEndpoint,
  github,
  githubFile,
  githubList,
  repository,
} from "./learning-github-api.ts";
import {
  type GitHubDestination,
  type Lesson,
  type Owner,
  type ReviewState,
  renderLesson,
  replacePrinciple,
} from "./learning-types.ts";
import { learningWebLink } from "./learning-web-link.ts";

export interface GitHubReceipt {
  destination: GitHubDestination;
  number: number;
  link: string;
  publishedLine: string;
}

function ownerLogin(value: unknown, owner: Owner): boolean {
  const login = asObject(value)?.login;
  return typeof login === "string" && login.toLowerCase() === owner.github.toLowerCase();
}

function pullReceipt(
  destination: GitHubDestination,
  pull: Record<string, unknown>,
  publishedLine: string
): GitHubReceipt {
  const number = pull.number;
  if (typeof number !== "number" || !Number.isSafeInteger(number) || number < 1)
    throw new Error("Learning pull request has no number");
  return {
    destination,
    number,
    link: `https://github.com/${destination.repo}/pull/${number}`,
    publishedLine,
  };
}

export async function publishGitHub(
  destination: GitHubDestination,
  lesson: Lesson,
  stop: () => Promise<void>
): Promise<GitHubReceipt> {
  const root = repository(destination.repo);
  const base = await defaultBranch(destination.repo);
  const branch = `owner-proxy/learn-${lesson.id.toLowerCase()}`;
  if (!/^owner-proxy\/learn-[0-9a-hjkmnp-tv-z]{26}$/.test(branch))
    throw new Error("Learning branch needs a valid entry ID");
  const marker = `<!-- owner-proxy-learning:${lesson.id} -->`;
  const answerLinks = lesson.answerLinks.map(learningWebLink);
  const publishedLine = renderLesson({ ...lesson, answerLinks });
  const pullPath = `${root}/pulls?state=all&head=${encodeURIComponent(`${destination.repo.split("/")[0]}:${branch}`)}`;
  async function readPull() {
    const matches = await githubList(pullPath);
    if (matches.length > 1) throw new Error("More than one pull request uses the learning branch");
    const pull = matches[0];
    if (
      pull &&
      (typeof pull.body !== "string" ||
        !pull.body.includes(marker) ||
        typeof asObject(pull.user)?.login !== "string" ||
        ownerLogin(pull.user, lesson.owner))
    ) {
      throw new Error("GitHub learning pull request does not belong to the proxy's agent identity");
    }
    return pull;
  }
  let pull = await readPull();
  if (pull?.state === "closed") return pullReceipt(destination, pull, publishedLine);
  const refPath = `${root}/git/ref/heads/${encodeURIComponent(branch)}`;
  if (!(await github(refPath, "GET", undefined, true))) {
    const baseRef = asObject(await github(`${root}/git/ref/heads/${encodeURIComponent(base)}`));
    const sha = asObject(baseRef?.object)?.sha;
    if (typeof sha !== "string") throw new Error("GitHub did not return the learning branch base");
    await stop();
    try {
      await github(`${root}/git/refs`, "POST", { ref: `refs/heads/${branch}`, sha });
    } catch (error) {
      if (!(await github(refPath, "GET", undefined, true))) throw error;
    }
  }
  const file = await githubFile(destination, branch);
  if (!file) throw new Error(`GitHub did not read ${destination.path} before writing it`);
  const next = replacePrinciple(file.text, publishedLine, lesson.previousLine);
  if (next !== file.text) {
    await stop();
    await github(fileEndpoint(destination), "PUT", {
      branch,
      sha: file.sha,
      message: "Record an owner principle",
      content: Buffer.from(next).toString("base64"),
    });
  }
  if (!(await githubFile(destination, branch))?.text.split(/\r?\n/).includes(publishedLine)) {
    throw new Error("The proposed principle did not read back from its GitHub branch");
  }
  if (!pull) {
    await stop();
    const body = `${marker}\n\nReview the proposed principle in \`${destination.path}\`.\n\n${answerLinks.join("\n")}`;
    try {
      await github(`${root}/pulls`, "POST", {
        head: branch,
        base,
        title: "Review an owner principle",
        body,
      });
    } catch (error) {
      pull = await readPull();
      if (!pull) throw error;
    }
    pull ??= await readPull();
  }
  if (!pull) throw new Error("The learning pull request did not read back");
  const receipt = pullReceipt(destination, pull, publishedLine);
  const prPath = `${root}/pulls/${receipt.number}`;
  const requested = asObject(await github(`${prPath}/requested_reviewers`))?.users;
  if (!Array.isArray(requested))
    throw new Error("Could not read the learning pull request's requested reviewers");
  const reviewed = (await githubList(`${prPath}/reviews`)).some((review) =>
    ownerLogin(review.user, lesson.owner)
  );
  if (!reviewed && !requested.some((user) => ownerLogin(user, lesson.owner))) {
    await stop();
    await github(`${prPath}/requested_reviewers`, "POST", { reviewers: [lesson.owner.github] });
    const check = asObject(await github(`${prPath}/requested_reviewers`))?.users;
    if (!Array.isArray(check) || !check.some((user) => ownerLogin(user, lesson.owner))) {
      throw new Error("The owner review request did not read back");
    }
  }
  return receipt;
}

export async function checkGitHub(receipt: GitHubReceipt, owner: Owner): Promise<ReviewState> {
  const root = repository(receipt.destination.repo);
  const prPath = `${root}/pulls/${receipt.number}`;
  const pull = asObject(await github(prPath));
  if (!pull || (pull.state !== "open" && pull.state !== "closed"))
    throw new Error("Learning pull request state is unreadable");
  if (pull.merged !== true) {
    if (pull.state === "closed") {
      const timeline = await githubList(`${root}/issues/${receipt.number}/timeline`);
      const closure = timeline.findLast((entry) => entry.event === "closed");
      if (ownerLogin(closure?.actor, owner))
        return { state: "retired", reason: "owner_rejected_pull_request" };
    }
    const review = (await githubList(`${prPath}/reviews`)).findLast(
      (entry) =>
        ownerLogin(entry.user, owner) &&
        ["CHANGES_REQUESTED", "APPROVED", "DISMISSED"].includes(String(entry.state))
    );
    if (review?.state === "CHANGES_REQUESTED")
      return { state: "retired", reason: "owner_requested_changes" };
    return { state: "active", open: pull.state === "open" };
  }
  const base = await defaultBranch(receipt.destination.repo);
  const hasLine = (file?: { text: string }) =>
    file?.text.split(/\r?\n/).includes(receipt.publishedLine) ?? false;
  if (hasLine(await githubFile(receipt.destination, base, true)))
    return { state: "active", open: false };
  if (typeof pull.merged_at !== "string") throw new Error("Learning merge time is unreadable");
  const query = new URLSearchParams({
    path: receipt.destination.path,
    sha: base,
    since: pull.merged_at,
  });
  const commits = await githubList(`${root}/commits?${query}`);
  for (const commit of commits) {
    const sha = typeof commit.sha === "string" && commit.sha;
    const parents = commit.parents;
    const parent = Array.isArray(parents) && asObject(parents[0])?.sha;
    if (!sha || typeof parent !== "string" || sha === pull.merge_commit_sha) continue;
    if (
      hasLine(await githubFile(receipt.destination, sha, true)) ||
      !hasLine(await githubFile(receipt.destination, parent, true))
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
