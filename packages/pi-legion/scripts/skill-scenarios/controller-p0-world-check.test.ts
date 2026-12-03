import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, RIG_STEP, SCRIPT_RUN } from "./test-limit";

setDefaultTimeout(fileRowLimit(SCRIPT_RUN));

const script = path.join(import.meta.dir, "controller-p0-world-check.ts");
const freshDir = temporaryDirectories("controller-p0-world-check");
const broker = `https://broker.invalid/${fixtureSecret("pane")}`;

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

test("T47: accepts a clean pane", () => {
  world().check();
});

test("T47: uses the last literal pane assignments and ignores the invoking process's broker", () => {
  const w = world();
  const alias = w.dir("alias");
  symlinkSync(w.shimFile, path.join(alias, "agent-secrets"));
  symlinkSync(w.shimFile, path.join(w.fixed, "agent-secrets"));
  const directory = w.dir("directory");
  mkdirSync(path.join(directory, "agent-secrets"));
  const nonexecutable = w.dir("nonexecutable");
  writeFileSync(path.join(nonexecutable, "agent-secrets"), "", { mode: 0o600 });
  w.check("", [
    `PATH=${directory}:${nonexecutable}:${alias}`,
    `HOME=${w.home}$(touch "${w.marker}")`,
    "AGENT_SECRETS_PERSON=not-an-address=with-an-equals-sign",
  ]);
});

test("T47: refuses a PATH that cannot reach the shim", () => {
  const w = world();
  symlinkSync(w.shimFile, path.join(w.fixed, "agent-secrets"));
  const directory = w.dir("directory");
  mkdirSync(path.join(directory, "agent-secrets"));
  w.check(`the pane PATH cannot reach the agent-secrets shim: ${w.shimFile}`, [
    `PATH=${directory}`,
  ]);
});

test("T47: refuses another executable even after the shim in PATH", () => {
  const w = world();
  const other = w.executable(w.dir("other bin"));
  w.check(`another agent-secrets executable: ${other}`, [`PATH=${w.shim}:${path.dirname(other)}`]);
});

test("T47: ignores another executable on an overridden PATH", () => {
  const w = world();
  const other = w.executable(w.dir("other bin"));
  w.check("", [`PATH=${path.dirname(other)}:${w.shim}`, `PATH=${w.shim}`]);
  expect(statSync(other).mode & 0o777).toBe(0o700);
});

test("T47: resolves a relative PATH entry against the pane's working directory", () => {
  const w = world();
  mkdirSync(path.join(w.cwd, "relative"));
  const other = w.executable(path.join(w.cwd, "relative"));
  w.check(`another agent-secrets executable: ${other}`, [`PATH=${w.shim}:relative`]);
});

test("T47: checks the pane's working directory for an empty PATH entry", () => {
  const w = world();
  const inCwd = w.executable(w.cwd);
  w.check(`another agent-secrets executable: ${inCwd}`, [`PATH=${w.shim}:`]);
});

test("T47: refuses another executable in the fixed directory without changing its mode", () => {
  const w = world();
  const other = w.executable(w.fixed);
  w.check(`another agent-secrets executable: ${other}`);
  expect(statSync(other).mode & 0o777).toBe(0o700);
});

