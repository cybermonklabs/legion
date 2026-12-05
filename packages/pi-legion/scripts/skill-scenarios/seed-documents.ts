import { readFileSync } from "node:fs";
import { type BlockSchema, parseCanonicalBlockReference } from "@legion/contracts";
import type { z } from "zod";
import type { CaseDispatch } from "./forward-world";

const schema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const pointerAttributes = new Map(
  schema.types.map(({ name, attributes }) => [
    name,
    new Map(Object.entries(attributes).filter(([, attribute]) => attribute.kind === "block[]")),
  ])
);

/** Dispatch's ArtifactSlug spelling. The primary document is always `spec`, not `spec-md`. */
function artifactSlug(name: string): string {
  return (
    name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-|-$/g, "") || "artifact"
  );
}

type Pointer = { ref: string; document: string; checkedAtWrite: boolean };

/** Read the typed-block opening lines Dispatch's Markdown renderer writes. Attribute names and
 * kinds come from the same manifest as pmdoc.BlockPointers, not from the text of a block. */
function* blockPointers(markdown: string): Iterable<Pointer> {
  let fence: { marker: string; quotes: number } | undefined;
  const frontmatter = /^---[ \t]*\r?\n(?:[^\n]*\n)*?---[ \t]*(?:\r?\n|$)/.exec(markdown);
  for (const line of markdown.slice(frontmatter?.[0].length ?? 0).split(/\r?\n/)) {
    const prefix = /^[ \t]*(?:>[ \t]*)*/.exec(line)?.[0] ?? "";
    const quotes = prefix.match(/>/g)?.length ?? 0;
    const unquoted = line.slice(prefix.length);
    if (fence !== undefined && quotes < fence.quotes) fence = undefined;
    if (fence !== undefined) {
      const close = /^(`{3,}|~{3,})[ \t]*$/.exec(unquoted)?.[1];
      if (quotes === fence.quotes && close?.startsWith(fence.marker)) fence = undefined;
      continue;
    }
    const content = unquoted.replace(/^(?:[-+*]|\d+[.)])[ \t]+/, "");
    const [, marker, info] = /^(`{3,}|~{3,})(.*)$/.exec(content) ?? [];
    if (marker !== undefined && !(marker.startsWith("`") && info?.includes("`"))) {
      fence = { marker, quotes };
      continue;
    }
    const [, type = "", attributes = ""] = /^:{3,}([\w-]+)\{(.*)\}[ \t]*$/.exec(content) ?? [];
    const declared = pointerAttributes.get(type);
    if (declared === undefined || declared.size === 0) continue;
    for (const [, name = "", value = ""] of attributes.matchAll(
      /(?:^|[ \t]+)([\w-]+)="([^"]*)"/g
    )) {
      const attribute = declared.get(name);
      if (attribute === undefined) continue;
      for (const ref of value.split(/\s+/)) {
        const target = parseCanonicalBlockReference(ref);
        if (target !== undefined) {
          yield {
            ref,
            document: `${target.issue ?? target.project}/${target.document}`,
            // CheckBlockPointers only looks up targets of attributes that declare target types.
            checkedAtWrite: (attribute.targets?.length ?? 0) > 0,
          };
        }
      }
    }
  }
}

export type SeedDocument = {
  issue: string;
  /** None for the primary spec. */
  name?: string;
  markdown: string;
  pointers: Pointer[];
};

/** The documents the run will write, keyed by the same issue and slug as a block reference.
 * Check only document presence here; Dispatch checks the target block, type and scope on write. */
export function capturedSeedDocuments({
  issues,
}: z.infer<typeof CaseDispatch>): Map<string, SeedDocument> {
  const documents = new Map<string, SeedDocument>();
  function add(issue: string, markdown: string, name?: string): void {
    const slug = name === undefined ? "spec" : artifactSlug(name);
    documents.set(`${issue}/${slug}`, {
      issue,
      name,
      markdown,
      pointers: [...blockPointers(markdown)],
    });
  }
  for (const issue of issues) {
    if (issue.spec !== undefined) add(issue.key, issue.spec);
    for (const { name, markdown } of issue.documents) add(issue.key, markdown, name);
  }
  for (const [source, { pointers }] of documents) {
    for (const { ref, document } of pointers) {
      if (!documents.has(document))
        throw new Error(`dispatch: ${source} points at ${ref}, which no captured document holds`);
    }
  }
  return documents;
}
