/**
 * Writer regressions from the Markdown side-by-side inputs. A readable seed keeps its text,
 * marks, attributes and stable writing. An edit can need a blank line that spreads its item;
 * the read that settles that edit must keep its blocks and then write stably.
 */
import { beforeAll, expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const host = createEngineHost(serverBlockSchema);
beforeAll(async () => {
  await host.ready;
});
const policy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;
function read(markdown: string): DocumentJSON {
  const answer = host.call({ op: "read", markdown, policy });
  if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
  return answer.doc as DocumentJSON;
}
function write(doc: DocumentJSON): string {
  const answer = host.call({ op: "write", doc });
  if (!("markdown" in answer)) throw new Error(JSON.stringify(answer));
  return answer.markdown;
}
function roundTrip(markdown: string): DocumentJSON {
  const tree = read(markdown);
  const written = write(tree);
  const back = read(written);
  expect(back, `${JSON.stringify(markdown)} written as ${JSON.stringify(written)}`).toEqual(tree);
  expect(write(back)).toBe(written);
  return tree;
}

test("footnote labels keep their characters and resolve to the same definitions", () => {
  // The source identifiers of call and definition must match before their references decode.
  for (const label of [
    "f&amp;g",
    "&#10;",
    "&#13;",
    "&#9;",
    "&#32;&#X26;x;",
    "a\\\\b",
    "a\\]b",
    "a&#91;b",
    "&amp;amp;",
    "note",
  ]) {
    const tree = roundTrip(`x[^${label}]\n\n[^${label}]: d\n`);
    expect(tree.content?.[0]?.content?.[1]?.type).toBe("footnote_reference");
    expect(tree.content?.[1]?.type).toBe("footnote_definition");
  }
});

test("whitespace-only fenced code lines in footnotes do not acquire the definition indentation", () => {
  for (const line of ["", " ", "  ", "   ", "     ", "\t", "  \t"]) {
    for (const quote of [false, true]) {
      let markdown = `x[^f]\n\n[^f]: a\n\n    \`\`\`\n       code\n${line}\n    \`\`\`\n`;
      if (quote) {
        markdown = `x[^f]\n\n${markdown
          .slice(7)
          .split("\n")
          .map((part) => `> ${part}`)
          .join("\n")}\n`;
      }
      const tree = roundTrip(markdown);
      const definition = quote ? tree.content?.[1]?.content?.[0] : tree.content?.[1];
      expect(definition?.content?.[1]?.content?.[0]?.text).toBe(`   code\n${line}`);
    }
  }
});

test("typed-block fences exceed closing colon lines inside their fenced code", () => {
  for (const colon of ["::: ", "::::", "  :::::", "   ::::::\t"]) {
    const fence = ":".repeat(colon.trim().length + 1);
    const markdown = `${fence}callout{#c kind="note" title="Code"}\n\`\`\`text\na\n${colon}\nb\n\`\`\`\n${fence}\n`;
    const tree = roundTrip(markdown);
    expect(tree.content?.[0]?.content?.[0]?.content?.[0]?.text).toBe(`a\n${colon}\nb`);
  }
  roundTrip(
    '::::callout{#o kind="note" title="Outer"}\n:::callout{#i kind="warning" title="Inner"}\nx\n:::\n::::\n'
  );
});

test("the sole reader keeps marks around NEL", () => {
  for (const marker of ["*", "**", "~~"]) {
    roundTrip(`${marker}a\u0085b${marker}\n`);
    roundTrip(`${marker}\u0085${marker}\n`);
  }
});

/** A paragraph's text and each mark's type (and a link's address and title) over each range it
 *  covers, touching ranges joined. */
function readingOf(nodes: readonly DocumentJSON[]): [string, string[]] {
  let text = "";
  const open = new Map<string, number>();
  const ranges: string[] = [];
  for (const node of [...nodes, { type: "end" } as DocumentJSON]) {
    const held = new Set(
      (node.marks ?? []).map((mark) =>
        mark.type === "link"
          ? `link ${JSON.stringify([mark.attrs?.href ?? "", mark.attrs?.title ?? null])}`
          : mark.type
      )
    );
    for (const [type, from] of open) {
      if (!held.has(type)) {
        ranges.push(`${type} ${from} ${text.length}`);
        open.delete(type);
      }
    }
    for (const type of held) if (!open.has(type)) open.set(type, text.length);
    text += node.type === "text" ? (node.text ?? "") : node.type === "hardbreak" ? "\n" : "";
  }
  return [text, ranges.sort()];
}

test("runs after NEL beside a marker or a touching run read back with every mark", () => {
  const strong = (text: string, marker = "*") => ({
    type: "text",
    text,
    marks: [{ type: "strong", attrs: { marker } }],
  });
  const emphasis = (text: string, marker = "*") => ({
    type: "text",
    text,
    marks: [{ type: "emphasis", attrs: { marker } }],
  });
  const plain = (text: string) => ({ type: "text", text });
  const rows = [
    [plain("x"), strong("Zed\u0085"), emphasis("~Mid"), plain("y")],
    [plain("x"), emphasis("Zed\u0085"), strong("~Mid"), { type: "hardbreak" }, plain("y")],
    // A one-character mark touching another, with U+0085 beyond the pair's other run.
    [plain("x\u0085"), strong("d"), emphasis("e"), plain("y")],
    [plain("x"), emphasis("de"), strong("f"), plain("\u0085y")],
  ] as DocumentJSON[][];
  for (const content of rows) {
    const tree = { type: "doc", content: [{ type: "paragraph", content }] } as DocumentJSON;
    const markdown = write(tree);
    const back = read(markdown);
    expect(readingOf(back.content?.[0]?.content ?? []), JSON.stringify(markdown)).toEqual(
      readingOf(content)
    );
    expect(write(back)).toBe(markdown);
  }
});

test("a table in a tight item keeps the block after it out of its rows", () => {
  for (const following of [
    "after",
    "| h2 |\n  | --- |\n  | c2 |",
    "2. ordered",
    "a\\\n  b\n  ===",
  ]) {
    const markdown = `* x\n\n  | h |\n  | --- |\n  | c |\n\n  ${following}\n`;
    const expected = read(markdown);
    const tight = structuredClone(expected);
    const tighten = (node: DocumentJSON): void => {
      if ((node.type === "list_item" || node.type === "bullet_list") && node.attrs)
        node.attrs.spread = false;
      for (const child of node.content ?? []) tighten(child);
    };
    tighten(tight);
    const written = write(tight);
    expect(read(written), JSON.stringify(written)).toEqual(expected);
  }
});

test("a link or image destination beginning with an angle bracket keeps the bracket", () => {
  for (const markdown of ["[c](\\<z)\n", "![a](\\<z)\n", "[c](x<z)\n", "![a](x<z)\n"]) {
    roundTrip(markdown);
  }
});

test("link syntax keeps delimiter marks around vertical tabs at their boundaries", () => {
  const link = { type: "link", attrs: { href: "https://e.x", title: null } };
  const plain = (text: string) => ({ type: "text", text });
  for (const type of ["strong", "emphasis", "strike_through"]) {
    const mark = { type };
    for (const content of [
      [
        plain("x"),
        { ...plain("A"), marks: [link] },
        { ...plain("Zed\v"), marks: [link, mark] },
        { ...plain("B"), marks: [link] },
        plain("y"),
      ],
      [
        plain("x"),
        { ...plain("A"), marks: [link] },
        { ...plain("Zed\v"), marks: [link, mark] },
        plain("y"),
      ],
      [
        plain("x"),
        { ...plain("\vZed"), marks: [link, mark] },
        { ...plain("q"), marks: [mark] },
        plain("y"),
      ],
    ] as DocumentJSON[][]) {
      const tree = { type: "doc", content: [{ type: "paragraph", content }] } as DocumentJSON;
      const markdown = write(tree);
      const back = read(markdown);
      expect(readingOf(back.content?.[0]?.content ?? []), JSON.stringify(markdown)).toEqual(
        readingOf(content)
      );
      expect(write(back)).toBe(markdown);
    }
  }
});

test("code span line endings before inline HTML keep their characters inside containers", () => {
  for (const markdown of [
    "> A quote with `code\n> <b>\n> across` lines.\n",
    "- An item with `code\n  </b>\n  across` lines.\n",
    "> A quote with `code\n> <b> and more\n> across` lines.\n",
  ]) {
    const tree = roundTrip(markdown);
    const paragraph =
      tree.content?.[0]?.type === "blockquote"
        ? tree.content?.[0]?.content?.[0]
        : tree.content?.[0]?.content?.[0]?.content?.[0];
    expect(paragraph?.content?.[1]?.text).toContain("code\n");
  }
});

test("lists in footnotes and quotes keep every list and item's spread", () => {
  for (const markdown of [
    "- a\n\n- b\n\n- c\n",
    "- a\n- b\n\n- c\n",
    "1. a\n\n2. b\n",
    "- x\n  - a\n\n  - b\n",
    ':::callout{#c1 kind="note" title="T"}\n- a\n\n- b\n:::\n',
    "> - a\n>\n> - b\n",
    '> :::callout{#c1 kind="note" title="T"}\n> - a\n>\n> - b\n> :::\n',
    "Text[^f].\n\n[^f]: - a\n\n    - b\n",
    "> Text[^f].\n>\n> [^f]: - a\n>\n>     - b\n",
    "> - a\n>   - n\n>\n>\n> - b\n",
    "> Text[^f].\n>\n> [^f]: - a\n>       - n\n>\n>\n>     - b\n",
    "> - a\n>   - b\n>\n>   - c\n> - z\n",
    "> - [^d]: d\n>\n>\n> - b\n",
    "> - a\n>   [^d]: d\n>\n> - b\n",
    "- x\n  - a\n\n  - \n  - b\n\n  - c\n",
    "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n",
    // The same count applies after a list before another block, or at its container's end.
    "> - a\n>   - n\n>\n>\n\nafter\n",
    "> - a\n>\n>\n> para\n",
    "> Text[^f].\n>\n> [^f]: - a\n>\n>\n>     para\n",
    "> - [^d]: d\n>\n>\n> para\n",
    '> :::callout{#c1 kind="note" title="T"}\n> - a\n>   - n\n>\n>\n> :::\n',
    // A spread item in a definition keeps the blank line after its list before a block that
    // opens on its own: the line spreads the item.
    "x[^f]\n\n[^f]: 1. - >\n\n       b\n",
    'x[^f]\n\n[^f]: 1. - a\n\n       :::callout{#c1 kind="note" title="T"}\n       x\n       :::\n',
  ]) {
    roundTrip(markdown);
  }
});

test("a spread item's only block carries the line that spreads it", () => {
  for (const markdown of [
    // A typed block the item writes alone, and one holding only an empty paragraph in a tight item.
    '-\n  :::callout{#c4 kind="note" title="T"}\n  p\n\n  :::\n',
    '* :::callout{#c15 kind="note" title="T"}\n  :::\n',
    // A footnote definition the item writes alone opens on the line after its label.
    "Text[^a].\n\n* [^a]:\n      a\n",
  ]) {
    roundTrip(markdown);
  }
});

test("ordered list numbers stay within nine digits", () => {
  const item = (text: string) => ({
    type: "list_item",
    content: [{ type: "paragraph", content: [{ type: "text", text }] }],
  });
  for (const [order, opening] of [
    [999_999_999, "999999999. a\n999999999. b\n"],
    [2 ** 40, "1. a\n2. b\n"],
    [-4, "1. a\n2. b\n"],
  ] as const) {
    const tree = {
      type: "doc",
      content: [{ type: "ordered_list", attrs: { order }, content: [item("a"), item("b")] }],
    } as DocumentJSON;
    const markdown = write(tree);
    expect(markdown).toBe(opening);
    expect(read(markdown).content?.[0]?.content?.length).toBe(2);
  }
});

test("a table cell keeps the whitespace at its edges", () => {
  roundTrip("| h |\n| --- |\n| &#x20;x&#x20; |\n");
});

test("an email before a text opening with an address is written bare", () => {
  for (const markdown of [
    "a\\_b@c.dd\\.@y.zz\n",
    "- a\\_b@c.dd\\.@y.zz\n",
    "> a\\_b@c.dd\\.@y.zz\n",
  ]) {
    roundTrip(markdown);
  }
});

test("an email after a slash and www prefix keeps its address and the preceding text", () => {
  const markdown = "x /www.x.test.a_b@c.dd y\n";
  const tree = read(markdown);
  expect(read("x /www.<x.test.a_b@c.dd> y\n")).not.toEqual(tree);
  roundTrip(markdown);
});

test("a bare dispatch address keeps its @ as written", () => {
  for (const markdown of [
    "Ask dispatch://person/john.doe@example.com now.\n",
    "Ask dispatch://person/person-2@example.com now.\n",
    "> See dispatch://person/a.b@x.test and mail c.d@y.test.\n",
  ]) {
    roundTrip(markdown);
  }
  expect(write(read("Ask dispatch://person/john.doe@example.com now.\n"))).toBe(
    "Ask dispatch://person/john.doe@example.com now.\n"
  );
});

/** Whether `tree` holds a link mark anywhere. */
function holdsLink(tree: DocumentJSON): boolean {
  return (
    (tree.marks ?? []).some((mark) => mark.type === "link") ||
    (tree.content ?? []).some((child) => holdsLink(child))
  );
}

// Each reads as plain text: an empty link splits the text a literal autolink would read, and the
// document drops it. The writer must write that text so it reads back plain, and stably.
const plainAddressRows: readonly (readonly [name: string, markdown: string])[] = [
  ["a web address after a semicolon", "The quick fox x;http[]()s://x.test jumps\n"],
  ["a www address", "a x;ww[]()w.x.test b\n"],
  ["an email", "a x;user[]()@x.test b\n"],
  ["an upper-case address", "a x;HTTP[]()S://X.TEST b\n"],
  ["a mixed-case www address", "a x;Ww[]()W.x.test b\n"],
  ["several addresses", "x;http[]()s://a.test y;ww[]()w.b.test z;u[]()@c.test\n"],
  ["a www chain", "x;ww[]()w.ww[]()w.x.test\n"],
  ["two addresses joined by a comma", "x;http[]()s://a.test,http[]()s://b.test\n"],
  ["an email chain", "x;a[]()@b.test[]()@d.test\n"],
  ["an address in emphasis", "x;*http[]()s://x.test*\n"],
  ["an address in strong after plain text", "x;**a http[]()s://x.test**\n"],
  ["an address split across a strong", "x;htt**p[]()s://x.test**\n"],
  ["an address beside inline code", "`code`http[]()s://x.test\n"],
  ["a literal empty link's characters before an address", "a \\[\\]\\(\\) http[]()s://x.test b\n"],
  ["an address in a quote", "> a x;http[]()s://x.test b\n"],
  ["an address in a list item", "- a x;http[]()s://x.test b\n"],
  ["an address in a table cell", "| a |\n| - |\n| x;http[]()s://x.test |\n"],
  ["an address in a heading", "## a x;http[]()s://x.test b\n"],
];

for (const [name, markdown] of plainAddressRows) {
  test(`plain text holding ${name} reads back as plain text`, () => {
    const tree = roundTrip(markdown);
    expect(holdsLink(tree), `${JSON.stringify(markdown)} reads with a link`).toBe(false);
  });
}

test("a link mark over an address stays a link beside a plain address", () => {
  for (const markdown of [
    "a [https://x.test](https://x.test) and x;http[]()s://y.test\n",
    "a <https://x.test> and x;ww[]()w.y.test\n",
    "mail [u@x.test](mailto:u@x.test) or x;v[]()@y.test\n",
  ]) {
    const tree = roundTrip(markdown);
    expect(holdsLink(tree), `${JSON.stringify(markdown)} keeps its link`).toBe(true);
  }
});

// U+0085 and then a strong over `!` and a web address: the run opens after U+0085 only with an
// empty link between them, and the address reads as plain text only with one after its first `w`.
// The writer writes one empty link at each place and never two together, and the browser's reader
// and the server's strict reader read the text, the strong over its words and no link.
test("an address beside a mark run takes one empty link at each place", async () => {
  const tree = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: "x\u0085" },
          {
            type: "text",
            text: "!www.zed.com",
            marks: [{ type: "strong", attrs: { marker: "*" } }],
          },
          { type: "text", text: " b" },
        ],
      },
    ],
  } as DocumentJSON;
  const written = write(tree);
  expect(written.split("[]()").length - 1, written).toBe(2);
  expect(written, written).toMatch(/\u0085\[\]\(\)(?:\*\*|__)!w\[\]\(\)ww\\?\.zed/);
  const strict = roundTrip(written);
  const browser = (await createHeadlessProof({ blockSchema: serverBlockSchema })).parseMarkdown(
    written
  );
  for (const [reader, paragraph] of [
    ["strict", strict.content?.[0]],
    ["browser", browser.firstChild?.toJSON() as DocumentJSON | undefined],
  ] as const) {
    expect(
      (paragraph?.content ?? []).map((run) => [run.text, (run.marks ?? []).map((m) => m.type)]),
      reader
    ).toEqual([
      ["x\u0085", []],
      ["!www.zed.com", ["strong"]],
      [" b", []],
    ]);
  }
});

