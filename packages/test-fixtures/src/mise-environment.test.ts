import { expect, test } from "bun:test";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { restoreEnvironment } from "./environment";
import { callerMiseEnvironment } from "./mise-environment";
import { temporaryDirectories } from "./temporary-directories";

/** Every name callerMiseEnvironment reads. */
const READ = [
  "MISE_DATA_DIR",
  "MISE_CONFIG_DIR",
  "MISE_STATE_DIR",
  "MISE_GLOBAL_CONFIG_FILE",
  "MISE_CONFIG_FILE",
  "MISE_SYSTEM_CONFIG_DIR",
  "MISE_SYSTEM_DIR",
  "MISE_SYSTEM_CONFIG_FILE",
  "MISE_TRUSTED_CONFIG_PATHS",
  "XDG_DATA_HOME",
  "XDG_CONFIG_HOME",
  "XDG_STATE_HOME",
];
restoreEnvironment(READ);
const directory = temporaryDirectories("test-fixtures-mise-environment");
// Bun reads the home directory once per process, so no row can move it: the defaults are read
// against the real one.
const home = homedir();

/** This process's environment as a caller's whose mise names are `values` alone. Unless `values`
 *  names a state directory of the caller's, MISE_STATE_DIR is an empty one of the row's own, so no
 *  row reads the real home's mise state. */
function caller(values: Record<string, string>): void {
  for (const name of READ) delete process.env[name];
  if (values["MISE_STATE_DIR"] === undefined && values["XDG_STATE_HOME"] === undefined)
    process.env["MISE_STATE_DIR"] = directory();
  Object.assign(process.env, values);
}

/** A state directory for the child, not made yet, in a directory of the row's own. */
const childState = () => join(directory(), "child-state");

test("names the caller's data and config directories as mise falls back to them, a state directory of the child's own and no config env", () => {
  caller({});
  const defaults = childState();
  expect(callerMiseEnvironment(defaults)).toEqual({
    MISE_DATA_DIR: `${home}/.local/share/mise`,
    MISE_CONFIG_DIR: `${home}/.config/mise`,
    MISE_STATE_DIR: defaults,
    MISE_NO_ENV: "1",
  });
  caller({ XDG_DATA_HOME: "/xdg/data", XDG_CONFIG_HOME: "/xdg/config/" });
  expect(callerMiseEnvironment(childState())).toMatchObject({
    MISE_DATA_DIR: "/xdg/data/mise",
    MISE_CONFIG_DIR: "/xdg/config/mise",
  });
  caller({
    MISE_DATA_DIR: "/mise/data",
    MISE_CONFIG_DIR: "/mise/config",
    XDG_DATA_HOME: "/xdg/data",
    XDG_CONFIG_HOME: "/xdg/config",
  });
  expect(callerMiseEnvironment(childState())).toMatchObject({
    MISE_DATA_DIR: "/mise/data",
    MISE_CONFIG_DIR: "/mise/config",
  });
  // mise reads an empty path variable as unset.
  caller({ MISE_DATA_DIR: "", XDG_DATA_HOME: "/xdg/data", MISE_CONFIG_DIR: "" });
  expect(callerMiseEnvironment(childState())).toMatchObject({
    MISE_DATA_DIR: "/xdg/data/mise",
    MISE_CONFIG_DIR: `${home}/.config/mise`,
  });
});

test("passes the global and system config the caller names, under the older names where the newer are unset", () => {
  caller({
    MISE_CONFIG_FILE: "/older/config.toml",
    MISE_SYSTEM_DIR: "/older/system",
    MISE_SYSTEM_CONFIG_FILE: "/system/config.toml",
  });
  expect(callerMiseEnvironment(childState())).toMatchObject({
    MISE_GLOBAL_CONFIG_FILE: "/older/config.toml",
    MISE_SYSTEM_CONFIG_DIR: "/older/system",
    MISE_SYSTEM_CONFIG_FILE: "/system/config.toml",
  });
  caller({
    MISE_GLOBAL_CONFIG_FILE: "/newer/config.toml",
    MISE_CONFIG_FILE: "/older/config.toml",
    MISE_SYSTEM_CONFIG_DIR: "/newer/system",
    MISE_SYSTEM_DIR: "/older/system",
  });
  const named = callerMiseEnvironment(childState());
  expect(named).toMatchObject({
    MISE_GLOBAL_CONFIG_FILE: "/newer/config.toml",
    MISE_SYSTEM_CONFIG_DIR: "/newer/system",
  });
  expect(named).not.toHaveProperty("MISE_SYSTEM_CONFIG_FILE");
});

