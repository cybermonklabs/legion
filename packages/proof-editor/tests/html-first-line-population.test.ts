/**
 * The first-line population (tests/html-first-line-population.ts) as the browser writers write it
 * and the engine reads it. The live editor and the headless engine write every probe and every
 * row; the engine reads every writing of a row in R1, Go's from the Go golden and both browser
 * writers', back as the row's tree for that writer (`wantTree`), and each browser writer writes its
 * reading again as it wrote the row. A row is in R1 for a writer where Go's block parse (the Go
 * golden's `opensInGo`) or the engine's syntax (`htmlBlockStartLines`) opens a block of HTML on
 * that writer's line with the node unshielded, never by a writer's rule; outside R1 no tree is
 * wanted, and the browser golden pins the writings. Every writer's writing of every probe reads
 * back as the probe. Go's reader holds the same writings in pmdoc's
 * html_first_line_population_test.go, whose head comment says in which order to write the goldens.
 *
 * Each value of the values file with a candidate class holds both readers' evidence on it, and
 * the class with the record that accepted it where that evidence establishes the class's
 * definition (`validatesCandidate`): Go's half from the Go golden, the engine's read here. With
 * HTML_FIRST_LINE_POPULATION_UPDATE=1 the test writes that evidence and class into the values file
 * and writes the browser golden; otherwise it fails on any of them that differs. A value with no
 * candidate, a pending family's among them, takes no class here, whatever its rows' writings.
 */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { Doc } from "yjs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createProofEditor, type ProofEditorHandle } from "../src/lib";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { applyParseRemarkPlugins } from "../src/remark-plugins";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import {
  type GridShape,
  htmlBlockStartLines,
  probeTree,
  rowName,
  rowTree,
  wantTree,
} from "./html-first-line-grid";
import {
  type BrowserProbes,
  decodeVerdicts,
  decodeWritings,
  encodeValues,
  encodeVerdicts,
  encodeWritings,
  POPULATION_BROWSER_PATH,
  POPULATION_VALUES_PATH,
  type PopulationBrowserValue,
  type PopulationValue,
  type ReaderEvidence,
  readPopulation,
  readPopulationBrowser,
  readPopulationValues,
  type Site,
  siteOf,
  validatesCandidate,
  withHead,
} from "./html-first-line-population";

const UPDATE = process.env.HTML_FIRST_LINE_POPULATION_UPDATE === "1";

/** How many values each test writes: each stands in 80 rows, and a test of more would near the
 *  command's `--timeout`. */
const VALUES_PER_TEST = 8;

/** How many documents one live editor writes before a fresh one takes over: one editor's writing
 *  slows and its memory grows with the documents it has held (a reused editor wrote 500 documents
 *  in about a second at the start of a run and in 7 to 9 s at its end, the process at 2.45 GiB),
 *  so no editor writes more, as none of gen/compare-writers.ts's does. */
const DOCUMENTS_PER_EDITOR = 500;

const population = readPopulation();
const committed = readPopulationBrowser();
const valuesFile = readPopulationValues();
const probeText = population.probe.text ?? "";
const combinations = population.containers.length * population.followers.length;
const goSites = population.probes.map((probe) => siteOf(probe, probeText));

/** The values the rows are judged with: the values file's, or in update mode, the values with the
 *  evidence and classes the first test computes. */
let values: readonly PopulationValue[] = valuesFile.values;
let shape: GridShape = { ...population, values };
let evidenced: readonly PopulationValue[] | undefined;

interface Tools {
  readonly engine: HeadlessProofEditor;
  htmlLines(markdown: string): number[];
}

/** The engine and its parse list's syntax, made by the first test that asks rather than at module
 *  scope, which a filtered run evaluates too. */
let toolsMade: Promise<Tools> | undefined;
function tools(): Promise<Tools> {
  toolsMade ??= (async () => {
    const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
    // As the headless engine's parseMarkdown reads, with its default policies.
    const syntax = applyParseRemarkPlugins(unified().use(remarkParse), {
      rawHtml: "refuse",
      softBreaks: "space",
      typedBlocks: {
        mode: "strict",
        blockSchema: serverBlockSchema,
        getSchema: () => engine.schema,
      },
    });
    return {
      engine,
      htmlLines: (markdown) => {
        try {
          return htmlBlockStartLines(syntax.parse(markdown));
        } catch {
          return [];
        }
      },
    };
  })();
  return toolsMade;
}

