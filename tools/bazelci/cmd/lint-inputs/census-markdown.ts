// A remark plugin emits committed class-table facts, not lint decisions.
// Conftest Rego makes every refusal from these source-bound Markdown facts.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import type { Root } from "mdast";
import { toString } from "mdast-util-to-string";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { EXIT, SKIP, visit } from "unist-util-visit";

interface CensusClassCell {
  nodes: string[];
  text: string;
}

interface CensusMarkdownFacts {
  schema: number;
  source_sha256: string;
  heading_found: boolean;
  table_found: boolean;
  rows: CensusClassCell[];
}

function censusMarkdown(facts: CensusMarkdownFacts) {
  return (tree: Root) => {
    visit(tree, (node, _index, parent) => {
      if (parent?.type !== "root") return;
      if (node.type === "heading") {
        if (facts.heading_found) return EXIT;
        facts.heading_found = toString(node) === "File classes";
        return SKIP;
      }
      if (node.type !== "table" || !facts.heading_found) return SKIP;
      facts.table_found = true;
      visit(node, "tableRow", (row, index) => {
        if (index === 0) return SKIP;
        const firstCell = row.children[0];
        facts.rows.push({
          nodes: (firstCell?.children ?? []).map((child) =>
            child.type === "inlineCode" ? "CodeSpan" : child.type,
          ),
          text: firstCell ? toString(firstCell) : "",
        });
        return SKIP;
      });
      return EXIT;
    });
  };
}

function extractFacts(source: string): CensusMarkdownFacts {
  const facts: CensusMarkdownFacts = {
    schema: 1,
    source_sha256: createHash("sha256").update(source, "utf8").digest("hex"),
    heading_found: false,
    table_found: false,
    rows: [],
  };
  const processor = unified()
    .use(remarkParse)
    .use(remarkGfm)
    .use(censusMarkdown, facts);
  processor.runSync(processor.parse(source));
  return facts;
}

const [, , censusPath, outPath] = process.argv;
if (!censusPath || !outPath) {
  console.error("usage: bun census-markdown.ts <census.json> <out.json>");
  process.exit(2);
}

const doc = JSON.parse(readFileSync(censusPath, "utf8")) as {
  class_table?: unknown;
};

let facts: CensusMarkdownFacts | Record<string, never> = {};
if (typeof doc.class_table === "string") {
  facts = extractFacts(doc.class_table);
}

writeFileSync(
  outPath,
  `${JSON.stringify({ census_markdown: facts }, null, 2)}\n`,
  "utf8",
);
