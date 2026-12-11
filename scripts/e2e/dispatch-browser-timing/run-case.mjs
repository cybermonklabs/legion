// Runs one named browser case of the checkout under $T/src against one build's dashboard, in a
// fresh database and a fresh stack (`e2e/harness-up.ts` with one stack), with one worker and no
// retry. Usage:
//   bun run-case.mjs <out.json> <side> <spec> <grep> [ENV=value ...]
// side names the dashboard $T/builds/dist-<side>; the case's log goes to $T/logs. The case runs in
// the project PROJECT names (default chromium-alone). A completed case appends
// {side, spec, grep, env, at, exit, obs[], log} to out.json, where obs holds each `OBS ` line the
// case printed.
import { cp, mkdir, readFile, rm, writeFile } from "node:fs/promises";

const T = process.env.T;
const root = `${T}/src`;
const cwd = `${root}/packages/dispatch`;
const [out, side, spec, grep, ...pairs] = process.argv.slice(2);
if (!T || !out || !side || !spec || !grep)
  throw new Error("T, out, side, spec and grep are required");
const extra = Object.fromEntries(pairs.map((pair) => pair.split(/=(.*)/s).slice(0, 2)));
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
        name,
      ]);
      if (dropped.code !== 0) throw new Error(`Cannot drop ${name}: ${dropped.text}`);
    }
  }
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
  const project = extra.PROJECT ?? "chromium-alone";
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
    { ...clean, ...exports, ...extra }
  );
  await writeFile(
    `${T}/logs/${label}.log`,
    `Side: ${side}\nSpec: ${spec}\nGrep: ${grep}\nEnv: ${JSON.stringify(extra)}\nStarted: ${at}\nExit: ${run.code}\n${run.text}`
  );
  const obs = run.text.split("\n").filter((line) => line.startsWith("OBS "));
  result = { side, spec, grep, env: extra, at, exit: run.code, obs, log: `${label}.log` };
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
