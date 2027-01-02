import { expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { engineReader } from "../src/engine-reader.js";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });

function shape(doc: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(withNullAlignmentsAsNone(doc).toJSON(), (key, value) =>
      key === BLOCK_ID_ATTR ? undefined : value
    )
  );
}

async function writtenByThePage(doc: ProseMirrorNode): Promise<string> {
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  let written = "";
  await withMarksEditor(
    ydoc,
    ({ handle }) => {
      written = handle.getMarkdown();
    },
    { blockSchema: serverBlockSchema }
  );
  ydoc.destroy();
  return written;
}

function expectWrittenReads(doc: ProseMirrorNode, reading: ProseMirrorNode): string {
  const written = engine.serializeMarkdown(doc);
  expect(shape(engine.parseMarkdown(written)), `written as ${JSON.stringify(written)}`).toEqual(
    shape(reading)
  );
  return written;
}

async function expectReadsBack(doc: ProseMirrorNode, reading = doc): Promise<void> {
  const written = expectWrittenReads(doc, reading);
  expect(await writtenByThePage(doc)).toBe(written);
}

const CODE = "```\n";

const TEXTS: Record<string, readonly string[]> = {
  "footnote-name": [
    "[^n&#32;o]: a\n\nb [^n&#32;o]",
    "[^n&#9;o]: a\n\nb [^n&#9;o]",
    "[^n&#10;o]: a\n\nb [^n&#10;o]",
    "[^n&#13;o]: a\n\nb [^n&#13;o]",
    "[^n\\\\&#32;o]: a\n\nb [^n\\\\&#32;o]",
    "[^n&#32;\\[o]: a\n\nb [^n&#32;\\[o]",
    "[^n&#32;&amp;copy;]: a\n\nb [^n&#32;&amp;copy;]",
    "| x [^n&#32;\\|o] |\n| - |\n\n[^n&#32;\\|o]: a\n\nb [^n&#32;\\|o]",
    "| x [^n&#10;o] |\n| - |\n\n[^n&#10;o]: a\n\nb [^n&#10;o]",
    "| x [^n&#10;\\|-o] | z |\n| - | - |\n\n[^n&#10;\\|-o]: a",
    "| x [^n&#10;\\|:o] | z |\n| - | - |\n\n[^n&#10;\\|:o]: a",
    "[^N&amp;c]: a\n\nb [^n&amp;c]",
    "[^n@o.p]: a\n\nb [^n@o.p]",
    "[^n&amp;copy;]: a",
    "[^p:/&amp;copy;]: a\n\nb [^P:/&amp;Copy;]",
    `[^p&amp;copy;${"-".repeat(600)}]: a\n\nb [^P&amp;Copy;${"-".repeat(600)}]`,
    "- [^m]: a\n\n> [^k]: b\n\n[^n&#32;o]: a\n\nb [^n&#32;o]",
  ],
  "reference-before-colon": [
    "[^b]\\: words\n\n[^b]: a",
    "a\\\n[^b]\\: words\n\n[^b]: a",
    "- [^b]\\: words\n\n[^b]: a",
    "[^b]\\:words **c**\n\n[^b]: a",
    "[^b]\\:words\n\n[^b]: a",
    "a\\\n[^b]\\:words\n\n[^b]: a",
    "> - [^b]\\:words\n\n[^b]: a",
    "[^b]\\:https://c.test\n\n[^b]: a",
    "[^b]\\:`c`\n\n[^b]: a",
  ],
  "break-in-code": [
    "a `b\n--c` d",
    "a `b\n#c` d",
    "a `b\n#######c` d",
    "a `b\n*c` d",
    "a `b\n_c_` d",
    "a `b\n=c` d",
    "a `b\n2. c` d",
    "a `b\n1)c` d",
    "a `b\n01) c` d",
    "a ``b\n`c`` d",
    "a `b\n~c` d",
    "a `b\n<c` d",
    "a `b\n[c]: d` e",
    "a `b\n| c` d",
    "a `b\n+\nc` d",
    "a `b\n1.\nc` d",
    "a `b\n\t- c` d",
    "a `b\n\tc\n| - |\nd` e",
    "a `b\n:::\nc` d",
    "a `b\n--c\n-d` e",
    "- a `b\n  --c` d",
    "> a `b\n> --c` d",
    "> `m\n>     :x{a}`",
    "[^a]: a `b\n    --c` d",
    "**a `b\n--c`** d",
    "a `b\n--c` d\n===",
    "- [x] <!-- --> a `b\n  --c` d",
  ],
  "break-in-comment": [
    "x <!-- a\n    # b -->",
    "x <!-- a\n    - b\n    > c -->",
    "x <!-- a\n    # b --> y\n===",
    "> x <!-- a\n>     # b -->",
    "> x <!-- a\n>     :x{b} -->",
    "<b c='a\n    # b'>",
    "> - <b c='a\n>       # b'>",
    "<b c='a\n    # b'>\n===",
  ],
  "blank-code-line": [
    "[^f]:\n       ```\n     ",
    `[^f]: ${CODE}    a\n  \n    b\n    \`\`\``,
    `[^f]: ${CODE}\t\t\n    b\n    \`\`\``,
    `- [^f]: ${CODE}        \n      b\n      \`\`\``,
    `[^f]: - ${CODE}         \n        b\n        \`\`\``,
    `> [^f]: ${CODE}>   \n>     b\n>     \`\`\``,
  ],
  "footnote-opens-list": [
    `- a\n  [^a]: - ${CODE}        b\n        \`\`\``,
    "- a\n  [^a]: - > b",
    "- a\n  [^a]: - | b |\n        | - |",
    "- a\n  [^a]: - :::callout{}\n        b\n        :::",
    "- a\n  [^a]: - ***",
    `- a\n  [^a]: - - ${CODE}          b\n          \`\`\``,
    `- a\n  [^a]: 1. ${CODE}         b\n         \`\`\``,
    `- a\n  [^a]: > - ${CODE}        >   b\n        >   \`\`\``,
    `> - a\n>   [^a]: - ${CODE}>         b\n>         \`\`\``,
  ],
  "table-after-pipes": [
    "- ] a   | b |\n--- | - |\n  | ------- | - |",
    "- a \\| b\n  | --- | - |\n  | - | - |",
    "1. a | b\n   \\--- | -\n   | - | - |",
  ],
  "footnote-body-line": [
    "- [^a]:\n      - b\n\n      > c",
    "> - [^a]:\n>       - b\n>\n>       c",
    "- a\n  - [^a]:\n        - ***\n\n        b",
    "- a\n  [^b]: - [^a]:\n            c",
    "[^b]: - [^a]:\n          c",
    "- [^a]:\n      b",
    "1. [^a]:\n       b",
    "- [^a]:\n      - b",
    "- [^a]:\n      [^b]:\n\n  c",
    "- [^a]:\n\n  b",
    "- - [^a]:\n        b",
    "> - [^a]:\n>       b",
  ],
};

