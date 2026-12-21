// The register's own rules (docs/contracts.md, "The register"): that it holds an entry at all,
// each required field, release prefixes a release workflow tags, paths that exist, each
// generator's pin, the one way to write Go from TypeScript and the zod rule of a source. And the
// lines that print an entry.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import ts from "typescript";
import {
  type Entry,
  expandGlob,
  fileId,
  GEN_GO_CHILDREN,
  GEN_GO_SCRIPT,
  isFile,
  type Place,
  READER_SCRIPT,
  REGISTER_DIR,
} from "../../packages/contracts/scripts/contracts-register";
import { type Resolved, TS_FILE } from "./inputs";
import { pinProblem } from "./pins";
import type { Problem } from "./problems";

const RELEASE_CALL = /release-push\.sh"?\s+(?:version|handed)\s+([a-z][a-z0-9-]*-v)\b/g;

const ZOD_MODULE = /^zod(?:\/|$)/;

/** The reads of a parse result, which is a value of a schema and no schema. */
const PARSE_RESULT: Record<string, true> = {
  parse: true,
  safeParse: true,
  parseAsync: true,
  safeParseAsync: true,
  spa: true,
  decode: true,
  safeDecode: true,
  encode: true,
  data: true,
  error: true,
  success: true,
  issues: true,
};

export const NO_ENTRY = `${REGISTER_DIR} holds no entry, so no generated output is named`;

function releasePrefixes(root: string): Set<string> {
  const prefixes = new Set<string>();
  const dir = join(root, ".github/workflows");
  if (!existsSync(dir)) return prefixes;
  for (const name of readdirSync(dir).filter((name) => /\.ya?ml$/.test(name))) {
    for (const match of readFileSync(join(dir, name), "utf8").matchAll(RELEASE_CALL))
      prefixes.add(match[1] as string);
  }
  return prefixes;
}

function placeName(place: Place): string {
  return place.repository === undefined ? place.path : `${place.repository}:${place.path}`;
}

/** Whether the TypeScript file `path`, which holds `text`, declares `name` at its top level as a
 * zod schema: a `const`, `let` or `var` whose initializer is a chain of calls and member reads
 * that starts at a value the file imports from zod, directly or through another top-level
 * declaration of the file, and that reads no parse result. */
function declaresZodSchema(path: string, text: string, name: string): boolean {
  const source = ts.createSourceFile(
    path,
    text,
    ts.ScriptTarget.Latest,
    false,
    path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const imported = new Set<string>();
  const initializers = new Map<string, ts.Expression>();
  for (const statement of source.statements) {
    if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        if (ts.isIdentifier(declaration.name) && declaration.initializer !== undefined)
          initializers.set(declaration.name.text, declaration.initializer);
      }
      continue;
    }
    if (
      !ts.isImportDeclaration(statement) ||
      !ts.isStringLiteral(statement.moduleSpecifier) ||
      !ZOD_MODULE.test(statement.moduleSpecifier.text)
    )
      continue;
    const clause = statement.importClause;
    if (clause === undefined || clause.isTypeOnly) continue;
    if (clause.name !== undefined) imported.add(clause.name.text);
    const bindings = clause.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) imported.add(bindings.name.text);
    else {
      for (const element of bindings.elements) {
        if (!element.isTypeOnly) imported.add(element.name.text);
      }
    }
  }
  const followed = new Set<string>([name]);
  const schema = (node: ts.Expression): boolean => {
    if (
      ts.isParenthesizedExpression(node) ||
      ts.isAsExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isNonNullExpression(node) ||
      ts.isCallExpression(node)
    )
      return schema(node.expression);
    if (ts.isPropertyAccessExpression(node))
      return PARSE_RESULT[node.name.text] !== true && schema(node.expression);
    if (!ts.isIdentifier(node)) return false;
    if (imported.has(node.text)) return true;
    const initializer = initializers.get(node.text);
    if (initializer === undefined || followed.has(node.text)) return false;
    followed.add(node.text);
    return schema(initializer);
  };
  const initializer = initializers.get(name);
  return initializer !== undefined && schema(initializer);
}

