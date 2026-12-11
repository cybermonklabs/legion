import { accessSync, constants, realpathSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, sep } from "node:path";

/**
 * A writable root for temporary files Bun loads as modules: a bundle, a preload or a child
 * script. Bun reads '?' as a query and '\\' as a separator, so neither may occur in the path.
 * Takes the nearest clean non-root ancestor of the real `tmpdir()`, then `/tmp` if unusable.
 * It creates nothing: pass the root to `temporaryDirectory`, `temporaryDirectories` or `mkdtemp`
 * with the caller's existing cleanup.
 *
 * `outsideRepository` also refuses a root inside this repository, where a standalone bundle could
 * resolve dependencies from its node_modules and the plugin build refuses to write its output.
 */
export function bunModuleRoot(options: { readonly outsideRepository?: boolean } = {}): string {
  const repository =
    options.outsideRepository === true
      ? realpathSync(join(import.meta.dir, "../../.."))
      : undefined;
  const refusals: string[] = [];
  for (const candidate of new Set([tmpdir(), "/tmp"])) {
    try {
      let root = realpathSync(candidate);
      while (/[?\\]/.test(root)) root = dirname(root);
      if (root === dirname(root)) {
        refusals.push(`${candidate}'s clean module root is the filesystem root (${root})`);
        continue;
      }
      if (repository !== undefined) {
        const fromRepository = relative(repository, root);
        if (
          fromRepository !== ".." &&
          !fromRepository.startsWith(`..${sep}`) &&
          !isAbsolute(fromRepository)
        ) {
          refusals.push(`${root} is inside the repository (${repository})`);
          continue;
        }
      }
      accessSync(root, constants.W_OK | constants.X_OK);
      return root;
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      refusals.push(`${candidate} has no usable module root: ${reason}`);
    }
  }
  const where = options.outsideRepository === true ? " outside the repository" : "";
  throw new Error(`no directory Bun can load a module from${where}: ${refusals.join("; ")}`);
}
