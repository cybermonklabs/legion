import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { TextCounts } from "@legion/contracts/dispatch-editor-text";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withBlockIds } from "../src/lib-headless.js";
import {
  createServerText,
  type Piece,
  type Place,
  type Reading,
  type Run,
  type ServerText,
  type Writing,
} from "../src/server-text.js";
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
  if ("unreadable" in answer) throw new Error(answer.unreadable);
  return answer;
}

function writtenBack(reading: Reading): Writing | undefined {
  return reading.kind === "answered" ? reading.written : undefined;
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

  test("counts what it wrote as a reading of that text counts it", () => {
    const [reference] = blocksOf("word[^a] **b**\n\n[^a]: text\n");
    const table = blocksOf("| a | b |\n| --- | --- |\n| 1 | *2* |\n\n- [ ] one\n");
    const empty = blocksOf("");
    const runs: readonly Run[] = [
      { blocks: [reference], place: "inside", footnotes: ["a"] },
      { blocks: [reference], place: "inside" },
      { blocks: table, place: "whole", readBack: true },
      { blocks: table, place: "opening" },
      { blocks: empty, place: "inside" },
      { blocks: [], place: "whole" },
    ];
    for (const [index, answer] of text.writeRuns(runs).entries()) {
      if (answer.kind !== "written" || "unreadable" in answer) throw new Error("not read back");
      const { place, footnotes } = runs[index];
      const piece = { markdown: answer.markdown, place, footnotes, source: "stored" } as const;
      expect([index, answer.counts]).toEqual([index, read(piece).counts]);
    }
    const [defined, undefinedLabel] = text.writeRuns(runs) as readonly { counts: TextCounts }[];
    expect(defined.counts).not.toEqual(undefinedLabel.counts);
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

type PlacedBlock = readonly [path: string, type: string, id: string, from?: number, to?: number];

interface GoReading {
  readonly blocks?: readonly unknown[];
  readonly starts?: readonly number[];
  readonly open?: boolean;
  readonly refused?: string;
  readonly cells?: number;
  readonly source?: readonly PlacedBlock[];
}

interface GoAnswers {
  readonly texts: readonly {
    name: string;
    markdown: string;
    stored: GoReading;
    sent?: GoReading;
  }[];
  readonly pieces: readonly (Omit<Piece, "writeBack"> & { name: string; reading: GoReading })[];
}

const goAnswers = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/doctext/testdata/server-text.json", import.meta.url),
    "utf8"
  )
) as GoAnswers;

const fixtures = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
) as readonly { name: string; markdown: string }[];

const LINK_DEFINITION = /^\[[^^\]]+\]:/m;

function read(piece: Piece): Reading {
  return text.readPieces([piece])[0] as Reading;
}

function withoutUnsetAttributes(block: unknown): unknown {
  return JSON.parse(
    JSON.stringify(block, (key, value) => {
      if (
        value === null ||
        (key === "attrs" && Object.values(value).every((own) => own === null))
      ) {
        return undefined;
      }
      return value;
    })
  );
}

function expectAsInGo(name: string, piece: Piece, want: GoReading) {
  const { kind, blocks, starts, source, counts } = read(piece);
  const label = `${name}, ${piece.source}`;
  expect([label, kind]).toEqual([label, want.open ? "open" : "answered"]);
  if (want.blocks) {
    expect(blocks.map(withoutUnsetAttributes)).toEqual(want.blocks.map(withoutUnsetAttributes));
  }
  expect([label, starts]).toEqual([label, want.starts ?? []]);
  expect([label, counts.cells]).toEqual([label, want.cells ?? 0]);
  const placed = source.map(({ path, type, id }) => [path, type, id ?? ""].join(" "));
  const wantPlaced = (want.source ?? []).map((own) => own.slice(0, 3).join(" "));
  expect([label, ...placed]).toEqual([label, ...wantPlaced]);
  for (const [path, , , from, to = -1] of want.source ?? []) {
    const own = source.find((block) => block.path === path);
    if (from === undefined || own === undefined) continue;
    expect([label, path, own.from]).toEqual([label, path, from]);
    const closed = bytesOf(piece.markdown, own.from, own.to).endsWith(":::");
    if (closed) expect([label, path, own.to]).toEqual([label, path, to]);
  }
}