/** R8's zod rule: a zod schema is an entry's source only where every reader and writer is
 * TypeScript. Where the file of an entry's source symbol declares it as a zod schema
 * (declaresZodSchema), each Go writer and reader the entry names breaks it: a .go file, or a
 * directory of this repository that holds one. One of R4's gen-go.ts transitions, a step of
 * packages/contracts/scripts/gen-go.ts whose Go output names the child that ends it, is the one
 * exception. */
function zodSourceProblems(root: string, entry: Entry): string[] {
  const symbol = entry.source?.symbol ?? "";
  const [file, name] = symbol.split("#");
  if (file === undefined || name === undefined || !TS_FILE.test(file) || !isFile(root, file))
    return [];
  const transition = entry.steps.some(
    (step) =>
      step.generator.kind === "script" &&
      step.generator.script === GEN_GO_SCRIPT &&
      step.outputs.some(
        (output) =>
          output.path.endsWith(".go") &&
          (GEN_GO_CHILDREN as readonly string[]).includes(output.exception?.child ?? "")
      )
  );
  if (transition || !declaresZodSchema(file, readFileSync(join(root, file), "utf8"), name))
    return [];
  const problems: string[] = [];
  for (const [role, places] of [
    ["writer", entry.writers ?? []],
    ["reader", entry.readers ?? []],
  ] as const) {
    for (const place of places) {
      const go =
        place.path.endsWith(".go") ||
        (place.repository === undefined &&
          expandGlob(root, `${place.path.replace(/\/+$/, "")}/**/*.go`).length > 0);
      if (!go) continue;
      problems.push(
        `its source ${symbol} is a zod schema, and its ${role} ${placeName(place)} is Go: zod is a source only where every reader and writer is TypeScript; move the source to Go, or write the Go through a ${GEN_GO_SCRIPT} step whose output names the child that ends it (${GEN_GO_CHILDREN.join(", ")})`
      );
    }
  }
  return problems;
}

/** The register's own rules: that it holds an entry at all, required fields, release prefixes,
 * paths that exist, pins, the Go-from-TypeScript exception, the zod rule of a source, and a reader
 * module for each entry that lists checks or a values output. */
