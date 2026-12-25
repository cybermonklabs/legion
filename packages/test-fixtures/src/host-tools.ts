import { accessSync, constants, existsSync, realpathSync, statSync } from "node:fs";
import { basename, delimiter, dirname, isAbsolute, relative, resolve, sep } from "node:path";
import { callerFile } from "./caller-file";

export { hostToolsBin } from "./host-tools-bin";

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

export function skipWithout(...names: string[]): boolean {
  const missing = names.filter((name) => hostTool(name) === null);
  if (missing.length === 0) return false;
  const file = callerFile(new Error().stack, import.meta.path);
  const where = file === undefined ? "in this file" : `in ${file}`;
  console.warn(
    `Skipped the tests ${where}. This host does not have: ${missing.join(", ")}. ` +
      "Install the missing programs and run the tests again."
  );
  return true;
}

export function requireHostTools(...names: string[]): void {
  const missing = names.filter((name) => hostTool(name) === null);
  if (missing.length === 0) return;
  throw new Error(
    `This test needs ${missing.join(", ")} on PATH, which this host does not have; it fails rather than skips.`
  );
}
