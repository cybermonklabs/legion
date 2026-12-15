// served-parsers.ts OUT COMMIT...: the builds the replay tests take of each commit production
// Dispatch served, made ahead of the test run (//packages/pi-legion:served_parsers, a Bazel action
// that runs this with the rules_go SDK's go and the network): for each COMMIT, a checkout of it from
// the public origin (checkoutServed), and under OUT/COMMIT its Dispatch parser (dispatch-blocks,
// buildDispatchBlocks), the captured-ask tests' oracle (ask-oracle, buildAskOracle) and, under
// checkout/, the Go sources of the checkout's packages the glues read. dispatch-fixtures.ts
// servedParser, servedCheckout and servedAskOracle read them where SKILL_SCENARIOS_SERVED_PARSERS
// names OUT, in place of fetching and building at test time.
import { copyFileSync, mkdirSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { buildAskOracle } from "./ask-oracle";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { checkoutServed } from "./served-checkout";

/** The packages of a checkout's envoy module whose Go sources the glues read (selectParserBuild
 *  reads api, docs and pmdoc, declarationsOf reads model), from the module. */
const READ_PACKAGES = ["api", "docs", "pmdoc", "model"].map((name) =>
  path.join("internal", "dispatch", name)
);

const [out, ...commits] = process.argv.slice(2);
if (out === undefined || commits.length === 0) {
  console.error("usage: served-parsers.ts OUT COMMIT...");
  process.exit(2);
}
for (const commit of commits) {
  if (!/^[0-9a-f]{40}$/.test(commit)) {
    console.error(`served-parsers.ts: ${commit} is no full commit id`);
    process.exit(2);
  }
  const work = mkdtempSync(path.join(os.tmpdir(), "served-parsers-"));
  try {
    const checkout = path.join(work, "checkout");
    checkoutServed(commit, checkout);
    const module = path.join(checkout, "packages", "envoy");
    const builds = path.join(out, commit);
    mkdirSync(builds, { recursive: true });
    buildDispatchBlocks(module, commit, path.join(builds, "dispatch-blocks"));
    buildAskOracle(module, builds, false);
    const kept = path.join(builds, "checkout", "packages", "envoy");
    mkdirSync(kept, { recursive: true });
    copyFileSync(path.join(module, "go.mod"), path.join(kept, "go.mod"));
    for (const relative of READ_PACKAGES) {
      mkdirSync(path.join(kept, relative), { recursive: true });
      for (const name of readdirSync(path.join(module, relative))) {
        if (!name.endsWith(".go") || name.endsWith("_test.go")) continue;
        copyFileSync(path.join(module, relative, name), path.join(kept, relative, name));
      }
    }
    // The oracle's build leaves its overlay sources beside it; only the program is a build.
    for (const name of ["oracle-docs.go", "oracle-main.go"]) rmSync(path.join(builds, name));
    console.log(`served-parsers.ts: built ${commit}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
}
