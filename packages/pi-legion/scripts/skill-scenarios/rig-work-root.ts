import {
  accessSync,
  constants,
  existsSync,
  lstatSync,
  mkdtempSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import path from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";

export function rigWorkRoot(file: string, roots: readonly string[] = memoryThen(tmpdir())): string {
  const rejected: string[] = [];
  for (const root of new Set(roots)) {
    let directory: string;
    try {
      directory = realpathSync(root);
    } catch (error) {
      rejected.push(
        `${root} cannot be resolved (${error instanceof Error ? error.message : String(error)})`
      );
      continue;
    }
    const refusal = refusalOf(directory);
    if (refusal === undefined) {
      if (rejected.length > 0) {
        console.error(`${file}: the rig work is under ${directory}, as ${rejected.join(", ")}`);
      }
      return directory;
    }
    rejected.push(`${directory} ${refusal}`);
  }
  throw new Error(`${file}: no root for the rig work, as ${rejected.join(", ")}`);
}

export function memoryThen(before: string): string[] {
  return [memoryRoot({ need: 256 * 1024 * 1024, otherwise: before }), before, "/tmp"];
}

function refusalOf(directory: string): string | undefined {
  const checkout = realpathSync(path.join(import.meta.dir, "../../../.."));
  if (within(checkout, directory)) return `is in the checkout ${checkout}`;
  if (!/^[A-Za-z0-9/._-]+$/.test(directory)) {
    return "holds a character a plain `!command` word cannot";
  }
  const home = existsSync(homedir()) ? realpathSync(homedir()) : path.resolve(homedir());
  if (within(home, directory)) return `is in ${home}`;
  if (!runsPrograms(directory)) return "cannot hold a program this user runs";
  const omp = ompAbove(directory);
  return omp === undefined ? undefined : `is under ${omp}`;
}

function within(root: string, directory: string): boolean {
  const relative = path.relative(root, directory);
  return relative !== ".." && !relative.startsWith(`..${path.sep}`) && !path.isAbsolute(relative);
}

function ompAbove(directory: string): string | undefined {
  for (let at = directory; ; at = path.dirname(at)) {
    const omp = path.join(at, ".omp");
    if (lstatSync(omp, { throwIfNoEntry: false }) !== undefined) return omp;
    if (at === path.dirname(at)) return undefined;
  }
}

function runsPrograms(directory: string): boolean {
  let probe: string | undefined;
  try {
    probe = mkdtempSync(path.join(directory, "rig-work-root-"));
    const program = path.join(probe, "program");
    writeFileSync(program, "", { mode: 0o700 });
    accessSync(program, constants.X_OK);
    return true;
  } catch {
    return false;
  } finally {
    if (probe !== undefined) rmSync(probe, { recursive: true, force: true });
  }
}
