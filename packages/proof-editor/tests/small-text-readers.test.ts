import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof } from "../src/lib-headless.js";
import { applyParseRemarkPlugins } from "../src/remark-plugins.js";
import type { Place } from "../src/server-text.js";
import { type TextPlaces, textPlaces } from "../src/text-places.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

interface SmallText {
  name: string;
  text: string;
  refused?: boolean;
  blocks?: [string, string][];
  code?: string[];
  links?: string[];
  questions?: [string, string][];
  answers?: string[];
  decision?: [string, string];
}

const DISPATCH = join(import.meta.dir, "../../envoy/internal/dispatch");

const table = <Row>(path: string): Row[] =>
  JSON.parse(readFileSync(join(DISPATCH, path), "utf8")) as Row[];

const editor = await createHeadlessProof({ blockSchema: serverBlockSchema });

const parser = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "text",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

function blocksOf(text: string): [string, string][] {
  const types: string[] = [];
  editor.parseMarkdown(text).forEach((node) => {
    types.push(node.type.name);
  });
  const mark = text.startsWith("\ufeff") ? 1 : 0;
  const starts = parser
    .parse(text)
    .children.map(({ position }) =>
      text.slice(0, (position?.start.offset ?? 0) + mark).search(/[^\r\n]*$/)
    );
  return types.map((type, index) => [
    type,
    text.slice(starts[index], starts[index + 1]).replace(/[ \t\r\n]+$/, ""),
  ]);
}

const findPlaces = textPlaces(serverBlockSchema);

const placesOf = (markdown: string, place: Place = "whole"): TextPlaces =>
  findPlaces([{ markdown, place }])[0];

const cutter = (text: string) => {
  const bytes = Buffer.from(text);
  return (start: number, end: number): string => bytes.toString("utf8", start, end);
};

function standingIn(text: string, place?: Place) {
  const cut = cutter(text);
  const { code, links, questions, answers, decision } = placesOf(text, place);
  return {
    code: [...text.matchAll(/CORE-\d/g)].flatMap(({ 0: key, index }) => {
      const at = Buffer.byteLength(text.slice(0, index));
      return code.some(({ start, end }) => start <= at && at < end) ? [key] : [];
    }),
    links: links.map(({ open, close }) => cut(open, close)),
    questions: questions.map(({ id, copiedFrom }): [string, string] => [id, copiedFrom]),
    answers: answers.map(({ start, end }) => cut(start, end)),
    decision: decision && [String(decision.position), decision.type],
  };
}

test("the editor reads the small texts as their table says", () => {
  for (const row of table<SmallText>("text/testdata/cases/small-texts.json")) {
    const expected = {
      name: row.name,
      code: row.code ?? [],
      links: row.links ?? [],
      questions: row.questions ?? [],
      answers: row.answers ?? [],
      decision: row.decision,
    };
    expect({ name: row.name, blocks: row.refused ? row.blocks : blocksOf(row.text) }).toEqual({
      name: row.name,
      blocks: row.blocks,
    });
    expect({ name: row.name, ...standingIn(row.text) }).toEqual(expected);
    if (/^(---|\ufeff)/.test(row.text)) continue;
    expect({ name: row.name, ...standingIn(row.text, "inside") }).toEqual(expected);
  }
});

test("front matter and a byte order mark stand at the start of a document alone", () => {
  for (const [text, opening, inside] of [
    ["---\n`a`\n---\n\n`b`\n", ["`b`"], ["`a`", "`b`"]],
    ["\ufeff    é `a`\n", ["    é `a`"], ["`a`"]],
    ["\ufeff[é]: /u\n\n[é]\n", ["[é]"], []],
  ] as const) {
    for (const [place, want] of [
      ["whole", opening],
      ["opening", opening],
      ["inside", inside],
    ] as const) {
      const { code, links } = placesOf(text, place);
      const cut = cutter(text);
      const found = [
        ...code.map(({ start, end }) => cut(start, end)),
        ...links.map(({ open, close }) => cut(open, close)),
      ];
      expect({ text, place, found }).toEqual({ text, place, found: [...want] });
    }
  }
});

test("the words of a link end at its own bracket", () => {
  for (const [link, words] of [
    ["[a](/u)", "[a"],
    ["![a](/u)", "![a"],
    ['[a ![b](/b) c](/u "]")', "[a ![b](/b) c"],
    ["![a [b](/b)](/u)", "![a [b](/b)"],
    ["[a\\] é][d]", "[a\\] é"],
    ["[d]", "[d"],
    ["[d][]", "[d"],
  ]) {
    const text = `é ${link} é\n\n[d]: /u\n`;
    const [first] = placesOf(text).links;
    expect({
      link: cutter(text)(first.open, first.close),
      words: cutter(text)(first.open, first.words),
    }).toEqual({ link, words });
  }
});

test("the editor finds the asks that the block scan finds", () => {
  for (const row of table<{ name: string; lines: string[]; ids: string[] }>(
    "pmdoc/testdata/ask-block-scanner.json"
  )) {
    const ids = placesOf(row.lines.join("\n")).questions.map(({ id }) => id);
    expect({ name: row.name, ids }).toEqual({ name: row.name, ids: row.ids });
  }
});

test("the editor reads the lines of the fence cases as they say", () => {
  for (const row of table<{ name: string; text: string; line: number; reads: string }>(
    "text/testdata/cases/fences.json"
  )) {
    const lines = row.text.split("\n");
    const from = Buffer.byteLength(lines.slice(0, row.line).join("\n")) + Math.min(row.line, 1);
    const to = from + Math.max(Buffer.byteLength(lines[row.line]), 1);
    const code = placesOf(row.text).code.some(
      ({ start, end, block }) => block && start < to && from < end
    );
    expect({ name: row.name, line: row.line, code }).toEqual({
      name: row.name,
      line: row.line,
      code: row.reads !== "prose",
    });
  }
});

const UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS: Record<string, readonly string[]> = {
  "an indented line after a `:::` line whose attributes open no block": ["x `y`"],
  "a fence that closing colons do not end after a `:::` line that opens no block": [
    "~~~\nx",
    "`z`",
  ],
};

test("the editor finds the code of the code table", () => {
  const code = (text: string): string =>
    text.replace(/^(?:[\ufeff \t>]|- |-\t|\[\^[^\]]+\]:)+/, "").trimEnd();
  for (const row of table<{ name: string; body: string; code: string[] }>(
    "text/testdata/dispatch-code-ranges.json"
  )) {
    const cut = cutter(row.body);
    expect({
      name: row.name,
      code: placesOf(row.body).code.map(({ start, end }) => code(cut(start, end))),
    }).toEqual({
      name: row.name,
      code: [...(UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS[row.name] ?? row.code.map(code))],
    });
  }
});
