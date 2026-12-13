/**
 * LINUX-3830's write probe at the engine switch: for each placement of a list after indented code,
 * the headless engine's reading, what its writer writes and whether that reads back as the same
 * tree, and the same for the live editor's `setMarkdown` and `getMarkdown`. It prints one JSON line
 * per text to `PROBE_OUT` and asserts nothing: the Job compares two runs, one per micromark patch.
 */

import { test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface NodeJson {
  type: string;
  attrs?: Record<string, unknown>;
  content?: NodeJson[];
  text?: string;
}

const TEXTS: [string, string][] = JSON.parse(
  readFileSync(new URL("./zz-write-probe-texts.json", import.meta.url), "utf8")
);

const CORPUS = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/corpus/generated-indented-code-g22-g1471-round6.md",
  import.meta.url
);

function strip(node: NodeJson): NodeJson {
  const attrs = { ...(node.attrs ?? {}) };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(strip) };
}

function json(node: ProseMirrorNode): NodeJson {
  return strip(node.toJSON() as NodeJson);
}

function shape(node: NodeJson): string {
  if (node.type === "text") return JSON.stringify(node.text);
  return node.content?.length ? `${node.type}(${node.content.map(shape).join(",")})` : node.type;
}

test("write probe", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const rows: [string, string][] = [...TEXTS, ["g22-corpus", readFileSync(CORPUS, "utf8")]];
  const out: Record<string, unknown>[] = [];
  await withMarksEditor(
    "x",
    ({ handle, view }) => {
      for (const [name, markdown] of rows) {
        const row: Record<string, unknown> = { name };
        try {
          const tree = engine.parseMarkdown(markdown);
          const read = json(tree);
          row.shape = shape(read);
          const headless = engine.serializeMarkdown(tree);
          row.headless = headless;
          row.headlessReadsBack = Bun.deepEquals(json(engine.parseMarkdown(headless)), read);
          handle.setMarkdown(markdown);
          const loaded = json(view.state.doc);
          row.liveLoadsAsHeadless = Bun.deepEquals(loaded, json(withNullAlignmentsAsNone(tree)));
          const live = handle.getMarkdown();
          row.live = live;
          row.liveWritesAsHeadless = live === headless;
          handle.setMarkdown(live);
          row.liveReadsBack = Bun.deepEquals(json(view.state.doc), loaded);
        } catch (error) {
          row.error = String(error);
        }
        out.push(row);
      }
    },
    { blockSchema: serverBlockSchema }
  );
  writeFileSync(
    process.env.PROBE_OUT ?? "/dev/stdout",
    `${out.map((row) => JSON.stringify(row)).join("\n")}\n`
  );
});