for (const [cause, texts] of Object.entries(TEXTS)) {
  test(`${cause}: each text reads back as its document`, async () => {
    for (const text of texts) await expectReadsBack(engine.parseMarkdown(text));
  });
}

function codeOver(...lines: readonly string[]): ProseMirrorNode {
  return engine.schema.text(lines.join("\n"), [engine.schema.mark("inlineCode")]);
}

function docOf(type: string, attrs: object | null, ...words: ProseMirrorNode[]): ProseMirrorNode {
  return engine.schema.node("doc", null, [engine.schema.node(type, attrs, words)]);
}

test("break-in-code: a line that opens a block joins the line above it", () => {
  const opensOnlyAlone = new Set(["--", "---", "<meta\tc=d>", "***", "=="]);
  for (const line of [
    "# c",
    "#",
    "- c",
    "-",
    "--",
    "---",
    "* c",
    "+ c",
    "1. c",
    "> c",
    "<div>",
    "<!-- c",
    "<meta\tc=d>",
    "~~~",
    "***",
    "==",
    "",
    "::c",
    ":c{d}",
  ]) {
    for (const [last, reads] of [
      ["d", ` ${line}\nd`],
      ["--d", ` ${line}\n--d`],
      ["# d", `${opensOnlyAlone.has(line) ? "\n" : " "}${line} # d`],
    ] as const) {
      expectWrittenReads(
        docOf("paragraph", null, codeOver("a", line, last)),
        docOf("paragraph", null, codeOver(`a${reads}`))
      );
    }
  }
});

