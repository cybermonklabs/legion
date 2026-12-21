// The case tables (docs/contracts.md, "Case tables"): a rule both languages run is held by one
// table, `<owner package dir>/testdata/cases/<rule>.json`, which an entry's `cases` names with each
// test file that reads it. Each named table exists and is of the table's shape; each reader calls
// the harness, which it imports, with the table's literal path, and a Go reader is a file the plain
// test build compiles; an entry whose compatibility is `cases` names its tables, and each has a Go
// reader and a TypeScript reader; and cases are only added, against the base (base.ts), matched by
// rule across every registered table so that moving a table keeps its history.
import { existsSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import ts from "typescript";
import { z } from "zod";
import {
  type Entry,
  fileId,
  type RegisterDirs,
} from "../../packages/contracts/scripts/contracts-register";
import { BASE_REF, type Base, baseRegister, baseText, readBase } from "./base";
import type { Problem } from "./problems";

const text = z
  .string()
  .refine((value) => value.trim() !== "", "an empty value: write what it names");

/** One case: its name, unique in its table, and its input and wanted answer, each of which a
 * table writes, JSON null included. */
const CaseSchema = z.strictObject({ name: text, input: z.json(), want: z.json() });

/** A case table: its rule, the source of the rule (`<path>#<symbol>`) and one case at least. */
export const CaseTableFileSchema = z
  .strictObject({
    rule: text,
    source: text,
    cases: z.array(CaseSchema).min(1, "a case table holds one case at least"),
  })
  .superRefine((table, context) => {
    const seen = new Set<string>();
    for (const [index, { name }] of table.cases.entries()) {
      if (seen.has(name)) {
        context.addIssue({
          code: "custom",
          path: ["cases", index, "name"],
          message: `two cases are named ${name}: a case's name is its own`,
        });
      }
      seen.add(name);
    }
  });

export type CaseTable = z.infer<typeof CaseTableFileSchema>;
type Case = CaseTable["cases"][number];

/** What `text`, the table at `path`, holds, or why it is no case table. */
function parseTable(path: string, text: string): CaseTable | string {
  let document: unknown;
  try {
    document = JSON.parse(text);
  } catch (error) {
    return `is not JSON: ${error instanceof Error ? error.message : String(error)}`;
  }
  const parsed = CaseTableFileSchema.safeParse(document);
  if (!parsed.success)
    return `is malformed: ${z.prettifyError(parsed.error).replaceAll("\n", " ")}`;
  if (parsed.data.rule !== basename(path, ".json")) {
    return `is malformed: its rule ${parsed.data.rule} is not its file name, as <rule>.json names it`;
  }
  return parsed.data;
}

/** The module a TypeScript reader imports `cases` from, and the package a Go reader imports for
 * `contracttest.Cases`. */
const TS_HARNESS = "@legion/test-fixtures/contracts";
const GO_HARNESS = "github.com/sjawhar/envoy/contracttest";

/** Each path the TypeScript reader at `path` passes a `cases` call as its first argument, where
 * that argument is a string literal and the callee is the `cases` that a value import of
 * TS_HARNESS binds (under its own name, an alias, or a namespace's `cases`), read with the
 * TypeScript compiler: the text of a call that a comment or a string holds is no call, and a
 * function of the reader's own named `cases` is not the harness. */
function typeScriptPaths(path: string, text: string): string[] {
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest);
  const named = new Set<string>();
  const namespaces = new Set<string>();
  for (const statement of source.statements) {
    if (
      !ts.isImportDeclaration(statement) ||
      !ts.isStringLiteral(statement.moduleSpecifier) ||
      statement.moduleSpecifier.text !== TS_HARNESS
    ) {
      continue;
    }
    const clause = statement.importClause;
    if (clause === undefined || clause.isTypeOnly) continue;
    const bindings = clause.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) namespaces.add(bindings.name.text);
    else {
      for (const element of bindings.elements) {
        if (!element.isTypeOnly && (element.propertyName ?? element.name).text === "cases") {
          named.add(element.name.text);
        }
      }
    }
  }
  const paths: string[] = [];
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node)) {
      const callee = node.expression;
      const harness =
        (ts.isIdentifier(callee) && named.has(callee.text)) ||
        (ts.isPropertyAccessExpression(callee) &&
          ts.isIdentifier(callee.expression) &&
          namespaces.has(callee.expression.text) &&
          callee.name.text === "cases");
      const [first] = node.arguments;
      if (harness && first !== undefined && ts.isStringLiteralLike(first)) paths.push(first.text);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return paths;
}

/** One Go token. The alternatives are tried in this order at each place, and the last takes any
 * character, so the matches cover the text: a comment, a string or a rune is one token whatever
 * it holds, and a quote that nothing closes is a token of that one character. */
