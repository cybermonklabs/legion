/**
 * The writings of LINUX-3830's input file for LINUX-3425's two-build writer witness (scratch, never
 * committed). For each {name, seed} line of WITNESS_SEEDS, this checkout's two browser writers'
 * Markdown of the seed: `headless`, the headless engine's `serializeMarkdown` of the seed rebuilt
 * against the engine's schema (as the engine host rebuilds a tree it is sent), and `live`, the live
 * editor's `getMarkdown` once it has opened a Yjs document holding the seed, as a page opens a room.
 * The seed's only block ids are its typed blocks', which both writers need, and the live editor
 * must load each as the seed holds it. It writes one JSON line {name, live, headless} per seed, in
 * the seeds' order, to WITNESS_WRITINGS, and writes nothing where any seed fails.
 */

import { test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

/**
 * The seed as a room delivers it: the room's encoding carries an element's non-null attributes
 * alone, so a null attribute reaches the editor as its schema default (a code block's null
 * language as ""). Both writers write this tree, which is the tree a page and a client hold.
 */
function asTheRoomHoldsIt(node: DocumentJSON): DocumentJSON {
  const { attrs, content, ...rest } = node as DocumentJSON & {
    attrs?: Record<string, unknown>;
    content?: DocumentJSON[];
  };
  const kept = attrs && Object.fromEntries(Object.entries(attrs).filter(([, value]) => value !== null));
  return {
    ...rest,
    ...(kept && Object.keys(kept).length > 0 ? { attrs: kept } : {}),
    ...(content ? { content: content.map(asTheRoomHoldsIt) } : {}),
  } as DocumentJSON;
}

function readSeeds(path: string): { name: string; seed: DocumentJSON }[] {
  const lines = readFileSync(path, "utf8").split("\n").filter((line) => line !== "");
  if (lines.length === 0) throw new Error(`${path} holds no seed`);
  return lines.map((line, index) => {
    const row = JSON.parse(line);
    if (typeof row.name !== "string" || row.seed?.type !== "doc") {
      throw new Error(`${path} line ${index + 1} is not {name, seed} with a doc seed: ${line}`);
    }
    return row;
  });
}

test(
  "witness writings",
  async () => {
    const seedsPath = process.env.WITNESS_SEEDS;
    const writingsPath = process.env.WITNESS_WRITINGS;
    if (!seedsPath || !writingsPath) {
      throw new Error("WITNESS_SEEDS must name the seeds file and WITNESS_WRITINGS the file to write");
    }
    const seeds = readSeeds(seedsPath);
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly: false });
    const rows: { name: string; live: string; headless: string }[] = [];
    const failures: string[] = [];
    for (const { name, seed } of seeds) {
      let tree: ProseMirrorNode;
      let headless: string;
      try {
        tree = documentFromJSON(engine.schema, asTheRoomHoldsIt(seed));
        headless = engine.serializeMarkdown(tree);
      } catch (error) {
        failures.push(`${name}: the headless engine cannot write the seed: ${error}`);
        continue;
      }
      const ydoc = new Y.Doc();
      prosemirrorToYXmlFragment(tree, ydoc.getXmlFragment("prosemirror"));
      let live: string | undefined;
      try {
        await withMarksEditor(
          ydoc,
          ({ handle, view }) => {
            // y-prosemirror drops an element the editor's schema refuses, so a load that lost or
            // changed part of the seed would still write: hold the loaded tree to the seed first.
            const loaded = view.state.doc.toJSON();
            const wanted = withNullAlignmentsAsNone(tree).toJSON();
            if (!Bun.deepEquals(loaded, wanted)) {
              throw new Error(
                `the live editor loads ${JSON.stringify(loaded)}, not the seed ${JSON.stringify(wanted)}`
              );
            }
            live = handle.getMarkdown();
          },
          { blockSchema: serverBlockSchema }
        );
      } catch (error) {
        failures.push(`${name}: ${error}`);
        continue;
      } finally {
        ydoc.destroy();
      }
      if (live === undefined) {
        failures.push(`${name}: the live editor wrote nothing`);
        continue;
      }
      rows.push({ name, live, headless });
    }
    if (failures.length > 0) {
      throw new Error(
        `${failures.length} of ${seeds.length} seeds give no writing, so ${writingsPath} is not written:\n${failures.join("\n")}`
      );
    }
    writeFileSync(writingsPath, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`);
  },
  30 * 60_000
);