function labelsIn(blocks: readonly ProseMirrorNode[]): string[] {
  const labels: string[] = [];
  const look = (node: ProseMirrorNode) => {
    if (node.type.name === "footnote_definition") labels.push(node.attrs.label);
    node.forEach(look);
  };
  blocks.forEach(look);
  return labels;
}

describe("readPieces", () => {
  test("reads each text that Go reads, and places its blocks", () => {
    let compared = 0;
    for (const { name, markdown, stored, sent = stored } of goAnswers.texts) {
      if (stored.refused === undefined) {
        expectAsInGo(name, { markdown, place: "whole", source: "stored" }, stored);
        compared++;
      }
      if (sent.refused === undefined && !LINK_DEFINITION.test(markdown)) {
        expectAsInGo(name, { markdown, place: "whole", source: "sent" }, sent);
      }
    }
    expect(compared).toBeGreaterThan(400);
  });

  test("reads each piece that Go reads", () => {
    for (const { name, reading, ...piece } of goAnswers.pieces) {
      if (reading.refused === undefined && !LINK_DEFINITION.test(piece.markdown)) {
        expectAsInGo(name, piece, reading);
      }
    }
  });

  test("places each block where writeRuns wrote it", () => {
    const notPlaced = new Set([
      "list_item",
      "table_header_row",
      "table_row",
      "table_header",
      "table_cell",
    ]);
    const linesOf = (markdown: string, from: number, to: number) =>
      bytesOf(markdown, from, to).replace(/(?:\n[ \t>]*)+$/, "");
    for (const { name, markdown: given } of fixtures) {
      const answer = written({ blocks: blocksOf(given), place: "whole" });
      if (!answer.same) continue;
      const { markdown, offsets } = answer;
      const { source } = read({ markdown, place: "whole", source: "stored" });
      const cells = new Set(
        source.filter(({ type }) => /^table_(?:cell|header)$/.test(type)).map(({ path }) => path)
      );
      const places = source
        .filter(({ path, type }) => {
          return !notPlaced.has(type) && !cells.has(path.slice(0, path.lastIndexOf(".")));
        })
        .filter(({ from, to }) => from < to)
        .map(({ type, from, to }) => [type, from, linesOf(markdown, from, to)]);
      const wrote = offsets
        .filter(({ from, to }) => from < to)
        .map(({ type, from, to }) => [type, from, linesOf(markdown, from, to)]);
      expect([name, places]).toEqual([name, wrote]);
    }
  });

  test("a piece reads as in its document", () => {
    let compared = 0;
    for (const { name, markdown: given } of fixtures) {
      const { markdown, starts } = written({ blocks: blocksOf(given), place: "whole" });
      const { blocks } = read({ markdown, place: "whole", source: "stored" });
      if (blocks.length !== starts.length) continue;
      const footnotes = labelsIn(blocks);
      const pieces = starts.map((start, index): Piece => {
        const place = index === 0 ? "opening" : "inside";
        const own = bytesOf(markdown, start, starts[index + 2]);
        return { markdown: own, place, source: "stored", footnotes };
      });
      for (const [index, piece] of text.readPieces(pieces).entries()) {
        const same = blocks.slice(index, index + 2);
        const label = [name, index];
        const couldGoOn = index === 0 && blocks[0].type.name === "hr" && markdown.startsWith("---");
        expect([...label, piece.kind, ...piece.blocks.map(String)]).toEqual([
          ...label,
          couldGoOn ? "open" : "answered",
          ...same.map(String),
        ]);
        expect(piece.blocks.every((block, at) => block.eq(same[at]))).toBe(true);
        compared++;
      }
    }
    expect(compared).toBeGreaterThan(2000);
  });

  test("finds a footnote of the document by the label that its text shows", () => {
    const piece = { place: "inside", source: "stored", footnotes: ["a_b"] } as const;
    for (const markdown of ["x[^a_b]\n", "x[^a\\_b]\n"]) {
      const [block] = read({ ...piece, markdown }).blocks;
      expect([markdown, block.lastChild?.attrs.label]).toEqual([markdown, "a_b"]);
    }
  });

  test("counts bytes", () => {
    const lines = [
      "\u{1f9ea} e\u0301",
      "",
      "> \u{1f9ea} quoted",
      "",
      "last \u0000 words",
      "",
      "end",
    ];
    const wordsAt = (markdown: string, { starts, blocks }: Reading) =>
      starts.map(
        (start, index) =>
          bytesOf(markdown, start, starts[index + 1]).trim() === "" || blocks[index].type.name
      );
    for (const end of ["\n", "\r\n", "\r"]) {
      for (const mark of ["", "\ufeff"]) {
        const markdown = mark + lines.join(end) + end;
        const answer = read({ markdown, place: "whole", source: "stored" });
        expect(wordsAt(markdown, answer)).toEqual([
          "paragraph",
          "blockquote",
          "paragraph",
          "paragraph",
        ]);
        expect(answer.source.map(({ from, to }) => bytesOf(markdown, from, to))).toEqual([
          lines[0],
          lines[2],
          lines[2].slice(2),
          lines[4],
          lines[6],
        ]);
      }
    }
  });

  test("gives a block only the id that its text holds", () => {
    const callout = (id: string) => `:::callout{${id}kind="note" title="T"}\nhi\n:::\n`;
    const markdown = [callout("#one "), callout(""), callout("#one ")].join("\n");
    const { kind, source, blocks } = read({ markdown, place: "whole", source: "sent" });
    expect(kind).toBe("answered");
    expect(source.map(({ id }) => id)).toEqual(["one", null, null, null, "one", null]);
    expect(blocks.map(({ attrs }) => attrs.blockId)).toEqual(["one", null, "one"]);
  });

  test.each([
    ["- \n  > x\n\n>\n", ["0.0.0 paragraph 2-2", "0.0.1 blockquote 5-8", "1.0 paragraph 11-11"]],
    [
      "  | a | b\\|c |\n  | - | - |\n  | | d |\n",
      [
        "0.0.1 table_header 8-12",
        "0.1 table_row 29-36",
        "0.1.0 table_cell -1--1",
        "0.1.0.0 paragraph -1--1",
        "0.1.1.0 paragraph 33-34",
      ],
    ],
    [
      "- :::ask{#q}\n\n  - x\n  :::\n",
      ["0.0.0 paragraph 2-2", "0.0.1 ask 2-25", "0.0.1.0 paragraph 13-13"],
    ],
    ["- ```\n  x\n\n- b\n", ["0.0 list_item 0-9", "0.1 list_item 11-14"]],
  ])("places the blocks of %j, empty and unclosed ones too", (markdown, places) => {
    const { source } = read({ markdown, place: "whole", source: "stored" });
    expect(source.map(({ path, type, from, to }) => `${path} ${type} ${from}-${to}`)).toEqual(
      expect.arrayContaining(places)
    );
  });

  test("one refused piece leaves the others good", () => {
    const piece = { place: "whole", source: "stored" } as const;
    const good = { ...piece, markdown: "- one\n" };
    const unclosed = ':::callout{kind="note" title="T"}\nhi\n';
    const answers = text.readPieces([good, { ...piece, markdown: unclosed }, good]);
    expect(answers.map(({ kind }) => kind)).toEqual(["answered", "refused", "answered"]);
    expect(answers[2]).toEqual(answers[0]);
  });

  test("says that a piece needs the text behind it", () => {
    const callout = ':::callout{#c kind="note" title="T"}\nhi\n';
    const code = "```js\nlet a;\n";
    const kindOf = (markdown: string, place: Place) =>
      read({ markdown, place, source: "stored" }).kind;
    for (const end of ["", "\n", "\n\n"]) {
      for (const open of [
        code,
        `- a\n\n${code.replace(/^/gm, "  ")}`,
        callout,
        `${callout}\n${code}`,
      ]) {
        expect([open, kindOf(open + end, "inside")]).toEqual([open, "open"]);
        expect(["open", "answered"]).toContain(kindOf(open + end, "opening"));
      }
      expect(kindOf(`${code}\`\`\`${end}`, "inside")).toBe("answered");
      expect(kindOf(`${callout}:::${end}`, "inside")).toBe("answered");
    }
    expect(kindOf("---\na: 1\n", "opening")).toBe("open");
    expect(kindOf("---\na: 1\n", "inside")).toBe("answered");
    expect(kindOf(code, "whole")).toBe("answered");
    const tooDeep = `${"**".repeat(101)}a${"**".repeat(101)}\n`;
    expect(kindOf(`${tooDeep}\n${code}`, "inside")).toBe("refused");
    expect(kindOf(`---\n${tooDeep}`, "opening")).toBe("open");
  });

  test("names each typed block whose content breaks its rule", () => {
    const broken = (markdown: string) => {
      const answer = read({ markdown, place: "whole", source: "sent" });
      return answer.broken.map(({ type, id, line, broke }) => [type, id, line, broke]);
    };
    const ask = ':::ask{#q urgency="high" multiple="false"}\nWhich?\n\n- A\n- B\n\nMore.\n:::\n';
    expect(broken(`Text.\n\n${ask}`)).toEqual([["ask", "q", 3, expect.any(String)]]);
    expect(broken(`a\r\n\r\nb\rc\r\n\r\n${ask}`)).toEqual([["ask", "q", 6, expect.any(String)]]);
    expect(broken(ask.replace("\nMore.\n", ""))).toEqual([]);
    expect(broken(ask.replace("Which?\n\n", ""))).toEqual([
      ["ask", "q", 1, "a paragraph after its options"],
    ]);
    expect(broken(ask.replace("Which?\n\n", "").replace("\nMore.\n", ""))).toEqual([]);
  });

  test("places a typed block that it reads as text because its content breaks its rule", () => {
    const ask = ':::ask{#q urgency="med"}\nWhich?\n\n- A\n\nMore.\n:::\n';
    const quoted = `> ${ask.trimEnd().replaceAll("\n", "\n> ")}\n`;
    const places = (markdown: string) =>
      read({ markdown, place: "whole", source: "stored" }).source.map(
        ({ path, type, id, from, to, attributes }) => [
          path,
          type,
          id ?? "",
          bytesOf(markdown, from, to).slice(0, 7),
          ...(attributes === undefined ? [] : [attributes]),
        ]
      );
    expect(places(`a\n\n${ask}`)).toEqual([
      ["0", "paragraph", "", "a"],
      ["1", "ask", "q", ":::ask{", { urgency: "med" }],
      ["1.0", "paragraph", "", "Which?"],
      ["1.1", "bullet_list", "", "- A"],
      ["1.1.0", "list_item", "", "- A"],
      ["1.1.0.0", "paragraph", "", "A"],
      ["1.2", "paragraph", "", "More."],
    ]);
    expect(places(quoted).slice(0, 3)).toEqual([
      ["0", "blockquote", "", "> :::as"],
      ["0.0", "ask", "q", ":::ask{", { urgency: "med" }],
      ["0.0.0", "paragraph", "", "Which?"],
    ]);
  });

  test("writes back what it read, in the same call", () => {
    const piece = { place: "inside", source: "sent", writeBack: true } as const;
    const good = read({ ...piece, markdown: "* one\n* two\n" });
    expect(good).toMatchObject({
      written: { kind: "written", markdown: "- one\n- two\n", same: true },
    });
    const typed = read({ ...piece, markdown: ':::callout{kind="note" title="T"}\nhi\n:::\n' });
    expect(typed.kind).toBe("answered");
    expect(typed).not.toHaveProperty("written");
  });

  test("reads a piece once where only its last line breaks are written otherwise", () => {
    const reading = spyOn(text.editor, "parseMarkdown");
    const timesRead = (markdown: string) => {
      reading.mockClear();
      const answer = read({ markdown, place: "inside", source: "stored", writeBack: true });
      expect(writtenBack(answer)).toMatchObject({ same: true });
      return reading.mock.calls.length;
    };
    try {
      for (const end of ["", "\n", "\n\n\n"]) {
        expect([end, timesRead(`- a\n- b${end}`)]).toEqual([end, 1]);
        expect([end, timesRead(`~~~\na\n~~~${end}`)]).toEqual([end, 2]);
      }
    } finally {
      reading.mockRestore();
    }
  });

  test("writes a sent definition that nothing uses as words", () => {
    for (const address of ["/u", "https://example.com/a"]) {
      const markdown = `[a]: ${address}\n`;
      for (const place of ["whole", "inside"] as const) {
        const answer = read({ markdown, place, source: "sent", writeBack: true });
        expect(writtenBack(answer)).toMatchObject({ markdown: `\\${markdown}`, same: true });
      }
    }
  });

  test("names a written block without an id by its path", () => {
    const markdown = "a\n\n- one\n\n  > two\n-\n\n  - three\n\n| b |\n| - |\n| c |\n";
    const piece = { source: "stored", writeBack: true } as const;
    const reading = read({ ...piece, markdown, place: "whole" });
    const written = writtenBack(reading);
    if (written?.kind !== "written") throw new Error("nothing is written");
    expect(written.offsets.map(({ id, type }) => `${id} ${type}`)).toEqual([
      "/0 paragraph",
      "/1 bullet_list",
      "/1.0.0 paragraph",
      "/1.0.1 blockquote",
      "/1.0.1.0 paragraph",
      "/1.1.0 paragraph",
      "/1.2.0 paragraph",
      "/2 table",
    ]);
    const types = new Map(reading.source.map(({ path, type }) => [`/${path}`, type]));
    for (const { id, type } of written.offsets) expect([id, types.get(id)]).toEqual([id, type]);
    expect(writtenBack(read({ ...piece, markdown: "", place: "inside" }))).toMatchObject({
      markdown: "",
      starts: [0],
      offsets: [{ id: "/0", type: "paragraph", from: 0, to: 0 }],
    });
  });

  test("gives an empty paragraph one place, written and read", () => {
    const empty = ({ type, from, to }: { type: string; from: number; to: number }) =>
      type === "paragraph" && from === to;
    const placesIn = (markdown: string) => {
      const answer = read({ markdown, place: "whole", source: "stored", writeBack: true });
      const written = writtenBack(answer);
      if (written?.kind !== "written")
        throw new Error(`${JSON.stringify(markdown)} is not written`);
      return {
        markdown: written.markdown,
        written: written.offsets.filter(empty).map(({ id, from }) => `${id} ${from}`),
        read: answer.source.filter(empty).map(({ path, from }) => `/${path} ${Math.max(from, 0)}`),
      };
    };
    for (const given of [
      "",
      "- # a\n- \n",
      "- ***\n",
      "1. - x\n",
      "- - # a\n",
      "> - ```\n>   x\n>   ```\n",
      "> \n",
      "- > x\n",
      "- | a |\n  | - |\n",
      ':::ask{#a1 multiple="false" state="open" urgency="med"}\n- x\n:::\n',
      '- :::callout{#c1 kind="note" title="T"}\n  :::\n- a\n',
    ]) {
      const { markdown, written } = placesIn(given);
      expect(written).not.toEqual([]);
      expect([markdown, written]).toEqual([markdown, placesIn(markdown).read]);
    }
  });

  test("counts a text as its reading does", () => {
    for (const { markdown } of fixtures.filter((_, index) => index % 10 === 0)) {
      const { counts } = read({ markdown, place: "whole", source: "stored" });
      expect(text.countsOf(markdown, "whole")).toEqual(counts);
    }
  });
});
