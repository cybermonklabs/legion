import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, realpathSync } from "node:fs";
import { isAbsolute, relative, resolve, sep } from "node:path";
import { checks } from "./registry";
import type { PrivacyCheck } from "./registry";
import type { CheckDefinition } from "./ledger";

export type Options = {
  check: string;
  head: string;
  base: string;
  evidenceDir: string;
  requiredCases: string[];
  privateWatchImage?: string;
  privateWatchRevision?: string;
};

const flags: Record<string, string> = {
  "--check": "check", "--head": "head", "--base": "base",
  "--evidence-dir": "evidenceDir", "--required-cases": "requiredCases",
  "--private-watch-image": "privateWatchImage",
  "--private-watch-revision": "privateWatchRevision",
};

export function selectedCheck(id: string): PrivacyCheck {
  const check = checks.find((entry) => entry.id === id);
  if (!check) throw new Error(`unknown check: ${id}`);
  return check;
}

export function validateSelection(check: CheckDefinition, selected: readonly string[]): void {
  if (!selected.length) throw new Error("empty required case set");
  const seen = new Set<string>();
  for (const id of selected) {
    if (seen.has(id)) throw new Error(`duplicate required case: ${id}`);
    if (!check.requiredCases.includes(id)) throw new Error(`unknown required case: ${id}`);
    seen.add(id);
  }
  const missing = check.requiredCases.filter((id) => !seen.has(id));
  if (missing.length) throw new Error(`narrowed required case set; missing: ${missing.join(" ")}`);
}

export function parseOptions(argv: readonly string[]): Options {
  const values: Record<string, string> = {};
  for (let index = 0; index < argv.length; index += 2) {
    const flag = argv[index]!;
    const name = flags[flag];
    if (!name) throw new Error(`unknown option: ${flag}`);
    if (name in values) throw new Error(`duplicate option: ${flag}`);
    const value = argv[index + 1];
    if (value === undefined || value.startsWith("--")) throw new Error(`absent input: ${flag}`);
    values[name] = value;
  }
  for (const name of ["check", "head", "base", "evidenceDir", "requiredCases"]) {
    if (!values[name]?.trim()) throw new Error(`absent input: ${name}`);
  }
  const check = selectedCheck(values.check!);
  for (const name of ["head", "base"]) {
    if (!/^[0-9a-f]{40}$/.test(values[name]!)) throw new Error(`${name} must be a full lowercase commit SHA`);
  }
  const requiredCases = values.requiredCases!.trim().split(/\s+/);
  validateSelection(check, requiredCases);
  if (check.executor === "paired-ci") {
    if (!values.privateWatchImage || !values.privateWatchRevision) throw new Error("absent real-watch image or revision input");
    if (!/^[0-9a-f]{40}$/.test(values.privateWatchRevision)) throw new Error("private-watch revision must be a full commit SHA");
    if (!/^(?:sha256:[0-9a-f]{64}|[^\s]+@sha256:[0-9a-f]{64})$/.test(values.privateWatchImage)) {
      throw new Error("private-watch image must identify immutable image content");
    }
  } else if (values.privateWatchImage !== undefined || values.privateWatchRevision !== undefined) {
    throw new Error("private-watch inputs apply only to the paired-CI check");
  }
  return {
    check: values.check!, head: values.head!, base: values.base!,
    evidenceDir: resolve(values.evidenceDir!), requiredCases,
    ...(values.privateWatchImage ? { privateWatchImage: values.privateWatchImage } : {}),
    ...(values.privateWatchRevision ? { privateWatchRevision: values.privateWatchRevision } : {}),
  };
}

function git(root: string, ...args: string[]): string {
  return execFileSync("git", ["-C", root, ...args], {
    encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 16 * 1024 * 1024,
    env: {
      PATH: process.env.PATH ?? "", HOME: root, GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_CONFIG_NOSYSTEM: "1", GIT_TERMINAL_PROMPT: "0", GIT_OPTIONAL_LOCKS: "0",
    },
  }).trim();
}

