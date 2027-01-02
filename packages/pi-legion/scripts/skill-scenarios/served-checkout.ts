import { mkdirSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { gitEnvironment } from "./case-patch";
import { ENVOY_MODULE } from "./dispatch-blocks";

export interface ServedBuilds {
  readonly parser: string;
  readonly askOracle: string;
  readonly checkout: string;
}

export function servedBuilds(out: string, commit: string): ServedBuilds {
  const builds = path.join(out, commit);
  return {
    parser: path.join(builds, "dispatch-blocks"),
    askOracle: path.join(builds, "ask-oracle"),
    checkout: path.join(builds, "checkout"),
  };
}

export const REPOSITORY_BUILD = "0".repeat(40);

export interface RepositoryBuilds {
  readonly parser: string;
  readonly askOracleNodes: string;
}

export function repositoryBuilds(out: string): RepositoryBuilds {
  const builds = path.join(out, "repository");
  return {
    parser: path.join(builds, "dispatch-blocks"),
    askOracleNodes: path.join(builds, "ask-oracle-nodes"),
  };
}

export function checkoutServed(
  commit: string,
  directory: string,
  repository = path.resolve(ENVOY_MODULE, "../..")
): void {
  const env = { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file" };
  const git = (cwd: string, ...args: string[]) =>
    spawnWithin(
      { part: `served parser git ${args[0]}`, boundMs: Number.POSITIVE_INFINITY },
      ["git", "-c", "core.hooksPath=/dev/null", ...args],
      { cwd, env }
    );
  if (git(repository, "cat-file", "-e", `${commit}^{commit}`).exitCode !== 0) {
    throw new Error(
      `served commit ${commit} is not in ${repository}, and no test fetches one: name it in ` +
        "//packages/pi-legion:served_parsers (the commit's pinned archive in MODULE.bazel and " +
        "bazel/tools/served-modules/<commit>), whose builds the tests read through " +
        "SKILL_SCENARIOS_SERVED_PARSERS"
    );
  }
  mkdirSync(directory);
  for (const args of [
    ["init", "--quiet", "--template="],
    ["fetch", "--quiet", "--depth=1", "--no-tags", repository, commit],
    ["checkout", "--quiet", "--detach", commit],
  ]) {
    const result = git(directory, ...args);
    if (result.exitCode !== 0)
      throw new Error(
        `git ${args[0]} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
      );
  }
}
