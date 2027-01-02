import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createEditRules } from "../src/edit-rules/index.js";
import type { EditRequest } from "../src/edit-rules/messages.js";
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

test("an edit keeps the spelling of the words beside a footnote that another block defines", () => {
  const words = (said: string) => ({ type: "text", text: said });
  const blocks = [
    {
      type: "paragraph",
      attrs: { blockId: "p1" },
      content: [
        words("a_b see"),
        { type: "footnote_reference", attrs: { label: "note" } },
        words(" end"),
      ],
    },
    {
      type: "footnote_definition",
      attrs: { blockId: "p2", label: "note" },
      content: [{ type: "paragraph", attrs: { blockId: "p3" }, content: [words("Said.")] }],
    },
  ];
  const texts = ["a_b see[^note] end\n\n", "[^note]: Said.\n"];
  const answer = createEditRules(text)({
    op: "edit document",
    changes: [{ op: "replace", find: "end", with: "done" }],
    given: blocks.map((node, at) => ({ is: "block", unit: { at, node, markdown: texts[at] } })),
    blockCount: blocks.length,
    footnotes: ["note"],
    freshIds: [],
    heldIds: {},
    words: [],
    limits: { elements: 65_536, cells: 10_000 },
  } as unknown as EditRequest);
  const written = answer.is === "settled" ? answer.settled.map(({ markdown }) => markdown) : answer;
  expect(written).toEqual(["a_b see[^note] done\n"]);
});