test("U+0085 marker repairs use the engine's proof-span reading", () => {
  for (const [marker, type] of [
    ["*", "emphasis"],
    ["**", "strong"],
  ]) {
    for (const first of ["_", "~"]) {
      const tree = roundTrip(
        `a\u0085${marker}${first}b${marker} c<span data-proof="authored" data-by="human:alice">d</span>\n`
      );
      expect(readingOf(tree.content?.[0]?.content ?? [])).toEqual([
        `a\u0085${first}b cd`,
        [`${type} 2 4`, "proofAuthored 6 7"].sort(),
      ]);
    }
  }
});

test("a quoted list that cannot interrupt a tight item's paragraph stays a list", () => {
  for (const markdown of [
    "- A tight item.\n  >\n  > 2. Quoted, numbered from two.\n",
    "- Another.\n  >\n  > > 3. Two quotes down.\n",
    "- An empty item.\n  >\n  > -\n",
  ]) {
    let quoted = roundTrip(markdown).content?.[0]?.content?.[0]?.content?.[1];
    while (quoted?.type === "blockquote") quoted = quoted.content?.[0];
    expect(quoted?.type, markdown).toMatch(/^(bullet|ordered)_list$/);
  }
});

test("list and definition endings inside tight items keep their own blocks", () => {
  for (const markdown of [
    "- [^uk]: - a\n      ```\n      x\n      ```\n  tail\n",
    "> - [^qd]: a\n>\n>   tail\n",
    "> - [^qe]: a\n>\n>\n>   tail\n",
  ]) {
    roundTrip(markdown);
  }
});

