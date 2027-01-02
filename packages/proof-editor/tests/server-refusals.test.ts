import { beforeAll, describe, expect, test } from "bun:test";
import { createServerText, type Reading, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

function read(markdown: string, source: "sent" | "stored" = "sent"): Reading {
  return text.readPieces([{ markdown, source, place: "whole" }])[0];
}

function refusalOf(markdown: string, source?: "sent" | "stored") {
  const reading = read(markdown, source);
  if (reading.kind !== "refused") throw new Error(`${reading.kind}: ${JSON.stringify(markdown)}`);
  return reading.refused;
}

function readsAs(markdown: string, source?: "sent" | "stored"): string {
  const reading = read(markdown, source);
  return reading.kind === "answered" ? reading.blocks.join(", ") : reading.kind;
}

const CALLOUT = ':::callout{#c kind="note" title="T"}';

describe("block HTML", () => {
  test.each([
    ["<div>\n", 1],
    ["<b>\n", 1],
    ["text\n\n<!-- a\n\nb\n", 3],
    ["- </b >\n\n  x\n", 1],
  ])("refuses %j", (markdown) => {
    expect(refusalOf(markdown)).toMatchObject({
      kind: "html",
      reason: "block HTML is not accepted by Proof",
    });
  });

  test.each([
    ["<div\t>\n", 1, "<div\t>"],
    ["a\n\n</script>\nx\n", 3, "</script>"],
    ["> </b\t>\nx\n", 1, "> </b\t>"],
  ])("refuses %j, which goldmark reads as text", (markdown, line, written) => {
    const { kind, reason } = refusalOf(markdown);
    expect(kind).toBe("html");
    expect(reason).toStartWith(
      `block HTML is not accepted by Proof: line ${line}, ${JSON.stringify(written)}, opens with HTML`
    );
  });

  test.each(["</script>\n", "- </b\t>\n\n  x\n", "a <b>c</b>\n"])("takes %j", (markdown) => {
    expect(read(markdown).kind).toBe("answered");
  });
});

describe("a form that one parser reads otherwise", () => {
  const TABLE = "| b |\n| - |\n| 1 |\n";
  test.each([
    ["a lone dash under a table", `a\n${TABLE}-\n`, "a lone - under a table"],
    ["an escaped language", "```a\\*b\nx\n```\n", "a code block whose language holds"],
    ["code after a list", "-\n\n    x\n    y\n", "an indented code block right after a list"],
    [
      "code after a quote",
      "> ```\n> a\n> ```\n    x\n    y\n",
      "an indented code block right after a quote",
    ],
    [
      "a definition in another",
      "[^a]: [^b]: y\n\nz[^a][^b]\n",
      "a footnote definition inside another",
    ],
    [
      "a label with a space",
      "text\n[^a b]: x\n",
      "a footnote definition whose label holds whitespace",
    ],
    [
      "a lazy line in a typed block",
      `> ${CALLOUT}\n> text\nlazy\n`,
      'typed block "callout" holds a line continuing',
    ],
    [
      "a lazy line after a table",
      "> | b |\n> | - |\nlazy\n",
      "a table a line continuing its container lazily",
    ],
    ["a block after a table", `${TABLE}2. a\n`, "a table a line opening another block"],
    ["an empty item", "- -\n\n  b\n", "an empty list item followed by a blank line"],
    [
      "a label as written",
      "x[^&dagger;]\n\n[^&Dagger;]: y\n",
      'footnote reference "†" matches its definition "‡" only',
    ],
    ["an old opener", ":::requirement\nx\n:::\n", "typed block directives use :::name{...}"],
    ["a leaf directive", "a\n\n> ::leaf\n", "line 3: leaf directives (::name) are not supported"],
    [
      "an open typed block",
      `a\n\n${CALLOUT}\nx\n`,
      'typed block "callout" is unclosed at document level',
    ],
  ])("%s is refused", (_, markdown, reason) => {
    const refused = refusalOf(markdown);
    expect(refused.kind).toBe("schema");
    expect(refused.reason).toStartWith(reason);
  });
});

test.each([
  ["an indented line that looks like a fence", "    ~~~a\\*b\n"],
  ["a list right after a table in a quote", "> | b |\n> | - |\n2. a\n"],
  ["an empty item that a quote holds", "- > -\n\n  b\n"],
])("%s is taken", (_, markdown) => {
  expect(read(markdown).kind).toBe("answered");
});

describe("a stored text that a comment, a question or a message can hold", () => {
  test.each([
    "| a | b |\n| --- | --- |\n| 1 | 2 |\n    CORE-1\n",
    "| a | b |\n| --- | --- |\n| 1 | 2 |\n\tCORE-1 and CORE-2\n",
    "| a | b |\n| --- | --- |\n| 1 | 2 |\n    see [w](dispatch://CORE-1)\n",
    "| a |\n| --- |\n    CORE-1\n",
    "| a | b |\n| --- | --- |\n| 1 | 2 |\n    | CORE-1 | 3 |\n",
    "> | a |\n> | --- |\n> | 1 |\n>     CORE-1\n",
    "- | a |\n  | --- |\n  | 1 |\n      CORE-1\n",
    "| a | b |\n| --- | --- |\n| 1 | 2 |\n    :::ask{#q1}\n",
    "[w]: /a`b\nCORE-1 and `code` [w]\n",
    "[w]: /a\n===\n    CORE-1\n",
    "| a | b |\n| --- | --- |\n| `x | CORE-1` | z |\n",
    ":::word\n    CORE-1\n:::\n",
    ":::note[label]\n    CORE-1\n:::\n",
    "<div>\n`CORE-1`\n</div>\n\nCORE-2\n",
    "<details>\n\nCORE-1 `CORE-2`\n\n</details>\n",
    "[w] and [x][w] and [w][] and ![w]\n\n[w]: /u\n",
    ":::ask{#q1}\nWhich?\n:::\n\n[a]: http://x\n",
    "<div>x</div>\n\n:::ask{#q1}\nWhich?\n:::\n",
    ":::ask{#q1}\nWhich?\n",
    "a\n\n[w]: /u\n\nb\n",
    "::leaf{#x}\n\na\n",
  ])("refuses %j", (markdown) => {
    expect(read(markdown, "stored").kind).toBe("refused");
  });
});

test("a refusal names its block and the bytes that it takes", () => {
  const before = "é first\n\n> second\n\n";
  const from = Buffer.byteLength(before);
  const { block } = refusalOf(`${before}> a\n> \n> <div>\n\nlast\n`);
  expect(block).toEqual({ index: 2, from, to: from + "> a\n> \n> <div>".length });
});

test("the first refusal of a text is the one given", () => {
  const { reason } = refusalOf(`::leaf\n\n<div>\n`);
  expect(reason).toBe("line 1: leaf directives (::name) are not supported");
  expect(refusalOf("<div>\n\n::leaf\n").kind).toBe("html");
});

test.each([
  ["a\n\n", 3],
  ["a\r\n\r\n", 3],
  ["a\rb\r\r", 4],
])("a typed block behind %j is given as it is written", (before, line) => {
  expect(refusalOf(`${before}:::callout{#c nope="1"}\nx\n:::\n`)).toMatchObject({
    kind: "typed",
    typed: { name: "callout", attributes: { id: "c", nope: "1" }, line },
    block: { index: 1 },
  });
});

describe("a row wider than its table", () => {
  const TABLE = "| a | b |\n| - | - |\n";

  test("is refused with its numbers and its opening words", () => {
    const long = "| 1 | 2 | words that go on and on and on, past forty |";
    const { kind, row } = refusalOf(`${TABLE}${long}\n`);
    expect({ kind, row }).toEqual({
      kind: "row",
      row: { cells: 3, width: 2, opening: "| 1 | 2 | words that go on and on and on…" },
    });
  });

  test("loses an empty cell, and a short row gets one", () => {
    expect(readsAs(`${TABLE}| 1 | 2 | |\n| 1 |\n`)).toBe(readsAs(`${TABLE}| 1 | 2 |\n| 1 | |\n`));
  });
});

describe("a limit", () => {
  const nested = (depth: number) => `${"> ".repeat(depth)}a\n`;
  const marked = (depth: number) => `${"**".repeat(depth)}a${"**".repeat(depth)}\n`;
  const rows = (cells: number) => {
    const line = (written: number) => `${"| x ".repeat(written)}|\n`;
    const width = 101;
    const short = Math.floor(cells / (width - 1));
    const rest = cells % (width - 1);
    return `${line(width)}${"| - ".repeat(width)}|\n${line(1).repeat(short)}${rest ? line(width - rest) : ""}`;
  };

  test("of blocks in blocks", () => {
    expect(read(nested(100)).kind).toBe("answered");
    expect(refusalOf(nested(101)).reason).toStartWith("line 1 opens a block inside 100 blocks");
  });

  test("of marks in marks", () => {
    expect(read(marked(100)).kind).toBe("answered");
    expect(refusalOf(marked(101)).reason).toStartWith(
      "line 1 starts text nested inside more than 100 inline marks"
    );
  });

  test("of cells that fill short rows, in a sent text alone", () => {
    expect(read(rows(10_000)).kind).toBe("answered");
    expect(refusalOf(rows(10_001)).kind).toBe("cells");
    expect(read(rows(10_001), "stored").kind).toBe("answered");
  });

  test("of elements, in a sent text alone", () => {
    const words = (count: number) => "a\n\n".repeat(count);
    expect(read(words(16_384)).kind).toBe("answered");
    expect(refusalOf(words(16_385)).kind).toBe("elements");
    expect(read(words(16_385), "stored").kind).toBe("answered");
  });
});

describe("a link definition", () => {
  test("is spelled inline in a sent text, and kept as text where nothing uses it", () => {
    const markdown = '[a] and ![b][a]\n\n[a]: /u "t"\n[c]: https://x.test/a_b *d*\n';
    const reading = read(markdown.replace(" *d*", ""));
    expect(reading).toMatchObject({ kind: "answered", links: true, starts: [0, 29] });
    expect(text.writeRuns([{ blocks: reading.blocks, place: "whole" }])[0]).toMatchObject({
      markdown: '[a](/u "t") and ![b](/u "t")\n\n\\[c]: https://x.test/a_b\n',
    });
  });

  test("is refused in a stored text", () => {
    expect(refusalOf("[a]\n\n[a]: /u\n", "stored")).toMatchObject({
      reason: "unsupported markdown block LinkReferenceDefinition",
      block: { index: 1, from: 5, to: 12 },
    });
  });

  test("whose label opens with a caret and holds a space is refused as a footnote's", () => {
    for (const source of ["sent", "stored"] as const) {
      expect(refusalOf("y[^a b]\n\n[^a b]: x\n", source).reason).toStartWith(
        "a footnote definition whose label holds whitespace"
      );
    }
  });

  test("leaves its list item with the spacing that the item is written with", () => {
    const spreadOf = (markdown: string) => read(markdown).blocks[0].child(0).attrs.spread;
    expect(spreadOf("- [b]: /v\n  x\n")).toBe(true);
    expect(spreadOf("- a\n\n  [b]: /v\n- x [b]\n")).toBe(false);
  });

  test("is refused where its address would be lost", () => {
    expect(refusalOf("[][a]\n\n[a]: /u\n").reason).toStartWith('line 1 links no text to "/u"');
  });
});

describe("a refused stored text", () => {
  test("keeps the blocks that it can, with their places", () => {
    const markdown = "- [x] done\n- [ ] open\n\n  <div>\n\nlast\n";
    const reading = read(markdown, "stored");
    expect(reading.kind).toBe("refused");
    expect(reading.blocks.map((block) => block.toString())).toEqual([
      'bullet_list(list_item(paragraph("done")), list_item(paragraph("open")))',
      'paragraph("last")',
    ]);
    expect(reading.blocks[0].children.map(({ attrs }) => attrs.checked)).toEqual([true, false]);
    expect(reading.starts).toEqual([0, 32]);
    expect(reading.source.map(({ path, type }) => `${path} ${type}`)).toEqual([
      "0 bullet_list",
      "0.0 list_item",
      "0.0.0 paragraph",
      "0.1 list_item",
      "0.1.0 paragraph",
      "1 paragraph",
    ]);
  });

  test("lists its typed blocks under an old opener and with CR LF", () => {
    for (const markdown of [":::callout\nx\n:::\n", `${CALLOUT}\r\nx\r\n:::\r\n`]) {
      const { kind, source } = read(markdown, "stored");
      expect(kind).toBe("refused");
      expect(source).toMatchObject([
        { path: "0", type: "callout", from: 0, to: markdown.trimEnd().length },
        { path: "0.0", type: "paragraph" },
      ]);
    }
    expect(read(`${CALLOUT}\r\nx\r\n:::\r\n`).kind).toBe("answered");
  });

  test("leaves the other pieces good", () => {
    const pieces = ["<div>\n", "good\n"].map((markdown) => {
      return { markdown, source: "stored" as const, place: "whole" as const };
    });
    expect(text.readPieces(pieces).map(({ kind }) => kind)).toEqual(["refused", "answered"]);
  });
});
