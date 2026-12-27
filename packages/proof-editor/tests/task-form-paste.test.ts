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

const TESTDATA = new URL("../../envoy/internal/dispatch/pmdoc/testdata/", import.meta.url);

function table<T>(name: string): T {
  return JSON.parse(readFileSync(new URL(name, TESTDATA), "utf8"));
}

interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly pm_json: DocumentJSON;
}

interface LiveFixture {
  readonly name: string;
  readonly live_pm_json?: DocumentJSON;
}

interface PasteRecord {
  readonly name: string;
  readonly differences: readonly PasteDifference[];
}

const fixtures = [
  ...table<Fixture[]>("fixtures.json").filter(({ name }) => name.startsWith("task-")),
  ...table<Fixture[]>("task-form-near.json"),
];
const liveTable = table<{ fixtures: LiveFixture[] }>("task-form-live.json");
const live = new Map(liveTable.fixtures.map((entry) => [entry.name, entry] as const));
const pasteTable = table<{ fixtures: PasteRecord[] }>("task-form-paste.json");
const records = new Map(pasteTable.fixtures.map((record) => [record.name, record] as const));

function once<T>(make: () => Promise<T>): () => Promise<T> {
  let made: Promise<T> | undefined;
  return () => {
    made ??= make();
    return made;
  };
}

function readEachFixture(): Promise<Map<string, LiveReading>> {
  return withLiveReader(serverBlockSchema, (read) => {
    const readings = new Map<string, LiveReading>();
    for (const { name, markdown } of fixtures) readings.set(name, read(markdown));
    return readings;
  });
}
const liveReadings = once(readEachFixture);

const textblockNames = once(async () => {
  const { schema } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const names = new Set<string>();
  for (const type of Object.values(schema.nodes)) {
    if (type.isTextblock) names.add(type.name);
  }
  return names;
});

async function withCountedIds(paste: () => Promise<PasteOutcome>): Promise<PasteOutcome> {
  let stamped = 0;
  setBlockIdGenerator(() => `pasted-${++stamped}`);
  try {
    return await paste();
  } finally {
    setBlockIdGenerator(null);
  }
}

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

type Token =
  | { readonly word: string; readonly marks: readonly string[] }
  | { readonly atom: string; readonly value: unknown };

interface Reading {
  readonly items: { readonly checked: unknown; readonly blocks: readonly string[] }[];
  readonly starts: unknown[];
  readonly texts: { readonly type: string; readonly tokens: readonly Token[] }[];
}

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
