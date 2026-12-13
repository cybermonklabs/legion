import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createEngineHost, type EngineHost, type SyntaxNode } from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import type { FenceLineFacts, SyntaxFacts } from "../src/syntax-facts.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

type BrowserAnswer = { readonly tree: DocumentJSON } | { readonly error: string };
type Mode = "latest" | "version" | "body";
interface PlacementRow {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DocumentJSON;
  readonly version: DocumentJSON;
  readonly body: DocumentJSON;
  readonly browser: Readonly<Record<string, BrowserAnswer>>;
}
const fixtures: { readonly rows: readonly PlacementRow[] } = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/display-reading-placement.json",
      import.meta.url
    ),
    "utf8"
  )
);

let host: EngineHost;
let normalizer: HeadlessProofEditor;
beforeAll(async () => {
  host = createEngineHost(serverBlockSchema);
  await host.ready;
  normalizer = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
});

const policy = (mode: Mode, displayMisplaced = true) => ({
  softBreaks: "space" as const,
  rawHtml: mode === "body" ? ("text" as const) : ("refuse" as const),
  typedBlocks: mode === "version" ? ("live" as const) : ("readOnly" as const),
  mintIds: false,
  displayHTML: mode !== "body",
  displayMisplaced,
});

for (const row of fixtures.rows) {
  for (const mode of ["latest", "version", "body"] as const) {
    test(`server display ${mode}: ${row.name}`, () => {
      const answer = host.call({ op: "read", markdown: row.markdown, policy: policy(mode) });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(normalizer.schema, row[mode]).toJSON()
      );
    });
  }
}

test("placement fixture covers every server and browser witness", () => {
  expect(fixtures.rows).toHaveLength(35);
  for (const row of fixtures.rows) expect(Object.keys(row.browser)).toHaveLength(4);
});

for (const [name, options, softBreaks, rawHtml] of [
  ["browser-readOnly", { readOnly: true }, "space", "refuse"],
  ["browser-body", { readOnly: true }, "space", "text"],
  ["browser-live-import", { typedBlocks: "live" }, "space", "refuse"],
  ["browser-live-paste", { typedBlocks: "live" }, "inline", "refuse"],
] as const) {
  test(`${name} keeps its existing answers separately from server display`, async () => {
    const engine = await createHeadlessProof({
      blockSchema: serverBlockSchema,
      blockId: null,
      ...options,
    });
    for (const row of fixtures.rows) {
      let actual: BrowserAnswer;
      try {
        actual = { tree: engine.parseMarkdown(row.markdown, softBreaks, rawHtml, false).toJSON() };
      } catch (error) {
        actual = { error: String(error) };
      }
      const expected = row.browser[name];
      if (expected === undefined) throw new Error(`missing ${name} witness for ${row.name}`);
      expect({ name: row.name, answer: actual }).toEqual({ name: row.name, answer: expected });
    }
  });
}

test("server display placement policy does not leak between reads", () => {
  const row = fixtures.rows.find((candidate) => candidate.name === "existing-placement-test:quote");
  if (row === undefined) throw new Error("missing quoted reading witness");
  for (const mode of ["latest", "version", "body"] as const) {
    for (const displayMisplaced of [true, false, true, false]) {
      const answer = host.call({
        op: "read",
        markdown: row.markdown,
        policy: policy(mode, displayMisplaced),
      });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      const browserName =
        mode === "version"
          ? "browser-live-import"
          : mode === "body"
            ? "browser-body"
            : "browser-readOnly";
      const browser = row.browser[browserName];
      if (browser === undefined || !("tree" in browser))
        throw new Error("missing browser quote tree");
      const expected = displayMisplaced ? row[mode] : browser.tree;
      expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(normalizer.schema, expected).toJSON()
      );
    }
  }
});

