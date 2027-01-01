import { createHash } from "node:crypto";
import { captureCommand, ghAnswer } from "./commands.ts";
import { field, stringField } from "./json.ts";
import {
  type ArchitectureFile,
  architectureFile,
  architecturePath,
  gitObject,
  trackedBlob,
} from "./judge-architecture-source.ts";
import { requireJudgeReadAnswer, UnreadableJudgeFact } from "./judge-read-failures.ts";

const remoteDeadlineMs = 30_000;
const responseByteLimit = 16 * 1024 * 1024;
const blobByteLimit = 1024 * 1024;

export interface ArchitecturePullRequest {
  item: string;
  revision: unknown;
}

type ReadGitHub = (source: string, suffix: string) => Promise<unknown>;

async function readBranchHead(
  read: ReadGitHub,
  repository: string,
  branch: string
): Promise<string> {
  const encodedBranch = branch.split("/").map(encodeURIComponent).join("/");
  const ref = await read("the architecture branch head", `/git/ref/heads/${encodedBranch}`);
  const object = field(ref, "object");
  const head = stringField(object, "sha");
  if (
    field(ref, "ref") !== `refs/heads/${branch}` ||
    field(object, "type") !== "commit" ||
    !gitObject.test(head)
  ) {
    throw new UnreadableJudgeFact(
      `GitHub did not confirm the architecture branch head in ${repository}`
    );
  }
  return head;
}

async function readReviewBase(
  read: ReadGitHub,
  repository: string,
  pullRequest: ArchitecturePullRequest
): Promise<{ base: string; head: string }> {
  const { item, revision } = pullRequest;
  const url = URL.parse(item);
  const [, itemRepository, number] =
    /^\/([^/]+\/[^/]+)\/pull\/([1-9]\d*)$/.exec(url?.pathname ?? "") ?? [];
  if (
    url?.origin !== "https://github.com" ||
    itemRepository?.toLowerCase() !== repository ||
    !number ||
    !Number.isSafeInteger(Number(number)) ||
    typeof revision !== "string" ||
    !gitObject.test(revision)
  ) {
    throw new UnreadableJudgeFact(
      `Cannot bind the architecture read to a pull request in ${repository}`
    );
  }
  const path = `/pulls/${number}`;
  async function readReview() {
    const review = await read("the pull request's base branch", path);
    const base = field(review, "base");
    const branch = stringField(base, "ref");
    if (
      field(review, "number") !== Number(number) ||
      stringField(field(base, "repo"), "full_name").toLowerCase() !== repository ||
      !branch ||
      stringField(field(review, "head"), "sha") !== revision
    ) {
      throw new UnreadableJudgeFact(
        `GitHub did not confirm the pull request revision and base branch for architecture in ${repository}`
      );
    }
    return { review, base, branch, merged: field(review, "merged"), state: field(review, "state") };
  }
  let snapshot = await readReview();
  if (snapshot.merged === false && snapshot.state === "open") {
    const branch = snapshot.branch;
    const sha = await readBranchHead(read, repository, branch);
    if (sha !== stringField(snapshot.base, "sha")) snapshot = await readReview();
    if (snapshot.merged === false && snapshot.state === "open" && snapshot.branch === branch) {
      if (sha !== revision) return { base: sha, head: revision };
    }
  }
  const { review, base, merged, state } = snapshot;
  if (merged === false && state === "closed") {
    const sha = stringField(base, "sha");
    if (gitObject.test(sha) && sha !== revision) return { base: sha, head: revision };
  }
  if (merged === true && state === "closed") {
    const merge = stringField(review, "merge_commit_sha");
    if (gitObject.test(merge)) {
      const result = await read("the pull request merge commit", `/git/commits/${merge}`);
      const parents = commitParents(result, merge);
      if (parents?.length === 2 && parents[1] === revision && parents[0] !== revision) {
        return { base: parents[0], head: revision };
      }
      if (parents?.length === 1 && parents[0] !== revision) {
        const sha =
          merge === revision
            ? await readFastForwardBase(read, path, revision, parents[0], field(review, "commits"))
            : await readBeforeRewrittenCommits(read, parents[0], revision);
        if (sha) return { base: sha, head: revision };
      }
    }
  }
  throw new UnreadableJudgeFact(
    `GitHub did not confirm the pre-merge base for architecture in ${repository}`
  );
}

