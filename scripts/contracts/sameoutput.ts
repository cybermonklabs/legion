// Old comparison copies are named one declaration at a time; a comparison file is not exempt.
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import { z } from "zod";
import type { Declaration } from "../../packages/contracts/scripts/contracts-scan";
import { declarationsAt } from "./declarations";
import type { Problem } from "./problems";

const text = z.string().trim().min(1);
const rowSchema = z.object({
  row: text,
  path: text,
  symbol: text,
  lines: text.regex(/^\d+-\d+$/).optional(),
  renamed: z.object({ name: text, file: text }).optional(),
});
type Row = z.infer<typeof rowSchema>;
const functions: Record<string, true> = { "ts-function": true, "go-func": true, "go-method": true };
export interface SameOutput {
  file: string;
  merge_base: string;
  rows: Row[];
}

/** The metadata governing this source path, never metadata for an entire comparison file. */
export function sameOutputFile(path: string): string | undefined {
  const parts = path.split("/");
  const index = parts.lastIndexOf("sameoutput", parts.length - 2);
  if (index >= 0) return `${parts.slice(0, index + 1).join("/")}/rows.json`;
  if (/^sameoutput_(?:.*_)?test\.go$/.test(posix.basename(path)))
    return posix.join(posix.dirname(path), "sameoutput_rows.json");
  return undefined;
}

export function readSameOutput(
  root: string,
  files: readonly string[]
): { metadata: SameOutput[]; problems: Problem[] } {
  const metadata: SameOutput[] = [];
  const problems: Problem[] = [];
  const names = new Set(
    files.map(sameOutputFile).filter((file): file is string => file !== undefined)
  );
  for (const file of [...names].sort()) {
    try {
      const parsed = z
        .object({ merge_base: z.string().regex(/^[0-9a-f]{40}$/), rows: z.array(rowSchema) })
        .parse(JSON.parse(readFileSync(join(root, file), "utf8")));
      metadata.push({ file, merge_base: parsed.merge_base, rows: parsed.rows });
    } catch (error) {
      // No metadata means no old copy can be left out. A missing file is diagnosed by each match.
      if (error instanceof Error && "code" in error && error.code === "ENOENT") continue;
      problems.push({
        kind: "copies",
        file,
        message: `${file}: unreadable sameoutput rows: ${error instanceof Error ? error.message : String(error)}`,
      });
    }
  }
  return { metadata, problems };
}

/** Requests include the containing declarations too, so a row cannot accidentally choose the
 * only matching occurrence while another occurrence of its name is invisible to the scan. */
export function locatorName(symbol: string): string[] {
  return symbol.includes("/") ? [] : [symbol.slice(symbol.lastIndexOf(".") + 1)];
}

export interface OldCopy {
  declaration: Declaration;
  metadata: SameOutput;
  row: Row;
}

