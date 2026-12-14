#!/usr/bin/env bun
/**
 * Performance-parity fuzz for this package's markdown engine: the four optimizations and the
 * block-nesting bound, against upstream packages with only micromark PR273's correctness fix.
 *
 *   cd packages/proof-editor && bun run parity-fuzz
 *
 * What it compares, over every document it generates and every document it reads:
 *
 * - **The four optimizations** (`patches/micromark@4.0.2.patch`,
 *   `patches/micromark-core-commonmark@2.0.3.patch`,
 *   `patches/micromark-extension-gfm-footnote@2.1.0.patch`,
 *   `patches/mdast-util-from-markdown@2.0.3.patch`), which claim the same output in less time.
 *   The HTML micromark writes and the mdast tree mdast-util-from-markdown builds, positions
 *   included, must be identical to the unoptimized, correctness-fixed reference in plain, GFM
 *   and GFM + typed-block parses. Any difference is a defect in an optimization.
 * - **The bound** (../src/block-nesting.ts). Against that reference, the bound may alter a reading
 *   only for a document the document service refuses: a list or quote opener standing past
 *   `maxBlockNesting` reads as the text it is. So the patched engine reads every
 *   document twice, once before `boundBlockNesting()` and once after, and every document whose
 *   reading changed is put to Go: `pmdoc.Parse` and `pmdoc.ParseForWrite` must both refuse it
 *   (the dump gen/differential.sh runs). Any other document the bound changed fails the run.
 *
 * The oracle is installed under `$TMPDIR`, at the versions this workspace resolves, with only
 * micromark PR273. Bun's content-addressed patch install leaves shared package files unchanged.
 * Source markers require that correctness fix in both trees, none of the four optimizations in
 * the oracle, and all four in the workspace, so self-comparison cannot pass unnoticed. The bound,
 * once installed, must also change a chain past it, so a wrap that reached no construct fails.
 *
 * The alphabet follows
 * docs/solutions/integration-patterns/replacing-a-micromark-construct-fuzzes-old-against-new-with-every-construct-its-lines-meet-pr2403.md:
 * every construct the rewritten lines meet, at several prefixes inside list items and quotes.
 *
 * Flags: `--documents <n>` how many documents the mixed family generates (default 52,000),
 * `--deep <n>` how many the deep family generates (default 8,000), `--lazy <n>` how many the
 * lazy family generates (default 12,000), `--seed <n>` the first seed,
 * `--oracle <dir>` where the PR273-only reference lives, `--phase patches|all` to stop after the
 * patch comparison (`patches` leaves the bound uninstalled, for a run against a mutated
 * dependency tree), `--keep` to leave the Go inputs on disk.
 */

import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { boundBlockNesting } from "../src/block-nesting.js";
import { directiveContainerSyntax } from "../src/directive-container.js";

const packageDirectory = join(import.meta.dir, "..");
const repository = join(packageDirectory, "..", "..");
const pmdoc = join(repository, "packages", "envoy", "internal", "dispatch", "pmdoc");

interface Settings {
  documents: number;
  deep: number;
  lazy: number;
  seed: number;
  oracle: string;
  phase: string;
  keep: boolean;
}

function options(): Settings {
  const argv = process.argv.slice(2);
  const read = (flag: string, fallback: string): string => {
    const at = argv.indexOf(flag);
    return at < 0 ? fallback : (argv[at + 1] ?? fallback);
  };
  return {
    documents: Number(read("--documents", "52000")),
    deep: Number(read("--deep", "8000")),
    lazy: Number(read("--lazy", "12000")),
    seed: Number(read("--seed", "1")),
    oracle: read("--oracle", join(tmpdir(), "proof-editor-parity-oracle")),
    phase: read("--phase", "all"),
    keep: argv.includes("--keep"),
  };
}

const packages = [
  {
    name: "micromark",
    sources: [{ file: "lib/initialize/document.js", marker: "lazyScanFrom" }],
  },
  {
    name: "micromark-core-commonmark",
    sources: [
      { file: "lib/label-end.js", marker: "_labelEndSeen" },
      { file: "lib/list.js", marker: "markdownLineEnding" },
    ],
  },
  {
    name: "micromark-extension-gfm-footnote",
    sources: [{ file: "lib/syntax.js", marker: "_gfmFootnoteCallStop" }],
  },
  {
    name: "mdast-util-from-markdown",
    sources: [
      { file: "lib/index.js", marker: "function prepareList(events, start, length, insertions)" },
    ],
  },
] as const;