/** The engine's evidence on `html`, in the form of Go's (htmlFirstLinePopulationReading). */
function engineEvidence({ engine }: Tools, html: string): ReaderEvidence {
  let tree: DocumentJSON;
  try {
    tree = engine.parseMarkdown(`[]()${html}`).toJSON() as DocumentJSON;
  } catch (error) {
    return { refused: error instanceof Error ? error.message : String(error) };
  }
  const blocks = tree.content ?? [];
  const [paragraph] = blocks;
  if (blocks.length !== 1 || paragraph?.type !== "paragraph") {
    return blocks.length === 0 ? {} : { blocks: blocks.map(({ type }) => type) };
  }
  const inline = (paragraph.content ?? []).map((node) =>
    node.type === "html"
      ? { html: String(node.attrs?.value ?? "") }
      : node.type === "text"
        ? { text: node.text ?? "" }
        : { node: node.type }
  );
  return inline.length === 0 ? {} : { inline };
}

/** `node` without the block ids, which each parse mints afresh. */
function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return {
    ...node,
    ...(node.attrs === undefined ? {} : { attrs }),
    ...(node.content === undefined ? {} : { content: node.content.map(withoutBlockIds) }),
  };
}

/** `tree` as the engine's schema builds it, as JSON with its block ids left out: what a reading
 *  of a writing of it is compared with. */
function treeJSON(engine: HeadlessProofEditor, tree: DocumentJSON): string {
  const built = documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON;
  return JSON.stringify(withoutBlockIds(built));
}

type Reading =
  | { readonly json: string; readonly tree: DocumentJSON }
  | { readonly refused: string };

function engineRead(engine: HeadlessProofEditor, markdown: string): Reading {
  try {
    const tree = engine.parseMarkdown(markdown).toJSON() as DocumentJSON;
    return { json: JSON.stringify(withoutBlockIds(tree)), tree };
  } catch (error) {
    return { refused: error instanceof Error ? error.message : String(error) };
  }
}

function shown(reading: Reading): string {
  return "json" in reading ? reading.json : `refused: ${reading.refused}`;
}

interface Writer {
  readonly name: "the live editor" | "the headless engine";
  write(tree: DocumentJSON): Promise<string>;
}

/** Runs `run` with both browser writers in a DOM window of its own: the headless engine, and a
 *  live editor that a fresh one takes over from after DOCUMENTS_PER_EDITOR writings, or after a
 *  writing it throws on, which may leave it in a state no later document should be written from. */
async function withWriters(
  run: (writers: { readonly live: Writer; readonly headless: Writer }) => Promise<void>
): Promise<void> {
  const { engine } = await tools();
  await withDomWindow(async (window) => {
    type Editor = {
      readonly handle: ProofEditorHandle;
      readonly root: HTMLElement;
      readonly ydoc: Doc;
    };
    let editor: Editor | undefined;
    let used = 0;
    const close = async (): Promise<void> => {
      const closing = editor;
      editor = undefined;
      if (closing === undefined) return;
      try {
        await closing.handle.destroy();
      } finally {
        closing.root.remove();
        closing.ydoc.destroy();
      }
    };
    const open = async (): Promise<Editor> => {
      const root = window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement;
      const ydoc = new Doc();
      const handle = await createProofEditor(root, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
        blockSchema: serverBlockSchema,
        access: "edit",
      });
      return { handle, root, ydoc };
    };
    const live: Writer = {
      name: "the live editor",
      write: async (tree) => {
        if (editor === undefined || used === DOCUMENTS_PER_EDITOR) {
          await close();
          editor = await open();
          used = 0;
        }
        used += 1;
        try {
          editor.handle.setDocumentJSON(tree);
          return editor.handle.getMarkdown();
        } catch (error) {
          await close();
          throw error;
        }
      },
    };
    const headless: Writer = {
      name: "the headless engine",
      write: async (tree) => engine.serializeMarkdown(documentFromJSON(engine.schema, tree)),
    };
    try {
      await run({ live, headless });
    } finally {
      await close();
    }
  });
}

interface Failure {
  readonly family: string;
  readonly writer: string;
  readonly check: string;
  readonly message: string;
}

function failure(value: PopulationValue, writer: string, check: string, message: string): Failure {
  return {
    family: value.pending ? `${value.family} (pending)` : value.family,
    writer,
    check,
    message,
  };
}

