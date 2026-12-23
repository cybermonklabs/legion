import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, RIG_STEP, SCRIPT_RUN } from "./test-limit";

fileRowLimit(SCRIPT_RUN);
setDefaultTimeout(60_000);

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
  function runCheck(reason: string, args: string[]) {
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
      [process.execPath, "--no-env-file", script, ...args],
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
  }
  function check(reason = "", lines: string[] = []) {
    const text = [`HOME=${home}`, `PATH=${shim}`, ...lines].join("\n");
    writeFileSync(pane, text, { mode: 0o600 });
    runCheck(reason, [pane, shim, fixed, passwd]);
    expect(readFileSync(pane, "utf8")).toBe(text);
  }
  const checkPluginBins = (reason: string, inventory: string) =>
    runCheck(reason, ["--plugin-bins", shim, inventory]);
  return {
    shim,
    shimFile,
    fixed,
    home,
    passwd,
    cwd,
    marker,
    dir,
    executable,
    check,
    checkPluginBins,
  };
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
  w.check("the pane PATH cannot reach the agent-secrets shim", [`PATH=${directory}`]);
});

test("T47: refuses another executable even after the shim in PATH", () => {
  const w = world();
  const other = w.executable(w.dir("other bin"));
  w.check("another agent-secrets executable in entry 2 of the pane's PATH", [
    `PATH=${w.shim}:${path.dirname(other)}`,
  ]);
});

test("T47: ignores another executable on an overridden PATH", () => {
  const w = world();
  const other = w.executable(w.dir("other bin"));
  w.check("", [`PATH=${path.dirname(other)}:${w.shim}`, `PATH=${w.shim}`]);
  expect(statSync(other).mode & 0o777).toBe(0o700);
});

test.each([
  ["relative", "relative/bin"],
  ["empty", ""],
])("T47: refuses a non-absolute PATH entry (%s)", (_, entry) => {
  const w = world();
  w.check("entry 2 of the pane's PATH is not absolute", [`PATH=${w.shim}:${entry}`]);
}, 185_000);

test("T47: refuses a non-absolute PATH entry (dot)", () => {
  const w = world();
  writeFileSync(path.join(w.cwd, "agent-secrets"), "", { mode: 0o700 });
  w.check("entry 1 of the pane's PATH is not absolute", [`PATH=.:${w.shim}`]);
});

test("T47: refuses another executable in the fixed directory without changing its mode", () => {
  const w = world();
  const other = w.executable(w.fixed);
  w.check("another agent-secrets executable in /opt/legion/bin");
  expect(statSync(other).mode & 0o777).toBe(0o700);
});

test("T47: refuses an executable from an enabled plugin profile entry without naming its path", () => {
  const w = world();
  const packageDir = w.dir("test-profile-package");
  writeFileSync(
    path.join(packageDir, "package.json"),
    JSON.stringify({ name: "test-profile-package", version: "1.0.0", omp: { bin: ["bin"] } })
  );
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
  w.checkPluginBins("another agent-secrets executable in a plugin bin directory", listing);
  expect(existsSync(`${other}.launched`)).toBe(false);
});

test("T47: refuses invalid or unsupported plugin inventories without printing their contents", () => {
  const w = world();
  const inventory = path.join(path.dirname(w.cwd), "plugins.json");
  const role = "the controller profile's plugin inventory";
  w.checkPluginBins(`cannot read ${role}`, inventory);
  writeFileSync(inventory, `not JSON: ${fixtureSecret("plugfile")}`);
  w.checkPluginBins(`${role} is not valid JSON`, inventory);
  for (const data of [
    { npm: [], marketplace: [{ path: w.home }] },
    { npm: [], marketplace: [], unsupported: [{ path: w.home }] },
    { npm: [{ enabled: "false", path: w.home }], marketplace: [] },
    { npm: [{ enabled: true, path: "relative" }], marketplace: [] },
  ]) {
    writeFileSync(inventory, JSON.stringify(data));
    w.checkPluginBins(`${role} is invalid`, inventory);
  }
});

test("T47: refuses an enabled plugin with an unreadable or malformed manifest", () => {
  const w = world();
  const packageDir = w.dir(fixtureSecret("plugdir"));
  const inventory = path.join(path.dirname(w.cwd), "plugins.json");
  writeFileSync(
    inventory,
    JSON.stringify({ npm: [{ enabled: true, path: packageDir }], marketplace: [] })
  );
  const manifest = path.join(packageDir, "package.json");
  w.checkPluginBins("cannot read an enabled plugin manifest", inventory);
  writeFileSync(manifest, `not JSON: ${fixtureSecret("manifest")}`);
  w.checkPluginBins("an enabled plugin manifest is not valid JSON", inventory);
  writeFileSync(manifest, JSON.stringify({ omp: { bin: ["../outside"] } }));
  w.checkPluginBins("an enabled plugin manifest is invalid", inventory);
});

test.each([
  "AGENT_SECRETS_URL",
  "DISPATCH_TOKEN_BROKER",
  "AGENT_SECRETS_HELPER_SOCK",
  "AGENT_SECRETS_APPROVE_URL",
  "AGENT_SECRETS_X_HOST",
])("T47: refuses a pane that sets %s without showing its value", (name) => {
  world().check(`the pane environment sets ${name}`, [`${name}=${broker}`]);
}, 185_000);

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
  w.check("the settings file under the pane's HOME names a broker");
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
  w.check("the settings file under the password-file home names a broker", [
    `HOME=${w.dir("clean-home")}`,
  ]);
});

test("T47: reports the password-file home when pane HOME is empty", () => {
  const w = world();
  writeFileSync(settingsPath(w.passwd), brokerLine, { mode: 0o600 });
  w.check("the settings file under the password-file home names a broker", ["HOME="]);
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
      w.check("the settings file under the pane's HOME is not a regular file");
    },
    425_000
  );
});

const dotenvHomes = [
  ["home", "the pane's HOME"],
  ["passwd", "the password-file home"],
] as const;
const dotenvFiles = [
  ["home", ".env"],
  ["profile", ".omp/profiles/skills/.env"],
  ["agent", ".omp/profiles/skills/agent/.env"],
] as const;

function plantDotenv(home: string, relativeFile: string, contents: string) {
  const file = path.join(home, relativeFile);
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, contents, { mode: 0o600 });
}

for (const [homeKey, homeRole] of dotenvHomes) {
  for (const [fileRole, relativeFile] of dotenvFiles) {
    const role = `the ${fileRole} environment file under ${homeRole}`;
    test(`T47: refuses a broker in ${role}`, () => {
      const w = world();
      plantDotenv(w[homeKey], relativeFile, `AGENT_SECRETS_URL=${broker}\n`);
      w.check(`${role} sets AGENT_SECRETS_URL`, ["OMP_PROFILE=skills"]);
    });
  }
}

test("T47: accepts unrelated variables in all six dotenv files", () => {
  const w = world();
  for (const [homeKey] of dotenvHomes) {
    for (const [, relativeFile] of dotenvFiles)
      plantDotenv(w[homeKey], relativeFile, `OTHER_KEY=${broker}\n`);
  }
  w.check("", ["OMP_PROFILE=skills"]);
});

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
    // fixture-secret-next-line: this pane file holds synthetic HOME and PATH values, not credentials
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
    425_000
  );

  // The diagnostic gives the entry number, not the path, which can lie under the pane's HOME.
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
      // fixture-secret-next-line: this pane file holds synthetic HOME and PATH values, not credentials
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
    425_000
  );
});