type Tree = Record<string, string>;

/**
 * Where each package the fuzz needs stands, resolved from `from` through the package that depends
 * on it, so the walk holds in this workspace's isolated layout and in the oracle's hoisted one.
 */
function locate(from: string): Tree {
  const at: Tree = {};
  const resolve = (name: string, source: string): string => {
    at[name] = dirname(Bun.resolveSync(name, source));
    return at[name];
  };
  const remarkParse = resolve("remark-parse", from);
  const fromMarkdown = resolve("mdast-util-from-markdown", remarkParse);
  resolve("micromark", fromMarkdown);
  resolve("micromark-core-commonmark", from);
  const remarkGfm = resolve("remark-gfm", from);
  const gfm = resolve("micromark-extension-gfm", remarkGfm);
  resolve("micromark-extension-gfm-footnote", gfm);
  resolve("mdast-util-gfm", remarkGfm);
  return at;
}

function patchState(at: Tree): Record<string, boolean> {
  const state: Record<string, boolean> = {};
  for (const { name, sources } of packages) {
    state[name] = sources.every(({ file, marker }) =>
      readFileSync(join(at[name], file), "utf8").includes(marker)
    );
  }
  state.micromark273 = [
    ["lib", "import { codeIndented } from 'micromark-core-commonmark';"],
    ["dev/lib", "import {codeIndented} from 'micromark-core-commonmark'"],
  ].every(([directory, imported]) => {
    const source = readFileSync(join(at.micromark, directory, "initialize/document.js"), "utf8");
    return (
      source.includes(imported) && source.includes("childFlow.currentConstruct !== codeIndented")
    );
  });
  return state;
}

// PR273 belongs in the reference too; copying our full patch would hide lazy-scan defects.
const oraclePatch = `diff --git a/dev/lib/initialize/document.js b/dev/lib/initialize/document.js
--- a/dev/lib/initialize/document.js
+++ b/dev/lib/initialize/document.js
@@ -18,6 +18,7 @@
  */
 
 import {ok as assert} from 'devlop'
+import {codeIndented} from 'micromark-core-commonmark'
 import {factorySpace} from 'micromark-factory-space'
 import {markdownLineEnding} from 'micromark-util-character'
 import {splice} from 'micromark-util-chunked'
@@ -170,10 +171,14 @@
       // If we do have flow, it could still be a blank line,
       // but we’d be interrupting it w/ a new container if there’s a current
       // construct.
+      // Indented code ends when the new container starts, so it does not
+      // impose the list marker restrictions for interrupting a paragraph.
       // To do: next major: remove \`_gfmTableDynamicInterruptHack\` (no longer
       // needed in micromark-extension-gfm-table@1.0.6).
       self.interrupt = Boolean(
-        childFlow.currentConstruct && !childFlow._gfmTableDynamicInterruptHack
+        childFlow.currentConstruct &&
+        childFlow.currentConstruct !== codeIndented &&
+        !childFlow._gfmTableDynamicInterruptHack
       )
     }
 
diff --git a/lib/initialize/document.js b/lib/initialize/document.js
--- a/lib/initialize/document.js
+++ b/lib/initialize/document.js
@@ -17,6 +17,7 @@
  *   Construct and its state.
  */
 
+import { codeIndented } from 'micromark-core-commonmark';
 import { factorySpace } from 'micromark-factory-space';
 import { markdownLineEnding } from 'micromark-util-character';
 import { splice } from 'micromark-util-chunked';
@@ -144,9 +145,11 @@
       // If we do have flow, it could still be a blank line,
       // but we’d be interrupting it w/ a new container if there’s a current
       // construct.
+      // Indented code ends when the new container starts, so it does not
+      // impose the list marker restrictions for interrupting a paragraph.
       // To do: next major: remove \`_gfmTableDynamicInterruptHack\` (no longer
       // needed in micromark-extension-gfm-table@1.0.6).
-      self.interrupt = Boolean(childFlow.currentConstruct && !childFlow._gfmTableDynamicInterruptHack);
+      self.interrupt = Boolean(childFlow.currentConstruct && childFlow.currentConstruct !== codeIndented && !childFlow._gfmTableDynamicInterruptHack);
     }
 
     // Check if there is a new container.
`;

