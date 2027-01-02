import { beforeAll, describe, expect, test } from "bun:test";
import { createServerText, type ServerText } from "../src/server-text.js";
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

test("a bracket that names a footnote keeps its backslash beside a reference to it", () => {
  const markdown = "a \\[^b] **c** [^b]\n\n[^b]: note\n";
  expect(written(markdown)).toMatchObject({ markdown, same: true });
});
