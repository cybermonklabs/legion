import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { formDocument, formOf } from "./markdown-forms.js";
import {
  constructDocument,
  deepDocument,
  emphasisDocument,
  heavyShapes,
  lazyDocument,
  mixedDocument,
  mutate,
  pick,
  random,
  type Text,
} from "./markdown-texts.js";

export interface ComparedTexts {
  readonly seed: number;
  readonly from: number;
  readonly count: number;
  readonly corpus: string;
}

const RULED_TYPES = [
  "ask",
  "check",
  "component",
  "conclusion",
  "plan_task",
  "reading",
  "requirement",
] as const;

const REFUSED_CONTENT = [
  "> no",
  "# Title",
  "***",
  "- a\n\n* b",
  "| a |\n| - |",
  "```\na\n```",
  ":::callout{}\na\n:::",
] as const;

const LONGEST_CHANGED = 6000;

const shapes = heavyShapes();
const corpora = new Map<string, readonly Text[]>();

function mixed(seed: number): number {
  let bits = Math.imul(seed ^ (seed >>> 16), 0x85ebca6b);
  bits = Math.imul(bits ^ (bits >>> 13), 0xc2b2ae35);
  return (bits ^ (bits >>> 16)) >>> 0;
}

function corpusIn(directory: string): readonly Text[] {
  let texts = corpora.get(directory);
  if (texts === undefined) {
    texts = readdirSync(directory)
      .filter((name) => name.endsWith(".md"))
      .sort()
      .map((name) => ({ id: name, md: readFileSync(join(directory, name), "utf8") }))
      .filter(({ md }) => md !== "" && md.length < LONGEST_CHANGED);
    corpora.set(directory, texts);
  }
  return texts;
}

function brokenDocument(seed: number): string {
  const next = random(seed);
  const lines = [
    `:::${pick(next, RULED_TYPES)}{#broken}`,
    ...pick(next, [[], ["Words", ""], ["Words", "", "- a", ""]]),
    ...pick(next, REFUSED_CONTENT).split("\n"),
    ":::",
  ];
  const [first, other] = pick(next, [
    ["", ""],
    ["", ""],
    ["> ", "> "],
    ["- ", "  "],
  ]);
  const block = lines.map((line, index) => (index === 0 ? first : other) + line).join("\n");
  return `${mixedDocument(seed).trimEnd()}\n\n${block}\n`;
}

function textAt(index: number, own: number, corpus: readonly Text[]): Text {
  const named = (name: string, md: string): Text => ({ id: `${name}:${own}`, md });
  const round = Math.floor(index / 20);
  switch (index % 20) {
    case 0:
    case 10:
      return named("broken", brokenDocument(own));
    case 1:
    case 11:
      return named("emphasis", emphasisDocument(own));
    case 2:
      return named("deep", deepDocument(own));
    case 3:
      return named("lazy", lazyDocument(own));
    case 4: {
      const [name, md] = shapes[round % shapes.length];
      return { id: `${name}:${round}`, md };
    }
    case 5:
    case 9:
    case 13:
    case 17: {
      const form = formOf(round * 4 + Math.floor((index % 20) / 4) - 1);
      return named(`form, ${form}`, formDocument(form, own));
    }
    case 6:
    case 12:
    case 18:
      return named("construct", constructDocument(own));
    case 7:
    case 14:
      return named("mixed", mixedDocument(own));
    default:
      return mutate(own, corpus);
  }
}

export function comparedTexts({ seed, from, count, corpus }: ComparedTexts): readonly Text[] {
  const texts = corpusIn(corpus);
  return Array.from({ length: count }, (_, at) =>
    textAt(from + at, mixed(seed + from + at), texts)
  );
}
