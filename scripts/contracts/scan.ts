// The copy scan of `bun run contracts:check` (docs/contracts.md, "Copies across languages"). It
// reads every file `git ls-files -z -co --exclude-standard` lists, tests and research code
// included: each TypeScript file with packages/contracts/scripts/contracts-scan.ts and each Go
// file with tools/contractscan, which both find the same things (ScanResult). It matches what they
// find with each entry's schemas, outside that entry's own source paths and outputs:
//
//   name        a declaration of the name rule's categories whose name is one of the entry's
//               schema names, exactly and case-sensitively
//   structural  a zod object or a Go struct that declares every required member of a schema of
//               three or more members, or, where the schema requires none, every declared member
//
// It prints each match (copyScanLines), and fails on a declaration whose members it cannot read,
// a file it cannot parse, a document whose schemas it cannot read, and an entry whose zod source
// has a Go reader or writer.
import { lstatSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import {
  type Entry,
  fileId,
  GEN_GO_CHILDREN,
  GEN_GO_SCRIPT,
  type SchemaEntry,
} from "../../packages/contracts/scripts/contracts-register";
import {
  type Declaration,
  NAME_CATEGORIES,
  type ScanFailure,
  type ScanRequest,
  type ScanResult,
  scanTypeScript,
  TYPESCRIPT_FILE,
  TYPESCRIPT_VERSION,
} from "../../packages/contracts/scripts/contracts-scan";
import { exactPin } from "./pins";
import type { Problem } from "./problems";
import { documentKind, documentPlaces, resolve as resolvePointer, token } from "./report";
import { locatorName, readSameOutput, type SameOutput } from "./sameoutput";
import { coveredBy } from "./sources";
import { spawn } from "./spawn";

/** The repository the command runs from, whose tools module holds the Go scanner and whose
 * packages/contracts/package.json pins the TypeScript compiler the scan parses with. */
const COMMAND_ROOT = resolve(import.meta.dir, "../..");
const COMPILER_PIN = "packages/contracts/package.json";

/** One schema of an entry, by its name and where the name comes from: `components.schemas`,
 * `$defs`, `definitions`, or the root of a JSON Schema, named by its `title`, the entry's
 * `root_name`, or the fragment of the entry's `source.symbol` where that names the document.
 * `requirement` is what a copy declares: the schema's required members, or every declared one
 * where it requires none; none for a schema of fewer than three members. */
export interface EntrySchema {
  entry: string;
  name: string;
  from: string;
  document: string;
  documentFile: string;
  pointer: string;
  members: string[];
  required: string[];
  requirement?: string[] | undefined;
}

export type ScanRule = "name" | "structural";

/** One schema a declaration matches: the declaration is the scan's one object for it, however
 * many schemas it matches. */
export interface SchemaMatch {
  declaration: Declaration;
  entry: string;
  schema: string;
  from: string;
  rule: ScanRule;
}

export interface CopyScan {
  files: { typescript: number; go: number };
  schemas: EntrySchema[];
  declarations: Declaration[];
  matches: SchemaMatch[];
  failures: ScanFailure[];
  sameoutput: SameOutput[];
  listLines?: string[] | undefined;
}

type JsonObject = Record<string, unknown>;

function isObject(value: unknown): value is JsonObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

/** The files the scan reads: tracked and untracked files git does not ignore, each a regular
 * file, never a symlink or a deleted path. */
export function scanFiles(root: string): string[] {
  const listed = spawn(["git", "ls-files", "-z", "-co", "--exclude-standard"], root);
  if (listed.exitCode !== 0) {
    throw new Error(
      `git ls-files -z -co --exclude-standard exited ${listed.exitCode}: ${listed.stderr.trim()}`
    );
  }
  return listed.stdout
    .split("\0")
    .filter(
      (file) =>
        file !== "" && (lstatSync(join(root, file), { throwIfNoEntry: false })?.isFile() ?? false)
    );
}

/** The members and required members of `schema`, following its local `$ref`s and `allOf`, or why
 * they are unknown. */
function schemaShape(
  document: JsonObject,
  schema: unknown,
  seen: Set<string>
): { members: string[]; required: string[] } | string {
  if (!isObject(schema)) return { members: [], required: [] };
  const members = new Set(isObject(schema.properties) ? Object.keys(schema.properties) : []);
  const required = new Set(
    Array.isArray(schema.required) ? schema.required.filter((m) => typeof m === "string") : []
  );
  const parts: unknown[] = Array.isArray(schema.allOf) ? [...schema.allOf] : [];
  if (typeof schema.$ref === "string") {
    if (!schema.$ref.startsWith("#")) return `it refers to ${schema.$ref}, outside its document`;
    if (!seen.has(schema.$ref)) {
      seen.add(schema.$ref);
      const target = resolvePointer(document, schema.$ref);
      if (target === undefined) return `it refers to ${schema.$ref}, which its document lacks`;
      parts.push(target);
    }
  }
  for (const part of parts) {
    const shape = schemaShape(document, part, seen);
    if (typeof shape === "string") return shape;
    for (const member of shape.members) members.add(member);
    for (const member of shape.required) required.add(member);
  }
  return { members: [...members], required: [...required] };
}

/** The schemas of `entry`'s documents: an OpenAPI document's component schemas, and a JSON
 * Schema's `$defs`, `definitions` and root. A document that is no JSON fails, naming it; one of
 * neither kind holds no schema. */
export function entrySchemas(
  root: string,
  out: string,
  entry: SchemaEntry
): { schemas: EntrySchema[]; problems: Problem[] } {
  const id = entry.id ?? fileId(entry);
  const schemas: EntrySchema[] = [];
  const problems: Problem[] = [];
  const [symbolFile, fragment] = (entry.source?.symbol ?? "").split("#");
  for (const [path, file] of documentPlaces(root, out, entry)) {
    let document: unknown;
    try {
      document = JSON.parse(readFileSync(file, "utf8"));
    } catch (error) {
      problems.push({
        kind: "copies",
        entry: id,
        file: path,
        message: `${id}: ${path}: the copy scan cannot read the schemas of its document: ${error instanceof Error ? error.message : String(error)}`,
      });
      continue;
    }
    const kind = documentKind(document);
    if (kind === undefined || !isObject(document)) continue;
    const named: [string, string, unknown][] = [];
    if (kind === "openapi") {
      const components = isObject(document.components) ? document.components.schemas : undefined;
      for (const [name, schema] of Object.entries(isObject(components) ? components : {}))
        named.push([name, "components.schemas", schema]);
    } else {
      for (const keyword of ["$defs", "definitions"]) {
        const defs = document[keyword];
        for (const [name, schema] of Object.entries(isObject(defs) ? defs : {}))
          named.push([name, keyword, schema]);
      }
      const title = typeof document.title === "string" ? document.title : undefined;
      const rootName =
        title ?? entry.root_name ?? (symbolFile === path && fragment ? fragment : undefined);
      if (rootName !== undefined)
        named.push([
          rootName,
          title !== undefined
            ? "title"
            : entry.root_name !== undefined
              ? "root_name"
              : "source.symbol",
          document,
        ]);
    }
    for (const [name, from, schema] of named) {
      const shape = schemaShape(document, schema, new Set());
      if (typeof shape === "string") {
        problems.push({
          kind: "copies",
          entry: id,
          file: path,
          message: `${id}: schema ${name} of ${path}: the copy scan cannot read its members: ${shape}`,
        });
        continue;
      }
      schemas.push({
        entry: id,
        name,
        from,
        document: path,
        documentFile: file,
        pointer:
          from === "components.schemas"
            ? `#/components/schemas/${token(name)}`
            : from === "$defs" || from === "definitions"
              ? `#/${from}/${token(name)}`
              : "#",
        ...shape,
        requirement:
          shape.members.length >= 3
            ? shape.required.length > 0
              ? shape.required
              : shape.members
            : undefined,
      });
    }
  }
  return { schemas, problems };
}

/** The Go half of the scan, over `files`, or why it gave no result. */
function goScan(root: string, files: string[], request: ScanRequest): ScanResult | string {
  const ran = spawn(
    ["go", "-C", "tools", "run", "./contractscan", root],
    COMMAND_ROOT,
    { GOWORK: "off" },
    JSON.stringify({ ...request, files })
  );
  if (ran.exitCode !== 0)
    return `GOWORK=off go -C tools run ./contractscan exited ${ran.exitCode}: ${ran.stderr.trim()}`;
  try {
    return JSON.parse(ran.stdout) as ScanResult;
  } catch (error) {
    return `GOWORK=off go -C tools run ./contractscan printed no JSON result: ${error instanceof Error ? error.message : String(error)}`;
  }
}

/** Runs the same declaration readers over a working tree or materialized base files. */
export function scanDeclarations(
  root: string,
  files: readonly string[],
  request: ScanRequest
): ScanResult {
  const typescript = scanTypeScript(root, files, request);
  const go = goScan(
    root,
    files.filter((file) => file.endsWith(".go")),
    request
  );
  if (typeof go === "string") throw new Error(go);
  return {
    files: typescript.files + go.files,
    declarations: [...typescript.declarations, ...go.declarations],
    failures: [...typescript.failures, ...go.failures],
  };
}

/** What is wrong with the TypeScript compiler the scan loaded, version `loaded`, given
 * `manifest`, the packages/contracts/package.json of the command's repository: it is the exact
 * version that manifest pins, as a generator's pin is (scripts/contracts/pins.ts). */
export function compilerPinProblem(manifest: unknown, loaded: string): Problem | undefined {
  const pinned = exactPin(manifest, COMPILER_PIN, "typescript");
  const problem =
    "problem" in pinned
      ? pinned.problem
      : pinned.version !== loaded
        ? `typescript is pinned as ${pinned.version} in ${COMPILER_PIN}, and the scan loaded ${loaded}: run bun install`
        : undefined;
  return problem === undefined
    ? undefined
    : { kind: "pin", message: `the copy scan's TypeScript compiler: ${problem}` };
}

/** Whether a place of this repository is Go: a .go file, or a directory holding one. */
function isGo(path: string, goFiles: readonly string[]): boolean {
  const dir = path.replace(/\/+$/, "");
  return path.endsWith(".go") || goFiles.some((file) => file.startsWith(`${dir}/`));
}

/** R8's zod rule: a zod schema is an entry's source only where every reader and writer is
 * TypeScript. An entry whose source symbol the scan reads as `ts-zod` and that names a Go reader
 * or writer fails, naming the entry, unless it is one of R4's gen-go.ts transitions: a step of
 * packages/contracts/scripts/gen-go.ts whose Go output names the child that ends it. */
export function zodSourceProblems(
  entries: Entry[],
  declarations: readonly Declaration[],
  files: readonly string[]
): Problem[] {
  const goFiles = files.filter((file) => file.endsWith(".go"));
  const problems: Problem[] = [];
  for (const entry of entries) {
    const symbol = entry.source?.symbol ?? "";
    const [file, fragment] = symbol.split("#");
    if (file === undefined || !TYPESCRIPT_FILE.test(file)) continue;
    const zod = declarations.some(
      (found) => found.path === file && found.symbol === fragment && found.category === "ts-zod"
    );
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
    if (!zod || transition) continue;
    const id = entry.id ?? fileId(entry);
    for (const [role, places] of [
      ["writer", entry.writers ?? []],
      ["reader", entry.readers ?? []],
    ] as const) {
      for (const place of places) {
        const go =
          place.repository === undefined ? isGo(place.path, goFiles) : place.path.endsWith(".go");
        if (!go) continue;
        const where =
          place.repository === undefined ? place.path : `${place.repository}:${place.path}`;
        problems.push({
          kind: "register",
          entry: id,
          message: `${id}: its source ${symbol} is a zod schema, and its ${role} ${where} is Go: zod is a source only where every reader and writer is TypeScript; move the source to Go, or write the Go through a ${GEN_GO_SCRIPT} step whose output names the child that ends it (${GEN_GO_CHILDREN.join(", ")})`,
        });
      }
    }
  }
  return problems;
}

/** Each match of `declarations` with the schemas of `entries`, outside each entry's own source
 * paths and outputs. */
function matchesOf(
  root: string,
  entries: Entry[],
  schemas: EntrySchema[],
  declarations: readonly Declaration[]
): SchemaMatch[] {
  const matches: SchemaMatch[] = [];
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    const own = coveredBy(root, ownPaths(entry));
    const byName = new Map<string, EntrySchema>();
    const structural: EntrySchema[] = [];
    for (const schema of schemas) {
      if (schema.entry !== id) continue;
      if (!byName.has(schema.name)) byName.set(schema.name, schema);
      if (schema.requirement !== undefined) structural.push(schema);
    }
    for (const declaration of declarations) {
      if (own(declaration.path)) continue;
      const named = declaration.name === undefined ? undefined : byName.get(declaration.name);
      if (named !== undefined && declaration.category in NAME_CATEGORIES) {
        matches.push({
          declaration,
          entry: id,
          schema: named.name,
          from: named.from,
          rule: "name",
        });
      }
      if (declaration.members === undefined || declaration.unresolved !== undefined) continue;
      const members = new Set(declaration.members);
      for (const schema of structural) {
        if (schema.requirement?.every((member) => members.has(member))) {
          matches.push({
            declaration,
            entry: id,
            schema: schema.name,
            from: schema.from,
            rule: "structural",
          });
        }
      }
    }
  }
  return matches;
}