test("break-in-code: a line is judged as it is written, after the lines below it joined", async () => {
  const { schema } = engine;
  for (const [words, lines, reads] of [
    ["", ["a", "+", "# b"], "a + # b"],
    ["", ["a", "1.", ":::"], "a 1. :::"],
    ["", ["a", "-", "- b", "c"], "a - - b\nc"],
    [":1 ", ["a", "# {b}"], "a # {b}"],
  ] as const) {
    const before = words === "" ? [] : [schema.text(words)];
    await expectReadsBack(
      docOf("paragraph", null, ...before, codeOver(...lines)),
      docOf("paragraph", null, ...before, codeOver(reads))
    );
  }
});

test("break-in-code: thousands of lines cost a few readings of one line each", () => {
  const parse = spyOn(engineReader, "parse");
  try {
    for (const line of ["word ", "# ", "- ", "--", ":", "> "]) {
      const lines = Array.from({ length: 4_000 }, (_, index) => `${line}${index}`);
      engine.serializeMarkdown(docOf("paragraph", null, codeOver(...lines)));
      expect(parse, line).not.toHaveBeenCalled();
    }
    for (const line of ["+", "|-|"]) {
      parse.mockClear();
      engine.serializeMarkdown(
        docOf("paragraph", null, codeOver(...Array.from({ length: 4_000 }, () => line)))
      );
      expect(parse.mock.calls.length, line).toBeLessThan(10);
    }
  } finally {
    parse.mockRestore();
  }
});

test("a line of code or HTML that closes or opens a typed block stays in its paragraph", async () => {
  const { schema } = engine;
  const html = (value: string) => schema.node("html", { value });
  const words = schema.text("x ");
  const typed = engine.parseMarkdown(':::callout{#c kind="note" title="T"}\nx\n:::\n').child(0);
  const callout = (...inside: ProseMirrorNode[]) =>
    schema.node("doc", null, [
      typed.type.create(typed.attrs, schema.node("paragraph", null, inside)),
    ]);
  const quote = (...inside: ProseMirrorNode[]) =>
    docOf("blockquote", null, schema.node("paragraph", null, inside));
  for (const [written, reads] of [
    [callout(words, codeOver("a", ":::", "b")), callout(words, codeOver("a :::", "b"))],
    [callout(words, html("<!-- a\n:::\nb -->")), callout(words, html("<!-- a\n:::\nb -->"))],
    [
      quote(codeOver("a", "    :::requirement{#r}", "b")),
      quote(codeOver("a     :::requirement{#r}", "b")),
    ],
    [
      quote(words, html("<!-- a\n    :::requirement{#r}\nb -->")),
      quote(words, html("<!-- a :::requirement{#r}\nb -->")),
    ],
  ] as const) {
    await expectReadsBack(written, reads);
  }
});

test("a tag or a comment that the cut breaks leave alone stays words in a paragraph", async () => {
  const { schema } = engine;
  for (const [value, before] of [
    ["<b>", " "],
    ["<!-- a -->", " "],
    ["<!-- a\n# b -->", " "],
    ["<b c='a\nb'>", ""],
  ] as const) {
    const html = schema.node("html", { value });
    for (const breaks of [1, 2]) {
      await expectReadsBack(
        docOf("paragraph", null, html, ...Array(breaks).fill(schema.node("hardbreak"))),
        docOf("paragraph", null, ...(before === "" ? [] : [schema.text(before)]), html)
      );
    }
  }
});