test("T47: refuses an executable from an enabled plugin profile entry without naming its path", () => {
  const w = world();
  const packageDir = w.dir("test-profile-package");
  const bin = path.join(packageDir, "bin");
  mkdirSync(bin);
  const other = path.join(bin, "agent-secrets");
  writeFileSync(other, '#!/bin/sh\n: > "$0.launched"\n', { mode: 0o700 });

  const run = path.dirname(w.cwd);
  const listing = path.join(run, "plugin-list.json");
  writeFileSync(
    listing,
    JSON.stringify({
      npm: [
        {
          name: "test-profile-package",
          version: "1.0.0",
          path: packageDir,
          enabled: true,
          manifest: { version: "1.0.0" },
          enabledFeatures: null,
        },
      ],
      marketplace: [],
    })
  );
  const pane = path.join(run, "pane.env");
  writeFileSync(pane, `HOME=${w.home}\nPATH=${w.shim}\n`, { mode: 0o600 });

  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
    [process.execPath, "--no-env-file", script, pane, w.shim, w.fixed, w.passwd, listing],
    { cwd: run, env: { ...bunCacheOff } }
  );
  expect({
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  }).toEqual({
    code: 1,
    stdout: "",
    stderr: "another agent-secrets executable in a plugin bin directory\n",
  });
  expect(existsSync(`${other}.launched`)).toBe(false);
  expect(existsSync(w.marker)).toBe(false);
});

test.each([
  "AGENT_SECRETS_URL",
  "DISPATCH_TOKEN_BROKER",
  "AGENT_SECRETS_HELPER_SOCK",
  "AGENT_SECRETS_APPROVE_URL",
  "AGENT_SECRETS_X_HOST",
])("T47: refuses a pane that sets %s without showing its value", (name) => {
  world().check(`the pane environment sets ${name}`, [`${name}=${broker}`]);
});

test("T47: refuses an empty AGENT_SECRETS_URL in the pane environment", () => {
  world().check("the pane environment sets AGENT_SECRETS_URL", ["AGENT_SECRETS_URL="]);
});

const benignSettings = ` # AGENT_SECRETS_URL=${broker}\nOTHER_KEY=${broker}\n AGENT_SECRETS_URL = \t\n`;
const brokerLine = ` AGENT_SECRETS_URL = ${broker}  \n`;
const brokerSettings = benignSettings + brokerLine;

test("T47: ignores comments, unrelated settings and a blank broker setting", () => {
  const w = world();
  writeFileSync(settingsPath(w.home), benignSettings, { mode: 0o600 });
  w.check();
});

test("T47: names the pane settings file, not its broker value, and leaves it unchanged", () => {
  const w = world();
  const paneConfig = settingsPath(w.home);
  writeFileSync(paneConfig, brokerSettings, { mode: 0o600 });
  w.check(`the settings file names a broker: ${paneConfig}`);
  expect(readFileSync(paneConfig, "utf8")).toBe(brokerSettings);
});

test("T47: ignores broker settings in an overridden pane HOME", () => {
  const w = world();
  writeFileSync(settingsPath(w.home), brokerSettings, { mode: 0o600 });
  w.check("", [`HOME=${w.dir("replacement-home")}`]);
});

test("T47: checks the passwd home even with a clean pane HOME", () => {
  const w = world();
  writeFileSync(settingsPath(w.home), brokerSettings, { mode: 0o600 });
  const passwdConfig = settingsPath(w.passwd);
  writeFileSync(passwdConfig, brokerLine, { mode: 0o600 });
  w.check(`the settings file names a broker: ${passwdConfig}`, [`HOME=${w.dir("clean-home")}`]);
});

describe("settings FIFO", () => {
  const limit = fileRowLimit(RIG_STEP, SCRIPT_RUN);
  test(
    "T47: refuses a settings FIFO without reading it",
    () => {
      const w = world();
      const file = settingsPath(w.home);
      const fifo = spawnWithin({ ...RIG_STEP, part: "mkfifo" }, ["mkfifo", file]);
      expect(fifo.exitCode).toBe(0);
      w.check(`the settings file is not a regular file: ${file}`);
    },
    limit
  );
});