async function readBeforeRewrittenCommits(
  read: ReadGitHub,
  parent: string,
  head: string
): Promise<string | undefined> {
  const history = await read(
    "the base shared by the integration parent and the reviewed commit",
    `/compare/${parent}...${head}?per_page=1`
  );
  const base = stringField(field(history, "merge_base_commit"), "sha");
  const status = field(history, "status");
  if (
    stringField(field(history, "base_commit"), "sha") !== parent ||
    !gitObject.test(base) ||
    base === head ||
    (status !== "ahead" && status !== "diverged") ||
    (status === "ahead" && base !== parent)
  ) {
    return undefined;
  }
  return base;
}

function commitParents(commit: unknown, sha: string): string[] | undefined {
  const entries = field(commit, "parents");
  if (field(commit, "sha") !== sha || !Array.isArray(entries)) return undefined;
  const parents = entries.map((entry) => stringField(entry, "sha"));
  return parents.every((parent) => gitObject.test(parent) && parent !== sha) ? parents : undefined;
}

async function readFastForwardBase(
  read: ReadGitHub,
  path: string,
  head: string,
  headParent: string,
  count: unknown
): Promise<string | undefined> {
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 1 || count > 250)
    return undefined;
  const commits = new Map<string, string[]>();
  for (let page = 1; commits.size < count; page++) {
    const list = await read(
      "the fast-forwarded pull request commits",
      `${path}/commits?per_page=100&page=${page}`
    );
    if (!Array.isArray(list) || list.length !== Math.min(100, count - commits.size))
      return undefined;
    for (const commit of list) {
      const sha = stringField(commit, "sha");
      const parents = commitParents(commit, sha);
      if (!gitObject.test(sha) || !parents?.length || commits.has(sha)) return undefined;
      commits.set(sha, parents);
    }
  }
  const confirmedHeadParents = commits.get(head);
  if (confirmedHeadParents?.length !== 1 || confirmedHeadParents[0] !== headParent)
    return undefined;
  const visited = new Set<string>();
  const boundary = new Set<string>();
  const pending = [head];
  for (const sha of pending) {
    if (visited.has(sha)) continue;
    const parents = commits.get(sha);
    if (parents) {
      visited.add(sha);
      pending.push(...parents);
    } else {
      boundary.add(sha);
    }
  }
  if (visited.size === count && boundary.size === 1) return boundary.values().next().value;
  return undefined;
}

