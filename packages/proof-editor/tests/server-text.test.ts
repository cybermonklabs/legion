import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withBlockIds } from "../src/lib-headless.js";
import { createServerText, type Run, type ServerText, type Writing } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

function blocksOf(markdown: string): readonly ProseMirrorNode[] {
  let taken = 0;
  return withBlockIds(text.editor.parseMarkdown(markdown), () => `b${++taken}`).children;
}

function write(run: Run): Writing {
  return text.writeRuns([run])[0] as Writing;
}

function written(run: Run) {
  const answer = write(run);
  if (answer.kind !== "written") throw new Error(answer.reason);
  return answer;
}

function bytesOf(markdown: string, from: number, to?: number): string {
  return Buffer.from(markdown).subarray(from, to).toString();
}

describe("writeRuns", () => {
  test("writes a table and a list as they stand in their document", () => {
    const markdown =
      "- one\n- two\n\n  - below\n\n| a | b |\n| :--- | ---: |\n| 1 | 2 |\n\n1. first\n2. second\n";
    const blocks = blocksOf(markdown);
    expect(written({ blocks, place: "whole" })).toMatchObject({
      markdown,
      same: true,
      starts: [0, 24, 61],
    });
    expect(written({ blocks: blocks.slice(1, 2), place: "inside" })).toMatchObject({
      markdown: "| a | b |\n| :--- | ---: |\n| 1 | 2 |\n",
      same: true,
      starts: [0],
    });
  });

  test("gives a list the marker that it has after the lists before it", () => {
    const [first, second, third] = blocksOf("- one\n\n* two\n\n- three\n");
    const marker = (before?: readonly ProseMirrorNode[]) =>
      written({ blocks: [third], place: "inside", before }).markdown;
    expect(marker()).toBe("- three\n");
    expect(marker([second])).toBe("* three\n");
    expect(marker([first, second])).toBe("- three\n");
  });

  test("counts bytes", () => {
    const blocks = blocksOf("h\u00e9llo \u{1f9ea} e\u0301\n\n> \u{1f9ea} quoted\n\nlast\n");
    const answer = written({ blocks, place: "whole" });
    const pieces = answer.starts.map((start, index) =>
      bytesOf(answer.markdown, start, answer.starts[index + 1])
    );
    expect(pieces).toEqual([
      "h\u00e9llo \u{1f9ea} e\u0301\n\n",
      "> \u{1f9ea} quoted\n\n",
      "last\n",
    ]);
    expect(
      answer.offsets.map(({ type, from, to }) => [type, bytesOf(answer.markdown, from, to)])
    ).toEqual([
      ["paragraph", "h\u00e9llo \u{1f9ea} e\u0301"],
      ["blockquote", "> \u{1f9ea} quoted"],
      ["paragraph", "\u{1f9ea} quoted"],
      ["paragraph", "last"],
    ]);
  });

  test("places each block that stands in another", () => {
    const blocks = blocksOf(
      '[^2]:\n\n- [ ] task\n\n  > quoted\n  > twice\n- \n\n:::callout{#c1 kind="note"}\nInside.\n\n- item\n:::\n\n| a |\n| --- |\n| 1 |\n\n[^1]: note\n\n    more\n'
    );
    const { markdown, offsets, same } = written({ blocks, place: "inside" });
    expect(same).toBe(true);
    expect(offsets.map(({ type, from, to }) => [type, bytesOf(markdown, from, to)])).toEqual([
      ["footnote_definition", "[^2]: "],
      ["paragraph", ""],
      ["bullet_list", "- [ ] task\n\n  > quoted twice\n-"],
      ["paragraph", "task"],
      ["blockquote", "> quoted twice"],
      ["paragraph", "quoted twice"],
      ["paragraph", ""],
      ["callout", ':::callout{#c1 kind="note" title}\nInside.\n\n- item\n:::'],
      ["paragraph", "Inside."],
      ["bullet_list", "- item"],
      ["paragraph", "item"],
      ["table", "| a |\n| --- |\n| 1 |"],
      ["footnote_definition", "[^1]: note\n\n    more"],
      ["paragraph", "note"],
      ["paragraph", "more"],
    ]);
  });

  test("keeps a footnote reference that the document defines elsewhere", () => {
    const [paragraph] = blocksOf("word[^Note]\n\n[^Note]: text\n");
    const run = { blocks: [paragraph], place: "inside" } as const;
    expect(written({ ...run, footnotes: ["note"] })).toMatchObject({
      markdown: "word[^Note]\n",
      same: true,
    });
    expect(written(run)).toMatchObject({ markdown: "word[^Note]\n", same: false });
  });

  test("writes every escape for words that other words will stand beside", () => {
    const run = { blocks: blocksOf("a \\~\\~gate **b**\n"), place: "inside" } as const;
    expect(written(run)).toMatchObject({ markdown: "a ~~gate **b**\n", same: true });
    const everyEscape = written({ ...run, everyEscape: true });
    expect(everyEscape).toMatchObject({ markdown: "a \\~\\~gate **b**\n", same: true });
    expect(written(run).markdown).toBe("a ~~gate **b**\n");
  });

  test("writes the blocks that stand in a block of their own type", () => {
    const [decision] = blocksOf("::::decision{#d1}\nWhich?\n\n:::reading{#r1}\nThis.\n:::\n::::\n");
    expect(written({ blocks: decision.children, place: "inside" })).toMatchObject({
      markdown: "Which?\n\n:::reading{#r1}\nThis.\n:::\n",
      same: true,
    });
  });

  test("writes nothing for no blocks and for one empty paragraph", () => {
    const nothing = { kind: "written", markdown: "", same: true };
    expect(write({ blocks: [], place: "inside" })).toMatchObject({ ...nothing, starts: [] });
    for (const place of ["whole", "opening", "inside"] as const) {
      expect(write({ blocks: blocksOf(""), place })).toMatchObject({ ...nothing, starts: [0] });
    }
  });

  test("one refused run leaves the others good", () => {
    const callout = text.editor.parseMarkdown(':::callout{kind="note"}\nhi\n:::').children;
    const blocks = blocksOf("- one\n");
    const run = { blocks, place: "inside" } as const;
    const answers = text.writeRuns([run, { ...run, blocks: callout }, run]);
    expect(answers.map(({ kind }) => kind)).toEqual(["written", "refused", "written"]);
    expect(answers[2]).toEqual(answers[0]);
    expect(answers[1]).toMatchObject({ reason: 'typed block "callout" is missing blockId' });
  });

  test("gives the blocks of the one reading that decides whether the text reads the same", () => {
    const list = blocksOf("- one\n")[0];
    const item = list.child(0);
    const spread = list.copy(
      list.content.replaceChild(0, item.type.create({ ...item.attrs, spread: true }, item.content))
    );
    const reading = spyOn(text.editor, "parseMarkdown");
    try {
      const answer = written({ blocks: [spread], place: "inside", readBack: true });
      expect(reading).toHaveBeenCalledTimes(1);
      expect(answer).toMatchObject({
        markdown: "- one\n",
        same: false,
        misread: "a list item reads back with spread false, not true",
      });
      const again = written({ blocks: answer.read ?? [], place: "inside", readBack: true });
      expect(reading).toHaveBeenCalledTimes(2);
      expect(again.same).toBe(true);
      expect(again.read?.[0].eq(answer.read?.[0] as ProseMirrorNode)).toBe(true);
    } finally {
      reading.mockRestore();
    }
  });
});
