import { beforeAll, describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { type ChangedBlock, EngineHost, sameTree, type WrittenBlock } from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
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

function stored(text: string): Stored {
  const read = host.call({ op: "read", markdown: text, ids }) as { doc: DocumentJSON };
  const { markdown } = host.call({ op: "write", doc: read.doc }) as { markdown: string };
  return { markdown, doc: documentFromJSON(editor.schema, read.doc) };
}

interface Written {
  readonly markdown: string;
  readonly block: ProseMirrorNode;
  readonly cut: boolean;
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

function change(op: "edit blocks" | "upload blocks", on: Stored, given: Partial<ChangedBlock>) {
  const asked = { from: 0, to: 0, with: "", markdown: on.markdown, ...given };
  const block = on.doc.child(0).toJSON() as DocumentJSON;
  const { parts } = host.call({ op, ids, blocks: [{ ...asked, block }] }) as {
    parts: readonly WrittenBlock[];
  };
  const answer = parts[0] as WrittenBlock;
  const content = Fragment.fromJSON(editor.schema, answer.content);
  if (answer.piece === undefined) {
    return { markdown: answer.markdown, block: content.child(0), cut: false };
  }
  const { start, inner, written } = answer.piece;
  return {
    markdown: on.markdown.slice(0, written.from) + answer.markdown + on.markdown.slice(written.to),
    block: on.doc.replace(start + inner.from, start + inner.to, new Slice(content, 0, 0)).child(0),
    cut: true,
  };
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
  expect({ about, markdown: cut.markdown }).toEqual({ about, markdown: whole.markdown });
  expect({ about, same: sameTree(cut.block, whole.block) }).toEqual({ about, same: true });
}

describe("a piece of a block", () => {
  test("keeps the word after a mark that ends in the same word", () => {
    const on = stored("before it a ~~bench orchards~~ orchards #while the gate stands open");
    const from = on.doc.textContent.indexOf("bench") + 1;
    const { markdown } = change("edit blocks", on, { from, to: from + 5, with: "gate" });
    expect(markdown).toBe("before it a ~~gate orchards~~ orchards #while the gate stands open");
  });

  test("gives the same block as the whole one, wherever the change stands", () => {
    const random = generator(20270102);
    const pick: Pick = (items) =>
      items[Math.floor(random() * items.length)] as (typeof items)[number];
    let marks = 0;
    const mark = () => `m${++marks}`;
    const counts = { cut: 0, whole: 0 };
    for (let round = 0; round < 70; round++) {
      const on = stored(blockOf(pick, mark));
      const textblocks: { from: number; to: number }[] = [];
      on.doc.descendants((node, position) => {
        if (node.isTextblock)
          textblocks.push({ from: position + 1, to: position + 1 + node.content.size });
      });
      for (let turn = 0; turn < 3; turn++) {
        const within = pick(textblocks);
        const at = within.from + Math.floor(random() * (within.to - within.from));
        const until = Math.min(at + pick([0, 0, 1, 4, 9, 20]), within.to);
        const line = Math.floor(random() * on.markdown.length);
        const edit = { from: at, to: until, with: pick(NEW) };
        const upload = {
          from: line,
          to: Math.min(line + pick([0, 1, 5]), on.markdown.length),
          with: pick(NEW),
        };
        for (const [op, given] of [
          ["edit blocks", edit],
          ["upload blocks", upload],
        ] as const) {
          const cut = either(() => change(op, on, given));
          const whole = either(() => change(op, on, { ...given, uncut: true }));
          expectSame(cut, whole, `${op} ${JSON.stringify(given)} in ${on.markdown}`);
          if (typeof cut !== "string") counts[cut.cut ? "cut" : "whole"]++;
        }
      }
    }
    expect(counts.cut).toBeGreaterThan(120);
  });
});

describe("the ids of new blocks", () => {
  const typed = ':::callout{kind="note" title="T"}\nInside.\n\n- one\n:::\n\nAfter it.';

  const read = (given?: readonly string[]) =>
    documentFromJSON(
      editor.schema,
      (host.call({ op: "read", markdown: typed, ids: given }) as { doc: DocumentJSON }).doc
    );

  test("come from the request, for the blocks whose Markdown holds one", () => {
    const found: [string, unknown][] = [];
    read(["c-1", "c-2"]).descendants((node) => {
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
    expect(() => read()).toThrow("the request brings 0 block ids, and needs more");
  });
});
