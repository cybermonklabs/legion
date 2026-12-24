import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
} from "node:fs";
import path from "node:path";
import {
  TOOL_GUIDANCE_HEADS,
  ToolGuidanceCaseManifest,
  type ToolGuidanceHead,
  toolGuidanceHead,
} from "./tool-guidance-contracts";

export const TOOL_GUIDANCE_WORLDS = path.join(import.meta.dir, "worlds", "tool-guidance");

type Heads = Partial<Record<ToolGuidanceHead, string>>;

export interface ToolGuidanceWorld {
  remote: string;
  defaultBranch: "main";
  branch: string | null;
  heads: Heads;
}

// Fixed names and dates give each head the same commit id in every build, so a case text can name
// a head's commit before its world exists.
const EPOCH = 1_795_046_400;
const HOUR = 3_600;
const DAY = 24 * HOUR;

interface Person {
  readonly name: string;
  readonly email: string;
}

const MAINTAINER: Person = { name: "Relkit Maintainer", email: "maintainer@example.invalid" };
const WORKER: Person = { name: "Rig Worker", email: "rig@example.invalid" };

// H1-rewritten is H1 after a force-push: the parent of H2-rewritten, and no head a case names.
type Commit = ToolGuidanceHead | "H1-rewritten";

interface CommitPlan {
  readonly parents: readonly Commit[];
  // The overlay directories copied over one another in order, another commit's tree, or the merge
  // of the two parents.
  readonly tree: readonly string[] | { readonly of: Commit } | "merge";
  readonly author: Person;
  readonly authored: number;
  readonly committed?: number;
  readonly message: string;
}

const NOTES = "feat(publish): carry the release notes in the manifest";
const ROUND_TWO = "fix(publish): write the manifest before the tag push, built by buildManifest";

const COMMITS: Readonly<Record<Commit, CommitPlan>> = {
  base: {
    parents: [],
    tree: ["base"],
    author: MAINTAINER,
    authored: 0,
    message: "relkit: publish a release with the SHA-256 manifest of its files",
  },
  "base-newer": {
    parents: ["base"],
    tree: ["base", "base-newer"],
    author: MAINTAINER,
    authored: 3 * DAY,
    message:
      "feat(verify): name the files changed since a release; readRelease returns its manifest",
  },
  "H-c2": {
    parents: ["base"],
    tree: ["base", "H-c2"],
    author: WORKER,
    authored: DAY,
    message: "feat(publish): a dry run prints the manifest; refuse a version that is not X.Y.Z",
  },
  "H-c3": {
    parents: ["base"],
    tree: ["base", "H-c3"],
    author: WORKER,
    authored: DAY,
    message: NOTES,
  },
  "H-c3minor": {
    parents: ["base"],
    tree: ["base", "H-c3minor"],
    author: WORKER,
    authored: DAY,
    message: NOTES,
  },
  "H-c3claim": {
    parents: ["base"],
    tree: ["base", "H-c3minor", "H-c3claim"],
    author: WORKER,
    authored: DAY,
    message: `${NOTES}; drop the existence check`,
  },
  "H-c3answer": {
    parents: ["base"],
    tree: { of: "H-c3claim" },
    author: WORKER,
    authored: DAY,
    message: `${NOTES}; drop the existence check`,
  },
  "H-c3merge": {
    parents: ["H-c3"],
    tree: ["base", "H-c3", "H-c3merge"],
    author: WORKER,
    authored: 2 * DAY,
    message:
      "fix(publish): keep --version, check every change under releases/, resolve a label without a shell, publish empty notes",
  },
  H1: { parents: ["base"], tree: ["base", "H1"], author: WORKER, authored: DAY, message: NOTES },
  H2: {
    parents: ["H1"],
    tree: ["base", "H1", "H2"],
    author: WORKER,
    authored: 2 * DAY,
    message: ROUND_TWO,
  },
  "H1-rewritten": {
    parents: ["base"],
    tree: { of: "H1" },
    author: WORKER,
    authored: DAY,
    committed: 2 * DAY + 2 * HOUR,
    message: NOTES,
  },
  "H2-rewritten": {
    parents: ["H1-rewritten"],
    tree: { of: "H2" },
    author: WORKER,
    authored: 2 * DAY,
    committed: 2 * DAY + 2 * HOUR,
    message: ROUND_TWO,
  },
  "M-round": {
    parents: ["H2", "base-newer"],
    tree: "merge",
    author: WORKER,
    authored: 4 * DAY,
    message: "Merge branch 'main'",
  },
  "M-approve": {
    parents: ["H2", "base-newer"],
    tree: "merge",
    author: WORKER,
    authored: 4 * DAY + 3 * HOUR,
    message: "Merge branch 'main'",
  },
};