test("a break that Markdown has no form for is written as a space", async () => {
  const { schema } = engine;
  const comment = (value: string) => schema.node("html", { value });
  const words = (text: string) => schema.text(text);
  const code = (text: string) => codeOver(text);
  const quoted = (...inside: ProseMirrorNode[]) =>
    docOf("blockquote", null, schema.node("paragraph", null, inside));
  const cell = (type: string, ...inside: ProseMirrorNode[]) =>
    schema.node(type, null, [schema.node("paragraph", null, inside)]);
  const table = (...inside: ProseMirrorNode[]) =>
    docOf(
      "table",
      null,
      schema.node("table_header_row", null, [cell("table_header", words("h"))]),
      schema.node("table_row", null, [cell("table_cell", ...inside)])
    );
  for (const [written, reads] of [
    [
      docOf("heading", { level: 3 }, words("x "), code("a\nb")),
      docOf("heading", { level: 3 }, words("x "), code("a b")),
    ],
    [
      docOf("heading", { level: 3 }, comment("<!-- a\nb -->"), words(" x")),
      docOf("heading", { level: 3 }, comment("<!-- a b -->"), words(" x")),
    ],
    [
      docOf("heading", { level: 1 }, comment("<!-- a\nb -->"), words(" x "), code("c\nd")),
      docOf("heading", { level: 1 }, comment("<!-- a b -->"), words(" x "), code("c d")),
    ],
    [
      docOf(
        "heading",
        { level: 2 },
        comment("<!-- a -->"),
        words(" x"),
        schema.node("hardbreak"),
        words("y")
      ),
      docOf("heading", { level: 2 }, comment("<!-- a -->"), words(" x y")),
    ],
    [table(code("a|b\nc")), table(code("a|b c"))],
    [table(words("x "), comment("<!-- a\nb -->")), table(words("x "), comment("<!-- a b -->"))],
    [table(words("x "), comment("<!-- a|b -->")), table(words("x "), comment("<!-- a\\|b -->"))],
    [docOf("paragraph", null, code("x\na``b`c")), docOf("paragraph", null, code("x a``b`c"))],
    [docOf("paragraph", null, code("a\n\nb")), docOf("paragraph", null, code("a \nb"))],
    [docOf("paragraph", null, code("a\n:b{c}")), docOf("paragraph", null, code("a :b{c}"))],
    [
      docOf("paragraph", null, words("x "), comment("<!-- a\n\nb\n:c{d} -->")),
      docOf("paragraph", null, words("x "), comment("<!-- a \nb :c{d} -->")),
    ],
    [
      docOf("paragraph", null, comment("<!-- a\n:b{c} -->"), words(" x "), code("d\n--e")),
      docOf(
        "paragraph",
        null,
        words(" "),
        comment("<!-- a :b{c} -->"),
        words(" x "),
        code("d\n--e")
      ),
    ],
    [quoted(words("x "), code("a\n\tb\n| - |\nc")), quoted(words("x "), code("a\n\tb | - |\nc"))],
  ] as const) {
    await expectReadsBack(written, reads);
  }
});

test("words after a comment that opens the paragraph stay words", async () => {
  const { schema } = engine;
  const comment = (value: string) => schema.node("html", { value });
  for (const [value, reads] of [
    ["<!-- a -->", "<!-- a -->"],
    ["<!-- a\nb -->", "<!-- a\nb -->"],
    ["<!-- a\n\nb -->", "<!-- a \nb -->"],
  ] as const) {
    await expectReadsBack(
      docOf("paragraph", null, comment(value), schema.text("x")),
      docOf("paragraph", null, schema.text(" "), comment(reads), schema.text("x"))
    );
  }
  await expectReadsBack(docOf("paragraph", null, comment("<!-- a\n\n# b -->")));
  const softBreak = schema.node("hardbreak", { isInline: true });
  for (const tag of ["<b>", '<meta\tname="a">']) {
    await expectReadsBack(
      docOf("paragraph", null, comment(tag), softBreak, schema.text("x")),
      docOf("paragraph", null, schema.text(" "), comment(tag), schema.text(" x"))
    );
  }
});

