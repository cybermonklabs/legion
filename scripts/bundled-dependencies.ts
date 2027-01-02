import {
  chmodSync,
  cpSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  symlinkSync,
} from "node:fs";
import { join, relative } from "node:path";
import { packageRoot } from "./third-party-notices";

function names(manifest: Record<string, unknown>, field: string): string[] {
  const value = manifest[field];
  if (Array.isArray(value))
    return value.filter((entry): entry is string => typeof entry === "string");
  if (typeof value === "object" && value !== null) return Object.keys(value);
  return [];
}

function packageName(value: unknown): string {
  if (
    typeof value !== "string" ||
    !/^(@[A-Za-z0-9._-]+\/)?[A-Za-z0-9._-]+$/.test(value) ||
    value
      .replace(/^@/, "")
      .split("/")
      .some((part) => part === "." || part === "..")
  ) {
    throw new Error(`invalid bundled package name: ${JSON.stringify(value)}`);
  }
  return value;
}

function bundledGraph(packageDir: string, staging = false) {
  const packages = new Map<string, Map<string, string>>();
  const resolveLinks = (from: string, fields: readonly string[]): Map<string, string> => {
    const manifest = JSON.parse(readFileSync(join(from, "package.json"), "utf8"));
    const links = new Map<string, string>();
    for (const name of fields.flatMap((field) => names(manifest, field))) {
      if (staging) packageName(name);
      const root = packageRoot(name, from);
      links.set(name, root);
      if (packages.has(root)) continue;
      packages.set(root, new Map());
      packages.set(root, resolveLinks(root, ["dependencies", "optionalDependencies"]));
    }
    return links;
  };
  const direct = resolveLinks(packageDir, ["bundledDependencies", "bundleDependencies"]);
  return { direct, packages };
}

export function bundledDependencyRoots(packageDir: string): string[] {
  return [...bundledGraph(packageDir).packages.keys()];
}

function stageBundledDependencies(packageDir: string, stagedDir: string): void {
  const source = realpathSync(packageDir);
  const { direct, packages } = bundledGraph(source, true);
  const sourceModules = join(source, "node_modules");
  const staged = realpathSync(stagedDir);
  const modules = join(staged, "node_modules");
  if (packages.size === 0) {
    symlinkSync(sourceModules, modules);
    if (bundledDependencyRoots(staged).length !== 0) {
      throw new Error("the staged bundle has different dependencies");
    }
    return;
  }
  mkdirSync(modules);
  const store = mkdtempSync(join(modules, ".pack-bundles."));
  const copies = new Map<string, { directory: string; modules: string }>();
  for (const root of packages.keys()) {
    const name = packageName(JSON.parse(readFileSync(join(root, "package.json"), "utf8")).name);
    const install = join(store, `${copies.size}`, "node_modules");
    const directory = join(install, name);
    mkdirSync(directory, { recursive: true });
    copies.set(root, { directory, modules: install });
  }

  const scopes = new Set(
    [...direct.keys()].filter((name) => name.startsWith("@")).map((name) => name.split("/")[0])
  );
  for (const name of readdirSync(sourceModules)) {
    if (scopes.has(name)) {
      mkdirSync(join(modules, name));
      for (const member of readdirSync(join(sourceModules, name))) {
        const scoped = `${name}/${member}`;
        if (!direct.has(scoped)) symlinkSync(join(sourceModules, scoped), join(modules, scoped));
      }
    } else if (!direct.has(name)) {
      symlinkSync(join(sourceModules, name), join(modules, name));
    }
  }

  const link = (install: string, dependencies: Map<string, string>, owner?: string) => {
    for (const [name, root] of dependencies) {
      const copy = copies.get(root);
      if (copy === undefined) throw new Error(`no staged copy for ${root}`);
      let alias = join(install, name);
      if (alias === owner) {
        if (alias === copy.directory) continue;
        alias = join(owner, "node_modules", name);
      }
      const parent = join(alias, "..");
      mkdirSync(parent, { recursive: true });
      symlinkSync(relative(parent, copy.directory), alias);
    }
  };
  link(modules, direct);
  for (const [root, links] of packages) {
    const copy = copies.get(root);
    if (copy === undefined) throw new Error(`no staged copy for ${root}`);
    link(copy.modules, links, copy.directory);
    const install = join(root, "node_modules");
    cpSync(root, copy.directory, {
      recursive: true,
      verbatimSymlinks: true,
      filter: (path) => path !== install,
    });
    chmodSync(copy.directory, statSync(root).mode & 0o7777);
  }

  const stagedGraph = bundledGraph(staged, true);
  const checkLinks = (source: Map<string, string>, actual: Map<string, string> | undefined) => {
    if (actual?.size !== source.size) {
      throw new Error("the staged bundle has different dependencies");
    }
    for (const [name, root] of source) {
      if (actual.get(name) !== copies.get(root)?.directory) {
        throw new Error(`bundled package ${name} escaped its staged copy`);
      }
    }
  };
  checkLinks(direct, stagedGraph.direct);
  for (const [root, links] of packages) {
    const copy = copies.get(root);
    checkLinks(links, copy === undefined ? undefined : stagedGraph.packages.get(copy.directory));
  }
}

if (import.meta.main) {
  const [first, source, staged, ...rest] = process.argv.slice(2);
  if (first === "--stage" && source !== undefined && staged !== undefined && rest.length === 0) {
    stageBundledDependencies(source, staged);
  } else if (first !== undefined && first !== "--stage" && source === undefined) {
    for (const root of bundledDependencyRoots(first)) process.stdout.write(`${root}\0`);
  } else {
    process.stderr.write(
      "usage: bun scripts/bundled-dependencies.ts <package dir> | --stage <package dir> <staged dir>\n"
    );
    process.exit(2);
  }
}
