/**
 * A body parse (`rawHtml: "text"`, the policy of a comment, message and reply body) reads each
 * `task-form-*` corpus file as its fixture's tree less its HTML comments, which that policy draws
 * as nothing (src/raw-html.ts): each task keeps its state, a first paragraph that held only the
 * comment is empty, and the blocks after it stay as they are. The fixture's tree is the one
 * `gen/gen.ts` recorded with the same engine and the same block ids (`testdata/fixtures.json`).
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/** One corpus file and the tree the generator recorded for it. */
interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
}

const fixtures: Fixture[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);
const forms = fixtures.filter(({ name }) => name.startsWith("task-form-"));

/** The block ids the generator gives each file's blocks, counted afresh for each parse. */
let blocks = 0;
const engine = await createHeadlessProof({
  blockId: () => `b-${String(++blocks).padStart(6, "0")}`,
  blockSchema: serverBlockSchema,
});

/** Whether `node` is an HTML comment, which a body draws as nothing. */
function isComment(node: DocumentJSON): boolean {
  return node.type === "html" && /^<!--[\s\S]*-->$/.test(String(node.attrs?.value ?? ""));
}

/** `node` less each HTML comment it holds, and with no `content` where that leaves none. */
function withoutComments(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  const { content, ...rest } = node;
  const kept = content.filter((child) => !isComment(child)).map(withoutComments);
  return kept.length === 0 ? rest : { ...rest, content: kept };
}

/** Each task item of `node` whose first paragraph holds the comment alone, with its state. */
function formItems(node: DocumentJSON): DocumentJSON[] {
  const [first] = node.content ?? [];
  const opensWithComment =
    node.type === "list_item" &&
    typeof node.attrs?.checked === "boolean" &&
    first?.type === "paragraph" &&
    first.content?.length === 1 &&
    first.content[0]?.attrs?.value === "<!-- -->";
  const inner = (node.content ?? []).flatMap(formItems);
  return opensWithComment ? [node, ...inner] : inner;
}

/** The node of `tree` whose block id is `id`. */
function byBlockId(tree: DocumentJSON, id: unknown): DocumentJSON | undefined {
  if (tree.attrs?.blockId === id) return tree;
  for (const child of tree.content ?? []) {
    const found = byBlockId(child, id);
    if (found !== undefined) return found;
  }
  return undefined;
}

for (const { name, markdown, pm_json } of forms) {
  test(`${name}: a body reads its tasks with their state, an empty first paragraph and the blocks`, () => {
    blocks = 0;
    const body = engine.parseMarkdown(markdown, "space", "text").toJSON() as DocumentJSON;
    expect(body).toEqual(withoutComments(pm_json));
    for (const item of formItems(pm_json)) {
      const read = byBlockId(body, item.attrs?.blockId);
      expect(read?.attrs?.checked, `${name}: the task's state`).toBe(item.attrs?.checked);
      expect(read?.content?.[0]?.type, `${name}: the first block`).toBe("paragraph");
      expect(read?.content?.[0]?.content, `${name}: the first paragraph`).toBeUndefined();
      expect(read?.content?.length, `${name}: the blocks after it`).toBe(item.content?.length);
    }
  });
}
