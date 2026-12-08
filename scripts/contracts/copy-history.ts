// Copy associations only shrink. First inventories may name unchanged declarations of the base.
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import type { BaseEntry, Entry } from "../../packages/contracts/scripts/contracts-register";
import type { Declaration } from "../../packages/contracts/scripts/contracts-scan";
import { BASE_REF, type Base, baseText } from "./base";
import type { Problem } from "./problems";
import { locatorName } from "./sameoutput";
import { type CopyScan, entrySchemas, scanDeclarations } from "./scan";
import { schemaShapes } from "./schema-shape";
import { spawn } from "./spawn";

export interface CopyAssociation {
  entry: string;
  row: Entry["copies"][number];
  declaration: Declaration;
  label: string;
}
interface HistoricalSchema {
  entry: string;
  name: string;
  document: string;
  shape: string;
}

/** Builds only the base's documents, with that commit's command and frozen dependencies. */
function baseSchemas(base: Base, entries: BaseEntry[]): HistoricalSchema[] {
  const scratch = mkdtempSync(join(tmpdir(), "contracts-base-documents-"));
  const tree = join(scratch, "tree");
  let added = false;
  const schemas: HistoricalSchema[] = [];
  const failures: unknown[] = [];
  try {
    const checkout = spawn(["git", "worktree", "add", "--detach", tree, base.commit], base.root);
    if (checkout.exitCode !== 0)
      throw new Error(`git worktree add --detach exited ${checkout.exitCode}: ${checkout.stderr}`);
    added = true;
    for (const command of [
      ["bun", "install", "--frozen-lockfile"],
      ["bun", "run", "contracts"],
    ]) {
      const ran = spawn(command, tree);
      if (ran.exitCode !== 0)
        throw new Error(
          `${command.join(" ")} at base ${base.commit} exited ${ran.exitCode}: ${ran.stdout}\n${ran.stderr}`
        );
    }
    const shapes = new Map<string, (pointer: string) => string>();
    for (const entry of entries) {
      const found = entrySchemas(tree, tree, entry);
      if (found.problems.length > 0)
        throw new Error(found.problems.map((problem) => problem.message).join("\n"));
      for (const schema of found.schemas) {
        let shape = shapes.get(schema.document);
        if (shape === undefined) {
          shape = schemaShapes(JSON.parse(readFileSync(join(tree, schema.document), "utf8")));
          shapes.set(schema.document, shape);
        }
        schemas.push({
          entry: entry.id,
          name: schema.name,
          document: schema.document,
          shape: shape(schema.pointer),
        });
      }
    }
  } catch (error) {
    failures.push(error);
  }
  try {
    if (added) {
      const removed = spawn(["git", "worktree", "remove", "--force", tree], base.root);
      if (removed.exitCode !== 0)
        throw new Error(
          `git worktree remove ${tree} exited ${removed.exitCode}: ${removed.stderr}`
        );
    }
  } catch (error) {
    failures.push(error);
  }
  try {
    rmSync(scratch, { recursive: true, force: true });
  } catch (error) {
    failures.push(error);
  }
  if (failures.length > 0) throw new AggregateError(failures, failures.map(String).join("\n"));
  return schemas;
}

/** Reads the base source bytes through git show and the same parsers as the current scan.
 * Empty requirements ask for every structural occurrence, independent of its current members. */
