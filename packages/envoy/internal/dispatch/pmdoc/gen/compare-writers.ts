// compare-writers.ts - every comparison fixture and every input of both first-line HTML grid
// goldens, written by each of this repository's Markdown writers at two checkouts, each writing
// that changed between them classified, and every input and writing read by both readers at both
// checkouts.
//
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> \
//     --live-chromium-base <file> --live-chromium-head <file>
//   bun run gen/compare-writers.ts --base <checkout> --head <checkout> --fixtures <file>
//
// Run it from pmdoc. Each checkout is the root of a git checkout of this repository with its
// dependencies installed (`bun install`); Go must be on PATH. The first form is the complete
// comparison (check c-html-unchanged of LINUX-3568); the second is a bounded one, for a probe or a
// negative control, which can fail but never pass.
//
// Inputs. The head's collection of packages/dispatch/e2e/html-first-line-fixtures.ts
// (collectFixtureInputs), the one the Chromium row writes, in its order: every entry of
// testdata/fixtures.json, the `comparisonFixtures` of testdata/span-escape.json and of
// testdata/html-first-line.json (the controls), then every input of both grid goldens (each
// probe and each row before each of its followers, rows outside R1 included, the tree after
// Enter, its probe and the tree after a second Enter). Each entry is written whole and then each
// of its top-level blocks in a document of its own (fixtureUnits); a unit is one of those
// documents. --fixtures names one file to compare in their place: a list in fixtures.json's shape,
// or an object whose `comparisonFixtures` is one; only each entry's name, pm_json and, where it
// gives one, `want` (a fixed expected tree authored beside the input, below) are read.
// The accepted classes of a value (composite, unclosed, mark span) are those the head's Go golden,
// testdata/html-first-line-grid.json, records for it.
//
// Writers, each at the base checkout's code and at the head's, every distinct unit document once:
//   go              pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, run with
//                   `go test` in the checkout's pmdoc;
//   headless        the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts);
//   live-happy-dom  the Proof editor's live editor (createProofEditor, src/lib.ts) in happy-dom,
//                   each document given to `setDocumentJSON` and written by `getMarkdown`, as the
//                   Chromium row writes it; one editor writes 500 documents, then a fresh one
//                   takes over, and one that throws is replaced;
//   live-chromium   the writings --live-chromium-base and --live-chromium-head name: the
//                   `fixture-writings` file the Chromium row (html-first-line.e2e.ts, row 4)
//                   writes against a build of each commit. Each must hold exactly the
//                   collection's units in order, each with its input's fingerprint
//                   (validateFixtureWritings); the two flags go together. Each file states the
//                   bound, in seconds, its row put on each call into the live editor
//                   (`stallSeconds`), and both must state the same one; a unit the editor did not
//                   finish writing alone within it is `{ stalled: <the bound> }`, which holds no
//                   writing.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
// A checkout without render_blocks_test.go or read_markdown_test.go runs this script's copy, put
// in its pmdoc so that it compiles against that checkout's own pmdoc, and removed again however
// the run ends; a copy the checkout already holds is never removed.
//
// How a writing that changed is classified. The head may change a unit's writing only where a
// textblock of the input opens with an html node and that line, as the writer wrote it at the
// base, opens a block of HTML in one of the base's two readers, read here: Go's (the reader's
// goldmark parse, read_markdown_test.go's htmlBlockLines) or the engine's (the parse list's
// syntax, an html node standing among a container's blocks). Neither the writers' rule nor the
// golden's verdicts decide it. A site is a paragraph or heading whose first child is an html node
// under no mark, of a value holding no line ending; the base writer's writing of the input with
// each site's node replaced by a marker text gives the line and the column it writes the node at
// (the bytes before it on that line being the line's prefix: the quotes, the list item's marker,
// a task item's box, a heading's `#`, a cell's pipe), and the base writing must hold the node's
// value there, after the same prefix. Each such site's line is read in its context: the base
// writing with every other such site's value written as that site's marker, its line count and
// prefixes kept, so that a block of HTML another site's base line leaves open (a raw text block,
// an unclosed comment) neither hides nor decides this one. A task item's box, an ATX marker, a
// table row, a mark or text before the node, or a line whose rest the readers read as no block of
// HTML, leaves the site out. A difference is
//   html-first-line  when at least one site's line opens a block of HTML in either base reader,
//                    and the head's writing is, byte for byte, the base writing with these edits
//                    alone: each such site of a value of an accepted class written as a text node
//                    of its characters, joined with the unmarked text after it, through the base
//                    writer's own text writer (its writing of that edited input), and `[]()`
//                    right before each other such site's node; or, for a live writer whose such
//                    writing is unsafe, the headless engine's in its R1 blocks (below). The
//                    live-chromium writer's edits are taken from the live-happy-dom writer at the
//                    base, so its base writing must be that writer's;
//   other            otherwise: a unit with no such site, an edit anywhere else, a site left as it
//                    was, an edit of another form, an error at one side, which is what the
//                    comparison is there to catch.
//
// A live writer's unsafe R1 base spelling. A live writer's candidate is the bytes the class above
// holds its head writing to: the live-happy-dom writer's base writing of the approved input (the
// unit, or the edited input where a site is of an accepted class), with `[]()` before each kept
// site's node. Where the unit's entry has a fixed expected tree, its `want` (a grid input's is the
// tree the browser golden holds the live editor's writing of it to in R1; a --fixtures entry's is
// the one its file authors; a unit of one top-level block takes that block of it), each base
// reader reads the candidate against it, as Node.Equal compares (Go's FromJSON and Node.Equal,
// read_markdown_test.go's PMDOC_READ_MARKDOWN_WANT; the engine's reading against that tree built
// through its schema). The candidate is unsafe where either reader does not read it as that tree;
// two readers that agree on another tree make it no safer. There the head's writing must be,
// byte for byte, the headless engine's base writing of the same approved input with the same
// shields, a kept node staying an html node. That writing must put each site where the live
// writer does, equal the candidate on every line outside the R1 blocks and before the site on
// each block's first line (a block runs from its site's line to the line a marker put after its
// last inline lands on, and a setext heading's underline), so that every byte outside them stays
// the base's, and be read by both base readers as the expected tree; and both head readers must
// read the head's writing as that tree. Any of these failing is other. A sound candidate, and a
// unit whose entry has no `want`, keep the class above. The head's bytes and readings are never
// the oracle.
//
// A live-chromium unit stalled at both checkouts has no writing to compare: no bytes are compared
// and nothing of it is read, and it is no refusal (it never counts as refused at both). It is
// named as "live writing unobserved at base and head: the live editor's load did not return
// within N s", with how the go and headless writers' writings of it compared at both checkouts,
// and it leaves the comparison incomplete: an input whose live writing is unobserved is an open
// gap, never a pass. A unit stalled at one checkout only fails the comparison, whatever the other
// writing is. The other writers write and compare every unit.
//
// Reader pass. Every corpus file of the head's testdata/corpus and every writing of every unit by
// every writer at both checkouts, each distinct Markdown once, is read by each checkout's Go
// reader (Parse, through read_markdown_test.go's TestReadMarkdown) and its engine (the headless
// engine's parseMarkdown). Each reader must give the same tree at both checkouts, compared as
// Node.Equal compares (only block ids left out; attributes, marks, heading levels and node kinds
// kept), or the same refusal, word for word.
//
// Output. The two commits (each checkout's HEAD; the files compared are its working tree), the
// counts of entries, units, distinct documents, writings and reader inputs, one line per changed
// unit and writer with its class (an `other` one with both writings and why), one line per
// live-chromium unit stalled at one checkout only, a count per writer and class, each reading that
// differs with every case it came from, each live-chromium unit stalled at both checkouts with
// the go and headless comparisons of it, and the verdict. Exit status: 1 for an `other`
// difference, a unit stalled at one checkout only or a reading that differs; 2 for a setup error
// or an input that is missing or invalid, and for an incomplete comparison (--fixtures, no
// Chromium writings, or a unit stalled at both checkouts) that found nothing; 0 only for a
// complete comparison that found nothing but html-first-line edits.
import { createHash } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import type * as Live from "@legion/proof-editor";
import type * as DocumentJSONModule from "@legion/proof-editor/document-json";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import { Window } from "happy-dom";
import type * as Yjs from "yjs";
import { parseScriptArgs } from "./args.ts";

const usage =
  "usage: bun run gen/compare-writers.ts --base <checkout> --head <checkout> (--live-chromium-base <file> --live-chromium-head <file> | --fixtures <file>)";
