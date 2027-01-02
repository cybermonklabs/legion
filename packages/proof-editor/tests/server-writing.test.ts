import { beforeAll, describe, expect, test } from "bun:test";
import { createServerText, type Place, type ServerText } from "../src/server-text.js";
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
    ["where it would underline a heading", "- a\n  ***\n- b\n"],
  ])("but not %s", (_, markdown) => {
    expect(written(markdown)).toMatchObject({ markdown, same: true });
  });
});

test("a bracket that names a footnote keeps its backslash beside a reference to it", () => {
  const markdown = "a \\[^b] **c** [^b]\n\n[^b]: note\n";
  expect(written(markdown)).toMatchObject({ markdown, same: true });
});
