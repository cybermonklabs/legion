import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve, sep } from "node:path";

const allowed: Record<string, true> = {
  CI: true,
  CURL_HOME: true,
  DO_NOT_TRACK: true,
  GITHUB_ACTIONS: true,
  HOME: true,
  LANG: true,
  LC_ALL: true,
  LEGION_BUN_CAP_FILE: true,
  LEGION_BUN_CAP_ROOT: true,
  LEGION_CASE_CAP_TARGET: true,
  NODE_ENV: true,
  NO_COLOR: true,
  OWNER_PROXY_C1_CLAUDE_SKILL: true,
  OWNER_PROXY_C1_GITHUB: true,
  OWNER_PROXY_C1_PI_SKILL: true,
  PATH: true,
  TMPDIR: true,
  TZ: true,
  XDG_STATE_HOME: true,
};

const directory = realpathSync(import.meta.dir);

const flagsWithValues: Record<string, true> = {
  "-c": true,
  "-r": true,
  "-t": true,
  "--config": true,
  "--coverage-dir": true,
  "--cwd": true,
  "--env-file": true,
  "--path-ignore-patterns": true,
  "--preload": true,
  "--reporter": true,
  "--reporter-outfile": true,
  "--shard": true,
  "--test-name-pattern": true,
  "--timeout": true,
};

function isInside(path: string, parent: string): boolean {
  return path === parent || path.startsWith(parent.endsWith(sep) ? parent : `${parent}${sep}`);
}

function explicitlyUnrelated(args: string[]): boolean {
  if (isInside(realpathSync(process.cwd()), directory)) return false;

  let selected = false;
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg.startsWith("-")) {
      const equals = arg.indexOf("=");
      const flag = equals === -1 ? arg : arg.slice(0, equals);
      if (flag === "--parallel" && equals !== -1) continue;
      if (!Object.hasOwn(flagsWithValues, flag)) return false;
      if (equals === -1) i++;
      continue;
    }
    if (!arg.includes(sep) || !existsSync(arg)) return false;
    const path = resolve(arg);
    const actual = realpathSync(path);
    if (
      isInside(path, directory) ||
      isInside(directory, path) ||
      isInside(actual, directory) ||
      isInside(directory, actual)
    ) {
      return false;
    }
    selected = true;
  }
  return selected;
}

const argv =
  process.platform === "linux"
    ? readFileSync("/proc/self/cmdline", "utf8").split("\0").slice(0, -1)
    : undefined;
const testCommand = argv?.indexOf("test", 1) ?? -1;
const selectors = argv && testCommand >= 0 ? argv.slice(testCommand + 1) : Bun.argv.slice(1);

if (!explicitlyUnrelated(selectors)) {
  const env: Record<string, string> = {};
  const names = Object.keys(process.env);
  for (const name of names) {
    const value = process.env[name];
    if (Object.hasOwn(allowed, name) && value !== undefined) env[name] = value;
  }

  const nativeEnvironmentHasExcludedNames =
    process.platform === "linux" &&
    readFileSync("/proc/self/environ", "utf8")
      .split("\0")
      .slice(0, -1)
      .some((entry) => !Object.hasOwn(allowed, entry.slice(0, entry.indexOf("="))));

  if (Object.keys(env).length !== names.length || nativeEnvironmentHasExcludedNames) {
    if (!process.execve || !argv || testCommand < 0) {
      throw new Error("Cannot restart Bun with the owner-proxy test environment");
    }
    const args = [argv[0], "--no-env-file"];
    for (let i = 1; i < argv.length; i++) {
      if (argv[i] === "--") {
        args.push(...argv.slice(i));
        break;
      }
      if (argv[i] === "--env-file") i++;
      else if (!argv[i].startsWith("--env-file=")) args.push(argv[i]);
    }
    process.execve(process.execPath, args, env);
  }

  const state = mkdtempSync(join(tmpdir(), "owner-proxy-test-state-"));
  process.env.XDG_STATE_HOME = state;
  process.once("exit", () => rmSync(state, { recursive: true, force: true }));
}