const { values } = parseScriptArgs(usage, {
  options: {
    base: { type: "string" },
    head: { type: "string" },
    fixtures: { type: "string" },
    "live-chromium-base": { type: "string" },
    "live-chromium-head": { type: "string" },
  },
  allowPositionals: false,
});

/** Ends the run for a setup error or an invalid input. */
function setupError(message: string): never {
  console.error(`compare-writers: ${message}`);
  process.exit(2);
}

/** Runs one setup step, reporting a throw or rejected promise as a setup error, not a difference. */
async function setupStep<T>(context: string, run: () => T | Promise<T>): Promise<T> {
  try {
    return await run();
  } catch (error) {
    setupError(`${context}: ${error instanceof Error ? error.message : String(error)}`);
  }
}

if (values.base === undefined || values.head === undefined) setupError(usage);
const checkouts = { base: resolve(values.base), head: resolve(values.head) };
const chromiumFiles =
  values["live-chromium-base"] === undefined && values["live-chromium-head"] === undefined
    ? undefined
    : values["live-chromium-base"] !== undefined && values["live-chromium-head"] !== undefined
      ? { base: resolve(values["live-chromium-base"]), head: resolve(values["live-chromium-head"]) }
      : setupError(
          "--live-chromium-base and --live-chromium-head go together: each names the Chromium row's writings against one commit"
        );
if (chromiumFiles !== undefined && values.fixtures !== undefined) {
  setupError(
    "--live-chromium-base and --live-chromium-head hold the writings of the whole collection, and --fixtures names a bounded comparison of other entries"
  );
}

type Rendering = { markdown: string } | { error: string };
/** A live-chromium unit the live editor did not finish writing within that many seconds: no
 *  writing. */
type Stalled = { stalled: number };
/** A unit's rendering in a Chromium row's writings. */
type CaptureRendering = Rendering | Stalled;
type Side = "base" | "head";
const sides: readonly Side[] = ["base", "head"];
type Writer = "go" | "headless" | "live-happy-dom" | "live-chromium";
/** The writers in the order origins are numbered by (originCode); live-chromium only with its
 *  files. */
const writerOrder: readonly Writer[] = ["go", "headless", "live-happy-dom", "live-chromium"];
/** A writer this script runs itself. */
type OwnWriter = Exclude<Writer, "live-chromium">;
const ownWriters: readonly OwnWriter[] = ["go", "headless", "live-happy-dom"];
type Class = "html-first-line" | "other";
const classes: readonly Class[] = ["html-first-line", "other"];

const pmdocPath = (checkout: string, ...path: string[]) =>
  join(checkout, "packages", "envoy", "internal", "dispatch", "pmdoc", ...path);

const digest = (text: string) => createHash("sha256").update(text).digest("hex");

const show = (rendering: CaptureRendering) =>
  "stalled" in rendering
    ? `not finished within ${rendering.stalled} s`
    : "error" in rendering
      ? `error ${JSON.stringify(rendering.error)}`
      : JSON.stringify(rendering.markdown);

/** The commit `checkout` stands at, which the result names. */
function commitOf(checkout: string): string {
  const run = Bun.spawnSync(["git", "-C", checkout, "rev-parse", "HEAD"], { stderr: "pipe" });
  if (run.exitCode !== 0) {
    setupError(`git rev-parse HEAD in ${checkout}: ${run.stderr.toString().trim()}`);
  }
  return run.stdout.toString().trim();
}

// The companions in pmdoc that this script runs with `go test`, the way differential.sh runs
// differential_test.go.
const goCompanions = {
  render: "render_blocks_test.go",
  read: "read_markdown_test.go",
} as const;

/**
 * Runs `test` of the companion file in `checkout`'s pmdoc over `input`, handed to it as JSON in
 * the file the first variable names, and answers what it writes to the file the second names; each
 * of `extras` is handed to it the same way, in the file its variable names. A checkout without the
 * companion runs this script's copy, removed again however the run ends.
 */
