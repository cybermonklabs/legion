import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { EngineHost } from "../src/engine-host.js";
import { engineReader } from "../src/engine-reader.js";
import { everyEscapeHandlers } from "../src/markdown-writer.js";
import { createServerText, type Place, type ServerText } from "../src/server-text.js";
import { EVERY_ESCAPE_BYTES } from "../src/server-writing.js";
import { utf8Length } from "../src/utf8-offsets.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

function written(markdown: string) {
  const { blocks } = text.readPieces([{ markdown, place: "whole", source: "stored" }])[0];
  const [answer] = text.writeRuns([{ blocks, place: "whole" }]);
  if (answer.kind !== "written") throw new Error(answer.reason);
  return answer;
}

describe("a list right under a table in a list item", () => {
  const TABLE = "- o\n  | a |\n  | --- |\n";

  test.each([
    [`${TABLE}  1. *\n`, `${TABLE}  1. -\n`],
    [`${TABLE}  1.     code\n`, `${TABLE}  1. \`\`\`\n     code\n     \`\`\`\n`],
  ])("%j keeps its first block on the line of its item", (given, markdown) => {
    expect(written(given)).toMatchObject({ markdown, same: true });
  });

  test("stands under a blank line where it could be a row", () => {
    const { blocks } = text.readPieces([
      { markdown: `${TABLE}  1. x\n`, place: "whole", source: "stored" },
    ])[0];
    const json = JSON.stringify(blocks[0].toJSON()).replace('"order":1', '"order":2');
    const list = text.editor.schema.nodeFromJSON(JSON.parse(json));
    expect(text.writeRuns([{ blocks: [list], place: "whole" }])[0]).toMatchObject({
      markdown: `${TABLE}\n  2. x\n`,
      misread: "a list item reads back with spread true, not false",
    });
  });
});

describe("blocks of an item without blank lines", () => {
  const words = (value: string) => ({
    type: "paragraph",
    content: [{ type: "text", text: value }],
  });
  const list = (spread: boolean, ...content: object[]) => ({
    type: "bullet_list",
    attrs: { spread: false },
    content: [{ type: "list_item", attrs: { spread }, content }],
  });
  const quote = { type: "blockquote", content: [words("q")] };

  test.each([
    ["a paragraph behind a list", [list(false, words("b")), words("c")], "  - b\n\n  c\n"],
    ["a paragraph behind a quote", [quote, words("c")], "  > q\n\n  c\n"],
    ["two quotes", [quote, quote], "  > q\n\n  > q\n"],
  ])("%s stand apart", (_name, content, markdown) => {
    const written = (spread: boolean) => {
      const block = text.editor.schema.nodeFromJSON(list(spread, words("a"), ...content));
      return text.writeRuns([{ blocks: [block], place: "whole" }])[0];
    };
    expect(written(false)).toMatchObject({
      markdown: `- a\n${markdown}`,
      misread: "a list item reads back with spread true, not false",
    });
    expect(written(true)).toMatchObject({ same: true });
  });
});

