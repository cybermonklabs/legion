import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";

export interface MathCanonicalRow {
  source: string;
  cell: boolean;
  canonical: string;
}

export interface MathPropertyRow {
  source: string;
  canonical: string;
  cell_canonical: string;
}

export interface MathCanonicalData {
  canonical: MathCanonicalRow[];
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
