import { existsSync, mkdirSync, mkdtempSync, realpathSync, rmdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, sep } from "node:path";

/** What Bun takes in no path it loads a module from: a `?`, which it reads as a query, and a `\`,
 * which it reads as a separator. */
export const MODULE_PATH_REFUSES = /[?\\]/g;

/** The repository's root, three directories above this file. */
const REPOSITORY_ROOT = join(import.meta.dir, "../../..");

/**
 * A writable root for temporary files Bun loads as modules: a bundle, a preload, a child script or
 * a stand-in whose shebang is bun. Bun loads no module from a path that holds a `?`, in any form,
 * and reads a `\` as a separator, so neither may occur in the root's path or in its real path.
 *
 * The bases, in order: `tmpdir()`, then its closest non-root ancestor whose path holds neither,
 * then the caller's package's `.cache/test-tmp` when `from` names the caller's `import.meta.dir`,
 * then `/tmp`. The first base whose path and real path hold neither, which is not the filesystem
 * root, and in which a directory can be made and removed again, gives the root: its real path, as
 * Bun resolves a module's imports from it. A base other than `tmpdir()` is made when it is missing,
 * only once the bases before it were refused. With none, it throws naming what each base answered.
 *
 * It keeps nothing under the root: pass the root to `temporaryDirectory` or `temporaryDirectories`.
 *
 * `outsideRepository` omits the package's `.cache/test-tmp` fallback even when `from` is given,
 * and refuses a base whose real path is inside this repository, where a standalone bundle could
 * resolve dependencies from its node_modules and the plugin build refuses to write its output.
 */
export function bunModuleRoot(
  options: { readonly outsideRepository?: boolean; readonly from?: string } = {}
): string {
  const repository = options.outsideRepository === true ? realpathSync(REPOSITORY_ROOT) : undefined;
  const temporary = tmpdir();
  const bases = [
    temporary,
    ...cleanAncestor(temporary, MODULE_PATH_REFUSES),
    ...(repository === undefined && options.from !== undefined
      ? [packageCache(options.from, "test-tmp")]
      : []),
    "/tmp",
  ];
  const refusals: string[] = [];
  for (const base of new Set(bases)) {
    const given = pathRefusal(base);
    if (given !== undefined) {
      refusals.push(`${base} ${given}`);
      continue;
    }
    try {
      if (base !== temporary) mkdirSync(base, { recursive: true, mode: 0o700 });
      const root = realpathSync(base);
      const resolved = pathRefusal(root);
      if (resolved !== undefined) {
        refusals.push(`${base} is ${root}, which ${resolved}`);
        continue;
      }
      if (repository !== undefined) {
        const fromRepository = relative(repository, root);
        if (
          fromRepository !== ".." &&
          !fromRepository.startsWith(`..${sep}`) &&
          !isAbsolute(fromRepository)
        ) {
          refusals.push(`${base} is ${root}, inside the repository ${repository}`);
          continue;
        }
      }
      rmdirSync(mkdtempSync(join(root, "probe-")));
      return root;
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      refusals.push(`${base} made no directory (${reason})`);
    }
  }
  const where = repository === undefined ? "" : " outside the repository";
  throw new Error(`no directory Bun can load a module from${where}: ${refusals.join("; ")}`);
}

/** Why no module root may be at `path`, or undefined: it holds a character of
 * MODULE_PATH_REFUSES, or it is the filesystem root. */
function pathRefusal(path: string): string | undefined {
  const held = [...new Set(path.match(MODULE_PATH_REFUSES))];
  if (held.length > 0) return `holds ${held.map((char) => JSON.stringify(char)).join(" and ")}`;
  if (path === dirname(path)) return "is the filesystem root";
  return undefined;
}

/**
 * `<package>/.cache/<name>`, where the package is the nearest directory at or above `from` that
 * holds a package.json: a base of the package's own, which the repository's .gitignore (`.cache`)
 * leaves out. A caller passes its own `import.meta.dir`.
 */
export function packageCache(from: string, name: string): string {
  for (let directory = from; ; directory = dirname(directory)) {
    if (existsSync(join(directory, "package.json"))) {
      return join(directory, ".cache", name);
    }
    if (dirname(directory) === directory) throw new Error(`no package.json above ${from}`);
  }
}

/** The closest directory above `directory`, below the root, whose path holds no character
 * `refuses` matches, as a list of none or one: none when `directory` holds none itself, or when
 * only the root would. */
export function cleanAncestor(directory: string, refuses: RegExp): string[] {
  if ((directory.match(refuses) ?? []).length === 0) return [];
  for (let parent = dirname(directory); parent !== dirname(parent); parent = dirname(parent)) {
    if ((parent.match(refuses) ?? []).length === 0) return [parent];
  }
  return [];
}
