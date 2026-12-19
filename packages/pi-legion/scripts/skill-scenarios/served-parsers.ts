// served-parsers.ts OUT COMMIT=SOURCE...: the builds the replay tests take of each commit production
// Dispatch served, and of this checkout, made ahead of the test run (//packages/pi-legion:
// served_parsers and :repository_parsers, Bazel actions that run this with the rules_go SDK's go
// and a declared module tree, and no network): for each COMMIT, from SOURCE, a writable copy of the
// commit's declared source that holds its packages/envoy, and under OUT where servedBuilds places
// them, its Dispatch parser (buildDispatchBlocks), the captured-ask tests' oracle (buildAskOracle)
// and a checkout of the Go sources of the packages the glues read. A pair `repository=SOURCE`
// names the copy of this checkout's declared files instead, whose envoy module it builds under
// OUT where repositoryBuilds places them, stamped REPOSITORY_BUILD. dispatch-fixtures.ts
// servedParser, servedCheckout, servedAskOracle, repositoryParser and their kin read them where
// SKILL_SCENARIOS_SERVED_PARSERS or SKILL_SCENARIOS_REPOSITORY_PARSERS names OUT, in place of
// fetching and building at test time.
import { copyFileSync, existsSync, mkdirSync, readdirSync } from "node:fs";
import path from "node:path";
import { COMMIT_ID } from "@legion/contracts/commit-id";
import { buildAskOracle } from "./ask-oracle";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { DOCUMENT_TEXT_GLUE, selectParserBuild } from "./dispatch-blocks-glue";
import { REPOSITORY_BUILD, repositoryBuilds, servedBuilds } from "./served-checkout";

/** The packages of a checkout's envoy module whose Go sources the glues read (selectParserBuild
 *  reads api, docs and pmdoc, declarationsOf reads model), from the module. */
const READ_PACKAGES = ["api", "docs", "pmdoc", "model"].map((name) =>
  path.join("internal", "dispatch", name)
);

const [out, ...served] = process.argv.slice(2);
if (out === undefined || served.length === 0) {
  console.error("usage: served-parsers.ts OUT (COMMIT=SOURCE | repository=SOURCE)...");
  process.exit(2);
}

/** This checkout's builds under `output` (repositoryBuilds) from `module`, its envoy module: the
 *  tests' parser, the same with the document-text glue's undeclared form, and the oracle in its
 *  `nodes` form. */
function buildRepository(output: string, module: string): void {
  const builds = repositoryBuilds(output);
  mkdirSync(path.dirname(builds.parser), { recursive: true });
  const selection = selectParserBuild(module, REPOSITORY_BUILD);
  buildDispatchBlocks(module, REPOSITORY_BUILD, builds.parser, selection);
  buildDispatchBlocks(module, REPOSITORY_BUILD, builds.undeclaredDocumentText, {
    ...selection,
    forms: { ...selection.forms, documentTextGlue: DOCUMENT_TEXT_GLUE.forms.undeclared.source },
  });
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