export function oldCopies(
  root: string,
  metadata: readonly SameOutput[],
  declarations: readonly Declaration[]
): { copies: OldCopy[]; problems: Problem[] } {
  const copies: OldCopy[] = [];
  const problems: Problem[] = [];
  const snapshots = new Map<string, Declaration[]>();
  const unreadable = new Set<string>();
  for (const document of metadata) {
    const inScope = declarations.filter(
      (declaration) => sameOutputFile(declaration.path) === document.file
    );
    let source = snapshots.get(document.merge_base);
    if (source === undefined && !unreadable.has(document.merge_base)) {
      const documents = metadata.filter((other) => other.merge_base === document.merge_base);
      const scopes = new Set(documents.map((other) => other.file));
      const names = [
        ...documents.flatMap((other) => other.rows.flatMap((row) => locatorName(row.symbol))),
        ...declarations
          .filter((declaration) => scopes.has(sameOutputFile(declaration.path) ?? ""))
          .flatMap((declaration) => (declaration.name === undefined ? [] : [declaration.name])),
      ];
      try {
        source = declarationsAt(
          {
            root,
            commit: document.merge_base,
            ref: `sameoutput merge base ${document.merge_base}`,
          },
          documents.flatMap((other) => other.rows.map((row) => row.path)),
          [...new Set(names)]
        );
        snapshots.set(document.merge_base, source);
      } catch (error) {
        unreadable.add(document.merge_base);
        problems.push({
          kind: "copies",
          file: document.file,
          message: `${document.file}: cannot read old declarations at merge base ${document.merge_base}: ${error instanceof Error ? error.message : String(error)}`,
        });
      }
    }
    if (source === undefined) continue;
    for (const row of document.rows) {
      const symbol = row.renamed?.name ?? row.symbol;
      const targets = inScope.filter(
        (declaration) =>
          declaration.symbol === symbol &&
          (row.renamed === undefined || declaration.path === row.renamed.file)
      );
      if (targets.length > 1) {
        problems.push({
          kind: "copies",
          file: document.file,
          message: `${document.file}: sameoutput row ${row.row} for ${row.path}#${row.symbol} is ambiguous: ${targets.map((declaration) => `${declaration.path}#${declaration.symbol} at ${JSON.stringify(declaration.at)}`).join(", ")}; one row names one old declaration`,
        });
        continue;
      }
      const target = targets[0];
      if (target === undefined) continue;
      const originals = source.filter(
        (declaration) => declaration.path === row.path && declaration.symbol === row.symbol
      );
      if (originals.length !== 1) {
        problems.push({
          kind: "copies",
          file: document.file,
          message: `${document.file}: sameoutput row ${row.row}: merge base ${document.merge_base} has ${originals.length} declarations of ${row.path}#${row.symbol}; the old declaration is absent or ambiguous`,
        });
        continue;
      }
      const original = originals[0];
      if (original === undefined) continue;
      const [first, last] =
        row.lines === undefined
          ? [original.startLine, original.endLine]
          : row.lines.split("-").map(Number);
      if (
        first === undefined ||
        last === undefined ||
        first < original.startLine ||
        last > original.endLine ||
        first > last
      ) {
        problems.push({
          kind: "copies",
          file: document.file,
          message: `${document.file}: sameoutput row ${row.row}: lines ${row.lines} are outside ${row.path}#${row.symbol} (${original.startLine}-${original.endLine}) at merge base ${document.merge_base}`,
        });
        continue;
      }
      if (
        sameDeclaration(original, target) ||
        (row.lines !== undefined && functions[original.category] && functions[target.category])
      )
        copies.push({ declaration: target, metadata: document, row });
      const remaining = new Map<string, number>();
      for (const nested of source) {
        if (
          nested.path !== original.path ||
          nested.startLine < first ||
          nested.endLine > last ||
          !within(nested, original)
        )
          continue;
        const key = nestedIdentity(nested, original);
        remaining.set(key, (remaining.get(key) ?? 0) + 1);
      }
      for (const declaration of inScope) {
        if (declaration.path !== target.path || !within(declaration, target)) continue;
        const key = nestedIdentity(declaration, target);
        const count = remaining.get(key) ?? 0;
        if (count === 0) continue;
        remaining.set(key, count - 1);
        copies.push({ declaration, metadata: document, row });
      }
    }
  }
  return { copies, problems };
}

function within(declaration: Declaration, container: Declaration): boolean {
  return declaration.enclosing.some(
    (span) =>
      span.symbol === container.symbol &&
      span.startLine >= container.startLine &&
      span.endLine <= container.endLine
  );
}

function nestedIdentity(declaration: Declaration, container: Declaration): string {
  const prefix = `${container.symbol}/`;
  const symbol = declaration.symbol.startsWith(prefix)
    ? declaration.symbol.slice(prefix.length)
    : declaration.symbol;
  return JSON.stringify([declaration.language, symbol, declaration.canonical]);
}

/** The parsers already removed layout and comments. A recorded rename may change the declared
 * identifier alone, never a type, member, literal or body along with it. */
function sameDeclaration(original: Declaration, target: Declaration): boolean {
  if (original.canonical === target.canonical) return true;
  if (original.name === undefined || target.name === undefined || original.name === target.name)
    return false;
  for (
    let at = original.canonical.indexOf(original.name);
    at >= 0;
    at = original.canonical.indexOf(original.name, at + original.name.length)
  ) {
    if (
      original.canonical.slice(0, at) +
        target.name +
        original.canonical.slice(at + original.name.length) ===
      target.canonical
    )
      return true;
  }
  return false;
}
