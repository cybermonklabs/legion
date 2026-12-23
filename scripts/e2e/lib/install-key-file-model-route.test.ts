import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { plainPathDirectories, shellQuote } from "./script-functions";

// The key-file route's own installer: unlike the Hawk gateway route, its key command has no mint
// and no cache, so there is nothing to fake — every call is a plain read of a caller-supplied file.
const lib = import.meta.dir;
const dir = temporaryDirectory("install-key-file-test");
const operatorHome = join(dir, "operator-home");
beforeAll(() => {
  mkdirSync(operatorHome);
}, 200_000);
// Every --dest and --key-dir this file hands the installer: it refuses any character in them but
// letters, digits and `_ . / -`, since the profile's `!exec` word carries them, so they come from
// a base that holds no other (plainPathDirectories). The rest of each run, --home and --key-file
// among it, stays under `dir`, the system's tmpdir.
const plainDirectory = plainPathDirectories("install-key-file-test");

// install writes a fresh profile's route from a fresh --key-file. --dest and --key-dir are always
// two different directories (the installer refuses otherwise): --dest gets only the call record,
// which a stage proof keeps as evidence after every outcome; --key-dir gets the key command
// itself, which bakes in --key-file's resolved path and so can read the key for as long as that
// path holds one — the caller's own cleanup must remove it unconditionally, on every outcome,
// which is exactly what this suite's own scrub asserts the installer makes possible.
let installs = 0;
function install(keyContents = "sk-ant-test-key-00000000000000000000000", extra: string[] = []) {
  const run = join(dir, `install-${++installs}`);
  const home = join(run, "omp-home");
  mkdirSync(join(home, ".omp"), { recursive: true });
  const plain = plainDirectory();
  const dest = join(plain, "model-gateway");
  const keyDir = join(plain, "model-gateway-key");
  const keyFile = join(run, "anthropic-key-file");
  writeFileSync(keyFile, `${keyContents}\n`, { mode: 0o600 });
  const result = Bun.spawnSync(
    [
      "bash",
      join(lib, "install-key-file-model-route.sh"),
      "--profile",
      "legion-e2e-test",
      "--home",
      home,
      "--dest",
      dest,
      "--key-dir",
      keyDir,
      "--key-file",
      keyFile,
      ...extra,
    ],
    { env: { PATH: process.env.PATH ?? "", HOME: operatorHome } }
  );
  return { run, home, dest, keyDir, keyFile, keyContents, result };
}