describe("an item that holds an empty paragraph", () => {
  const words = (value: string) => ({
    type: "paragraph",
    content: [{ type: "text", text: value }],
  });
  const empty = { type: "paragraph" };
  const heading = { type: "heading", attrs: { level: 2 }, content: [{ type: "text", text: "h" }] };
  const item = (spread: boolean, ...content: object[]) => ({
    type: "list_item",
    attrs: { spread },
    content,
  });
  const list = (...content: object[]) => ({
    type: "bullet_list",
    attrs: { spread: false },
    content,
  });
  const writtenAs = (block: object) => {
    const blocks = [text.editor.schema.nodeFromJSON(block)];
    return text.writeRuns([{ blocks, place: "whole" }])[0];
  };

  test.each([
    ["before its words", list(item(false, empty, words("a"))), "- a\n"],
    ["before a heading", list(item(false, empty, heading, empty, heading)), "- ## h\n  ## h\n"],
    [
      "behind its words",
      list(item(false, words("a"), empty, list(item(false, words("b")))), item(false, words("c"))),
      "- a\n  - b\n- c\n",
    ],
    ["at its end", list(item(false, words("a"), empty), item(false, words("b"))), "- a\n- b\n"],
    ["and nothing else", list(item(false, empty, empty), item(false, words("b"))), "-\n- b\n"],
  ])("%s is written without it", (_name, block, markdown) => {
    expect(writtenAs(block)).toMatchObject({ markdown, same: true });
  });

  test("that it opens with is written without the item's box", () => {
    const task = (...content: object[]) => ({
      type: "list_item",
      attrs: { checked: true, spread: false },
      content,
    });
    const quote = { type: "blockquote", content: [words("b")] };
    for (const [block, markdown] of [
      [list(task(empty, words("a"))), "- a\n"],
      [list(task({ type: "paragraph", content: [{ type: "hardbreak" }] }, words("a"))), "- a\n"],
      [list(task(empty, quote)), "- > b\n"],
      [list(task(empty, empty)), "-\n"],
      [list(task(words("a"), empty)), "- [x] a\n"],
      [list(item(false, words("a"), list(task(empty)), words("b"))), "- a\n\n  -\n  b\n"],
    ] as const) {
      expect((writtenAs(block) as { markdown: string }).markdown).toBe(markdown);
    }
  });

  test("has no blank line behind it inside another item", () => {
    const empties = list(item(false, empty));
    const quote = { type: "blockquote", content: [empties, words("b")] };
    for (const [block, markdown] of [
      [list(item(false, empty, quote)), "- > -\n  > b\n"],
      [list(item(false, words("a"), quote)), "- a\n  >\n  > -\n  > b\n"],
      [list(item(false, words("a"), empties, words("b"))), "- a\n\n  -\n  b\n"],
      [quote, "> -\n>\n> b\n"],
    ] as const) {
      expect((writtenAs(block) as { markdown: string }).markdown).toBe(markdown);
    }
  });

  test.each([
    "- a\n- > b\n\n  c\n",
    "- a\n  1. > b\n",
    "- a\n  - b\n- c\n  1. ```\n     d\n     ```\n",
    "1. a\n\n   b\n\n2. ***\n\n   - c\n\n   d\n",
    "- a\n- - > b\n",
    "- a\n  - [^b]: c\n",
    "- | a |\n  | --- |\n",
    '- a\n\n  - :::callout{#c1 kind="note" title="b"}\n    a\n    :::\n\n    z\n',
  ])("%j keeps the block behind it on the line of the marker", (markdown) => {
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  });

  test.each([
    ["a task", "- [ ]\n  > b\n"],
    ["a list that cannot stand under words", "- a\n\n  -\n    3. b\n"],
  ])("keeps the block of %s on the next line", (_name, markdown) => {
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  });

  test("starts a quote on a line of its own where its list cannot follow words", () => {
    const quote = (block: object) => ({ type: "blockquote", content: [block] });
    const numbered = {
      type: "ordered_list",
      attrs: { order: 3 },
      content: [item(false, words("n"))],
    };
    for (const [inside, markdown] of [
      [list(item(false, empty)), "- a\n  >\n  > -\n"],
      [quote(list(item(false, empty))), "- a\n  >\n  > > -\n"],
      [numbered, "- a\n  >\n  > 3. n\n"],
      [list(item(false, words("b"))), "- a\n  > - b\n"],
    ] as const) {
      const block = list(item(false, words("a"), quote(inside)));
      expect(writtenAs(block)).toMatchObject({ markdown, same: true });
    }
  });
});

test.each(["---\na: 1\nb: 2\n---\n\nx\n", "```\na\nb\n```\n"])(
  "%j keeps the lines of its first block",
  (markdown) => {
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  }
);

