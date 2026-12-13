import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { parseArgs } from "node:util";
import { attentionCases } from "./attention-corpus.ts";
import type { JSONNode } from "./engine.ts";
import { jsonlWriter, records } from "./jsonl.ts";
import { goStringLiterals, jsonInputs, tsStringLiterals } from "./literals.ts";
import { firstSetTrees, linkTrees, twoMarkTrees } from "./probe-trees.ts";
import { REQUIRED_TEXTS, requiredTrees } from "./required-inputs.ts";
import { testSources } from "./test-sources.ts";
import { URL_END_CANDIDATES, URL_END_TREES, URL_END_WRITTEN } from "./url-end-inputs.ts";

const SETS = ["corpus", "splices", "inventories", "generated", "tests", "operations"] as const;

const OPERATIONS = [
  {
    name: "marker-only task box",
    document: "- [ ] a\n",
    edits: [{ op: "replace", find: "- [ ] a", with: "- [x] " }],
  },
  {
    name: "a lone br replacement",
    document: "Intro.\n\nBody.\n",
    edits: [{ op: "replace", find: "Body.", with: "<br>" }],
  },
  {
    name: "insert at a table-cell anchor",
    document: "| h |\n| - |\n| anchor |\n",
    edits: [{ op: "insert", after: "anchor", markdown: "Inserted paragraph" }],
  },
  {
    name: "named paragraph insert after the containing table",
    document: "| Key | Value |\n| --- | --- |\n| A10 | old |\n\nAfter.\n",
    edits: [{ op: "insert", after: "A10", markdown: "Inserted paragraph" }],
  },
  {
    name: "explicit table row insert",
    document: "| Key | Value |\n| --- | --- |\n| A10 | old |\n\nAfter.\n",
    edits: [{ op: "insert", after: "A10", markdown: "| A11 | new |" }],
  },
  ...["- ", "1. "].flatMap((marker) =>
    ["[ ] ", "[x] "].flatMap((box) =>
      ["", marker, marker + "[ ] ", marker + "[x] ", marker + "[ ] next", marker + "[x] next"].map(
        (with_, index) => ({
          name: `task replacement:${marker}:${box}:${index}`,
          document: `${marker}${box}deploy\n`,
          edits: [{ op: "replace", find: `${marker}${box}deploy`, with: with_ }],
        })
      )
    )
  ),
  ...["- ", "1. "].flatMap((marker) =>
    [marker, marker + "[ ] ", marker + "[x] ", "", marker + "next"].map((with_, index) => ({
      name: `plain item replacement:${marker}:${index}`,
      document: `${marker}deploy\n`,
      edits: [{ op: "replace", find: `${marker}deploy`, with: with_ }],
    }))
  ),
  ...[
    ["Intro.\n\nBody.\n", "<div>x</div>"],
    ["Intro.\n\nBody.\n", "<!-- note -->"],
    ["- Body.\n", "<div>x</div>"],
    ["Intro.\n\nBody.\n", "<br>after"],
    ["Intro.\n\nfoo Body. bar\n", "<br>"],
    ["| h |\n| --- |\n| Body. |\n", "<br>"],
    ["# Body.\n", "<br>"],
  ].map(([document, with_], index) => ({
    name: `HTML replacement control:${index}`,
    document: document as string,
    edits: [{ op: "replace", find: "Body.", with: with_ }],
  })),
];