// call runs the key command as Oh My Pi does, in a pane's own working directory.
async function call(keyCommand: string, cwd: string) {
  mkdirSync(cwd, { recursive: true });
  const child = Bun.spawn(["/bin/sh", "-c", `exec ${shellQuote(keyCommand)}`], {
    cwd,
    env: { PATH: process.env.PATH ?? "" },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout: stdout.trim(), stderr };
}

describe("the key-file model route installer", () => {
  test("writes the key command under --key-dir, serves the key, and exits 0", async () => {
    const { keyDir, keyContents, result } = install();
    expect(result.exitCode).toBe(0);
    const keyCommand = result.stdout.toString().trim();
    expect(keyCommand).toBe(join(keyDir, "anthropic-key"));
    expect(existsSync(keyCommand)).toBe(true);
    const served = await call(keyCommand, join(dir, "pane-cwd"));
    expect(served.code).toBe(0);
    expect(served.stdout).toBe(keyContents);
  });

  test("--dest holds only the call record: never the key command, and never the key's own value", async () => {
    const { dest, keyDir, keyContents } = install();
    await call(join(keyDir, "anthropic-key"), join(dir, "pane-cwd-dest-check"));
    const entries = readdirSync(dest).sort();
    expect(entries).toEqual(["anthropic-key.calls", "anthropic-key.log"]);
    // The call record legitimately names --key-file's own path (a diagnostic: where a served call
    // read from), documented in model-gateway-unserved.sh's header — only the key's own value,
    // which nothing here ever needs to log, is the thing --dest must never hold.
    for (const entry of entries) {
      expect(readFileSync(join(dest, entry), "utf8")).not.toContain(keyContents);
    }
  });

  test("refuses --key-dir equal to --dest, so the key command can never land where the call record is kept", () => {
    const run = join(dir, `install-${++installs}`);
    const home = join(run, "omp-home");
    mkdirSync(join(home, ".omp"), { recursive: true });
    const dest = join(plainDirectory(), "model-gateway");
    const keyFile = join(run, "anthropic-key-file");
    writeFileSync(keyFile, "sk-ant-x\n", { mode: 0o600 });
    const result = Bun.spawnSync(
      [
        "bash",
        join(lib, "install-key-file-model-route.sh"),
        "--profile",
        "legion-e2e-test",
        "--home",
        home,
        "--dest",
        dest,
        "--key-dir",
        dest,
        "--key-file",
        keyFile,
      ],
      { env: { PATH: process.env.PATH ?? "", HOME: operatorHome } }
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("--key-dir");
  });

  test("refuses --key-dir nested inside --dest, and --dest nested inside --key-dir", () => {
    const run = join(dir, `install-${++installs}`);
    const home = join(run, "omp-home");
    mkdirSync(join(home, ".omp"), { recursive: true });
    const keyFile = join(run, "anthropic-key-file");
    writeFileSync(keyFile, "sk-ant-x\n", { mode: 0o600 });
    const plain = plainDirectory();
    const dest = join(plain, "model-gateway");
    const nestedKeyDir = join(dest, "key");
    const result = Bun.spawnSync(
      [
        "bash",
        join(lib, "install-key-file-model-route.sh"),
        "--profile",
        "legion-e2e-test",
        "--home",
        home,
        "--dest",
        dest,
        "--key-dir",
        nestedKeyDir,
        "--key-file",
        keyFile,
      ],
      { env: { PATH: process.env.PATH ?? "", HOME: operatorHome } }
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("--key-dir");

    const keyDir = join(plain, "model-gateway-key");
    const nestedDest = join(keyDir, "dest");
    const reversed = Bun.spawnSync(
      [
        "bash",
        join(lib, "install-key-file-model-route.sh"),
        "--profile",
        "legion-e2e-test",
        "--home",
        home,
        "--dest",
        nestedDest,
        "--key-dir",
        keyDir,
        "--key-file",
        keyFile,
      ],
      { env: { PATH: process.env.PATH ?? "", HOME: operatorHome } }
    );
    expect(reversed.exitCode).toBe(2);
    expect(reversed.stderr.toString()).toContain("--dest");
  });

  test("refuses with no --key-dir at all", () => {
    const run = join(dir, `install-${++installs}`);
    const home = join(run, "omp-home");
    mkdirSync(join(home, ".omp"), { recursive: true });
    const keyFile = join(run, "anthropic-key-file");
    writeFileSync(keyFile, "sk-ant-x\n", { mode: 0o600 });
    const result = Bun.spawnSync(
      [
        "bash",
        join(lib, "install-key-file-model-route.sh"),
        "--profile",
        "legion-e2e-test",
        "--home",
        home,
        "--dest",
        join(plainDirectory(), "model-gateway"),
        "--key-file",
        keyFile,
      ],
      { env: { PATH: process.env.PATH ?? "", HOME: operatorHome } }
    );
    expect(result.exitCode).toBe(2);
    expect(result.stderr.toString()).toContain("--key-dir is required");
  });

  test("removing --key-dir (the caller's own unconditional cleanup) leaves nothing under --dest that can serve the key", async () => {
    const { dest, keyDir, keyContents } = install();
    rmSync(keyDir, { recursive: true, force: true });
    expect(existsSync(dest)).toBe(true);
    for (const entry of readdirSync(dest)) {
      expect(entry).not.toBe("anthropic-key");
      expect(readFileSync(join(dest, entry), "utf8")).not.toContain(keyContents);
    }
  });

  test("models.yml's !exec names the key command under --key-dir, not --dest", () => {
    const { home, keyDir } = install();
    const modelsYml = readFileSync(
      join(home, ".omp/profiles/legion-e2e-test/agent/models.yml"),
      "utf8"
    );
    expect(modelsYml).toContain(join(keyDir, "anthropic-key"));
  });

  test("config.yml shuts Oh My Pi's first-run setup wizard, which would hold an interactive session", () => {
    const { home, result } = install();
    expect(result.exitCode).toBe(0);
    const config = Bun.YAML.parse(
      readFileSync(join(home, ".omp/profiles/legion-e2e-test/agent/config.yml"), "utf8")
    ) as { startup?: unknown };
    expect(config.startup).toEqual({ setupWizard: false });
  });

  test("--model pins every model role and the enabled list to that anthropic model", () => {
    const { home, result } = install(undefined, ["--model", "anthropic/claude-stand-in-5"]);
    expect(result.exitCode).toBe(0);
    const config = Bun.YAML.parse(
      readFileSync(join(home, ".omp/profiles/legion-e2e-test/agent/config.yml"), "utf8")
    ) as { enabledModels?: unknown; modelRoles?: Record<string, unknown> };
    expect(config.enabledModels).toEqual(["anthropic/claude-stand-in-5"]);
    const roles = Object.values(config.modelRoles ?? {});
    expect(roles.length).toBeGreaterThan(0);
    for (const model of roles) expect(model).toBe("anthropic/claude-stand-in-5");
  });

  test("refuses --model of another provider, and writes no profile", () => {
    const { home, result } = install(undefined, ["--model", "openai/gpt-stand-in"]);
    expect(result.exitCode).not.toBe(0);
    expect(result.stderr.toString()).toContain(
      "--model openai/gpt-stand-in is no model of the anthropic provider"
    );
    expect(existsSync(join(home, ".omp/profiles/legion-e2e-test/agent/config.yml"))).toBe(false);
  });
});