/** Pin dependency edges too: a newer GFM transform changes trees without changing HTML. */
function dependencyPins(at: Tree): Record<string, string> {
  const pins: Record<string, string> = {};
  const visited = new Map<string, string>();
  const visit = (directory: string): string => {
    const source = realpathSync(directory);
    const known = visited.get(source);
    if (known !== undefined) return known;
    const manifest = JSON.parse(readFileSync(join(source, "package.json"), "utf8")) as {
      name: string;
      version: string;
      dependencies?: Record<string, string>;
    };
    visited.set(source, manifest.version);
    for (const name of Object.keys(manifest.dependencies ?? {}).sort()) {
      let from = source;
      while (!existsSync(join(from, "node_modules", name, "package.json"))) {
        const parent = dirname(from);
        if (parent === from) throw new Error(`cannot locate ${name} from ${source}`);
        from = parent;
      }
      const version = visit(join(from, "node_modules", name));
      const edge = `${manifest.name}@${manifest.version}>${name}`;
      const previous = pins[edge];
      if (previous !== undefined && previous !== version) {
        throw new Error(`${edge} resolves to both ${previous} and ${version}, from ${source}`);
      }
      pins[edge] = version;
    }
    return manifest.version;
  };
  for (const name of Object.keys(at).sort()) pins[name] = visit(at[name]);
  return Object.fromEntries(
    Object.entries(pins).sort(([left], [right]) => left.localeCompare(right))
  );
}

/**
 * Installs the unoptimized packages under `$TMPDIR`, with only the pinned correctness backport.
 * Bun applies that private patch before modules load, without changing shared hard-linked files.
 */
function installOracle(directory: string, at: Tree): Tree {
  const overrides = dependencyPins(at);
  const dependencies: Record<string, string> = {};
  for (const name of ["remark-parse", "remark-gfm", ...packages.map((one) => one.name)]) {
    dependencies[name] = overrides[name];
  }
  if (dependencies.micromark !== "4.0.2") {
    throw new Error("The PR273-only oracle patch requires micromark@4.0.2");
  }
  const manifest = `${JSON.stringify(
    {
      name: "proof-editor-parity-oracle",
      private: true,
      dependencies,
      overrides,
      patchedDependencies: { "micromark@4.0.2": "micromark-pr273.patch" },
    },
    null,
    2
  )}\n`;
  mkdirSync(directory, { recursive: true });
  const manifestPath = join(directory, "package.json");
  const patchPath = join(directory, "micromark-pr273.patch");
  const installed = join(directory, "node_modules");
  const current = existsSync(manifestPath) ? readFileSync(manifestPath, "utf8") : "";
  const currentPatch = existsSync(patchPath) ? readFileSync(patchPath, "utf8") : "";
  if (!existsSync(installed) || current !== manifest || currentPatch !== oraclePatch) {
    writeFileSync(patchPath, oraclePatch);
    writeFileSync(manifestPath, manifest);
    const install = Bun.spawnSync(["bun", "install", "--no-summary"], {
      cwd: directory,
      stdout: "inherit",
      stderr: "inherit",
    });
    if (install.exitCode !== 0) throw new Error(`bun install in ${directory} failed`);
  }
  const oracle = locate(directory);
  const actual = dependencyPins(oracle);
  for (const name of new Set([...Object.keys(overrides), ...Object.keys(actual)])) {
    if (actual[name] !== overrides[name]) {
      throw new Error(`oracle ${name}: expected ${overrides[name]}, found ${actual[name]}`);
    }
  }
  return oracle;
}

interface Engine {
  micromark: (value: string, options: unknown) => string;
  fromMarkdown: (value: string, options: unknown) => unknown;
  gfm: unknown;
  gfmHtml: unknown;
  /** GFM's mdast extensions, one fresh set per reading: they hold state while a tree is built. */
  gfmFromMarkdown: () => unknown[];
}