/** Resolve existing parents too, so a symlink cannot place scratch/evidence in the checkout. */
export function canonicalPath(path: string): string {
  const absolute = resolve(path);
  if (existsSync(absolute)) return realpathSync(absolute);
  const parent = resolve(absolute, "..");
  if (parent === absolute) throw new Error(`cannot resolve path: ${path}`);
  return resolve(canonicalPath(parent), relative(parent, absolute));
}

export function requireOutside(root: string, path: string): string {
  const cleanRoot = realpathSync(root);
  const target = canonicalPath(path);
  const rel = relative(cleanRoot, target);
  if (rel === "" || (!isAbsolute(rel) && rel !== ".." && !rel.startsWith(`..${sep}`))) {
    throw new Error("work, evidence and private inputs must remain outside the clean checkout");
  }
  return target;
}

export function sourceProvenance(root: string, options: Options, work: string): Record<string, unknown> {
  const head = git(root, "rev-parse", "HEAD");
  if (head !== options.head) throw new Error("--head differs from the checkout HEAD");
  if (git(root, "status", "--porcelain=v1", "--untracked-files=all")) throw new Error("checkout is not clean");
  for (const revision of [options.head, options.base]) {
    if (git(root, "cat-file", "-t", revision) !== "commit") throw new Error(`source object is not a commit: ${revision}`);
  }
  // Existence, not ancestry: a PR's comparison base can advance independently.
  const remote = git(root, "remote", "get-url", "origin");
  if (!/^(?:https:\/\/github\.com\/cybermonklabs\/legion(?:\.git)?|git@github\.com:cybermonklabs\/legion(?:\.git)?)$/.test(remote)) {
    throw new Error("origin must identify the public source repository without embedded credentials");
  }
  // A pushed commit remains a valid input after its branch advances. Ask the public remote for
  // that exact object in a private object store; never fetch into or modify the clean checkout.
  const remoteStore = requireOutside(root, resolve(work, "source-provenance"));
  mkdirSync(remoteStore, { mode: 0o700 });
  const publicEnv = {
    PATH: process.env.PATH ?? "", HOME: remoteStore, GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1", GIT_TERMINAL_PROMPT: "0", GIT_OPTIONAL_LOCKS: "0",
  };
  execFileSync("git", ["init", "--bare", "--quiet", remoteStore], { env: publicEnv, stdio: ["ignore", "pipe", "pipe"] });
  const publicRemote = "https://github.com/cybermonklabs/legion.git";
  const refs = execFileSync("git", ["--git-dir", remoteStore, "ls-remote", "--refs", publicRemote], {
    env: publicEnv, encoding: "utf8", maxBuffer: 16 * 1024 * 1024, stdio: ["ignore", "pipe", "pipe"],
  }).trim().split("\n").filter(Boolean).map((line) => {
    const [sha, ref] = line.split(/\s+/);
    return { sha, ref };
  });
  const pushed = refs.filter((ref) => ref.sha === head);
  execFileSync("git", ["--git-dir", remoteStore, "fetch", "--quiet", "--no-tags", "--filter=tree:0", "--depth=1", publicRemote, head], {
    stdio: ["ignore", "pipe", "pipe"], env: publicEnv,
  });
  const remoteHead = execFileSync("git", ["--git-dir", remoteStore, "rev-parse", "FETCH_HEAD"], { env: publicEnv, encoding: "utf8" }).trim();
  if (remoteHead !== head) throw new Error("remote did not serve the exact pushed head object");
  const baseRefs = refs.filter((ref) => ref.sha === options.base);
  return {
    head, comparison_base: options.base, origin: remote,
    pushed_head_refs: pushed, remote_served_head: remoteHead, comparison_base_refs: baseRefs,
    comparison_base_object: git(root, "show", "-s", "--format=%H %T %P", options.base),
    head_object: git(root, "show", "-s", "--format=%H %T %P", head),
    submission: {
      ci_run: process.env.GITHUB_RUN_ID ?? null, ci_job: process.env.GITHUB_JOB ?? null,
      ci_ref: process.env.GITHUB_REF ?? null, ci_sha: process.env.GITHUB_SHA ?? null,
    },
  };
}
