// collect-inputs.ts - the inputs of the side-by-side run, as JSONL sets with stable ids.
//
//   bun collect-inputs.ts --root <repository> --out <dir> [--sets corpus,splices,...]
//       [--test-sources <file>] [--exhaustive-length <n>]
//
// Writes <out>/<set>.jsonl for each set, each line {id, source, md} (a Markdown text) or
// {id, source, tree, expect?} (a ProseMirror document the editor holds, with the reading its
// fixture declares), and <out>/sources.tsv, the count of inputs of each source. The sets:
//
//   corpus       pmdoc/testdata/corpus, corpus-display and corpus-errors, one text a file
//   splices      pmdoc/testdata/splices.json: each case's Markdown, replacement and engine tree
//   inventories  the trees of the inline-writer fixtures, of the touching-marks probe's
//                generator and of the review's probe trees (probe-trees.ts), each
//                inline-unicode-boundaries fixture's seed Markdown, and plan v88's web-address
//                trees, main's spellings of them and the undecided candidate spellings
//                (url-end-inputs.ts)
//   tests        every string of the test files test-sources.txt names (literals.ts)
//   attention    the 62,239 cases of math release 1's attention matrix (--attention-corpus, the
//                corpus.jsonl of dispatch://LINUX-2768/artifact/attention-matrix-corpus-ec218fbc-tgz@v1,
//                checked by its SHA-256), each by its formula-free projection, every case kept;
//                <out>/attention-not-run.tsv lists each case whose native tree holds a formula
//                node, which only a revision with release 1's schema reads. Never a default set.
//
// Every generator is deterministic, so two runs at one commit write the same files.
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";
import type { JSONNode } from "./engine.ts";
import { jsonlWriter } from "./jsonl.ts";
import { goStringLiterals, jsonInputs, tsStringLiterals } from "./literals.ts";
import { firstSetTrees, linkTrees, twoMarkTrees } from "./probe-trees.ts";
import { URL_END_CANDIDATES, URL_END_TREES, URL_END_WRITTEN } from "./url-end-inputs.ts";

const SETS = ["corpus", "splices", "inventories", "generated", "tests"] as const;
const ALL_SETS = [...SETS, "attention"] as const;
/** The SHA-256 of the attention matrix's corpus.jsonl, as its archive's README.txt gives it. */
const ATTENTION_SHA256 = "ec218fbced765802e6abdd0771b480dd4a8dc2d6c510922d7e20cf976ac8958b";

const { values } = parseArgs({
  options: {
    root: { type: "string" },
    out: { type: "string" },
    sets: { type: "string", default: SETS.join(",") },
    "test-sources": { type: "string", default: join(import.meta.dir, "test-sources.txt") },
    "exhaustive-length": { type: "string", default: "6" },
    "attention-corpus": { type: "string" },
  },
});
if (!values.root || !values.out) {
  console.error("usage: bun collect-inputs.ts --root <repository> --out <dir> [--sets ...]");
  process.exit(2);
}
const root = values.root;
const out = values.out;
const pmdoc = join(root, "packages/envoy/internal/dispatch/pmdoc");
const fixtures = join(root, "packages/proof-editor/tests/fixtures");
const counts = new Map<string, number>();

type Input =
  | { id: string; source: string; md: string }
  | { id: string; source: string; tree: JSONNode; expect?: unknown };

function writer(set: string) {
  const output = jsonlWriter(join(out, `${set}.jsonl`));
  const seen = new Map<string, Set<string>>();
  // The attention matrix's cases are each kept, as the matrix counts them.
  const dedupe = set !== "attention";
  return {
    /** Writes one input, unless its source already holds the same text or tree. */
    put(input: Input) {
      if (dedupe) {
        const key = "md" in input ? `m${input.md}` : `t${JSON.stringify(input.tree)}`;
        const held = seen.get(input.source) ?? new Set<string>();
        seen.set(input.source, held);
        if (held.has(key)) return;
        held.add(key);
      }
      output.write(input);
      counts.set(input.source, (counts.get(input.source) ?? 0) + 1);
    },
    close: output.close,
  };
}

function readJSON(path: string): unknown {
  return JSON.parse(readFileSync(path, "utf8"));
}

function collectCorpus(put: (input: Input) => void) {
  for (const directory of ["corpus", "corpus-display", "corpus-errors"]) {
    const names = [...new Bun.Glob("*.md").scanSync({ cwd: join(pmdoc, "testdata", directory) })];
    for (const name of names.sort()) {
      const md = readFileSync(join(pmdoc, "testdata", directory, name), "utf8");
      put({ id: `${directory}:${basename(name, ".md")}`, source: directory, md });
    }
  }
}