function baseDeclarations(base: Base, rows: CopyAssociation[]): Declaration[] {
  const scratch = mkdtempSync(join(tmpdir(), "contracts-base-declarations-"));
  try {
    const paths = new Set(rows.map(({ row }) => row.path));
    // Workspace manifests distinguish an absent repository import from an external package.
    const listed = spawn(["git", "ls-tree", "-rz", "--name-only", base.commit], base.root);
    if (listed.exitCode !== 0)
      throw new Error(`git ls-tree ${BASE_REF} exited ${listed.exitCode}: ${listed.stderr}`);
    for (const file of listed.stdout.split("\0"))
      if (file === "package.json" || file.endsWith("/package.json")) paths.add(file);
    const files: string[] = [];
    for (const path of paths) {
      const text = baseText(base, path);
      if (text === undefined) continue;
      mkdirSync(dirname(join(scratch, path)), { recursive: true });
      writeFileSync(join(scratch, path), text);
      files.push(path);
    }
    const found = scanDeclarations(scratch, files, {
      names: [...new Set(rows.flatMap(({ row }) => locatorName(row.symbol)))],
      requirements: [[]],
    });
    if (found.failures.length > 0)
      throw new Error(
        found.failures
          .map((failure) => `${BASE_REF}:${failure.path}: ${failure.message}`)
          .join("\n")
      );
    return found.declarations;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

export function copyHistoryProblems(
  base: Base,
  entries: BaseEntry[],
  head: CopyScan,
  rows: CopyAssociation[]
): Problem[] {
  if (rows.length === 0) return [];
  const problems: Problem[] = [];
  const established = entries.some((entry) => entry.hasCopies);
  const groups = new Map<string, CopyAssociation[]>();
  for (const row of rows) {
    const key = JSON.stringify([row.entry, row.row.schema]);
    const group = groups.get(key) ?? [];
    group.push(row);
    groups.set(key, group);
  }
  let built: HistoricalSchema[] | undefined;
  const shapes = new Map<string, (pointer: string) => string>();
  const seeds: CopyAssociation[][] = [];
  for (const group of groups.values()) {
    const first = group[0];
    if (first === undefined) continue;
    const { entry: id, row } = first;
    let matched: { entry: string; name: string } | undefined;
    if (established) {
      const own = entries.find((entry) => entry.id === id);
      if (own?.copies.some((copy) => copy.schema === row.schema))
        matched = { entry: id, name: row.schema };
      else {
        built ??= baseSchemas(base, entries);
        const exact = built.find((schema) => schema.entry === id && schema.name === row.schema);
        if (exact !== undefined) matched = exact;
        else {
          const schema = head.schemas.find(
            (schema) => schema.entry === id && schema.name === row.schema
          );
          if (schema === undefined) continue; // The list checker names the missing schema.
          let shape = shapes.get(schema.document);
          if (shape === undefined) {
            shape = schemaShapes(JSON.parse(readFileSync(schema.documentFile, "utf8")));
            shapes.set(schema.document, shape);
          }
          const normalized = shape(schema.pointer);
          const sameEntry = built.filter(
            (candidate) => candidate.entry === id && candidate.shape === normalized
          );
          const candidates =
            sameEntry.length > 0
              ? sameEntry
              : built.filter((candidate) => candidate.shape === normalized);
          if (candidates.length > 1) {
            problems.push({
              kind: "copies",
              entry: id,
              message: `${id}: schema ${row.schema} has ambiguous history in ${BASE_REF}: ${candidates.map((candidate) => `${candidate.entry}#${candidate.name} (${candidate.document})`).join(", ")}; its rows cannot be compared against a union`,
            });
            continue;
          }
          matched = candidates[0];
        }
      }
    }
    if (matched === undefined) {
      seeds.push(group);
      continue;
    }
    const remaining = new Map<string, number>();
    for (const entry of entries) {
      if (entry.id !== matched.entry) continue;
      for (const copy of entry.copies) {
        if (copy.schema !== matched.name) continue;
        const key = JSON.stringify([copy.path, copy.symbol]);
        remaining.set(key, (remaining.get(key) ?? 0) + 1);
      }
    }
    for (const association of group) {
      const key = JSON.stringify([association.row.path, association.row.symbol]);
      const count = remaining.get(key) ?? 0;
      if (count > 0) remaining.set(key, count - 1);
      else
        problems.push({
          kind: "copies",
          entry: id,
          file: association.row.path,
          message: `${association.label}: schema ${row.schema}'s associations only shrink against ${BASE_REF} (${matched.entry}#${matched.name}); this row adds an occurrence`,
        });
    }
  }
  if (seeds.length > 0) {
    const declarations = baseDeclarations(base, seeds.flat());
    for (const group of seeds) {
      const remaining = new Map<string, number>();
      for (const declaration of declarations) {
        const key = JSON.stringify([declaration.path, declaration.symbol, declaration.canonical]);
        remaining.set(key, (remaining.get(key) ?? 0) + 1);
      }
      for (const association of group) {
        const declaration = association.declaration;
        const key = JSON.stringify([declaration.path, declaration.symbol, declaration.canonical]);
        const count = remaining.get(key) ?? 0;
        if (count > 0) remaining.set(key, count - 1);
        else
          problems.push({
            kind: "copies",
            entry: association.entry,
            file: declaration.path,
            message: `${association.label}: schema ${association.row.schema} may seed only unchanged declarations already in ${BASE_REF}; this occurrence is added or changed, or exceeds the base's unchanged occurrence multiplicity`,
          });
      }
    }
  }
  return problems;
}