test("a heading stands on one line around code that holds a line feed", () => {
  const code = { type: "text", text: "x\ny", marks: [{ type: "inlineCode" }] };
  const heading = { type: "heading", attrs: { level: 1 }, content: [code] };
  const blocks = [text.editor.schema.nodeFromJSON(heading)];
  expect(text.writeRuns([{ blocks, place: "whole" }])[0]).toMatchObject({
    markdown: "# `x\ny`\n",
    same: false,
  });
});

describe("a block that no text spells as it stands", () => {
  const words = (value: string) => ({ type: "text", text: value });
  const lineBreak = (isInline = false) => ({ type: "hardbreak", attrs: { isInline } });
  const paragraph = (...content: object[]) => ({ type: "paragraph", content });
  const row = (kind: "table_header" | "table_cell", ...content: object[]) => ({
    type: kind === "table_header" ? "table_header_row" : "table_row",
    content: [{ type: kind, content: [paragraph(...content)] }],
  });
  const table = (...content: object[]) => ({
    type: "table",
    content: [row("table_header", words("h")), row("table_cell", ...content)],
  });
  const inTable = (cell: string) => `| h |\n| --- |\n| ${cell} |\n`;

  test.each([
    ["a line break", paragraph(words("a"), lineBreak()), "a\n"],
    [
      "line breaks",
      paragraph(words("a"), lineBreak(), lineBreak(true), lineBreak()),
      "a\\\n&#x20;\n",
    ],
    ["a line break alone", paragraph(lineBreak()), ""],
    ["two line breaks", paragraph(words("a"), lineBreak(), lineBreak()), "a\n"],
    [
      "a heading's line break",
      { type: "heading", attrs: { level: 2 }, content: [words("a"), lineBreak()] },
      "## a\n",
    ],
    ["a soft line break", paragraph(words("a"), lineBreak(true), words("b")), "a b\n"],
    ["a line feed in words", paragraph(words("a\nb")), "a\\\nb\n"],
    ["a NUL in words", paragraph(words("a\0b")), "a\ufffdb\n"],
    ["a space that ends a cell", table(words("a ")), inTable("a&#32;")],
    ["spaces that open a cell", table(words("  🎉")), inTable("&#32; 🎉")],
    ["a cell that is a space", table(words(" ")), inTable("&#32;")],
    ["a space behind a backslash in a cell", table(words("a\\ ")), inTable("a\\\\&#32;")],
    ["a line break that ends a cell", table(words("a"), lineBreak()), inTable("a")],
  ])("%s", (_name, block, markdown) => {
    const blocks = [text.editor.schema.nodeFromJSON(block)];
    const [answer] = text.writeRuns([{ blocks, place: "whole" }]);
    expect(answer).toMatchObject({ markdown, same: true });
  });
});

