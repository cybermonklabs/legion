// A listed row locates one declaration. Coverage is per schema; physical occurrences count once.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type BaseEntry,
  type Entry,
  fileId,
  parseBaseRegisterFile,
  type RegisterDirs,
} from "../../packages/contracts/scripts/contracts-register";
import type { Declaration } from "../../packages/contracts/scripts/contracts-scan";
import { BASE_REF, baseRegister, readBase } from "./base";
import { type CopyAssociation, copyHistoryProblems } from "./copy-history";
import type { Problem } from "./problems";
import { oldCopies, sameOutputFile } from "./sameoutput";
import type { CopyScan } from "./scan";

/** Checks the lists against the scanner's declarations, without imposing a candidate category
 * of its own. Each scanner addition therefore participates in the same coverage/history rules. */
export function copyListProblems(
  root: string,
  entries: Entry[],
  dirs: RegisterDirs,
  scan: CopyScan
): { problems: Problem[]; lines: string[] } {
  const problems: Problem[] = [];
  const lines: string[] = [];
  const copies: CopyAssociation[] = [];
  const covered = new Map<string, Set<Declaration>>();
  const bySymbol = new Map<string, Declaration[]>();
  for (const declaration of scan.declarations) {
    const key = JSON.stringify([declaration.path, declaration.symbol]);
    const group = bySymbol.get(key) ?? [];
    group.push(declaration);
    bySymbol.set(key, group);
  }
  const matches = new Map<string, Set<Declaration>>();
  for (const match of scan.matches) {
    for (const key of [
      JSON.stringify([match.entry, match.schema, match.rule]),
      JSON.stringify([match.entry, match.rule]),
    ]) {
      const group = matches.get(key) ?? new Set<Declaration>();
      group.add(match.declaration);
      matches.set(key, group);
    }
  }
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    for (const list of ["copies", "kept_names", "kept_matches"] as const) {
      const seen = new Map<string, Set<Declaration>>();
      for (const row of entry[list]) {
        const schema = "schema" in row ? row.schema : undefined;
        const label = `${id}: ${list} row ${row.path}#${row.symbol}${row.at === undefined ? "" : ` at ${JSON.stringify(row.at)}`}`;
        const fail = (message: string) =>
          problems.push({
            kind: "copies",
            entry: id,
            file: row.path,
            message: `${label}: ${message}`,
          });
        if (sameOutputFile(row.path) !== undefined) {
          fail(
            "a register list cannot name a sameoutput file; only its metadata may name the old declaration"
          );
          continue;
        }
        const candidates = bySymbol.get(JSON.stringify([row.path, row.symbol])) ?? [];
        const found =
          row.at === undefined
            ? candidates
            : candidates.filter((declaration) => declaration.at === row.at);
        if (found.length === 0) {
          fail("no declaration matches this path, symbol and at locator");
          continue;
        }
        if (found.length > 1) {
          fail(
            `ambiguous declaration (${found.length} occurrences); give at the exact first line, with its #<n> suffix where repeated`
          );
          continue;
        }
        const declaration = found[0];
        if (declaration === undefined) continue;
        if (
          schema !== undefined &&
          !scan.schemas.some((found) => found.entry === id && found.name === schema)
        ) {
          fail(`its entry has no schema ${schema}`);
          continue;
        }
        const sameSchema = schema ?? "";
        const used = seen.get(sameSchema) ?? new Set<Declaration>();
        if (used.has(declaration)) {
          fail(
            `schema ${schema ?? declaration.name} lists the same physical occurrence twice; a duplicate row invents no occurrence`
          );
          continue;
        }
        used.add(declaration);
        seen.set(sameSchema, used);
        const rule = list === "kept_names" ? "name" : "structural";
        if (
          list !== "copies" &&
          !matches
            .get(JSON.stringify(list === "kept_names" ? [id, rule] : [id, schema, rule]))
            ?.has(declaration)
        ) {
          fail(
            list === "kept_names"
              ? "the declaration no longer exactly matches any schema name of this entry"
              : `the declaration no longer structurally matches schema ${schema}`
          );
          continue;
        }
        if (list === "copies" && "child" in row) {
          copies.push({ entry: id, row, declaration, label });
          lines.push(
            `copy lists: copy ${id} schema ${schema}: ${row.path}#${row.symbol} at ${JSON.stringify(declaration.at)}; deleting child ${row.child}`
          );
          for (const rule of ["name", "structural"]) {
            const key = JSON.stringify([id, schema, rule]);
            const group = covered.get(key) ?? new Set<Declaration>();
            group.add(declaration);
            covered.set(key, group);
          }
        } else if ("reason" in row) {
          let frozen = "";
          if ("frozen_reader" in row && row.frozen_reader !== undefined) {
            const { release, provenance } = row.frozen_reader;
            frozen = `; frozen reader ${release} (${"commit" in provenance ? `commit ${provenance.commit}` : `sha256 ${provenance.sha256}`})`;
          }
          lines.push(
            `copy lists: ${list === "kept_names" ? `kept name ${id}` : `kept match ${id} schema ${schema}`}: ${row.path}#${row.symbol} at ${JSON.stringify(declaration.at)}; ${row.reason}${frozen}`
          );
          const key = JSON.stringify(list === "kept_names" ? [id, rule] : [id, schema, rule]);
          const group = covered.get(key) ?? new Set<Declaration>();
          group.add(declaration);
          covered.set(key, group);
        }
      }
    }
  }
  const old = oldCopies(root, scan.sameoutput, scan.declarations);
  problems.push(...old.problems);
  const matching = new Set(scan.matches.map((match) => match.declaration));
  const exempt = new Set(old.copies.map((copy) => copy.declaration));
  for (const { declaration, metadata, row } of old.copies) {
    if (matching.has(declaration))
      lines.push(
        `copy lists: sameoutput row ${row.row}: ${declaration.path}#${declaration.symbol} at ${JSON.stringify(declaration.at)}; ${metadata.file} names ${row.path}#${row.symbol}${row.lines === undefined ? "" : ` lines ${row.lines}`}`
      );
  }
  let baseEntries: BaseEntry[] = [];
  const base = readBase(root);
  try {
    if ("kind" in base)
      problems.push({ ...base, message: `${base.message}; the copy inventory base is unknown` });
    else baseEntries = baseRegister(base, dirs);
  } catch (error) {
    problems.push({
      kind: "base",
      message: `${BASE_REF}: its copy inventory is unreadable: ${error instanceof Error ? error.message : String(error)}`,
    });
  }
  // Initial lists are delivered separately from the consumer. Empty written keys enable coverage
  // too, and an established base cannot turn coverage off by dropping its head's keys.
  const enabled =
    baseEntries.some((entry) => entry.hasCopyLists) ||
    entries.some(
      (entry) =>
        parseBaseRegisterFile(entry.file, readFileSync(join(root, entry.file), "utf8")).hasCopyLists
    );
  if (enabled) {
    for (const match of scan.matches) {
      const { declaration, entry, schema, rule } = match;
      if (exempt.has(declaration)) continue;
      if (covered.get(JSON.stringify([entry, schema, rule]))?.has(declaration)) continue;
      if (rule === "name" && covered.get(JSON.stringify([entry, rule]))?.has(declaration)) continue;
      problems.push({
        kind: "copies",
        entry,
        file: declaration.path,
        message: `unlisted ${rule} match of ${entry} schema ${schema}: ${declaration.path}#${declaration.symbol} at ${JSON.stringify(declaration.at)} (${declaration.category}, line ${declaration.line})${sameOutputFile(declaration.path) === undefined ? "" : "; no sameoutput metadata row names this old declaration"}`,
      });
    }
  } else
    lines.push(
      "copy lists: unlisted-match enforcement is deferred while neither head nor base register has a copies, kept_names or kept_matches key; remove this condition when the initial inventory is seeded"
    );
  if (!("kind" in base)) {
    try {
      problems.push(...copyHistoryProblems(base, baseEntries, scan, copies));
    } catch (error) {
      problems.push({
        kind: "base",
        message: `${BASE_REF} (${base.commit}): its copy inventory cannot be compared: ${error instanceof Error ? error.message : String(error)}`,
      });
    }
  }
  lines.unshift(
    `copy lists: ${copies.length} copy associations, ${new Set(copies.map((copy) => copy.declaration)).size} physical declaration occurrences`
  );
  return { problems, lines };
}