function collectSplices(put: (input: Input) => void) {
  const { cases } = readJSON(join(pmdoc, "testdata/splices.json")) as {
    cases: { name: string; markdown: string; replacement: string; pm_json?: JSONNode }[];
  };
  for (const splice of cases) {
    put({ id: `splices:${splice.name}:markdown`, source: "splices", md: splice.markdown });
    put({ id: `splices:${splice.name}:replacement`, source: "splices", md: splice.replacement });
    if (splice.pm_json) {
      put({ id: `splices:${splice.name}:tree`, source: "splices", tree: splice.pm_json });
    }
  }
}

interface TreeRun {
  text: string;
  marks: { type: string; marker?: string; href?: string }[];
}

interface WriterTree {
  name: string;
  block?: "list_item" | "blockquote";
  runs: TreeRun[];
  reading?: unknown;
  readsBack?: unknown;
}

/** A fixture's runs as the document the editor holds: one paragraph, in a bullet list's one
 *  item or a quote where the fixture says so (tests/inline-unicode-boundaries.test.ts,
 *  paragraphDocument). */
function paragraphDocument(runs: TreeRun[], block?: WriterTree["block"]): JSONNode {
  const content = runs.map(({ text, marks }): JSONNode => {
    if (marks.length === 0) return { type: "text", text };
    return {
      type: "text",
      text,
      marks: marks.map(({ type, marker, href }) => {
        if (marker !== undefined) return { type, attrs: { marker } };
        return href === undefined ? { type } : { type, attrs: { href } };
      }),
    };
  });
  let node: JSONNode = { type: "paragraph", content };
  if (block === "list_item") {
    node = { type: "bullet_list", content: [{ type: "list_item", content: [node] }] };
  }
  if (block === "blockquote") node = { type: "blockquote", content: [node] };
  return { type: "doc", content: [node] };
}

function putWriterTrees(put: (input: Input) => void, source: string, rows: WriterTree[]) {
  for (const row of rows) {
    put({
      id: `${source}:${row.name}`,
      source,
      tree: paragraphDocument(row.runs, row.block),
      expect: { reading: row.reading, readsBack: row.readsBack },
    });
  }
}

