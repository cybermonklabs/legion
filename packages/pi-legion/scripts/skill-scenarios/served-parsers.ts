import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { ASK_ORACLE_ARGS, type AskOracleForm, askOracleSources } from "./ask-oracle";
import { dispatchBlocksBuild } from "./dispatch-blocks";
import {
  BUILD_ENVIRONMENT,
  environmentOf,
  envoyImportPrefix,
  physicalFile,
} from "./dispatch-blocks-environment";
import { REPOSITORY_BUILD, repositoryBuilds, servedBuilds } from "./served-checkout";

const API = path.join("internal", "dispatch", "api");
const READ_PACKAGES = [
  API,
  ...["docs", "pmdoc", "model"].map((name) => path.join("internal", "dispatch", name)),
];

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
  const scratch = mkdtempSync(path.join(os.tmpdir(), "served-parsers-overlay-"));
  try {
    const { replace, args } = dispatchBlocksBuild(module, commit, scratch);
    const sources = Object.entries(replace).map(([at, source]) => ({
      at: path.relative(module, at),
      name: path.basename(source),
      text: readFileSync(source, "utf8"),
    }));
    plan(program, sources, args);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

function planAskOracle(module: string, program: string, form: AskOracleForm): void {
  const sources = Object.entries(askOracleSources(form, envoyImportPrefix(module))).map(
    ([at, text]) => ({ at, name: path.basename(at), text })
  );
  plan(program, sources, ASK_ORACLE_ARGS);
}

// A served build can hold the handlers in package api alone or in packages under it.
function keepPackages(module: string, kept: string, relative: string): void {
  mkdirSync(path.join(kept, relative), { recursive: true });
  for (const entry of readdirSync(path.join(module, relative), { withFileTypes: true })) {
    const at = path.join(relative, entry.name);
    if (entry.isDirectory()) {
      if (relative === API && entry.name !== "tests" && entry.name !== "apitest")
        keepPackages(module, kept, at);
    } else if (entry.name.endsWith(".go") && !entry.name.endsWith("_test.go")) {
      copyFileSync(path.join(module, at), path.join(kept, at));
    }
  }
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
    moduleFile = physicalFile(selected);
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
    const builds = repositoryBuilds(out);
    planParser(module, REPOSITORY_BUILD, builds.parser);
    planAskOracle(module, builds.askOracleNodes, "ownType");
    continue;
  }
  const builds = servedBuilds(out, commit);
  planParser(module, commit, builds.parser);
  planAskOracle(module, builds.askOracle, "attributes");
  const kept = path.join(builds.checkout, "packages", "envoy");
  mkdirSync(kept, { recursive: true });
  const keptModule = path.join(builds.checkout, path.relative(sourceRoot, moduleFile));
  mkdirSync(path.dirname(keptModule), { recursive: true });
  copyFileSync(moduleFile, keptModule);
  for (const relative of READ_PACKAGES) keepPackages(module, kept, relative);
}
