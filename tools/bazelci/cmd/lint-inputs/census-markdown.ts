// Emits committed class-table facts from the mdast tree, not lint decisions.
// Conftest Rego makes every refusal from these source-bound Markdown facts.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { toString as mdastText } from "mdast-util-to-string";
import { gfm } from "micromark-extension-gfm";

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

function extractFacts(source: string): CensusMarkdownFacts {
  const facts: CensusMarkdownFacts = {
    schema: 1,
    source_sha256: createHash("sha256").update(source, "utf8").digest("hex"),
    heading_found: false,
    table_found: false,
    rows: [],
  };
  const tree = fromMarkdown(source, {
    extensions: [gfm()],
    mdastExtensions: [gfmFromMarkdown()],
  });
  // Only the root's children count: the first "File classes" heading, then the first table
  // before the next heading, whose rows after the header give the facts in their order.
  for (const node of tree.children) {
    if (node.type === "heading") {
      if (facts.heading_found) break;
      facts.heading_found = mdastText(node) === "File classes";
      continue;
    }
    if (node.type !== "table" || !facts.heading_found) continue;
    facts.table_found = true;
    for (const row of node.children.slice(1)) {
      const firstCell = row.children[0];
      facts.rows.push({
        nodes: (firstCell?.children ?? []).map((child) =>
          child.type === "inlineCode" ? "CodeSpan" : child.type
        ),
        text: firstCell ? mdastText(firstCell) : "",
      });
    }
    break;
  }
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

writeFileSync(outPath, `${JSON.stringify({ census_markdown: facts }, null, 2)}\n`, "utf8");
