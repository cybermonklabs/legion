import { beforeAll, describe, expect, test } from "bun:test";
import { type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { firstMisread } from "../src/read-back.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import {
  type ChangedStretch,
  type Inside,
  readStretch,
  type StoredStretch,
  writeStretches,
} from "../src/stretch.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

const seed = Number(process.env.STRETCH_SEED ?? 20270102);
const rounds = Number(process.env.STRETCH_ROUNDS ?? 300);

function generator(from: number): () => number {
  let state = from;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 2 ** 32;
  };
}

const random = generator(seed);

function pick<Item>(items: readonly Item[]): Item {
  return items[Math.floor(random() * items.length)] as Item;
}

const WORDS = ["gate", "road", "the", "a", "who", "river", "early", "2", "and,", "it's", "é"];

const LONE = [
  ..."*_~`<>[]()|&\\#-+=!:.",
  ..."*a _a ~a `a <a [a (a !a a* a_ a~ a` a> a] a) a*b a_b a~b a`b ~~a a~~ **a a** __a a__".split(" "),
  ..."](u) b](u) b](u)c ![a <!-- --> </a <a> [^a [^a] [x] [ ] <https://a https://a.b a@b.c &amp; 1. a| |a".split(" "),
];

const marked = (words: string) =>
  pick([
    `**${words}**`,
    `~~${words}~~`,
    `*${words}*`,
    `\`${words}\``,
    `[${words}](https://example.test/a)`,
    `a**${words}**b`,
    `***${words}***`,
  ]);

let lone = 0;

const wordOf = () => (random() < lone ? pick(LONE) : pick(WORDS));

const wordsOf = (count: number) => Array.from({ length: count }, wordOf).join(" ");

const partOf = () => pick([wordsOf(1), wordsOf(2), wordsOf(3), marked(pick(WORDS)), marked(wordsOf(2))]);

const LINES: readonly ((line: string) => string)[] = [
  (line) => line,
  (line) => line,
  (line) => `- ${line}\n- other`,
  (line) => `- [ ] ${line}`,
  (line) => `> ${line}`,
  (line) => `:::callout{kind="note" title="T"}\n${line}\n:::`,
  (line) => `| ${line} | b |\n| --- | --- |\n| c | d |`,
];

const NEW = ["", "\n", "\n\n", "\n- a", "\n--- | ---", "  ", "# a", "- a"];

interface Stored {
  readonly markdown: string;
  readonly block: ProseMirrorNode;
}

function readWhole(markdown: string): ProseMirrorNode | undefined {
  const [read] = text.readPieces([{ markdown, source: "sent", place: "inside" }]);
  return read.kind === "answered" && read.blocks.length === 1 ? read.blocks[0] : undefined;
}

function stored(markdown: string): Stored | undefined {
  const block = readWhole(markdown);
  if (block === undefined) return undefined;
  const everyEscape = random() < 0.3;
  const [written] = text.writeRuns([{ blocks: [block], place: "inside", everyEscape }]);
  return written.kind === "written" && written.same ? { markdown: written.markdown, block } : undefined;
}

const sideOf = (char: string) =>
  /\s/.test(char) ? " " : /\d/.test(char) ? "0" : char === "" || /[\p{P}\p{S}]/u.test(char) ? "." : "a";

