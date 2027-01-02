import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createEditRules } from "../src/edit-rules/index.js";
import type { EditAnswer, EditRequest } from "../src/edit-rules/messages.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { compareEdit, type RecordedEdit, recordedEdit } from "./recorded-edits.js";

const COMPARED = "../../envoy/internal/dispatch/docs/editcompare/testdata/";

function dataOf(name: string): string {
  return readFileSync(new URL(`${COMPARED}${name}`, import.meta.url), "utf8");
}

const OPERATIONS = ["replace", "insert", "delete", "move", "retype", "delete_row", "delete_column"];

const ruled: readonly string[] = JSON.parse(dataOf("ruled.json"));

const recorded: readonly (readonly [string, RecordedEdit])[] = dataOf("answers.jsonl")
  .trimEnd()
  .split("\n")
  .map(recordedEdit)
  .filter(({ ops }) => ops.every(({ op }) => ruled.includes(op) || !OPERATIONS.includes(op)))
  .map((edit) => [`${edit.ops.map(({ op }) => op).join(" ")}: ${edit.name}`, edit]);

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

const STILL_DIFFER: ReadonlyMap<string, string> = new Map([
  ["find-crosses-span-inside-second-span", "the writer moves a space out of bold"],
  [
    "replace-reads-back-as-another-block",
    "the writer breaks a heading at the line break of its code",
  ],
  ["markdown-text-among-link-definitions", "the reader takes text among link definitions"],
  ["markdown-inline-marks-nested-too-deep", "the reader does not count an image as an inline mark"],
  ["emptied-first-paragraph-of-a-task-item", "the writer keeps the box of an emptied item"],
  ["emptied-first-paragraph-of-a-list-item", "the writer puts the next paragraph outside the item"],
  ["an-empty-paragraph-ends-what-is-written", "the writer leaves out the last line feed"],
]);

const LONGEST_MS = 20_000;

describe.each(["whole", "named", "parts"] as const)("a recorded edit from %s blocks", (way) => {
  const asked = recorded.filter(([, { many }]) => way === "whole" || many === undefined);
  const differs = ([, { name }]: (typeof recorded)[number]) => STILL_DIFFER.has(name);
  test.each(asked.filter((each) => !differs(each)))(
    "%s",
    (_, edit) => compareEdit(text, edit, way),
    LONGEST_MS
  );
  test.each(asked.filter(differs))("%s still differs", (_, edit) => {
    expect(() => compareEdit(text, edit, way)).toThrow();
  });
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
    const answer = replaced([paragraph("p1", words(sentence))], [`${sentence}\n`], {
      find,
      with: said,
    });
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

const HARD_BREAK = { type: "hardbreak", attrs: { isInline: false } };

test.each([
  ["foo\\_bar", [words("a foo_bar b")], "a new b"],
  ["\\[x]", [words("a [x] b")], "a new b"],
  ["31\\. May", [words("on 31. May here")], "on new here"],
  ["first\\\nsecond", [words("a first"), HARD_BREAK, words("second b")], "a new b"],
])("a quote with the stored backslashes, %p, finds its place", (find, content, wanted) => {
  const stored = `${wanted.replace("new", find)}\n`;
  const answer = replaced([paragraph("p1", ...content)], [stored], { find, with: "new" });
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