const { values } = parseArgs({
  options: {
    root: { type: "string" },
    out: { type: "string" },
    sets: { type: "string", default: SETS.join(",") },
    "test-sources": { type: "string", default: join(import.meta.dir, "test-sources.txt") },
    "base-root": { type: "string" },
    "generator-root": { type: "string" },
    "exhaustive-length": { type: "string", default: "6" },
    base: { type: "string" },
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
  | { id: string; source: string; tree: JSONNode }
  | { id: string; source: string; op: { document: string; edits: unknown[] } };

function writer(set: string) {
  const output = jsonlWriter(join(out, `${set}.jsonl`));
  const seen = new Map<string, Set<string>>();
  return {
    put(input: Input) {
      const key =
        "md" in input ? `m${input.md}` : JSON.stringify("tree" in input ? input.tree : input.op);
      const held = seen.get(input.source) ?? new Set<string>();
      seen.set(input.source, held);
      if (!input.source.startsWith("attention:")) {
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
}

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
    put({ id: `${source}:${row.name}`, source, tree: paragraphDocument(row.runs, row.block) });
  }
}

function collectInventories(put: (input: Input) => void) {
  for (const row of readJSON(join(import.meta.dir, "fixtures/url-probes.json")) as {
    probe: number;
    name: string;
    tree: JSONNode;
    written: string[];
  }[]) {
    const source = `probe:url-${row.probe}`;
    put({ id: `${source}:${row.name}`, source, tree: row.tree });
    for (const [index, md] of row.written.entries()) {
      put({ id: `${source}-written:${row.name}:${index}`, source: `${source}-written`, md });
    }
  }
  for (const row of attentionCases()) {
    const source = `attention:${row.family}`;
    put({ id: `attention:${row.id}`, source, tree: row.projection });
  }
  // The browser's writing of each projection, which Go's reader refused at both revisions of the
  // matrix that recorded it: the run compares every caller's answer on it, never the refusal alone.
  for (const row of records<{ id: string; projectionTree: JSONNode; headBrowserWriting: string }>(
    join(import.meta.dir, "fixtures/projection-read-errors.jsonl")
  )) {
    const source = "inherited:projection-read-error";
    put({ id: `${source}:${row.id}`, source, tree: row.projectionTree });
    put({
      id: `${source}-written:${row.id}`,
      source: `${source}-written`,
      md: row.headBrowserWriting,
    });
  }
  for (const { name, tree } of requiredTrees()) {
    put({ id: `probe:required:${name}`, source: "probe:required", tree });
  }
  for (const { name, md } of REQUIRED_TEXTS) {
    put({ id: `probe:required:${name}`, source: "probe:required", md });
  }
  for (const name of ["spec-extract", "block-cuts"]) {
    for (const input of records<Input>(join(import.meta.dir, `fixtures/${name}.jsonl`))) {
      put(input);
    }
  }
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
  // c-html-unquoted-slash's constructed rows: each reader row, and each authored tree of the two
  // mid-line rollout sets (an HTML node holding the tag, and the tag as literal text) with the
  // Markdown its author wrote for it.
  const slash = readJSON(join(import.meta.dir, "fixtures/html-unquoted-slash.json")) as {
    readerRows: { tag: string; position: string; markdown: string }[];
    midLineHtmlNodeTrees: { tag: string; doc: JSONNode; markdown: string }[];
    midLineLiteralTextTrees: { tag: string; doc: JSONNode; markdown: string }[];
  };
  for (const [index, row] of slash.readerRows.entries()) {
    const id = `probe:html-slash:${String(index).padStart(2, "0")}:${row.position}:${row.tag}`;
    put({ id, source: "probe:html-slash", md: row.markdown });
  }
  for (const [set, rows] of [
    ["html", slash.midLineHtmlNodeTrees],
    ["literal", slash.midLineLiteralTextTrees],
  ] as const) {
    for (const row of rows) {
      put({
        id: `probe:html-slash-tree:${set}:${row.tag}`,
        source: "probe:html-slash-tree",
        tree: row.doc,
      });
      put({
        id: `probe:html-slash-tree-written:${set}:${row.tag}`,
        source: "probe:html-slash-tree-written",
        md: row.markdown,
      });
    }
  }
}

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
      run([
        join(
          values["generator-root"] ?? root,
          "packages/envoy/internal/dispatch/pmdoc/gen",
          `${name}-corpus.ts`
        ),
        path,
        ...args,
      ]);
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
  const patterns = testSources(root, values["test-sources"], values.base);
  const roots: [string, string][] = [[root, ""]];
  if (values["base-root"]) roots.push([values["base-root"], "base"]);
  for (const [directory, tag] of roots) {
    const files = new Set<string>();
    for (const pattern of patterns) {
      for (const path of new Bun.Glob(pattern).scanSync({ cwd: directory })) {
        if (!path.includes("node_modules")) files.add(path);
      }
    }
    const putTexts = (source: string, texts: string[]) => {
      for (const [index, md] of texts.entries()) {
        if (md !== "") put({ id: `${source}#${tag}${index}`, source, md });
      }
    };
    for (const path of [...files].sort()) {
      const text = readFileSync(join(directory, path), "utf8");
      if (path.endsWith(".go")) {
        putTexts(`tests:go:${path}`, goStringLiterals(text));
      } else if (path.endsWith(".json")) {
        const source = `tests:json:${path}`;
        const { texts, trees } = jsonInputs(JSON.parse(text));
        putTexts(source, texts);
        for (const [index, tree] of trees.entries()) {
          put({ id: `${source}#${tag}tree${index}`, source, tree });
        }
      } else {
        putTexts(`tests:ts:${path}`, tsStringLiterals(path, text));
      }
    }
  }
}

function collectOperations(put: (input: Input) => void) {
  const source = "operations:plan-v92";
  for (const { name, document, edits } of OPERATIONS) {
    put({ id: `${source}:${name}`, source, op: { document, edits } });
  }
}

const collectors: Record<(typeof SETS)[number], (put: (input: Input) => void) => void> = {
  corpus: collectCorpus,
  splices: collectSplices,
  inventories: collectInventories,
  generated: collectGenerated,
  tests: collectTests,
  operations: collectOperations,
};
for (const set of values.sets.split(",")) {
  const collect = collectors[set as (typeof SETS)[number]];
  if (!collect) {
    console.error(`collect-inputs: no set ${set}; the sets are ${SETS.join(", ")}`);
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
  if (source.startsWith("operations:")) return "operations";
  return "inventories";
}