function signsAround(...lines: readonly ProseMirrorNode[]): string[] {
  return lines.flatMap((line) =>
    line.children
      .filter((node) => node.isText && !node.marks.some(({ type }) => type.name === "inlineCode"))
      .flatMap((node) =>
        [...(node.text ?? "")].flatMap((char, at, all) =>
          /[!-/:-@[-`{-~]/.test(char) ? [sideOf(all[at - 1] ?? "") + char + sideOf(all[at + 1] ?? "")] : []
        )
      )
  );
}

interface Found {
  readonly stored: StoredStretch;
  readonly at: number;
  readonly from: number;
  readonly to: number;
}

function stretchBetween({ markdown, block }: Stored, first: string, last: string): Found | undefined {
  const found: Found[] = [];
  const places = (own: string, starts: boolean, ends: boolean, end: number) => ({
    from: starts ? 0 : own.indexOf(`${first} `) + first.length,
    to: ends ? end : own.indexOf(` ${last}`) + 1,
  });
  block.descendants((node, position, parent) => {
    const flat = node.isTextblock ? node.textBetween(0, node.content.size, undefined, "\ufffc") : "";
    if (!flat.includes(`${first} `) || !flat.includes(` ${last}`)) return;
    add(node, position + 1, parent ?? block);
  });
  function add(line: ProseMirrorNode, at: number, parent: ProseMirrorNode) {
    const flat = line.textBetween(0, line.content.size, undefined, "\ufffc");
    const nested = line !== block;
    const starts = !nested && random() < 0.2;
    const ends = !nested && random() < 0.2;
    const inner = places(flat, starts, ends, line.content.size);
    const own = places(markdown, starts, ends, markdown.length);
    const around = [line.cut(0, inner.from), line.cut(inner.to)];
    const inside: Inside = {
      starts,
      ends,
      nested,
      cell: parent.type.name.startsWith("table"),
      signs: signsAround(...around),
      marks: around.flatMap((side) =>
        side.children.flatMap((node) => node.marks.map(({ type }) => type.name))
      ),
    };
    const words = { line: line.cut(inner.from, inner.to), markdown: markdown.slice(own.from, own.to) };
    found.push({ stored: { ...words, inside }, at: at + inner.from, ...own });
  }
  if (block.isTextblock) add(block, 0, block);
  return found[0];
}

describe("a stretch of a paragraph", () => {
  test("gives the same block as the whole one", () => {
    const taken = { uploads: 0, all: 0 };
    const wrong: string[] = [];
    for (let round = 0; round < rounds; round++) {
      lone = pick([0.05, 0.15, 0.3]);
      const line = [partOf(), "m1", partOf(), partOf(), "m2", partOf(), partOf()].join(" ");
      const on = stored(pick(LINES)(line));
      const found = on && stretchBetween(on, "m1", "m2");
      if (on === undefined || found === undefined) continue;
      for (let turn = 0; turn < 4; turn++) {
        const old = found.stored.markdown;
        lone = pick([0.05, 0.3]);
        const middle = pick([partOf(), `${partOf()} ${partOf()}`, `a${pick(NEW)}`, `${pick(NEW)}a`]);
        const sent = pick([
          ` ${middle} `,
          old.replace(pick(old.split(" ")), () => middle),
        ]).slice(found.stored.inside.starts ? 1 : 0);
        taken.all++;
        const words = readStretch(text, found.stored, sent);
        const [cut] = (words && writeStretches(text, [{ stored: found.stored, words }])) ?? [];
        if (cut === undefined) continue;
        taken.uploads++;
        const size = found.stored.line.content.size;
        const block = on.block.isTextblock
          ? on.block.replace(found.at, found.at + size, new Slice(cut.line.content, 0, 0))
          : on.block.replace(found.at, found.at + size, new Slice(cut.line.content, 0, 0));
        const around = (by: string) => on.markdown.slice(0, found.from) + by + on.markdown.slice(found.to);
        for (const [what, whole] of [
          ["as sent", around(sent)],
          ["as written", around(cut.markdown)],
        ]) {
          const read = readWhole(whole);
          const reason = read === undefined ? "no block" : firstMisread(block, read)?.reason;
          if (reason !== undefined) wrong.push(`${what}: ${JSON.stringify({ stored: on.markdown, old, sent, written: cut.markdown, reason })}`);
        }
      }
    }
    console.log(taken, wrong.length, wrong.slice(0, 25).join("\n"));
    expect(wrong.length).toBe(0);
  }, 600_000);
});
