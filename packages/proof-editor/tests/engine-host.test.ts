import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json.js";
import {
  type ChangedBlock,
  EngineHost,
  type EngineRequest,
  type UploadPart,
  type WrittenPart,
} from "../src/engine-host.js";
import { serverBlockSchema } from "./block-schema-fixture";

const fixtures: readonly { readonly name: string; readonly markdown: string }[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

const document = `# A heading

A paragraph with **strong**, *emphasised* and \`code\` words, and [a link](https://example.test).

- one
- two

  - below two

1. first
2. second

> A quote.

| a | b |
| :--- | ---: |
| 1 | 2 |

\`\`\`go
func main() {}
\`\`\`

:::callout{#c1 kind="note" title="T"}
Inside.
:::`;

const ids = Array.from({ length: 64 }, (_, index) => `b-${index}`);

let host: EngineHost;

beforeAll(async () => {
  host = await EngineHost.create(serverBlockSchema);
});

const answer = <Answer>(request: EngineRequest) => host.call(request) as Answer;

const read = (markdown: string) =>
  answer<{ readonly doc: DocumentJSON }>({ op: "read", markdown, ids }).doc;

const write = (doc: DocumentJSON) =>
  answer<{ readonly markdown: string; readonly lines: readonly number[] }>({ op: "write", doc });

const upload = (part: UploadPart) =>
  answer<{ readonly parts: readonly WrittenPart[] }>({ op: "upload", ids, parts: [part] })
    .parts[0] as WrittenPart;

const edit = (given: ChangedBlock) =>
  answer<{ readonly parts: readonly WrittenPart[] }>({ op: "edit blocks", ids, blocks: [given] })
    .parts[0] as WrittenPart;

const blockOf = (markdown: string) => read(markdown).content?.[0] as DocumentJSON;

const withoutBlockIds = (content: unknown) =>
  JSON.parse(JSON.stringify(content, (key, value) => (key === "blockId" ? undefined : value)));

const texts = (content: unknown): string[] => {
  const found: string[] = [];
  JSON.stringify(content, (key, value) => {
    if (key === "text") found.push(value);
    return value;
  });
  return found;
};

describe("write", () => {
  test("gives a text that reads back as the same document", () => {
    const doc = read(document);
    const written = write(doc);
    expect(withoutBlockIds(read(written.markdown))).toEqual(withoutBlockIds(doc));
    expect(written.markdown).toBe(document);
  });

  test("gives the line on which each block starts", () => {
    const { markdown, lines } = write(read(document));
    const blocks = read(document).content ?? [];
    expect(lines).toHaveLength(blocks.length);
    for (const [index, line] of lines.entries()) {
      const end = lines[index + 1] ?? undefined;
      const block = markdown.split("\n").slice(line, end).join("\n");
      expect(withoutBlockIds(read(block).content)).toEqual(withoutBlockIds([blocks[index]]));
    }
  });

  test("gives nothing of a document that it refused to the next one", () => {
    const next = read("- one\n- two\n\nthree");
    const before = write(next);
    const paragraph = {
      type: "paragraph",
      content: [{ type: "text", text: "of another document" }],
    };
    const unnamed = {
      type: "callout",
      attrs: { kind: "note", blockId: null },
      content: [paragraph],
    };
    const quote = { type: "blockquote", content: [paragraph, unnamed] };
    expect(() => write({ type: "doc", content: [paragraph, quote] } as DocumentJSON)).toThrow(
      "missing blockId"
    );
    expect(write(next)).toEqual(before);
  });

  test("writes a lone carriage return in literal text as a line feed", () => {
    const text = (text: string) => ({ type: "text", text });
    const literal = (type: string, words: string) => ({ type, content: [text(words)] });
    const html = { type: "html", attrs: { value: "<div>\rx\n</div>" } };
    const code = { ...text("x\ry"), marks: [{ type: "inlineCode" }] };
    for (const [block, markdown, line] of [
      [literal("code_block", "x\ry"), "```\nx\ny\n```\n\nb", 5],
      [literal("code_block", "x\r\ry"), "```\nx\n\ny\n```\n\nb", 6],
      [{ type: "paragraph", content: [html] }, "<div>\nx\n</div>\n\nb", 4],
      [literal("frontmatter", "a: 1\rb: 2"), "---\na: 1\nb: 2\n---\n\nb", 5],
      [{ type: "paragraph", content: [code] }, "`x\ny`\n\nb", 3],
    ] as const) {
      const doc = { type: "doc", content: [block, literal("paragraph", "b")] } as DocumentJSON;
      expect(write(doc)).toMatchObject({ markdown, lines: [0, line] });
    }
  });

  test("counts no line for a carriage return in the title of a link", () => {
    const marks = [{ type: "link", attrs: { href: "/a", title: "one\rtwo" } }];
    const paragraph = (text: string, marks: readonly object[]) => ({
      type: "paragraph",
      content: [{ type: "text", text, marks }],
    });
    const content = [paragraph("road", marks), paragraph("b", [])];
    expect(write({ type: "doc", content } as DocumentJSON).lines).toEqual([0, 2]);
  });

  test("keeps a carriage return that a paragraph holds", () => {
    const paragraph = { type: "paragraph", content: [{ type: "text", text: "one\rroad" }] };
    const { markdown } = write({ type: "doc", content: [paragraph] });
    expect(markdown).toBe("one&#xD;road");
    expect(texts(read(markdown))).toEqual(["one\rroad"]);
  });
});

describe("line ends", () => {
  const texts = {
    "CR LF everywhere": "a\r\n\r\n```js\r\nx\r\n\r\ny\r\n```\r\n\r\nb\r\n",
    "a lone CR in code": "a\n\n```js\nx\ry\n```\n\nb\n",
    "two CR in code": "a\n\n```js\nx\r\ry\n```\n\nb\n",
    "a lone CR in HTML": "a\n\n<div>\nx\ry\n</div>\n\nb\n",
    "a lone CR in a paragraph": "a\n\nx\ry\n\nb\n",
    "a CR before CR LF": "a\n\nx\r\r\ny\n\nb\n",
    "a lone CR in math": "a\n\n$$\nx\ry\n$$\n\nb\n",
  };
  const fed = (markdown: string) => markdown.replace(/\r\n?/g, "\n");

  for (const [name, markdown] of Object.entries(texts)) {
    test(`reads ${name} as line feeds`, () => {
      const part = upload({ markdown, whole: true });
      expect(part).toEqual(upload({ markdown: fed(markdown), whole: true }));
      expect(part.markdown).not.toContain("\r");
      expect(read(markdown)).toEqual(read(fed(markdown)));
    });
  }

  test("takes the words of an edit with line feeds", () => {
    const block = blockOf("```\nx\n```");
    const given = (words: string) => edit({ block, changes: [{ from: 1, to: 1, with: words }] });
    expect(given("a\r\nb\rc")).toEqual(given("a\nb\nc"));
  });

  test("takes the stored text of a stretch with line feeds", () => {
    const stored = { starts: true, ends: true, nested: false, seat: "line" } as const;
    const given = (markdown: string) =>
      upload({
        markdown: "one\nroad",
        inside: { ...stored, markdown, block: blockOf("one\nway") },
      });
    expect(given("one\r\nway")).toEqual(given("one\nway"));
  });
});

describe("upload", () => {
  test("says of every text of the server's fixtures whether it reads back as the same blocks", () => {
    const wrong = fixtures.filter(({ markdown }) => {
      const part = upload({ markdown, opens: true, whole: true });
      const back = withoutBlockIds(read(part.markdown).content ?? []);
      return Bun.deepEquals(back, withoutBlockIds(part.content)) !== part.same;
    });
    expect(wrong.map(({ name }) => name)).toEqual([]);
    expect(fixtures.length).toBeGreaterThan(400);
  });

  test.each([["whole"], ["opens"]])(
    "writes a rule at the start of a document so that no front matter begins there: %s",
    (place) => {
      for (const after of ["Text.\n\n[^note]: z", "Text.\n\n---\n\nMore."]) {
        const written = upload({ markdown: `***\n\n${after}`, [place]: true });
        expect(written).toMatchObject({ same: true, open: false });
        expect(written.markdown.startsWith("***\n\nText.")).toBe(true);
      }
    }
  );

  test("says that a part leaves its fence open, and gives no blocks for it", () => {
    const open = upload({ markdown: "Text.\n\n```go\nfunc main() {", opens: true });
    expect(open).toMatchObject({ open: true, same: false, content: [], markdown: "" });
  });

  test("reads a fence that the part closes", () => {
    const markdown = "Text.\n\n```go\nfunc main() {\n```";
    const closed = upload({ markdown, opens: true });
    expect(closed).toMatchObject({ open: false, same: true, markdown, lines: [0, 2] });
  });

  test("closes the open fence of a part that is the whole document", () => {
    const whole = upload({ markdown: "```go\nfunc main() {", opens: true, whole: true });
    expect(whole).toMatchObject({
      open: false,
      same: true,
      markdown: "```go\nfunc main() {\n```",
    });
  });

  test("reads a reference to a footnote that the part names", () => {
    const markdown = "See this[^a].";
    const named = upload({ markdown, opens: false, footnotes: ["a"] });
    expect(named).toMatchObject({ open: false, same: true, markdown });
    expect(named.content).toHaveLength(1);
    expect(named.content[0]).toMatchObject({
      type: "paragraph",
      content: [
        { type: "text", text: "See this" },
        { type: "footnote_reference", attrs: { label: "a" } },
        { type: "text", text: "." },
      ],
    });
  });

  test("fills the rows that have fewer cells than the heading", () => {
    const filled = upload({
      markdown: "| a | b | c |\n| --- | :---: | --- |\n| 1 |\n| 1 | 2 | 3 |",
      opens: false,
    });
    expect(filled).toMatchObject({
      same: true,
      markdown: "| a | b | c |\n| --- | :---: | --- |\n| 1 |  |  |\n| 1 | 2 | 3 |",
    });
  });

  test("keeps a row with more cells than the heading, and says that it reads back otherwise", () => {
    const wider = upload({ markdown: "| a | b |\n| --- | --- |\n| 1 | 2 | 3 |", opens: false });
    expect(wider.same).toBe(false);
    const [table] = wider.content as readonly { readonly content: readonly DocumentJSON[] }[];
    expect(table?.content.map(({ content }) => content?.length)).toEqual([2, 3]);
  });

  test("reads a line break in inline code as the space that the writer puts there", () => {
    const written = upload({ markdown: "a `b\n**c` d", opens: false });
    expect(written).toMatchObject({ same: true, markdown: "a `b **c` d" });
    expect(upload({ markdown: written.markdown, opens: false }).content).toEqual(written.content);
    expect(upload({ markdown: "a `b\nc` d", opens: false })).toMatchObject({
      same: true,
      markdown: "a `b\nc` d",
    });
  });

  test.each([
    "snake_case, a__b, x_é and 2_3",
    "\\_a, b\\_ and c\\_**d**",
    "a\\\\\\_b",
    "# one_two",
    "| a_b |\n| --- |\n| **c_d** |",
  ])("writes an underscore with a backslash only outside a word: %s", (markdown) => {
    expect(upload({ markdown, opens: false })).toMatchObject({ same: true, markdown });
  });

  test.each([
    ["**one <br> two**", "**one** <br> **two**"],
    ["*one&#x20;*(two)", "*one* (two)"],
    ["~~one <i>two</i> three~~", "~~one~~ <i>~~two~~</i> ~~three~~"],
    [
      "[one <b>two</b> three](https://example.test)",
      "[one](https://example.test) <b>[two](https://example.test)</b> [three](https://example.test)",
    ],
    ["**one *two* <br> three**", "**one *two*** <br> **three**"],
    ["***one* <br> two**", "***one*** <br> **two**"],
    ["***one* *two* three**", "***one*** ***two*** **three**"],
    ["| a |\n| --- |\n| **one <br> two** |", "| a |\n| --- |\n| **one** <br> **two** |"],
  ])(
    "takes the space at the edge of a mark out of it, as the written text does: %s",
    (given, markdown) => {
      const written = upload({ markdown: given, opens: false });
      expect(written).toMatchObject({ same: true, markdown });
      expect(upload({ markdown, opens: false }).content).toEqual(written.content);
    }
  );

  test.each([
    [
      "log in as root@my_host.internal now",
      "[root@my_host.internal](mailto\\:root@my_host.internal)",
    ],
    ["see someone@example.com or https://example.com/a_b", "<https://example.com/a_b>"],
    ["see http://example.com/a\\ now", "(http://example.com/a\\\\)"],
    ["one\\\n <kbd>two</kbd>", "one\\\n <kbd>two</kbd>"],
  ])("writes %p so that it reads as the same again", (given, part) => {
    const written = upload({ markdown: given, opens: false });
    expect(written.same).toBe(true);
    expect(written.markdown).toContain(part);
    const again = upload({ markdown: written.markdown, opens: false });
    expect(again).toMatchObject({ markdown: written.markdown, content: written.content });
  });

  test("keeps the sign U+FEFF at the start of a document, where a reader drops the bare sign", () => {
    for (const markdown of ["&#xFEFF;one", "&#xFEFF;one\n\n\ufefftwo"]) {
      const written = upload({ markdown, opens: true, whole: true });
      expect(written).toMatchObject({ same: true, markdown });
      expect(texts(written.content)[0]).toBe("\ufeffone");
    }
  });

  test("reads a label that no footnote has as plain text", () => {
    const unnamed = upload({ markdown: "See this[^a].", opens: false });
    expect(texts(unnamed.content)).toEqual(["See this[^a]."]);
    expect(unnamed).toMatchObject({ same: true, markdown: "See this\\[^a]." });
  });
});

describe("edit blocks", () => {
  const words = "The **quick** brown *fox*";

  test("changes one word and keeps its marks and every other character", () => {
    const written = edit({ block: blockOf(words), changes: [{ from: 5, to: 10, with: "slow" }] });
    expect(written).toMatchObject({ markdown: "The **slow** brown *fox*", same: true });
    expect(texts(written.content)).toEqual(["The ", "slow", " brown ", "fox"]);
  });

  test("leaves out a space at the end of a cell, which its text cannot hold", () => {
    const block = blockOf("| a |\n| --- |\n| one |");
    const written = edit({ block, changes: [{ from: 14, to: 14, with: " two " }] });
    expect(written).toMatchObject({ same: true, markdown: "| a |\n| --- |\n| one two |" });
    expect(texts(written.content).at(-1)).toBe("one two");
  });

  test("leaves out a line break at the end of a paragraph, which its text cannot hold", () => {
    const block = blockOf("one\\\ntwo\\\nthree");
    const written = edit({ block, changes: [{ from: 9, to: 14, with: "" }] });
    expect(written).toMatchObject({ same: true, markdown: "one\\\ntwo" });
    expect(texts(written.content)).toEqual(["one", "two"]);
  });

  test("writes a letter beside struck text that begins or ends with a sign so that it stays struck", () => {
    const struck = (text: string) => ({ text, type: "text", marks: [{ type: "strike_through" }] });
    const plain = (text: string) => ({ text, type: "text" });
    const content = [plain("a b "), struck("(one)"), plain(" c")];
    const changes = [
      { from: 3, to: 5, with: "x" },
      { from: 10, to: 11, with: "" },
    ];
    expect(edit({ block: { type: "paragraph", content }, changes })).toMatchObject({
      same: true,
      markdown: "a &#x78;~~(one)~~&#x63;",
      content: [{ content: [plain("a x"), struck("(one)"), plain("c")] }],
    });
  });

  test.each([
    ["strong", "emphasis", " e", "a **b**_\\[c d_ e"],
    ["emphasis", "strong", " e", "a *b*__\\[c d__ e"],
    ["strong", "emphasis", "e", "a **b**_\\[c d_&#x65;"],
  ])(
    "writes %s words and %s ones that begin with a sign side by side, before %p",
    (first, second, after, markdown) => {
      const marked = (text: string, type: string) => ({ text, type: "text", marks: [{ type }] });
      const content = [
        { text: "a ", type: "text" },
        marked("b", first),
        marked("[c", second),
        { text: after, type: "text" },
      ];
      const block = { type: "paragraph", content };
      const changes = [{ from: 5, to: 6, with: "c d" }];
      expect(edit({ block, changes })).toMatchObject({ same: true, markdown });
    }
  );

  test("puts a footnote's reference into bold text without the mark", () => {
    const block = blockOf("The **quick and early** fox");
    const changes = [{ from: 10, to: 10, with: "[^a]" }];
    expect(edit({ block, changes, footnotes: ["a"] })).toMatchObject({
      markdown: "The **quick**[^a] **and early** fox",
      same: true,
    });
  });

  test("refuses new text that is not one line of words", () => {
    const changes = [{ from: 5, to: 10, with: "one\n\ntwo" }];
    expect(() => edit({ block: blockOf(words), changes })).toThrow("not one line of words");
  });

  test("refuses to leave nothing of a block", () => {
    const changes = [{ from: 1, to: 4, with: "" }];
    expect(edit({ block: blockOf("one"), changes }).same).toBe(false);
  });
});