const failures: Failure[] = [];
/** Each writing a writer threw on, so that no golden is written. */
const thrown: string[] = [];

async function write(name: string, writer: Writer, tree: DocumentJSON): Promise<string> {
  try {
    return await writer.write(tree);
  } catch (error) {
    thrown.push(
      `${name}: ${writer.name} throws: ${error instanceof Error ? error.message : String(error)}`
    );
    return "";
  }
}

/** Both browser writers' writings of every probe, their sites, and whether the Go golden's
 *  verdicts on the browser writers' lines were taken from these writings. */
interface Probes {
  readonly writings: BrowserProbes;
  readonly live: readonly Site[];
  readonly headless: readonly Site[];
  readonly goVerdicts: boolean;
  readonly mismatches: readonly string[];
}

let probesWritten: Promise<Probes> | undefined;
function probes(): Promise<Probes> {
  probesWritten ??= (async () => {
    const { engine } = await tools();
    const mismatches: string[] = [];
    const writings = { live: [] as string[], headless: [] as string[] };
    await withWriters(async ({ live, headless }) => {
      for (let at = 0; at < combinations; at++) {
        const container = Math.floor(at / population.followers.length);
        const follower = at % population.followers.length;
        const name = rowName(shape, undefined, container, follower);
        const tree = probeTree(shape, container, follower);
        const want = treeJSON(engine, tree);
        writings.live.push(await write(name, live, tree));
        writings.headless.push(await write(name, headless, tree));
        for (const [writer, markdown] of [
          ["Go", population.probes[at] ?? ""],
          [live.name, writings.live[at] ?? ""],
          [headless.name, writings.headless[at] ?? ""],
        ] as const) {
          const reading = shown(engineRead(engine, markdown));
          if (reading !== want) {
            mismatches.push(
              `${name}: ${writer} writes ${JSON.stringify(markdown)}, which the engine reads as ${reading}, want ${want}`
            );
          }
        }
      }
    });
    return {
      writings,
      live: writings.live.map((probe) => siteOf(probe, probeText)),
      headless: writings.headless.map((probe) => siteOf(probe, probeText)),
      goVerdicts:
        population.editorVerdicts &&
        JSON.stringify(population.editorProbes) === JSON.stringify(writings),
      mismatches,
    };
  })();
  return probesWritten;
}

async function holdToTree(
  engine: HeadlessProofEditor,
  value: PopulationValue,
  name: string,
  writer: Writer | "Go",
  first: string,
  tree: DocumentJSON,
  into: Failure[]
): Promise<void> {
  const writerName = writer === "Go" ? writer : writer.name;
  const want = treeJSON(engine, tree);
  const reading = engineRead(engine, first);
  if (!("json" in reading) || reading.json !== want) {
    into.push(
      failure(
        value,
        writerName,
        "the engine's reading",
        `${name}: ${writerName} writes ${JSON.stringify(first)}, which the engine reads as ${shown(reading)}, want ${want}`
      )
    );
    return;
  }
  if (writer === "Go") return;
  const second = await write(`${name}, written again`, writer, reading.tree);
  if (second !== first) {
    into.push(
      failure(
        value,
        writerName,
        "the second writing",
        `${name}: ${writerName} writes ${JSON.stringify(first)}, and the engine's reading of it as ${JSON.stringify(second)}`
      )
    );
  }
}

/** Writes value `index`'s rows at the combinations `ats` with both browser writers, holds every
 *  writer's writing of each row in R1 to its tree, and answers the browser golden's entry of the
 *  value, whole where `ats` is every combination. A row the engine opens no block on, in a run
 *  whose Go golden holds no verdict on these probe writings, fails as undecided. */
