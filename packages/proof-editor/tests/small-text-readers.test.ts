import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof } from "../src/lib-headless.js";
import { applyParseRemarkPlugins } from "../src/remark-plugins.js";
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

interface Parsed {
  type: string;
  name?: string;
  ordered?: boolean | null;
  attributes?: Record<string, string>;
  position?: { start: { offset: number }; end: { offset: number } };
  children?: Parsed[];
}

interface Found extends Parsed {
  start: number;
  end: number;
  top: number;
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

function read(text: string): { top: Found[]; nodes: Found[] } {
  const mark = text.startsWith("\ufeff") ? 1 : 0;
  const top: Found[] = [];
  const nodes: Found[] = [];
  const walk = (node: Parsed, block: number): void => {
    const start = (node.position?.start.offset ?? 0) + mark;
    const end = (node.position?.end.offset ?? 0) + mark;
    const found = { ...node, start, end, top: block };
    nodes.push(found);
    if (top.length < block) top.push(found);
    for (const child of node.children ?? []) walk(child, block);
  };
  (parser.parse(text) as Parsed).children?.forEach((child, index) => {
    walk(child, index + 1);
  });
  return { top, nodes };
}

const isCode = (node: Parsed): boolean => node.type === "code" || node.type === "inlineCode";

const isAsk = (node: Parsed): boolean => node.type === "containerDirective" && node.name === "ask";

function questionsOf(nodes: readonly Found[]): [string, string][] {
  const questions = new Map<string, string>();
  for (const { attributes } of nodes.filter(isAsk)) {
    if (attributes?.id && !questions.has(attributes.id)) {
      questions.set(attributes.id, attributes.copied_from ?? "");
    }
  }
  return [...questions];
}

const answersOf = (asks: readonly Found[]): string[] =>
  asks.flatMap(({ attributes }) =>
    Object.entries(attributes ?? {})
      .filter(([name]) => name === "selected" || name === "answer")
      .map(([, value]) => value)
  );

function blockType(node: Parsed): string {
  if (node.type === "containerDirective") return node.name ?? "";
  if (node.type === "footnoteDefinition") return "footnote_definition";
  if (node.type === "list") return node.ordered ? "ordered_list" : "bullet_list";
  return node.type;
}

function blocksOf(text: string, top: readonly Found[]): [string, string][] {
  const types: string[] = [];
  editor.parseMarkdown(text).forEach((node) => {
    types.push(node.type.name);
  });
  const starts = top.map(({ start }, index) =>
    index === 0 ? 0 : text.slice(0, start).search(/[^\r\n]*$/)
  );
  return types.map((type, index) => [
    type,
    text.slice(starts[index], starts[index + 1]).replace(/[ \t\r\n]+$/, ""),
  ]);
}

test("the editor reads the small texts as their table says", () => {
  for (const row of table<SmallText>("text/testdata/cases/small-texts.json")) {
    const { top, nodes } = read(row.text);
    const code = nodes.filter(isCode);
    const ask = nodes.find(isAsk);
    const holder = ask && top[ask.top - 1];
    expect({
      name: row.name,
      blocks: row.refused ? row.blocks : blocksOf(row.text, top),
      code: [...row.text.matchAll(/CORE-\d/g)]
        .filter(({ index }) => code.some(({ start, end }) => start <= index && index < end))
        .map(([key]) => key),
      links: nodes
        .filter(({ type }) => /^(link|image)(Reference)?$/.test(type))
        .map(({ start, end }) => row.text.slice(start, end))
        .filter((link) => /^!?\[/.test(link)),
      questions: questionsOf(nodes),
      answers: answersOf(nodes.filter(isAsk)),
      decision: holder && [String(ask.top), blockType(holder)],
    }).toEqual({
      name: row.name,
      blocks: row.blocks,
      code: row.code ?? [],
      links: row.links ?? [],
      questions: row.questions ?? [],
      answers: (row.answers ?? []).map((answer) => answer.replaceAll("&#x22;", '"')),
      decision: row.decision,
    });
  }
});

test("the editor finds the asks that the block scan finds", () => {
  for (const row of table<{ name: string; lines: string[]; ids: string[] }>(
    "pmdoc/testdata/ask-block-scanner.json"
  )) {
    const ids = questionsOf(read(row.lines.join("\n")).nodes).map(([id]) => id);
    expect({ name: row.name, ids }).toEqual({ name: row.name, ids: row.ids });
  }
});

test("the editor reads the lines of the fence cases as they say", () => {
  for (const row of table<{ name: string; text: string; line: number; reads: string }>(
    "text/testdata/cases/fences.json"
  )) {
    const lines = row.text.split("\n");
    const from = lines.slice(0, row.line).join("\n").length + Math.min(row.line, 1);
    const to = from + Math.max(lines[row.line].length, 1);
    const code = read(row.text).nodes.some(
      ({ type, start, end }) => type === "code" && start < to && from < end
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
    const found = read(row.body).nodes.filter(isCode);
    expect({
      name: row.name,
      code: found.map(({ start, end }) => code(row.body.slice(start, end))),
    }).toEqual({
      name: row.name,
      code: [...(UNDER_A_DIRECTIVE_THAT_ONLY_THE_EDITOR_OPENS[row.name] ?? row.code.map(code))],
    });
  }
});