async function load(at: Tree): Promise<Engine> {
  // Dynamic, because the specifier is the point: the same four packages are loaded twice, once
  // from this workspace and once from the PR273-only reference under `$TMPDIR`, and neither path is
  // known until the trees are located. A static import would load one of them twice.
  const { micromark } = await import(join(at.micromark, "index.js"));
  const { fromMarkdown } = await import(join(at["mdast-util-from-markdown"], "index.js"));
  const { gfm, gfmHtml } = await import(join(at["micromark-extension-gfm"], "index.js"));
  const { gfmFromMarkdown } = await import(join(at["mdast-util-gfm"], "index.js"));
  return { micromark, fromMarkdown, gfm: gfm(), gfmHtml: gfmHtml(), gfmFromMarkdown };
}

/** One way of reading a document: a named parser configuration, run against both trees. */
interface Reading {
  name: string;
  html: (body: string) => string;
  tree: (body: string) => string;
}

function readings(engine: Engine): Reading[] {
  const one = (
    name: string,
    extensions: unknown[],
    mdastExtensions: unknown[],
    htmlExtensions: unknown[]
  ): Reading => ({
    name,
    html: (body) =>
      engine.micromark(body, { extensions, htmlExtensions, allowDangerousHtml: true }),
    tree: (body) => JSON.stringify(engine.fromMarkdown(body, { extensions, mdastExtensions })),
  });
  return [
    one("plain", [], [], []),
    one("gfm", [engine.gfm], engine.gfmFromMarkdown(), [engine.gfmHtml]),
    one("gfm+typed", [engine.gfm, directiveContainerSyntax], engine.gfmFromMarkdown(), [
      engine.gfmHtml,
    ]),
  ];
}

function answer(reading: Reading, key: "html" | "tree", body: string): string {
  try {
    return reading[key](body);
  } catch (error) {
    return `THROW ${String(error)}`;
  }
}

/** A deterministic generator, so a reported document is the one a rerun generates. */
function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state * 1664525 + 1013904223) >>> 0;
    return state / 4294967296;
  };
}

const pick = <T>(next: () => number, from: readonly T[]): T =>
  from[Math.floor(next() * from.length)];

/**
 * What a generated line holds: every construct the patched scans and the bound's starts meet
 * across lines - quotes and list markers, indentation, blank lines, lazy text, brackets and
 * images, link and footnote definitions and the calls that look them up, fenced code with both
 * fences opened and left open, HTML flow opened and left open, indented code, and a typed block.
 */
const bodies = [
  "",
  "x",
  "lazy text",
  "a *b* `c` &amp; d",
  "- item",
  "* item",
  "+ item",
  "1. item",
  "3) item",
  "> quoted",
  ">",
  "two words",
  "    indented code",
  "\tx",
  "```",
  "```js",
  "~~~",
  "~~~ruby",
  "code line",
  "<div>",
  "</div>",
  "<!-- open",
  "-->",
  "[a]: /u",
  '[b]: /v "t"',
  "[^1]: note",
  "see [a] and [^1]",
  "see [b][a] and ![a]",
  "![a](u)",
  "[",
  "]",
  "![",
  "](",
  "[[[]]]",
  "[a](",
  ":::callout{}",
  ":::callout{#c}",
  ":::",
  ":::callout[",
  "]{#a}",
  "# heading",
  "---",
  "| a | b |",
  "| - | - |",
  "~~s~~ and www.a.co",
  "- [x] task",
] as const;

/** The columns a generated line opens at: inside list items and quotes, and lazily outside them. */
const prefixes = [
  "",
  "  ",
  "    ",
  "\t",
  "> ",
  ">",
  "> > ",
  "- ",
  "  - ",
  "- > ",
  "> - ",
  "1. ",
  "   ",
  "      ",
] as const;

function mixedDocument(seed: number): string {
  const next = random(seed);
  const lines = 1 + Math.floor(next() * (next() < 0.12 ? 60 : 10));
  let prefix: string = pick(next, prefixes);
  const out: string[] = [];
  for (let line = 0; line < lines; line++) {
    if (next() < 0.3) prefix = pick(next, prefixes);
    out.push((next() < 0.25 ? "" : prefix) + pick(next, bodies));
  }
  // A document that ends without a final line feed reads its last line differently.
  return out.join("\n") + (next() < 0.7 ? "\n" : "");
}