test("breaks at the end of a block are left out, as many as they are", async () => {
  const { schema } = engine;
  const bold = [schema.mark("strong")];
  for (const marks of [[], bold]) {
    const ended = (breaks: number) => [
      schema.text("x", marks),
      ...Array.from({ length: breaks }, () => schema.node("hardbreak", null, undefined, marks)),
    ];
    for (const level of [0, 1, 4]) {
      const type = level === 0 ? "paragraph" : "heading";
      const attrs = level === 0 ? null : { level };
      for (const breaks of [1, 2, 3]) {
        await expectReadsBack(
          docOf(type, attrs, ...ended(breaks)),
          docOf(type, attrs, ...ended(0))
        );
      }
    }
  }
});

test("an item that opens with breaks alone opens with the block after them", async () => {
  const { schema } = engine;
  const paragraph = (words?: string) =>
    schema.node("paragraph", null, words === undefined ? [] : [schema.text(words)]);
  const breaks = (count: number) =>
    schema.node(
      "paragraph",
      null,
      Array.from({ length: count }, () => schema.node("hardbreak"))
    );
  const list = (...content: ProseMirrorNode[]) =>
    schema.node("bullet_list", { spread: true }, [
      schema.node("list_item", { spread: true }, content),
    ]);
  const nested = (...content: ProseMirrorNode[]) =>
    schema.node("doc", null, [list(paragraph("o"), list(...content))]);
  const places = (doc: ProseMirrorNode) => {
    const found: string[][] = [];
    doc.descendants((node, pos) => {
      if (!node.isTextblock || node.textContent.trim() === "") return;
      const at = doc.resolve(pos);
      const around = Array.from({ length: at.depth + 1 }, (_, depth) => at.node(depth).type.name);
      found.push([...around, node.type.name, node.textContent]);
    });
    return found;
  };
  const code = schema.node("code_block", null, [schema.text("c")]);
  const quote = schema.node("blockquote", null, [paragraph("c")]);
  for (const [content, written] of [
    [[breaks(1)], "* o\n\n  *\n"],
    [[breaks(2)], "* o\n\n  *\n"],
    [[breaks(2), paragraph("c")], "* o\n\n  * c\n"],
    [[breaks(3), breaks(2), paragraph("c")], "* o\n\n  * c\n"],
    [[breaks(2), quote], "* o\n\n  * > c\n"],
    [[breaks(2), list(paragraph("c"))], "* o\n\n  * * c\n"],
    [[breaks(2), list(paragraph(), code)], "* o\n\n  * * ```\n      c\n      ```\n"],
    [[breaks(2), list(breaks(2), paragraph("c"))], "* o\n\n  * * c\n"],
  ] as const) {
    const doc = nested(...content);
    expect(engine.serializeMarkdown(doc)).toBe(written);
    expect(places(engine.parseMarkdown(written))).toEqual(places(doc));
  }
});

test("a line of a second comment, or after a carriage return, opens no block", async () => {
  const { schema } = engine;
  const comment = (value: string) => schema.node("html", { value });
  await expectReadsBack(
    docOf("paragraph", null, comment("<!-- a -->"), comment("<!-- b\n# c -->")),
    docOf("paragraph", null, schema.text(" "), comment("<!-- a -->"), comment("<!-- b\n# c -->"))
  );
  await expectReadsBack(
    docOf("paragraph", null, schema.text("x "), comment("<!-- a\r# b -->")),
    docOf("paragraph", null, schema.text("x "), comment("<!-- a\n# b -->"))
  );
});

