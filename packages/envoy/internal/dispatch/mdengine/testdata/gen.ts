/**
 * Writes testdata/answers.json: what the engine's bundle (../engine.js) answers under Bun for each
 * request below, which the Go tests hold the bundle to under V8, byte for byte.
 *
 * Run from packages/envoy/internal/dispatch/mdengine: `bun testdata/gen.ts` writes the file, and
 * `bun testdata/gen.ts --check` exits 1 when the file differs from what the bundle answers now.
 * Run it again after `bun run build:engine` in packages/proof-editor changes the bundle.
 *
 * The block schema is pmdoc's (schema/blocks.json). The requests read five of pmdoc's corpus
 * files strictly, minting no id, one of them asking for its syntax tree and one read-only too;
 * write each document read back; and read a typed block the schema does not know, which the
 * strict reader refuses. No request mints an id, so the answers are the same on every run.
 * The cost rows read repeated resource-title openers and emphasis delimiters at doubling sizes,
 * and the title shape at 1 MiB. Their complete answers are recorded by length and SHA-256 rather
 * than copying over a mebibyte of repeated text into this file.
 */

import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
// The bundle sets `globalThis.dispatchEngine` as it loads.
import "../engine.js";

const here = import.meta.dir;
const out = join(here, "answers.json");
const check = process.argv.includes("--check");

const pmdoc = join(here, "..", "..", "pmdoc");
const schema = JSON.parse(readFileSync(join(pmdoc, "schema", "blocks.json"), "utf8"));

type Engine = {
  install(schemaJSON: string): void;
  ready(): boolean;
  call(requestJSON: string): string;
};

const engine = (globalThis as unknown as { dispatchEngine: Engine }).dispatchEngine;
engine.install(JSON.stringify(schema));
for (let turn = 0; !engine.ready(); turn += 1) {
  if (turn === 1000) throw new Error("the engine was not built");
  await Bun.sleep(0);
}

const strict = { softBreaks: "space", rawHtml: "refuse", typedBlocks: "strict", mintIds: false };
const files = [
  "astral-symbol-run-edges.md",
  "blockquote.md",
  "callout-nested.md",
  "footnote-block-indents.md",
  "table.md",
];

const calls: { request: unknown; answer: string }[] = [];
const ask = (request: unknown): string => {
  const answer = engine.call(JSON.stringify(request));
  calls.push({ request, answer });
  return answer;
};
for (const file of files) {
  const markdown = readFileSync(join(pmdoc, "testdata", "corpus", file), "utf8");
  const read = JSON.parse(
    ask({ op: "read", markdown, policy: strict, syntax: file === "callout-nested.md" })
  );
  if (read.doc === undefined) throw new Error(`${file} read as ${JSON.stringify(read)}`);
  ask({ op: "write", doc: read.doc });
  if (file === "table.md") {
    ask({ op: "read", markdown, policy: { ...strict, typedBlocks: "readOnly", softBreaks: "line" } });
  }
}
ask({ op: "read", markdown: ":::nothing{}\nWords.\n:::\n", policy: strict });

const costReads = [
  {
    name: "resource titles",
    unit: "[a](x (",
    tail: " [@Alice](dispatch://agent/x) now.",
    sizes: [...[1000, 2000, 4000, 8000].map((n) => n * 7 + 34), 1 << 20],
  },
  {
    name: "emphasis delimiters",
    unit: ")_",
    tail: "",
    sizes: [8192, 16384, 32768, 65536].map((n) => n * 2),
  },
].map(({ sizes, ...shape }) => ({
  ...shape,
  readings: sizes.map((bytes) => {
    const repeats = Math.floor((bytes - shape.tail.length) / shape.unit.length);
    const markdown = shape.unit.repeat(repeats).padEnd(bytes - shape.tail.length, " ") + shape.tail;
    const answer = engine.call(JSON.stringify({ op: "read", markdown, policy: strict }));
    if (JSON.parse(answer).doc === undefined) throw new Error(`${shape.name}/${repeats}: ${answer}`);
    return {
      repeats,
      bytes: Buffer.byteLength(markdown),
      answerBytes: Buffer.byteLength(answer),
      answerSHA256: createHash("sha256").update(answer).digest("hex"),
    };
  }),
}));

const next = `${JSON.stringify({ schema, calls, costReads }, null, 1)}\n`;
if (check) {
  if (readFileSync(out, "utf8") !== next) {
    console.error("testdata/answers.json is stale: run `bun testdata/gen.ts`");
    process.exit(1);
  }
  console.log(`testdata/answers.json is up to date (${calls.length} calls, ${costReads.length} cost shapes)`);
} else {
  writeFileSync(out, next);
  console.log(`wrote testdata/answers.json (${calls.length} calls, ${costReads.length} cost shapes)`);
}