/** The containers a lazy document holds its blocks in. */
const containers = ["> ", "- ", "  ", "> > ", "- > ", "1. ", "> - "] as const;

const closedBlocks = [
  "a",
  "# h",
  "```\nc\n```",
  "[d]: /u",
  "<div>\nx\n</div>",
  "    code",
  "---",
  "x\n---",
  "x\n===",
  "> inner",
  "- item",
  "~~~\nc\n~~~",
  "| a |\n| - |",
] as const;

/** A line a lazy document goes on with outside its container, where micromark reads laziness. */
const lazyLines = [
  "lazy",
  "more lazy",
  "---",
  "===",
  "[e]: /v",
  "<div>",
  "    code",
  "- item",
  "> q",
  "# h",
  "```",
  "~~~",
  "<!-- c",
  "]",
  "[",
] as const;

/**
 * A document of blocks a container closed, then an open paragraph, then lines without the
 * container's marker.
 *
 * This is the shape that reads the lazy-line watermark of `patches/micromark@4.0.2.patch`: the
 * watermark only advances over the events of blocks that closed before the line, so a container
 * holding one paragraph never reaches it, however many lazy lines follow. A chain of closed
 * blocks before the open one does, and the setext underlines, definitions and HTML flow among
 * the lines are the constructs that rewrite a flow's events while it is still being written.
 */
function lazyDocument(seed: number): string {
  const next = random(seed);
  const container = pick(next, containers);
  const blank = container.trimEnd();
  const out: string[] = [];
  const rounds = 1 + Math.floor(next() * 4);
  for (let round = 0; round < rounds; round++) {
    for (const line of pick(next, closedBlocks).split("\n")) out.push(container + line);
    if (next() < 0.7) out.push(blank);
    out.push(`${container}open`);
    const lines = 1 + Math.floor(next() * 4);
    for (let line = 0; line < lines; line++) out.push(pick(next, lazyLines));
    if (next() < 0.4) out.push(blank);
  }
  return out.join("\n") + (next() < 0.7 ? "\n" : "");
}

/** The openers a deep document chains, and how many blocks the document service counts for each. */
const chains = [
  { open: "> ", blocks: 1 },
  { open: ">", blocks: 1 },
  { open: "- ", blocks: 2 },
  { open: "* ", blocks: 2 },
  { open: "1. ", blocks: 2 },
  { open: "> - ", blocks: 3 },
  { open: "- > ", blocks: 3 },
] as const;

const tails = [
  "x\n",
  "x\n\ntail\n",
  "x\nlazy\n",
  "x\n\n\n\ntail\n",
  "x\n- next\n",
  "x\n```\ncode\n",
  "",
] as const;

const nestedByIndentation = (levels: number): string =>
  Array.from({ length: levels }, (_, level) => `${"  ".repeat(level)}- a\n`).join("");

function deepDocument(seed: number): string {
  const next = random(seed);
  const chain = pick(next, chains);
  // Levels spread around the bound, so each side of it is read on every shape.
  const levels =
    next() < 0.65
      ? Math.max(1, Math.round((86 + next() * 28) / chain.blocks))
      : 1 + Math.floor(next() * Math.ceil(120 / chain.blocks));
  if (next() < 0.25) {
    // Nested by indentation instead, one opener per line, so the bound is reached down the page.
    const lines: string[] = [];
    for (let level = 0; level < levels; level++) {
      lines.push("  ".repeat(level) + pick(next, ["- a", "* a", "1. a", "- "]));
    }
    return `${lines.join("\n")}\n${pick(next, tails)}`;
  }
  return chain.open.repeat(levels) + pick(next, tails);
}

/** A document the harness names, and the markdown it holds. */
interface Document {
  label: string;
  body: string;
}

/** The CommonMark examples, downloaded into `$TMPDIR` once. */
function specPath(): string {
  const path = join(tmpdir(), "commonmark-spec-0.31.2.json");
  if (!existsSync(path)) {
    const url = "https://spec.commonmark.org/0.31.2/spec.json";
    const fetched = Bun.spawnSync(["curl", "-sfL", "-o", path, url]);
    if (fetched.exitCode !== 0)
      throw new Error("could not download the CommonMark 0.31.2 examples");
  }
  return path;
}