describe("a word keeps no backslash that it can do without", () => {
  const same = [
    ["an underscore inside a word", "pg_textsearch and a__b_c"],
    ["a star between blanks", "5 * 3, a ** b and **c * d** *"],
    ["an underscore between blanks", "a _ b, c __ d and a_b"],
    ["a star between blanks in a heading", "# 5 * 3"],
    ["a star between blanks in a table cell", "| 5 * 3 |\n| --- |\n| * |"],
    ["a star beside a letter or a digit", "2\\*3, a \\*b and c\\* d"],
    ["stars beside signs that pair with none", "(*) a, *.ts and *.go, **b** and [*.md](u)"],
    ["underscores beside signs that pair with none", "(_ a) and _.b"],
    ["stars beside signs that could pair", "\\*.ts and (a)\\*"],
    ["a star beside a sign in bold words", "**a \\*.ts**"],
    ["a star and an underscore beside a letter with an accent", "é*é and é_é"],
    ["tildes that close nothing", "a ~~b ~~ c and ~~"],
    ["tildes that could close", "a ~~b\\~\\~ c"],
    ["an angle bracket that opens no tag", "1 > 0, a <b and 1 < 2"],
    ["an angle bracket that could open a tag", "a \\<b> <c"],
    ["signs at the start of a table cell", "| \\*x |\n| --- |\n| \\_x |"],
    ["a star that could open a list", "\\* a * b"],
    ["letters of two units", "a🐀b a𠀀b **a🐀b** *a𠀀b* `a🐀b\nc`"],
    ["a bare bracket", "see [x], arr[0], [a][b] and [^c]"],
    ["a bare bracket behind a pipe that opens the line", "| [x] b"],
    ["a pipe over a line that could be a delimiter row", "\\| a |\\\n\\| - |"],
    ["a bare bracket in a heading", "# a_b [x]"],
    ["a bare bracket behind an exclamation mark", "a ![x]"],
    ["a bracket that could define a link", "\\[TODO]: fix a_b [x]"],
    ["a bracket that could close as a link", "a_b \\[x]\\(y)"],
    ["a bracket that could be a checkbox", "- \\[x] a_b [x]"],
    ["an at sign inside a word", "main@c5c9"],
    ["colons inside words", "file:line and a:b:c"],
    ["an ampersand that opens no reference", "R&D, a_b&c=1 and \\&copy;"],
    ["a tilde that closes nothing", "~5 or ~6 a_b"],
    ["a tilde behind a word", "x~ y, a~~b and z~"],
    ["a tilde in bold words", "**a~** b~"],
    ["a tilde in struck words", "~~a\\~b~~"],
    ["a backslash that ends a paragraph", "a_b c\\"],
    ["a backslash that ends a heading", "# a_b c\\"],
    ["a backslash before a line break", "a\\\\  \nb"],
    ["a backslash that ends a table cell", "| a\\ | b |\n| --- | --- |\n| c | d_e\\ |"],
    ["an address with brackets", 'a_b [c](<https://x.test/d_(e)> "f") ![g](<h(i).png>)'],
    ["an address with one bracket", "[a](<b)>) a_b"],
    ["a number sign that opens no heading", "#5 a_b"],
    ["a number sign that could open a heading", "\\# a_b"],
    ["a dot inside a word", "aww.x.y"],
    ["an address", "see https://x.test/a_b, or www.x.test."],
    ["an address in front of a semicolon", "see https://x.test/c; then a_b"],
    ["an address in bold words", "**https://x.test/a_b** and *www.x.test*"],
    [
      "addresses inside a reference",
      "dispatch://person/a.b@c.test, dispatch://A-1/x;https://d.test/e and dispatch://A-1/www.f.test",
    ],
    ["a box without words", "- [ ]\n- [x]\n\n  more"],
    ["an address in parentheses", "(https://x.test/a_(b)) and a_b"],
    ["an address that its neighbours would change", "a<https://x.test/a_b>b_c, https://x.test"],
    ["a pipe in a table cell", "| a |\n| --- |\n| b \\| c `d \\| e` a_b [x] https://x.test |"],
    ["a line break in inline code", "a_b `c\nd` [x]"],
  ] as const;

  test.each(same)("%s", (_, markdown) => {
    expect(written(`${markdown}\n`)).toMatchObject({ markdown: `${markdown}\n`, same: true });
  });
});

describe("a rule is written as hyphens", () => {
  const rule = (place: Place) => {
    const { blocks } = text.readPieces([
      { markdown: "***\n\na\n", place: "whole", source: "stored" },
    ])[0];
    return text.writeRuns([{ blocks, place }])[0];
  };

  test.each([
    ["whole", "---\n\na\n"],
    ["inside", "---\n\na\n"],
    ["opening", "***\n\na\n"],
  ] as const)("in a run that is %s", (place, markdown) => {
    expect(rule(place)).toMatchObject({ markdown, same: true });
  });

  test.each([
    ["where it would open front matter", "***\n\na\n\n---\n\nb\n"],
    ["where the list below it would be read as words", "***\n\na\n\n- b\n"],
    ["where the quote below it would be read as words", "***\n\n> b\n"],
    ["where the footnote below it would be lost", "***\n\na\n\n[^one]: while\n"],
    ["where it would underline a heading", "- a\n  ***\n- b\n"],
  ])("but not %s", (_, markdown) => {
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  });
});

