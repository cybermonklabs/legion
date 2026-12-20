import { spawnSync } from "node:child_process";
import { appendFileSync, copyFileSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const root = process.cwd();
const base = "2ab06800f5d027fa6ca5dabe1693030c4e67f284";
const out = "/work/out/header-details-control";
const negative = "/work/header-details-control";
const spec = "packages/dispatch/e2e/issue-header-sidebar.stub.e2e.ts";
const title = "restored HeaderDetails control checks the sidebar place";
const appended = `\ntest(${JSON.stringify(title)}, async ({ page, scene }) => {\n  await expectSidebarPlace(page, scene, 1440);\n});\n`;
mkdirSync(out, { recursive: true });

function run(program, args, options = {}) {
  return spawnSync(program, args, { cwd: root, encoding: "utf8", maxBuffer: 100 * 1024 * 1024, ...options });
}

function requireCommand(program, args, options = {}) {
  const result = run(program, args, options);
  if (result.status !== 0) throw new Error(`${program} ${args.join(" ")} failed (${result.status}): ${result.stderr ?? ""}`);
  return result.stdout ?? "";
}

requireCommand("git", ["fetch", "--filter=blob:none", "origin", base]);
requireCommand("git", ["worktree", "add", "--detach", negative, "HEAD"]);
for (const file of [
  "packages/dispatch/web/src/features/issue/HeaderDetails.tsx",
  "packages/dispatch/web/src/features/issue/IssueHeader.tsx",
]) {
  const contents = requireCommand("git", ["show", `${base}:${file}`]);
  writeFileSync(join(negative, file), contents);
  const actual = requireCommand("git", ["hash-object", join(negative, file)]).trim();
  const expected = requireCommand("git", ["rev-parse", `${base}:${file}`]).trim();
  if (actual !== expected) throw new Error(`restored bytes differ for ${file}`);
  console.log(`CONTROL_RESTORED ${file} blob=${actual}`);
}
for (const tree of [negative, root]) {
  appendFileSync(join(tree, spec), appended);
  const directory = join(tree, "packages/dispatch/e2e/__recordings__/stub/issue-header-sidebar");
  const scenes = readdirSync(directory).filter((file) => file.endsWith(".scene.json"));
  if (scenes.length !== 1) throw new Error(`${tree}: expected one desktop scene, found ${scenes.length}`);
  const original = scenes[0].slice(0, -".scene.json".length);
  const alias = title.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 120);
  for (const extension of [".har", ".scene.json"]) {
    copyFileSync(join(directory, `${original}${extension}`), join(directory, `${alias}${extension}`));
  }
}

function exercise(tree, name) {
  const cwd = join(tree, "packages/dispatch");
  const env = { ...process.env, FORCE_COLOR: "0" };
  for (const [stage, args] of [
    ["install", ["install", "--frozen-lockfile"]],
    ["contracts", ["run", "build:contracts"]],
    ["web", ["run", "build:web"]],
  ]) {
    const result = run("bun", args, { cwd, env });
    writeFileSync(join(out, `${name}-${stage}.log`), `${result.stdout ?? ""}\n${result.stderr ?? ""}`);
    if (result.status !== 0) throw new Error(`${name} ${stage} failed (${result.status}); see artifact`);
  }
  const json = join(out, `${name}-playwright.json`);
  const result = run("bunx", [
    "playwright", "test", "--config", "e2e/playwright.config.ts", "--project=stub",
    "--workers=1", "--retries=0", "--reporter=json", "e2e/issue-header-sidebar.stub.e2e.ts",
    "--grep", title,
  ], { cwd, env: { ...env, PLAYWRIGHT_JSON_OUTPUT_FILE: json } });
  writeFileSync(join(out, `${name}-playwright.log`), `${result.stdout ?? ""}\n${result.stderr ?? ""}`);
  const report = JSON.parse(readFileSync(json, "utf8"));
  const specs = [];
  function visit(suite) {
    for (const entry of suite.specs ?? []) if (entry.title === title) specs.push(entry);
    for (const child of suite.suites ?? []) visit(child);
  }
  for (const suite of report.suites ?? []) visit(suite);
  const tests = specs.flatMap((entry) => entry.tests ?? []);
  if (specs.length !== 1 || tests.length !== 1 || tests[0].projectName !== "stub") throw new Error(`${name}: wrong test selection`);
  const results = tests[0].results ?? [];
  if (results.length !== 1) throw new Error(`${name}: wrong attempt count`);
  const row = results[0];
  const errors = [row.error?.message, ...(row.errors ?? []).map((error) => error.message)].filter(Boolean).join("\n");
  if (name === "restored") {
    if (result.status !== 1 || row.status !== "failed" || !errors.includes("toBeAttached") || !errors.includes("data-issue-sidebar")) {
      throw new Error(`restored control did not fail on the missing sidebar: ${errors}`);
    }
    console.log("HEADER_DETAILS_CONTROL red: restored base IssueHeader and HeaderDetails, sidebar attachment missing");
  } else {
    if (result.status !== 0 || row.status !== "passed" || report.stats?.expected !== 1 || report.stats?.unexpected !== 0 || report.stats?.skipped !== 0) {
      throw new Error(`positive did not pass: ${errors}`);
    }
    console.log("HEADER_DETAILS_CONTROL green: unmodified head's sidebar placement passed");
  }
}

exercise(negative, "restored");
exercise(root, "head");