/** The superlinear shapes of sjawhar/legion#2519, each small enough for the unoptimized reference. */
function heavyShapes(): [string, string][] {
  const definitions = "[a]: /u\n[^1]: note\n\n";
  const shapes: [string, string][] = [
    ["lazy-quote", `> x\n${"x\n".repeat(1000)}`],
    ["lazy-item", `- x\n${"x\n".repeat(1000)}`],
    ["lazy-quote-blank", `> x\n${"x\n\n".repeat(400)}`],
    ["brackets", "[".repeat(1000) + "]".repeat(1000)],
    ["brackets-images", "![".repeat(700) + "](".repeat(300) + "]".repeat(700)],
    ["brackets-calls", "[a]".repeat(400) + "[^1]".repeat(400)],
    ["typed-brackets", `:::callout[${"[".repeat(1000)}${"]".repeat(989)}`],
    ["plain-list", "- x\n".repeat(1000)],
    ["plain-list-ordered", "1. x\n".repeat(1000)],
    ["nested-blank", `${nestedByIndentation(49)}${"\n".repeat(600)}`],
    ["nested-lazy", `${nestedByIndentation(49)}${"x\n".repeat(600)}`],
    ["nested-100-blank", `${nestedByIndentation(100)}${"\n".repeat(600)}`],
    ["chain-dashes", `${"- ".repeat(1000)}x`],
    ["chain-quotes", `${"> ".repeat(1000)}x`],
    ["fence-open-in-items", `${nestedByIndentation(20)}\n${"  ".repeat(20)}\`\`\`\ncode\n`],
    ["html-open-in-quote", `> <!-- open\n${"x\n".repeat(400)}`],
    ["indented-code-after-item", `- x\n\n${"    code\n".repeat(400)}`],
  ];
  // Each shape again with the definitions its calls find, so the lookups the patch skips when
  // nothing is defined do run.
  return shapes.flatMap(([name, body]): [string, string][] => [
    [name, body],
    [`${name}-defined`, definitions + body],
  ]);
}

/** Every document of the run, in a fixed order, so the two passes read the same ones. */
function* documents(settings: Settings): Generator<Document> {
  const spec = JSON.parse(readFileSync(specPath(), "utf8")) as {
    markdown: string;
    example: number;
  }[];
  for (const example of spec) yield { label: `spec#${example.example}`, body: example.markdown };

  for (const directory of ["corpus", "corpus-errors"]) {
    const where = join(pmdoc, "testdata", directory);
    for (const file of readdirSync(where).sort()) {
      if (!file.endsWith(".md")) continue;
      yield { label: `${directory}/${file}`, body: readFileSync(join(where, file), "utf8") };
    }
  }
  const fixtures = JSON.parse(readFileSync(join(pmdoc, "testdata", "fixtures.json"), "utf8")) as {
    name: string;
    markdown: string;
  }[];
  for (const one of fixtures) yield { label: `fixture/${one.name}`, body: one.markdown };

  for (const [name, body] of [
    ["ordered-after-code", "    code\n\n2. word"],
    ["empty-item-after-code", "    code\n-\n  word"],
  ]) {
    yield { label: `micromark273/${name}`, body };
  }

  for (const [name, body] of heavyShapes()) yield { label: `heavy/${name}`, body };

  for (const chain of chains) {
    for (let levels = 1; levels * chain.blocks <= 112; levels++) {
      for (const [index, tail] of tails.entries()) {
        yield {
          label: `chain/${chain.open.trim()}-${levels}-${index}`,
          body: chain.open.repeat(levels) + tail,
        };
      }
    }
  }
  for (let levels = 1; levels <= 56; levels++) {
    const lines = nestedByIndentation(levels);
    for (const [index, tail] of tails.entries()) {
      yield { label: `indent/${levels}-${index}`, body: lines + tail };
    }
  }

  for (let index = 0; index < settings.documents; index++) {
    const seed = settings.seed + index;
    yield { label: `mixed#${seed}`, body: mixedDocument(seed) };
  }
  for (let index = 0; index < settings.deep; index++) {
    const seed = settings.seed + 1_000_000 + index;
    yield { label: `deep#${seed}`, body: deepDocument(seed) };
  }
  for (let index = 0; index < settings.lazy; index++) {
    const seed = settings.seed + 2_000_000 + index;
    yield { label: `lazy#${seed}`, body: lazyDocument(seed) };
  }
}

