import { beforeAll, beforeEach, describe as bunDescribe, test as bunTest } from "bun:test";
import { accessSync, constants, existsSync, realpathSync, statSync, symlinkSync } from "node:fs";
import { basename, delimiter, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { temporaryDirectory } from "./temporary-directories";

export function hostTool(name: string, outside?: string): string | null {
  if (name.includes(sep)) {
    const path = resolve(name);
    return beyond(outside, path) && executableFile(path)
      ? programAt(path, basename(path), outside)
      : null;
  }
  for (const directory of (process.env["PATH"] ?? "").split(delimiter)) {
    if (directory === "") continue;
    const candidate = resolve(directory, name);
    if (!beyond(outside, candidate) || !executableFile(candidate)) continue;
    const program = programAt(candidate, name, outside);
    if (program !== null) return program;
  }
  return null;
}

function beyond(outside: string | undefined, path: string): boolean {
  if (outside === undefined) return true;
  const fromOutside = relative(outside, dirname(path));
  return fromOutside === ".." || fromOutside.startsWith(`..${sep}`) || isAbsolute(fromOutside);
}

function executableFile(path: string): boolean {
  try {
    accessSync(path, constants.X_OK);
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

function programAt(candidate: string, name: string, outside: string | undefined): string | null {
  const target = realpathSync(candidate);
  if (basename(target) !== "mise") return candidate;
  const named = Bun.spawnSync([target, "which", name]);
  const answer = named.stdout.toString().trim();
  if (named.exitCode !== 0 || answer === "") return null;
  const path = resolve(answer);
  return existsSync(path) && beyond(outside, path) ? path : null;
}

export function hostToolsBin(
  prefix: string,
  tools: Readonly<Record<string, string | null>>
): string {
  const bin = temporaryDirectory(prefix);
  beforeAll(() => {
    for (const [name, tool] of Object.entries(tools))
      if (tool !== null) symlinkSync(tool, join(bin, name));
  });
  return bin;
}

export function skipWithout(...names: string[]): boolean {
  const missing = names.filter((name) => hostTool(name) === null);
  if (missing.length === 0) return false;
  const file = callerFile(new Error().stack);
  const where = file === undefined ? "in this file" : `in ${file}`;
  console.warn(
    `Skipped the tests ${where}. This host does not have: ${missing.join(", ")}. ` +
      "Install the missing programs and run the tests again."
  );
  return true;
}

export interface HostGateNeeds {
  readonly programs?: readonly string[];
  readonly reason?: string;
  readonly never?: readonly string[];
}

export interface HostGate {
  readonly missing: boolean;
  readonly test: (
    name: string,
    fn: Parameters<typeof bunTest>[1],
    options?: Parameters<typeof bunTest>[2]
  ) => void;
  readonly describe: (name: string, fn: () => void) => void;
}

export function hostGate(needs: HostGateNeeds): HostGate {
  const never = (needs.never ?? []).filter((name) => hostTool(name) === null);
  const programs = (needs.programs ?? []).filter((name) => hostTool(name) === null);
  const reasons = [
    never.length === 0
      ? ""
      : `This host does not have: ${never.join(", ")}, which these tests never skip for.`,
    programs.length === 0 ? "" : `This host does not have: ${programs.join(", ")}.`,
    needs.reason ?? "",
  ].filter((reason) => reason !== "");
  const file = callerFile(new Error().stack);
  const where = file === undefined ? "in this file" : `in ${file}`;
  const fails =
    never.length > 0 || (reasons.length > 0 && process.env["GITHUB_ACTIONS"] === "true");
  const skips = reasons.length > 0 && !fails;
  const failure =
    `This test cannot run on this host. ${reasons.join(" ")} ` +
    (never.length > 0
      ? "It fails rather than skips."
      : "Under GITHUB_ACTIONS a test this machine cannot run fails, never skips.");
  if (skips) {
    console.warn(
      `Skipped the tests ${where}. ${reasons.join(" ")} Install what is missing and run the tests again.`
    );
  }
  return {
    missing: reasons.length > 0,
    test: (name, fn, options) => {
      if (skips) bunTest.skip(name, fn, options);
      else if (fails)
        bunTest(
          name,
          () => {
            throw new Error(failure);
          },
          options
        );
      else bunTest(name, fn, options);
    },
    describe: (name, fn) => {
      if (skips) bunDescribe.skip(name, fn);
      else if (fails)
        bunDescribe(name, () => {
          beforeEach(() => {
            throw new Error(failure);
          });
          fn();
        });
      else bunDescribe(name, fn);
    },
  };
}

export function requireHostTools(...names: string[]): void {
  const missing = names.filter((name) => hostTool(name) === null);
  if (missing.length === 0) return;
  throw new Error(
    `This test needs ${missing.join(", ")} on PATH, which this host does not have; it fails rather than skips.`
  );
}

function callerFile(stack: string | undefined): string | undefined {
  if (stack === undefined) return undefined;
  for (const line of stack.split("\n")) {
    const frame = line.trimEnd();
    const file = /\((.+):\d+:\d+\)$/.exec(frame)?.[1] ?? /^\s*at (.+):\d+:\d+$/.exec(frame)?.[1];
    if (file !== undefined && file !== import.meta.path) return file;
  }
  return undefined;
}
