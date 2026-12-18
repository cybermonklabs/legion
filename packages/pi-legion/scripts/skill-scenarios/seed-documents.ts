import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts/block-schema.generated";
import {
  blockPointerValueProblem,
  parseBlockPointerValue,
  parseCanonicalBlockReference,
  typedBlockOpeners,
} from "@legion/contracts/dispatch-block-ref";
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

/** The block pointers of `markdown`, the document `source` names: each reference that a `block[]`
 * attribute of one of its typed blocks holds, the blocks read as Dispatch's server reads them
 * (typedBlockOpeners) and each value as pmdoc.ParseBlockPointerValue reads it
 * (parseBlockPointerValue). Attribute names and kinds come from the same manifest as
 * pmdoc.BlockPointers, not from the text of a block. A value Dispatch refuses is an error, since
 * Dispatch refuses the document that holds it. */
function* blockPointers(markdown: string, source: string): Iterable<Pointer> {
  for (const { type, opener } of typedBlockOpeners(markdown)) {
    const declared = pointerAttributes.get(type);
    if (declared === undefined || declared.size === 0) continue;
    const attributes = opener.slice(opener.indexOf("{") + 1, opener.lastIndexOf("}"));
    for (const [, name = "", value = ""] of attributes.matchAll(
      /(?:^|[ \t]+)([\w-]+)="([^"]*)"/g
    )) {
      const attribute = declared.get(name);
      if (attribute === undefined) continue;
      const refs = parseBlockPointerValue(value);
      if (refs === undefined)
        throw new Error(
          `dispatch: ${source} holds a ${type} block whose ${name} value Dispatch refuses: ${blockPointerValueProblem(value)}`
        );
      for (const ref of refs) {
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
    const address = `${issue}/${name === undefined ? "spec" : artifactSlug(name)}`;
    documents.set(address, {
      issue,
      name,
      markdown,
      pointers: [...blockPointers(markdown, address)],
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