test("a text that reads back already keeps its bytes", async () => {
  for (const text of [
    "* [x] ```x\n  a``b`c```\n",
    "t ```x\na``b`c```\n",
    "x `a\nb`\n==\n",
    "x <!-- a\nb -->\n=====\n",
    "x <!-- a\n01) b -->\n",
    'x <span data-dispatch="ask" data-id="a1" data-by="session:01a0">q</span> <!-- a\n:ok -->\n',
    '* 1 <?\n  01) b?> <span data-dispatch="ask" data-id="a1" data-by="session:01a0">q</span>\n',
    '<span data-dispatch="ask" data-id="a1" data-by="session:01a0">q</span> `# a\nb\n:ok`\n',
    "x `a\n:ok` <!-- c\n    # d -->\n",
    "x `a\n01) b` <!-- c\n    # d -->\n",
    "<b c='a\n::\n    # b'>\n",
    '<meta\tname="a">more\n',
    '* <meta\tname="a">more\n',
    '<meta\tname="a">more `b\nc`\n==\n',
    "| h                  |\n| ------------------ |\n| <!-- a\\\\\\|b\\|c --> |\n",
    "1.\n   | - | - |\n   | - | - |\n",
    "* a\n  | - | - |\n  | - | - |\n",
    "* [x] [^b]: words\n\n[^b]: a\n",
    "a [^b]: words\n\n[^b]: a\n",
    "a [^P:/]\n\n[^p:/]: b\n",
    "| [^HTTPS://a] |\n| ------------ |\n\n[^https://a]: b\n",
    "a [^&ß]\n\n[^&ss]: b\n",
    "* [x] <!-- --> a\n  | - | - |\n  | - | - |\n",
    "* a | b\n  |   |   |\n  | - | - |\n  | x | y |\n",
    "* a\n  * [^x]: [^y]: b\n\n            c\n",
    "* a\n  > q\n  [^a]: *\n        ***\n",
    "* a\n  * b\n  [^a]: -\n        ***\n",
    "* [^f]: * x\n\n      y\n",
    "* a\n  * [^f]: * x\n\n        y\n",
    "* a\n  * [^f]: * x\n\n        # y\n",
    "* a\n  * [^f]: [^g]: * x\n\n            y\n",
  ]) {
    const doc = engine.parseMarkdown(text);
    await expectReadsBack(doc);
    expect(engine.serializeMarkdown(doc)).toBe(text);
  }
});

test("footnote-name: a name of many backslashes is written in time near its length", () => {
  const { schema } = engine;
  const label = "\\".repeat(200_000);
  const words = schema.node("paragraph", null, [schema.text("a")]);
  const doc = schema.node("doc", null, [schema.node("footnote_definition", { label }, [words])]);
  expect(engine.serializeMarkdown(doc)).toBe(`[^${label}${label}]: a\n`);
});

type Cell = string | { text: string; colspan?: number; rowspan?: number; alignment?: string };

function tableOf(...rows: readonly (readonly Cell[])[]): ProseMirrorNode {
  const { schema } = engine;
  const written = rows.map((cells, index) => {
    const [rowType, cellType] =
      index === 0 ? ["table_header_row", "table_header"] : ["table_row", "table_cell"];
    return schema.node(
      rowType,
      null,
      cells.map((cell) => {
        const { text, ...attrs } = typeof cell === "string" ? { text: cell } : cell;
        const words = text === "" ? [] : [schema.text(text)];
        return schema.node(cellType, attrs, [schema.node("paragraph", null, words)]);
      })
    );
  });
  return schema.node("doc", null, [schema.node("table", null, written)]);
}

