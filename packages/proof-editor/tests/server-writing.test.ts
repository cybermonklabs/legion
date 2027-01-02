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

describe("a word keeps no backslash that it can do without", () => {
  const same = [
    ["an underscore inside a word", "pg_textsearch and a__b_c"],
    ["a star between blanks", "5 * 3, a ** b and **c * d** *"],
    ["an underscore between blanks", "a _ b, c __ d and a_b"],
    ["a star between blanks in a heading", "# 5 * 3"],
    ["a star between blanks in a table cell", "| 5 * 3 |\n| --- |\n| * |"],
    ["a star beside a letter, a digit or a sign", "2\\*3, a \\*b, c\\* d and (\\* e)"],
    ["signs at the start of a table cell", "| \\*x |\n| --- |\n| \\_x |"],
    ["a star that could open a list", "\\* a * b"],
    ["letters of two units", "a🐀b a𠀀b **a🐀b** *a𠀀b* `a🐀b\nc`"],
    ["a bare bracket", "see [x], arr[0], [a][b] and [^c]"],
    ["a bare bracket behind a pipe that opens the line", "\\| [x] b"],
    ["a bare bracket in a heading", "# a_b [x]"],
    ["a bare bracket behind an exclamation mark", "a ![x]"],
    ["a bracket that could define a link", "\\[TODO]: fix a_b [x]"],
    ["a bracket that could close as a link", "a_b \\[x]\\(y)"],
    ["a bracket that could be a checkbox", "- \\[x] a_b [x]"],
    ["an at sign inside a word", "main@c5c9"],
    ["colons inside words", "file:line and a:b:c"],
    ["an ampersand that opens no reference", "R&D, a_b&c=1 and \\&copy;"],
    ["a tilde that closes nothing", "~5 or ~6 a_b"],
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

test("a bracket that names a footnote keeps its backslash beside a reference to it", () => {
  const markdown = "a \\[^b] **c** [^b]\n\n[^b]: note\n";
  expect(written(markdown)).toMatchObject({ markdown, same: true });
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
