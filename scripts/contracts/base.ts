// The base a check compares the tree with: origin/main, as `git rev-parse --verify` reads it, its
// register files read for the fields the base's rules compare alone, and any other file of it read
// with `git show`. An origin/main git cannot read is a problem that names the ref, never an empty
// base: a check that compared with nothing would pass every deletion.
import {
  type BaseEntry,
  parseBaseRegisterFile,
  type RegisterDirs,
} from "../../packages/contracts/scripts/contracts-register";
import type { Problem } from "./problems";
import { spawn } from "./spawn";

export const BASE_REF = "origin/main";

/** The base: the commit origin/main names, and the tree at `root` whose git holds it. */
export interface Base {
  root: string;
  commit: string;
  ref?: string | undefined;
}

/** The commit origin/main names in the tree at `root`, or the problem that names the ref. */
export function readBase(root: string): Base | Problem {
  const read = spawn(["git", "rev-parse", "--verify", "--quiet", `${BASE_REF}^{commit}`], root);
  const commit = read.stdout.trim();
  if (read.exitCode !== 0 || commit === "") {
    return {
      kind: "base",
      message: `${BASE_REF}: git rev-parse --verify '${BASE_REF}^{commit}' exited ${read.exitCode}, so the base this check compares with is unknown; point ${BASE_REF} at the commit this tree lands onto${read.stderr.trim() === "" ? "" : `: ${read.stderr.trim()}`}`,
    };
  }
  return { root, commit };
}

/** The text of the file at `path` in the base, or undefined where the base holds none. A file
 * git cannot read for another reason throws, naming it. */
export function baseText(base: Base, path: string): string | undefined {
  const ref = base.ref ?? BASE_REF;
  const listed = spawn(["git", "ls-tree", "-z", "--name-only", base.commit, "--", path], base.root);
  if (listed.exitCode !== 0) {
    throw new Error(`git ls-tree ${ref} -- ${path} exited ${listed.exitCode}: ${listed.stderr}`);
  }
  if (!listed.stdout.split("\0").includes(path)) return undefined;
  const shown = spawn(["git", "show", `${base.commit}:${path}`], base.root);
  if (shown.exitCode !== 0) {
    throw new Error(`git show ${ref}:${path} exited ${shown.exitCode}: ${shown.stderr}`);
  }
  return shown.stdout;
}

/** Each register file the base holds in the register `dirs`, read for what the base's rules
 * compare (parseBaseRegisterFile): a key this tree's reader does not know is no fault of the base.
 * A base register file that is not YAML throws, naming the file and the ref. */
export function baseRegister(base: Base, dirs: RegisterDirs): BaseEntry[] {
  const entries: BaseEntry[] = [];
  for (const dir of dirs) {
    const listed = spawn(
      ["git", "ls-tree", "-z", "--name-only", base.commit, "--", `${dir}/`],
      base.root
    );
    if (listed.exitCode !== 0) {
      throw new Error(
        `git ls-tree ${BASE_REF} -- ${dir}/ exited ${listed.exitCode}: ${listed.stderr}`
      );
    }
    for (const file of listed.stdout
      .split("\0")
      .filter((path) => path.endsWith(".yaml"))
      .sort()) {
      const text = baseText(base, file);
      if (text === undefined) continue;
      try {
        entries.push(parseBaseRegisterFile(file, text));
      } catch (error) {
        throw new Error(`${BASE_REF}:${error instanceof Error ? error.message : String(error)}`);
      }
    }
  }
  return entries;
}