test("a later HTML line after a hard break keeps its own leading spaces", () => {
  for (const markdown of [
    'x\\\n<span a="\n     - y\n">\n',
    'x\\\n<span a="\n    1. y\n">\n',
    '> x\\\n> <span a="\n>      - y\n> ">\n',
    'x\\\n<span a="\n      z\n">\n',
  ]) {
    roundTrip(markdown);
  }
});

test("a tight list item holding a footnote definition with a sublist stays tight", () => {
  const tree = roundTrip("x[^n]\n\n- [^n]: a\n      - b\n");
  const item = tree.content?.[1]?.content?.[0];
  expect(item?.type).toBe("list_item");
  expect(item?.attrs?.spread).toBe(false);
});

test("a typed block's fence outgrows a tab-indented colon line past its container's column", () => {
  for (const markdown of [
    'Intro.\n\n* item\n  ::::callout{#c1 kind="note" title}\n  ```\n  a\n  \t:::\n  b\n  ```\n  ::::\n\nAfter.\n',
    'Intro.\n\n* item\n  ::::callout{#c1 kind="note" title}\n  ```\n  a\n   \t:::\n  b\n  ```\n  ::::\n\nAfter.\n',
    'Intro.\n\n1. item\n   ::::callout{#c1 kind="note" title}\n   ```\n   a\n   \t:::\n   b\n   ```\n   ::::\n\nAfter.\n',
    'Intro.\n\n> ::::callout{#c1 kind="note" title}\n> ```\n> a\n> \t:::\n> b\n> ```\n> ::::\n\nAfter.\n',
  ]) {
    roundTrip(markdown);
  }
});