/** What Go answered for one document: the refusal of each of its two readers, or an empty string. */
interface Verdict {
  parse: string;
  write: string;
}

/**
 * Whether `pmdoc.Parse` and `pmdoc.ParseForWrite` refuse each document, read from the dump
 * `TestDifferentialDump` writes - the same binary and the same two calls gen/differential.sh puts
 * every corpus document through. The dump reads one engine line per document and renders only
 * what Go read, so a null reading leaves it with Go's own two calls, which is all this asks.
 */
function refusedByGo(changed: Document[], keep: boolean): Map<string, Verdict> {
  const out = mkdtempSync(join(tmpdir(), "parity-fuzz-go-"));
  const corpus = join(out, "corpus.jsonl");
  const engine = join(out, "engine.jsonl");
  const dump = join(out, "dump.jsonl");
  writeFileSync(
    corpus,
    changed.map(({ label, body }) => `${JSON.stringify({ id: label, md: body })}\n`).join("")
  );
  writeFileSync(
    engine,
    changed.map(({ label }) => `${JSON.stringify({ id: label, md: null })}\n`).join("")
  );
  const binary = join(out, "pmdoc.test");
  const built = Bun.spawnSync(["go", "test", "-c", "-o", binary, "."], {
    cwd: pmdoc,
    env: { ...process.env, GOWORK: "off" },
    stdout: "inherit",
    stderr: "inherit",
  });
  if (built.exitCode !== 0) throw new Error("could not build the pmdoc test binary");
  const run = Bun.spawnSync(
    [binary, "-test.run", "^TestDifferentialDump$", "-test.count=1", "-test.timeout=0"],
    {
      cwd: pmdoc,
      env: {
        ...process.env,
        PMDOC_DIFF_CORPUS: corpus,
        PMDOC_DIFF_ENGINE: engine,
        PMDOC_DIFF_OUT: dump,
      },
      stdout: "inherit",
      stderr: "inherit",
    }
  );
  if (run.exitCode !== 0) throw new Error("the pmdoc dump failed");
  const verdicts = new Map<string, Verdict>();
  for (const line of readFileSync(dump, "utf8").split("\n")) {
    if (!line.trim()) continue;
    const record = JSON.parse(line) as { id: string; parse?: string; write?: string };
    verdicts.set(record.id, { parse: record.parse ?? "", write: record.write ?? "" });
  }
  if (!keep) Bun.spawnSync(["rm", "-rf", out]);
  else console.log(`  the documents Go judged are in ${out}`);
  return verdicts;
}

interface Family {
  read: number;
  differences: number;
}

const settings = options();
const patchedAt = locate(packageDirectory);
const oracleAt = installOracle(settings.oracle, patchedAt);
const patched = patchState(patchedAt);
const reference = patchState(oracleAt);
for (const { name } of packages) {
  if (!patched[name]) throw new Error(`${name} in this workspace carries no patch`);
  if (reference[name]) throw new Error(`${name} in the oracle carries its optimization patch`);
}
if (!patched.micromark273) throw new Error("workspace micromark lacks PR273 in lib or dev/lib");
if (!reference.micromark273) throw new Error("oracle micromark lacks PR273 in lib or dev/lib");
console.log(`patched: ${dirname(dirname(patchedAt.micromark))}`);
console.log(`oracle:  ${dirname(dirname(oracleAt.micromark))}`);
console.log("oracle correction: micromark PR273 only (lib and dev/lib), no optimization patches");
for (const { name } of packages) {
  const version = JSON.parse(readFileSync(join(patchedAt[name], "package.json"), "utf8")).version;
  console.log(`  ${name}@${version}`);
}

const oldReadings = readings(await load(oracleAt));
const newReadings = readings(await load(patchedAt));

const started = Date.now();
let read = 0;
let comparisons = 0;
let differences = 0;
const shown: string[] = [];
const unbounded: bigint[] = [];
const counts = new Map<string, Family>();

