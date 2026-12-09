// Standard mdast class-table reader for check:census.
// Reads declared committed Markdown from census.json (no runtime Git or working-tree reads)
// and emits source-bound AST facts so Conftest Rego makes every policy decision.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";

interface MdastNode {
  type: string;
  value?: string;
  children?: MdastNode[];
}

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

function plainText(node: MdastNode): string {
  if (typeof node.value === "string") {
    return node.value;
  }
  if (!Array.isArray(node.children)) {
    return "";
  }
  return node.children.map(plainText).join("");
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
  }) as unknown as MdastNode;

  for (const child of tree.children ?? []) {
    if (child.type === "heading") {
      if (facts.heading_found) {
        break;
      }
      if (plainText(child) === "File classes") {
        facts.heading_found = true;
      }
      continue;
    }

    if (child.type === "table" && facts.heading_found) {
      facts.table_found = true;
      const bodyRows = (child.children ?? []).slice(1);
      for (const row of bodyRows) {
        const firstCell = (row.children ?? [])[0];
        if (!firstCell) {
          facts.rows.push({ nodes: [], text: "" });
          continue;
        }
        const cellChildren = firstCell.children ?? [];
        const nodes = cellChildren.map((n) =>
          n.type === "inlineCode" ? "CodeSpan" : n.type,
        );
        facts.rows.push({
          nodes,
          text: plainText(firstCell),
        });
      }
      break;
    }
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

writeFileSync(
  outPath,
  `${JSON.stringify({ census_markdown: facts }, null, 2)}\n`,
  "utf8",
);