test("touching marks keep a noncharacter's range without a replacement reference", () => {
  for (const character of ["\uFDD0", "\uFDD0\u0085", "\u{1FFFE}"]) {
    for (const [outer, inner, outsideRun, insideRun] of [
      ["strong", "emphasis", "**", "_"],
      ["emphasis", "strong", "*", "__"],
    ] as const) {
      const source = `${outsideRun}.${outsideRun}${insideRun}${character}${insideRun}${outsideRun}.${outsideRun}`;
      for (const prefix of ["", "* ", "> "]) {
        const tree = read(`${prefix}${source}\n`);
        let paragraph = tree.content?.[0];
        while (paragraph !== undefined && paragraph.type !== "paragraph") {
          paragraph = paragraph.content?.[0];
        }
        expect(readingOf(paragraph?.content ?? [])).toEqual([
          `.${character}.`,
          [
            `${outer} 0 1`,
            `${inner} 1 ${1 + character.length}`,
            `${outer} ${1 + character.length} ${2 + character.length}`,
          ].sort(),
        ]);
        const written = write(tree);
        expect(written).toContain(character);
        const back = read(written);
        expect(back, JSON.stringify(written)).toEqual(tree);
        expect(write(back)).toBe(written);
      }
    }
  }
});

const itemCallout = ':::callout{#c1 kind="note" title="T"}';
const itemTable = "  | h | i |\n  | --- | --- |\n  | c | d |\n";
const itemBlockPairs = [
  {
    name: "a paragraph after a quote",
    before: `- a\n  ${itemCallout}\n  > q\n  \`\`\`\n  x\n  \`\`\`\n  r\n  :::\n- b\n`,
    after: `- a\n\n  ${itemCallout}\n  > q\n\n  r\n  :::\n- b\n`,
  },
  {
    name: "an ordered list that cannot interrupt a paragraph",
    before: `- a\n  ${itemCallout}\n  q\n  \`\`\`\n  x\n  \`\`\`\n  2. r\n  :::\n- b\n`,
    after: `- a\n\n  ${itemCallout}\n  q\n\n  2. r\n  :::\n- b\n`,
  },
  {
    name: "a list whose first item is empty",
    before: `- a\n  ${itemCallout}\n  q\n  \`\`\`\n  x\n  \`\`\`\n  -\n  :::\n- b\n`,
    after: `- a\n\n  ${itemCallout}\n  q\n\n  - \n  :::\n- b\n`,
  },
  {
    name: "a quote after a quote",
    before: `- a\n  ${itemCallout}\n  > q\n  \`\`\`\n  x\n  \`\`\`\n  > r\n  :::\n- b\n`,
    after: `- a\n\n  ${itemCallout}\n  > q\n\n  > r\n  :::\n- b\n`,
  },
  {
    name: "a table after a list inside a typed block",
    before: `- a\n  ${itemCallout}\n  - q\n  \`\`\`\n  x\n  \`\`\`\n${itemTable}  :::\n- b\n`,
    after: `- a\n\n  ${itemCallout}\n  - q\n\n${itemTable}  :::\n- b\n`,
  },
  {
    name: "a table after a list among an item's own blocks",
    before: `- a\n  - q\n  \`\`\`\n  x\n  \`\`\`\n${itemTable}- b\n`,
    after: `- a\n\n  - q\n\n${itemTable}- b\n`,
  },
] as const;

