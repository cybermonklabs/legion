import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json.js";
import {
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

  test("keeps the backslash of a bracket that names a footnote", () => {
    const markdown = "a \\[^b] **c** [^b]\n\n[^b]: note";
    expect(write(read(markdown)).markdown).toBe(markdown);
  });

  test("writes a lone carriage return in literal text as a line feed", () => {
    const words = (text: string) => ({ type: "paragraph", content: [{ type: "text", text }] });
    const inCode = (type: string, text: string) => ({ type, content: [{ type: "text", text }] });
    const html = (value: string) => ({
      type: "paragraph",
      content: [{ type: "html", attrs: { value } }],
    });
    const span = { type: "text", text: "x\ry", marks: [{ type: "inlineCode" }] };
    for (const [blocks, markdown, lines] of [
      [
        [words("a"), inCode("code_block", "x\ry"), words("b")],
        "a\n\n```\nx\ny\n```\n\nb",
        [0, 2, 7],
      ],
      [[inCode("code_block", "x\r\ry"), words("b")], "```\nx\n\ny\n```\n\nb", [0, 6]],
      [[inCode("code_block", "x\r\ny"), words("b")], "```\nx\r\ny\n```\n\nb", [0, 5]],
      [[html("<div>\rx\n</div>"), words("b")], "<div>\nx\n</div>\n\nb", [0, 4]],
      [[inCode("frontmatter", "a: 1\rb: 2"), words("b")], "---\na: 1\nb: 2\n---\n\nb", [0, 5]],
      [[{ type: "paragraph", content: [span] }, words("b")], "`x\ny`\n\nb", [0, 3]],
    ] as const) {
      expect(write({ type: "doc", content: [...blocks] } as DocumentJSON)).toMatchObject({
        markdown,
        lines: [...lines],
      });
    }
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

  test("reads a label that no footnote has as plain text", () => {
    const unnamed = upload({ markdown: "See this[^a].", opens: false });
    expect(texts(unnamed.content)).toEqual(["See this[^a]."]);
    expect(unnamed).toMatchObject({ same: true, markdown: "See this[^a]." });
  });
});

describe("edit blocks", () => {
  const words = "The **quick** brown *fox*";

  test("changes one word and keeps its marks and every other character", () => {
    const block = read(words).content?.[0] as DocumentJSON;
    const { parts } = answer<{ readonly parts: readonly WrittenPart[] }>({
      op: "edit blocks",
      blocks: [
        { block, markdown: words, changes: [{ from: 5, to: 10, with: "slow" }], uncut: true },
      ],
    });
    expect(parts).toMatchObject([{ markdown: "The **slow** brown *fox*", same: true }]);
    expect(texts(parts[0]?.content)).toEqual(["The ", "slow", " brown ", "fox"]);
  });

  test("refuses new text that is not one line of words", () => {
    const block = read(words).content?.[0] as DocumentJSON;
    const changes = [{ from: 5, to: 10, with: "one\n\ntwo" }];
    const given = { block, markdown: words, changes };
    expect(() => answer({ op: "edit blocks", blocks: [given] })).toThrow("not one line of words");
  });
});

describe("line ends", () => {
  const fed = (markdown: string) => markdown.replace(/\r\n?/g, "\n");

  test.each([
    ["CR LF everywhere", "a\r\n\r\n```js\r\nx\r\n\r\ny\r\n```\r\n\r\nb\r\n"],
    ["a lone CR in code", "a\n\n```js\nx\ry\n```\n\nb\n"],
    ["two CR in code", "a\n\n```js\nx\r\ry\n```\n\nb\n"],
    ["a lone CR in HTML", "a\n\n<div>\nx\ry\n</div>\n\nb\n"],
    ["a lone CR in a paragraph", "a\n\nx\ry\n\nb\n"],
    ["a CR before CR LF", "a\n\nx\r\r\ny\n\nb\n"],
  ])("reads %s as line feeds", (_name, markdown) => {
    const part = upload({ markdown, opens: true });
    expect(part).toEqual(upload({ markdown: fed(markdown), opens: true }));
    expect(part.markdown).not.toContain("\r");
    expect(read(markdown)).toEqual(read(fed(markdown)));
  });

  test("takes the words of a change with line feeds", () => {
    const words = "The quick fox";
    const block = read(words).content?.[0] as DocumentJSON;
    const given = (op: "edit blocks" | "upload blocks", inserted: string) => {
      const changes = [{ from: 4, to: 9, with: inserted }];
      const { parts } = answer<{ readonly parts: readonly WrittenPart[] }>({
        op,
        ids,
        blocks: [{ block, markdown: words, changes, uncut: true }],
      });
      return parts;
    };
    for (const op of ["edit blocks", "upload blocks"] as const) {
      expect(given(op, "a\r\nb\rc")).toEqual(given(op, "a\nb\nc"));
    }
  });
});