const WIDE_TABLES: readonly { name: string; table: ProseMirrorNode; reads: ProseMirrorNode }[] = [
  {
    name: "a cell over two columns",
    table: tableOf(["A", "B", "C"], [{ text: "c1", colspan: 2 }, "c3"]),
    reads: tableOf(["A", "B", "C"], ["c1", "", "c3"]),
  },
  {
    name: "a cell over two rows",
    table: tableOf(["A", "B"], [{ text: "c1", rowspan: 2 }, "c2"], ["d2"]),
    reads: tableOf(["A", "B"], ["c1", "c2"], ["", "d2"]),
  },
  {
    name: "a centred heading over two columns",
    table: tableOf([{ text: "A", colspan: 2, alignment: "center" }, "C"], ["c1", "c2", "c3"]),
    reads: tableOf(
      [{ text: "A", alignment: "center" }, { text: "", alignment: "center" }, "C"],
      [{ text: "c1", alignment: "center" }, { text: "c2", alignment: "center" }, "c3"]
    ),
  },
  {
    name: "a cell over two columns and two rows",
    table: tableOf(["A", "B", "C"], ["c1", { text: "c2", colspan: 2, rowspan: 2 }], ["d1"]),
    reads: tableOf(["A", "B", "C"], ["c1", "c2", ""], ["d1", "", ""]),
  },
  {
    name: "a row that the cells above cover whole",
    table: tableOf(
      ["A", "B"],
      [
        { text: "c1", rowspan: 2 },
        { text: "c2", rowspan: 2 },
      ],
      [],
      ["e1", "e2"]
    ),
    reads: tableOf(["A", "B"], ["c1", "c2"], ["e1", "e2"]),
  },
  {
    name: "a cell wider than the heading row",
    table: tableOf(
      ["A"],
      [
        { text: "c1", colspan: 2 },
        { text: "c3", alignment: "center" },
      ]
    ),
    reads: tableOf(
      ["A", "", { text: "", alignment: "center" }],
      ["c1", "", { text: "c3", alignment: "center" }]
    ),
  },
  {
    name: "a cell wider than the server's widest",
    table: tableOf(["A"], [{ text: "c1", colspan: 1_000_000_000 }, "c2"]),
    reads: tableOf(
      ["A", ...Array.from({ length: 1000 }, () => "")],
      ["c1", ...Array.from({ length: 999 }, () => ""), "c2"]
    ),
  },
];

for (const { name, table, reads } of WIDE_TABLES) {
  test(`wide-cell: ${name} leaves each cell in its column`, async () => {
    await expectReadsBack(table, reads);
  });
}

test("wide-cell: a cell over 11,000 rows leaves each cell in its column", async () => {
  const rows = (text: string) => Array.from({ length: 11_000 }, () => [text, "c2"]);
  const [, ...below] = rows("").map(([, second]) => [second]);
  const table = tableOf(["A", "B"], [{ text: "c1", rowspan: 11_000 }, "c2"], ...below);
  const [, ...read] = rows("");
  expect(engine.serializeMarkdown(table)).toBe(
    engine.serializeMarkdown(tableOf(["A", "B"], ["c1", "c2"], ...read))
  );
});

test("wide-cell: the tables of one document grow by at most 10,000 cells in all", async () => {
  const { schema } = engine;
  const rows = Array.from({ length: 8 }, (_, index) => [`c${index}`]);
  const table = (end: Cell) => tableOf(["A"], ...rows, [end]).child(0);
  const wide = Array.from({ length: 4 }, () => table({ text: "end", colspan: 1000 }));
  const filled = table("end");
  const written = engine.serializeMarkdown(schema.node("doc", null, wide));
  const grown = engine.serializeMarkdown(schema.node("doc", null, wide.slice(0, 1)));
  const plain = engine.serializeMarkdown(schema.node("doc", null, [filled]));
  expect(grown.length).toBeGreaterThan(plain.length + 9_000);
  expect(written).toBe([grown, plain, plain, plain].join("\n"));
  expect(engine.serializeMarkdown(schema.node("doc", null, wide))).toBe(written);
  expect(await writtenByThePage(schema.node("doc", null, wide))).toBe(written);
});

test("wide-cell: a wide cell adds at most 10,000 cells to its table", async () => {
  const rows = Array.from({ length: 400 }, (_, index) => [`c${index}`]);
  const wide = tableOf(["A"], ...rows, [{ text: "end", colspan: 1000 }]);
  const written = engine.serializeMarkdown(wide);
  expect(written).toBe(engine.serializeMarkdown(tableOf(["A"], ...rows, ["end"])));
  expect(await writtenByThePage(wide)).toBe(written);
});
