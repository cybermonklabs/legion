// The base a check compares the tree with: origin/main, as `git rev-parse --verify` reads it, its
// register files read for the fields the base's rules compare alone, and any other file of it read
// with `git show`, or many at once with `git cat-file --batch`. An origin/main git cannot read is
// a problem that names the ref, never an empty base: a check that compared with nothing would pass
// every deletion.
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

/** The text of each of `paths` the base holds as a file, by its path, read in one `git cat-file
 * --batch`. A path the base does not hold, or holds as no file (a submodule), has no entry. A
 * path git's line-by-line input cannot name, holding a line feed or ending in a carriage return,
 * is read alone by baseText. A failed or garbled read throws, naming the ref. */
export function baseTexts(base: Base, paths: readonly string[]): Map<string, string> {
  const ref = base.ref ?? BASE_REF;
  const texts = new Map<string, string>();
  const batched: string[] = [];
  for (const path of new Set(paths)) {
    if (!path.includes("\n") && !path.endsWith("\r")) batched.push(path);
    else {
      const text = baseText(base, path);
      if (text !== undefined) texts.set(path, text);
    }
  }
  if (batched.length === 0) return texts;
  const read = Bun.spawnSync({
    cmd: ["git", "cat-file", "--batch", "--buffer"],
    cwd: base.root,
    stdin: Buffer.from(batched.map((path) => `${base.commit}:${path}\n`).join("")),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (read.exitCode !== 0) {
    throw new Error(
      `git cat-file --batch ${ref} exited ${read.exitCode}: ${read.stderr.toString()}`
    );
  }
  // Each answer is `<oid> <type> <size>\n`, then <size> bytes and a line feed, or the name it was
  // given and ` missing\n`. The size counts bytes, so the output is cut as bytes, never as text.
  const out = read.stdout;
  let at = 0;
  for (const path of batched) {
    const end = out.indexOf(0x0a, at);
    const header = out.toString("utf8", at, end < 0 ? out.length : end);
    if (end >= 0 && header.endsWith(" missing")) {
      at = end + 1;
      continue;
    }
    const parsed = end < 0 ? null : /^[0-9a-f]+ ([a-z]+) (\d+)$/.exec(header);
    const start = end + 1;
    const size = Number(parsed?.[2]);
    if (parsed === null || out[start + size] !== 0x0a) {
      throw new Error(
        `git cat-file --batch ${ref}:${path} answered ${JSON.stringify(header)}, which is no object header`
      );
    }
    if (parsed[1] === "blob") texts.set(path, out.toString("utf8", start, start + size));
    at = start + size + 1;
  }
  return texts;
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
