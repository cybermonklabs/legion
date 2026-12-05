// The packages a package's tarball carries whole: each its manifest names in
// `bundledDependencies`, and every package those depend on, as `bun pm pack` bundles them. Each is
// named by its installed directory with every link resolved, so a workspace's isolated install
// (`node_modules/<name>` a link into `node_modules/.bun/`) names the directory its files are in.
//
//   bun scripts/bundled-dependencies.ts <package dir>
//
// prints each directory followed by a NUL. scripts/pi-plugin-prepack.sh takes group and other write
// from each before the pack, as from every other path the tarball ships, and names each one's
// manifest to scripts/third-party-notices.ts (`--input`), which writes its license into the
// package's notices.
import { existsSync, readFileSync, realpathSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

/** The manifest's names under `field`: the keys of an object, or the entries of a list. */
function names(manifest: Record<string, unknown>, field: string): string[] {
  const value = manifest[field];
  if (Array.isArray(value))
    return value.filter((entry): entry is string => typeof entry === "string");
  if (typeof value === "object" && value !== null) return Object.keys(value);
  return [];
}

/** The installed directory of `name` as Node finds it from `from`, links resolved. */
function installedRoot(name: string, from: string): string {
  for (let directory = resolve(from); ; directory = dirname(directory)) {
    const candidate = join(directory, "node_modules", name);
    if (existsSync(join(candidate, "package.json"))) return realpathSync(candidate);
    if (directory === dirname(directory)) {
      throw new Error(`no package ${name} is installed above ${from}`);
    }
  }
}

/**
 * The installed directory of each package `packageDir`'s tarball bundles: each of its
 * `bundledDependencies`, then, depth first, each of their `dependencies` and
 * `optionalDependencies` found from the directory of the package that depends on it. Each is named
 * once, in the order it is first reached. A bundled package that is not installed is refused.
 */
export function bundledDependencyRoots(packageDir: string): string[] {
  const manifest = JSON.parse(readFileSync(join(packageDir, "package.json"), "utf8"));
  const found: string[] = [];
  const visit = (name: string, from: string): void => {
    const root = installedRoot(name, from);
    if (found.includes(root)) return;
    found.push(root);
    const own = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
    for (const dependency of [
      ...names(own, "dependencies"),
      ...names(own, "optionalDependencies"),
    ]) {
      visit(dependency, root);
    }
  };
  for (const name of [
    ...names(manifest, "bundledDependencies"),
    ...names(manifest, "bundleDependencies"),
  ]) {
    visit(name, packageDir);
  }
  return found;
}

if (import.meta.main) {
  const [packageDir, ...rest] = process.argv.slice(2);
  if (packageDir === undefined || rest.length > 0) {
    process.stderr.write("usage: bun scripts/bundled-dependencies.ts <package dir>\n");
    process.exit(2);
  }
  for (const root of bundledDependencyRoots(packageDir)) process.stdout.write(`${root}\0`);
}