export async function readGitHubArchitecture(
  repository: string,
  cut?: string,
  pinned?: string,
  pullRequest?: ArchitecturePullRequest
): Promise<ArchitectureFile[]> {
  const started = performance.now();
  const read = async (source: string, suffix: string): Promise<unknown> => {
    const remaining = Math.ceil(remoteDeadlineMs - (performance.now() - started));
    if (remaining <= 0) throw new Error(`GitHub architecture read timed out in ${repository}`);
    const answer = await captureCommand(
      [
        "gh",
        "api",
        "--hostname",
        "github.com",
        "--method",
        "GET",
        "--include",
        `repos/${repository}${suffix}`,
      ],
      { timeoutMs: Math.min(10_000, remaining) }
    );
    if (answer.timedOut) throw new Error(`GitHub timed out reading ${source} in ${repository}`);
    if (Buffer.byteLength(answer.stdout) > responseByteLimit) {
      throw new Error(`GitHub response is too large for ${source} in ${repository}`);
    }
    const statusAnswer = ghAnswer(answer.stdout, answer.code);
    const answerBody = requireJudgeReadAnswer(`${source} in ${repository}`, statusAnswer, "GitHub");
    if (statusAnswer.status === 204 || statusAnswer.status === 205) return undefined;
    if (typeof answerBody === "string")
      throw new Error(`GitHub returned an unparseable response for ${source} in ${repository}`);
    return answerBody;
  };

  const identity = await read("the repository identity", "");
  const branch = stringField(identity, "default_branch");
  if (stringField(identity, "full_name").toLowerCase() !== repository || !branch) {
    throw new UnreadableJudgeFact(`GitHub did not confirm the expected repository ${repository}`);
  }
  const review = pullRequest && (await readReviewBase(read, repository, pullRequest));
  let snapshot = review ? undefined : pinned;
  if (!snapshot) {
    const head = review?.base ?? (await readBranchHead(read, repository, branch));
    snapshot = head;
    if (cut) {
      const query = new URLSearchParams({ sha: head, until: cut, per_page: "1" });
      const list = await read("the historical architecture commit", `/commits?${query}`);
      snapshot = Array.isArray(list) && list.length === 1 ? stringField(list[0], "sha") : "";
    }
  }
  if (!gitObject.test(snapshot)) {
    throw new UnreadableJudgeFact(
      `No readable architecture revision at the cutoff in ${repository}`
    );
  }
  if (review) {
    const message = `GitHub did not confirm the architecture revision is on the pre-merge base in ${repository}`;
    if (snapshot === review.head) throw new UnreadableJudgeFact(message);
    if (snapshot !== review.base) {
      const history = await read(
        "the architecture snapshot's base ancestry",
        `/compare/${review.base}...${snapshot}?per_page=1`
      );
      if (
        field(history, "status") !== "behind" ||
        stringField(field(history, "base_commit"), "sha") !== review.base ||
        stringField(field(history, "merge_base_commit"), "sha") !== snapshot
      ) {
        throw new UnreadableJudgeFact(message);
      }
    }
  }
  const commit = await read("the architecture commit", `/git/commits/${snapshot}`);
  const tree = stringField(field(commit, "tree"), "sha");
  const commitDate = Date.parse(stringField(field(commit, "committer"), "date"));
  if (
    field(commit, "sha") !== snapshot ||
    !gitObject.test(tree) ||
    !Number.isFinite(commitDate) ||
    (cut && commitDate > Date.parse(cut))
  ) {
    throw new UnreadableJudgeFact(
      `GitHub did not confirm the architecture commit in ${repository}`
    );
  }

  const receipt = await read("the architecture tree", `/git/trees/${tree}?recursive=1`);
  if (field(receipt, "truncated") === true) {
    throw new Error(`GitHub truncated the architecture tree in ${repository}`);
  }
  const entries = field(receipt, "tree");
  if (
    field(receipt, "sha") !== tree ||
    field(receipt, "truncated") !== false ||
    !Array.isArray(entries)
  ) {
    throw new UnreadableJudgeFact(`GitHub did not confirm the architecture tree in ${repository}`);
  }
  const paths = new Set<string>();
  const files: ArchitectureFile[] = [];
  let bytes = 0;
  for (const entry of entries) {
    const path = stringField(entry, "path");
    if (!path) {
      throw new UnreadableJudgeFact(
        `GitHub returned an unreadable path in the architecture tree of ${repository}`
      );
    }
    if (!architecturePath.test(path)) continue;
    if (paths.has(path)) {
      throw new UnreadableJudgeFact(
        `GitHub repeated ${path} in the architecture tree of ${repository}`
      );
    }
    paths.add(path);
    const blob = trackedBlob(
      repository,
      path,
      field(entry, "mode"),
      field(entry, "type"),
      field(entry, "sha"),
      UnreadableJudgeFact
    );
    const size = field(entry, "size");
    if (
      typeof size !== "number" ||
      !Number.isSafeInteger(size) ||
      size < 0 ||
      size > blobByteLimit
    ) {
      throw new UnreadableJudgeFact(
        `GitHub did not give a supported size for ${path} in ${repository}`
      );
    }
    bytes += size;
    if (bytes > responseByteLimit) {
      throw new Error(`GitHub architecture files are too large in ${repository}`);
    }
    const query = new URLSearchParams({ sha: snapshot, path, per_page: "1" });
    const history = await read(`the revision for ${path}`, `/commits?${query}`);
    const last = Array.isArray(history) && history.length === 1 ? history[0] : undefined;
    const revision = stringField(last, "sha");
    const date = stringField(field(field(last, "commit"), "committer"), "date");
    if (!gitObject.test(revision) || !Number.isFinite(Date.parse(date))) {
      throw new UnreadableJudgeFact(
        `GitHub did not confirm the revision for ${path} in ${repository}`
      );
    }
    const content = await read(path, `/git/blobs/${blob}`);
    if (
      field(content, "sha") !== blob ||
      field(content, "encoding") !== "base64" ||
      field(content, "size") !== size
    ) {
      throw new UnreadableJudgeFact(`GitHub did not confirm the blob for ${path} in ${repository}`);
    }
    const base64 = field(content, "content");
    const data = typeof base64 === "string" ? Buffer.from(base64, "base64") : undefined;
    const hash =
      data &&
      createHash(blob.length === 40 ? "sha1" : "sha256")
        .update(`blob ${data.byteLength}\0`)
        .update(data)
        .digest("hex");
    if (!data || data.byteLength !== size || hash !== blob) {
      throw new UnreadableJudgeFact(
        `GitHub returned bytes that do not match the blob for ${path} in ${repository}`
      );
    }
    const text = data.toString("utf8");
    files.push(
      architectureFile(repository, { path, revision, date, blob, text }, cut, UnreadableJudgeFact)
    );
  }
  return files;
}