test.each(["a@-b.test", "a@b-.test"])(
  "the address %s, which angle brackets cannot hold, is written as a plain link",
  (address) => {
    const markdown = `see [${address}](mailto:${address}) and <a@b-c.test>\n`;
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  }
);

test("a bracket that names a footnote keeps its backslash beside a reference to it", () => {
  const markdown = "a \\[^b] **c** [^b]\n\n[^b]: note\n";
  expect(written(markdown)).toMatchObject({ markdown, same: true });
});

test.each(["f&g", "b_c", "a*", "d~e", "x@y.z", "h\\]i", "p\\|q", "n&#32;o"])(
  "the name %s of a footnote is spelled in one way, with its definition and without",
  (name) => {
    const call = `a [^${name}] *b*\n`;
    const definition = `[^${name}]: note\n`;
    const whole = `${call}\n${definition}`;
    expect(written(whole)).toMatchObject({ markdown: whole, same: true });
    const { blocks } = text.readPieces([{ markdown: whole, place: "whole", source: "stored" }])[0];
    const { label } = blocks[1].attrs;
    expect(
      text.writeRuns([
        { blocks: blocks.slice(0, 1), place: "inside", footnotes: [label] },
        { blocks: blocks.slice(1), place: "inside" },
      ])
    ).toMatchObject([
      { markdown: call, same: true },
      { markdown: definition, same: true },
    ]);
  }
);

test.each(["```\nx\n```\n", "![](/a)\n"])(
  "%j reads back the same where its block comes without the attributes that it does not write",
  (markdown) => {
    const [{ blocks }] = text.readPieces([{ markdown, place: "whole", source: "stored" }]);
    const bare = JSON.parse(JSON.stringify(blocks[0]), (_, value) => value ?? undefined);
    const block = text.editor.schema.nodeFromJSON(bare);
    expect(text.writeRuns([{ blocks: [block], place: "whole" }])).toMatchObject([
      { markdown, same: true },
    ]);
  }
);

test("a block whose words begin with U+FEFF is written alone as in its document", () => {
  const typed = ':::callout{#c1 kind="note" title="T"}\n\ufeffone\n:::\n';
  const [{ blocks }] = text.readPieces([
    { markdown: `&#xFEFF;one\n\n\ufeffone\n\n${typed}`, place: "whole", source: "stored" },
  ]);
  const [first, second, callout] = blocks;
  for (const [block, place, markdown] of [
    [first, "opening", "&#xFEFF;one\n"],
    [second, "inside", "\ufeffone\n"],
    [callout, "inside", typed],
    [callout.child(0), "inside", "\ufeffone\n"],
  ] as const) {
    expect(text.writeRuns([{ blocks: [block], place }])).toMatchObject([{ markdown, same: true }]);
    const [read] = text.readPieces([{ markdown, place, source: "stored" }]);
    expect(read.blocks.map(String)).toEqual([String(block)]);
  }
});

test("a run that ends with an empty paragraph ends with a line feed of its own", () => {
  const { paragraph } = text.editor.schema.nodes;
  const { blocks } = text.readPieces([{ markdown: "## é\n", place: "whole", source: "stored" }])[0];
  const run = (...more: number[]) => [...blocks, ...more.map(() => paragraph.create())];
  for (const place of ["whole", "opening", "inside"] as const) {
    expect(text.writeRuns([{ blocks: run(1), place }])).toMatchObject([
      { markdown: "## é\n\n\n", starts: [0, 7] },
    ]);
    expect(text.writeRuns([{ blocks: run(1, 2), place }])).toMatchObject([
      { markdown: "## é\n\n\n\n\n", starts: [0, 7, 9] },
    ]);
  }
});