async function runGoTest<T>(
  checkout: string,
  companion: keyof typeof goCompanions,
  test: string,
  variables: readonly [input: string, output: string],
  input: unknown,
  extras: Record<string, unknown> = {}
): Promise<T> {
  const pmdoc = pmdocPath(checkout);
  const file = goCompanions[companion];
  const target = join(pmdoc, file);
  const scratch = mkdtempSync(join(tmpdir(), "compare-writers-"));
  let copied = false;
  const cleanUp = () => {
    if (copied) {
      copied = false;
      rmSync(target, { force: true });
      console.error(`removed ${target}`);
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  // A signal ends the process without running `finally`, so an interrupted run cleans up here.
  const interrupted = () => {
    cleanUp();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    if (!existsSync(target)) {
      copyFileSync(join(import.meta.dir, "..", file), target);
      copied = true;
      console.error(`copied ${file} to ${target} for this run`);
    }
    const inputPath = join(scratch, "input.json");
    const outputPath = join(scratch, "output.json");
    writeFileSync(inputPath, JSON.stringify(input));
    const extraPaths = Object.fromEntries(
      Object.entries(extras).map(([variable, value]) => {
        const path = join(scratch, `${variable}.json`);
        writeFileSync(path, JSON.stringify(value));
        return [variable, path];
      })
    );
    // -count=1: a cached pass would run no test and write nothing.
    const run = Bun.spawn(["go", "test", "-count=1", "-timeout=60m", "-run", `^${test}$`, "."], {
      cwd: pmdoc,
      env: {
        ...process.env,
        GOFLAGS: "-p=2",
        GOMAXPROCS: "2",
        [variables[0]]: inputPath,
        [variables[1]]: outputPath,
        ...extraPaths,
      },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go test -run '^${test}$' in ${pmdoc} exited ${status}:\n${log}`);
    if (!existsSync(outputPath)) {
      throw new Error(`go test -run '^${test}$' in ${pmdoc} wrote no output:\n${log}`);
    }
    return JSON.parse(readFileSync(outputPath, "utf8")) as T;
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    cleanUp();
  }
}

/** Go's writing of each document, a refusal being that document's rendering. */
async function renderWithGo(checkout: string, documents: DocumentJSON[]): Promise<Rendering[]> {
  const results = await runGoTest<{ markdown: string; error?: string }[]>(
    checkout,
    "render",
    "TestRenderBlocks",
    ["PMDOC_RENDER_BLOCKS_IN", "PMDOC_RENDER_BLOCKS_OUT"],
    documents
  );
  if (results.length !== documents.length) {
    throw new Error(
      `TestRenderBlocks in ${checkout} wrote ${results.length} of ${documents.length} renderings`
    );
  }
  return results.map((result) =>
    result.error === undefined ? { markdown: result.markdown } : { error: result.error }
  );
}

/** Go's reading of one Markdown (read_markdown_test.go's readMarkdown); `equal` and
 *  `wantRefusal` only where a tree was given to compare it with. */
type GoReading = {
  reading?: string;
  refusal?: string;
  htmlLines: number[];
  equal?: boolean;
  wantRefusal?: string;
};

/** Go's reading of each of `inputs`, and, where `wants` gives a tree for one, whether Parse's tree
 *  of it is Node.Equal to that tree (PMDOC_READ_MARKDOWN_WANT). */
async function readWithGo(
  checkout: string,
  inputs: string[],
  wants?: (DocumentJSON | null)[]
): Promise<GoReading[]> {
  const readings = await runGoTest<GoReading[]>(
    checkout,
    "read",
    "TestReadMarkdown",
    ["PMDOC_READ_MARKDOWN_IN", "PMDOC_READ_MARKDOWN_OUT"],
    inputs,
    wants === undefined ? {} : { PMDOC_READ_MARKDOWN_WANT: wants }
  );
  if (readings.length !== inputs.length) {
    throw new Error(
      `TestReadMarkdown in ${checkout} wrote ${readings.length} of ${inputs.length} readings`
    );
  }
  for (const [index, reading] of readings.entries()) {
    const compared =
      (wants?.[index] ?? null) === null ||
      reading.refusal !== undefined ||
      reading.wantRefusal !== undefined ||
      typeof reading.equal === "boolean";
    if (!compared) {
      throw new Error(
        `TestReadMarkdown in ${checkout} read ${JSON.stringify(inputs[index])} and compared it with no tree: its read_markdown_test.go takes no PMDOC_READ_MARKDOWN_WANT`
      );
    }
  }
  return readings;
}

/** Writes each document in turn, a throw being that document's rendering. */
async function renderEach(
  documents: DocumentJSON[],
  write: (doc: DocumentJSON) => string | Promise<string>
): Promise<Rendering[]> {
  const renderings: Rendering[] = [];
  for (const doc of documents) {
    try {
      renderings.push({ markdown: await write(doc) });
    } catch (error) {
      renderings.push({ error: String(error) });
    }
  }
  return renderings;
}

/** The engine's reading of one Markdown: the SHA-256 of its tree with the block ids left out
 *  (canonical), or its refusal. */
type EngineReading = { reading: string } | { refusal: string };

/** A node of the parse list's syntax tree (mdast), as far as this script reads one. */
type SyntaxNode = {
  type: string;
  children?: SyntaxNode[];
  position?: { start: { line: number } };
};

/** The nodes of the syntax tree whose children are blocks: an html node among them is a block of
 *  HTML, where one among a paragraph's, a heading's or a cell's children is inline. */
const BLOCK_PARENTS = new Set([
  "root",
  "blockquote",
  "listItem",
  "footnoteDefinition",
  "containerDirective",
]);

/** How many documents one live editor writes before a fresh one takes over. */
const LIVE_EDITOR_DOCUMENTS = 500;

/**
 * The Proof editor's writers and readers of one checkout. Its modules are imported by a path known
 * only at run time, so the imports cannot be static; the types are the head's. `canonical` is the
 * engine's tree as Node.Equal compares it (html-first-line-fixtures.ts's canonical).
 */
async function checkoutTools(
  checkout: string,
  window: Window,
  canonical: (node: DocumentJSON) => DocumentJSON
) {
  const proofEditor = join(checkout, "packages", "proof-editor");
  const { createHeadlessProof }: typeof Headless = await import(
    join(proofEditor, "src", "lib-headless.ts")
  );
  const { documentFromJSON }: typeof DocumentJSONModule = await import(
    join(proofEditor, "src", "document-json.ts")
  );
  const { createProofEditor }: typeof Live = await import(join(proofEditor, "src", "lib.ts"));
  // The checkout's own Yjs, the one its editor binds: a Y.Doc of another copy fails Yjs's
  // constructor checks. Two checkouts load two copies, so Yjs warns that it "was already
  // imported"; each editor only ever meets its own.
  const { Doc }: typeof Yjs = await import(Bun.resolveSync("yjs", proofEditor));
  // The parse list the engine reads with, for its syntax alone: the checkout's own.
  const { applyParseRemarkPlugins } = (await import(
    join(proofEditor, "src", "remark-plugins.ts")
  )) as {
    applyParseRemarkPlugins(
      processor: unknown,
      options: unknown
    ): { parse(markdown: string): SyntaxNode };
  };
  const { unified } = (await import(Bun.resolveSync("unified", proofEditor))) as {
    unified(): { use(plugin: unknown): unknown };
  };
  const remarkParse = (
    (await import(Bun.resolveSync("remark-parse", proofEditor))) as { default: unknown }
  ).default;
  const blockSchema = JSON.parse(
    readFileSync(pmdocPath(checkout, "schema", "blocks.json"), "utf8")
  );
  const engine = await createHeadlessProof({ blockSchema });
  // As the headless engine's parseMarkdown reads, with its default policies.
  const syntax = applyParseRemarkPlugins(unified().use(remarkParse), {
    rawHtml: "refuse",
    softBreaks: "space",
    typedBlocks: { mode: "strict", blockSchema, getSchema: () => engine.schema },
  });

  type Editor = {
    handle: Live.ProofEditorHandle;
    root: { remove(): void };
    ydoc: InstanceType<typeof Doc>;
  };
  const openEditor = async (): Promise<Editor> => {
    const ydoc = new Doc();
    const root = window.document.createElement("div");
    window.document.body.appendChild(root);
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
      blockSchema,
    });
    return { handle, root, ydoc };
  };
  const closeEditor = async (editor: Editor) => {
    try {
      await editor.handle.destroy();
    } finally {
      editor.root.remove();
      editor.ydoc.destroy();
    }
  };

  return {
    headless: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) =>
        engine.serializeMarkdown(documentFromJSON(engine.schema, doc))
      ),
    live: async (documents: DocumentJSON[]): Promise<Rendering[]> => {
      const renderings: Rendering[] = [];
      let editor: Editor | undefined;
      let used = 0;
      try {
        for (const doc of documents) {
          if (editor === undefined || used === LIVE_EDITOR_DOCUMENTS) {
            if (editor !== undefined) await closeEditor(editor);
            editor = await openEditor();
            used = 0;
          }
          used += 1;
          try {
            editor.handle.setDocumentJSON(doc);
            renderings.push({ markdown: editor.handle.getMarkdown() });
          } catch (error) {
            renderings.push({ error: String(error) });
            // A throw may leave the editor in a state no later document should be written from.
            const thrown = editor;
            editor = undefined;
            await closeEditor(thrown);
          }
        }
      } finally {
        if (editor !== undefined) await closeEditor(editor);
      }
      return renderings;
    },
    read: (markdown: string): EngineReading => {
      try {
        const tree = engine.parseMarkdown(markdown).toJSON() as DocumentJSON;
        return { reading: digest(JSON.stringify(canonical(tree))) };
      } catch (error) {
        return { refusal: error instanceof Error ? error.message : String(error) };
      }
    },
    /** What `read` answers for a Markdown the engine reads as `tree`: the tree built through the
     *  engine's schema, as html-first-line-fixtures.ts's engine builds a row's `want`. */
    readingOf: (tree: DocumentJSON): string =>
      digest(
        JSON.stringify(canonical(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON))
      ),
    /** The number, from 1, of each line a block of HTML starts on in the engine's syntax of
     *  `markdown`; none where that syntax throws. */
    htmlLines: (markdown: string): number[] => {
      const lines: number[] = [];
      const visit = (node: SyntaxNode) => {
        for (const child of node.children ?? []) {
          if (child.type === "html" && BLOCK_PARENTS.has(node.type) && child.position) {
            lines.push(child.position.start.line);
          }
          visit(child);
        }
      };
      try {
        visit(syntax.parse(markdown));
      } catch {
        return [];
      }
      return lines;
    },
  };
}

/** An entry to write whole and block by block. Its `want`, where it has one, is the tree the live
 *  editor's writing of it must read back as: a grid input's, which the browser golden holds that
 *  writing to where it is in R1, or a fixed expected tree a --fixtures file authors beside the
 *  input. */
type Entry = { name: string; pm_json: DocumentJSON; want?: DocumentJSON };
type Collection = {
  inputs: string;
  counts: Record<string, number>;
  fixtures: Entry[];
  grid: Entry[];
};
type Unit = { entry: string; block: number | "whole"; doc: DocumentJSON };
type CaptureFile = {
  inputs: string;
  counts: Record<string, number>;
  stallSeconds: number;
  writings: {
    entry: string;
    block: number | "whole";
    input: string;
    rendering: CaptureRendering;
  }[];
};
/** The head's packages/dispatch/e2e/html-first-line-fixtures.ts, as far as this script uses it. */
type FixtureModule = {
  collectFixtureInputs(): Collection;
  fixtureUnits(collection: Collection): Iterable<Unit>;
  validateFixtureWritings(file: CaptureFile, collection: Collection): void;
  canonical(node: DocumentJSON): DocumentJSON;
};

/** The entries of the fixture file `path`: a list of them, or an object whose
 *  `comparisonFixtures` is one; each one's `want` kept where the file gives one. */
function readFixtures(path: string): Entry[] {
  const file: Entry[] | { comparisonFixtures?: Entry[] } = JSON.parse(readFileSync(path, "utf8"));
  const entries = Array.isArray(file) ? file : file.comparisonFixtures;
  if (!Array.isArray(entries)) {
    setupError(
      `${path} is neither a list of fixtures nor an object whose comparisonFixtures is one`
    );
  }
  return entries.map(({ name, pm_json, want }) => {
    if (want === undefined) return { name, pm_json };
    if (typeof want !== "object" || want === null || typeof want.type !== "string") {
      setupError(`${path}: the want of ${JSON.stringify(name)} is not a document tree`);
    }
    return { name, pm_json, want };
  });
}

/** A Chromium row's writings, refused unless they hold exactly `collection`'s units, in order,
 *  each with its input's fingerprint and one writing, one error, or the file's bound for a unit
 *  the live editor did not finish writing within it. */
function readCapture(path: string, fixtures: FixtureModule, collection: Collection): CaptureFile {
  let file: CaptureFile;
  try {
    file = JSON.parse(readFileSync(path, "utf8"));
    fixtures.validateFixtureWritings(file, collection);
  } catch (error) {
    setupError(`${path}: ${error instanceof Error ? error.message : String(error)}`);
  }
  if (typeof file.stallSeconds !== "number" || !(file.stallSeconds > 0)) {
    setupError(
      `${path}: the bound ${JSON.stringify(file.stallSeconds)} is not a positive number of seconds`
    );
  }
  for (const [index, { rendering }] of file.writings.entries()) {
    const one =
      "markdown" in rendering
        ? typeof rendering.markdown === "string" &&
          !("error" in rendering) &&
          !("stalled" in rendering)
        : "error" in rendering
          ? typeof rendering.error === "string" && !("stalled" in rendering)
          : rendering.stalled === file.stallSeconds;
    if (!one) {
      setupError(
        `${path}: writing ${index} holds ${JSON.stringify(rendering)}, not one Markdown, one error or the file's bound of ${file.stallSeconds} s`
      );
    }
  }
  return file;
}

// A tree as this script edits a copy of one.
type Tree = {
  type: string;
  attrs?: Record<string, unknown>;
  content?: Tree[];
  marks?: DocumentMarkJSON[];
  text?: string;
};

/** A paragraph or a heading whose first child is an html node under no mark, of a value holding
 *  no line ending: the path to the textblock, and the value. */
type Site = { path: number[]; value: string };

/** Each site of `doc`, in document order. */
function sitesOf(doc: DocumentJSON): Site[] {
  const sites: Site[] = [];
  const visit = (node: DocumentJSON, path: number[]) => {
    if (node.type === "paragraph" || node.type === "heading") {
      const first = node.content?.[0];
      const value = first?.attrs?.value;
      if (
        first?.type === "html" &&
        (first.marks ?? []).length === 0 &&
        typeof value === "string" &&
        value !== "" &&
        !/[\r\n]/.test(value)
      ) {
        sites.push({ path, value });
      }
      return;
    }
    for (const [index, child] of (node.content ?? []).entries()) visit(child, [...path, index]);
  };
  visit(doc, []);
  return sites;
}

const nodeAt = (tree: Tree, path: number[]): Tree =>
  path.reduce((node: Tree, index) => (node.content as Tree[])[index] as Tree, tree);

/** `doc` with the first node of each textblock `replacements` names replaced by a text node of
 *  its `text`, joined with the unmarked text right after it, as the writers join it. */
function withFirstAsText(
  doc: DocumentJSON,
  replacements: { path: number[]; text: string }[]
): DocumentJSON {
  const copy = structuredClone(doc) as Tree;
  for (const { path, text } of replacements) {
    const textblock = nodeAt(copy, path);
    const rest = (textblock.content ?? []).slice(1);
    let joined = text;
    let at = 0;
    for (
      let next = rest[at];
      next?.type === "text" && (next.marks ?? []).length === 0;
      next = rest[at]
    ) {
      joined += next.text ?? "";
      at += 1;
    }
    textblock.content = [{ type: "text", text: joined }, ...rest.slice(at)];
  }
  return copy as DocumentJSON;
}

/** `doc` with a text node of each `text` after the last node of the textblock its `path` names:
 *  a probe of the line that textblock's content ends on. */
function withLastText(
  doc: DocumentJSON,
  additions: { path: number[]; text: string }[]
): DocumentJSON {
  const copy = structuredClone(doc) as Tree;
  for (const { path, text } of additions) {
    const textblock = nodeAt(copy, path);
    textblock.content = [...(textblock.content ?? []), { type: "text", text }];
  }
  return copy as DocumentJSON;
}

/** The text a probe writes in place of site `index`'s node: letters and digits, which no writer
 *  escapes, and nothing a writing otherwise holds. */
const MARKER = "HTMLFIRSTLINESITE";
const marker = (index: number) => `${MARKER}${index}X`;

/** Where the base writer wrote one site: the line (from 0) and the bytes before the node on it. */
type Place = { line: number; prefix: string };

/** Each site's place in `probe`, the writing of the input with site `i`'s node replaced by
 *  `marker(i)`; undefined for a site whose marker the probe does not hold exactly once. */
function placesIn(probe: string, count: number): (Place | undefined)[] {
  return Array.from({ length: count }, (_, index) => {
    const text = marker(index);
    const at = probe.indexOf(text);
    if (at < 0 || probe.includes(text, at + 1)) return undefined;
    const lineStart = probe.lastIndexOf("\n", at - 1) + 1;
    return {
      line: probe.slice(0, at).split("\n").length - 1,
      prefix: probe.slice(lineStart, at),
    };
  });
}

/** Whether `writing` holds `value` at `place`, after the same prefix. */
function holdsAt(writing: string, place: Place, value: string): boolean {
  return writing.split("\n")[place.line]?.startsWith(place.prefix + value) ?? false;
}

/** `writing` with `[]()` inserted right before each place's node. */
function withEmptyLinks(writing: string, places: Place[]): string {
  const lines = writing.split("\n");
  for (const { line, prefix } of places) {
    lines[line] = `${prefix}[]()${(lines[line] as string).slice(prefix.length)}`;
  }
  return lines.join("\n");
}

// ---------------------------------------------------------------------------------------------

const commits = { base: commitOf(checkouts.base), head: commitOf(checkouts.head) };

const fixtureModulePath = join(
  checkouts.head,
  "packages",
  "dispatch",
  "e2e",
  "html-first-line-fixtures.ts"
);
if (!existsSync(fixtureModulePath)) setupError(`the head holds no ${fixtureModulePath}`);
// The head's module, by a path known only at run time: the collection is the head's own.
const fixtures = await setupStep(
  `import the head's fixture module ${fixtureModulePath}`,
  async () => (await import(fixtureModulePath)) as FixtureModule
);

const collection = await setupStep<Collection>("the head's fixture collection", () =>
  values.fixtures === undefined
    ? fixtures.collectFixtureInputs()
    : { inputs: "", counts: {}, fixtures: readFixtures(resolve(values.fixtures)), grid: [] }
);
const units = await setupStep("the head's fixture units", () => [
  ...fixtures.fixtureUnits(collection),
]);
/** Each unit's fixed expected tree, against which both readers read the live writers' candidate,
 *  and where that is unsafe the head's writing (below): its entry's `want`, and for a unit of one
 *  top-level block of that entry, that `want` holding that block alone; undefined for a unit whose
 *  entry has none. */
const unitWants: (DocumentJSON | undefined)[] = [];
{
  const entries = [...collection.fixtures, ...collection.grid];
  let at = -1;
  for (const { entry, block } of units) {
    if (block === "whole") at += 1;
    const source = entries[at];
    if (source?.name !== entry) {
      setupError(
        `the head's fixture units do not follow its collection's entries at ${entry} block ${block}`
      );
    }
    const { want } = source;
    if (want === undefined || block === "whole") {
      unitWants.push(want);
      continue;
    }
    const blocks = want.content ?? [];
    unitWants.push(
      blocks.length === (source.pm_json.content ?? []).length
        ? { ...want, content: [blocks[block]] }
        : undefined
    );
  }
}
const captures =
  chromiumFiles === undefined
    ? undefined
    : {
        base: await setupStep(`the base's Chromium writings ${chromiumFiles.base}`, () =>
          readCapture(chromiumFiles.base, fixtures, collection)
        ),
        head: await setupStep(`the head's Chromium writings ${chromiumFiles.head}`, () =>
          readCapture(chromiumFiles.head, fixtures, collection)
        ),
      };
const writers: readonly Writer[] = captures === undefined ? ownWriters : writerOrder;
const complete = values.fixtures === undefined && captures !== undefined;
if (captures !== undefined && captures.base.stallSeconds !== captures.head.stallSeconds) {
  setupError(
    `the base's Chromium writings were bounded at ${captures.base.stallSeconds} s a call and the head's at ${captures.head.stallSeconds} s: both commits are written under one bound`
  );
}

// The values of an accepted class, as the head's Go golden records them.
const goldenPath = pmdocPath(checkouts.head, "testdata", "html-first-line-grid.json");
if (!existsSync(goldenPath)) setupError(`the head holds no ${goldenPath}`);
const acceptedClass = await setupStep(`read the head's accepted classes from ${goldenPath}`, () => {
  const accepted = new Set<string>();
  const golden = JSON.parse(readFileSync(goldenPath, "utf8")) as {
    values: { html: string; class?: string }[];
  };
  for (const value of golden.values) {
    if (value.class !== undefined) accepted.add(value.html);
  }
  return accepted;
});

// Each distinct unit document once: unit `u` is document `documentOf[u]`.
const documents: DocumentJSON[] = [];
const documentOf: number[] = [];
{
  const seen = new Map<string, number>();
  for (const { doc } of units) {
    const key = digest(JSON.stringify(doc));
    let index = seen.get(key);
    if (index === undefined) {
      index = documents.push(doc) - 1;
      seen.set(key, index);
    }
    documentOf.push(index);
  }
}

// One happy-dom window serves every editor of both checkouts; it is the global one, as
// tests/dom-window.ts installs it, because the editor draws from `globalThis.document`.
const window = new Window();
Object.assign(globalThis, { document: window.document, window });
const tools = {
  base: await setupStep(`the base's editor tools in ${checkouts.base}`, () =>
    checkoutTools(checkouts.base, window, fixtures.canonical)
  ),
  head: await setupStep(`the head's editor tools in ${checkouts.head}`, () =>
    checkoutTools(checkouts.head, window, fixtures.canonical)
  ),
};

/** `writer`'s writing at `side` of `docs`. */
async function writeWith(
  writer: OwnWriter,
  side: Side,
  docs: DocumentJSON[]
): Promise<Rendering[]> {
  switch (writer) {
    case "go":
      return renderWithGo(checkouts[side], docs);
    case "headless":
      return tools[side].headless(docs);
    case "live-happy-dom":
      return tools[side].live(docs);
  }
}

const written = {} as Record<OwnWriter, Record<Side, Rendering[]>>;
try {
  for (const writer of ownWriters) {
    written[writer] = {} as Record<Side, Rendering[]>;
    for (const side of sides) {
      const started = performance.now();
      written[writer][side] = await writeWith(writer, side, documents);
      const seconds = ((performance.now() - started) / 1000).toFixed(1);
      console.error(`${writer} ${side}: ${documents.length} documents in ${seconds} s`);
    }
  }
} catch (error) {
  setupError(error instanceof Error ? error.message : String(error));
}

/** `writer`'s writing at `side` of unit `unit`. */
function renderingOf(writer: Writer, side: Side, unit: number): CaptureRendering {
  if (writer === "live-chromium") {
    if (captures === undefined) throw new Error("no Chromium writings");
    return captures[side].writings[unit].rendering;
  }
  return written[writer][side][documentOf[unit]];
}

// ---------------------------------------------------------------------------------------------
// The reader pass: each distinct Markdown once, with every case it came from (originCode).

const corpusDirectory = pmdocPath(checkouts.head, "testdata", "corpus");
const corpus = readdirSync(corpusDirectory)
  .filter((name) => name.endsWith(".md"))
  .sort();
/** A case a Markdown came from: a corpus file, or a writer's writing of a unit at one side. */
const originCode = (unit: number, writer: Writer, side: Side) =>
  (unit * writerOrder.length + writerOrder.indexOf(writer)) * sides.length + sides.indexOf(side);
const corpusCode = (index: number) => -1 - index;
function originName(code: number): string {
  if (code < 0) return `corpus ${corpus[-1 - code]}`;
  const side = sides[code % sides.length];
  const rest = Math.floor(code / sides.length);
  const writer = writerOrder[rest % writerOrder.length];
  const unit = units[Math.floor(rest / writerOrder.length)];
  return `${writer} ${side} ${unit.entry} block ${unit.block}`;
}

const readerInputs = new Map<string, number>();
const inputs: string[] = [];
const originsOf: number[][] = [];
const note = (markdown: string, code: number) => {
  let index = readerInputs.get(markdown);
  if (index === undefined) {
    index = inputs.push(markdown) - 1;
    readerInputs.set(markdown, index);
    originsOf.push([]);
  }
  originsOf[index].push(code);
};
for (const [index, name] of corpus.entries()) {
  note(readFileSync(join(corpusDirectory, name), "utf8"), corpusCode(index));
}
let readings = corpus.length;
for (const unit of units.keys()) {
  for (const writer of writers) {
    for (const side of sides) {
      const rendering = renderingOf(writer, side, unit);
      if ("markdown" in rendering) {
        note(rendering.markdown, originCode(unit, writer, side));
        readings += 1;
      }
    }
  }
}

let goReadings: Record<Side, GoReading[]>;
try {
  goReadings = {
    base: await readWithGo(checkouts.base, inputs),
    head: await readWithGo(checkouts.head, inputs),
  };
} catch (error) {
  setupError(error instanceof Error ? error.message : String(error));
}
const readerFailures: string[] = [];
const readerMismatches = { go: 0, engine: 0 };
const goText = (reading: GoReading) =>
  reading.refusal === undefined
    ? `tree ${reading.reading}`
    : `refusal ${JSON.stringify(reading.refusal)}`;
const engineText = (reading: EngineReading) =>
  "reading" in reading ? `tree ${reading.reading}` : `refusal ${JSON.stringify(reading.refusal)}`;
{
  const started = performance.now();
  for (const [index, markdown] of inputs.entries()) {
    const differs: string[] = [];
    const go = { base: goText(goReadings.base[index]), head: goText(goReadings.head[index]) };
    if (go.base !== go.head) {
      readerMismatches.go += 1;
      differs.push(`Go's reader: base ${go.base}, head ${go.head}`);
    }
    const engine = {
      base: engineText(tools.base.read(markdown)),
      head: engineText(tools.head.read(markdown)),
    };
    if (engine.base !== engine.head) {
      readerMismatches.engine += 1;
      differs.push(`the engine: base ${engine.base}, head ${engine.head}`);
    }
    if (differs.length > 0) {
      const origins = originsOf[index].map(originName).join("; ");
      readerFailures.push(`${JSON.stringify(markdown)}: ${differs.join("; ")}; from ${origins}`);
    }
  }
  const seconds = ((performance.now() - started) / 1000).toFixed(1);
  console.error(`engine readings: ${inputs.length} inputs at each checkout in ${seconds} s`);
}

// ---------------------------------------------------------------------------------------------
// The writings that changed, classified.

type Difference = { writer: Writer; unit: number; base: Rendering; head: Rendering };
const differences: Difference[] = [];
const refusedAtBoth = Object.fromEntries(writers.map((writer) => [writer, 0])) as Record<
  Writer,
  number
>;
/** The live-chromium units the live editor did not finish writing at both checkouts, and those it
 *  did not finish at one only: no other writer's rendering is ever stalled. */
const stalledAtBoth: number[] = [];
const stalledAtOne: { unit: number; side: Side; base: CaptureRendering; head: CaptureRendering }[] =
  [];
for (const writer of writers) {
  for (const unit of units.keys()) {
    const base = renderingOf(writer, "base", unit);
    const head = renderingOf(writer, "head", unit);
    // A stalled unit has no writing: its bytes are not compared and it is no refusal.
    if ("stalled" in base || "stalled" in head) {
      if ("stalled" in base && "stalled" in head) stalledAtBoth.push(unit);
      else stalledAtOne.push({ unit, side: "stalled" in base ? "base" : "head", base, head });
      continue;
    }
    if (show(base) === show(head)) {
      if ("error" in base) refusedAtBoth[writer] += 1;
      continue;
    }
    differences.push({ writer, unit, base, head });
  }
}

/** The base writer whose writings of edited inputs a writer's edits are taken from. */
const editsFrom = (writer: Writer): OwnWriter =>
  writer === "live-chromium" ? "live-happy-dom" : writer;

const siteCache = new Map<number, Site[]>();
const sitesOfUnit = (unit: number) => {
  let sites = siteCache.get(unit);
  if (sites === undefined) {
    sites = sitesOf(units[unit].doc);
    siteCache.set(unit, sites);
  }
  return sites;
};

/** Writes, at the base, each document `wanted` keys under each own writer, and answers each
 *  writing by writer and key. */
async function writeAtBase(
  wanted: Map<OwnWriter, Map<string, DocumentJSON>>
): Promise<Map<OwnWriter, Map<string, Rendering>>> {
  const out = new Map<OwnWriter, Map<string, Rendering>>();
  for (const [writer, docs] of wanted) {
    const keys = [...docs.keys()];
    const renderings = await writeWith(writer, "base", [...docs.values()]);
    out.set(
      writer,
      new Map(keys.map((key, index): [string, Rendering] => [key, renderings[index]]))
    );
  }
  return out;
}

const wantDoc = (
  wanted: Map<OwnWriter, Map<string, DocumentJSON>>,
  writer: OwnWriter,
  key: string,
  make: () => DocumentJSON
) => {
  let docs = wanted.get(writer);
  if (docs === undefined) {
    docs = new Map();
    wanted.set(writer, docs);
  }
  if (!docs.has(key)) docs.set(key, make());
};

// First: each changed unit's probe, every site's node replaced by its marker.
const probesWanted = new Map<OwnWriter, Map<string, DocumentJSON>>();
for (const { writer, unit, base, head } of differences) {
  const sites = sitesOfUnit(unit);
  if (sites.length === 0 || !("markdown" in base && "markdown" in head)) continue;
  wantDoc(probesWanted, editsFrom(writer), `${documentOf[unit]}`, () =>
    withFirstAsText(
      units[unit].doc,
      sites.map(({ path }, index) => ({ path, text: marker(index) }))
    )
  );
}
let probes: Map<OwnWriter, Map<string, Rendering>>;
try {
  probes = await writeAtBase(probesWanted);
} catch (error) {
  setupError(error instanceof Error ? error.message : String(error));
}

/** `writing` with each of `others` written as its marker in place of its value, after the same
 *  prefix on the same line: every other byte, the line count and each prefix kept. */
function withMarkersAt(
  writing: string,
  others: { index: number; place: Place; value: string }[]
): string {
  const lines = writing.split("\n");
  // Rightmost first, so that two sites on one line, a table row's cells, keep their places.
  const rightmostFirst = [...others].sort(
    (left, right) => right.place.prefix.length - left.place.prefix.length
  );
  for (const { index, place, value } of rightmostFirst) {
    const line = lines[place.line];
    lines[place.line] =
      `${place.prefix}${marker(index)}${line.slice(place.prefix.length + value.length)}`;
  }
  return lines.join("\n");
}

/** Go's readings at the base of the Markdown the reader pass did not read: a site's context. */
const contextReadings = new Map<string, GoReading>();
const engineLineCache = new Map<string, number[]>();
/** The lines, from 1, a block of HTML starts on in `markdown`, a base writing or a site's context,
 *  in Go's reader and in the engine at the base. */
function htmlLinesAtBase(markdown: string): { go: number[]; engine: number[] } {
  const index = readerInputs.get(markdown);
  const go = index === undefined ? contextReadings.get(markdown) : goReadings.base[index];
  if (go === undefined) throw new Error(`no reading of ${JSON.stringify(markdown)} at the base`);
  let engine = engineLineCache.get(markdown);
  if (engine === undefined) {
    engine = tools.base.htmlLines(markdown);
    engineLineCache.set(markdown, engine);
  }
  return { go: go.htmlLines, engine };
}

type Verdict = { kind: Class; detail: string };
/** A site the base writer wrote as it is, where its probe puts it, and its context: the base
 *  writing with every other such site's node written as its marker, so that no other site's base
 *  writing (a raw text or comment block left open) decides whether this site's line opens a block
 *  of HTML. */
type Candidate = { site: Site; index: number; place: Place; context: string };
type Plan = {
  difference: Difference;
  verdict?: Verdict;
  candidates: Candidate[];
  subs: Candidate[];
  keeps: Candidate[];
  key: string;
};

// Then: each site the base writer wrote as it is, in its context.
const plans: Plan[] = [];
const contexts = new Set<string>();
for (const difference of differences) {
  const { writer, unit, base, head } = difference;
  const plan: Plan = { difference, candidates: [], subs: [], keeps: [], key: "" };
  plans.push(plan);
  if (!("markdown" in base && "markdown" in head)) {
    plan.verdict = { kind: "other", detail: "an error at one side, or another error at each" };
    continue;
  }
  if (writer === "live-chromium") {
    const twin = renderingOf("live-happy-dom", "base", unit);
    if (show(twin) !== show(base)) {
      plan.verdict = {
        kind: "other",
        detail: `the live-happy-dom writer, whose writings of the edited input the permitted edits are taken from, writes the base input otherwise: ${show(twin)}`,
      };
      continue;
    }
  }
  const sites = sitesOfUnit(unit);
  if (sites.length === 0) {
    plan.verdict = {
      kind: "other",
      detail: "no textblock of the input opens with a one-line html node",
    };
    continue;
  }
  const probe = probes.get(editsFrom(writer))?.get(`${documentOf[unit]}`);
  if (probe === undefined || !("markdown" in probe)) {
    plan.verdict = {
      kind: "other",
      detail: `the base writer's probe is ${probe === undefined ? "missing" : show(probe)}`,
    };
    continue;
  }
  const places = placesIn(probe.markdown, sites.length);
  const located = sites.flatMap((site, index) => {
    const place = places[index];
    return place !== undefined && holdsAt(base.markdown, place, site.value)
      ? [{ site, index, place, value: site.value }]
      : [];
  });
  plan.candidates = located.map(({ site, index, place }) => ({
    site,
    index,
    place,
    context: withMarkersAt(
      base.markdown,
      located.filter((other) => other.index !== index)
    ),
  }));
  if (plan.candidates.length === 0) {
    plan.verdict = {
      kind: "other",
      detail: "the base writing holds no site's node where the base writer's probe puts it",
    };
    continue;
  }
  for (const { context } of plan.candidates) {
    if (!readerInputs.has(context)) contexts.add(context);
  }
}
try {
  const unread = [...contexts];
  const read = unread.length === 0 ? [] : await readWithGo(checkouts.base, unread);
  for (const [index, context] of unread.entries()) contextReadings.set(context, read[index]);
} catch (error) {
  setupError(error instanceof Error ? error.message : String(error));
}

// Then: which sites' lines open a block of HTML in their context, and the edits the head may
// make there.
const editedWanted = new Map<OwnWriter, Map<string, DocumentJSON>>();
for (const plan of plans) {
  if (plan.verdict !== undefined) continue;
  const { writer, unit } = plan.difference;
  const judged = plan.candidates.map((candidate) => {
    const lines = htmlLinesAtBase(candidate.context);
    const number = candidate.place.line + 1;
    return {
      candidate,
      opens: lines.go.includes(number) || lines.engine.includes(number),
      shown: `line ${number}: Go ${JSON.stringify(lines.go)}, engine ${JSON.stringify(lines.engine)}`,
    };
  });
  const qualifying = judged.filter(({ opens }) => opens).map(({ candidate }) => candidate);
  if (qualifying.length === 0) {
    plan.verdict = {
      kind: "other",
      detail: `no site's line, as the base writes it with every other site's node as its marker, opens a block of HTML in Go's reader or the engine (${judged.map(({ shown }) => shown).join("; ")})`,
    };
    continue;
  }
  plan.subs = qualifying.filter(({ site }) => acceptedClass.has(site.value));
  plan.keeps = qualifying.filter(({ site }) => !acceptedClass.has(site.value));
  plan.key = `${documentOf[unit]}:${plan.subs.map(({ index }) => index).join(",")}:${plan.keeps.map(({ index }) => index).join(",")}`;
  const doc = units[unit].doc;
  const subs = plan.subs.map(({ site }) => ({ path: site.path, text: site.value }));
  if (plan.subs.length > 0) {
    wantDoc(editedWanted, editsFrom(writer), `${plan.key} edited`, () =>
      withFirstAsText(doc, subs)
    );
    wantDoc(editedWanted, editsFrom(writer), `${plan.key} probe`, () =>
      withFirstAsText(
        withFirstAsText(doc, subs),
        plan.keeps.map(({ site, index }) => ({ path: site.path, text: marker(index) }))
      )
    );
  }
  if (editsFrom(writer) === "live-happy-dom" && unitWants[unit] !== undefined) {
    const sites = sitesOfUnit(unit);
    const blocks = [...plan.subs, ...plan.keeps];
    wantDoc(editedWanted, "headless", `${plan.key} edited`, () => withFirstAsText(doc, subs));
    wantDoc(editedWanted, "headless", `${documentOf[unit]} sites`, () =>
      withFirstAsText(
        doc,
        sites.map(({ path }, index) => ({ path, text: marker(index) }))
      )
    );
    wantDoc(editedWanted, "live-happy-dom", `${plan.key} ends`, () =>
      withLastText(
        withFirstAsText(doc, subs),
        blocks.map(({ site }, at) => ({ path: site.path, text: marker(sites.length + at) }))
      )
    );
  }
}
let edited: Map<OwnWriter, Map<string, Rendering>>;
try {
  edited = await writeAtBase(editedWanted);
} catch (error) {
  setupError(error instanceof Error ? error.message : String(error));
}
await window.happyDOM.close();

/** The base writer's writing a plan whose sites qualify holds the head's writing to, before `[]()`
 *  goes before each other site's node: the base writing, or the base writer's writing of the input
 *  with the accepted classes' sites as text; with each other site's place in it. */
function heldWriting(plan: Plan): { writing: string; keeps: Place[] } | Verdict {
  const { writer, base } = plan.difference;
  if (!("markdown" in base)) throw new Error("unreachable: a plan with an error");
  if (plan.subs.length === 0) {
    return { writing: base.markdown, keeps: plan.keeps.map(({ place }) => place) };
  }
  const byKey = edited.get(editsFrom(writer));
  const editedWriting = byKey?.get(`${plan.key} edited`);
  const editedProbe = byKey?.get(`${plan.key} probe`);
  if (
    editedWriting === undefined ||
    !("markdown" in editedWriting) ||
    editedProbe === undefined ||
    !("markdown" in editedProbe)
  ) {
    return {
      kind: "other",
      detail: `the base writer's writing of the input with its sites as text is ${editedWriting === undefined ? "missing" : show(editedWriting)}, of its probe ${editedProbe === undefined ? "missing" : show(editedProbe)}`,
    };
  }
  const writing = editedWriting.markdown;
  const places = placesIn(
    editedProbe.markdown,
    Math.max(-1, ...plan.keeps.map(({ index }) => index)) + 1
  );
  const keeps: Place[] = [];
  for (const { site, index } of plan.keeps) {
    const place = places[index];
    if (place === undefined || !holdsAt(writing, place, site.value)) {
      return {
        kind: "other",
        detail: `the base writer's writing of the input with its sites as text does not hold ${JSON.stringify(site.value)} where its probe puts it`,
      };
    }
    keeps.push(place);
  }
  return { writing, keeps };
}

function editsOf(plan: Plan): string {
  return [
    ...plan.subs.map(({ site, index }) => `${JSON.stringify(site.value)} as text (site ${index})`),
    ...plan.keeps.map(
      ({ site, place }) => `[]() before ${JSON.stringify(site.value)} on line ${place.line + 1}`
    ),
  ].join(", ");
}

/** An R1 block in a writing: its lines, from 0, from its site's line to the line its last inline
 *  ends on, and a setext heading's underline; and the bytes before the site on its first line. */
type Span = { from: number; to: number; prefix: string };

/** Where `headless`, the headless engine's candidate, differs from `live`, the live writer's,
 *  outside the R1 blocks `spans`: on a line no span holds, or before the site on a span's first
 *  line. */
function outsideDifference(live: string, headless: string, spans: Span[]): string | undefined {
  const liveLines = live.split("\n");
  const headlessLines = headless.split("\n");
  if (liveLines.length !== headlessLines.length) {
    return `${headlessLines.length} lines where the live writer writes ${liveLines.length}`;
  }
  for (const [index, line] of liveLines.entries()) {
    const other = headlessLines[index];
    const span = spans.find(({ from, to }) => from <= index && index <= to);
    const kept =
      span === undefined
        ? line === other
        : index !== span.from || (line.startsWith(span.prefix) && other.startsWith(span.prefix));
    if (!kept) {
      return `line ${index + 1}, ${JSON.stringify(other)} where the live writer writes ${JSON.stringify(line)}`;
    }
  }
  return undefined;
}

/** The headless engine's base writing of a live writer's plan's approved input, with `[]()`
 *  before each kept site's node, and the plan's R1 blocks in the live writer's candidate; or why
 *  there is none: the live writer's end-marker probe does not place each block, or the headless
 *  engine places a site elsewhere than the live writer or does not hold a kept node there. */
function headlessCandidate(plan: Plan): { bytes: string; spans: Span[] } | string {
  const { unit } = plan.difference;
  const sites = sitesOfUnit(unit);
  const blocks = [...plan.subs, ...plan.keeps];
  const ends = edited.get("live-happy-dom")?.get(`${plan.key} ends`);
  const lasts =
    ends !== undefined && "markdown" in ends
      ? placesIn(ends.markdown, sites.length + blocks.length)
      : [];
  const spans: Span[] = [];
  for (const [at, { site, place }] of blocks.entries()) {
    const last = lasts[sites.length + at];
    if (last === undefined || last.line < place.line) {
      return `the live writer's base writing of the approved input with a marker after the last inline of each R1 block is ${ends === undefined ? "missing" : show(ends)}, which does not hold each marker once on or after its site's line`;
    }
    const heading = nodeAt(units[unit].doc as Tree, site.path).type === "heading";
    spans.push({ from: place.line, to: last.line + (heading ? 1 : 0), prefix: place.prefix });
  }
  const byKey = edited.get("headless");
  const writing = byKey?.get(`${plan.key} edited`);
  const probe = byKey?.get(`${documentOf[unit]} sites`);
  if (
    writing === undefined ||
    !("markdown" in writing) ||
    probe === undefined ||
    !("markdown" in probe)
  ) {
    return `the headless engine's base writing of the approved input is ${writing === undefined ? "missing" : show(writing)}, of its probe ${probe === undefined ? "missing" : show(probe)}`;
  }
  const places = placesIn(probe.markdown, sites.length);
  for (const { site, index, place } of blocks) {
    const there = places[index];
    if (there?.line !== place.line || there.prefix !== place.prefix) {
      return `the headless engine's probe puts site ${index} (${JSON.stringify(site.value)}) ${there === undefined ? "nowhere once" : `on line ${there.line + 1} after ${JSON.stringify(there.prefix)}`}, the live writer's on line ${place.line + 1} after ${JSON.stringify(place.prefix)}`;
    }
  }
  const lost = plan.keeps.find(({ site, place }) => !holdsAt(writing.markdown, place, site.value));
  if (lost !== undefined) {
    return `the headless engine's base writing of the approved input does not hold ${JSON.stringify(lost.site.value)} where its probe puts it`;
  }
  return {
    bytes: withEmptyLinks(
      writing.markdown,
      plan.keeps.map(({ place }) => place)
    ),
    spans,
  };
}

/** How each reader of `side` misreads each pair's Markdown against the pair's expected tree,
 *  compared as Node.Equal compares (Go's FromJSON and Node.Equal; the engine's reading against the
 *  tree built through its schema): nothing for a pair both readers read as that tree. */
async function misreadings(
  side: Side,
  pairs: { markdown: string; want: DocumentJSON }[]
): Promise<string[][]> {
  if (pairs.length === 0) return [];
  const go = await readWithGo(
    checkouts[side],
    pairs.map(({ markdown }) => markdown),
    pairs.map(({ want }) => want)
  );
  const wanted = new Map<string, string>();
  return pairs.map(({ markdown, want }, index) => {
    const { refusal, equal, wantRefusal } = go[index];
    if (wantRefusal !== undefined) {
      throw new Error(`Go's FromJSON at the ${side} refuses an expected tree: ${wantRefusal}`);
    }
    const key = digest(JSON.stringify(want));
    const reading = wanted.get(key) ?? tools[side].readingOf(want);
    wanted.set(key, reading);
    const engine = tools[side].read(markdown);
    const misread: string[] = [];
    if (refusal !== undefined) misread.push(`Go's reader refuses it (${refusal})`);
    else if (equal !== true) misread.push("Go's reader reads another tree than the expected one");
    if ("refusal" in engine) misread.push(`the engine refuses it (${engine.refusal})`);
    else if (engine.reading !== reading) {
      misread.push("the engine reads another tree than the expected one");
    }
    return misread;
  });
}

// Then: the live writers' plans whose unit has a fixed expected tree (unitWants). Each one's
// candidate (the held bytes, with `[]()` before each kept site's node) is unsafe where either base
// reader does not read it as that tree; there the headless engine's base writing of the same
// approved input with the same shields, once both base readers read it as that tree, holds the
// head's writing in the R1 blocks, the live writer's candidate everywhere else, and both head
// readers must read the head's writing as that tree. Every other plan keeps heldWriting.
const fallbackVerdicts = new Map<Plan, Verdict>();
const judged: {
  plan: Plan;
  want: DocumentJSON;
  candidate: string;
  headless: { bytes: string; spans: Span[] } | string;
}[] = [];
for (const plan of plans) {
  const { writer, unit } = plan.difference;
  const want = unitWants[unit];
  if (plan.verdict !== undefined || want === undefined || editsFrom(writer) !== "live-happy-dom")
    continue;
  const held = heldWriting(plan);
  if ("kind" in held) continue;
  judged.push({
    plan,
    want,
    candidate: withEmptyLinks(held.writing, held.keeps),
    headless: headlessCandidate(plan),
  });
}
const basePairs: { markdown: string; want: DocumentJSON }[] = [];
const pairOf = judged.map(({ want, candidate, headless }) => ({
  live: basePairs.push({ markdown: candidate, want }) - 1,
  headless:
    typeof headless === "string" ? -1 : basePairs.push({ markdown: headless.bytes, want }) - 1,
}));
const baseMisreadings = await setupStep("both base readers against the expected trees", () =>
  misreadings("base", basePairs)
);
const checks: { plan: Plan; markdown: string; want: DocumentJSON; detail: string }[] = [];
for (const [index, { plan, want, candidate, headless }] of judged.entries()) {
  const unsafe = baseMisreadings[pairOf[index].live];
  if (unsafe.length === 0) continue;
  const why = `the live writer's base candidate being unsafe: ${unsafe.join("; ")}`;
  const { head } = plan.difference;
  if (!("markdown" in head)) throw new Error("unreachable: a plan with an error");
  if (typeof headless === "string") {
    fallbackVerdicts.set(plan, { kind: "other", detail: `${why}; ${headless}` });
    continue;
  }
  const outside = outsideDifference(candidate, headless.bytes, headless.spans);
  if (outside !== undefined) {
    fallbackVerdicts.set(plan, {
      kind: "other",
      detail: `${why}; the headless engine's base candidate ${JSON.stringify(headless.bytes)} differs from the live writer's outside the R1 blocks: ${outside}`,
    });
    continue;
  }
  const misread = baseMisreadings[pairOf[index].headless];
  if (misread.length > 0) {
    fallbackVerdicts.set(plan, {
      kind: "other",
      detail: `${why}; the headless engine's base candidate ${JSON.stringify(headless.bytes)} is no oracle either: ${misread.join("; ")}`,
    });
    continue;
  }
  const detail = `${editsOf(plan)}, each R1 block as the headless engine writes it at the base, ${why}`;
  if (head.markdown !== headless.bytes) {
    fallbackVerdicts.set(plan, {
      kind: "other",
      detail: `the head writes otherwise than the base with ${detail}: ${JSON.stringify(headless.bytes)}`,
    });
    continue;
  }
  checks.push({ plan, markdown: head.markdown, want, detail });
}
const headMisreadings = await setupStep("both head readers against the expected trees", () =>
  misreadings("head", checks)
);
for (const [index, { plan, detail }] of checks.entries()) {
  const misread = headMisreadings[index];
  fallbackVerdicts.set(
    plan,
    misread.length === 0
      ? {
          kind: "html-first-line",
          detail: `${detail}; both base readers read that candidate, and both head readers the head's writing, as the expected tree`,
        }
      : {
          kind: "other",
          detail: `the head writes the base with ${detail}, but reading the head's writing, ${misread.join("; ")}`,
        }
  );
}

/** The verdict on a plan whose sites qualify: the head's writing must be the base writing, or
 *  the base writer's writing of the input with the accepted classes' sites as text, with `[]()`
 *  before each other site's node; or, where that is a live writer's candidate that a base reader
 *  does not read as its unit's fixed expected tree, the verdict above. */
function verdictOf(plan: Plan): Verdict {
  if (plan.verdict !== undefined) return plan.verdict;
  const fallback = fallbackVerdicts.get(plan);
  if (fallback !== undefined) return fallback;
  const { head } = plan.difference;
  if (!("markdown" in head)) throw new Error("unreachable: a plan with an error");
  const held = heldWriting(plan);
  if ("kind" in held) return held;
  const expected = withEmptyLinks(held.writing, held.keeps);
  const edits = editsOf(plan);
  return head.markdown === expected
    ? { kind: "html-first-line", detail: edits }
    : {
        kind: "other",
        detail: `the head writes otherwise than the base with ${edits}: ${JSON.stringify(expected)}`,
      };
}

const counts = Object.fromEntries(
  writers.map((writer) => [writer, Object.fromEntries(classes.map((name) => [name, 0]))])
) as Record<Writer, Record<Class, number>>;
const failures: string[] = [];
/** The class each difference was given, by writer and unit. */
const kindOf = new Map<string, Class>();
for (const plan of plans) {
  const { writer, unit, base, head } = plan.difference;
  const { entry, block } = units[unit];
  const { kind, detail } = verdictOf(plan);
  counts[writer][kind] += 1;
  kindOf.set(`${writer} ${unit}`, kind);
  if (kind === "html-first-line") {
    console.log(`${entry} block ${block} ${writer} html-first-line: ${detail}`);
  } else {
    console.log(
      `${entry} block ${block} ${writer} other base ${show(base)} head ${show(head)}: ${detail}`
    );
    failures.push(`${entry} block ${block} (${writer})`);
  }
}
for (const { unit, side, base, head } of stalledAtOne) {
  const { entry, block } = units[unit];
  console.log(
    `${entry} block ${block} live-chromium stalled at the ${side} only: base ${show(base)} head ${show(head)}`
  );
}
const stallSeconds = captures?.base.stallSeconds;

/** How the comparison above judged `writer`'s writings of `unit` at base and head. */
function comparedAs(writer: OwnWriter, unit: number): string {
  const base = renderingOf(writer, "base", unit);
  const head = renderingOf(writer, "head", unit);
  if (show(base) !== show(head)) return `a difference classed ${kindOf.get(`${writer} ${unit}`)}`;
  return "error" in base ? "refused at both" : "the same writing at both";
}

const gridEntries = collection.grid.length;
console.log(
  `\nsummary: ${collection.fixtures.length + gridEntries} entries (${collection.fixtures.length} fixture entries and controls, ${gridEntries} grid inputs), ${units.length} units, ${documents.length} distinct documents`
);
console.log(`  base ${checkouts.base} at ${commits.base}`);
console.log(`  head ${checkouts.head} at ${commits.head}`);
if (captures !== undefined && chromiumFiles !== undefined) {
  console.log(
    `  live-chromium base ${chromiumFiles.base}, head ${chromiumFiles.head}: ${captures.base.writings.length} writings each, each call into the live editor bounded at ${stallSeconds} s`
  );
}
for (const writer of writers) {
  const line = classes.map((name) => `${name} ${counts[writer][name]}`).join(", ");
  const stalls =
    writer === "live-chromium"
      ? `; stalled at both: ${stalledAtBoth.length}; stalled at one side: ${stalledAtOne.length}`
      : "";
  console.log(
    `  ${writer}: ${units.length} writings at each side; ${line}; refused at both: ${refusedAtBoth[writer]}${stalls}`
  );
}
console.log(
  `  reader pass: ${readings} readings of ${inputs.length} distinct inputs (${corpus.length} corpus files), each read by Go's reader and the engine at both checkouts; differing: Go ${readerMismatches.go}, engine ${readerMismatches.engine}`
);
if (stalledAtBoth.length > 0) {
  console.log(
    `\nunobserved: ${stalledAtBoth.length} inputs whose live writing is unobserved at base and head:`
  );
  for (const unit of stalledAtBoth) {
    const { entry, block } = units[unit];
    console.log(
      `  ${entry} block ${block}: live writing unobserved at base and head: the live editor's load did not return within ${stallSeconds} s`
    );
    for (const writer of ["go", "headless"] as const) {
      console.log(
        `    ${writer}: written at base and head and compared: ${comparedAs(writer, unit)}`
      );
    }
  }
}
if (failures.length > 0 || stalledAtOne.length > 0 || readerFailures.length > 0) {
  if (failures.length > 0) {
    console.log(
      `\nFAIL: ${failures.length} writings changed other than by an html-first-line edit:`
    );
    for (const failure of failures) console.log(`  ${failure}`);
  }
  if (stalledAtOne.length > 0) {
    console.log(
      `\nFAIL: ${stalledAtOne.length} units the live editor did not finish writing within ${stallSeconds} s at one side only:`
    );
    for (const { unit, side } of stalledAtOne) {
      const { entry, block } = units[unit];
      console.log(`  ${entry} block ${block} (live-chromium, stalled at the ${side})`);
    }
  }
  if (readerFailures.length > 0) {
    console.log(
      `\nFAIL: ${readerFailures.length} inputs read otherwise at the head than at the base:`
    );
    for (const failure of readerFailures) console.log(`  ${failure}`);
  }
  process.exit(1);
}
if (!complete) {
  console.log(
    `\nINCOMPLETE: no writing changed other than by an html-first-line edit and every reading agrees, but ${values.fixtures !== undefined ? "--fixtures names a bounded comparison" : "no Chromium writings were given (--live-chromium-base, --live-chromium-head)"}`
  );
  process.exit(2);
}
if (stalledAtBoth.length > 0) {
  console.log(
    `\nINCOMPLETE: no writing changed other than by an html-first-line edit and every reading agrees, but the live writings of ${stalledAtBoth.length} inputs are unobserved at base and head: the live editor's load did not return within ${stallSeconds} s (unobserved, above). The Go writer and the headless engine wrote each of them at base and head, and their comparisons hold (above). Each unobserved live writing is an open gap, so the comparison does not pass.`
  );
  process.exit(2);
}
console.log(
  "\nOK: every writing that changed is an html-first-line edit, and every reading agrees."
);
process.exit(0);