for (const row of itemBlockPairs) {
  test(`item blocks do not spread their tight item: ${row.name}`, () => {
    const tree = roundTrip(row.before);
    expect(tree.content?.[0]?.content?.[0]?.attrs?.spread).toBe(false);
  });

  test(`deleting a separator keeps item blocks apart: ${row.name}`, () => {
    const removeCode = (node: DocumentJSON): DocumentJSON => {
      if (node.content === undefined) return node;
      return {
        ...node,
        content: node.content.filter((child) => child.type !== "code_block").map(removeCode),
      };
    };
    const edited = removeCode(read(row.before));
    const written = write(edited);
    const settled = read(written);
    expect(settled, JSON.stringify(written)).toEqual(read(row.after));
    const canonical = write(settled);
    expect(read(canonical)).toEqual(settled);
    expect(write(read(canonical))).toBe(canonical);
  });
}

test("a replaced paragraph keeps the text after its inserted sublist", () => {
  const source = read("- foo one bar\n- two\n");
  const list = source.content?.[0];
  const item = list?.content?.[0];
  const paragraph = item?.content?.[0];
  const sublist = read("- a\n- b\n").content?.[0];
  if (
    list === undefined ||
    item === undefined ||
    paragraph === undefined ||
    sublist === undefined
  ) {
    throw new Error("the source has no first item and paragraph");
  }
  const edited = {
    ...source,
    content: [
      {
        ...list,
        content: [
          {
            ...item,
            content: [
              { ...paragraph, content: [{ type: "text", text: "foo" }] },
              sublist,
              { ...paragraph, content: [{ type: "text", text: "bar" }] },
            ],
          },
          ...(list.content?.slice(1) ?? []),
        ],
      },
    ],
  };
  const written = write(edited);
  const settled = read(written);
  expect(settled, JSON.stringify(written)).toEqual(read("- foo\n\n  - a\n  - b\n\n  bar\n- two\n"));
  const canonical = write(settled);
  expect(read(canonical)).toEqual(settled);
  expect(write(read(canonical))).toBe(canonical);
});

