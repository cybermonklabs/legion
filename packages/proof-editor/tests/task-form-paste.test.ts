/**
 * The live editor reads each fixture of the task form as its live-policy tree, and a plain-text
 * paste of each changes that tree by the paste's own steps alone.
 *
 * The fixtures are each corpus file whose name opens with `task-` (the task form, its blank-line
 * families and near misses, literal and escaped boxes, emptied tasks, headings that open with a
 * box, a box after an empty list item and a box at the end of the input) and each file of the near
 * set (`testdata/task-form-near/`). For each, pmdoc's generator records `pm_json`, the headless
 * engine's tree, which Go's reader is held to, and the current live-policy tree
 * (`testdata/task-form-live.json`). Raw pinned-main trees tie to `pm_json` after only replacing
 * soft breaks (`hardbreak{isInline: true}`) by spaces and joining adjacent texts with the same
 * marks. The raw capture in task-form-live-main.json stays unchanged. Current live and paste
 * expectations apply the editor's withNullAlignmentsAsNone: a table cell/header's null alignment
 * becomes "none"; explicit left/center/right and every other field stay exact. This policy comes
 * from https://github.com/cybermonklabs/legion/pull/8501
 * (48cd1b3b8b52de45347581d332d277f31ba66537); the headless engine keeps null.
 * A reading this repository has not changed is derived from the pinned main's tree; one it
 * corrects is the head's, tied to pm_json with that same alignment rule applied
 * (gen/task-form-live.ts in pmdoc).
 *
 * 1. The live editor's own parse (`parserCtx`, tests/live-paste.ts) reads each fixture as its
 *    live-policy tree, every attribute included, and each block it leaves without an id takes the
 *    generator's next id, as `pm_json`'s blocks do.
 * 2. A plain-text paste of the fixture's text, through the editor's own paste handler, is the paste
 *    of its live-policy tree, step by step: the editor's parser answers that tree for the text, and
 *    the paste's own steps, unchanged - `withHardBreaks`, the `DOMSerializer` and
 *    `DOMParser.parseSlice` round trip, `Slice.maxOpen` and `replaceSelection` - make the same
 *    trees out of both, with each block id the editor stamps taken from one counter. What each step
 *    changes is held to the record the generator writes with the same steps
 *    (`testdata/task-form-paste.json`).
 * 3. The pasted document keeps the fixture's reading, read from `pm_json` and from no paste: each
 *    list item's box state and the type of each block it holds, each ordered list's first number,
 *    and each text block's words with their marks and its inline atoms. Stage 2 runs the same steps
 *    on both of its sides, so a step that lost a box's state would lose it on both; this stage
 *    would not. A word here ends at white space and at a hard break, both of which stage 2 holds
 *    exactly.
 *
 * A file holding a typed block the editor may not create yet (a `plan_role`, inside a task and
 * outside one) is one whose parse the live editor refuses with that block's reason, and whose paste
 * leaves the document as it was.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";
import { setBlockIdGenerator } from "../src/editor/schema/block-ids";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  type LiveReading,
  type PasteDifference,
  type PasteOutcome,
  pasteDifferences,
  pasteStages,
  unstamped,
  withLiveReader,
} from "./live-paste";

/** Where the generator writes its tables, beside the corpus. */
const TESTDATA = new URL("../../envoy/internal/dispatch/pmdoc/testdata/", import.meta.url);

/** The generator's table `name`. */
function table<T>(name: string): T {
  return JSON.parse(readFileSync(new URL(name, TESTDATA), "utf8"));
}

/** One file and the headless engine's tree of it (`fixtures.json`, `task-form-near.json`). */
interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
}

/** A fixture's live-policy tree, or the live editor's refusal of it (`task-form-live.json`). */
interface LiveFixture {
  readonly name: string;
  readonly live_pm_json?: DocumentJSON;
  readonly live_err?: string;
}

/** What the generator recorded of a fixture's paste (`task-form-paste.json`). */
type PasteRecord =
  | { readonly name: string; readonly differences: readonly PasteDifference[] }
  | { readonly name: string; readonly refused: string; readonly unchanged: boolean };

const fixtures = [
  ...table<Fixture[]>("fixtures.json").filter(({ name }) => name.startsWith("task-")),
  ...table<Fixture[]>("task-form-near.json"),
];
const liveTable = table<{ fixtures: LiveFixture[] }>("task-form-live.json");
const live = new Map(liveTable.fixtures.map((entry) => [entry.name, entry] as const));
const pasteTable = table<{ fixtures: PasteRecord[] }>("task-form-paste.json");
const records = new Map(pasteTable.fixtures.map((record) => [record.name, record] as const));

/** The refusal of a `plan_role`, a typed block this editor may not create yet. */
const PLAN_ROLE_REFUSAL = 'this editor cannot create typed block "plan_role" yet';

/** Whether the tree holds a node of `type`. */
function holdsType(node: DocumentJSON, type: string): boolean {
  return node.type === type || (node.content ?? []).some((child) => holdsType(child, type));
}

/** `make`'s answer, made the first time a row asks for it. */
function once<T>(make: () => Promise<T>): () => Promise<T> {
  let made: Promise<T> | undefined;
  return () => {
    made ??= make();
    return made;
  };
}

/** The live editor's reading of each fixture, all read by one editor. */
function readEachFixture(): Promise<Map<string, LiveReading>> {
  return withLiveReader(serverBlockSchema, (read) => {
    const readings = new Map<string, LiveReading>();
    for (const { name, markdown } of fixtures) readings.set(name, read(markdown));
    return readings;
  });
}
const liveReadings = once(readEachFixture);

