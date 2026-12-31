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
import { UnreadableJudgeFact } from "./judge-read-failures.ts";

const remoteDeadlineMs = 30_000;
const responseByteLimit = 16 * 1024 * 1024;
const blobByteLimit = 1024 * 1024;

export interface ArchitecturePullRequest {
  item: string;
  revision: unknown;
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
    const { status, body } = ghAnswer(answer.stdout, answer.code);
    if (status !== 200) {
      const message = `GitHub could not read ${source} in ${repository} (HTTP ${status})`;
      if (status === 404 || status === 410) throw new UnreadableJudgeFact(message);
      throw new Error(message);
    }
    if (typeof body === "string")
      throw new Error(`GitHub returned an unparseable response for ${source} in ${repository}`);
    return body;
  };

  const identity = await read("the repository identity", "");
  let branch = stringField(identity, "default_branch");
  if (stringField(identity, "full_name").toLowerCase() !== repository || !branch) {
    throw new UnreadableJudgeFact(`GitHub did not confirm the expected repository ${repository}`);
  }
  if (pullRequest) {
    const url = URL.parse(pullRequest.item);
    const [, itemRepository, number] =
      /^\/([^/]+\/[^/]+)\/pull\/([1-9]\d*)$/.exec(url?.pathname ?? "") ?? [];
    if (
      url?.origin !== "https://github.com" ||
      itemRepository?.toLowerCase() !== repository ||
      !number ||
      !Number.isSafeInteger(Number(number)) ||
      typeof pullRequest.revision !== "string" ||
      !gitObject.test(pullRequest.revision)
    ) {
      throw new UnreadableJudgeFact(
        `Cannot bind the architecture read to a pull request in ${repository}`
      );
    }
    const review = await read("the pull request's base branch", `/pulls/${number}`);
    const base = field(review, "base");
    branch = stringField(base, "ref");
    if (
      field(review, "number") !== Number(number) ||
      stringField(field(base, "repo"), "full_name").toLowerCase() !== repository ||
      !branch
    ) {
      throw new UnreadableJudgeFact(
        `GitHub did not confirm the pull request's base branch in ${repository}`
      );
    }
    if (stringField(field(review, "head"), "sha") !== pullRequest.revision)
      throw new Error(`The pull request head moved before the architecture read in ${repository}`);
  }
  let snapshot = pullRequest ? undefined : pinned;
  if (!snapshot) {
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
      field(entry, "sha")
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
    files.push(architectureFile(repository, { path, revision, date, blob, text }, cut));
  }
  return files;
}