const GO_TOKEN =
  /\s+|\/\/[^\n]*|\/\*[\s\S]*?(?:\*\/|$)|`[^`]*`|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|[\p{L}_][\p{L}\p{Nd}_]*|\d[\w.]*|[\s\S]/gu;

const GO_IDENTIFIER = /^[\p{L}_][\p{L}\p{Nd}_]*$/u;

/** The value of a Go string literal token, or undefined for another token. */
function goString(token: string | undefined): string | undefined {
  if (token === undefined || !/^["`]./s.test(token)) return undefined;
  return token.startsWith('"') ? JSON.parse(token) : token.slice(1, -1);
}

/** The name Go `tokens` (comments and spaces left out) bind GO_HARNESS to in their import
 * declarations: the package's own name, or an alias. Undefined where nothing imports it, or
 * imports it only as `_` or `.`, since then no `<name>.Cases` call reaches the harness. */
function goHarnessName(tokens: string[]): string | undefined {
  for (let at = 0; at < tokens.length; at++) {
    if (tokens[at] !== "import") continue;
    const grouped = tokens[at + 1] === "(";
    let end = at + 1;
    if (grouped) {
      while (end < tokens.length && tokens[end] !== ")") end++;
    } else end = Math.min(at + 3, tokens.length);
    for (let spec = at + 1; spec < end; spec++) {
      if (goString(tokens[spec]) !== GO_HARNESS) continue;
      const before = tokens[spec - 1];
      if (before === "_" || before === ".") return undefined;
      if (before !== undefined && before !== "import" && GO_IDENTIFIER.test(before)) {
        return before;
      }
      return "contracttest";
    }
  }
  return undefined;
}

/** Each path Go source `text` passes a `contracttest.Cases` call as its second argument, where
 * that argument is a string literal and the call's package is GO_HARNESS as the source imports
 * it, read from Go's tokens: the text of a call that a comment or a string holds is no call. */
