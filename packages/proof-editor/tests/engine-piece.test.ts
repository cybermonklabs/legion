import { beforeAll, describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { Transform } from "@milkdown/prose/transform";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import {
  type Change,
  type ChangedBlock,
  EngineHost,
  sameTree,
  type WrittenBlock,
} from "../src/engine-host.js";
import type { Range } from "../src/engine-piece.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { withoutUnwrittenMarks } from "../src/read-back.js";
import { serverBlockSchema } from "./block-schema-fixture";

const ids = Array.from({ length: 64 }, (_, index) => `b-new-${index}`);

let host: EngineHost;
let editor: HeadlessProofEditor;

beforeAll(async () => {
  host = await EngineHost.create(serverBlockSchema);
  editor = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

interface Stored {
  readonly markdown: string;
  readonly doc: ProseMirrorNode;
}

function read(markdown: string, given: readonly string[] = ids): DocumentJSON {
  return (host.call({ op: "read", markdown, ids: given }) as { doc: DocumentJSON }).doc;
}

function stored(text: string): Stored {
  const doc = read(text);
  const { markdown } = host.call({ op: "write", doc }) as { markdown: string };
  return { markdown, doc: documentFromJSON(editor.schema, doc) };
}

interface Written {
  readonly markdown: string;
  readonly block: ProseMirrorNode;
  readonly pieces: number;
}

const WORDS = ["gate", "road", "the", "a", "who", "river", "early", "1.", "-", "#", "and,", "2"];

const NEW = [
  "gate",
  "",
  "**",
  "`",
  "the early road",
  "[",
  "*a*",
  "~~",
  "1. ",
  "# ",
  "_",
  "\\",
  "| ",
];

const PAIRS: readonly (readonly [string, string])[] = [
  [" **gate ", " road** "],
  [" *gate ", " road* "],
  [" `gate ", " road` "],
  [" ~~gate ", " road~~ "],
  [" [gate ", " road](https://example.test) "],
  [" <a ", " b> "],
  [" <!-- gate ", " road --> "],
];

const MARKED: readonly ((words: string) => string)[] = [
  (words) => `**${words}**`,
  (words) => `~~${words}~~`,
  (words) => `*${words}*`,
  (words) => `\`${words}\``,
  (words) => `[${words}](https://example.test/the "a road")`,
];

const BLOCKS: readonly ((line: () => string) => string)[] = [
  (line) => line(),
  (line) => `## ${line()}`,
  (line) => `- ${line()}\n- ${line()}\n\n  ${line()}`,
  (line) => `1. ${line()}\n2. ${line()}`,
  (line) => `> ${line()}\n>\n> ${line()}`,
  (line) => `:::callout{kind="note" title="T"}\n${line()}\n:::`,
  (line) => `| ${line()} | b |\n| --- | --- |\n| ${line()} | ${line()} |`,
];

type Pick = <Item>(items: readonly Item[]) => Item;

function blockOf(pick: Pick, mark: () => string): string {
  const line = () =>
    Array.from({ length: 3 }, () => {
      const last = pick(WORDS.slice(0, 7));
      const marked = pick(MARKED)(`${pick(WORDS.slice(0, 7))} ${last}`);
      return `${mark()} ${pick(WORDS)} ${marked} ${last} ${pick(WORDS)} ${mark()} ${pick(WORDS)}`;
    }).join(" ");
  return pick(BLOCKS)(line);
}

function generator(seed: number): () => number {
  let state = seed;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 2 ** 32;
  };
}

function change(
  op: "edit blocks" | "upload blocks",
  on: Stored,
  changes: readonly Change[],
  given: Partial<ChangedBlock> = {}
): Written {
  const block = on.doc.child(0).toJSON() as DocumentJSON;
  const { parts } = host.call({
    op,
    ids,
    blocks: [{ block, markdown: on.markdown, changes, ...given }],
  }) as { parts: readonly WrittenBlock[] };
  const answer = parts[0] as WrittenBlock;
  const content = (own: readonly unknown[]) => Fragment.fromJSON(editor.schema, own);
  if (answer.pieces === undefined) {
    return { markdown: answer.markdown, block: content(answer.content).child(0), pieces: 0 };
  }
  let { markdown, doc } = on;
  for (const piece of [...answer.pieces].reverse()) {
    const { start, inner, written } = piece;
    markdown = markdown.slice(0, written.from) + piece.markdown + markdown.slice(written.to);
    doc = doc.replace(
      start + inner.from,
      start + inner.to,
      new Slice(content(piece.content), 0, 0)
    );
  }
  return { markdown, block: doc.child(0), pieces: answer.pieces.length };
}

function changesIn(within: Range, count: number, pick: Pick, random: () => number): Change[] {
  const places = Array.from(
    { length: count },
    () => within.from + Math.floor(random() * (within.to - within.from))
  ).sort((a, b) => a - b);
  const pair = count > 1 ? pick([...PAIRS, undefined, undefined]) : undefined;
  return places.map((from, index) => {
    const end = places[index + 1] ?? within.to;
    const to = Math.min(from + pick([0, 0, 1, 4, 9, 20]), end);
    const paired = index === 0 ? pair?.[0] : index === count - 1 ? pair?.[1] : undefined;
    return { from, to, with: paired ?? pick(NEW) };
  });
}

const UNWRITTEN = ["proofComment", "proofSuggestion", "proofAuthored", "dispatchAsk"];

function textblocksIn(doc: ProseMirrorNode): Range[] {
  const found: Range[] = [];
  doc.descendants((node, position) => {
    if (node.isTextblock) found.push({ from: position + 1, to: position + 1 + node.content.size });
  });
  return found;
}

function withUnwrittenMark({ markdown, doc }: Stored, name: string, { from, to }: Range): Stored {
  const mark = editor.schema.marks[name].create({ id: `${name}-${from}` });
  return { markdown, doc: new Transform(doc).addMark(from, to, mark).doc };
}

function withBlockIds({ markdown, doc }: Stored): Stored {
  const named = new Transform(doc);
  doc.descendants((node, position) => {
    if ("blockId" in node.attrs) named.setNodeAttribute(position, "blockId", `b-${position}`);
  });
  return { markdown, doc: named.doc };
}

function either(run: () => Written): Written | string {
  try {
    return run();
  } catch (error) {
    return error instanceof Error ? "refused" : "thrown";
  }
}

function expectSame(cut: Written | string, whole: Written | string, about: string) {
  if (typeof cut === "string" || typeof whole === "string") {
    expect({ about, answer: cut }).toEqual({ about, answer: whole });
    return;
  }
  if (cut.markdown !== whole.markdown) {
    const again = documentFromJSON(editor.schema, read(cut.markdown));
    expect({ about, markdown: cut.markdown, same: sameTree(again.child(0), whole.block) }).toEqual({
      about,
      markdown: cut.markdown,
      same: true,
    });
  }
  expect({ about, same: sameTree(cut.block, whole.block) }).toEqual({ about, same: true });
}

describe("a piece of a block", () => {
  test("keeps the word after a mark that ends in the same word", () => {
    const on = stored("before it a ~~bench orchards~~ orchards #while the gate stands open");
    const from = on.doc.textContent.indexOf("bench") + 1;
    const { markdown } = change("edit blocks", on, [{ from, to: from + 5, with: "gate" }]);
    expect(markdown).toBe("before it a ~~gate orchards~~ orchards #while the gate stands open");
  });

  test("is cut for each change that stands apart from the others", () => {
    const between = "and a quiet road past the gate ".repeat(9);
    const on = stored(`The first lantern ${between}the last lantern.`);
    const changes = ["first", "last"].map((word) => {
      const from = on.doc.textContent.indexOf(word) + 1;
      return { from, to: from + word.length, with: "**new**" };
    });
    const { markdown, pieces } = change("edit blocks", on, changes);
    expect(markdown).toBe(`The **new** lantern ${between}the **new** lantern.`);
    expect(pieces).toBe(2);
  });

  test("gives the same block as the whole one, wherever the changes stand", () => {
    const random = generator(20270102);
    const pick: Pick = (items) =>
      items[Math.floor(random() * items.length)] as (typeof items)[number];
    let marks = 0;
    const mark = () => `m${++marks}`;
    const counts: [number, number, number] = [0, 0, 0];
    for (let round = 0; round < 70; round++) {
      const on = stored(blockOf(pick, mark));
      const textblocks = textblocksIn(on.doc);
      for (let turn = 0; turn < 3; turn++) {
        const within = pick(textblocks);
        const edits = changesIn(within, pick([1, 1, 2, 3]), pick, random);
        const uploads = changesIn(
          { from: 0, to: on.markdown.length },
          pick([1, 1, 2, 3]),
          pick,
          random
        );
        for (const [op, changes] of [
          ["edit blocks", edits],
          ["upload blocks", uploads],
        ] as const) {
          const cut = either(() => change(op, on, changes));
          const whole = either(() => change(op, on, changes, { uncut: true }));
          expectSame(cut, whole, `${op} ${JSON.stringify(changes)} in ${on.markdown}`);
          if (typeof cut !== "string") counts[Math.min(cut.pieces, 2)]++;
        }
      }
    }
    expect(counts[1]).toBeGreaterThan(100);
    expect(counts[2]).toBeGreaterThan(20);
  });
});

describe("the marks that Markdown does not hold", () => {
  test("change neither the text nor the pieces, and stay", () => {
    const random = generator(8402);
    const pick: Pick = (items) =>
      items[Math.floor(random() * items.length)] as (typeof items)[number];
    let marks = 0;
    let pieces = 0;
    for (let round = 0; round < 60; round++) {
      const plain = stored(blockOf(pick, () => `m${++marks}`));
      const within = pick(textblocksIn(plain.doc));
      const edits = changesIn(within, pick([1, 1, 2]), pick, random);
      const on = [edits[0], ...changesIn(within, 2, pick, random)].reduce(
        (marked, { from, to }) =>
          withUnwrittenMark(marked, pick(UNWRITTEN), { from, to: Math.min(to + 3, within.to) }),
        plain
      );
      const uploads = changesIn({ from: 0, to: plain.markdown.length }, 1, pick, random);
      for (const [op, changes] of [
        ["edit blocks", edits],
        ["upload blocks", uploads],
      ] as const) {
        const about = `${op} ${JSON.stringify(changes)} in ${plain.markdown}`;
        const want = either(() => change(op, plain, changes));
        const got = either(() => change(op, on, changes));
        if (typeof want === "string" || typeof got === "string") {
          expect({ about, got }).toEqual({ about, got: want });
          continue;
        }
        const same = sameTree(withoutUnwrittenMarks(got.block), want.block);
        expect({ about, ...got, block: same }).toEqual({ about, ...want, block: true });
        pieces += got.pieces;
        if (op === "upload blocks") continue;
        const whole = change(op, on, changes, { uncut: true });
        expect({ about, same: sameTree(got.block, whole.block) }).toEqual({ about, same: true });
      }
    }
    expect(pieces).toBeGreaterThan(40);
  });

  test.each([
    "- same words here\n- same words here",
    "| a | b |\n| --- | --- |\n| same words here | same words here |",
  ])("stay with the one of two equal paragraphs that holds them: %j", (markdown) => {
    const plain = withBlockIds(stored(markdown));
    const [first, second] = textblocksIn(plain.doc).filter(
      ({ from, to }) => plain.doc.textBetween(from, to) === "same words here"
    );
    const on = withUnwrittenMark(plain, "proofComment", first);
    for (const { from } of [first, second]) {
      const at = { from: from + 5, to: from + 10 };
      const { block } = change("edit blocks", on, [{ ...at, with: "letters" }]);
      const marks = on.doc.resolve(at.from + 1).marks();
      const letters = editor.schema.text("letters", marks);
      const want = new Transform(on.doc).replaceWith(at.from, at.to, letters).doc.child(0);
      expect(block.toJSON()).toEqual(want.toJSON());
    }
  });
});

describe("the ids of new blocks", () => {
  const typed = ':::callout{kind="note" title="T"}\nInside.\n\n- one\n:::\n\nAfter it.';

  const readTyped = (given: readonly string[]) =>
    documentFromJSON(editor.schema, read(typed, given));

  test("come from the request, for the blocks whose Markdown holds one", () => {
    const found: [string, unknown][] = [];
    readTyped(["c-1", "c-2"]).descendants((node) => {
      if (node.isBlock) found.push([node.type.name, node.attrs.blockId]);
    });
    expect(found).toEqual([
      ["callout", "c-1"],
      ["paragraph", null],
      ["bullet_list", null],
      ["list_item", null],
      ["paragraph", null],
      ["paragraph", null],
    ]);
  });

  test("are not made up when the request brings too few", () => {
    expect(() => readTyped([])).toThrow("the request brings 0 block ids, and needs more");
  });
});
