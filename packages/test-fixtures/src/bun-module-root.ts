import { existsSync, mkdirSync, mkdtempSync, realpathSync, rmdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, sep } from "node:path";

export const MODULE_PATH_REFUSES = /[?\\]/g;

const REPOSITORY_ROOT = join(import.meta.dir, "../../..");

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

function pathRefusal(path: string): string | undefined {
  const held = [...new Set(path.match(MODULE_PATH_REFUSES))];
  if (held.length > 0) return `holds ${held.map((char) => JSON.stringify(char)).join(" and ")}`;
  if (path === dirname(path)) return "is the filesystem root";
  return undefined;
}

export function packageCache(from: string, name: string): string {
  for (let directory = from; ; directory = dirname(directory)) {
    if (existsSync(join(directory, "package.json"))) {
      return join(directory, ".cache", name);
    }
    if (dirname(directory) === directory) throw new Error(`no package.json above ${from}`);
  }
}

export function cleanAncestor(directory: string, refuses: RegExp): string[] {
  if ((directory.match(refuses) ?? []).length === 0) return [];
  for (let parent = dirname(directory); parent !== dirname(parent); parent = dirname(parent)) {
    if ((parent.match(refuses) ?? []).length === 0) return [parent];
  }
  return [];
}
