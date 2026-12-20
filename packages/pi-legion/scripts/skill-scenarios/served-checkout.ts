// The checkout of a commit production Dispatch served, which a served parser is built in outside
// Bazel (dispatch-fixtures.ts servedParser), and where served-parsers.ts puts its builds of that
// commit (servedBuilds) and of this checkout (repositoryBuilds) for dispatch-fixtures.ts to read.
import { mkdirSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { gitEnvironment } from "./case-patch";
import { ENVOY_MODULE } from "./dispatch-blocks";

/** What served-parsers.ts builds of one served commit, where dispatch-fixtures.ts reads it: the
 *  commit's Dispatch parser (buildDispatchBlocks), the captured-ask tests' oracle (buildAskOracle,
 *  its `attributes` form) and a checkout that holds, of the envoy module, its go.mod and the Go
 *  sources of the packages the glues read. */
export interface ServedBuilds {
  readonly parser: string;
  readonly askOracle: string;
  readonly checkout: string;
}

/** Where the builds of `commit` are under `out`, served-parsers.ts's output directory. */
export function servedBuilds(out: string, commit: string): ServedBuilds {
  const builds = path.join(out, commit);
  return {
    parser: path.join(builds, "dispatch-blocks"),
    askOracle: path.join(builds, "ask-oracle"),
    checkout: path.join(builds, "checkout"),
  };
}

/** The commit Bazel's builds of this checkout name (`dispatch-blocks built`): none, Git's null
 *  id. The checkout's commit is no input of //packages/pi-legion:repository_parsers, since a
 *  stamp of it would build the parsers again, and run again every test that holds them, at every
 *  commit; a build outside Bazel names the commit it was built at (dispatch-fixtures.ts). */
export const REPOSITORY_BUILD = "0".repeat(40);

/** What served-parsers.ts builds of this checkout's envoy module, where dispatch-fixtures.ts reads
 *  it: the tests' Dispatch parser (buildDispatchBlocks with the forms selectParserBuild chooses),
 *  the same with the document-text glue's undeclared form, which a replay row builds to call
 *  the upload handler for its refusal (undeclaredDocumentTextParser), and the captured-ask tests'
 *  oracle in its `nodes` form (buildAskOracle). */
export interface RepositoryBuilds {
  readonly parser: string;
  readonly undeclaredDocumentText: string;
  readonly askOracleNodes: string;
}

/** Where the builds of this checkout are under `out`, served-parsers.ts's output directory. */
export function repositoryBuilds(out: string): RepositoryBuilds {
  const builds = path.join(out, "repository");
  return {
    parser: path.join(builds, "dispatch-blocks"),
    undeclaredDocumentText: path.join(builds, "dispatch-blocks-undeclared-document-text"),
    askOracleNodes: path.join(builds, "ask-oracle-nodes"),
  };
}

/** A detached checkout of a served commit from this repository, which must hold it: no test reaches
 * the network. A checkout that does not (CI's depth-1 checkout) reads the commit's builds that
 * //packages/pi-legion:served_parsers made from the commit's declared source, and a commit it does
 * not name is refused, naming where to declare it. The repository is injectable so shallow-checkout
 * tests need no network. The caller owns directory. Synchronous git keeps the checkout inside a kept
 * build's lock. */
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
        "//packages/pi-legion:served_parsers (MODULE.bazel's http_archive of the commit and " +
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