// CodeQL js/clear-text-logging (alert 421) at 06c26c6c, and the architect's decision
// dispatch://LINUX-2246/comment/2c0c475f-24f7-4072-9825-ccb4eee3b01e: a failing settings check
// names its source by role, and prints no home directory, no path from the password file and no
// line or value of a settings file.
describe("T47: a failing world check prints no home, client path or settings text", () => {
  const limit = fileRowLimit(RIG_STEP, SCRIPT_RUN);
  function settingsFailure(where: "pane" | "passwd", plant: (file: string) => void) {
    const run = freshDir();
    const made = (name: string) => {
      const dir = path.join(run, name);
      mkdirSync(dir);
      return dir;
    };
    const shim = made("shim");
    writeFileSync(path.join(shim, "agent-secrets"), "#!/bin/sh\n", { mode: 0o700 });
    const fixed = made("fixed");
    made("cwd");
    const paneHome = made(fixtureSecret("panehome"));
    const passwdHome = made(fixtureSecret("pwhome"));
    plant(settingsPath(where === "pane" ? paneHome : passwdHome));
    const pane = path.join(run, "pane.env");
    writeFileSync(pane, `HOME=${paneHome}\nPATH=${shim}\n`, { mode: 0o600 });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
      [process.execPath, "--no-env-file", script, pane, shim, fixed, passwdHome],
      { cwd: run, env: { ...bunCacheOff } }
    );
    const output = result.stdout.toString() + result.stderr.toString();
    expect(result.exitCode).toBe(1);
    expect(output.trim()).not.toBe("");
    for (const planted of [
      paneHome,
      passwdHome,
      path.basename(paneHome),
      path.basename(passwdHome),
    ]) {
      expect(output).not.toContain(planted);
    }
    for (const planted of [broker, brokerLine.trim()]) expect(output).not.toContain(planted);
    return output;
  }
  const brokerFile = (file: string) => writeFileSync(file, brokerSettings, { mode: 0o600 });
  const fifoFile = (file: string) =>
    expect(spawnWithin({ ...RIG_STEP, part: "mkfifo" }, ["mkfifo", file]).exitCode).toBe(0);
  const unreadableFile = (file: string) => writeFileSync(file, brokerSettings, { mode: 0o000 });
  test.each([
    ["a broker setting", brokerFile],
    ["a FIFO", fifoFile],
    ["an unreadable file", unreadableFile],
  ] as const)(
    "for %s, names the pane HOME and the password-file home as different sources",
    (_, plant) => {
      expect(settingsFailure("pane", plant)).not.toBe(settingsFailure("passwd", plant));
    },
    limit
  );

  // dispatch://LINUX-2246/comment/76a04aff-3ed4-41b5-b917-e82d751b589c: a second client on PATH
  // is named by role and its place in PATH, never by the path, which can lie under the pane HOME.
  test(
    "for a second client under the pane HOME on PATH, prints neither the home nor the path",
    () => {
      const run = freshDir();
      const made = (name: string) => {
        const dir = path.join(run, name);
        mkdirSync(dir, { recursive: true });
        return dir;
      };
      const shim = made("shim");
      writeFileSync(path.join(shim, "agent-secrets"), "#!/bin/sh\n", { mode: 0o700 });
      const fixed = made("fixed");
      made("cwd");
      const paneHome = made(fixtureSecret("panehome"));
      const passwdHome = made(fixtureSecret("pwhome"));
      const homeBin = made(path.join(path.basename(paneHome), "bin"));
      const other = path.join(homeBin, "agent-secrets");
      writeFileSync(other, "#!/bin/sh\n", { mode: 0o700 });
      const pane = path.join(run, "pane.env");
      writeFileSync(pane, `HOME=${paneHome}\nPATH=${shim}:${homeBin}\n`, { mode: 0o600 });
      const result = spawnWithin(
        { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
        [process.execPath, "--no-env-file", script, pane, shim, fixed, passwdHome],
        { cwd: run, env: { ...bunCacheOff } }
      );
      const output = result.stdout.toString() + result.stderr.toString();
      expect(result.exitCode).toBe(1);
      expect(output.trim()).not.toBe("");
      for (const planted of [paneHome, path.basename(paneHome), homeBin, other]) {
        expect(output).not.toContain(planted);
      }
    },
    limit
  );
});