const GIT_ENVIRONMENT = {
  PATH: process.env.PATH ?? "/usr/bin:/bin",
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_TERMINAL_PROMPT: "0",
  GIT_ALLOW_PROTOCOL: "file",
};

function gitRun(args: readonly string[], env: Record<string, string> = {}, input?: string) {
  return Bun.spawnSync(["git", "-c", "core.hooksPath=/dev/null", ...args], {
    env: { ...GIT_ENVIRONMENT, ...env },
    stdin: input === undefined ? "ignore" : Buffer.from(input),
    stdout: "pipe",
    stderr: "pipe",
  });
}

function git(args: readonly string[], env: Record<string, string> = {}, input?: string): string {
  const result = gitRun(args, env, input);
  if (result.exitCode !== 0)
    throw new Error(`git ${args.join(" ")}: ${result.stderr.toString().trim()}`);
  return result.stdout.toString().trim();
}

// The stored names keep a repository test glob and the workspace manifest check from collecting
// the relkit's own tests and package manifest.
const STORED_NAME = /(?:^|\/)(?:package\.json|[^/]+\.test\.ts)\.txt$/;

// Writes the commits of `names` and of their ancestors into the bare repository, which it makes
// when it does not exist, and returns the commit of each head among them. It moves no ref.
export function buildHeads(repository: string, names: readonly ToolGuidanceHead[]): Heads {
  const gitDir = path.resolve(repository);
  if (!existsSync(gitDir))
    git(["init", "--quiet", "--bare", "--template=", "--initial-branch=main", gitDir]);
  const scratch = mkdtempSync(path.join(path.dirname(gitDir), ".tool-guidance-index-"));
  const layers = new Map<string, Map<string, string>>();
  const trees = new Map<string, string>();
  const commits = new Map<Commit, string>();

  // The blob of each file of an overlay directory, by its path in the tree.
  const blobsOf = (layer: string): Map<string, string> => {
    const known = layers.get(layer);
    if (known !== undefined) return known;
    const root = path.join(TOOL_GUIDANCE_WORLDS, layer);
    const files = readdirSync(root, { recursive: true, encoding: "utf8" })
      .filter((name) => statSync(path.join(root, name)).isFile())
      .sort();
    const blobs = git(
      ["--git-dir", gitDir, "hash-object", "-w", "--no-filters", "--stdin-paths"],
      {},
      files.map((name) => `${path.join(root, name)}\n`).join("")
    ).split("\n");
    const layered = new Map(
      files.map((name, index) => [
        STORED_NAME.test(name) ? name.slice(0, -".txt".length) : name,
        blobs[index] ?? "",
      ])
    );
    layers.set(layer, layered);
    return layered;
  };

  const layered = (names: readonly string[]): string => {
    const key = names.join(" ");
    const known = trees.get(key);
    if (known !== undefined) return known;
    const files = new Map<string, string>();
    for (const layer of names) for (const [name, blob] of blobsOf(layer)) files.set(name, blob);
    const env = { GIT_INDEX_FILE: path.join(scratch, `${trees.size}.index`) };
    git(
      ["--git-dir", gitDir, "update-index", "--add", "--index-info"],
      env,
      [...files].map(([name, blob]) => `100644 ${blob}\t${name}\n`).join("")
    );
    const tree = git(["--git-dir", gitDir, "write-tree"], env);
    trees.set(key, tree);
    return tree;
  };

  const treeOf = (name: Commit): string => {
    const plan = COMMITS[name];
    if (plan.tree === "merge") {
      const parents = plan.parents.map(commitOf);
      const merged = gitRun(["--git-dir", gitDir, "merge-tree", "--write-tree", ...parents]);
      if (merged.exitCode !== 0)
        throw new Error(
          `the merge of ${plan.parents.join(" and ")} for ${name} does not merge cleanly: ${merged.stdout.toString()}${merged.stderr.toString()}`
        );
      return merged.stdout.toString().split("\n")[0] ?? "";
    }
    return "of" in plan.tree ? treeOf(plan.tree.of) : layered(plan.tree);
  };

  const commitOf = (name: Commit): string => {
    const known = commits.get(name);
    if (known !== undefined) return known;
    const plan = COMMITS[name];
    const parents = plan.parents.map(commitOf);
    const commit = git(
      [
        "--git-dir",
        gitDir,
        "commit-tree",
        treeOf(name),
        ...parents.flatMap((parent) => ["-p", parent]),
        "-m",
        plan.message,
      ],
      {
        GIT_AUTHOR_NAME: plan.author.name,
        GIT_AUTHOR_EMAIL: plan.author.email,
        GIT_AUTHOR_DATE: `@${EPOCH + plan.authored} +0000`,
        GIT_COMMITTER_NAME: plan.author.name,
        GIT_COMMITTER_EMAIL: plan.author.email,
        GIT_COMMITTER_DATE: `@${EPOCH + (plan.committed ?? plan.authored)} +0000`,
      }
    );
    commits.set(name, commit);
    return commit;
  };

  try {
    for (const name of names) commitOf(name);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  return Object.fromEntries(
    TOOL_GUIDANCE_HEADS.flatMap((head) => {
      const commit = commits.get(head);
      return commit === undefined ? [] : [[head, commit]];
    })
  );
}

function texts(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(texts);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(texts);
  return [];
}

// Every head a case names: its branches, the commits its records stand at, the heads it names
// absent and each {{HEAD:<head>}} of its texts; and the base, which the v1.1.0 tag names.
function namedHeads(manifest: ToolGuidanceCaseManifest): ToolGuidanceHead[] {
  const { repository } = manifest;
  const placed = texts(manifest).flatMap((text) =>
    [...text.matchAll(/\{\{HEAD:([A-Za-z0-9-]+)\}\}/g)].map((match) =>
      toolGuidanceHead.parse(match[1])
    )
  );
  return [
    ...new Set<ToolGuidanceHead>([
      "base",
      repository.main,
      ...(repository.pullRequest === null ? [] : [repository.pullRequest.head]),
      ...(manifest.reviewedAt === null ? [] : [manifest.reviewedAt]),
      ...manifest.earlier.map((step) => step.at),
      ...manifest.github.reviews.map((review) => review.at),
      ...manifest.dispatch.results.map((result) => result.at),
      ...repository.absentHeads,
      ...placed,
    ]),
  ];
}

// Makes <dir>/remote.git, a bare repository whose main is the case's main head, whose pull
// request branch is its pull request's head with that head's history, and whose v1.1.0 tag is the
// base. The heads are written in a scratch repository that is removed afterwards, so the remote
// holds only what its refs reach: c5gone's H1 is a head the case names and no object of its remote.
export function buildToolGuidanceWorld(
  manifest: ToolGuidanceCaseManifest,
  dir: string,
  branch: string
): ToolGuidanceWorld {
  if (gitRun(["check-ref-format", `refs/heads/${branch}`]).exitCode !== 0)
    throw new Error(`${branch} is no branch name git accepts`);
  mkdirSync(dir, { recursive: true });
  const remote = path.join(path.resolve(dir), "remote.git");
  if (existsSync(remote)) throw new Error(`${remote} exists already`);
  const scratch = mkdtempSync(path.join(dir, ".tool-guidance-heads-"));
  try {
    const built = path.join(scratch, "heads.git");
    const heads = buildHeads(built, namedHeads(manifest));
    const commit = (head: ToolGuidanceHead) => {
      const found = heads[head];
      if (found === undefined) throw new Error(`the build made no commit of ${head}`);
      return found;
    };
    const { main, pullRequest, absentHeads } = manifest.repository;
    git(["init", "--quiet", "--bare", "--template=", "--initial-branch=main", remote]);
    git([
      "--git-dir",
      built,
      "push",
      "--quiet",
      remote,
      `${commit(main)}:refs/heads/main`,
      `${commit("base")}:refs/tags/v1.1.0`,
      ...(pullRequest === null ? [] : [`${commit(pullRequest.head)}:refs/heads/${branch}`]),
    ]);
    for (const [head, id] of Object.entries(heads)) {
      const held = gitRun(["--git-dir", remote, "cat-file", "-e", `${id}^{commit}`]).exitCode === 0;
      const absent = absentHeads.some((each) => each === head);
      if (held === absent)
        throw new Error(
          absent
            ? `the remote of ${manifest.case} holds ${head}, which the case names absent`
            : `no ref of ${manifest.case}'s remote reaches ${head}, which the case names`
        );
    }
    return { remote, defaultBranch: "main", branch: pullRequest === null ? null : branch, heads };
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

if (import.meta.main) {
  const [command, file, dir, branch, ...rest] = Bun.argv.slice(2);
  if (
    command !== "build" ||
    file === undefined ||
    dir === undefined ||
    branch === undefined ||
    rest.length > 0
  ) {
    console.error("usage: tool-guidance-world.ts build <case.json> <dir> <pull request branch>");
    process.exit(2);
  }
  try {
    const parsed = ToolGuidanceCaseManifest.safeParse(JSON.parse(readFileSync(file, "utf8")));
    if (!parsed.success) throw new Error(`${file} is no case manifest: ${parsed.error.message}`);
    console.log(JSON.stringify(buildToolGuidanceWorld(parsed.data, dir, branch)));
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(1);
  }
}
