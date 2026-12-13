#!/usr/bin/env bun
/**
 * The old-against-new fuzz for this package's markdown engine: the ten patched dependencies and
 * the block-nesting bound, each read against the unpatched packages as the oracle.
 *
 *   cd packages/proof-editor && bun run parity-fuzz
 *
 * What it compares, over every document it generates and every document it reads:
 *
 * - **The ten patches** (`patches/micromark@4.0.2.patch`,
 *   `patches/micromark-core-commonmark@2.0.3.patch`,
 *   `patches/micromark-util-subtokenize@2.1.0.patch`,
 *   `patches/micromark-extension-gfm-autolink-literal@2.1.0.patch`,
 *   `patches/micromark-extension-gfm-table@2.1.1.patch`,
 *   `patches/micromark-extension-gfm-footnote@2.1.0.patch`,
 *   `patches/mdast-util-from-markdown@2.0.3.patch`,
 *   `patches/mdast-util-gfm-autolink-literal@2.0.1.patch`,
 *   `patches/mdast-util-find-and-replace@3.0.2.patch`,
 *   `patches/remark-inline-links@7.0.0.patch`), which claim the same output in less time.
 *   The HTML micromark writes, the events it tokenizes (each one's kind, type, start and end),
 *   the mdast tree mdast-util-from-markdown builds, positions included, and that tree as
 *   remark-inline-links leaves it must be identical to the unpatched packages', in plain, GFM
 *   and GFM + typed-block parses. Any difference is a defect in a patch. The GFM + typed-block
 *   parse sets the strict read's caps on nested marks (`strictCap` and `strictAttentionCap`) and
 *   an element count that never stops the parse (`strictElementCount`); the oracle has no hunk
 *   that reads them, so marks nested within those caps must produce the same events and tree,
 *   and the count must change neither, while some patched hunk calls it.
 * - **The bound** (../src/block-nesting.ts). The bound is the one change here that may alter a
 *   reading, and only for a document the document service refuses: a list or quote opener
 *   standing past `maxBlockNesting` reads as the text it is. So the patched engine reads every
 *   document twice, once before `boundBlockNesting()` and once after, and every document whose
 *   reading changed is put to the service's own read: the engine's strict read with a write's
 *   element budget and pmdoc's block schema, the read `pmdoc.Parse` and `pmdoc.ParseForWrite`
 *   make of caller markdown, must refuse it; that read runs in this process, so the run needs no
 *   Go. Any other document the bound changed fails the run.
 *
 * The oracle is installed under `$TMPDIR`, at the versions this workspace resolves, and the
 * workspace's own `node_modules` is never written to. The run asserts that the oracle's sources
 * carry none of the ten patches and that the workspace's carry all ten, so a comparison of a
 * patched tree against itself cannot pass unnoticed, and that the bound, once installed, does
 * change the reading of a chain past it, so a wrap that reached no construct cannot pass either.
 *
 * The alphabet follows
 * docs/solutions/integration-patterns/replacing-a-micromark-construct-fuzzes-old-against-new-with-every-construct-its-lines-meet-pr2403.md:
 * every construct the rewritten lines meet, at several prefixes inside list items and quotes.
 *
 * Flags: `--documents <n>` how many documents each of the mixed and inline families generates
 * (default 52,000),
 * `--deep <n>` how many the deep family generates (default 8,000), `--lazy <n>` how many the
 * lazy family generates (default 12,000), `--seed <n>` the first seed,
 * `--oracle <dir>` where the unpatched packages live, `--phase patches|all` to stop after the
 * patch comparison (`patches` leaves the bound uninstalled, for a run against a mutated
 * dependency tree).
 */

import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import type { Extension } from "micromark-util-types";
import { boundBlockNesting } from "../src/block-nesting.js";
import { recordExtensionContentStarts } from "../src/container-content-starts.js";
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
  };
}

