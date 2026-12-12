// Runs one named browser case of the checkout under $T/src against one build's dashboard, in a
// fresh database and a fresh stack (`e2e/harness-up.ts` with one stack), with one worker and no
// retry. Usage:
//   bun run-case.mjs <out.json> <side> <spec> <grep> [project]
// side names the dashboard $T/builds/dist-<side>; project is the Playwright project (default
// chromium-alone). The case's log goes to $T/logs/<label>.log and its Playwright output to
// $T/results/<label>, without the second copy of each attached profile that Playwright keeps under
// attachments/. A completed case appends {side, spec, grep, project, at, exit, obs[], log, results}
// to out.json, where obs holds each `OBS ` line the case printed and results is <label>.
import { cp, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";

const T = process.env.T;
const root = `${T}/src`;
const cwd = `${root}/packages/dispatch`;
const [out, side, spec, grep, projectArgument] = process.argv.slice(2);
if (!T || !out || !side || !spec || !grep)
  throw new Error("T, out, side, spec and grep are required");
const project = projectArgument || "chromium-alone";
const clean = { ...process.env };
for (const key of [
  "IN_VIEW_AUDIT",
  "PLAYWRIGHT_BASE_URL",
  "DISPATCH_E2E_PG_BIN",
  "DISPATCH_E2E_PG_IMAGE",
  "DISPATCH_E2E_REUSE_SERVERS",
  "DISPATCH_E2E_AGENT_SECRETS_URL",
  "DISPATCH_E2E_REAL_BROKER",
  "DATABASE_URL",
])
  delete clean[key];
clean.DISPATCH_E2E_SERVER_BIN = `${root}/packages/envoy/out/dispatch-e2e-broker/dispatch`;
clean.DISPATCH_E2E_BROKER_BIN_DIR = `${root}/packages/envoy/out/dispatch-e2e-broker`;
// The browsers are the image's own (PLAYWRIGHT_BROWSERS_PATH, set in CI's browser image).
let harness;
let database;
let harnessLog;
async function command(argv, env = clean) {
  const child = Bun.spawn(argv, { cwd, env, stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, text: stdout + stderr };
}
async function stop() {
  if (harness) {
    const running = harness;
    harness = undefined;
    running.kill("SIGTERM");
    await Promise.race([running.exited, Bun.sleep(15_000)]);
    if (running.exitCode === null) running.kill("SIGKILL");
    await running.exited;
    if (harnessLog) await harnessLog;
  }
  if (database) {
    const made = database;
    database = undefined;
    // A backend can go on running a statement of a server the harness has stopped for longer than
    // the 5 s DROP DATABASE waits for other sessions; --force ends it, since a failed drop throws
    // here and the case's row is never saved.
    for (const name of [made, `${made}_broker`]) {
      const dropped = await command([
        "dropdb",
        "-h",
        "127.0.0.1",
        "-p",
        "5433",
        "-U",
        "legion_test",
        "--if-exists",
        "--force",
        name,
      ]);
      if (dropped.code !== 0) throw new Error(`Cannot drop ${name}: ${dropped.text}`);
    }
  }
}
/** Copies the case's Playwright output to $T/results/<label>, which it always makes, less the
 *  attachments/ profile copies; a case that wrote no output leaves the folder empty. */
async function keepResults(label) {
  const dest = join(T, "results", label);
  await mkdir(dest, { recursive: true });
  await cp(join(cwd, "e2e", "test-results"), dest, {
    recursive: true,
    filter: (path) => !(path.includes("/attachments/") && path.endsWith(".cpuprofile")),
  }).catch((error) => {
    if (error.code !== "ENOENT") throw error;
  });
}
for (const signal of ["SIGINT", "SIGTERM"])
  process.on(signal, () => {
    void stop().finally(() => process.exit(1));
  });
const stamp = new Date().toISOString().replace(/[-:.]/g, "").slice(0, 15);
const label = `${stamp}-${side}-${spec.replace(/\W+/g, "_")}-${grep.replace(/\W+/g, "_")}`.slice(
  0,
  120
);
await mkdir(`${T}/logs`, { recursive: true });
const at = new Date().toISOString();
let result;
try {
  await rm(`${cwd}/web/dist`, { recursive: true, force: true });
  await cp(`${T}/builds/dist-${side}`, `${cwd}/web/dist`, { recursive: true });
  database = `timing_${stamp.toLowerCase()}`;
  const made = await command([
    "createdb",
    "-h",
    "127.0.0.1",
    "-p",
    "5433",
    "-U",
    "legion_test",
    database,
  ]);
  if (made.code !== 0) {
    database = undefined;
    throw new Error(made.text);
  }
  harness = Bun.spawn(["bun", "e2e/harness-up.ts"], {
    cwd,
    env: {
      ...clean,
      DATABASE_URL: `postgres://legion_test@127.0.0.1:5433/${database}?sslmode=disable`,
      DISPATCH_E2E_STACK_COUNT: "1",
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  harnessLog = new Response(harness.stderr)
    .text()
    .then((text) => writeFile(`${T}/logs/${label}-harness.log`, text));
  const reader = harness.stdout.getReader();
  const decoder = new TextDecoder();
  const exports = {};
  let seen = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw new Error("Harness ended before it reported readiness");
    seen += decoder.decode(value, { stream: true });
    for (const match of seen.matchAll(/export ([A-Z_0-9]+)=('[^']*'|\S+)/g))
      exports[match[1]] = match[2].replace(/^'(.*)'$/, "$1");
    if (exports.DISPATCH_E2E_REUSE_SERVERS === "1") break;
  }
  void (async () => {
    while (!(await reader.read()).done) {
      /* drain */
    }
  })();
  const run = await command(
    [
      "bunx",
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      `--project=${project}`,
      "--workers=1",
      "--retries=0",
      "--trace=off",
      `e2e/${spec}`,
      "-g",
      grep,
    ],
    { ...clean, ...exports }
  );
  await writeFile(
    `${T}/logs/${label}.log`,
    `Side: ${side}\nSpec: ${spec}\nGrep: ${grep}\nProject: ${project}\nStarted: ${at}\nExit: ${run.code}\n${run.text}`
  );
  const obs = run.text.split("\n").filter((line) => line.startsWith("OBS "));
  await keepResults(label);
  result = {
    side,
    spec,
    grep,
    project,
    at,
    exit: run.code,
    obs,
    log: `${label}.log`,
    results: label,
  };
} finally {
  await stop();
}
let saved = [];
try {
  saved = JSON.parse(await readFile(out, "utf8"));
} catch (error) {
  if (error.code !== "ENOENT") throw error;
}
saved.push(result);
await writeFile(out, JSON.stringify(saved, null, 2));
console.log(
  JSON.stringify({ label, exit: result.exit, obs: result.obs.map((line) => line.slice(0, 300)) })
);
