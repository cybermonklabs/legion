// The browser writers' half of the touching-marks probe (docs/touching-marks-probe.md).
// `scripts/touching-marks-probe/run.sh writers` copies it into a scratch copy as
// packages/proof-editor/tests/touching-marks-probe/runner/writers.test.ts, three directories
// below the package as here, so its imports resolve in both places, and runs from
// <copy>/packages/proof-editor:
//   PROBE_TREES=<trees.json> PROBE_OUT=<out.json> [PROBE_FROM=0] [PROBE_TO=8000] [PROBE_LIVE=0] \
//     bun test tests/touching-marks-probe/runner/writers.test.ts
// Its name does not end in .test.ts here, so no test run of this package picks it up.
// Writes, for each tree of $PROBE_TREES[FROM, TO): its name, the tree the headless engine builds
// (built), the headless writer's Markdown (headless), and the live editor's getMarkdown() (live)
// with the tree the live editor holds (liveHeld); err/liveErr where one throws.
// The live editor is created again every 1000 trees: one editor slows as its history grows.
import { test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../../../src/document-json";
import { createHeadlessProof } from "../../../src/lib-headless.js";
import { serverBlockSchema } from "../../../tests/block-schema-fixture";
import { withMarksEditor } from "../../../tests/marks-editor";

/** A tree of gen-trees.ts's output, as far as this runner reads it. */
interface ProbeTree {
  readonly name: string;
  readonly doc: DocumentJSON;
}

/** What this runner writes for one tree. */
interface Writings {
  name: string;
  built?: unknown;
  headless?: string;
  err?: string;
  live?: string;
  liveHeld?: unknown;
  liveErr?: string;
}

const TREES = process.env.PROBE_TREES;
const OUT = process.env.PROBE_OUT;
const FROM = Number(process.env.PROBE_FROM ?? 0);
const TO = Number(process.env.PROBE_TO ?? 1e9);
const LIVE = process.env.PROBE_LIVE !== "0";

test("writers", async () => {
  if (TREES === undefined || OUT === undefined) throw new Error("set PROBE_TREES and PROBE_OUT");
  const all: ProbeTree[] = JSON.parse(readFileSync(TREES, "utf8"));
  const trees = all.slice(FROM, TO);
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const out = trees.map((tree): Writings => {
    try {
      const doc = documentFromJSON(engine.schema, tree.doc);
      return { name: tree.name, built: doc.toJSON(), headless: engine.serializeMarkdown(doc) };
    } catch (error) {
      return { name: tree.name, err: String(error) };
    }
  });
  if (LIVE) {
    for (let base = 0; base < out.length; base += 1000) {
      await withMarksEditor(
        "seed\n",
        async ({ handle }) => {
          for (let i = base; i < Math.min(base + 1000, out.length); i++) {
            const written = out[i];
            const tree = trees[i];
            if (written === undefined || tree === undefined || written.err !== undefined) continue;
            try {
              handle.setDocumentJSON(tree.doc);
              written.live = handle.getMarkdown();
              written.liveHeld = handle.view.state.doc.toJSON();
            } catch (error) {
              written.liveErr = String(error);
            }
          }
        },
        { blockSchema: serverBlockSchema }
      );
    }
  }
  writeFileSync(OUT, JSON.stringify(out));
}, 600000);
