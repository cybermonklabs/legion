/**
 * The block schema of a staged case: the typed blocks Dispatch declared at the case's time, as its
 * `GET /api/v1/schema/blocks` answers them (packages/envoy/internal/dispatch/api/
 * route_api_v1_schema_blocks+get.go, pmdoc.SchemaJSON). The stage puts the case's schema in its
 * bundle as the answer of that route (rebuild.ts rebuild, `blockSchemaRead`): the case's own read
 * of the route where it holds one, else the schema file (BLOCK_SCHEMA_FILE) at the commit
 * production Dispatch served at the case's time where its world names one (`world.served`), the
 * commit its run builds its parser at, else at the case's commit, the file the server embeds
 * (pmdoc/schema.go blockSchemaJSON) and seeds the store's typed blocks from. So the replay needs
 * no git at run time: the stand-in answers a run's read of the route from the bundle as any read
 * (dispatch-replay.ts), and its answered writes take the case's schema
 * from the bundle's reads (`stagedBlockSchema`, replay-writes.ts) for both of its readers: the
 * case's parser, which installs it (dispatch-blocks.ts, pmdoc.Install), and the attributes the
 * pointer check reads (block-pointers.ts). A bundle that holds no read of the route, one staged
 * before the stage put the schema in it, is run with the schema its parser's build embeds
 * (dispatch-blocks.ts `embeddedSchema`) as that read (rebuild.ts runStagedCase), so every run's
 * reads hold one, and a reads list that holds none is refused (`stagedBlockSchema`).
 */
import type { BlockAttributeScope } from "@legion/contracts";
import { z } from "zod";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";

/** The route Dispatch serves its block schema at. */
export const BLOCK_SCHEMA_ROUTE = "/api/v1/schema/blocks";
/** The schema file in the repository, at the commit a case's schema is staged from. */
export const BLOCK_SCHEMA_FILE = "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json";

/** A `block[]` attribute that names its targets: its name, the block types it may point at, and
 *  where it may point (`document`: only at a block of its own document). */
export type PointerAttribute = {
  readonly name: string;
  readonly targets: readonly string[];
  readonly scope?: BlockAttributeScope;
};

/** A block schema as JSON gives it, the members the replay reads checked (SchemaFile) and every
 *  other member kept: what the case's parser installs (dispatch-blocks.ts DispatchParser). */
export type BlockSchemaFile = z.infer<typeof SchemaFile>;

/** What the replay reads of a block schema: each type's `block[]` attributes that name targets,
 *  sorted by name as the manifest's `pointerAttributes` holds them, the attributes
 *  `pmdoc.CheckBlockPointers` checks, since one that names no targets points at any block; and
 *  `staged`, the schema as the bundle's read of BLOCK_SCHEMA_ROUTE holds it, which the case's
 *  parser installs. */
export type CaseBlockSchema = {
  readonly pointerAttributes: ReadonlyMap<string, readonly PointerAttribute[]>;
  readonly staged: BlockSchemaFile;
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

/** The pointer attributes of `value`, a block schema as JSON gives it, and `value` itself
 *  (CaseBlockSchema); it throws for a value that is no block schema. */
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

/** The read of BLOCK_SCHEMA_ROUTE that answers `body`, a block schema as JSON text. */
export function blockSchemaRead(body: string): CapturedRead {
  return { path: BLOCK_SCHEMA_ROUTE, status: 200, contentType: "application/json", body };
}

/** The schema a staged case's `reads` hold, their read of BLOCK_SCHEMA_ROUTE. It throws for reads
 *  that hold none, which no run's reads are (rebuild.ts runStagedCase), and for a read of the
 *  route that holds no block schema, which the stage refuses before it stages the case. */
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
