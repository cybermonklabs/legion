import { spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const good = "2ab06800f5d027fa6ca5dabe1693030c4e67f284";
const bad = "9697a5c0507267d47163c4550c00efa045e4c8b9";
const out = "/work/out/scroll-bisect";
const root = process.cwd();
const title = "another tab's issue.page choice closes phone Details";
mkdirSync(out, { recursive: true });

function command(program, args, options = {}) {
  return spawnSync(program, args, {
    cwd: root,
    encoding: "utf8",
    maxBuffer: 100 * 1024 * 1024,
    ...options,
  });
}

function testedRevision() {
  const result = command("git", ["rev-parse", "HEAD"]);
  if (result.status !== 0) throw new Error("cannot read the bisect commit");
  return result.stdout.trim();
}

function checkRevision() {
  const revision = testedRevision();
  const cwd = join(root, "packages/dispatch");
  const baseEnv = { ...process.env, DISPATCH_E2E_PG_BIN: "/usr/lib/postgresql/18/bin", FORCE_COLOR: "0" };
  for (const [name, args] of [
    ["install", ["install", "--frozen-lockfile"]],
    ["contracts", ["run", "build:contracts"]],
    ["web", ["run", "build:web"]],
  ]) {
    const result = command("bun", args, { cwd, env: baseEnv });
    writeFileSync(join(out, `${revision}-${name}.log`), `${result.stdout ?? ""}\n${result.stderr ?? ""}`);
    if (result.status !== 0) {
      console.log(`BISECT ${revision} SKIP ${name} exit=${result.status} signal=${result.signal ?? "none"} error=${result.error?.message ?? "none"}`);
      return 125;
    }
  }

  const json = join(out, `${revision}-playwright.json`);
  const result = command("bunx", [
    "playwright", "test", "--config", "e2e/playwright.config.ts", "--project=chromium",
    "--workers=1", "--retries=0", "--reporter=json", "e2e/issue-page-d.e2e.ts", "--grep", title,
  ], { cwd, env: { ...baseEnv, PLAYWRIGHT_JSON_OUTPUT_FILE: json } });
  writeFileSync(join(out, `${revision}-playwright.log`), `${result.stdout ?? ""}\n${result.stderr ?? ""}`);
  let report;
  try {
    report = JSON.parse(readFileSync(json, "utf8"));
  } catch (error) {
    console.log(`BISECT ${revision} ABORT missing or invalid report exit=${result.status}: ${error}`);
    return 128;
  }
  const found = [];
  function visit(suite) {
    for (const spec of suite.specs ?? []) if (spec.title.includes(title)) found.push(spec);
    for (const child of suite.suites ?? []) visit(child);
  }
  for (const suite of report.suites ?? []) visit(suite);
  const tests = found.flatMap((spec) => spec.tests ?? []);
  if (found.length === 0) {
    console.log(`BISECT ${revision} SKIP row did not run exit=${result.status}`);
    return 125;
  }
  if (found.length !== 1 || tests.length !== 1 || tests[0].projectName !== "chromium") {
    console.log(`BISECT ${revision} ABORT selected=${found.length} tests=${tests.length} exit=${result.status}`);
    return 128;
  }
  const runs = tests[0].results ?? [];
  if (runs.length === 0) {
    console.log(`BISECT ${revision} SKIP row did not run exit=${result.status}`);
    return 125;
  }
  if (runs.length !== 1) {
    console.log(`BISECT ${revision} ABORT attempts=${runs.length} exit=${result.status}`);
    return 128;
  }
  const run = runs[0];
  if (result.status === 0 && run.status === "passed" && report.stats?.expected === 1 && report.stats?.unexpected === 0 && report.stats?.skipped === 0) {
    console.log(`BISECT ${revision} GOOD test passed`);
    return 0;
  }
  const errors = [run.error?.message, ...(run.errors ?? []).map((error) => error.message)]
    .filter(Boolean).join("\n").replace(/\x1b\[[0-9;]*m/g, "");
  const scroll = errors.match(/"window": Array \[\s+0,\s+-\s*(\d+),\s*\+\s*(\d+),/);
  if (scroll) console.log(`WINDOW_SCROLL expected=${scroll[1]} received=${scroll[2]}`);
  if (run.status === "skipped") {
    console.log(`BISECT ${revision} SKIP row did not run`);
    return 125;
  }
  if (result.status === 1 && run.status === "failed" && scroll &&
      errors.includes("the page or a box in it scrolled as another tab replaced the open phone margin host")) {
    console.log(`BISECT ${revision} BAD exit=${result.status} status=${run.status} errors=${JSON.stringify(errors)}`);
    return 1;
  }
  console.log(`BISECT ${revision} ABORT unexpected row result exit=${result.status} status=${run.status} errors=${JSON.stringify(errors)}`);
  return 128;
}

if (process.argv[2] === "test") process.exit(checkRevision());

const driver = "/work/scroll-bisect-driver.mjs";
copyFileSync(join(root, "scratch-scroll-bisect.mjs"), driver);
const shallow = command("git", ["rev-parse", "--is-shallow-repository"]);
if (shallow.status !== 0) throw new Error("cannot determine checkout history");
const fetch = command("git", ["fetch", ...(shallow.stdout.trim() === "true" ? ["--unshallow"] : []), "--filter=blob:none", "origin", "INFRA-6758/hs-ctl/followers-dialog-green"], { stdio: "inherit" });
if (fetch.status !== 0) throw new Error("cannot fetch complete bisect history");
const ancestor = command("git", ["merge-base", "--is-ancestor", good, bad]);
if (ancestor.status !== 0) throw new Error("the requested good commit is not an ancestor of the bad commit");
for (const [revision, expected] of [[good, 0], [bad, 1]]) {
  const checkout = command("git", ["checkout", "--detach", revision], { stdio: "inherit" });
  if (checkout.status !== 0) throw new Error(`cannot check out endpoint ${revision}`);
  const actual = checkRevision();
  console.log(`ENDPOINT ${revision} classifier=${actual} expected=${expected}`);
  if (actual !== expected) throw new Error(`endpoint classifier mismatch at ${revision}`);
}
const start = command("git", ["bisect", "start", bad, good], { stdio: "inherit" });
if (start.status !== 0) throw new Error("cannot start git bisect");
// Do not pre-classify any other commit: git bisect run calls this driver itself.
const bisect = command("git", ["bisect", "run", "bun", driver, "test"], { stdio: "inherit" });
const log = command("git", ["bisect", "log"]);
writeFileSync(join(out, "bisect.log"), `${log.stdout ?? ""}\n${log.stderr ?? ""}`);
console.log(`BISECT_COMPLETE exit=${bisect.status} log=${join(out, "bisect.log")}`);
process.exit(bisect.status ?? 125);
