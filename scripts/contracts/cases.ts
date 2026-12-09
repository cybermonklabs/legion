// The case tables (docs/contracts.md, "Case tables"): a rule both languages run is held by one
// table, `<owner package dir>/testdata/cases/<rule>.json`, which an entry's `cases` names with each
// test file that reads it. Each named table exists and is of the table's shape; each reader calls
// the harness with the table's literal path; an entry whose compatibility is `cases` names its
// tables, and each has a Go reader and a TypeScript reader; and cases are only added, against the
// base (base.ts), matched by rule across every registered table so that moving a table keeps its
// history.
import { existsSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { isDeepStrictEqual } from "node:util";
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

/** Each Go string literal or raw string `text` passes as the second argument of a
 * `contracttest.Cases` call, and each TypeScript string literal it passes as the first argument of
 * a `cases` call. Comments are left out, so a call that is a comment reads nothing. */
function readPaths(text: string, go: boolean): string[] {
  const code = withoutComments(text);
  const call = go
    ? /\bcontracttest\.Cases\s*\(\s*[^,()]+,\s*("(?:[^"\\\n]|\\.)*"|`[^`]*`)/g
    : /(?<![\w$.])cases\s*\(\s*("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|`[^`$]*`)/g;
  return [...code.matchAll(call)].map(([, literal = ""]) =>
    literal.startsWith('"') ? JSON.parse(literal) : literal.slice(1, -1)
  );
}

/** `text` with each `//` and `/* *\/` comment blanked, outside string, rune and template
 * literals, which Go and TypeScript both write with `"`, `'` and a backquote. */
function withoutComments(text: string): string {
  let out = "";
  let quote = "";
  for (let at = 0; at < text.length; at++) {
    const char = text.charAt(at);
    if (quote !== "") {
      out += char;
      if (char === "\\" && quote !== "`") out += text.charAt(++at);
      else if (char === quote || (char === "\n" && quote !== "`")) quote = "";
    } else if (char === "/" && text[at + 1] === "/") {
      while (at < text.length && text[at] !== "\n") at++;
      out += "\n";
    } else if (char === "/" && text[at + 1] === "*") {
      const end = text.indexOf("*/", at + 2);
      at = end === -1 ? text.length : end + 1;
      out += " ";
    } else {
      if (char === '"' || char === "'" || char === "`") quote = char;
      out += char;
    }
  }
  return out;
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
        const harness = go ? "contracttest.Cases" : "cases";
        if (!existsSync(join(root, reader))) {
          fail(`case table ${path}: reader ${reader} does not exist`, reader);
        } else if (!readPaths(readFileSync(join(root, reader), "utf8"), go).includes(path)) {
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
