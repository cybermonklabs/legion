// Old comparison copies are named one declaration at a time; a comparison file is not exempt.
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import { z } from "zod";
import type { Declaration } from "../../packages/contracts/scripts/contracts-scan";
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
export interface SameOutput {
  file: string;
  rows: Row[];
}

/** The metadata governing this source path, never metadata for an entire comparison file. */
export function sameOutputFile(path: string): string | undefined {
  const parts = path.split("/");
  const index = parts.lastIndexOf("sameoutput", parts.length - 2);
  if (index >= 0) return `${parts.slice(0, index + 1).join("/")}/rows.json`;
  if (/^sameoutput_.*\.go$/.test(posix.basename(path)))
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
        .object({ rows: z.array(rowSchema) })
        .parse(JSON.parse(readFileSync(join(root, file), "utf8")));
      metadata.push({ file, rows: parsed.rows });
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
  metadata: readonly SameOutput[],
  declarations: readonly Declaration[]
): { copies: OldCopy[]; problems: Problem[] } {
  const copies: OldCopy[] = [];
  const problems: Problem[] = [];
  for (const document of metadata) {
    const inScope = declarations.filter(
      (declaration) => sameOutputFile(declaration.path) === document.file
    );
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
      for (const declaration of inScope) {
        if (
          declaration === target ||
          (declaration.path === target.path &&
            declaration.enclosing.some(
              (span) =>
                span.symbol === target.symbol &&
                span.startLine === target.startLine &&
                span.endLine === target.endLine
            ))
        )
          copies.push({ declaration, metadata: document, row });
      }
    }
  }
  return { copies, problems };
}
