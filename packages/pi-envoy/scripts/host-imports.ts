/**
 * Checks a built pi-envoy bundle's imports from `@oh-my-pi/*` against what each Oh My Pi host in
 * scripts/host-exports.json serves an extension. A host refuses to load the whole extension for:
 *
 * - a static import of a name its module lacks ("Export named 'Box' not found in module
 *   'omp-legacy-pi-bundled:@oh-my-pi/pi-tui'");
 * - on upstream Oh My Pi, a dynamic `import()` of an `@oh-my-pi/pi-tui/` subpath it does not serve,
 *   which it resolves while it loads the extension, so the import's own rejection handler never
 *   runs (`refusesUnservedPiTuiSubpath` in the record; any other dynamic import rejects only when
 *   it runs).
 *
 * Each such name or subpath fails the check, naming the host. So does a static import of a module a
 * host has no record of, since nothing says that host serves it; a bundle with no static
 * `@oh-my-pi/*` import, since the check then read nothing; and a record that holds fewer than two
 * hosts or none read from the fork `.omp-pin` names.
 *
 *   bun scripts/host-imports.ts <bundle.js>
 */
import path from "node:path";
import ts from "typescript";
import recorded from "./host-exports.json" with { type: "json" };

/** One host's record: what each served module exports to an extension. */
interface HostRecord {
  readonly host: string;
  readonly source: string;
  /** The `.omp-pin` the record was read from, on the record of the fork the repository pins. */
  readonly ompPin?: string;
  readonly refusesUnservedPiTuiSubpath?: boolean;
  readonly modules: Readonly<Record<string, readonly string[]>>;
}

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
 *  host does not serve, or one line when there is no static import to check. */
export function hostImportFailures(imports: BundleImports, hosts: readonly HostRecord[]): string[] {
  if (imports.bound.size === 0) {
    return ["the bundle has no static import from @oh-my-pi/*, so there was nothing to check"];
  }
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
    if (record.refusesUnservedPiTuiSubpath !== true) continue;
    for (const subpath of imports.piTuiSubpaths) {
      if (record.modules[subpath] === undefined) {
        failures.push(
          `${label}: refuses to load an extension whose import() names ${subpath}, which it does not serve`
        );
      }
    }
  }
  return failures;
}

/** Why the record cannot vouch for both hosts: fewer than two hosts, or no host read from the fork
 *  `ompPin` (the content of `.omp-pin`) names. */
export function recordFailures(hosts: readonly HostRecord[], ompPin: string): string[] {
  const failures: string[] = [];
  if (hosts.length < 2) {
    failures.push(
      `scripts/host-exports.json records ${hosts.length} host(s), not upstream Oh My Pi and the fork .omp-pin names`
    );
  }
  if (!hosts.some((record) => record.ompPin === ompPin)) {
    failures.push(
      `no host in scripts/host-exports.json was read from .omp-pin's ${ompPin}; record that fork with scripts/host-exports-probe.ts and set its ompPin`
    );
  }
  return failures;
}

/** The repository's `.omp-pin`, trimmed. */
export async function repositoryOmpPin(): Promise<string> {
  return (await Bun.file(path.join(import.meta.dir, "../../../.omp-pin")).text()).trim();
}

if (import.meta.main) {
  const [bundle] = process.argv.slice(2);
  if (bundle === undefined) {
    console.error("usage: bun scripts/host-imports.ts <bundle.js>");
    process.exit(2);
  }
  const imports = bundleImports(await Bun.file(bundle).text());
  const failures = [
    ...recordFailures(recorded.hosts, await repositoryOmpPin()),
    ...hostImportFailures(imports, recorded.hosts),
  ];
  if (failures.length > 0) {
    for (const failure of failures) {
      console.error(`::error::host-imports.ts: ${bundle}: ${failure}`);
    }
    process.exit(1);
  }
  const names = [...imports.bound.values()].reduce((count, set) => count + set.size, 0);
  const subpaths = [...imports.piTuiSubpaths];
  console.log(
    `host-imports.ts: ${bundle} imports ${names} names from ${[...imports.bound.keys()].join(", ")}` +
      (subpaths.length > 0 ? ` and ${subpaths.join(", ")} dynamically` : "") +
      `, and every host serves them: ${recorded.hosts.map(hostLabel).join("; ")}`
  );
}
