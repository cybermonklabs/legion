import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
<<<<<<< 245d95bf404b012090e3a62035897badec933ea7
import { COMMIT_ID } from "@legion/contracts/commit-id";
import { buildAskOracle } from "./ask-oracle";
import { buildDispatchBlocks } from "./dispatch-blocks";
import { selectParserBuild } from "./dispatch-blocks-glue";
=======
import { ASK_ORACLE_ARGS, type AskOracleForm, askOracleSources } from "./ask-oracle";
import { dispatchBlocksBuild } from "./dispatch-blocks";
>>>>>>> e3b7294bc7c26818aeba674e664f27c3510b68ca
import { REPOSITORY_BUILD, repositoryBuilds, servedBuilds } from "./served-checkout";

const READ_PACKAGES = ["api", "docs", "pmdoc", "model"].map((name) =>
  path.join("internal", "dispatch", name)
);

const [out, ...served] = process.argv.slice(2);
if (out === undefined || served.length === 0) {
  console.error("usage: served-parsers.ts OUT (COMMIT=SOURCE | repository=SOURCE)...");
  process.exit(2);
}

interface PlannedSource {
  readonly at: string;
  readonly name: string;
  readonly text: string;
}

function plan(program: string, sources: readonly PlannedSource[], args: readonly string[]): void {
  const directory = `${program}.build`;
  const inModule = path.join(".served-parsers", path.basename(directory));
  const replace: Record<string, string> = {};
  mkdirSync(path.join(directory, "files"), { recursive: true });
  for (const { at, name, text } of sources) {
    const file = path.join("files", name);
    writeFileSync(path.join(directory, file), text, { flag: "wx" });
    replace[at] = path.join(inModule, file);
  }
  writeFileSync(path.join(directory, "overlay.json"), JSON.stringify({ Replace: replace }));
  writeFileSync(path.join(directory, "args"), args.map((arg) => `${arg}\n`).join(""));
}

function planParser(module: string, commit: string, program: string): void {
  const { replace, args } = dispatchBlocksBuild(module, commit);
  const sources = Object.entries(replace).map(([at, source]) => ({
    at: path.relative(module, at),
    name: path.basename(source),
    text: readFileSync(source, "utf8"),
  }));
  plan(program, sources, args);
}

function planAskOracle(program: string, form: AskOracleForm): void {
  const sources = Object.entries(askOracleSources(form)).map(([at, text]) => ({
    at,
    name: path.basename(at),
    text,
  }));
  plan(program, sources, ASK_ORACLE_ARGS);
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
    const builds = repositoryBuilds(out);
    planParser(module, REPOSITORY_BUILD, builds.parser);
    planAskOracle(builds.askOracleNodes, "nodes");
    continue;
  }
  const builds = servedBuilds(out, commit);
  planParser(module, commit, builds.parser);
  planAskOracle(builds.askOracle, "attributes");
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
}
