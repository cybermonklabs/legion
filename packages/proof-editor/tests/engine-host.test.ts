import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json.js";
import {
  type EditPart,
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

let host: EngineHost;

beforeAll(async () => {
  host = await EngineHost.create(serverBlockSchema);
});

const answer = <Answer>(request: EngineRequest) => host.call(request) as Answer;

const read = (markdown: string) =>
  answer<{ readonly doc: DocumentJSON }>({ op: "read", markdown }).doc;

const write = (doc: DocumentJSON) =>
  answer<{ readonly markdown: string; readonly lines: readonly number[] }>({ op: "write", doc });

const upload = (part: UploadPart) =>
  answer<{ readonly parts: readonly WrittenPart[] }>({ op: "upload", parts: [part] })
    .parts[0] as WrittenPart;

const edit = (part: EditPart) =>
  answer<{ readonly parts: readonly WrittenPart[] }>({ op: "edit", parts: [part] })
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

  test("reads a label that no footnote has as plain text", () => {
    const unnamed = upload({ markdown: "See this[^a].", opens: false });
    expect(texts(unnamed.content)).toEqual(["See this[^a]."]);
    expect(unnamed).toMatchObject({ same: true, markdown: "See this\\[^a]." });
  });
});

describe("edit", () => {
  test("changes one word and keeps its marks and every other character", () => {
    const part = edit({
      markdown: "The **quick** brown *fox*",
      opens: true,
      find: "quick",
      with: "slow",
    });
    expect(part).toMatchObject({
      markdown: "The **slow** brown *fox*",
      lines: [0],
      open: false,
      same: true,
    });
    expect(texts(part.content)).toEqual(["The ", "slow", " brown ", "fox"]);
  });

  test("refuses a quote that stands in the part two times, and one that it does not hold", () => {
    expect(() => edit({ markdown: "a a", opens: true, find: "a", with: "b" })).toThrow("2 times");
    expect(() => edit({ markdown: "a a", opens: true, find: "c", with: "b" })).toThrow("0 times");
  });
});
