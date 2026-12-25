import { existsSync, readFileSync, realpathSync, statSync } from "node:fs";
import path from "node:path";

/** One repository path a label reaches, and how: the file that names it and the kind of reference. */
export interface Input {
  readonly path: string;
  readonly by: string;
  readonly how: "root" | "import" | "named" | "declared";
}

/** What labelInputs found: each input once, and the inputs the checkout lacks. */
export interface Inputs {
  readonly found: readonly Input[];
  readonly missing: readonly Input[];
}

const MODULE = /\.(?:[cm]?[jt]sx?)$/;
const SHELL = /\.(?:sh|bash)$/;
const BUILTIN = /^(?:node:|bun:|bun$)/;
// A path the checkout must hold: a relative or absolute specifier, or a workspace package's. Any
// other package is the install's, which no label's data declares.
const REPOSITORY_IMPORT = /^(?:\.{1,2}\/|\/|@legion\/)/;
// A shell word naming a path from the script's own directory or the checkout's root (the rig binds
// root, co and checkout to the checkout it runs in). A word that runs on into a variable is
// computed: a declared read stands for it.
const SHELL_PATH =
  /(?:\$\{?(here|root|co|checkout)\}?|\$\{BASH_SOURCE(?:\[0\])?%\/\*\}|\$\(dirname "\$\{BASH_SOURCE(?:\[0\])?\}"\))\/([A-Za-z0-9_.@+/-]*[A-Za-z0-9_@+-])(?![A-Za-z0-9_.@+/${-])/g;
const LITERALS = String.raw`((?:\s*,\s*(?:"[^"$\x60]*"|'[^'$\x60]*'))*)`;
const MODULE_BASE = new RegExp(
  String.raw`\b(?:const|let)\s+(\w+)\s*=\s*(?:import\.meta\.dir\b|(?:path\.)?(?:resolve|join)\(\s*([\w.]+)${LITERALS}\s*\))`,
  "g"
);
const MODULE_PATH = new RegExp(
  String.raw`\b(?:path\.)?(?:join|resolve)\(\s*([\w.]+)${LITERALS}\s*\)`,
  "g"
);
const MODULE_URL = /\bnew URL\(\s*(?:"([^"$`]+)"|'([^'$`]+)')\s*,\s*import\.meta\.url\s*\)/g;
const COMPUTED_IMPORT = /\bimport\((?!\s*["'`])/g;

function loader(file: string): "ts" | "tsx" | "js" | "jsx" {
  if (file.endsWith("x")) return file.endsWith(".tsx") ? "tsx" : "jsx";
  return /\.[cm]?ts$/.test(file) ? "ts" : "js";
}

function literals(list: string): string[] {
  return [...list.matchAll(/"([^"]*)"|'([^']*)'/g)].map((part) => part[1] ?? part[2] ?? "");
}

/**
 * The repository files a label reaches from roots, as paths from root. A module's static imports
 * are walked; so is each module that a reached shell script names by a literal path from its own
 * directory or the root, and each script that a reached module or script names. A module names a
 * path from import.meta.dir, or from a name bound to a literal path from it. Any other named file
 * must only exist: a module may hand a path to another program. The declared reads, each with the
 * program that reads it, stand for computed paths; a declared module is walked as a root. A
 * repository import that does not resolve, a computed import() and a named or declared path the
 * checkout lacks are missing.
 */
export function labelInputs(
  root: string,
  roots: readonly string[],
  declared: Readonly<Record<string, string>>,
  exists: (relative: string) => boolean = (relative) => existsSync(path.join(root, relative))
): Inputs {
  const found: Input[] = [];
  const missing: Input[] = [];
  const seen = new Set<string>();
  const queue: Input[] = [
    ...roots.map((file) => ({ path: file, by: file, how: "root" as const })),
    ...Object.entries(declared).map(([file, by]) => ({ path: file, by, how: "declared" as const })),
  ];
  const transpilers = new Map<string, Bun.Transpiler>();
  const manifest = path.join(root, "package.json");
  const workspaces: string[] = existsSync(manifest)
    ? (JSON.parse(readFileSync(manifest, "utf8")).workspaces ?? [])
    : [];
  workspaces.sort((a, b) => b.length - a.length);
  const reach = (relative: string, by: string, how: Input["how"]) => {
    const normal = path.normalize(relative);
    if (normal !== "." && !normal.startsWith("..") && !seen.has(normal))
      queue.push({ path: normal, by, how });
  };
  for (let input = queue.shift(); input !== undefined; input = queue.shift()) {
    if (seen.has(input.path)) continue;
    seen.add(input.path);
    if (!exists(input.path)) {
      missing.push(input);
      continue;
    }
    found.push(input);
    const absolute = path.join(root, input.path);
    if (statSync(absolute).isDirectory()) continue;
    const directory = path.dirname(input.path);
    if (MODULE.test(input.path) && (input.how !== "named" || SHELL.test(input.by))) {
      // Bun resolves a module's workspace imports through its workspace's manifest.
      const workspace = workspaces.find((directory) => input.path.startsWith(`${directory}/`));
      if (workspace !== undefined) reach(path.join(workspace, "package.json"), input.path, "named");
      const source = readFileSync(absolute, "utf8");
      const kind = loader(input.path);
      let transpiler = transpilers.get(kind);
      if (!transpiler) {
        transpiler = new Bun.Transpiler({ loader: kind });
        transpilers.set(kind, transpiler);
      }
      let imports: { readonly path: string }[];
      try {
        // scanImports refuses the #! line an executable module starts with.
        imports = transpiler.scanImports(source.replace(/^#![^\n]*/, ""));
      } catch (error) {
        throw new Error(
          `${input.path} does not parse: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      for (const { path: specifier } of imports) {
        if (BUILTIN.test(specifier)) continue;
        let resolved: string;
        try {
          resolved = realpathSync(Bun.resolveSync(specifier, path.dirname(absolute)));
        } catch {
          if (REPOSITORY_IMPORT.test(specifier))
            missing.push({ path: specifier, by: input.path, how: "import" });
          continue;
        }
        const relative = path.relative(root, resolved);
        if (
          !relative.startsWith("..") &&
          !path.isAbsolute(relative) &&
          !relative.split(path.sep).includes("node_modules")
        )
          reach(relative, input.path, "import");
      }
      for (const match of source.matchAll(COMPUTED_IMPORT)) {
        const line = source.slice(0, match.index).split("\n").length;
        missing.push({ path: `computed import() at line ${line}`, by: input.path, how: "import" });
      }
      const bases = new Map([
        ["import.meta.dir", directory],
        ["__dirname", directory],
      ]);
      for (const [, name, base, rest] of source.matchAll(MODULE_BASE)) {
        if (base === undefined) bases.set(name ?? "", directory);
        else if (bases.has(base))
          bases.set(name ?? "", path.join(bases.get(base) ?? "", ...literals(rest ?? "")));
      }
      for (const [, base, rest] of source.matchAll(MODULE_PATH)) {
        const parts = literals(rest ?? "");
        if (parts.length > 0 && bases.has(base ?? ""))
          reach(path.join(bases.get(base ?? "") ?? "", ...parts), input.path, "named");
      }
      for (const [, double, single] of source.matchAll(MODULE_URL)) {
        reach(path.join(directory, double ?? single ?? ""), input.path, "named");
      }
    } else if (SHELL.test(input.path)) {
      const source = readFileSync(absolute, "utf8");
      for (const [, base, rest] of source.matchAll(SHELL_PATH)) {
        reach(
          base === undefined || base === "here" ? path.join(directory, rest ?? "") : (rest ?? ""),
          input.path,
          "named"
        );
      }
    }
  }
  return { found, missing };
}