const packages = [
  {
    name: "micromark",
    sources: [
      { file: "lib/initialize/document.js", marker: "lazyScanFrom" },
      { file: "lib/initialize/document.js", marker: "elementCount" },
      { file: "lib/initialize/text.js", marker: "elementCount" },
      { file: "lib/initialize/text.js", marker: "elementGuard" },
      { file: "lib/create-tokenizer.js", marker: "lastFinishedChunks" },
    ],
  },
  {
    name: "micromark-util-subtokenize",
    sources: [{ file: "index.js", marker: "events.left = eventsArray" }],
  },
  {
    name: "micromark-core-commonmark",
    sources: [
      { file: "lib/label-end.js", marker: "_labelEndSeen" },
      { file: "lib/label-end.js", marker: "_resourceTitleFailed" },
      { file: "lib/attention.js", marker: "noOpenerBelow" },
      { file: "lib/list.js", marker: "markdownLineEnding" },
      { file: "lib/list.js", marker: "elementCount" },
      { file: "lib/hard-break-escape.js", marker: "elementCount" },
      { file: "lib/attention.js", marker: "inlineSourceFact" },
      { file: "lib/code-text.js", marker: "inlineSourceFact" },
      { file: "lib/label-end.js", marker: "inlineSourceFact" },
      { file: "lib/label-end.js", marker: "constructs.elementGuard" },
      { file: "lib/attention.js", marker: "elementGuardMatch" },
      { file: "lib/html-text.js", marker: "inlineSourceFact" },
      { file: "lib/html-text.js", marker: "unclosedFrom" },
      { file: "lib/autolink.js", marker: "inlineSourceFact" },
      { file: "lib/label-start-image.js", marker: "inlineSourceFact" },
      { file: "lib/thematic-break.js", marker: "stopsInChunk" },
    ],
  },
  {
    name: "micromark-extension-gfm-autolink-literal",
    sources: [
      { file: "lib/syntax.js", marker: "_gfmAutolinkTrailFailed" },
      { file: "lib/syntax.js", marker: "_gfmAutolinkDomainFailed" },
      { file: "lib/syntax.js", marker: "unbalancedWalks" },
      { file: "lib/syntax.js", marker: "previousEmailAhead" },
    ],
  },
  {
    name: "micromark-extension-gfm-table",
    sources: [
      { file: "lib/edit-map.js", marker: "this.changes" },
      { file: "lib/syntax.js", marker: "elementCount" },
      { file: "lib/syntax.js", marker: "'tableHead'" },
    ],
  },
  {
    name: "micromark-extension-gfm-footnote",
    sources: [
      { file: "lib/syntax.js", marker: "_gfmFootnoteCallStop" },
      { file: "lib/syntax.js", marker: "definedFootnotes" },
    ],
  },
  {
    name: "micromark-extension-gfm-strikethrough",
    sources: [
      { file: "lib/syntax.js", marker: "inlineSourceFact" },
      { file: "lib/syntax.js", marker: "noOpenerBelow" },
      { file: "lib/syntax.js", marker: "strikethroughResolvedSpan" },
    ],
  },
  {
    name: "mdast-util-gfm-autolink-literal",
    sources: [
      { file: "lib/index.js", marker: "value.indexOf('@', this.lastIndex)" },
      { file: "lib/index.js", marker: "urlStart" },
    ],
  },
  {
    name: "mdast-util-from-markdown",
    sources: [
      { file: "lib/index.js", marker: "function prepareList(events, start, length, insertions)" },
      { file: "lib/index.js", marker: "inlineNestingCap" },
    ],
  },
  {
    name: "mdast-util-to-markdown",
    sources: [{ file: "lib/util/safe.js", marker: "position in infos" }],
  },
  {
    name: "mdast-util-find-and-replace",
    sources: [
      { file: "lib/index.js", marker: "function placeOf(siblings, node)" },
      { file: "lib/index.js", marker: "parent.children.push(nodes[i])" },
    ],
  },
  {
    name: "remark-inline-links",
    sources: [{ file: "lib/index.js", marker: "function inline(parent)" }],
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
  const micromark = resolve("micromark", fromMarkdown);
  resolve("micromark-util-subtokenize", micromark);
  resolve("micromark-core-commonmark", from);
  const remarkGfm = resolve("remark-gfm", from);
  const gfm = resolve("micromark-extension-gfm", remarkGfm);
  resolve("micromark-extension-gfm-autolink-literal", gfm);
  resolve("micromark-extension-gfm-table", gfm);
  resolve("micromark-extension-gfm-footnote", gfm);
  resolve("micromark-extension-gfm-strikethrough", gfm);
  const mdastGfm = resolve("mdast-util-gfm", remarkGfm);
  // GFM's email and URL literals are found again in the tree, by these two. The oracle takes
  // the workspace's versions of them too: an install left to choose takes newer ones, which read
  // `dispatch://person/john.doe@example.com` otherwise, and that difference is no patch's.
  const autolinkLiteral = resolve("mdast-util-gfm-autolink-literal", mdastGfm);
  resolve("mdast-util-find-and-replace", autolinkLiteral);
  resolve("remark-inline-links", from);
  resolve("mdast-util-to-markdown", from);
  return at;
}

function patchState(at: Tree): Record<string, boolean> {
  const state: Record<string, boolean> = {};
  for (const { name, sources } of packages) {
    state[name] = sources.every(({ file, marker }) =>
      readFileSync(join(at[name], file), "utf8").includes(marker)
    );
  }
  return state;
}

/**
 * Installs the unpatched packages under `$TMPDIR`, at the versions the workspace resolves, and
 * answers where they stand. A tree already there at those versions is kept.
 */
function installOracle(directory: string, at: Tree): Tree {
  const dependencies: Record<string, string> = {};
  for (const name of Object.keys(at)) {
    dependencies[name] = JSON.parse(readFileSync(join(at[name], "package.json"), "utf8")).version;
  }
  // The point of this tree: the same versions as the workspace resolves, none of them patched.
  const manifest = `${JSON.stringify(
    { name: "proof-editor-parity-oracle", private: true, dependencies, overrides: dependencies },
    null,
    2
  )}\n`;
  mkdirSync(directory, { recursive: true });
  const manifestPath = join(directory, "package.json");
  const installed = join(directory, "node_modules");
  const current = existsSync(manifestPath) ? readFileSync(manifestPath, "utf8") : "";
  if (!existsSync(installed) || current !== manifest) {
    writeFileSync(manifestPath, manifest);
    const install = Bun.spawnSync(["bun", "install", "--no-summary"], {
      cwd: directory,
      stdout: "inherit",
      stderr: "inherit",
    });
    if (install.exitCode !== 0) throw new Error(`bun install in ${directory} failed`);
  }
  return locate(directory);
}

interface Engine {
  micromark: (value: string, options: unknown) => string;
  /** The events micromark tokenizes, after its postprocess, one line of kind, type and points. */
  events: (value: string, options: unknown) => string;
  fromMarkdown: (value: string, options: unknown) => unknown;
  gfm: unknown;
  gfmHtml: unknown;
  /** GFM's mdast extensions, one fresh set per reading: they hold state while a tree is built. */
  gfmFromMarkdown: () => unknown[];
  /** remark-inline-links' transform, which writes definitions and references out of a tree. */
  inlineLinks: (tree: unknown) => void;
}

async function load(at: Tree): Promise<Engine> {
  // Dynamic, because the specifier is the point: each package is loaded twice, once
  // from this workspace and once from the unpatched tree under `$TMPDIR`, and neither path is
  // known until the trees are located. A static import would load one of them twice.
  const { micromark } = await import(join(at.micromark, "index.js"));
  const { parse } = await import(join(at.micromark, "lib", "parse.js"));
  const { postprocess } = await import(join(at.micromark, "lib", "postprocess.js"));
  const { preprocess } = await import(join(at.micromark, "lib", "preprocess.js"));
  const point = (at: { line: number; column: number; offset: number }) =>
    `${at.line}:${at.column}:${at.offset}`;
  const { fromMarkdown } = await import(join(at["mdast-util-from-markdown"], "index.js"));
  const { gfm, gfmHtml } = await import(join(at["micromark-extension-gfm"], "index.js"));
  const { gfmFromMarkdown } = await import(join(at["mdast-util-gfm"], "index.js"));
  const { default: remarkInlineLinks } = await import(join(at["remark-inline-links"], "index.js"));
  return {
    micromark,
    events: (value, options) =>
      (
        postprocess(
          parse(options)
            .document()
            .write(preprocess()(value, undefined, true))
        ) as [
          string,
          {
            type: string;
            start: { line: number; column: number; offset: number };
            end: { line: number; column: number; offset: number };
          },
        ][]
      )
        .map(([kind, token]) => `${kind} ${token.type} ${point(token.start)} ${point(token.end)}`)
        .join("\n"),
    fromMarkdown,
    gfm: gfm(),
    gfmHtml: gfmHtml(),
    gfmFromMarkdown,
    inlineLinks: remarkInlineLinks(),
  };
}

/**
 * The hooks a strict read's parse sets: the caps on nested marks, `INLINE_NESTING_CAP` and the
 * attention hook in ../src/server-checks.ts, and the element count of ../src/element-stop.ts,
 * here one that counts and never stops the parse, whose modules load the editor's schema and so
 * stay out of this script.
 */
const strictCap = {
  inlineNestingCap: { depth: 101, tokens: { emphasis: true, strong: true, strikethrough: true } },
};
const strictAttentionCap = { attentionNestingCap: { null: [101] } };
let elementsCounted = 0;
const strictElementCount = {
  elementCount: {
    null: [
      () => {
        elementsCounted += 1;
      },
    ],
  },
  elementGuard: {
    null: [
      () => {
        elementsCounted += 1;
      },
    ],
  },
  elementGuardMatch: {
    null: [
      () => {
        elementsCounted += 1;
      },
    ],
  },
};

/** One way of reading a document: a named parser configuration, run against both trees. */
interface Reading {
  name: string;
  html: (body: string) => string;
  events: (body: string) => string;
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
    events: (body) => engine.events(body, { extensions }),
    tree: (body) => {
      const tree = engine.fromMarkdown(body, { extensions, mdastExtensions });
      const built = JSON.stringify(tree);
      engine.inlineLinks(tree);
      return `${built}\u0001${JSON.stringify(tree)}`;
    },
  });
  return [
    one("plain", [], [], []),
    one("gfm", [engine.gfm], engine.gfmFromMarkdown(), [engine.gfmHtml]),
    one(
      "gfm+typed",
      [engine.gfm, directiveContainerSyntax, strictAttentionCap, strictElementCount],
      [...engine.gfmFromMarkdown(), strictCap],
      [engine.gfmHtml]
    ),
  ];
}