/** The names of the schema's text blocks. */
const textblockNames = once(async () => {
  const { schema } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const names = new Set<string>();
  for (const type of Object.values(schema.nodes)) {
    if (type.isTextblock) names.add(type.name);
  }
  return names;
});

/** Runs `paste` with each block id the editor stamps taken from one counter, so that two pastes
 *  that stamp alike stamp the same ids. */
async function withCountedIds(paste: () => Promise<PasteOutcome>): Promise<PasteOutcome> {
  let stamped = 0;
  setBlockIdGenerator(() => `pasted-${++stamped}`);
  try {
    return await paste();
  } finally {
    setBlockIdGenerator(null);
  }
}

/** A paste of a fixture's text, and a paste of its live-policy tree where it has one. */
interface Pastes {
  readonly actual: PasteOutcome;
  readonly expected?: PasteOutcome;
}

async function pasteBoth(fixture: Fixture, tree: DocumentJSON | undefined): Promise<Pastes> {
  const actual = await withCountedIds(() => pasteStages(serverBlockSchema, fixture.markdown));
  if (tree === undefined) return { actual };
  const parsed = unstamped(tree);
  const expected = await withCountedIds(() =>
    pasteStages(serverBlockSchema, fixture.markdown, parsed)
  );
  return { actual, expected };
}

/** A word of a text block with the marks it carries, or an inline node that is neither text nor a
 *  hard break, with its `value` (an HTML atom's characters). */
type Token =
  | { readonly word: string; readonly marks: readonly string[] }
  | { readonly atom: string; readonly value: unknown };

/** What a reader reads in a document (stage 3 of the file's head). */
interface Reading {
  /** Each list item, in document order: its box's state and the type of each block it holds. */
  readonly items: { readonly checked: unknown; readonly blocks: readonly string[] }[];
  /** The first number of each ordered list, in document order. */
  readonly starts: unknown[];
  /** Each text block, in document order: its type, and its words and inline atoms. */
  readonly texts: { readonly type: string; readonly tokens: readonly Token[] }[];
}

/** The words and inline atoms of the text block `block`. */
function tokensOf(block: DocumentJSON): Token[] {
  const tokens: Token[] = [];
  for (const child of block.content ?? []) {
    if (child.type === "text") {
      const marks = (child.marks ?? []).map((mark) => mark.type);
      for (const word of (child.text ?? "").split(/\s+/)) {
        if (word !== "") tokens.push({ word, marks });
      }
    } else if (child.type !== "hardbreak") {
      tokens.push({ atom: child.type, value: child.attrs?.value ?? null });
    }
  }
  return tokens;
}

/** What a reader reads in `doc`, whose text blocks are the nodes `textblocks` names. */
function readingOf(doc: DocumentJSON, textblocks: ReadonlySet<string>): Reading {
  const reading: Reading = { items: [], starts: [], texts: [] };
  const visit = (node: DocumentJSON): void => {
    if (node.type === "list_item") {
      const blocks = (node.content ?? []).map((child) => child.type);
      reading.items.push({ checked: node.attrs?.checked ?? null, blocks });
    }
    if (node.type === "ordered_list") reading.starts.push(node.attrs?.order ?? null);
    if (textblocks.has(node.type)) {
      reading.texts.push({ type: node.type, tokens: tokensOf(node) });
      return;
    }
    for (const child of node.content ?? []) visit(child);
  };
  visit(doc);
  return reading;
}

for (const fixture of fixtures) {
  const { name } = fixture;
  const entry = live.get(name);
  const tree = entry?.live_pm_json;
  const record = records.get(name);
  const pasted = once(() => pasteBoth(fixture, tree));

  if (holdsType(fixture.pm_json, "plan_role")) {
    test(`the live parser refuses ${name} for its plan_role`, async () => {
      expect(entry?.live_err, "the generator recorded no refusal").toContain(PLAN_ROLE_REFUSAL);
      expect<unknown>((await liveReadings()).get(name)).toEqual({ err: entry?.live_err });
    });
    test(`a plain-text paste of ${name} is refused for its plan_role and changes nothing`, async () => {
      const { actual } = await pasted();
      expect<unknown>(actual).toEqual({ refused: entry?.live_err, unchanged: true });
      expect<unknown>({ name, ...actual }, "the paste against the generator's record").toEqual(
        record
      );
    });
    continue;
  }

  test(`stage 1: the live parser reads ${name} as its live-policy tree`, async () => {
    expect(tree, "the generator recorded no live-policy tree").toBeDefined();
    expect<unknown>((await liveReadings()).get(name)).toEqual({ tree });
  });

  test(`stage 2: a plain-text paste of ${name} is the paste of its live-policy tree`, async () => {
    const { actual, expected } = await pasted();
    expect<unknown>(actual, "the paste of the text, against the paste of its tree").toEqual(
      expected
    );
    if (tree === undefined || expected === undefined || !("stages" in expected)) {
      throw new Error(`the live-policy tree of ${name} pastes as ${JSON.stringify(expected)}`);
    }
    const differences = pasteDifferences(unstamped(tree), expected.stages);
    expect<unknown>({ name, differences }, "each step's changes, against the record").toEqual(
      record
    );
  });

  test(`stage 3: a plain-text paste of ${name} keeps the fixture's reading`, async () => {
    const textblocks = await textblockNames();
    const { actual } = await pasted();
    if (!("stages" in actual)) {
      throw new Error(`the paste of ${name} was refused: ${actual.refused}`);
    }
    const want = readingOf(fixture.pm_json, textblocks);
    expect(readingOf(actual.stages.placed, textblocks)).toEqual(want);
  });
}