test("tight and spread task items keep their checkboxes around a callout", () => {
  for (const [name, markdown, spread] of [
    [
      "tight task item holding a callout",
      `- [x] a\n  ${itemCallout}\n  > q\n  \`\`\`\n  x\n  \`\`\`\n  r\n  :::\n- [ ] b\n`,
      false,
    ],
    [
      "spread task item holding a callout",
      `- [x] a\n\n  ${itemCallout}\n  > q\n\n  r\n  :::\n\n- [ ] b\n`,
      true,
    ],
  ] as const) {
    const tree = roundTrip(markdown);
    const first = tree.content?.[0]?.content?.[0];
    const second = tree.content?.[0]?.content?.[1];
    expect(first?.attrs?.checked, name).toBe(true);
    expect(first?.attrs?.spread, name).toBe(spread);
    expect(second?.attrs?.checked, name).toBe(false);
    expect(write(tree), name).toContain("[x] a");
    expect(write(tree), name).toContain("[ ] b");
  }
});

test("an empty sublist after a table in a tight item opens on its marker line", () => {
  // Main's and P0's Go readers and the strict reader read either bullet here alike, so the row
  // holds the marker line, written with the writer's own bullet.
  const bullet = write(read("- x\n")).charAt(0);
  for (const [name, markdown, markerLine] of [
    [
      "bullet list container",
      "- ```\n  indented code\n  ```\n  | a | b |\n  | --- | --- |\n  - - \n\nNext.\n",
      `  ${bullet} ${bullet}\n`,
    ],
    [
      "ordered list container",
      "1. ```\n   indented code\n   ```\n   | a | b |\n   | --- | :---: |\n   1. - \n\nNext.\n",
      `   1. ${bullet}\n`,
    ],
  ] as const) {
    const tree = roundTrip(markdown);
    const written = write(tree);
    expect(written, name).toContain(markerLine);
  }
  // Three nested empty bullet lists after a table stay safe from becoming a `* * *` rule.
  roundTrip("- ```\n  x\n  ```\n  | a | b |\n  | - | - |\n  -\n    -\n      -\n\nNext.\n");
});

