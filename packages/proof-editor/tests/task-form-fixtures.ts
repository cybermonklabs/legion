/**
 * The trees pmdoc's generator records for its Markdown files (`testdata/fixtures.json` for the
 * corpus, `testdata/task-form-near.json` for the task form's near set), and the headless engine
 * that reads a file as `gen/gen.ts` does: the server's block schema and the generator's block
 * ids, counted afresh for each parse (`gen/engine.ts`).
 */

import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless.js";
import type { RawHtml, SoftBreaks } from "../src/markdown-policies";
import { serverBlockSchema } from "./block-schema-fixture";

/** One file and the tree the generator recorded for it. */
export interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
}

/** A file of the near set the engine refuses, with its refusal in place of a tree. */
export interface RefusedFixture {
  readonly name: string;
  readonly markdown: string;
  readonly err: string;
}

/** The generator's table `name`, beside the corpus. */
function table<T>(name: string): T {
  return JSON.parse(
    readFileSync(
      new URL(`../../envoy/internal/dispatch/pmdoc/testdata/${name}`, import.meta.url),
      "utf8"
    )
  );
}

/** The corpus's files and their trees. */
export const fixtures = table<Fixture[]>("fixtures.json");

/** The near set's files, each with its tree or the engine's refusal of it. */
export const nearFixtures = table<(Fixture | RefusedFixture)[]>("task-form-near.json");

/** The block ids the generator gives each file's blocks. */
let blocks = 0;
const engine = await createHeadlessProof({
  blockId: () => `b-${String(++blocks).padStart(6, "0")}`,
  blockSchema: serverBlockSchema,
});

/** The schema of every tree `parseFixture` reads. */
export const fixtureSchema = engine.schema;

/** `markdown` as the engine reads it, with the block ids the generator gives a file's blocks. */
export function parseFixture(
  markdown: string,
  softBreaks?: SoftBreaks,
  rawHtml?: RawHtml
): ProseMirrorNode {
  blocks = 0;
  return engine.parseMarkdown(markdown, softBreaks, rawHtml);
}