test("server strict placement and unknown-node refusals stay unchanged", () => {
  for (const name of ["existing-placement-test:document", "existing-placement-test:quote"]) {
    const row = fixtures.rows.find((candidate) => candidate.name === name);
    if (row === undefined) throw new Error(`missing ${name} witness`);
    const answer = host.call({
      op: "read",
      markdown: row.markdown,
      policy: { softBreaks: "space", rawHtml: "refuse", typedBlocks: "strict", mintIds: false },
    });
    expect(answer).toMatchObject({ refusal: { message: expect.stringContaining("reading") } });
  }
  expect(() =>
    documentFromJSON(normalizer.schema, { type: "doc", content: [{ type: "no_such_node" }] })
  ).toThrow();
  expect(
    host.call({ op: "write", doc: { type: "doc", content: [{ type: "no_such_node" }] } })
  ).toHaveProperty("error");
});

test("independent display spans share one element budget", () => {
  const markdown = "Before.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n\nAfter.\n";
  const limited = (remaining: number) =>
    host.call({
      op: "read",
      markdown,
      policy: {
        ...policy("latest"),
        elements: { remaining, server: 0, limit: 20, nodes: 0, padding: 0 },
      },
    });
  expect(limited(20)).toMatchObject({ doc: { type: "doc" }, elements: 20 });
  expect(limited(19)).toMatchObject({ refusal: { kind: "elements" } });
});

type NativeFactNode = {
  readonly type: string;
  readonly position?: {
    readonly start?: { readonly offset?: number };
    readonly end?: { readonly offset?: number };
  };
  readonly data?: SyntaxFacts;
  readonly children?: readonly NativeFactNode[];
};

function factNodes<T extends { readonly children?: readonly T[] }>(root: T): T[] {
  const nodes = [root];
  for (const child of root.children ?? []) nodes.push(...factNodes(child));
  return nodes;
}

