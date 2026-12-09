// Each generator's pin: an exact version in a package.json, a `require` of a go.mod for a Go
// library, a `tool` directive and a `require` of its module in tools/go.mod for a Go tool, or one
// of this repository's own generator scripts.
import { existsSync, readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { SCRIPT_GENERATORS, type Step } from "../../packages/contracts/scripts/contracts-register";
import { spawn } from "./spawn";

const EXACT = /^\d+\.\d+\.\d+$/;

/** The module paths a go.mod requires and the tool packages it names, read from what
 * `go mod edit -json` prints for it: its `Require` and `Tool` lists, whose single-line and block
 * forms it prints alike. A `replace` or an `exclude` names a module in lists of their own, which
 * pin nothing. */
export interface GoModPins {
  require: Set<string>;
  tool: Set<string>;
}

/** The pins of the JSON `go mod edit -json` printed. */
export function goModPins(json: string): GoModPins {
  const document: unknown = JSON.parse(json);
  const paths = (field: string): string[] => {
    const list: unknown =
      document !== null && typeof document === "object" ? Reflect.get(document, field) : undefined;
    if (!Array.isArray(list)) return [];
    return list.flatMap((item: unknown) => {
      const path: unknown =
        item !== null && typeof item === "object" ? Reflect.get(item, "Path") : undefined;
      return typeof path === "string" ? [path] : [];
    });
  };
  return { require: new Set(paths("Require")), tool: new Set(paths("Tool")) };
}

/** What is wrong with the pin of a Go library or a Go tool named `module` in `pins`, read from the
 * go.mod at `where`, or undefined when it holds: a library is required by its exact path, and a
 * tool is named by a tool directive of its exact path, and a require names its module, the tool's
 * own path or a path above it. */
export function goPinProblem(
  pins: GoModPins,
  kind: "go-library" | "go-tool",
  module: string,
  where: string
): string | undefined {
  if (kind === "go-library") {
    return pins.require.has(module) ? undefined : `${module} is not required in ${where}`;
  }
  if (!pins.tool.has(module)) return `${module} has no tool directive in ${where}`;
  const required = [...pins.require].some(
    (path) => module === path || module.startsWith(`${path}/`)
  );
  return required
    ? undefined
    : `${module} has a tool directive in ${where}, and no require of its module`;
}

/** The pins of the go.mod at `file`, by `go mod edit -json` with no workspace, run in its
 * directory, or the reason they are unknown. */
function readGoModPins(file: string, name: string): GoModPins | string {
  const read = spawn(["go", "mod", "edit", "-json", basename(file)], dirname(file), {
    GOWORK: "off",
  });
  if (read.exitCode !== 0) {
    return `go mod edit -json ${name} exited ${read.exitCode}, so its pins are unknown: ${read.stderr.trim()}`;
  }
  return goModPins(read.stdout);
}

function dependencyVersion(manifest: unknown, name: string): string | undefined {
  if (manifest === null || typeof manifest !== "object") return undefined;
  for (const field of ["dependencies", "devDependencies"]) {
    const dependencies: unknown = field in manifest ? Reflect.get(manifest, field) : undefined;
    const version: unknown =
      dependencies !== null && typeof dependencies === "object"
        ? Reflect.get(dependencies, name)
        : undefined;
    if (typeof version === "string") return version;
  }
  return undefined;
}

/** The exact version of npm package `name` that `manifest`, the package.json at `pin`, pins, or
 * what is wrong with its pin. */
export function exactPin(
  manifest: unknown,
  pin: string,
  name: string
): { version: string } | { problem: string } {
  const version = dependencyVersion(manifest, name);
  if (version === undefined) return { problem: `${name} is not in ${pin}` };
  if (!EXACT.test(version))
    return { problem: `${name} is pinned as ${version} in ${pin}, not an exact version` };
  return { version };
}

/** What is wrong with `step`'s pin, or undefined when it holds. An npm generator's package and
 * each package its `with` names are an exact version of the one package.json it names. */
export function pinProblem(root: string, step: Step): string | undefined {
  const { generator } = step;
  switch (generator.kind) {
    case "npm": {
      const { pin } = generator;
      if (!generator.package || !pin)
        return `npm generator ${generator.package ?? "(no package)"} names no package.json pin`;
      let manifest: unknown;
      try {
        manifest = JSON.parse(readFileSync(join(root, pin), "utf8"));
      } catch (error) {
        return `cannot read npm pin ${pin}: ${error instanceof Error ? error.message : String(error)}`;
      }
      const problems = [generator.package, ...(generator.with ?? [])].flatMap((name) => {
        const pinned = exactPin(manifest, pin, name);
        return "problem" in pinned ? [pinned.problem] : [];
      });
      return problems.length === 0 ? undefined : problems.join("; ");
    }
    case "go-library":
    case "go-tool": {
      const pin = generator.kind === "go-tool" ? "tools/go.mod" : generator.pin;
      if (!generator.module || !pin || !existsSync(join(root, pin))) {
        return generator.kind === "go-tool"
          ? `Go tool ${generator.module ?? "(no module)"} has no tools/go.mod`
          : `Go library ${generator.module ?? "(no module)"} names no go.mod pin`;
      }
      const pins = readGoModPins(join(root, pin), pin);
      return typeof pins === "string"
        ? pins
        : goPinProblem(pins, generator.kind, generator.module, pin);
    }
    case "script":
      if (
        !generator.script ||
        !(SCRIPT_GENERATORS as readonly string[]).includes(generator.script)
      ) {
        return `script ${generator.script ?? "(none)"} is not one of ${SCRIPT_GENERATORS.join(", ")}`;
      }
      return existsSync(join(root, generator.script))
        ? undefined
        : `script ${generator.script} does not exist`;
  }
}