for (const { label, body } of documents(settings)) {
  const name = label.split(/[#/]/)[0];
  const group = counts.get(name) ?? { read: 0, differences: 0 };
  counts.set(name, group);
  group.read++;
  read++;
  let answers = "";
  for (const [index, reading] of newReadings.entries()) {
    for (const key of ["html", "tree"] as const) {
      const mine = answer(reading, key, body);
      const theirs = answer(oldReadings[index], key, body);
      answers += `\u0000${mine}`;
      comparisons++;
      if (mine === theirs) continue;
      differences++;
      group.differences++;
      if (shown.length < 10) {
        shown.push(
          `${label} [${reading.name}/${key}]\n  in:  ${JSON.stringify(body.slice(0, 300))}\n` +
            `  old: ${JSON.stringify(theirs.slice(0, 300))}\n` +
            `  new: ${JSON.stringify(mine.slice(0, 300))}`
        );
      }
    }
  }
  unbounded.push(Bun.hash(answers) as bigint);
}

console.log(
  `\noptimized against PR273-only reference, ${((Date.now() - started) / 1000).toFixed(0)}s`
);
for (const [name, group] of [...counts].sort()) {
  console.log(`  ${name.padEnd(14)} ${group.read} documents, ${group.differences} differences`);
}
console.log(
  `  ${"total".padEnd(14)} ${read} documents, ${comparisons} comparisons, ${differences} differences`
);
for (const line of shown) console.log(`----\n${line}`);

let failed = differences > 0;
if (settings.phase !== "patches") {
  // The bound rewrites the constructs the patched engine already holds, so it is installed only
  // now, after every document has been read without it. Each sentinel is a document the bound
  // must read differently, one shape of chain per way of writing one, so a wrap that reached no
  // construct, or one that reads a line's depth from the wrong place, cannot pass unnoticed.
  const sentinels = [
    ["a chain of list markers on one line", `${"- ".repeat(101)}x\n`],
    ["a chain of quote markers on one line", `${"> ".repeat(101)}x\n`],
    ["a list nested one level per line", `${nestedByIndentation(51)}tail\n`],
    ["a chain of quote markers in a list item", `- ${"> ".repeat(101)}x\n`],
  ] as const;
  const beforeBound = sentinels.map(([, body]) => newReadings[0].html(body));
  boundBlockNesting();
  for (const [index, [what, body]] of sentinels.entries()) {
    if (newReadings[0].html(body) !== beforeBound[index]) continue;
    console.log(`\nthe bound left ${what} as it was: it reached no construct there`);
    failed = true;
  }

  const bound = Date.now();
  let boundRead = 0;
  let boundComparisons = 0;
  const changed: Document[] = [];
  for (const { label, body } of documents(settings)) {
    let answers = "";
    for (const reading of newReadings) {
      for (const key of ["html", "tree"] as const) {
        answers += `\u0000${answer(reading, key, body)}`;
        boundComparisons++;
      }
    }
    if (Bun.hash(answers) !== unbounded[boundRead]) changed.push({ label, body });
    boundRead++;
  }

  console.log(`\nbounded against unbounded, ${((Date.now() - bound) / 1000).toFixed(0)}s`);
  console.log(
    `  ${boundRead} documents, ${boundComparisons} comparisons, ` +
      `${changed.length} documents read differently`
  );
  if (changed.length > 0) {
    const verdicts = refusedByGo(changed, settings.keep);
    const stored = changed.filter(({ label }) => (verdicts.get(label)?.parse ?? "") === "");
    const written = changed.filter(({ label }) => (verdicts.get(label)?.write ?? "") === "");
    console.log(`  pmdoc.Parse refuses ${changed.length - stored.length} of ${changed.length}`);
    console.log(
      `  pmdoc.ParseForWrite refuses ${changed.length - written.length} of ${changed.length}`
    );
    const first = changed[0];
    console.log(`  the first of them, ${first.label}: ${verdicts.get(first.label)?.parse}`);
    for (const { label, body } of stored.slice(0, 10)) {
      console.log(
        `----\n${label} reads differently and pmdoc stores it\n  in: ${JSON.stringify(body.slice(0, 300))}`
      );
    }
    failed ||= stored.length > 0 || written.length > 0;
  }
}

console.log(`\n${failed ? "FAIL" : "ok"} in ${((Date.now() - started) / 1000).toFixed(0)}s`);
process.exit(failed ? 1 : 0);
