/**
 * The corpus of widened typed blocks the server's reader is tested on (a requirement, a check, a
 * plan task and a reading holding a list, a list-only body, a nested list, or a heading, a quote
 * and a code block), the manifests that read them, and a Yjs document holding them, built with no
 * part of the code under test that reads or creates the widened shape.
 */

import { readdirSync, readFileSync } from "node:fs";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import type { BlockSchema } from "../src/block-schema.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/** The one place this package's suites read the corpus from: pmdoc's directory of the shapes a
 *  reader is shown and no writer stores, whose `content-versions-` files are the corpus. */
export const CONTENT_SHAPES_CORPUS = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/",
  import.meta.url
);

/** The typed blocks whose widened shape the manifest reads and no editor of it creates. */
export const WIDENED_TYPES = ["requirement", "check", "plan_task", "reading"] as const;

/** E, the schema version from which a build reads the widened shape. */
export const CONTENT_SHAPE_SINCE = 19;

/**
 * The shipped manifest with the content capability on the four types, at version E at least:
 * `{"block+": {"since": E, "creatable_since": creatableSince}}`, null for the reader release, a
 * version for a manifest whose entry is creatable. Where the shipped manifest is below E, each
 * element it stages to be created at E is staged at E + 1 instead, so that an editor of this
 * manifest creates what one of the shipped manifest creates. It is the shipped manifest itself
 * once that ships the same entries.
 */
export function withContentCapability(
  creatableSince: number | null,
  schema: BlockSchema = serverBlockSchema
): BlockSchema {
  const stage = schema.version < CONTENT_SHAPE_SINCE;
  const staged = <T extends { readonly creatable_since?: number }>(element: T): T =>
    stage && element.creatable_since === CONTENT_SHAPE_SINCE
      ? { ...element, creatable_since: CONTENT_SHAPE_SINCE + 1 }
      : element;
  return {
    ...schema,
    version: Math.max(schema.version, CONTENT_SHAPE_SINCE),
    ...(schema.nodes === undefined ? {} : { nodes: schema.nodes.map(staged) }),
    ...(schema.marks === undefined ? {} : { marks: schema.marks.map(staged) }),
    types: schema.types.map((type) => {
      const attributes = Object.fromEntries(
        Object.entries(type.attributes).map(([name, attribute]) => [
          name,
          staged({
            ...attribute,
            ...(attribute.choice_versions === undefined
              ? {}
              : {
                  choice_versions: Object.fromEntries(
                    Object.entries(attribute.choice_versions).map(([choice, versions]) => [
                      choice,
                      staged(versions),
                    ])
                  ),
                }),
          }),
        ])
      );
      const widened = (WIDENED_TYPES as readonly string[]).includes(type.name);
      return staged({
        ...type,
        attributes,
        ...(widened
          ? {
              content_versions: {
                ...type.content_versions,
                "block+": { since: CONTENT_SHAPE_SINCE, creatable_since: creatableSince },
              },
            }
          : {}),
      });
    }),
  };
}

/** The manifest the reader release ships: the capability read and never created. */
export const readerBlockSchema = withContentCapability(null);

/** A manifest whose capability an editor of it creates. */
export const creatorBlockSchema = withContentCapability(CONTENT_SHAPE_SINCE);

/** The shipped manifest with the four types' own rule widened to `block+`: what a writer of the
 *  widened shape parses its Markdown with, to seed a document independently of the reader's
 *  descriptor. */
const seedBlockSchema: BlockSchema = {
  ...serverBlockSchema,
  types: serverBlockSchema.types.map((type) =>
    (WIDENED_TYPES as readonly string[]).includes(type.name) ? { ...type, content: "block+" } : type
  ),
};

export interface CorpusFile {
  readonly name: string;
  readonly type: (typeof WIDENED_TYPES)[number];
  readonly shape: string;
  readonly markdown: string;
  /** The ids of the file's widened blocks, in document order. */
  readonly widened: readonly string[];
}

/** Every file of the corpus, in name order. */
export function corpusFiles(): CorpusFile[] {
  return readdirSync(CONTENT_SHAPES_CORPUS)
    .filter((name) => name.startsWith("content-versions-"))
    .sort()
    .map((name) => {
      const match = /^content-versions-(requirement|check|plan_task|reading)-(.+)\.md$/.exec(name);
      if (match === null) throw new Error(`the corpus file ${name} names no type and shape`);
      const type = match[1] as CorpusFile["type"];
      const markdown = readFileSync(new URL(name, CONTENT_SHAPES_CORPUS), "utf8");
      const opener = new RegExp(`^:+${type}\\{#([^\\s}]+)`, "gm");
      const widened = [...markdown.matchAll(opener)].map((found) => found[1] ?? "");
      return { name, type, shape: match[2] ?? "", markdown, widened };
    });
}

/** The corpus file of `type` and `shape`. */
export function corpusFile(type: CorpusFile["type"], shape: string): CorpusFile {
  const file = corpusFiles().find((each) => each.type === type && each.shape === shape);
  if (file === undefined) throw new Error(`the corpus holds no ${type} ${shape}`);
  return file;
}

/** A Yjs document holding `markdown`, as a writer of the widened shape stores it: parsed with the
 *  four types' rule widened, so neither the reader's descriptor nor its parse builds it. */
export async function widenedYDoc(markdown: string): Promise<Y.Doc> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: seedBlockSchema });
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
  return ydoc;
}
