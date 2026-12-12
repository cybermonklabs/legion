import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";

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

/** A live tree, the exact text both writers write of it, and the tree that text reads back as. */
export interface MathWrittenTree {
  name: string;
  tree: DocumentJSON;
  written: string;
  reads: DocumentJSON;
}

/**
 * A tree holding a formula, Go's exact text of it (written) and the browser editor's own text of
 * it where that differs (browser_written); a refusal row holds the browser's text alone.
 */
export interface MathAttentionMarkerRow {
  name: string;
  tree: DocumentJSON;
  written: string;
  browser_written?: string;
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
  fused_delimiter_runs: MathWrittenTree[];
  attention_without_lossless_reference: {
    name: string;
    tree: DocumentJSON;
    written: string;
    browser_written?: string;
  }[];
  attention_markers: MathAttentionMarkerRow[];
  attention_unmarked: MathAttentionMarkerRow[];
  attention_marker_refusals: (Omit<MathAttentionMarkerRow, "written"> & {
    browser_written: string;
  })[];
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