function collectInventories(put: (input: Input) => void) {
  const unicode = readJSON(join(fixtures, "inline-unicode-boundaries.json")) as {
    fixtures: { name: string; input: JSONNode; seed: string; text: string; range: number[] }[];
  };
  for (const fixture of unicode.fixtures) {
    const source = "fixture:inline-unicode-boundaries";
    put({ id: `${source}:${fixture.name}`, source, tree: fixture.input });
    put({ id: `${source}:${fixture.name}:seed`, source, md: fixture.seed });
  }
  const trees = readJSON(join(fixtures, "inline-writer-trees.json")) as Record<
    string,
    WriterTree[]
  >;
  for (const [set, rows] of Object.entries(trees)) {
    putWriterTrees(put, `fixture:inline-writer-trees:${set}`, rows);
  }
  putWriterTrees(
    put,
    "fixture:inline-touching-edges",
    readJSON(join(fixtures, "inline-touching-edges.json")) as WriterTree[]
  );
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "engine-parity-trees."));
  try {
    const path = join(scratch, "trees.json");
    run([join(root, "packages/proof-editor/scripts/touching-marks-probe/gen-trees.ts"), path]);
    const generated = readJSON(path) as { name: string; doc: JSONNode }[];
    for (const tree of generated) {
      put({
        id: `probe:touching-marks:${tree.name}`,
        source: "probe:touching-marks",
        tree: tree.doc,
      });
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  for (const [source, generated] of [
    ["probe:link-trees", linkTrees()],
    ["probe:two-mark-trees", twoMarkTrees()],
    ["probe:first-set", firstSetTrees()],
  ] as const) {
    for (const tree of generated) put({ id: `${source}:${tree.name}`, source, tree: tree.doc });
  }
  for (const { name, tree } of URL_END_TREES) {
    put({ id: `probe:url-ends:${name}`, source: "probe:url-ends", tree });
  }
  for (const { name, md } of URL_END_WRITTEN) {
    put({ id: `probe:url-ends-written:${name}`, source: "probe:url-ends-written", md });
  }
  for (const { name, md } of URL_END_CANDIDATES) {
    put({ id: `probe:url-ends-candidate:${name}`, source: "probe:url-ends-candidate", md });
  }
}

/** Runs a Bun script with `args`, failing where it fails. */
function run(args: string[]) {
  const result = Bun.spawnSync(["bun", ...args], { stdout: "ignore", stderr: "inherit" });
  if (result.exitCode !== 0)
    throw new Error(`bun ${basename(args[0] ?? "")} exited ${result.exitCode}`);
}

function collectGenerated(put: (input: Input) => void) {
  const length = values["exhaustive-length"];
  const generators: [string, string[]][] = [
    ["delimiter", []],
    ["exhaustive", [length, "--", "~", "\\", "*", "_", "a", " "]],
    ["indented-code", []],
    ["leaf-marks", []],
    ["reference", []],
    ["url", []],
  ];
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "engine-parity-gen."));
  try {
    for (const [name, args] of generators) {
      const path = join(scratch, `${name}.jsonl`);
      run([join(pmdoc, "gen", `${name}-corpus.ts`), path, ...args]);
      const source = `gen:${name}`;
      for (const line of readFileSync(path, "utf8").split("\n")) {
        if (line.trim() === "") continue;
        const { id, md } = JSON.parse(line) as { id: string | number; md: string };
        put({ id: `${source}:${id}`, source, md });
      }
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

function collectTests(put: (input: Input) => void) {
  const patterns = readFileSync(values["test-sources"], "utf8")
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && !line.startsWith("#"));
  const files = new Set<string>();
  for (const pattern of patterns) {
    for (const path of new Bun.Glob(pattern).scanSync({ cwd: root })) {
      if (!path.includes("node_modules")) files.add(path);
    }
  }
  const putTexts = (source: string, texts: string[]) => {
    for (const [index, md] of texts.entries()) {
      if (md !== "") put({ id: `${source}#${index}`, source, md });
    }
  };
  for (const path of [...files].sort()) {
    const text = readFileSync(join(root, path), "utf8");
    if (path.endsWith(".go")) {
      putTexts(`tests:go:${path}`, goStringLiterals(text));
    } else if (path.endsWith(".json")) {
      const source = `tests:json:${path}`;
      const { texts, trees } = jsonInputs(JSON.parse(text));
      putTexts(source, texts);
      for (const [index, tree] of trees.entries()) {
        put({ id: `${source}#tree${index}`, source, tree });
      }
    } else {
      putTexts(`tests:ts:${path}`, tsStringLiterals(path, text));
    }
  }
}

/** Whether `node` holds a formula node of math release 1's schema. */
function holdsFormula(node: JSONNode): boolean {
  return node.type.startsWith("math") || (node.content ?? []).some(holdsFormula);
}

function collectAttention(put: (input: Input) => void) {
  const path = values["attention-corpus"];
  if (!path) {
    console.error("collect-inputs: the attention set needs --attention-corpus <corpus.jsonl>");
    process.exit(2);
  }
  const bytes = readFileSync(path);
  const digest = new Bun.CryptoHasher("sha256").update(bytes).digest("hex");
  if (digest !== ATTENTION_SHA256) {
    console.error(`collect-inputs: ${path} has SHA-256 ${digest}, not ${ATTENTION_SHA256}`);
    process.exit(1);
  }
  const notRun: string[] = [];
  for (const line of bytes.toString("utf8").split("\n")) {
    if (!line.trim()) continue;
    const row = JSON.parse(line) as { id: string; family: string; doc: string; projection: string };
    const projection = JSON.parse(row.projection) as JSONNode;
    if (holdsFormula(projection)) {
      throw new Error(`the projection of attention case ${row.id} holds a formula node`);
    }
    put({ id: `attention:${row.id}`, source: `attention:${row.family}`, tree: projection });
    if (holdsFormula(JSON.parse(row.doc) as JSONNode)) {
      notRun.push(`${row.id}\t${row.family}\n`);
    }
  }
  writeFileSync(join(out, "attention-not-run.tsv"), notRun.join(""));
}

const collectors: Record<(typeof ALL_SETS)[number], (put: (input: Input) => void) => void> = {
  corpus: collectCorpus,
  splices: collectSplices,
  inventories: collectInventories,
  generated: collectGenerated,
  tests: collectTests,
  attention: collectAttention,
};
for (const set of values.sets.split(",")) {
  const collect = collectors[set as (typeof ALL_SETS)[number]];
  if (!collect) {
    console.error(`collect-inputs: no set ${set}; the sets are ${ALL_SETS.join(", ")}`);
    process.exit(2);
  }
  const output = writer(set);
  collect(output.put);
  output.close();
}
const summary = [...counts].map(([source, count]) => `${source}\t${count}\n`).join("");
writeFileSync(join(out, "sources.tsv"), summary);
for (const set of values.sets.split(",")) {
  const total = [...counts]
    .filter(([source]) => setOf(source) === set)
    .reduce((sum, [, count]) => sum + count, 0);
  console.error(`collect-inputs: ${set}: ${total} inputs`);
}

function setOf(source: string): string {
  if (source.startsWith("corpus")) return "corpus";
  if (source === "splices") return "splices";
  if (source.startsWith("gen:")) return "generated";
  if (source.startsWith("tests:")) return "tests";
  if (source.startsWith("attention:")) return "attention";
  return "inventories";
}