function answer(reading: Reading, key: "html" | "events" | "tree", body: string): string {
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

/**
 * The title scanner's three closing markers and escapes, and attention's two markers, flanking
 * characters and run lengths. Short random pieces put them beside one another inside one text
 * tokenizer, including repeated failed title attempts and closers that failed before a match
 * rewrote events below them.
 */
const inlinePieces = [
  "*",
  "_",
  "**",
  "__",
  "***",
  "___",
  "a",
  " ",
  "  ",
  "\t",
  ")",
  "(",
  "[",
  "]",
  "![",
  '"',
  "'",
  "\\",
  "\\\\",
  "\n",
  "\r\n",
  "x",
  "!",
  "`",
  "``",
  "<",
  ">",
  "[a](x (",
  "](",
  '[a](u "',
  "[a](u '",
  "[a](u (",
  "t) ",
  '" ',
  "' ",
  ")_",
  "_)",
  "*a*",
  "_a_",
  "~",
  "~~",
  "&amp;",
  "<u>",
  "[a]: /u\n\n",
  "www.a.co",
  "https://a.b/c",
  "a.b@c.de",
  "dispatch://person/a.b@c.de",
] as const;

function inlineDocument(seed: number): string {
  const next = random(seed);
  const count = 1 + Math.floor(next() * (next() < 0.1 ? 120 : 30));
  let text = pick(next, ["", ")_", ")*", "[a](x ("]).repeat(2 + Math.floor(next() * 12));
  for (let index = 0; index < count; index++) text += pick(next, inlinePieces);
  return text;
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

/** Text nested `depth` marks deep as the inline bound counts them: strong, emphasis and
 *  strikethrough in turn, a link halfway down, and innermost a code span beside an image. */
function mixedNesting(depth: number): string {
  const delimiters = ["**", "_", "~~", "*"];
  const levels = depth - 1;
  let inner = "`code` ![a b](i)";
  for (let level = levels - 1; level >= 0; level--) {
    if (level === Math.floor(levels / 2)) {
      inner = `[w${level} ${inner} w${level}](u${level})`;
    } else {
      const delimiter = delimiters[level % delimiters.length];
      inner = `${delimiter}w${level} ${inner} w${level}${delimiter}`;
    }
  }
  return inner;
}

/** The superlinear shapes of sjawhar/legion#2519, each small enough for the unpatched packages. */
function heavyShapes(): [string, string][] {
  const definitions = "[a]: /u\n[^1]: note\n\n";
  const shapes: [string, string][] = [
    ["lazy-quote", `> x\n${"x\n".repeat(1000)}`],
    ["lazy-item", `- x\n${"x\n".repeat(1000)}`],
    ["lazy-quote-blank", `> x\n${"x\n\n".repeat(400)}`],
    ["brackets", "[".repeat(1000) + "]".repeat(1000)],
    ["brackets-images", "![".repeat(700) + "](".repeat(300) + "]".repeat(700)],
    ["brackets-calls", "[a]".repeat(400) + "[^1]".repeat(400)],
    ["titles-to-end", "[a](x (".repeat(300)],
    ["titles-closed", `${"[a](x (".repeat(300)} [b](u) now.`],
    ["titles-closed-spaces", `${"[a](x (".repeat(300)})${" ".repeat(300)}. [b](u) now.`],
    ["titles-escaped", "[a](x (\\)".repeat(300)],
    ["titles-quotes", '[a](x "'.repeat(300)],
    ["titles-apostrophes", "[a](x '".repeat(300)],
    ["attention-pairs", ")_".repeat(1000)],
    ["attention-pairs-star", ")*".repeat(1000)],
    ["attention-mixed", ")***a_**".repeat(300)],
    ["url-brackets", `https://a.b/c${"]".repeat(1000)}`],
    ["url-stars", `https://a.b/c${")*".repeat(1000)}`],
    ["reference-underscores", `dispatch://CORE-1${")_".repeat(1000)} a.b@c.de`],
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
    ["quoted-declarations", `${"> <!a\n".repeat(1000)}\nb>`],
    ["url-closing-run", `https://github.com/owner/repository/pull/3${")".repeat(1000)}x`],
    ["url-closing-run-mixed", `https://a.b/c${")]*".repeat(300)}x`],
    [
      "table-padded-rows",
      `| ${Array(40).fill("x").join(" | ")} |\n| ${Array(40).fill("---").join(" | ")} |\n${`| x ${"|  ".repeat(39)}|\n`.repeat(20)}`,
    ],
    ["email-no-delimiter", "a_".repeat(3000)],
    ["email-after-plain-run", `${"a_".repeat(300)} a@b.co`],
    ["email-before-plain-run", `a@b.co ${"a_".repeat(300)}`],
    ["indented-code-after-item", `- x\n\n${"    code\n".repeat(400)}`],
    // Runs of markers whose marks nest inside one another, each pair of runs resolved in one
    // splice by the attention patch, at most 101 deep, the cap of the GFM + typed-block parse; and
    // every depth up to the inline bound, mixed with links, a code span and an image.
    ["nested-odd", `${"*".repeat(201)}x${"*".repeat(201)}`],
    ["nested-uneven", `${"*".repeat(250)}x${"*".repeat(150)}y${"*".repeat(100)}`],
    [
      "nested-uneven-closer",
      `${"*".repeat(100)}x${"*".repeat(150)}y${"*".repeat(50)}z${"*".repeat(250)}`,
    ],
    ["nested-both-ways", `${"*".repeat(100)}a${"*".repeat(200)}b${"*".repeat(100)}`],
    ["nested-underscores", `${"_".repeat(200)}x${"_".repeat(200)}`],
    ["nested-lines", `${"**".repeat(100)}x\ny  \nz${"**".repeat(100)}`],
    ...Array.from({ length: 100 }, (_, index): [string, string] => [
      `nested-marks-${index + 1}`,
      `${mixedNesting(index + 1)}\n`,
    ]),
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
    yield { label: `inline#${seed}`, body: inlineDocument(seed + 3_000_000) };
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

/**
 * The document service's answer to each document: its refusal, or "" where it stores the
 * document. The service reads caller markdown through the engine's strict read with a write's
 * element budget (`readMarkdown` in packages/envoy/internal/dispatch/pmdoc/engine_read.go), here
 * through the engine host itself with pmdoc's block schema. The host loads the editor's schema,
 * and with it the bound (`boundBlockNesting` in ../src/lib-remark-directive-plugin.ts), so a
 * static import would install the bound before the reads without it: it is imported only once
 * the bound is installed. A throw of the engine that is no refusal is a defect, answered as
 * `error:` and its message, which also fails the run.
 */
async function serviceAnswers(changed: Document[]): Promise<Map<string, string>> {
  const { createEngineHost } = await import("../src/engine-host.js");
  const host = createEngineHost(
    JSON.parse(readFileSync(join(pmdoc, "schema", "blocks.json"), "utf8"))
  );
  await host.ready;
  const policy = {
    softBreaks: "space",
    rawHtml: "refuse",
    typedBlocks: "strict",
    mintIds: false,
    // MaxDocumentElements in packages/envoy/internal/dispatch/pmdoc/elements.go: one write's.
    elements: { remaining: 65_536, server: 0, limit: 65_536, nodes: 0, padding: 10_000 },
  } as const;
  const answers = new Map<string, string>();
  for (const { label, body } of changed) {
    const answer = host.call({ op: "read", markdown: body, policy });
    if ("refusal" in answer) answers.set(label, answer.refusal.message);
    else if ("error" in answer) answers.set(label, `error: ${answer.error.message}`);
    else answers.set(label, "");
  }
  return answers;
}

interface Family {
  read: number;
  differences: number;
}

const settings = options();
const patchedAt = locate(packageDirectory);
const oracleAt = installOracle(settings.oracle, patchedAt);
const patched = patchState(patchedAt);
const unpatched = patchState(oracleAt);
for (const { name } of packages) {
  if (!patched[name]) throw new Error(`${name} in this workspace carries no patch`);
  if (unpatched[name]) throw new Error(`${name} in the oracle carries its patch`);
}
console.log(`patched: ${dirname(dirname(patchedAt.micromark))}`);
console.log(`oracle:  ${dirname(dirname(oracleAt.micromark))}`);
for (const { name } of packages) {
  const version = JSON.parse(readFileSync(join(patchedAt[name], "package.json"), "utf8")).version;
  console.log(`  ${name}@${version}`);
}

const oldReadings = readings(await load(oracleAt));
// The patched readings record where each container's lines start their content: importing the
// recorder wrapped this workspace's own quotes and lists, and here it wraps the footnote
// definition of the patched GFM extension, so the comparison holds the recorder to changing no
// HTML, no tree and no position (../src/container-content-starts.ts).
const patchedEngine = await load(patchedAt);
recordExtensionContentStarts([patchedEngine.gfm as Extension]);
const newReadings = readings(patchedEngine);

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
    for (const key of ["html", "events", "tree"] as const) {
      const mine = answer(reading, key, body);
      const theirs = answer(oldReadings[index], key, body);
      // The bound's pass below reads the HTML and the tree, so the record it compares with holds
      // those two alone.
      if (key !== "events") answers += `\u0000${mine}`;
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

console.log(`\npatched against unpatched, ${((Date.now() - started) / 1000).toFixed(0)}s`);
for (const [name, group] of [...counts].sort()) {
  console.log(`  ${name.padEnd(14)} ${group.read} documents, ${group.differences} differences`);
}
console.log(
  `  ${"total".padEnd(14)} ${read} documents, ${comparisons} comparisons, ${differences} differences`
);
for (const line of shown) console.log(`----\n${line}`);

let failed = differences > 0;
if (elementsCounted === 0) {
  console.log("\nno patched hunk called the element count's hook: it counted nothing");
  failed = true;
}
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
    const answers = await serviceAnswers(changed);
    const stored = changed.filter(({ label }) => (answers.get(label) ?? "") === "");
    const broken = changed.filter(({ label }) => (answers.get(label) ?? "").startsWith("error:"));
    console.log(
      `  the service's strict read refuses ${changed.length - stored.length - broken.length} of ${changed.length}`
    );
    const first = changed[0];
    console.log(`  the first of them, ${first.label}: ${answers.get(first.label)}`);
    for (const { label, body } of stored.slice(0, 10)) {
      console.log(
        `----\n${label} reads differently and the service stores it\n  in: ${JSON.stringify(body.slice(0, 300))}`
      );
    }
    for (const { label, body } of broken.slice(0, 10)) {
      console.log(
        `----\n${label} reads differently and the engine fails on it: ${answers.get(label)}\n  in: ${JSON.stringify(body.slice(0, 300))}`
      );
    }
    failed ||= stored.length > 0 || broken.length > 0;
  }
}

console.log(`\n${failed ? "FAIL" : "ok"} in ${((Date.now() - started) / 1000).toFixed(0)}s`);
process.exit(failed ? 1 : 0);