export function checkRegister(
  root: string,
  entries: Entry[],
  resolved: Map<string, Resolved>
): Problem[] {
  const problems: Problem[] = [];
  if (entries.length === 0)
    problems.push({ kind: "register", file: REGISTER_DIR, message: NO_ENTRY });
  const tagged = releasePrefixes(root);
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    const fail = (message: string, file?: string) =>
      problems.push({ kind: "register", entry: id, file, message: `${id}: ${message}` });
    if (entry.id !== fileId(entry))
      fail(`id ${entry.id ?? "(none)"} is not its file name ${entry.file}`);
    for (const field of ["family", "owner", "baseline_path", "compatibility"] as const) {
      if (entry[field] === undefined || entry[field] === "") fail(`no ${field}`);
    }
    for (const field of ["baseline_path", "compatibility"] as const) {
      const value = entry[field];
      if (typeof value === "object" && value.none.trim() === "") {
        fail(`${field} is {none: <reason>} with no reason`);
      }
    }
    if (!Array.isArray(entry.release) || entry.release.length === 0) fail("no release");
    for (const prefix of entry.release ?? []) {
      if (!tagged.has(prefix))
        fail(`release prefix ${prefix}: no release-push.sh call in .github/workflows tags it`);
    }
    if (!entry.source?.symbol) fail("no source symbol");
    else {
      const file = entry.source.symbol.split("#")[0];
      if (file === "" || expandGlob(root, file).length === 0)
        fail(`source symbol ${entry.source.symbol}: its file does not exist`, file);
    }
    if (!entry.source?.paths?.length) fail("no source paths");
    for (const pattern of entry.source?.paths ?? []) {
      if (expandGlob(root, pattern).length === 0)
        fail(`source path ${pattern} matches nothing`, pattern);
    }
    for (const message of zodSourceProblems(root, entry)) fail(message);
    for (const [role, places] of [
      ["writer", entry.writers],
      ["reader", entry.readers],
    ] as const) {
      if (!Array.isArray(places)) {
        fail(`no ${role}s`);
        continue;
      }
      for (const place of places) {
        // A place in another repository is printed as one and never looked for here, nor are
        // its release prefixes, which that repository's workflows tag.
        if (!Array.isArray(place.releases)) fail(`${role} ${placeName(place)} has no releases`);
        if (place.repository !== undefined) continue;
        if (expandGlob(root, place.path).length === 0)
          fail(`${role} ${place.path} does not exist`, place.path);
        for (const prefix of place.releases ?? []) {
          if (!tagged.has(prefix))
            fail(
              `${role} ${place.path}: release prefix ${prefix}: no release-push.sh call tags it`
            );
        }
      }
    }
    const checked = (entry.checks?.answers.length ?? 0) + (entry.checks?.requests.length ?? 0) > 0;
    const values = entry.steps.some((step) => step.outputs.some(({ kind }) => kind === "values"));
    const reader = entry.steps.some((step) => step.inputs.ts_closure === READER_SCRIPT);
    if ((checked || values) && !reader) {
      fail(
        `it lists ${checked ? "checks" : "a values output"}, and no step of it runs ${READER_SCRIPT}, which writes its reader module`
      );
    }
    for (const step of entry.steps) {
      const pin = pinProblem(root, step);
      if (pin !== undefined)
        problems.push({ kind: "pin", entry: id, message: `${id}: step ${step.id}: ${pin}` });
      const readsTypeScript = (resolved.get(step.id)?.files ?? []).some(
        (file) => TS_FILE.test(file) && file !== step.inputs.ts_closure
      );
      for (const output of step.outputs) {
        if (!output.path.endsWith(".go")) continue;
        const genGo = step.generator.kind === "script" && step.generator.script === GEN_GO_SCRIPT;
        const child = output.exception?.child;
        if (
          readsTypeScript &&
          !(genGo && child !== undefined && (GEN_GO_CHILDREN as readonly string[]).includes(child))
        ) {
          problems.push({
            kind: "pin",
            entry: id,
            file: output.path,
            message: `${output.path}: step ${step.id} writes Go from TypeScript; only a ${GEN_GO_SCRIPT} step whose output names the child that ends it (${GEN_GO_CHILDREN.join(", ")}) may`,
          });
        }
        if ((output.sources?.length ?? 0) > 1 && !output.multiple_sources?.child) {
          fail(
            `${output.path} has ${output.sources?.length} sources and names no child that ends that`,
            output.path
          );
        }
      }
    }
  }
  return problems;
}

/** The lines `bun run contracts:check` prints for an entry: its fields, each report part it turns
 * off with its reason, each output with the step and generator that write it, and each writer and
 * reader. */
export function describeEntry(entry: Entry): string {
  const place = (place: Place) =>
    `${place.repository === undefined ? place.path : `${placeName(place)} (external, not read)`} (releases: ${place.releases?.length ? place.releases.join(", ") : "none"})`;
  const reason = (value: string | { none: string } | undefined) =>
    typeof value === "object" ? `none (${value.none})` : value;
  const lines = [
    entry.id ?? entry.file,
    `  family: ${entry.family}`,
    `  owner: ${entry.owner}`,
    `  release: ${(entry.release ?? []).join(", ")}`,
    `  baseline_path: ${reason(entry.baseline_path)}`,
    `  source: ${entry.source?.symbol}`,
    `  compatibility: ${reason(entry.compatibility)}`,
    ...Object.entries(entry.report_off).map(([part, why]) => `  report off: ${part} (${why})`),
  ];
  for (const step of entry.steps) {
    const generator = step.generator.package ?? step.generator.module ?? step.generator.script;
    for (const output of step.outputs) {
      const tracked = output.tracked
        ? `; tracked: ${output.tracked.reason} (child ${output.tracked.child})`
        : "";
      lines.push(
        `  output: ${output.path} (${step.kind} ${step.id}; ${step.generator.kind} ${generator}${tracked})`
      );
    }
  }
  for (const writer of entry.writers ?? []) lines.push(`  writer: ${place(writer)}`);
  for (const reader of entry.readers ?? []) lines.push(`  reader: ${place(reader)}`);
  return lines.join("\n");
}