async function writeValue(
  index: number,
  ats: readonly number[],
  writers: { readonly live: Writer; readonly headless: Writer },
  into: Failure[]
): Promise<PopulationBrowserValue> {
  const tool = await tools();
  const sites = await probes();
  const value = values[index];
  const golden = population.values[index];
  if (value === undefined || golden === undefined)
    throw new Error(`the population holds no value ${index}`);
  const goWritings = decodeWritings(golden.go, goSites);
  const opensInGo = {
    go: decodeVerdicts(golden.opensInGo.go, combinations),
    live: decodeVerdicts(golden.opensInGo.live, combinations),
    headless: decodeVerdicts(golden.opensInGo.headless, combinations),
  };
  const opensInEngine = {
    go: new Array<boolean>(combinations).fill(false),
    live: new Array<boolean>(combinations).fill(false),
    headless: new Array<boolean>(combinations).fill(false),
  };
  const written = {
    live: new Array<string>(combinations).fill(""),
    headless: new Array<string>(combinations).fill(""),
  };
  let undecided = 0;
  // A writer's line and Go's are often the same Markdown, which the syntax reads once.
  const lines = new Map<string, readonly number[]>();
  const opens = (site: Site | undefined): boolean => {
    if (site === undefined) return false;
    const markdown = withHead(site, value.html);
    let found = lines.get(markdown);
    if (found === undefined) {
      found = tool.htmlLines(markdown);
      lines.set(markdown, found);
    }
    return found.includes(site.line);
  };
  for (const at of ats) {
    const container = Math.floor(at / population.followers.length);
    const follower = at % population.followers.length;
    const row = { value: index, container };
    const name = rowName(shape, index, container, follower);
    const tree = rowTree(shape, row, follower);
    opensInEngine.go[at] = opens(goSites[at]);
    if (opensInEngine.go[at] || opensInGo.go[at]) {
      const want = wantTree(shape, row, follower, false);
      await holdToTree(tool.engine, value, name, "Go", goWritings[at] ?? "", want, into);
    }
    const want = wantTree(shape, row, follower, true);
    for (const writer of [writers.live, writers.headless]) {
      const key = writer === writers.live ? "live" : "headless";
      const writing = await write(name, writer, tree);
      written[key][at] = writing;
      opensInEngine[key][at] = opens(sites[key][at]);
      if (opensInEngine[key][at] || (sites.goVerdicts && opensInGo[key][at])) {
        await holdToTree(tool.engine, value, name, writer, writing, want, into);
      } else if (!sites.goVerdicts) {
        undecided++;
      }
    }
  }
  if (undecided > 0) {
    into.push(
      failure(
        value,
        "the browser writers",
        "R1 undecided",
        `${JSON.stringify(value.html)}: ${undecided} browser writings of its rows stand on a line the engine opens no block on, and the Go golden holds no verdict of Go's reader on these probe writings: write the Go golden again (step 3 of html_first_line_population_test.go's order)`
      )
    );
  }
  const guarded = engineRead(tool.engine, `[]()${value.html}\n\nAfter\n`);
  return {
    live: encodeWritings(sites.live, written.live),
    headless: encodeWritings(sites.headless, written.headless),
    opensInEngine: {
      go: encodeVerdicts(opensInEngine.go),
      live: encodeVerdicts(opensInEngine.live),
      headless: encodeVerdicts(opensInEngine.headless),
    },
    guarded: "tree" in guarded ? { tree: withoutBlockIds(guarded.tree) } : guarded,
  };
}

test("the Go golden was written from the values file, and each candidate holds both readers' evidence and takes its class exactly where that evidence establishes it", async () => {
  const tool = await tools();
  expect(population.values.map(({ html }) => html)).toEqual(
    valuesFile.values.map(({ html }) => html)
  );
  const mismatches: string[] = [];
  evidenced = valuesFile.values.map((value, index) => {
    if (value.candidate === undefined) return value;
    const go = population.values[index]?.evidence;
    if (value.pending || value.listed !== undefined || go === undefined) {
      mismatches.push(
        `${JSON.stringify(value.html)}: a candidate of a pending family or of a fixed list, or one the Go golden holds no evidence on`
      );
      return value;
    }
    const engine = engineEvidence(tool, value.html);
    const { class: _class, accepted: _accepted, evidence: _evidence, ...authored } = value;
    const holds = validatesCandidate(value.candidate, value.html, go, engine);
    return {
      ...authored,
      ...(holds ? { class: value.candidate, accepted: population.accepted } : {}),
      evidence: { go, engine },
    };
  });
  if (UPDATE) {
    values = evidenced;
    shape = { ...population, values };
  } else {
    // The class and the readers' evidence are the contract; the acceptance link beside them is
    // written for people to review.
    const contract = ({ class: klass, evidence }: PopulationValue) =>
      JSON.stringify({ class: klass, evidence });
    for (const [index, value] of evidenced.entries()) {
      const held = valuesFile.values[index];
      if (held !== undefined && contract(value) !== contract(held)) {
        mismatches.push(
          `${JSON.stringify(value.html)}: the values file holds ${contract(held)}, and the readers' evidence gives ${contract(value)}`
        );
      }
    }
  }
  expect(mismatches).toEqual([]);
});