function goPaths(text: string): string[] {
  const tokens = (text.match(GO_TOKEN) ?? []).filter((token) => !/^(?:\s|\/[/*])/.test(token));
  const name = goHarnessName(tokens);
  if (name === undefined) return [];
  const call = [name, ".", "Cases", "("];
  const paths: string[] = [];
  for (let at = 0; at < tokens.length; at++) {
    if (!call.every((token, index) => tokens[at + index] === token)) continue;
    let comma = at + call.length;
    for (let depth = 0; comma < tokens.length; comma++) {
      const token = tokens[comma];
      if (depth === 0 && (token === "," || token === ")")) break;
      if (token === "(" || token === "[" || token === "{") depth++;
      else if (token === ")" || token === "]" || token === "}") depth--;
    }
    const literal = goString(tokens[comma + 1]);
    const after = tokens[comma + 2];
    if (tokens[comma] === "," && literal !== undefined && (after === "," || after === ")")) {
      paths.push(literal);
    }
  }
  return paths;
}

/** go/build's known GOOS and GOARCH values (syslist.go). A Go file name whose last `_` part before
 * `_test`, after the first `_`, is one of them builds only on that system (go/build's
 * goodOSArchFile); a `<GOOS>_<GOARCH>` pair ends in a GOARCH, so the last part decides. */
const GO_SYSTEM =
  /^(?:aix|android|darwin|dragonfly|freebsd|hurd|illumos|ios|js|linux|nacl|netbsd|openbsd|plan9|solaris|wasip1|windows|zos|386|amd64|amd64p32|arm|armbe|arm64|arm64be|loong64|mips|mipsle|mips64|mips64le|mips64p32|mips64p32le|ppc|ppc64|ppc64le|riscv|riscv64|s390|s390x|sparc|sparc64|wasm)$/;

/** Why `go test` on any system may leave the Go test file `path`, holding `text`, out of the
 * package it builds, or undefined where every build compiles it: a name starting with `_` or `.`,
 * which Go ignores; a GOOS or GOARCH name suffix, read as go/build reads it; or a build
 * constraint line among the comments before the package clause. */
function goExcluded(path: string, text: string): string | undefined {
  const name = basename(path);
  if (/^[_.]/.test(name)) return "its name starts with _ or ., and Go ignores such a file";
  const stem = name.slice(0, name.indexOf("."));
  const parts = stem.includes("_") ? stem.slice(stem.indexOf("_") + 1).split("_") : [];
  if (parts[parts.length - 1] === "test") parts.pop();
  const last = parts[parts.length - 1];
  if (last !== undefined && GO_SYSTEM.test(last)) {
    return `its name ends in the system name ${last}, which builds it on that system alone`;
  }
  for (const line of text.split("\n")) {
    const trimmed = line.trim();
    if (trimmed === "") continue;
    if (!trimmed.startsWith("//")) break;
    if (/^\/\/go:build(?:\s|$)/.test(trimmed) || /^\/\/\s*\+build(?:\s|$)/.test(trimmed)) {
      return `its build constraint ${trimmed}`;
    }
  }
  return undefined;
}

/** Each case-table problem of `entries`, the register at `root` read from `dirs`. */
export function caseProblems(root: string, entries: Entry[], dirs: RegisterDirs): Problem[] {
  const problems: Problem[] = [];
  const tables = new Map<string, CaseTable>();
  const unreadable = new Set<string>();
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    const fail = (message: string, file?: string) =>
      problems.push({ kind: "cases", entry: id, file, message: `${id}: ${message}` });
    if (entry.compatibility === "cases" && entry.cases.length === 0) {
      fail(
        "compatibility is cases, and it names no case table: name each table and its readers under cases, or give compatibility {none: <reason>}"
      );
    }
    for (const { path, readers } of entry.cases) {
      if (!existsSync(join(root, path))) {
        fail(`case table ${path} does not exist`, path);
        unreadable.add(path);
      } else {
        const table = parseTable(path, readFileSync(join(root, path), "utf8"));
        if (typeof table === "string") {
          fail(`case table ${path} ${table}`, path);
          unreadable.add(path);
        } else tables.set(path, table);
      }
      for (const reader of readers) {
        const go = reader.endsWith("_test.go");
        const harness = go ? `contracttest.Cases of ${GO_HARNESS}` : `cases of ${TS_HARNESS}`;
        if (!existsSync(join(root, reader))) {
          fail(`case table ${path}: reader ${reader} does not exist`, reader);
          continue;
        }
        const text = readFileSync(join(root, reader), "utf8");
        const excluded = go ? goExcluded(reader, text) : undefined;
        if (excluded !== undefined) {
          fail(
            `case table ${path}: reader ${reader} is left out of the test build (${excluded}), so it reads nothing: a reader carries no build constraint`,
            reader
          );
          continue;
        }
        if (!(go ? goPaths(text) : typeScriptPaths(reader, text)).includes(path)) {
          fail(
            `case table ${path}: reader ${reader} does not call ${harness} with "${path}"`,
            reader
          );
        }
      }
      if (entry.compatibility === "cases") {
        for (const [language, suffix] of [
          ["Go", "_test.go"],
          ["TypeScript", ".test.ts"],
        ] as const) {
          if (!readers.some((reader) => reader.endsWith(suffix))) {
            fail(
              `case table ${path} has no ${language} reader, and compatibility cases needs one in each language`,
              path
            );
          }
        }
      }
    }
  }
  const base = readBase(root);
  if ("kind" in base) return [...problems, base];
  try {
    problems.push(...onlyAdded(base, dirs, tables, unreadable));
  } catch (error) {
    problems.push({
      kind: "base",
      message: `${BASE_REF}: its case tables are unreadable, so whether a case was deleted is unknown: ${error instanceof Error ? error.message : String(error)}`,
    });
  }
  return problems;
}

/** Each case of a table the base registers that the tree's registered tables no longer hold as it
 * was: a case is kept where a table of its rule holds a case equal to it in name, input and want,
 * changed where that rule holds its name with another input or want, and deleted otherwise. A
 * rule is matched across every registered table of both, wherever the table lies; a base table at
 * a path whose table the tree holds missing or malformed is left to that problem. */
function onlyAdded(
  base: Base,
  dirs: RegisterDirs,
  tables: Map<string, CaseTable>,
  unreadable: Set<string>
): Problem[] {
  const head = new Map<string, Map<string, Case>>();
  for (const table of tables.values()) {
    const cases = head.get(table.rule) ?? new Map<string, Case>();
    for (const found of table.cases) cases.set(found.name, found);
    head.set(table.rule, cases);
  }
  const problems: Problem[] = [];
  const read = new Set<string>();
  for (const entry of baseRegister(base, dirs)) {
    for (const { path } of entry.cases) {
      if (read.has(path)) continue;
      read.add(path);
      const text = baseText(base, path);
      if (text === undefined)
        throw new Error(`${entry.file} names case table ${path}, which ${BASE_REF} does not hold`);
      const table = parseTable(path, text);
      if (typeof table === "string") throw new Error(`${BASE_REF}:${path} ${table}`);
      if (unreadable.has(path)) continue;
      const kept = head.get(table.rule);
      for (const was of table.cases) {
        const now = kept?.get(was.name);
        if (now !== undefined && isDeepStrictEqual(now, was)) continue;
        problems.push({
          kind: "cases",
          file: path,
          message: `case table rule ${table.rule}: case ${was.name} ${now === undefined ? "is deleted" : "changed its input or want"}, and ${BASE_REF} holds it (${path}): cases are only added, so add a case of a new name`,
        });
      }
    }
  }
  return problems;
}
