#!/usr/bin/env bun
/**
 * Gathers every writer's Markdown of the labels' runs into one array for the two readers.
 *
 *   bun scripts/touching-marks-probe/collect.ts <out> <label>...
 *
 * Run it in packages/proof-editor.
 *
 * Reads <out>/trees.json, <out>/go-<label>.json and <out>/js-<label>-<from>.json, and writes
 * <out>/allmd.json, a JSON array of Markdown strings (null where a writer wrote none), and
 * <out>/allmd-index.json, {"<writer>-<label>": offset} for the writers go, headless and live: the
 * Markdown that writer wrote at that label for tree i is allmd[offset + i]. A writer can write a
 * lone surrogate half; JSON.stringify writes it as its \u escape, which both readers take.
 */
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type ProbeTree,
  readJson,
  readWritings,
  WRITERS,
  type Writer,
  writingKey,
} from "./probe-files";

const [out, ...labels] = process.argv.slice(2);
if (out === undefined || labels.length === 0) {
  console.error("usage: bun scripts/touching-marks-probe/collect.ts <out> <label>...");
  process.exit(2);
}
const trees = readJson<ProbeTree[]>(join(out, "trees.json"));
const allmd: (string | null)[] = [];
const index: { [key: string]: number } = {};
for (const label of labels) {
  const go = readJson<{ readonly md: string }[]>(join(out, `go-${label}.json`));
  const js = readWritings(out, label);
  if (go.length !== trees.length || js.length !== trees.length) {
    throw new Error(
      `${label}: ${go.length} Go and ${js.length} browser writings, ${trees.length} trees`
    );
  }
  js.forEach((writings, i) => {
    if (writings.name !== trees[i]?.name)
      throw new Error(`${label}: entry ${i} is ${writings.name}`);
  });
  const mds: { readonly [writer in Writer]: (string | null)[] } = {
    go: go.map((writing) => writing.md || null),
    headless: js.map((writings) => writings.headless ?? null),
    live: js.map((writings) => writings.live ?? null),
  };
  for (const writer of WRITERS) {
    index[writingKey(writer, label)] = allmd.length;
    for (const md of mds[writer]) allmd.push(md);
  }
}
writeFileSync(join(out, "allmd.json"), JSON.stringify(allmd));
writeFileSync(join(out, "allmd-index.json"), JSON.stringify(index));
console.log(allmd.length, JSON.stringify(index));