test("every writer's writing of every probe reads back in the engine as the probe, and the goldens were written from these probe writings", async () => {
  const written = await probes();
  expect(written.mismatches).toEqual([]);
  expect(thrown).toEqual([]);
  if (!UPDATE) {
    expect({
      inputs: committed?.inputs,
      goProbes: committed?.goProbes,
      probes: committed?.probes,
      values: committed?.values.length,
    }).toEqual({
      inputs: population.inputs,
      goProbes: population.probes,
      probes: written.writings,
      values: population.values.length,
    });
  }
  expect(written.goVerdicts).toBe(true);
});

const entries: (PopulationBrowserValue | undefined)[] = new Array(population.values.length).fill(
  undefined
);
const every = Array.from({ length: combinations }, (_, at) => at);

for (let start = 0; start < population.values.length; start += VALUES_PER_TEST) {
  const end = Math.min(start + VALUES_PER_TEST, population.values.length);
  test(`every writer writes the rows of values ${start + 1} to ${end} so that the engine reads each in R1 as its tree, and the browser writers write their reading again as they wrote it`, async () => {
    const mismatches: Failure[] = [];
    const throws = thrown.length;
    await withWriters(async (writers) => {
      for (let index = start; index < end; index++) {
        const entry = await writeValue(index, every, writers, mismatches);
        entries[index] = entry;
        const pinned = committed?.values[index];
        const value = values[index];
        if (!UPDATE && value !== undefined && JSON.stringify(entry) !== JSON.stringify(pinned)) {
          mismatches.push(
            failure(
              value,
              "the browser writers",
              "the browser golden",
              `${JSON.stringify(value.html)}: ${JSON.stringify(entry)}, the golden ${JSON.stringify(pinned)}`
            )
          );
        }
      }
    });
    failures.push(...mismatches);
    expect([...mismatches.map(({ message }) => message), ...thrown.slice(throws)]).toEqual([]);
  });
}

test("no row in R1 of any writer fails, counted by family, writer and check", () => {
  const counts = new Map<string, number>();
  for (const { family, writer, check } of failures) {
    const key = `${family}: ${writer}, ${check}`;
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const summary = [...counts]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, count]) => `${key}: ${count}`);
  expect(summary).toEqual([]);
});

// The compact witness loop: each witness of the values file in a paragraph a paragraph follows
// and in an item a sublist follows, alone and before the html node <i> (the Go golden's
// `witness`), held as every row above is, in a run of seconds.
test("every writer writes each witness alone and before <i>, before a paragraph and before a sublist, so that the engine reads each row in R1 as its tree, and the browser writers write their reading again as they wrote it", async () => {
  const ats: number[] = [];
  for (const container of population.witness.containers) {
    for (const follower of population.witness.followers) {
      ats.push(container * population.followers.length + follower);
    }
  }
  const witnesses = values.flatMap((value, index) => (value.witness ? [index] : []));
  expect(witnesses).not.toEqual([]);
  const mismatches: Failure[] = [];
  const throws = thrown.length;
  await withWriters(async (writers) => {
    for (const index of witnesses) await writeValue(index, ats, writers, mismatches);
  });
  expect([...mismatches.map(({ message }) => message), ...thrown.slice(throws)]).toEqual([]);
});

test.if(UPDATE)("writes the browser golden and the values file's evidence", async () => {
  const written = await probes();
  expect(thrown).toEqual([]);
  expect(evidenced).toBeDefined();
  expect(entries.flatMap((entry, index) => (entry === undefined ? [index + 1] : []))).toEqual([]);
  const line = (item: unknown): string => `    ${JSON.stringify(item)}`;
  writeFileSync(
    POPULATION_BROWSER_PATH,
    [
      "{",
      `  "inputs": ${JSON.stringify(population.inputs)},`,
      `  "goProbes": ${JSON.stringify(population.probes)},`,
      `  "probes": ${JSON.stringify(written.writings)},`,
      '  "values": [',
      entries.map(line).join(",\n"),
      "  ]",
      "}",
      "",
    ].join("\n")
  );
  writeFileSync(POPULATION_VALUES_PATH, encodeValues({ values: evidenced ?? [] }));
});
