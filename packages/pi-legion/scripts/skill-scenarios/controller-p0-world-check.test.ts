import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, RIG_STEP, SCRIPT_RUN } from "./test-limit";

setDefaultTimeout(fileRowLimit(RIG_STEP, SCRIPT_RUN));

const script = path.join(import.meta.dir, "controller-p0-world-check.ts");
const freshDir = temporaryDirectories("controller-p0-world-check");
const broker = "https://not-a-broker.invalid/pane-fixture-value";

function settingsPath(home: string) {
  const file = path.join(home, ".config/agent-secrets/config");
  mkdirSync(path.dirname(file), { recursive: true });
  return file;
}

function world() {
  const run = freshDir();
  const dir = (name: string) => {
    const dir = path.join(run, name);
    mkdirSync(dir);
    return dir;
  };
  const shim = dir("shim");
  const fixed = dir("fixed");
  const home = dir("pane home");
  const passwd = dir("passwd-home");
  const processHome = dir("process-home");
  const cwd = dir("cwd");
  const pane = path.join(run, "pane.env");
  const marker = path.join(run, "executed");
  const executable = (dir: string) => {
    const file = path.join(dir, "agent-secrets");
    writeFileSync(file, `#!/bin/sh\ntouch "${marker}"\n`, { mode: 0o700 });
    return file;
  };
  const shimFile = executable(shim);
  function check(reason = "", lines: string[] = []) {
    const text = [`HOME=${home}`, `PATH=${shim}`, ...lines].join("\n");
    writeFileSync(pane, text, { mode: 0o600 });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
      [process.execPath, "--no-env-file", script, pane, shim, fixed, passwd],
      { cwd: run, env: { ...bunCacheOff, HOME: processHome, AGENT_SECRETS_URL: broker } }
    );
    expect({
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    }).toEqual({
      code: reason ? 1 : 0,
      stdout: "",
      stderr: reason ? `${reason}\n` : "",
    });
    expect(existsSync(marker)).toBe(false);
    expect(readFileSync(pane, "utf8")).toBe(text);
  }
  return { shim, shimFile, fixed, home, passwd, cwd, marker, dir, executable, check };
}

test("T47: controller-p0 world check names the path, variable or settings file and prints no values", () => {
  {
    const w = world();
    w.check();
    const alias = w.dir("alias");
    symlinkSync(w.shimFile, path.join(alias, "agent-secrets"));
    symlinkSync(w.shimFile, path.join(w.fixed, "agent-secrets"));
    const directory = w.dir("directory");
    mkdirSync(path.join(directory, "agent-secrets"));
    const nonexecutable = w.dir("nonexecutable");
    writeFileSync(path.join(nonexecutable, "agent-secrets"), "not executable\n", { mode: 0o600 });
    // Both assignments replace earlier ones, and HOME is not shell code. Only the pane's PATH
    // and homes matter, not the invoking process's broker environment or working directory.
    w.check("", [
      `PATH=${directory}:${nonexecutable}:${alias}`,
      `HOME=${w.home}$(touch "${w.marker}")`,
      "AGENT_SECRETS_PERSON=not-an-address=with-an-equals-sign",
    ]);
    w.check(`the pane PATH cannot reach the agent-secrets shim: ${w.shimFile}`, [
      `PATH=${directory}`,
    ]);
  }
  {
    const w = world();
    const other = w.executable(w.dir("other bin"));
    w.check(`another agent-secrets executable: ${other}`, [
      `PATH=${w.shim}:${path.dirname(other)}`,
    ]);
    // A later PATH overrides the one that would reach the other executable.
    w.check("", [`PATH=${path.dirname(other)}:${w.shim}`, `PATH=${w.shim}`]);
    expect(statSync(other).mode & 0o777).toBe(0o700);
  }
  {
    const w = world();
    mkdirSync(path.join(w.cwd, "relative"));
    const other = w.executable(path.join(w.cwd, "relative"));
    w.check(`another agent-secrets executable: ${other}`, [`PATH=${w.shim}:relative`]);
    const inCwd = w.executable(w.cwd);
    w.check(`another agent-secrets executable: ${inCwd}`, [`PATH=${w.shim}:`]);
  }
  {
    const w = world();
    const other = w.executable(w.fixed);
    w.check(`another agent-secrets executable: ${other}`);
    expect(statSync(other).mode & 0o777).toBe(0o700);
  }
  {
    const w = world();
    for (const name of [
      "AGENT_SECRETS_URL",
      "DISPATCH_TOKEN_BROKER",
      "AGENT_SECRETS_HELPER_SOCK",
      "AGENT_SECRETS_APPROVE_URL",
      "AGENT_SECRETS_X_HOST",
    ]) {
      w.check(`the pane environment sets ${name}`, [`${name}=${broker}`]);
    }
    w.check("the pane environment sets AGENT_SECRETS_URL", ["AGENT_SECRETS_URL="]);
  }
  {
    const w = world();
    const paneConfig = settingsPath(w.home);
    const passwdConfig = settingsPath(w.passwd);
    const text = ` # AGENT_SECRETS_URL=${broker}\nOTHER_KEY=${broker}\n AGENT_SECRETS_URL = \t\n`;
    writeFileSync(paneConfig, text, { mode: 0o600 });
    w.check();
    writeFileSync(paneConfig, `${text} AGENT_SECRETS_URL = ${broker}  \n`);
    w.check(`the settings file names a broker: ${paneConfig}`);
    expect(readFileSync(paneConfig, "utf8")).toBe(`${text} AGENT_SECRETS_URL = ${broker}  \n`);
    // The copied pane home is no longer the last HOME, but the passwd home is always checked.
    w.check("", [`HOME=${w.dir("replacement-home")}`]);
    writeFileSync(passwdConfig, `AGENT_SECRETS_URL=${broker}`, { mode: 0o600 });
    w.check(`the settings file names a broker: ${passwdConfig}`, [`HOME=${w.dir("clean-home")}`]);
  }
  {
    const w = world();
    const file = settingsPath(w.home);
    const fifo = spawnWithin({ ...RIG_STEP, part: "mkfifo" }, ["mkfifo", file]);
    expect(fifo.exitCode).toBe(0);
    w.check(`the settings file is not a regular file: ${file}`);
  }
});
