import { readFileSync } from "node:fs";
import {
  type BlockSchema,
  blockPointerValueProblem,
  parseBlockPointerValue,
  parseCanonicalBlockReference,
  typedBlockOpeners,
} from "@legion/contracts";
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

function artifactSlug(name: string): string {
  return (
    name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-|-$/g, "") || "artifact"
  );
}

type Pointer = { ref: string; document: string; checkedAtWrite: boolean };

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
      const reading = {
        type,
        attribute: name,
        attrs: undefined,
        issueTreeCreatableSince: undefined,
      };
      const refs = parseBlockPointerValue(value, reading);
      if (refs === undefined)
        throw new Error(
          `dispatch: ${source} holds a ${type} block whose ${name} value Dispatch refuses: ${blockPointerValueProblem(value, reading)}`
        );
      for (const ref of refs) {
        const target = parseCanonicalBlockReference(ref);
        if (target !== undefined) {
          yield {
            ref,
            document: `${target.issue ?? target.project}/${target.document}`,
            checkedAtWrite: (attribute.targets?.length ?? 0) > 0,
          };
        }
      }
    }
  }
}

export type SeedDocument = {
  issue: string;
  name?: string;
  markdown: string;
  pointers: Pointer[];
};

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
