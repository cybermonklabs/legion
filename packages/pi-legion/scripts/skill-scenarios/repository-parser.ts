// The tests' Dispatch parser (dispatch-blocks.ts): dispatch-blocks.go built from this repository's
// packages/envoy at this repository's commit, which a test file starts building as it loads
// (startRepositoryParser) and its rows open when they first need it (repositoryParser).
//
//   bun repository-parser.ts
//     Builds or opens that parser, as repositoryParser does: the process startRepositoryParser
//     starts.
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import path from "node:path";
import { gitEnvironment } from "./case-patch";
import {
  buildDispatchBlocks,
  type DispatchBlocks,
  ENVOY_MODULE,
  KEPT_PARSERS,
  keptDispatchBlocks,
  keptOrBuilding,
  openDispatchBlocks,
} from "./dispatch-blocks";
import { SOURCE_FILES } from "./dispatch-blocks-glue";

let repository: DispatchBlocks | undefined;
let repositoryKey: { commit: string; key: string } | undefined;

/** The tests' Dispatch parser's build (dispatch-blocks.ts), which every test of the replay that
 * reads or writes blocks answers them with, under the case's schema, and which a test hands a
 * process it starts as SKILL_SCENARIOS_DISPATCH_BLOCKS (owner-cases-run.ts): that variable's build
 * where the test's own process has it, else dispatch-blocks.go built from this repository's
 * packages/envoy at this repository's commit, in place of the commit a case's parser is built at.
 * A build stays in KEPT_PARSERS (keptDispatchBlocks), so parallel workers and later runs share it.
 * An uncommitted change of packages/envoy or SOURCE_FILES adds a digest to the build's key,
 * including untracked files, so a dirty checkout never opens the committed tree's build or
 * another dirty tree's build. The binary still names the repository's actual commit. */
export function repositoryParser(): DispatchBlocks {
  if (repository !== undefined) return repository;
  const given = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  if (given !== undefined && given !== "") {
    repository = openDispatchBlocks(given);
    return repository;
  }
  repositoryKey ??= parserCheckoutKey(ENVOY_MODULE, SOURCE_FILES);
  const { commit, key } = repositoryKey;
  repository = keptDispatchBlocks(KEPT_PARSERS, key, (binary) =>
    buildDispatchBlocks(ENVOY_MODULE, commit, binary)
  );
  return repository;
}

/**
 * Starts repositoryParser's build in a process of its own (this file's command) and returns at
 * once, where KEPT_PARSERS holds neither that build nor a call's lock on it: a test file calls it
 * as it loads, so that it waits for the build only in the rows and hooks that call
 * repositoryParser, which open the build or wait for that process's lock (keptDispatchBlocks).
 * The process's output is dropped: a build that fails releases the lock, and the first call of
 * repositoryParser builds again and throws the build's error.
 */
export function startRepositoryParser(): void {
  const given = process.env.SKILL_SCENARIOS_DISPATCH_BLOCKS;
  if (repository !== undefined || (given !== undefined && given !== "")) return;
  repositoryKey ??= parserCheckoutKey(ENVOY_MODULE, SOURCE_FILES);
  if (keptOrBuilding(KEPT_PARSERS, repositoryKey.key)) return;
  Bun.spawn([process.execPath, import.meta.path], {
    stdin: "ignore",
    stdout: "ignore",
    stderr: "ignore",
  }).unref();
}

/** The real commit and kept-build key of a parser checkout. Tracked changes, including staged
 * ones, and untracked source files distinguish dirty trees without a disposable build directory. */
export function parserCheckoutKey(module: string, sources: readonly string[]) {
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", ...args], { cwd: module, env: gitEnvironment });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} exited ${result.exitCode}`);
    return result.stdout.toString();
  };
  const commit = git("rev-parse", "HEAD").trim();
  const paths = [module, ...sources];
  let key = commit;
  if (git("status", "--porcelain", "--", ...paths) !== "") {
    const digest = createHash("sha256").update(
      git("diff", "--binary", "--no-ext-diff", "--no-textconv", "HEAD", "--", ...paths)
    );
    const untracked = git("ls-files", "--others", "--exclude-standard", "-z", "--", ...paths);
    for (const file of untracked.split("\0").filter(Boolean).sort()) {
      digest
        .update("\0")
        .update(file)
        .update("\0")
        .update(readFileSync(path.resolve(module, file)));
    }
    key = `${commit}-dirty-${digest.digest("hex")}`;
  }
  return { commit, key };
}

if (import.meta.main) repositoryParser();