test("expands a first component of ~ against the caller's home and folds nothing of the rest", () => {
  caller({
    MISE_DATA_DIR: "~/a/../b/./c",
    MISE_CONFIG_DIR: "~",
    MISE_GLOBAL_CONFIG_FILE: "~other/config.toml",
  });
  expect(callerMiseEnvironment(childState())).toMatchObject({
    MISE_DATA_DIR: `${home}/a/../b/c`,
    MISE_CONFIG_DIR: home,
    MISE_GLOBAL_CONFIG_FILE: "~other/config.toml",
  });
});

test("passes a set list of trusted paths without its empty entries, and a set but empty list as empty", () => {
  caller({ MISE_TRUSTED_CONFIG_PATHS: "::~/projects::/srv/work:" });
  expect(callerMiseEnvironment(childState()).MISE_TRUSTED_CONFIG_PATHS).toBe(
    `${home}/projects:/srv/work`
  );
  for (const empty of ["", ":"]) {
    caller({ MISE_TRUSTED_CONFIG_PATHS: empty });
    expect(callerMiseEnvironment(childState())).toHaveProperty("MISE_TRUSTED_CONFIG_PATHS", "");
  }
  caller({});
  expect(callerMiseEnvironment(childState())).not.toHaveProperty("MISE_TRUSTED_CONFIG_PATHS");
});

/** Records in the caller state directory `root` as mise writes them: a trust record that links to
 *  a config with a file beside it, an ignore record and a tracking link. */
function callerRecords(root: string): { config: string } {
  const config = join(directory(), "config.toml");
  writeFileSync(config, "[tools]\n");
  mkdirSync(join(root, "trusted-configs"), { recursive: true });
  symlinkSync(config, join(root, "trusted-configs", "project"));
  writeFileSync(join(root, "trusted-configs", "project.hash"), "a hash\n");
  mkdirSync(join(root, "ignored-configs"));
  symlinkSync(join(directory(), "ignored.toml"), join(root, "ignored-configs", "ignored"));
  mkdirSync(join(root, "tracked-configs"));
  symlinkSync(config, join(root, "tracked-configs", "tracked"));
  return { config };
}

test("makes the child's state directory and copies the caller's trust and ignore records into it as they are, and no tracking link", () => {
  const state = directory();
  const { config } = callerRecords(state);
  caller({ MISE_STATE_DIR: state });
  const child = childState();
  callerMiseEnvironment(child);
  expect(readdirSync(child).sort()).toEqual(["ignored-configs", "trusted-configs"]);
  expect(readlinkSync(join(child, "trusted-configs", "project"))).toBe(config);
  expect(readFileSync(join(child, "trusted-configs", "project.hash"), "utf8")).toBe("a hash\n");
  expect(lstatSync(join(child, "ignored-configs", "ignored")).isSymbolicLink()).toBe(true);
});

test("reads the caller's state under XDG_STATE_HOME where MISE_STATE_DIR is unset, and a record directory reached through a link from where it leads", () => {
  const stateHome = directory();
  const elsewhere = directory();
  const { config } = callerRecords(elsewhere);
  mkdirSync(join(stateHome, "mise"));
  symlinkSync(join(elsewhere, "trusted-configs"), join(stateHome, "mise", "trusted-configs"));
  caller({ XDG_STATE_HOME: stateHome });
  const child = childState();
  callerMiseEnvironment(child);
  expect(lstatSync(join(child, "trusted-configs")).isDirectory()).toBe(true);
  expect(readlinkSync(join(child, "trusted-configs", "project"))).toBe(config);
  expect(existsSync(join(child, "ignored-configs"))).toBe(false);
});

test("refuses a state directory whose parent does not exist, and makes nothing", () => {
  caller({});
  const missing = join(directory(), "missing");
  expect(() => callerMiseEnvironment(join(missing, "child-state"))).toThrow("ENOENT");
  expect(existsSync(missing)).toBe(false);
});
