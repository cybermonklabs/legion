import { expect } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { mathBlockSchema as stagedSchema } from "./block-schema-fixture";

export interface MathCanonicalRow {
  source: string;
  cell: boolean;
  canonical: string;
}

export interface MathCellVerbArgumentRow extends MathCanonicalRow {
  name: string;
  accepted_scope: "strict" | "cell-verb-argument";
}

export interface MathPropertyRow {
  source: string;
  canonical: string;
  cell_canonical: string;
}

/** A live tree, exact writing, and an explicit expected reading only when it differs. */
export interface MathWrittenTree {
  name: string;
  tree: DocumentJSON;
  written: string;
  reads?: DocumentJSON;
}

type MathSourcePart = string | [number, number] | { each: [number, number]; before: string };

export interface MathCanonicalData {
  canonical: MathCanonicalRow[];
  dollar_macros: MathCanonicalRow[];
  large_canonical: {
    source: MathSourcePart[];
    cell: boolean;
    canonical: MathSourcePart[];
  }[];
  taken_delimiters: {
    source: MathSourcePart[];
    cell: boolean;
    canonical_sha256: string;
  }[];
  edges: { edge: string; space: boolean }[];
  dollars_before_a_formula: { markdown: string; reads: [string, string][]; written: string }[];
  boundaries: {
    name: string;
    tree: DocumentJSON;
    canonical: DocumentJSON;
    written: string;
    browser_written?: string;
    browser_canonical?: DocumentJSON;
  }[];
  line_endings: { markdown: string; formulas: string[] }[];
  nul_formulas: MathWrittenTree[];
  trailing_backslashes: MathWrittenTree[];
  final_breaks: MathWrittenTree[];
  fused_delimiter_runs: MathWrittenTree[];
  attention_without_lossless_reference: MathWrittenTree[];
  attention_markers: MathWrittenTree[];
  attention_unmarked: MathWrittenTree[];
  attention_marker_refusals: MathWrittenTree[];
  attention_strikes: MathWrittenTree[];
  attention_link_labels: MathWrittenTree[];
  attention_references: MathWrittenTree[];
  mark_edge_spaces: MathWrittenTree[];
  attention_cells: MathWrittenTree[];
  attention_mark_orders: MathWrittenTree[];
  autolink_addresses: MathWrittenTree[];
  named_texts: {
    paragraph: string;
    markdown: string;
    browser_markdown: string;
    formulas: string[];
  }[];
  cell_verb_arguments: MathCellVerbArgumentRow[];
  fence_endings: {
    markdown: string;
    source: string;
    written: string;
    browser_written?: string;
  }[];
  kept_formula_texts: {
    markdown: string;
    formulas: string[];
    written: string;
    browser_written?: string;
  }[];
  kept_formula_sources: { markdown: string; formulas: string[] }[];
  footnote_grammars: { math: boolean; markdown: string; written: string }[];
  display_line_ending_containers: { name: string; markdown: string; around: string[] }[];
}

// Go writes these rows from pmdoc's canonical-source and property tests and holds the files to them.
export const mathCanonicalData: MathCanonicalData = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-canonical-source.json",
      import.meta.url
    ),
    "utf8"
  )
);

export const mathPropertyRows: MathPropertyRow[] = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-property-sources.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** Decode literals, inclusive ranges and prefixed range items; Go alone defines the recipes. */
function sourceParts(parts: MathSourcePart[]): string {
  return parts
    .map((part) => {
      if (typeof part === "string") return part;
      const [first, last] = Array.isArray(part) ? part : part.each;
      const prefix = Array.isArray(part) ? "" : part.before;
      const chars: string[] = [];
      for (let code = first; code <= last; code++) chars.push(prefix + String.fromCodePoint(code));
      return chars.join("");
    })
    .join("");
}

export const mathLargeCanonicalRows: MathCanonicalRow[] = mathCanonicalData.large_canonical.map(
  (row) => ({
    source: sourceParts(row.source),
    cell: row.cell,
    canonical: sourceParts(row.canonical),
  })
);

export const mathTakenDelimiterRows = mathCanonicalData.taken_delimiters.map((row) => ({
  source: sourceParts(row.source),
  cell: row.cell,
  canonicalSHA256: row.canonical_sha256,
}));

let blockNumber = 0;
export const creatingEngine = () =>
  createHeadlessProof({ blockSchema: stagedSchema, blockId: () => `b-${++blockNumber}` });

export function withoutIds(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutIds);
  if (value === null || typeof value !== "object") return value;
  const out: Record<string, unknown> = {};
  for (const [key, inner] of Object.entries(value)) {
    if (key !== "blockId") out[key] = withoutIds(inner);
  }
  return out;
}

export function formulaSources(doc: ProseMirrorNode, type: "math_inline" | "math_block"): string[] {
  const sources: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === type) sources.push(node.textContent);
  });
  return sources;
}

/**
 * Holds an engine to one of Go's shared written trees: it writes the live tree as exactly
 * the text Go writes, which the grammar-aware reader reads as the row's tree, and a second save
 * writes the same text. A reading build can write stored formulas without creating them on parse.
 */
export function expectWrittenTreeReadsBack(
  engine: HeadlessProofEditor,
  row: MathWrittenTree,
  reader = engine
): void {
  const { name, tree, written, reads } = row;
  const want = withoutIds(documentFromJSON(engine.schema, reads ?? tree).toJSON());
  let current = documentFromJSON(engine.schema, tree);
  for (const save of [1, 2]) {
    const actual = engine.serializeMarkdown(current);
    expect([name, save, actual]).toEqual([name, save, written]);
    const back = reader.parseMarkdown(actual);
    current = reader === engine ? back : documentFromJSON(engine.schema, back.toJSON());
    expect([name, save, withoutIds(current.toJSON())]).toEqual([name, save, want]);
  }
}
