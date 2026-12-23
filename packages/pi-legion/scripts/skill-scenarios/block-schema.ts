import type { BlockAttributeScope } from "@legion/contracts";
import { z } from "zod";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";

export const BLOCK_SCHEMA_ROUTE = "/api/v1/schema/blocks";
export const BLOCK_SCHEMA_FILE = "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json";

export type PointerAttribute = {
  readonly name: string;
  readonly targets: readonly string[];
  readonly scope?: BlockAttributeScope;
};

export type BlockSchemaFile = z.infer<typeof SchemaFile>;

export type CaseBlockSchema = {
  readonly pointerAttributes: ReadonlyMap<string, readonly PointerAttribute[]>;
  readonly staged: BlockSchemaFile;
};

const SchemaFile = z.looseObject({
  types: z
    .array(
      z.looseObject({
        name: z.string().min(1),
        attributes: z.record(
          z.string(),
          z.looseObject({
            kind: z.string(),
            targets: z.array(z.string()).optional(),
            scope: z.literal("document").optional(),
          })
        ),
      })
    )
    .min(1),
});

export function caseBlockSchema(value: unknown): CaseBlockSchema {
  const staged = SchemaFile.parse(value);
  return {
    pointerAttributes: new Map(
      staged.types.map((type) => [
        type.name,
        Object.entries(type.attributes)
          .flatMap(([name, { kind, targets, scope }]): PointerAttribute[] =>
            kind === "block[]" && targets !== undefined && targets.length > 0
              ? [{ name, targets, scope }]
              : []
          )
          .sort((a, b) => (a.name < b.name ? -1 : 1)),
      ])
    ),
    staged,
  };
}

export function blockSchemaRead(body: string): CapturedRead {
  return { path: BLOCK_SCHEMA_ROUTE, status: 200, contentType: "application/json", body };
}

export function stagedBlockSchema(reads: readonly CapturedRead[]): CaseBlockSchema {
  const read = reads.find((each) => each.path === BLOCK_SCHEMA_ROUTE);
  if (read === undefined)
    throw new Error(`the case's reads hold no read of ${BLOCK_SCHEMA_ROUTE}, its block schema`);
  if (read.status !== 200 || !("body" in read))
    throw new Error(
      `the case's read of ${BLOCK_SCHEMA_ROUTE} answered ${read.status}, not its text`
    );
  return caseBlockSchema(parsedJson(read.body));
}
