// The checkout of a commit production Dispatch served, which the served parsers are built in
// (dispatch-fixtures.ts servedParser, served-parsers.ts), and where served-parsers.ts puts its
// builds of that commit for dispatch-fixtures.ts to read (servedBuilds).
import { mkdirSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { gitEnvironment, PUBLIC_ORIGIN } from "./case-patch";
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

/** A detached checkout of a served commit: from this repository when it holds the commit, else
 * from the public origin. Both origins are injectable so shallow-checkout tests need no network.
 * The caller owns directory. Synchronous git keeps the checkout inside a kept build's lock. */
export function checkoutServed(
  commit: string,
  directory: string,
  repository = path.resolve(ENVOY_MODULE, "../.."),
  fallback = PUBLIC_ORIGIN
): void {
  const env = { ...gitEnvironment, GIT_ALLOW_PROTOCOL: "file:https" };
  const git = (cwd: string, ...args: string[]) =>
    spawnWithin(
      { part: `served parser git ${args[0]}`, boundMs: Number.POSITIVE_INFINITY },
      ["git", "-c", "core.hooksPath=/dev/null", ...args],
      { cwd, env }
    );
  const held = git(repository, "cat-file", "-e", `${commit}^{commit}`).exitCode === 0;
  mkdirSync(directory);
  for (const args of [
    ["init", "--quiet", "--template="],
    ["fetch", "--quiet", "--depth=1", "--no-tags", held ? repository : fallback, commit],
    ["checkout", "--quiet", "--detach", commit],
  ]) {
    const result = git(directory, ...args);
    if (result.exitCode !== 0)
      throw new Error(
        `git ${args[0]} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
      );
  }
}
