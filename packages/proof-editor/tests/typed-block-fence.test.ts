import { beforeAll, expect, test } from "bun:test";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

const callout = (fence: string, body: string, id = "b-1") =>
  `${fence}callout{#${id} kind="note" title}\n${body}\n${fence}`;

const quoted = (text: string) => text.replace(/^/gm, "> ");
const indented = (text: string) => text.replace(/^/gm, "  ");

async function expectWrittenAsItStands(text: string): Promise<void> {
  expect(engine.serializeMarkdown(engine.parseMarkdown(text))).toBe(`${text}\n`);
  await withMarksEditor(text, ({ handle }) => expect(handle.getMarkdown()).toBe(`${text}\n`), {
    blockSchema: serverBlockSchema,
  });
}

test.each([
  ["in a code block", callout("::::", "```\n:::\n```")],
  ["of several lengths", callout("::::::", "```\n:::\n:::::\n::::\n```")],
  ["behind three spaces and before blanks", callout("::::", "```\n   ::: \t\n```")],
  ["in a list item's code block", callout("::::", "*\n  ```\n  :::\n  ```")],
  ["behind a tab in a quote", quoted(callout("::::", "```\n\t:::\n```"))],
  ["behind a space and a tab in a quote", quoted(callout("::::", "```\n \t:::\n```"))],
  ["behind a tab in a list item", `*\n${indented(callout("::::", "```\n\t:::\n```"))}`],
  [
    "in a typed block inside another",
    callout(":::::", callout("::::", "```\n:::\n```", "b-2"), "b-1"),
  ],
])("a typed block's fence is longer than a line of colons %s", async (_, text) => {
  await expectWrittenAsItStands(text);
});

test.each([
  ["four columns in", callout(":::", "```\n    :::\n```")],
  ["behind a tab", callout(":::", "```\n\t:::\n```")],
  ["behind a tab in a list item's code", callout(":::", "*\n  ```\n  \t:::\n  ```")],
  ["behind two tabs in a quote", quoted(callout(":::", "```\n\t\t:::\n```"))],
  ["in a quote", callout(":::", "> ```\n> :::\n> ```")],
  ["beside a word", callout(":::", "```\n::: a\n```")],
  ["of two colons", callout(":::", "```\n::\n```")],
  ["behind a line separator", callout(":::", "```\na\u2028:::\n```")],
])(
  "a typed block's fence stays short where a line of colons %s closes nothing",
  async (_, text) => {
    await expectWrittenAsItStands(text);
  }
);