test("a single empty item after a standalone table uses a compatible bullet", () => {
  for (const [markdown, markerLine] of [
    ["- ```\n  indented code\n  ```\n  | a | b |\n  | - | - |\n  -\n\nNext.\n", "  -\n"],
    ["1. ```\n   indented code\n   ```\n   | a | b |\n   | - | - |\n   -\n\nNext.\n", "   -\n"],
  ]) {
    const tree = roundTrip(markdown);
    expect(write(tree)).toContain(markerLine);
  }
  roundTrip("* intro\n  | a | b |\n  | - | - |\n  *\n\nNext.\n");
});

test("a required table gap is stable on the first write of an edited tight item", () => {
  for (const rows of ["|   |   |\n| - | - |\n| a | b |", "| a | b |\n| - | - |\n|   |   |"]) {
    const table = rows
      .split("\n")
      .map((line) => `    ${line}`)
      .join("\n");
    const settled = read(`- top\n  - Intro\n\n${table}\n\n    &#x20;end\n`);
    const tighten = (node: DocumentJSON): DocumentJSON => ({
      ...node,
      ...(node.type === "list_item" && node.content?.some((child) => child.type === "table")
        ? { attrs: { ...node.attrs, spread: false } }
        : {}),
      ...(node.content === undefined ? {} : { content: node.content.map(tighten) }),
    });
    const edited = tighten(settled);
    const before = JSON.stringify(edited);
    const first = write(edited);
    expect(JSON.stringify(edited)).toBe(before);
    expect(read(first)).toEqual(settled);
    expect(write(read(first))).toBe(first);
  }
});
