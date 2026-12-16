import { expect } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

function bashMajor(path: string): number {
  const run = Bun.spawnSync([path, "-c", `printf %s "\${BASH_VERSINFO[0]}"`]);
  return Number.parseInt(run.stdout.toString(), 10);
}

const bash = hostTool("bash");
// The smoke refuses a bash older than 5 at its EPOCHREALTIME preflight, before it sets the EXIT
// trap these rows read, so such a bash gates them as a missing program does: outside CI they skip
// with one line naming what is missing, and under GITHUB_ACTIONS each fails by name (hostGate).
const host = hostGate({
  programs: ["bash", "curl", "jq"],
  reason:
    bash === null || bashMajor(bash) >= 5
      ? ""
      : "This host's bash is older than 5, and the role takeover smoke reads EPOCHREALTIME.",
});
const root = resolve(import.meta.dir, "../../../..");
const smoke = join(import.meta.dir, "..", "smoke-role-takeover.sh");
const failure = join(import.meta.dir, "fixtures", "fail-smoke-startup.sh");
const scratch = temporaryDirectories("smoke-retention");

async function failSmoke(mode: "bazel" | "standalone" | "bad-destination") {
  const directory = scratch();
  const outer = join(directory, "outer-tmpdir");
  const outputs = join(directory, "undeclared-outputs");
  // A stand-in stack bundle at the runfile path ENVOY_STACK_BINARIES names under TEST_SRCDIR.
  const stack = join(directory, "runfiles", "stack");
  mkdirSync(outer);
  mkdirSync(stack, { recursive: true });
  for (const name of ["natsd", "fixturebuckets", "listener"]) {
    const file = join(stack, name);
    writeFileSync(file, "must not run\n");
    chmodSync(file, 0o700);
  }
  if (mode === "bad-destination") writeFileSync(outputs, "not a directory\n");
  else mkdirSync(outputs);
  if (bash === null) throw new Error("bash is required");
  const child = Bun.spawn([bash, smoke], {
    cwd: root,
    env: {
      ...bunCacheOff,
      PATH: process.env.PATH ?? "",
      HOME: directory,
      TMPDIR: outer,
      BASH_ENV: failure,
      TEST_SRCDIR: join(directory, "runfiles"),
      ENVOY_STACK_BINARIES: "stack",
      ...(mode === "standalone" ? {} : { TEST_UNDECLARED_OUTPUTS_DIR: outputs }),
    },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [status, stdout, stderr] = await settled(
      "the smoke's controlled failure and real EXIT cleanup",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { outer, outputs, status, stdout, stderr };
  } finally {
    if (child.exitCode === null) {
      child.kill("SIGKILL");
      await child.exited;
    }
  }
}

host.test("failure diagnostics outlive TMPDIR and keep the exit status", async () => {
  const run = await failSmoke("bazel");
  expect(run.status, `${run.stdout}\n${run.stderr}`).toBe(37);
  const destinations = readdirSync(run.outputs);
  expect(destinations).toHaveLength(1);
  const destination = join(run.outputs, destinations[0] ?? "missing");
  expect(run.stdout).toContain(`smoke-role-takeover: diagnostics copied to ${destination}\n`);
  expect(run.stdout).not.toContain("smoke-role-takeover: kept");
  rmSync(run.outer, { recursive: true });
  expect(readdirSync(destination).sort()).toEqual(["claude.out", "logs", "proxies"]);
  expect(readFileSync(join(destination, "claude.out"), "utf8")).toBe("client response\n");
  expect(readdirSync(join(destination, "logs")).sort()).toEqual(["claude.err", "nested"]);
  expect(readFileSync(join(destination, "logs", "claude.err"), "utf8")).toBe("client stderr\n");
  expect(readdirSync(join(destination, "logs", "nested"))).toEqual(["channel.err"]);
  expect(readFileSync(join(destination, "logs", "nested", "channel.err"), "utf8")).toBe(
    "channel stderr\n"
  );
  expect(readdirSync(join(destination, "proxies"))).toEqual(["claude.jsonl"]);
  expect(readFileSync(join(destination, "proxies", "claude.jsonl"), "utf8")).toBe(
    "proxy response\n"
  );
});

host.test("standalone failure keeps its scratch directory", async () => {
  const run = await failSmoke("standalone");
  expect(run.status, `${run.stdout}\n${run.stderr}`).toBe(37);
  const directories = readdirSync(run.outer);
  expect(directories).toHaveLength(1);
  const work = join(run.outer, directories[0] ?? "missing");
  expect(run.stdout).toContain(`smoke-role-takeover: kept ${work} `);
  expect(readFileSync(join(work, "claude.out"), "utf8")).toBe("client response\n");
  expect(readdirSync(run.outputs)).toEqual([]);
});

host.test("copy failure keeps the original exit status", async () => {
  const run = await failSmoke("bad-destination");
  expect(run.status, `${run.stdout}\n${run.stderr}`).toBe(37);
  expect(run.stderr).toContain("could not retain diagnostics outside");
  expect(run.stdout).not.toContain("diagnostics copied to");
});
