import { copyFileSync, existsSync, mkdirSync, readdirSync, realpathSync } from "node:fs";
import path from "node:path";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { buildAskOracle } from "./ask-oracle";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { BUILD_ENVIRONMENT, environmentOf } from "./dispatch-blocks-environment";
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
    (!repository && !/^[0-9a-f]{40}$/.test(commit)) ||
    !source ||
    rest.length > 0
  ) {
    console.error(
      `served-parsers.ts: ${pair} is no COMMIT=SOURCE, a full commit id and a directory, nor repository=SOURCE`
    );
    process.exit(2);
  }
  const module = path.join(source, "packages", "envoy");
  let sourceRoot: string;
  let moduleFile: string;
  try {
    sourceRoot = realpathSync(source);
    const selected = goOutputSync(["env", "GOMOD"], {
      cwd: module,
      env: { ...environmentOf(BUILD_ENVIRONMENT), GOWORK: "off" },
      quiet: true,
    }).trim();
    if (path.basename(selected) !== "go.mod" || !existsSync(selected))
      throw new Error(`${module} has no owning go.mod`);
    moduleFile = realpathSync(selected);
    const relative = path.relative(sourceRoot, moduleFile);
    if (path.isAbsolute(relative) || relative === ".." || relative.startsWith(`..${path.sep}`))
      throw new Error(`${moduleFile} is outside the selected source ${sourceRoot}`);
  } catch (error) {
    console.error(
      `served-parsers.ts: ${source} has no owning Go module inside its selected source at ${commit}: ${error instanceof Error ? error.message : String(error)}`
    );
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
  const keptModule = path.join(builds.checkout, path.relative(sourceRoot, moduleFile));
  mkdirSync(path.dirname(keptModule), { recursive: true });
  copyFileSync(moduleFile, keptModule);
  for (const relative of READ_PACKAGES) {
    mkdirSync(path.join(kept, relative), { recursive: true });
    for (const name of readdirSync(path.join(module, relative))) {
      if (!name.endsWith(".go") || name.endsWith("_test.go")) continue;
      copyFileSync(path.join(module, relative, name), path.join(kept, relative, name));
    }
  }
  console.log(`served-parsers.ts: built ${commit}`);
}
