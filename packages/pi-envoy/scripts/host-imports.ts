/**
 * Checks a built pi-envoy bundle's imports from `@oh-my-pi/*` against what each host in
 * scripts/host-exports.json serves an extension: upstream Oh My Pi, which no CI binary loads (the
 * fork the repository pins is held by the `*-omp` suites, which load the extension in the binary
 * `.omp-pin` names). Upstream refuses to load the whole extension for:
 *
 * - a static import of a name its module lacks ("Export named 'Box' not found in module
 *   'omp-legacy-pi-bundled:@oh-my-pi/pi-tui'");
 * - a dynamic `import()` of an `@oh-my-pi/pi-tui/` subpath it does not serve, which it resolves
 *   while it loads the extension, so the import's own rejection handler never runs (any other
 *   dynamic import rejects only when it runs).
 *
 * Each such name or subpath fails the check, naming the host. So does a static import of a module a
 * host has no record of, since nothing says that host serves it; and a bundle with no static
 * `@oh-my-pi/*` import or a record with no host, since the check then compared nothing.
 *
 *   bun scripts/host-imports.ts <bundle.js>
 */
import ts from "typescript";
import { z } from "zod";
import recorded from "./host-exports.json" with { type: "json" };

/** One host's record: what each served module exports to an extension. */
const HostRecord = z.object({
  host: z.string(),
  source: z.string(),
  modules: z.record(z.string(), z.array(z.string())),
});
type HostRecord = z.infer<typeof HostRecord>;

/** The hosts scripts/host-exports.json records, held to `HostRecord`'s shape. */
export const recordedHosts: readonly HostRecord[] = z
  .object({ hosts: z.array(HostRecord) })
  .parse(recorded).hosts;

/** What a bundle imports from Oh My Pi. */
interface BundleImports {
  /** The names each static import or re-export binds, by module; none for a namespace import, a
   *  bare import or an `export *`. */
  readonly bound: ReadonlyMap<string, ReadonlySet<string>>;
  /** The `@oh-my-pi/pi-tui/` subpaths dynamic `import()`s name. */
  readonly piTuiSubpaths: ReadonlySet<string>;
}

const PI_TUI_SUBPATH = "@oh-my-pi/pi-tui/";

/** How a message names a host: its name and the source it was recorded from. */
function hostLabel({ host, source }: HostRecord): string {
  return `${host} (${source})`;
}

export function bundleImports(code: string): BundleImports {
  const bound = new Map<string, Set<string>>();
  const piTuiSubpaths = new Set<string>();
  const source = ts.createSourceFile(
    "bundle.js",
    code,
    ts.ScriptTarget.Latest,
    false,
    ts.ScriptKind.JS
  );
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) && !ts.isExportDeclaration(statement)) continue;
    const specifier = statement.moduleSpecifier;
    if (specifier === undefined || !ts.isStringLiteral(specifier)) continue;
    if (!specifier.text.startsWith("@oh-my-pi/")) continue;
    let names = bound.get(specifier.text);
    if (names === undefined) {
      names = new Set();
      bound.set(specifier.text, names);
    }
    const elements = ts.isImportDeclaration(statement)
      ? statement.importClause?.namedBindings
      : statement.exportClause;
    if (ts.isImportDeclaration(statement) && statement.importClause?.name !== undefined) {
      names.add("default");
    }
    if (elements !== undefined && (ts.isNamedImports(elements) || ts.isNamedExports(elements))) {
      for (const element of elements.elements) {
        names.add((element.propertyName ?? element.name).text);
      }
    }
  }
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
      const [specifier] = node.arguments;
      if (
        specifier !== undefined &&
        ts.isStringLiteralLike(specifier) &&
        specifier.text.startsWith(PI_TUI_SUBPATH)
      ) {
        piTuiSubpaths.add(specifier.text);
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return { bound, piTuiSubpaths };
}

/** Why `imports` would fail to load on any of `hosts`: one line for each module, name or subpath a
 *  host does not serve, or a line for each of no static import and no host to compare. */
export function hostImportFailures(imports: BundleImports, hosts: readonly HostRecord[]): string[] {
  const nothing = [
    ...(imports.bound.size === 0
      ? ["the bundle has no static import from @oh-my-pi/*, so there was nothing to check"]
      : []),
    ...(hosts.length === 0
      ? ["scripts/host-exports.json records no host, so there was nothing to check against"]
      : []),
  ];
  if (nothing.length > 0) return nothing;
  const failures: string[] = [];
  for (const record of hosts) {
    const label = hostLabel(record);
    for (const [module, names] of imports.bound) {
      const served = record.modules[module];
      if (served === undefined) {
        failures.push(
          `${label}: no record of ${module}; add it to scripts/host-exports-probe.ts and record the host again`
        );
        continue;
      }
      for (const name of names) {
        if (!served.includes(name)) failures.push(`${label}: ${module} does not export ${name}`);
      }
    }
    for (const subpath of imports.piTuiSubpaths) {
      if (record.modules[subpath] === undefined) {
        failures.push(
          `${label}: no record of ${subpath}, and the host refuses to load an extension whose import() names a pi-tui subpath it does not serve; add it to scripts/host-exports-probe.ts and record the host again`
        );
      }
    }
  }
  return failures;
}

if (import.meta.main) {
  const [bundle] = process.argv.slice(2);
  if (bundle === undefined) {
    console.error("usage: bun scripts/host-imports.ts <bundle.js>");
    process.exit(2);
  }
  const imports = bundleImports(await Bun.file(bundle).text());
  const failures = hostImportFailures(imports, recordedHosts);
  if (failures.length > 0) {
    // One plain line per failure: pack-check.sh writes each through the step's writer.
    for (const failure of failures) {
      console.error(`host-imports.ts: ${bundle}: ${failure}`);
    }
    process.exit(1);
  }
  const names = [...imports.bound.values()].reduce((count, set) => count + set.size, 0);
  const subpaths = [...imports.piTuiSubpaths];
  console.log(
    `host-imports.ts: ${bundle} imports ${names} names from ${[...imports.bound.keys()].join(", ")}` +
      (subpaths.length > 0 ? ` and ${subpaths.join(", ")} dynamically` : "") +
      `, and every host serves them: ${recordedHosts.map(hostLabel).join("; ")}`
  );
}