test("a text that is read and written back places each of its blocks", () => {
  const markdown = "- x\n  - [^b]:\n        b\n";
  const [read] = text.readPieces([{ markdown, place: "whole", source: "stored", writeBack: true }]);
  const back = read.kind === "answered" ? read.written : undefined;
  if (back?.kind !== "written") throw new Error("nothing is written");
  expect(back.offsets.map(({ id, type }) => `${id} ${type}`)).toEqual([
    "/0 bullet_list",
    "/0.0.0 paragraph",
    "/0.0.1 bullet_list",
    "/0.0.1.0.0 paragraph",
    "/0.0.1.0.1 footnote_definition",
    "/0.0.1.0.1.0 paragraph",
  ]);
});

describe("words with every backslash", () => {
  test.each([
    ["a paragraph", "", ""],
    ["a heading", "", "## "],
    ["a paragraph in a list", "- one\n- ", ""],
    ["a table cell", "| a |\n| --- |\n| ", ""],
  ])("stand in %s from 4 KiB on", (name, before, signs) => {
    const words = (opening: string, bytes: number) => {
      const room = bytes - utf8Length(`${signs}a\\_b \\[x] `);
      const filler = "é".repeat(Math.floor(room / 2)) + "w".repeat(room % 2);
      return `${before}${signs}${opening} ${filler}${name === "a table cell" ? " |" : ""}\n`;
    };
    const below = words("a_b [x]", EVERY_ESCAPE_BYTES - 1);
    expect(written(below)).toMatchObject({ markdown: below, same: true });
    const from = words("a_b [x]", EVERY_ESCAPE_BYTES);
    const escaped = words("a\\_b \\[x]", EVERY_ESCAPE_BYTES);
    expect(written(from)).toMatchObject({ markdown: escaped, same: true });
  });
});

interface CountedWay {
  readonly parser: { readonly mock: { readonly calls: readonly unknown[] }; mockRestore(): void };
  writeBack(markdown: string): unknown;
}

const WAYS = {
  async readPieces(): Promise<CountedWay> {
    const own = await createServerText(serverBlockSchema);
    return {
      parser: spyOn(own.editor, "parseMarkdown"),
      writeBack(markdown) {
        const piece = { markdown, place: "whole", source: "sent", writeBack: true } as const;
        const [answer] = own.readPieces([piece]);
        return answer.kind === "answered" ? answer.written : answer;
      },
    };
  },
  async upload(): Promise<CountedWay> {
    const host = await EngineHost.create(serverBlockSchema);
    return {
      parser: spyOn(host, "read"),
      writeBack(markdown) {
        const written = host.upload({ markdown: markdown.trimEnd(), opens: false }, () => {});
        return { ...written, markdown: `${written.markdown}\n` };
      },
    };
  },
};

describe.each(["readPieces", "upload"] as const)("a text that %s writes back", (way) => {
  const LONG = "w".repeat(EVERY_ESCAPE_BYTES);

  test.each([
    ["the same words", "See [x] and a_b.\n", "See [x] and a_b.\n", 1],
    ["the same long words", `a\\_b ${LONG}\n`, `a\\_b ${LONG}\n`, 1],
    ["words with a backslash to spare", "See \\[x] and a\\_b.\n", "See [x] and a_b.\n", 2],
    ["long words without a backslash", `a_b ${LONG}\n`, `a\\_b ${LONG}\n`, 2],
  ])("is written once and read no more than it needs: %s", async (_, given, markdown, readings) => {
    const writing = spyOn(everyEscapeHandlers, "paragraph");
    const { parser, writeBack } = await WAYS[way]();
    const trials = spyOn(engineReader, "parse");
    writing.mockClear();
    try {
      expect(writeBack(given)).toMatchObject({ markdown, same: true });
      expect(parser.mock.calls.length + trials.mock.calls.length).toBe(readings);
      expect(writing).toHaveBeenCalledTimes(1);
    } finally {
      for (const spy of [writing, parser, trials]) spy.mockRestore();
    }
  });
});
