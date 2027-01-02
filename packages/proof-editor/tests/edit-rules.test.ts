import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createEditRules } from "../src/edit-rules/index.js";
import type { EditAnswer, EditRequest } from "../src/edit-rules/messages.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { compareEdit, operationsOf, type RecordedEdit, recordedEdit } from "./recorded-edits.js";

const COMPARED = "../../envoy/internal/dispatch/docs/editcompare/testdata/";

function dataOf(name: string): string {
  return readFileSync(new URL(`${COMPARED}${name}`, import.meta.url), "utf8");
}

const OPERATIONS = [
  "replace",
  "insert",
  "delete",
  "move",
  "retype",
  "delete_row",
  "delete_column",
  "accept",
  "reject",
];

const ruled: readonly string[] = JSON.parse(dataOf("ruled.json"));

const recorded: readonly (readonly [string, RecordedEdit])[] = dataOf("answers.jsonl")
  .trimEnd()
  .split("\n")
  .map(recordedEdit)
  .filter((edit) =>
    operationsOf(edit).every((op) => ruled.includes(op) || !OPERATIONS.includes(op))
  )
  .map((edit) => [`${operationsOf(edit).join(" ")}: ${edit.name}`, edit]);

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

describe.each(["whole", "named", "parts"] as const)("a recorded edit from %s blocks", (way) => {
  test.each(recorded)("%s", (_, edit) => compareEdit(text, edit, way));
});

type Block = ReturnType<typeof paragraph>;

function words(said: string) {
  return { type: "text", text: said };
}

function paragraph(blockId: string, ...content: readonly object[]) {
  return { type: "paragraph", attrs: { blockId } as Record<string, unknown>, content };
}

function replaced(
  blocks: readonly Block[],
  texts: readonly string[],
  change: { readonly find: string; readonly with: string },
  footnotes: readonly string[] = []
) {
  return createEditRules(text)({
    op: "edit document",
    changes: [{ op: "replace", ...change }],
    given: blocks.map((node, at) => ({ is: "block", unit: { at, node, markdown: texts[at] } })),
    blockCount: blocks.length,
    footnotes,
    freshIds: ["fresh0", "fresh1", "fresh2", "fresh3"],
    heldIds: {},
    words: [],
    limits: { elements: 65_536, cells: 10_000 },
  } as unknown as EditRequest);
}

function writtenIn(answer: EditAnswer) {
  if (answer.is !== "settled") throw new Error(JSON.stringify(answer));
  return answer.settled.map(({ put, markdown, same }) => ({
    blocks: put.nodes.map(({ type }) => type),
    markdown,
    same,
  }));
}

const SIGNS = ["31. May", "- item", "* item", "# title", "> said", "- [x] done", "```", "---"];

describe.each(SIGNS)("new words %p on one line for a part of a paragraph", (said) => {
  test.each([
    ["start", "Am"],
    ["middle", "met"],
    ["end", "there."],
  ])("are text at its %s", (_, find) => {
    const sentence = "Am we met there.";
    const answer = replaced(
      [paragraph("p1", words(sentence))],
      [`${sentence}\n`],
      { find, with: said }
    );
    const [{ blocks, markdown, same }] = writtenIn(answer);
    expect({ blocks, same }).toEqual({ blocks: ["paragraph"], same: true });
    const [{ blocks: back }] = text.readPieces([{ markdown, place: "opening", source: "stored" }]);
    expect(back.map(({ textContent }) => textContent)).toEqual([sentence.replace(find, said)]);
  });
});

test.each([
  ["the whole paragraph", "We met.", "- item", ["bullet_list"]],
  ["a part, behind a line break", "met.", "\n- item", ["paragraph", "bullet_list"]],
])("a sign still opens a block in new words for %s", (_, find, said, blocks) => {
  const answer = replaced([paragraph("p1", words("We met."))], ["We met.\n"], { find, with: said });
  expect(writtenIn(answer).map((written) => written.blocks)).toEqual([blocks]);
});

const HEADING = {
  type: "heading",
  attrs: { blockId: "h1", level: 2 },
  content: [words("Old end")],
};

const LIST = {
  type: "bullet_list",
  attrs: { blockId: "l1", spread: false },
  content: [
    {
      type: "list_item",
      attrs: { blockId: "i1", label: "•", listType: "bullet", spread: false, checked: null },
      content: [paragraph("p1", words("Old end"))],
    },
  ],
};

test.each([
  ["a heading", HEADING, "## Old end\n", "- item"],
  ["a list item", LIST, "- Old end\n", "# item"],
])("another block's sign is text at the start of %s", (_, block, stored, said) => {
  const answer = replaced([block], [stored], { find: "Old", with: said });
  const [{ blocks, markdown, same }] = writtenIn(answer);
  expect({ blocks, same }).toEqual({ blocks: [block.type], same: true });
  const [{ blocks: back }] = text.readPieces([{ markdown, place: "opening", source: "stored" }]);
  expect(back.map(({ textContent }) => textContent)).toEqual([`${said} end`]);
});

test.each([
  ["a heading", HEADING, "## Old end\n", "# item"],
  ["a list item", LIST, "- Old end\n", "- item"],
])("the block's own sign is refused at the start of %s", (_, block, stored, said) => {
  const answer = replaced([block], [stored], { find: "Old", with: said });
  const reason = expect.stringContaining("would carry it twice");
  expect(answer).toMatchObject({ is: "refused", refused: { refusal: { field: "with", reason } } });
});

test.each([
  ["foo\\_bar", "a foo_bar b", "a new b"],
  ["\\[x]", "a [x] b", "a new b"],
  ["31\\. May", "on 31. May here", "on new here"],
])("a quote with the stored backslashes, %p, finds its place", (find, said, wanted) => {
  const answer = replaced([paragraph("p1", words(said))], [`${said}\n`], { find, with: "new" });
  expect(writtenIn(answer).map(({ markdown }) => markdown)).toEqual([`${wanted}\n`]);
});

test("HTML that opens a block is refused for a part of a paragraph too", () => {
  const answer = replaced([paragraph("p1", words("We met."))], ["We met.\n"], {
    find: "We",
    with: "<div>x</div>",
  });
  expect(answer).toMatchObject({ is: "refused", refused: { refusal: { kind: "invalid op" } } });
});

test("an edit keeps the spelling of the words beside a footnote that another block defines", () => {
  const blocks = [
    paragraph(
      "p1",
      words("a_b see"),
      { type: "footnote_reference", attrs: { label: "note" } },
      words(" end")
    ),
    {
      type: "footnote_definition",
      attrs: { blockId: "p2", label: "note" },
      content: [paragraph("p3", words("Said."))],
    },
  ];
  const texts = ["a_b see[^note] end\n\n", "[^note]: Said.\n"];
  const answer = replaced(blocks, texts, { find: "end", with: "done" }, ["note"]);
  expect(writtenIn(answer).map(({ markdown }) => markdown)).toEqual(["a_b see[^note] done\n"]);
});
