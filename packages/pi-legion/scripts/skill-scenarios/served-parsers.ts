import { copyFileSync, existsSync, mkdirSync, readdirSync } from "node:fs";
import path from "node:path";
import { COMMIT_ID } from "@legion/contracts/commit-id";
import { buildAskOracle } from "./ask-oracle";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { selectParserBuild } from "./dispatch-blocks-glue";
import { REPOSITORY_BUILD, repositoryBuilds, servedBuilds } from "./served-checkout";

const READ_PACKAGES = ["api", "docs", "pmdoc", "model"].map((name) =>
  path.join("internal", "dispatch", name)
);

const [out, ...served] = process.argv.slice(2);
if (out === undefined || served.length === 0) {
  console.error("usage: served-parsers.ts OUT (COMMIT=SOURCE | repository=SOURCE)...");
  process.exit(2);
}

function buildRepository(output: string, module: string): void {
  const builds = repositoryBuilds(output);
  mkdirSync(path.dirname(builds.parser), { recursive: true });
  const selection = selectParserBuild(module, REPOSITORY_BUILD);
  buildDispatchBlocks(module, REPOSITORY_BUILD, builds.parser, selection);
  buildAskOracle(module, builds.askOracleNodes, "nodes");
  console.log("served-parsers.ts: built this checkout");
}

for (const pair of served) {
  const [commit, source, ...rest] = pair.split("=");
  const repository = commit === "repository";
  if (
    commit === undefined ||
    (!repository && !COMMIT_ID.test(commit)) ||
    !source ||
    rest.length > 0
  ) {
    console.error(
      `served-parsers.ts: ${pair} is no COMMIT=SOURCE, a full commit id and a directory, nor repository=SOURCE`
    );
    process.exit(2);
  }
  const module = path.join(source, "packages", "envoy");
  if (!existsSync(path.join(module, "go.mod"))) {
    console.error(`served-parsers.ts: ${source} holds no packages/envoy/go.mod of ${commit}`);
    process.exit(2);
  }
  if (repository) {
    buildRepository(out, module);
    continue;
  }
  const builds = servedBuilds(out, commit);
  for (const program of [builds.parser, builds.askOracle]) {
    mkdirSync(path.dirname(program), { recursive: true });
  }
  buildDispatchBlocks(module, commit, builds.parser);
  buildAskOracle(module, builds.askOracle, "attributes");
  const kept = path.join(builds.checkout, "packages", "envoy");
  mkdirSync(kept, { recursive: true });
  copyFileSync(path.join(module, "go.mod"), path.join(kept, "go.mod"));
  for (const relative of READ_PACKAGES) {
    mkdirSync(path.join(kept, relative), { recursive: true });
    for (const name of readdirSync(path.join(module, relative))) {
      if (!name.endsWith(".go") || name.endsWith("_test.go")) continue;
      copyFileSync(path.join(module, relative, name), path.join(kept, relative, name));
    }
  }
  console.log(`served-parsers.ts: built ${commit}`);
}
