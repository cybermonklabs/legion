// served-parsers.ts OUT COMMIT=SOURCE...: the builds the replay tests take of each commit production
// Dispatch served, and of this checkout, made ahead of the test run (//packages/pi-legion:
// served_parsers and :repository_parsers, Bazel actions that run this with the rules_go SDK's go
// and a declared module tree, and no network): for each COMMIT, from SOURCE, a writable copy of the
// commit's declared source that holds its packages/envoy, its Dispatch parser (buildDispatchBlocks)
// under OUT where servedBuilds places it. A pair `repository=SOURCE` names the copy of this
// checkout's declared files instead, whose envoy module it builds under OUT where repositoryBuilds
// places them, stamped REPOSITORY_BUILD. dispatch-fixtures.ts servedParser, repositoryParser and
// their kin read them where SKILL_SCENARIOS_SERVED_PARSERS or SKILL_SCENARIOS_REPOSITORY_PARSERS
// names OUT, in place of fetching and building at test time.
import { existsSync, mkdirSync } from "node:fs";
import path from "node:path";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { DOCUMENT_TEXT_GLUE, selectParserBuild } from "./dispatch-blocks-glue";
import { REPOSITORY_BUILD, repositoryBuilds, servedBuilds } from "./served-checkout";

const [out, ...served] = process.argv.slice(2);
if (out === undefined || served.length === 0) {
  console.error("usage: served-parsers.ts OUT (COMMIT=SOURCE | repository=SOURCE)...");
  process.exit(2);
}

/** This checkout's builds under `output` (repositoryBuilds) from `module`, its envoy module: the
 *  tests' parser and the same with the document-text glue's undeclared form. */
function buildRepository(output: string, module: string): void {
  const builds = repositoryBuilds(output);
  mkdirSync(path.dirname(builds.parser), { recursive: true });
  const selection = selectParserBuild(module, REPOSITORY_BUILD);
  buildDispatchBlocks(module, REPOSITORY_BUILD, builds.parser, selection);
  buildDispatchBlocks(module, REPOSITORY_BUILD, builds.undeclaredDocumentText, {
    ...selection,
    forms: { ...selection.forms, documentTextGlue: DOCUMENT_TEXT_GLUE.forms.undeclared.source },
  });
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
  if (!existsSync(path.join(module, "go.mod"))) {
    console.error(`served-parsers.ts: ${source} holds no packages/envoy/go.mod of ${commit}`);
    process.exit(2);
  }
  if (repository) {
    buildRepository(out, module);
    continue;
  }
  const builds = servedBuilds(out, commit);
  mkdirSync(path.dirname(builds.parser), { recursive: true });
  buildDispatchBlocks(module, commit, builds.parser);
  console.log(`served-parsers.ts: built ${commit}`);
}