for (const mode of ["ordinary", "fallback"] as const) {
  test(`source facts preserve offsets and lengths: ${mode}`, () => {
    const prefix = "é🧭 Before **bold** and `α`.\n\n";
    const reading = ":::reading{#r1}\nThe agent reads it as Friday.\n:::\n\n";
    const tail =
      "> ```lang\n>\t\tα\n>\t\tα\n>\t\tα\n> `````\n>\n> - Item\n>\tcontinued\n>\n> After `β`.\n";
    const markdown = prefix + (mode === "fallback" ? reading : "") + tail;
    // The syntax API leaves data opaque; these fields are recorded by the unchanged native parser.
    const native = normalizer.parseSyntax(markdown, "space", "refuse", "none") as NativeFactNode;
    const answer = host.call({ op: "read", markdown, policy: policy("latest"), syntax: true });
    if (!("doc" in answer) || answer.syntax === undefined) throw new Error(JSON.stringify(answer));
    const source = factNodes(native);
    const result = factNodes(answer.syntax);
    const encoder = new TextEncoder();
    const at = (offset: number) => encoder.encode(markdown.slice(0, offset)).length;
    const span = (node: NativeFactNode) => {
      const from = node.position?.start?.offset;
      const to = node.position?.end?.offset;
      if (from === undefined || to === undefined) throw new Error(`unplaced native ${node.type}`);
      return { from: at(from), to: at(to) };
    };
    const counterpart = (node: NativeFactNode): SyntaxNode => {
      const expected = span(node);
      const found = result.find(
        (candidate) => candidate.type === node.type && candidate.from === expected.from
      );
      if (found === undefined) throw new Error(`missing ${node.type} at ${expected.from}`);
      expect({ from: found.from, to: found.to }).toEqual(expected);
      return found;
    };
    const codes = source.filter((node) => node.type === "code");
    expect(codes).toHaveLength(1);
    for (const node of codes) {
      const facts = node.data;
      const fences = facts?.fenceLines;
      if (fences === undefined) throw new Error("native code has no fence facts");
      expect(fences.opening.width).toBe(3);
      expect(fences.closing?.width).toBe(5);
      const line = (value: FenceLineFacts) => ({
        start: at(value.start),
        end: at(value.end),
        width: value.width,
      });
      const actual = counterpart(node).data as SyntaxFacts | undefined;
      expect(actual?.fenceLines).toEqual({
        opening: line(fences.opening),
        ...(fences.closing === undefined ? {} : { closing: line(fences.closing) }),
      });
      expect(actual?.fence).toEqual({ closed: true });
      expect(facts?.valueLeads?.some((lead) => lead.lead > 0 && lead.rest > 0)).toBe(true);
      expect(actual?.valueLeads).toEqual(facts?.valueLeads);
      expect(actual?.valueStarts).toEqual(facts?.valueStarts?.map(at));
    }
    const containers = source.filter((node) => node.type === "blockquote" || node.type === "list");
    expect(containers.map((node) => node.type)).toEqual(["blockquote", "list"]);
    for (const node of containers) {
      const starts = node.data?.contentStarts;
      const columns = node.data?.contentColumns;
      if (starts === undefined || columns === undefined) {
        throw new Error(`native ${node.type} has no content starts/columns`);
      }
      const data = counterpart(node).data as
        | { contentRuns?: readonly (readonly [number, number, number, number])[] }
        | undefined;
      if (data?.contentRuns === undefined) throw new Error(`${node.type} lost content runs`);
      const expanded = data.contentRuns.flatMap(([from, count, step, column]) =>
        Array.from({ length: count }, (_, index) => ({ start: from + index * step, column }))
      );
      expect(expanded).toEqual(
        starts.map((from, index) => ({ start: at(from), column: columns[index] }))
      );
    }
    for (const node of source.filter((candidate) => candidate.data?.marker !== undefined)) {
      const marker = node.data?.marker;
      if (marker === undefined) throw new Error("native list item lost its marker");
      const actual = counterpart(node).data as SyntaxFacts | undefined;
      expect(actual?.marker).toEqual({
        start: at(marker.start),
        end: at(marker.end),
        contentStart: at(marker.contentStart),
      });
    }
    const quotes = result.flatMap((node) => {
      const data = node.data as SyntaxFacts | undefined;
      return data?.quotePrefixes ?? [];
    });
    const nativeQuotes = native.data?.quotePrefixes;
    if (nativeQuotes === undefined) throw new Error("native root has no quote prefixes");
    expect(quotes).toEqual(
      nativeQuotes.map((quote) => ({
        start: at(quote.start),
        markerEnd: at(quote.markerEnd),
        end: at(quote.end),
      }))
    );
    const inline = source.filter((node) => node.type === "inlineCode");
    expect(inline).toHaveLength(2);
    const inlineAt = (value: string) => at(markdown.indexOf(value));
    expect(
      result
        .filter((node) => node.type === "inlineCode")
        .map((node) => ({ from: node.from, to: node.to }))
    ).toEqual([
      { from: inlineAt("`α`"), to: inlineAt("`α`") + 4 },
      { from: inlineAt("`β`"), to: inlineAt("`β`") + 4 },
    ]);
    for (const node of inline) {
      const code = node.data?.codeSpan;
      if (code === undefined) throw new Error("native inline code has no delimiter facts");
      const actual = counterpart(node).data as SyntaxFacts | undefined;
      expect(actual?.codeSpan).toEqual({
        openerEnd: at(code.openerEnd),
        closerStart: at(code.closerStart),
      });
    }
  });
}

test("a body span drawing nothing adds no empty paragraph between its neighbours", () => {
  const answer = host.call({
    op: "read",
    markdown: ":::reading{#r1}\nA reading.\n:::\n\n<!-- hidden -->\n\nAfter.\n",
    policy: policy("body"),
  });
  if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
  expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
    documentFromJSON(normalizer.schema, {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: ":::reading{#r1}" },
            { type: "hardbreak", attrs: { isInline: false } },
            { type: "text", text: "A reading." },
            { type: "hardbreak", attrs: { isInline: false } },
            { type: "text", text: ":::" },
          ],
        },
        { type: "paragraph", content: [{ type: "text", text: "After." }] },
      ],
    }).toJSON()
  );
});
