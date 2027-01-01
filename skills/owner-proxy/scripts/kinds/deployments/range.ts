import { field, stringField } from "../../lib/json.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, rows, sha } from "./api.ts";
import { type ChangedFile, changedFiles, type ReviewedLine } from "./review-files.ts";

export async function onDefaultBranch(
  api: DeploymentReads,
  commit: string,
  tip: string
): Promise<boolean> {
  if (commit === tip) return true;
  const endpoint = `/compare/${commit}...${tip}?per_page=1`;
  const comparison = await api.json(endpoint);
  const status = stringField(comparison, "status");
  const mergeBase = sha(field(field(comparison, "merge_base_commit"), "sha"));
  if (
    !mergeBase ||
    !["ahead", "behind", "diverged"].includes(status) ||
    (status === "ahead") !== (mergeBase === commit)
  ) {
    throw githubReadError(api.path(endpoint), "did not establish default branch ancestry");
  }
  return status === "ahead";
}

export async function readDefaultBranch(api: DeploymentReads) {
  const repository = await api.json("");
  const defaultBranch = stringField(repository, "default_branch");
  if (!defaultBranch)
    throw githubReadError(api.path(""), "did not identify the repository's default branch");
  const endpoint = `/branches/${encodeURIComponent(defaultBranch)}`;
  const branch = await api.json(endpoint);
  const tip = sha(field(field(branch, "commit"), "sha"));
  if (stringField(branch, "name") !== defaultBranch || !tip)
    throw githubReadError(api.path(endpoint), "did not return the default branch tip");
  return { name: defaultBranch, tip };
}

interface Commit {
  id: string;
  parents: string[];
}

export interface Range {
  firstParent: Commit[];
  files: ChangedFile[];
}

async function readComparison(api: DeploymentReads, base: string, head: string, reviewed: boolean) {
  const commits = new Map<string, Commit>();
  let total: number | undefined;
  let files: Range["files"] | undefined;
  let common: string | undefined;
  const endpoint = `/compare/${base}...${head}?per_page=100`;
  let last = api.path(endpoint);
  for await (const { body: page, path } of api.paginate(endpoint)) {
    last = path;
    try {
      const size = field(page, "total_commits");
      const status = field(page, "status");
      const mergeBase = sha(field(field(page, "merge_base_commit"), "sha"));
      const behind = field(page, "behind_by");
      const ancestor =
        mergeBase === base && behind === 0 && status === (base === head ? "identical" : "ahead");
      const diverged =
        reviewed &&
        mergeBase !== head &&
        mergeBase !== base &&
        status === "diverged" &&
        typeof behind === "number" &&
        Number.isSafeInteger(behind) &&
        behind > 0;
      if (
        sha(field(field(page, "base_commit"), "sha")) !== base ||
        !mergeBase ||
        (!ancestor && !diverged) ||
        (common !== undefined && common !== mergeBase) ||
        typeof size !== "number" ||
        !Number.isSafeInteger(size) ||
        size < 0 ||
        field(page, "ahead_by") !== size ||
        (base === head) !== (size === 0) ||
        (total !== undefined && size !== total)
      ) {
        throw new Error(
          reviewed
            ? "GitHub did not establish the reviewed commit comparison"
            : "GitHub did not prove the preview base is an ancestor of the run head"
        );
      }
      total = size;
      common = mergeBase;
      if (files === undefined) {
        const list = rows(field(page, "files"), "comparison files");
        if (list.length >= 300) throw new Error("GitHub did not enumerate all comparison files");
        files = changedFiles(list);
      }
      for (const row of rows(field(page, "commits"), "comparison commits")) {
        const id = sha(row.sha);
        const parents = rows(row.parents, "commit parents").map((parent) => sha(parent.sha));
        if (
          !id ||
          id === base ||
          id === mergeBase ||
          commits.has(id) ||
          !parents.length ||
          parents.some((parent) => !parent || parent === id) ||
          new Set(parents).size !== parents.length
        ) {
          throw new Error("GitHub returned invalid comparison commits");
        }
        commits.set(id, { id, parents: parents as string[] });
      }
    } catch (error) {
      throw githubReadError(path, error);
    }
  }
  if (
    files === undefined ||
    total !== commits.size ||
    (base === head ? files.length !== 0 : !commits.has(head))
  ) {
    throw githubReadError(last, "did not enumerate the complete commit comparison");
  }
  const reachable = new Set<string>();
  const visit = [head];
  while (visit.length) {
    const id = visit.pop();
    if (id === undefined || reachable.has(id)) continue;
    const commit = commits.get(id);
    if (!commit) continue;
    reachable.add(id);
    for (const parent of commit.parents) visit.push(parent);
  }
  if (reachable.size !== commits.size)
    throw new Error("GitHub returned unrelated comparison commits");
  return { commits, files };
}

export async function readReviewedFiles(
  api: DeploymentReads,
  before: string,
  pr: { number: number; head: string; changedFiles: number | undefined },
  link: string
): Promise<ReviewedLine[]> {
  const { files } = await readComparison(api, before, pr.head, true);
  if (files.length !== pr.changedFiles)
    throw githubReadError(
      api.path(`/compare/${before}...${pr.head}?per_page=100`),
      `did not return the complete file list for pull request ${pr.number}`
    );
  return files.flatMap(({ changes }) => changes.map((change) => ({ change, link })));
}

export async function readRange(api: DeploymentReads, base: string, head: string): Promise<Range> {
  const { commits, files } = await readComparison(api, base, head, false);
  const firstParent: Commit[] = [];
  const seen = new Set<string>();
  for (let id = head; id !== base; ) {
    const commit = commits.get(id);
    const parent = commit?.parents[0];
    if (!commit || !parent || seen.has(id)) {
      throw new Error(
        "GitHub did not prove a first-parent path from the run head to the preview base"
      );
    }
    seen.add(id);
    firstParent.push(commit);
    id = parent;
  }
  return { firstParent: firstParent.reverse(), files };
}