/** An entry's own source paths and outputs, which its scan leaves out, and no other entry's. */
function ownPaths(entry: Entry): string[] {
  return [
    ...(entry.source?.paths ?? []),
    ...entry.steps.flatMap((step) => step.outputs.map((output) => output.path)),
  ];
}

/** The copy scan of the tree at `root` over `entries`, whose documents the run wrote under `out`,
 * and the problems it finds. */
export function copyScan(
  root: string,
  out: string,
  entries: Entry[]
): { scan: CopyScan; problems: Problem[] } {
  const problems: Problem[] = [];
  const pin = compilerPinProblem(
    JSON.parse(readFileSync(join(COMMAND_ROOT, COMPILER_PIN), "utf8")),
    TYPESCRIPT_VERSION
  );
  if (pin !== undefined) problems.push(pin);
  const schemas: EntrySchema[] = [];
  for (const entry of entries) {
    const found = entrySchemas(root, out, entry);
    schemas.push(...found.schemas);
    problems.push(...found.problems);
  }
  const empty: CopyScan = {
    files: { typescript: 0, go: 0 },
    schemas,
    declarations: [],
    matches: [],
    failures: [],
    sameoutput: [],
  };
  let files: string[];
  try {
    files = scanFiles(root);
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    problems.push({
      kind: "copies",
      message: `the copy scan cannot list the files it reads: ${message}`,
    });
    return { scan: empty, problems };
  }
  const sameoutput = readSameOutput(root, files);
  problems.push(...sameoutput.problems);
  // The source symbols are asked for too, so the zod rule reads each one's category.
  const sourceNames = entries.flatMap((entry) => {
    const [file, fragment] = (entry.source?.symbol ?? "").split("#");
    return file !== undefined && TYPESCRIPT_FILE.test(file) && fragment ? [fragment] : [];
  });
  const requirements = new Map<string, string[]>();
  for (const schema of schemas) {
    if (schema.requirement !== undefined)
      requirements.set(JSON.stringify(schema.requirement), schema.requirement);
  }
  const request: ScanRequest = {
    names: [
      ...new Set([
        ...schemas.map((schema) => schema.name),
        ...sourceNames,
        ...entries.flatMap((entry) =>
          [...entry.copies, ...entry.kept_names, ...entry.kept_matches].flatMap((row) =>
            locatorName(row.symbol)
          )
        ),
        ...sameoutput.metadata.flatMap((document) =>
          document.rows.flatMap((row) => locatorName(row.renamed?.name ?? row.symbol))
        ),
      ]),
    ],
    requirements: [...requirements.values()],
  };
  const typescript = scanTypeScript(root, files, request);
  const goFiles = files.filter((file) => file.endsWith(".go"));
  const go = goScan(root, goFiles, request);
  if (typeof go === "string") problems.push({ kind: "copies", message: go });
  const declarations = [
    ...typescript.declarations,
    ...(typeof go === "string" ? [] : go.declarations),
  ];
  const failures = [...typescript.failures, ...(typeof go === "string" ? [] : go.failures)];
  const scan: CopyScan = {
    files: { typescript: typescript.files, go: typeof go === "string" ? 0 : go.files },
    schemas,
    declarations,
    matches: matchesOf(root, entries, schemas, declarations),
    failures,
    sameoutput: sameoutput.metadata,
  };
  // A file or a declaration fails where some entry with schemas reads it.
  const readers = entries
    .filter((entry) => schemas.some((schema) => schema.entry === (entry.id ?? fileId(entry))))
    .map((entry) => coveredBy(root, ownPaths(entry)));
  const read = (path: string) => readers.some((own) => !own(path));
  for (const failure of failures) {
    if (!read(failure.path)) continue;
    problems.push({
      kind: "copies",
      file: failure.path,
      message: `${failure.path}${failure.line === undefined ? "" : `:${failure.line}`}: ${failure.message}`,
    });
  }
  for (const declaration of declarations) {
    if (declaration.unresolved === undefined || !read(declaration.path)) continue;
    problems.push({
      kind: "copies",
      file: declaration.path,
      message: `${declaration.path}#${declaration.symbol} (${declaration.category}, line ${declaration.line}): the copy scan cannot read its members: ${declaration.unresolved}`,
    });
  }
  problems.push(...zodSourceProblems(entries, declarations, files));
  return { scan, problems };
}

/** The lines `bun run contracts:check` prints for the scan: what it read, and each match. */
export function copyScanLines(scan: CopyScan): string[] {
  const names = scan.matches.filter((match) => match.rule === "name").length;
  const lines = [
    `copy scan: read ${scan.files.typescript} TypeScript files and ${scan.files.go} Go files; ${names} name associations and ${scan.matches.length - names} structural associations of ${scan.schemas.length} schemas, from ${new Set(scan.matches.map((match) => match.declaration)).size} physical declarations`,
  ];
  const sorted = [...scan.matches].sort(
    (a, b) =>
      a.entry.localeCompare(b.entry) ||
      a.rule.localeCompare(b.rule) ||
      a.declaration.path.localeCompare(b.declaration.path) ||
      a.declaration.line - b.declaration.line ||
      a.schema.localeCompare(b.schema)
  );
  for (const { declaration, entry, schema, from, rule } of sorted) {
    lines.push(
      `copy scan: ${rule} match of ${entry} schema ${schema} (${from}): ${declaration.path}#${declaration.symbol} at ${JSON.stringify(declaration.at)} (${declaration.category}, line ${declaration.line})`
    );
  }
  lines.push(...(scan.listLines ?? []));
  return lines;
}
