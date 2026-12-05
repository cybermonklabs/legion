/**
 * The block schema of a staged case: the typed blocks Dispatch declared at the case's time, as its
 * `GET /api/v1/schema/blocks` answers them (packages/envoy/internal/dispatch/api/
 * route_api_v1_schema_blocks+get.go, pmdoc.SchemaJSON). The stage puts the case's schema in its
 * bundle as the answer of that route (rebuild.ts rebuild): the case's own read of the route where
 * it holds one, else the schema file at the case's commit (BLOCK_SCHEMA_FILE), which the server
 * embeds (pmdoc/schema.go blockSchemaJSON) and seeds the store's typed blocks from. So the replay
 * needs no git at run time: the stand-in answers a run's read of the route from the bundle as any
 * read (dispatch-replay.ts), and its answered writes take the case's schema from the bundle's reads
 * (`stagedBlockSchema`, replay-writes.ts) for both of its readers: the case's parser, which
 * installs it (dispatch-blocks.ts, pmdoc.Install), and the attributes the pointer check reads
 * (block-pointers.ts). A bundle that holds no read of the route, a test's or a fixture's, takes the
 * repository's own file (REPOSITORY_BLOCK_SCHEMA), which its parser embeds.
 */
import type { BlockAttributeScope } from "@legion/contracts";
import { z } from "zod";
import repositoryFile from "../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";

/** The route Dispatch serves its block schema at. */
export const BLOCK_SCHEMA_ROUTE = "/api/v1/schema/blocks";
/** The schema file in the repository, which a case's commit holds. */
export const BLOCK_SCHEMA_FILE = "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json";

/** A `block[]` attribute that names its targets: its name, the block types it may point at, and
 *  where it may point (`document`: only at a block of its own document). */
export type PointerAttribute = {
  readonly name: string;
  readonly targets: readonly string[];
  readonly scope?: BlockAttributeScope;
};

/** What the replay reads of a block schema: each type's `block[]` attributes that name targets,
 *  sorted by name as the manifest's `pointerAttributes` holds them, the attributes
 *  `pmdoc.CheckBlockPointers` checks, since one that names no targets points at any block; and
 *  `staged`, the schema as the bundle's read of BLOCK_SCHEMA_ROUTE holds it, which the case's
 *  parser installs, undefined for a bundle that holds none, whose parser keeps the schema its build
 *  embeds. */
export type CaseBlockSchema = {
  readonly pointerAttributes: ReadonlyMap<string, readonly PointerAttribute[]>;
  readonly staged?: unknown;
};

/** The members of a block schema the replay reads (packages/contracts/schemas/
 *  block-schema.schema.json), which every version of the file has held since its first. */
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

/** The pointer attributes of `value`, a block schema as JSON gives it (CaseBlockSchema); it throws
 *  for a value that is no block schema. */
export function caseBlockSchema(value: unknown): CaseBlockSchema {
  const { types } = SchemaFile.parse(value);
  return {
    pointerAttributes: new Map(
      types.map((type) => [
        type.name,
        Object.entries(type.attributes)
          .flatMap(([name, attribute]): PointerAttribute[] =>
            attribute.kind === "block[]" && (attribute.targets?.length ?? 0) > 0
              ? [{ name, targets: attribute.targets ?? [], scope: attribute.scope }]
              : []
          )
          .sort((a, b) => (a.name < b.name ? -1 : 1)),
      ])
    ),
  };
}

/** The repository's own schema file, the schema of a bundle that holds none. */
export const REPOSITORY_BLOCK_SCHEMA = caseBlockSchema(repositoryFile);

/** The schema a staged case's `reads` hold: their read of BLOCK_SCHEMA_ROUTE, staged, else the
 *  repository's (REPOSITORY_BLOCK_SCHEMA). It throws for a read of the route that holds no block
 *  schema, which the stage refuses before it stages the case. */
export function stagedBlockSchema(reads: readonly CapturedRead[]): CaseBlockSchema {
  const read = reads.find((each) => each.path === BLOCK_SCHEMA_ROUTE);
  if (read === undefined) return REPOSITORY_BLOCK_SCHEMA;
  if (read.status !== 200 || !("body" in read))
    throw new Error(
      `the case's read of ${BLOCK_SCHEMA_ROUTE} answered ${read.status}, not its text`
    );
  const staged = parsedJson(read.body);
  return { ...caseBlockSchema(staged), staged };
}
