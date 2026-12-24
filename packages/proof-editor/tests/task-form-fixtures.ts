import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless.js";
import type { RawHtml, SoftBreaks } from "../src/markdown-policies";
import { serverBlockSchema } from "./block-schema-fixture";

export interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
}

export interface RefusedFixture {
  readonly name: string;
  readonly markdown: string;
  readonly err: string;
}

function table<T>(name: string): T {
  return JSON.parse(
    readFileSync(
      new URL(`../../envoy/internal/dispatch/pmdoc/testdata/${name}`, import.meta.url),
      "utf8"
    )
  );
}

export const fixtures = table<Fixture[]>("fixtures.json");

export const nearFixtures = table<(Fixture | RefusedFixture)[]>("task-form-near.json");

let blocks = 0;
const engine = await createHeadlessProof({
  blockId: () => `b-${String(++blocks).padStart(6, "0")}`,
  blockSchema: serverBlockSchema,
});

export const fixtureSchema = engine.schema;

export function parseFixture(
  markdown: string,
  softBreaks?: SoftBreaks,
  rawHtml?: RawHtml
): ProseMirrorNode {
  blocks = 0;
  return engine.parseMarkdown(markdown, softBreaks, rawHtml);
}
